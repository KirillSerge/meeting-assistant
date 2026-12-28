package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type notificationConfig struct {
	SMTPAddr string
	From     string
	BaseURL  *url.URL
}

type meetingNotification struct {
	ID          int64
	MeetingID   int64
	Recipient   string
	Title       string
	Description string
	Department  string
	Deadline    string
	Eligible    bool
}

// StartNotificationWorker polls the notification queue after server startup.
// The demonstration uses a local Mailpit SMTP instance only.
func (h *AuthHandler) StartNotificationWorker() {
	addr := strings.TrimSpace(os.Getenv("SMTP_ADDR"))
	if addr == "" {
		log.Print("Email worker disabled: SMTP_ADDR is not configured")
		return
	}

	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		log.Print("Email worker disabled: invalid SMTP_ADDR")
		return
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		log.Print("Email worker disabled: this demo requires a loopback SMTP address")
		return
	}

	from, err := mail.ParseAddress(os.Getenv("SMTP_FROM"))
	if err != nil {
		log.Print("Email worker disabled: invalid SMTP_FROM")
		return
	}

	baseURL, err := url.Parse(strings.TrimSpace(os.Getenv("APP_BASE_URL")))
	if err != nil || baseURL.Host == "" ||
		(baseURL.Scheme != "http" && baseURL.Scheme != "https") ||
		baseURL.User != nil || baseURL.RawQuery != "" ||
		baseURL.Fragment != "" {
		log.Print("Email worker disabled: invalid APP_BASE_URL")
		return
	}

	cfg := notificationConfig{
		SMTPAddr: addr,
		From:     from.Address,
		BaseURL:  baseURL,
	}

	log.Print("Email worker started")
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()

		for {
			// Limit the batch size so a large queue does not monopolize the worker.
			for i := 0; i < 10; i++ {
				found, err := h.processNotification(cfg)
				if err != nil {
					log.Printf("Notification worker: %v", err)
					break
				}
				if !found {
					break
				}
			}
			<-ticker.C
		}
	}()
}

func (h *AuthHandler) processNotification(cfg notificationConfig) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())

	var n meetingNotification

	err = tx.QueryRow(ctx, `
		SELECT n.id, m.id, u.email, m.title,
		       t.description, COALESCE(d.name, 'Не назначено'),
		       COALESCE(TO_CHAR(t.deadline AT TIME ZONE 'Europe/Moscow', 'DD.MM.YYYY'), 'Не указан'),
		       COALESCE(u.is_active AND u.role = 'manager'
		         AND u.department_id = t.department_id
		         AND p.status = 'approved'
		         AND m.status = 'approved', FALSE)
		FROM notifications n
		JOIN tasks t ON t.id = n.task_id
		JOIN meetings m ON m.id = t.meeting_id
		JOIN protocols p ON p.meeting_id = m.id
		JOIN users u ON u.id = n.recipient_id
		LEFT JOIN departments d ON d.id = t.department_id
		WHERE n.status = 'pending'
		ORDER BY n.id
		LIMIT 1
		FOR UPDATE OF n SKIP LOCKED
	`).Scan(&n.ID, &n.MeetingID, &n.Recipient, &n.Title,
		&n.Description, &n.Department, &n.Deadline, &n.Eligible)

	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	status := "sent"
	if !n.Eligible {
		status = "failed"
		log.Printf("Notification %d: recipient no longer eligible", n.ID)
	} else if err := sendMeetingNotification(cfg, n); err != nil {
		status = "failed"
		log.Printf("Notification %d: SMTP error: %v", n.ID, err)
	}

	_, err = tx.Exec(ctx, `
    UPDATE notifications
    SET status = $1,
        sent_at = CASE WHEN $3::boolean THEN NOW() ELSE NULL END
    WHERE id = $2
`, status, n.ID, status == "sent")
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}

	log.Printf("Notification %d: %s", n.ID, status)
	return true, nil
}

func sendMeetingNotification(cfg notificationConfig, n meetingNotification) error {
	recipient, err := mail.ParseAddress(n.Recipient)
	if err != nil {
		return fmt.Errorf("invalid recipient address")
	}

	link := *cfg.BaseURL
	query := link.Query()
	query.Set("meeting", strconv.FormatInt(n.MeetingID, 10))
	link.RawQuery = query.Encode()

	text := fmt.Sprintf(
		"Здравствуйте!\r\n\r\nПо результатам совещания «%s» вашему подразделению назначено поручение.\r\n\r\nПодразделение: %s\r\nПоручение: %s\r\nСрок исполнения: %s\r\n\r\nУтверждённый протокол: %s\r\n\r\nДля просмотра войдите в Meeting Assistant под своей учётной записью.\r\n",
		n.Title, n.Department, n.Description, n.Deadline, link.String(),
	)

	var message bytes.Buffer
	fmt.Fprintf(&message, "From: %s\r\nTo: %s\r\n", cfg.From, recipient.Address)
	fmt.Fprintf(&message, "Subject: %s\r\n", mime.QEncoding.Encode("UTF-8", "Meeting Assistant: новое поручение"))
	fmt.Fprintf(&message, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&message, "Message-ID: <notification-%d@meeting-assistant.test>\r\n", n.ID)
	message.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")

	qp := quotedprintable.NewWriter(&message)
	if _, err := qp.Write([]byte(text)); err != nil {
		return err
	}
	if err := qp.Close(); err != nil {
		return err
	}

	conn, err := net.DialTimeout("tcp", cfg.SMTPAddr, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(cfg.SMTPAddr)
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()

	if err := client.Mail(cfg.From); err != nil {
		return err
	}
	if err := client.Rcpt(recipient.Address); err != nil {
		return err
	}

	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(message.Bytes()); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}

	// DATA was accepted. A failed QUIT must not trigger another send.
	_ = client.Quit()
	return nil
}
