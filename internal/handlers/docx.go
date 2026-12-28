package handlers

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type docxTask struct {
	Description string
	Department  string
	Deadline    string
}

type docxProtocol struct {
	ID          int64
	Title       string
	MeetingDate string
	Summary     string
	Decisions   string
	ApprovedBy  string
	ApprovedAt  string
	Tasks       []docxTask
}

var protocolFileMu sync.Mutex

// DownloadProtocol returns an approved protocol accessible to the current manager.
func (h *AuthHandler) DownloadProtocol(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.protocolUserID(r)
	if !ok {
		respond(w, http.StatusUnauthorized, map[string]string{"message": "Unauthorized"})
		return
	}

	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		respond(w, http.StatusBadRequest, map[string]string{"message": "Invalid protocol ID"})
		return
	}

	var p docxProtocol
	var meetingID int64

	err = h.db.QueryRow(r.Context(), `
		SELECT p.id, m.id, m.title,
		       TO_CHAR(m.meeting_date AT TIME ZONE 'Europe/Moscow', 'DD.MM.YYYY HH24:MI'),
		       COALESCE(p.summary, ''),
		       COALESCE(p.decisions, ''),
		       COALESCE(u.full_name, ''),
		       COALESCE(TO_CHAR(p.approved_at AT TIME ZONE 'Europe/Moscow', 'DD.MM.YYYY HH24:MI'), '')
		FROM protocols p
		JOIN meetings m ON m.id = p.meeting_id
		LEFT JOIN users u ON u.id = p.approved_by
		WHERE p.id = $1 AND (m.created_by = $2 OR (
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
		  AND p.status = 'approved'
		  AND m.status = 'approved'
	`, id, userID).Scan(
		&p.ID, &meetingID, &p.Title, &p.MeetingDate,
		&p.Summary, &p.Decisions, &p.ApprovedBy, &p.ApprovedAt,
	)

	if err != nil {
		log.Printf("DownloadProtocol: protocol lookup failed: %v", err)
		respond(w, http.StatusNotFound, map[string]string{"message": "Approved protocol not available"})
		return
	}

	rows, err := h.db.Query(r.Context(), `
		SELECT t.description,
		       COALESCE(d.name, 'Не назначено'),
		       COALESCE(TO_CHAR(t.deadline AT TIME ZONE 'Europe/Moscow', 'DD.MM.YYYY'), 'Не указан')
		FROM tasks t
		LEFT JOIN departments d ON d.id = t.department_id
		WHERE t.meeting_id = $1
		ORDER BY t.id
	`, meetingID)
	if err != nil {
		log.Printf("DownloadProtocol: task query failed: %v", err)
		respond(w, http.StatusInternalServerError, map[string]string{"message": "Database error"})
		return
	}
	defer rows.Close()

	for rows.Next() {
		var task docxTask
		if err := rows.Scan(&task.Description, &task.Department, &task.Deadline); err != nil {
			log.Printf("DownloadProtocol: task scan failed: %v", err)
			respond(w, http.StatusInternalServerError, map[string]string{"message": "Read error"})
			return
		}
		p.Tasks = append(p.Tasks, task)
	}
	if err := rows.Err(); err != nil {
		log.Printf("DownloadProtocol: rows failed: %v", err)
		respond(w, http.StatusInternalServerError, map[string]string{"message": "Read error"})
		return
	}
	rows.Close()

	data, path, err := loadOrCreateProtocolDocx(p)
	if err != nil {
		log.Printf("DownloadProtocol: document generation failed: %v", err)
		respond(w, http.StatusInternalServerError, map[string]string{"message": "Document generation failed"})
		return
	}

	_, err = h.db.Exec(r.Context(), `
		UPDATE protocols
		SET file_path = $1
		WHERE id = $2 AND status = 'approved'
	`, filepath.ToSlash(path), p.ID)
	if err != nil {
		log.Printf("DownloadProtocol: file path update failed: %v", err)
		respond(w, http.StatusInternalServerError, map[string]string{"message": "Document save failed"})
		return
	}

	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=protocol-%d.docx", p.ID))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(data); err != nil {
		log.Printf("DownloadProtocol: download interrupted: %v", err)
	}
}

// A generated file is kept as a snapshot of the approved protocol.
func loadOrCreateProtocolDocx(p docxProtocol) ([]byte, string, error) {
	protocolFileMu.Lock()
	defer protocolFileMu.Unlock()

	dir := filepath.Join("storage", "protocols")
	path := filepath.Join(dir, fmt.Sprintf("protocol-%d.docx", p.ID))

	if data, err := os.ReadFile(path); err == nil {
		return data, path, nil
	} else if !os.IsNotExist(err) {
		return nil, "", err
	}

	data, err := buildProtocolDocx(p)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}

	tmp, err := os.CreateTemp(dir, ".protocol-*.tmp")
	if err != nil {
		return nil, "", err
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil, "", err
	}
	if err := tmp.Close(); err != nil {
		return nil, "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, "", err
	}

	return data, path, nil
}

func docxEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func docxParagraph(text string, size int, bold bool, align string, after int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<w:p><w:pPr><w:spacing w:after="%d"/><w:jc w:val="%s"/></w:pPr><w:r><w:rPr><w:rFonts w:ascii="Times New Roman" w:hAnsi="Times New Roman" w:cs="Times New Roman"/>`, after, align)
	if bold {
		b.WriteString("<w:b/>")
	}
	fmt.Fprintf(&b, `<w:sz w:val="%d"/><w:szCs w:val="%d"/></w:rPr>`, size*2, size*2)

	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		if i > 0 {
			b.WriteString("<w:br/>")
		}
		b.WriteString(`<w:t xml:space="preserve">`)
		b.WriteString(docxEscape(line))
		b.WriteString("</w:t>")
	}
	b.WriteString("</w:r></w:p>")
	return b.String()
}

func docxCell(text string, width int, header bool, align string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>`, width)
	if header {
		b.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="DCE6F1"/>`)
	}
	b.WriteString("</w:tcPr>")
	b.WriteString(docxParagraph(text, 12, header, align, 60))
	b.WriteString("</w:tc>")
	return b.String()
}

func docxTextOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func buildProtocolDocx(p docxProtocol) ([]byte, error) {
	const contentTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`

	const relationships = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`

	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	body.WriteString(docxParagraph("ООО «ПэкРесурс»", 14, true, "center", 200))
	body.WriteString(docxParagraph(fmt.Sprintf("ПРОТОКОЛ СОВЕЩАНИЯ № %d", p.ID), 16, true, "center", 160))
	body.WriteString(docxParagraph(p.Title, 14, true, "center", 240))
	body.WriteString(docxParagraph("Дата и время: "+p.MeetingDate+" (МСК)", 12, false, "left", 100))
	body.WriteString(docxParagraph("Утвердил: "+docxTextOr(p.ApprovedBy, "Не указан"), 12, false, "left", 100))
	body.WriteString(docxParagraph("Дата утверждения: "+p.ApprovedAt+" (МСК)", 12, false, "left", 240))

	body.WriteString(docxParagraph("1. Краткое содержание", 14, true, "left", 100))
	body.WriteString(docxParagraph(docxTextOr(p.Summary, "Не указано"), 14, false, "left", 200))
	body.WriteString(docxParagraph("2. Принятые решения", 14, true, "left", 100))
	body.WriteString(docxParagraph(docxTextOr(p.Decisions, "Решения не зафиксированы."), 14, false, "left", 200))
	body.WriteString(docxParagraph("3. Поручения", 14, true, "left", 120))

	if len(p.Tasks) == 0 {
		body.WriteString(docxParagraph("Поручения не зафиксированы.", 14, false, "left", 180))
	} else {
		body.WriteString(`<w:tbl><w:tblPr><w:tblW w:w="9600" w:type="dxa"/><w:tblBorders><w:top w:val="single" w:sz="4" w:color="A0AEC0"/><w:left w:val="single" w:sz="4" w:color="A0AEC0"/><w:bottom w:val="single" w:sz="4" w:color="A0AEC0"/><w:right w:val="single" w:sz="4" w:color="A0AEC0"/><w:insideH w:val="single" w:sz="4" w:color="A0AEC0"/><w:insideV w:val="single" w:sz="4" w:color="A0AEC0"/></w:tblBorders><w:tblLayout w:type="fixed"/></w:tblPr><w:tblGrid><w:gridCol w:w="600"/><w:gridCol w:w="4800"/><w:gridCol w:w="2500"/><w:gridCol w:w="1700"/></w:tblGrid><w:tr><w:trPr><w:tblHeader/></w:trPr>`)
		body.WriteString(docxCell("№", 600, true, "center"))
		body.WriteString(docxCell("Поручение", 4800, true, "left"))
		body.WriteString(docxCell("Подразделение", 2500, true, "left"))
		body.WriteString(docxCell("Срок", 1700, true, "center"))
		body.WriteString("</w:tr>")

		for i, task := range p.Tasks {
			body.WriteString("<w:tr>")
			body.WriteString(docxCell(strconv.Itoa(i+1), 600, false, "center"))
			body.WriteString(docxCell(task.Description, 4800, false, "left"))
			body.WriteString(docxCell(task.Department, 2500, false, "left"))
			body.WriteString(docxCell(task.Deadline, 1700, false, "center"))
			body.WriteString("</w:tr>")
		}
		body.WriteString("</w:tbl>")
	}

	body.WriteString(`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1134" w:right="1134" w:bottom="1134" w:left="1134" w:header="567" w:footer="567" w:gutter="0"/></w:sectPr></w:body></w:document>`)

	var output bytes.Buffer
	z := zip.NewWriter(&output)
	parts := []struct {
		Name string
		Data string
	}{
		{"[Content_Types].xml", contentTypes},
		{"_rels/.rels", relationships},
		{"word/document.xml", body.String()},
	}

	for _, part := range parts {
		writer, err := z.Create(part.Name)
		if err != nil {
			_ = z.Close()
			return nil, err
		}
		if _, err := writer.Write([]byte(part.Data)); err != nil {
			_ = z.Close()
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}
