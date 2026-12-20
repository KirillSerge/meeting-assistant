package handlers

import (
	"net/http"
	"time"
)

func (h *AuthHandler) RequireRole(
	role string,
	next http.HandlerFunc,
) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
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

		var userRole string
		var active bool

		err = h.db.QueryRow(r.Context(), `
            SELECT role, is_active
            FROM users
            WHERE id = $1
        `, session.UserID).Scan(&userRole, &active)

		if err != nil || !active {
			respond(w, 401, map[string]string{
				"message": "User unavailable",
			})
			return
		}

		if userRole != role {
			respond(w, 403, map[string]string{
				"message": "Access denied",
			})
			return
		}

		next(w, r)
	}
}
