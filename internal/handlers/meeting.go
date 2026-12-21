package handlers

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

func (h *AuthHandler) CreateMeeting(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req struct {
		Title       string    `json:"title"`
		MeetingDate time.Time `json:"meeting_date"`
		SourceText  string    `json:"source_text"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respond(w, 400, map[string]string{
			"message": "Invalid request",
		})
		return
	}

	req.Title = strings.TrimSpace(req.Title)
	req.SourceText = strings.TrimSpace(req.SourceText)

	if req.Title == "" ||
		utf8.RuneCountInString(req.Title) > 255 ||
		req.SourceText == "" ||
		utf8.RuneCountInString(req.SourceText) > 60000 ||
		req.MeetingDate.IsZero() {

		respond(w, 400, map[string]string{
			"message": "Invalid meeting data",
		})
		return
	}

	cookie, err := r.Cookie("session_id")

	if err != nil {
		respond(w, 401, map[string]string{
			"message": "Unauthorized",
		})
		return
	}

	h.mu.Lock()
	session, exists := h.sessions[cookie.Value]
	h.mu.Unlock()

	if !exists || time.Now().After(session.ExpiresAt) {
		respond(w, 401, map[string]string{
			"message": "Invalid session",
		})
		return
	}

	tx, err := h.db.Begin(r.Context())

	if err != nil {
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	defer tx.Rollback(r.Context())

	var meetingID int64

	err = tx.QueryRow(r.Context(), `
		INSERT INTO meetings (
			created_by,
			title,
			meeting_date,
			source_text,
			status
		)
		VALUES ($1, $2, $3, $4, 'draft')
		RETURNING id
	`,
		session.UserID,
		req.Title,
		req.MeetingDate,
		req.SourceText,
	).Scan(&meetingID)

	if err != nil {
		respond(w, 500, map[string]string{
			"message": "Meeting creation failed",
		})
		return
	}

	_, err = tx.Exec(r.Context(), `
		INSERT INTO meeting_participants (
			meeting_id, user_id
		)
		VALUES ($1, $2)
	`, meetingID, session.UserID)

	if err != nil || tx.Commit(r.Context()) != nil {
		respond(w, 500, map[string]string{
			"message": "Meeting creation failed",
		})
		return
	}

	respond(w, 201, map[string]any{
		"message": "Meeting created successfully",
		"id":      meetingID,
		"title":   req.Title,
		"status":  "draft",
	})
}

func (h *AuthHandler) GetMeetings(
	w http.ResponseWriter,
	r *http.Request,
) {
	cookie, err := r.Cookie("session_id")

	if err != nil {
		respond(w, 401, map[string]string{
			"message": "Unauthorized",
		})
		return
	}

	h.mu.Lock()
	session, exists := h.sessions[cookie.Value]
	h.mu.Unlock()

	if !exists || time.Now().After(session.ExpiresAt) {
		respond(w, 401, map[string]string{
			"message": "Invalid session",
		})
		return
	}

	rows, err := h.db.Query(r.Context(), `
		SELECT id, title, meeting_date, status
		FROM meetings
		WHERE created_by = $1
		ORDER BY meeting_date DESC
	`, session.UserID)

	if err != nil {
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	defer rows.Close()

	meetings := make([]map[string]any, 0)

	for rows.Next() {
		var id int64
		var title, status string
		var date time.Time

		err := rows.Scan(&id, &title, &date, &status)

		if err != nil {
			respond(w, 500, map[string]string{
				"message": "Read error",
			})
			return
		}

		meetings = append(meetings, map[string]any{
			"id":           id,
			"title":        title,
			"meeting_date": date,
			"status":       status,
		})
	}

	if rows.Err() != nil {
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	respond(w, 200, meetings)
}
