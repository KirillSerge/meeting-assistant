package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (h *AuthHandler) protocolUserID(r *http.Request) (int64, bool) {
	cookie, err := r.Cookie("session_id")
	if err != nil {
		return 0, false
	}

	h.mu.Lock()
	session, exists := h.sessions[cookie.Value]
	h.mu.Unlock()

	if !exists || time.Now().After(session.ExpiresAt) {
		return 0, false
	}

	return session.UserID, true
}

func (h *AuthHandler) GetProtocol(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.protocolUserID(r)
	if !ok {
		respond(w, 401, map[string]string{
			"message": "Unauthorized",
		})
		return
	}

	meetingID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || meetingID <= 0 {
		respond(w, 400, map[string]string{
			"message": "Invalid meeting ID",
		})
		return
	}

	var protocolID int64
	var title, summary, decisions, status string

	err = h.db.QueryRow(r.Context(), `
		SELECT p.id, m.title,
		       COALESCE(p.summary, ''),
		       COALESCE(p.decisions, ''),
		       p.status
		FROM protocols p
		JOIN meetings m ON m.id = p.meeting_id
		WHERE m.id = $1 AND (m.created_by = $2 OR (
		    p.status = 'approved' AND m.status = 'approved'
		    AND EXISTS (
		        SELECT 1
		        FROM notifications n
		        JOIN tasks nt ON nt.id = n.task_id
		        JOIN users nu ON nu.id = n.recipient_id
		        WHERE nt.meeting_id = m.id
		          AND n.recipient_id = $2
		          AND nu.is_active AND nu.role = 'manager'
		          AND nu.department_id = nt.department_id
		    )
		))
	`, meetingID, userID).Scan(
		&protocolID, &title, &summary, &decisions, &status,
	)

	if err != nil {
		log.Printf("GetProtocol: protocol lookup failed: %v", err)
		respond(w, 404, map[string]string{
			"message": "Protocol not available",
		})
		return
	}

	rows, err := h.db.Query(r.Context(), `
		SELECT t.id, t.description,
		       COALESCE(t.department_id, 0),
		       COALESCE(d.name, 'Не назначено'),
		       COALESCE(
		           TO_CHAR(t.deadline AT TIME ZONE
		           'Europe/Moscow', 'YYYY-MM-DD'), ''
		       )
		FROM tasks t
		LEFT JOIN departments d ON d.id = t.department_id
		WHERE t.meeting_id = $1
		ORDER BY t.id
	`, meetingID)

	if err != nil {
		log.Printf("GetProtocol: task query failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}
	defer rows.Close()

	tasks := make([]map[string]any, 0)

	for rows.Next() {
		var id, departmentID int64
		var description, department, deadline string

		err := rows.Scan(
			&id,
			&description,
			&departmentID,
			&department,
			&deadline,
		)
		if err != nil {
			log.Printf("GetProtocol: task scan failed: %v", err)
			respond(w, 500, map[string]string{
				"message": "Read error",
			})
			return
		}

		tasks = append(tasks, map[string]any{
			"id":            id,
			"description":   description,
			"department_id": departmentID,
			"department":    department,
			"deadline":      deadline,
		})
	}

	if err := rows.Err(); err != nil {
		log.Printf("GetProtocol: task rows failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Read error",
		})
		return
	}
	rows.Close()

	departmentRows, err := h.db.Query(r.Context(), `
		SELECT id, name
		FROM departments
		ORDER BY name
	`)

	if err != nil {
		log.Printf("GetProtocol: department query failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}
	defer departmentRows.Close()

	departments := make([]map[string]any, 0)

	for departmentRows.Next() {
		var id int64
		var name string

		if err := departmentRows.Scan(&id, &name); err != nil {
			log.Printf("GetProtocol: department scan failed: %v", err)
			respond(w, 500, map[string]string{
				"message": "Read error",
			})
			return
		}

		departments = append(departments, map[string]any{
			"id":   id,
			"name": name,
		})
	}

	if err := departmentRows.Err(); err != nil {
		log.Printf("GetProtocol: department rows failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Read error",
		})
		return
	}

	respond(w, 200, map[string]any{
		"id":          protocolID,
		"title":       title,
		"summary":     summary,
		"decisions":   decisions,
		"status":      status,
		"tasks":       tasks,
		"departments": departments,
	})
}

func (h *AuthHandler) UpdateProtocol(w http.ResponseWriter, r *http.Request) {
	h.saveProtocol(w, r, false)
}

func (h *AuthHandler) ApproveProtocol(w http.ResponseWriter, r *http.Request) {
	h.saveProtocol(w, r, true)
}

func (h *AuthHandler) saveProtocol(w http.ResponseWriter, r *http.Request, approve bool) {
	userID, ok := h.protocolUserID(r)
	if !ok {
		respond(w, 401, map[string]string{
			"message": "Unauthorized",
		})
		return
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		respond(w, 400, map[string]string{
			"message": "Invalid protocol ID",
		})
		return
	}

	var req struct {
		Summary   string `json:"summary"`
		Decisions string `json:"decisions"`
		Tasks     []struct {
			ID           int64  `json:"id"`
			Description  string `json:"description"`
			DepartmentID int64  `json:"department_id"`
			Deadline     string `json:"deadline"`
		} `json:"tasks"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 262144)

	if json.NewDecoder(r.Body).Decode(&req) != nil ||
		strings.TrimSpace(req.Summary) == "" ||
		len(req.Tasks) > 50 {
		respond(w, 400, map[string]string{
			"message": "Invalid protocol data",
		})
		return
	}

	tx, err := h.db.Begin(r.Context())
	if err != nil {
		log.Printf("saveProtocol: begin failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}
	defer tx.Rollback(r.Context())

	var meetingID int64

	err = tx.QueryRow(r.Context(), `
		UPDATE protocols p
		SET summary = $1, decisions = $2
		FROM meetings m
		WHERE p.id = $3
		  AND p.meeting_id = m.id
		  AND m.created_by = $4
		  AND p.status = 'draft'
		  AND m.status = 'analyzed'
		RETURNING p.meeting_id
	`, strings.TrimSpace(req.Summary), strings.TrimSpace(req.Decisions), id, userID).
		Scan(&meetingID)

	if err != nil {
		log.Printf("saveProtocol: protocol update failed: %v", err)
		respond(w, 409, map[string]string{
			"message": "Protocol cannot be edited",
		})
		return
	}

	var taskCount int

	err = tx.QueryRow(r.Context(), `
		SELECT COUNT(*) FROM tasks
		WHERE meeting_id = $1 AND status = 'draft'
	`, meetingID).Scan(&taskCount)

	if err != nil {
		log.Printf("saveProtocol: task count failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	if taskCount != len(req.Tasks) {
		respond(w, 400, map[string]string{
			"message": "Invalid task list",
		})
		return
	}

	seen := make(map[int64]bool)
	moscow := time.FixedZone("MSK", 3*60*60)

	for _, task := range req.Tasks {
		if task.ID <= 0 ||
			seen[task.ID] ||
			strings.TrimSpace(task.Description) == "" ||
			task.DepartmentID < 0 ||
			(approve && task.DepartmentID == 0) {
			respond(w, 400, map[string]string{
				"message": "Check task data and departments",
			})
			return
		}

		seen[task.ID] = true

		var departmentID *int64
		if task.DepartmentID > 0 {
			departmentID = &task.DepartmentID
		}

		var deadline *time.Time

		if task.Deadline != "" {
			date, err := time.ParseInLocation(
				"2006-01-02", task.Deadline, moscow,
			)
			if err != nil {
				respond(w, 400, map[string]string{
					"message": "Invalid deadline",
				})
				return
			}

			date = date.Add(23*time.Hour + 59*time.Minute)
			deadline = &date
		}

		result, err := tx.Exec(r.Context(), `
			UPDATE tasks
			SET description = $1,
			    department_id = $2,
			    deadline = $3
			WHERE id = $4
			  AND meeting_id = $5
			  AND status = 'draft'
		`, strings.TrimSpace(task.Description), departmentID, deadline, task.ID, meetingID)

		if err != nil {
			log.Printf("saveProtocol: task update failed: %v", err)
			respond(w, 400, map[string]string{
				"message": "Task update failed",
			})
			return
		}
		if result.RowsAffected() != 1 {
			respond(w, 400, map[string]string{
				"message": "Task update failed",
			})
			return
		}
	}

	if approve {

		var missingRecipient bool
		err = tx.QueryRow(r.Context(), `
			SELECT EXISTS (
			    SELECT 1 FROM tasks t
			    WHERE t.meeting_id = $1 AND t.status = 'draft'
			      AND NOT EXISTS (
			          SELECT 1 FROM users u
			          WHERE u.department_id = t.department_id
			            AND u.role = 'manager' AND u.is_active
			      )
			)
		`, meetingID).Scan(&missingRecipient)
		if err != nil {
			log.Printf("saveProtocol: recipient check failed: %v", err)
			respond(w, 500, map[string]string{"message": "Database error"})
			return
		}
		if missingRecipient {
			respond(w, 400, map[string]string{
				"message": "В одном из подразделений нет активного руководителя. Создайте учётную запись руководителя и повторите утверждение.",
			})
			return
		}

		_, err = tx.Exec(r.Context(), `
			UPDATE protocols
			SET status = 'approved',
			    approved_by = $1,
			    approved_at = NOW()
			WHERE id = $2
		`, userID, id)

		if err == nil {
			_, err = tx.Exec(r.Context(), `
				UPDATE meetings
				SET status = 'approved'
				WHERE id = $1
			`, meetingID)
		}

		if err == nil {
			_, err = tx.Exec(r.Context(), `
				UPDATE tasks
				SET status = 'pending'
				WHERE meeting_id = $1
				  AND status = 'draft'
			`, meetingID)
		}

		if err == nil {

			_, err = tx.Exec(r.Context(), `
				INSERT INTO notifications (task_id, recipient_id, status)
				SELECT t.id, u.id, 'pending'
				FROM tasks t
				JOIN users u ON u.department_id = t.department_id
				WHERE t.meeting_id = $1 AND t.status = 'pending'
				  AND u.role = 'manager' AND u.is_active
				  AND NOT EXISTS (
				      SELECT 1 FROM notifications n
				      WHERE n.task_id = t.id AND n.recipient_id = u.id
				  )
			`, meetingID)
		}

		if err != nil {
			log.Printf("saveProtocol: approval failed: %v", err)
			respond(w, 500, map[string]string{
				"message": "Approval failed",
			})
			return
		}
	}

	if err := tx.Commit(r.Context()); err != nil {
		log.Printf("saveProtocol: commit failed: %v", err)
		respond(w, 500, map[string]string{
			"message": "Save failed",
		})
		return
	}

	message := "Protocol updated"
	if approve {
		message = "Protocol approved"
	}

	respond(w, 200, map[string]string{
		"message": message,
	})
}
