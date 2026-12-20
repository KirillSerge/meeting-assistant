package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type Session struct {
	UserID    int64
	ExpiresAt time.Time
}

type AuthHandler struct {
	db       *pgxpool.Pool
	sessions map[string]Session
	mu       sync.Mutex
}

func NewAuthHandler(db *pgxpool.Pool) *AuthHandler {
	return &AuthHandler{
		db:       db,
		sessions: make(map[string]Session),
	}
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4096)

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respond(w, 400, map[string]string{
			"message": "Invalid request",
		})
		return
	}

	req.Email = strings.TrimSpace(req.Email)

	if req.Email == "" || req.Password == "" || len(req.Password) > 72 {
		respond(w, 400, map[string]string{
			"message": "Invalid credentials",
		})
		return
	}

	var id int64
	var fullName, passwordHash, role string
	var active bool

	err := h.db.QueryRow(r.Context(), `
        SELECT id, full_name, password_hash, role, is_active
        FROM users WHERE email = $1
    `, req.Email).Scan(
		&id, &fullName, &passwordHash, &role, &active,
	)

	if err != nil {
		log.Printf("Database error: %v", err)
	} else {
		log.Printf("User found: %s, active: %t", req.Email, active)

		errPassword := bcrypt.CompareHashAndPassword(
			[]byte(passwordHash),
			[]byte(req.Password),
		)

		log.Printf("Password verification: %v", errPassword)
	}

	if err != nil || !active ||
		bcrypt.CompareHashAndPassword(
			[]byte(passwordHash),
			[]byte(req.Password),
		) != nil {

		respond(w, 401, map[string]string{
			"message": "Invalid email or password",
		})
		return
	}

	tokenBytes := make([]byte, 32)

	if _, err := rand.Read(tokenBytes); err != nil {
		respond(w, 500, map[string]string{
			"message": "Session creation failed",
		})
		return
	}

	token := hex.EncodeToString(tokenBytes)
	expires := time.Now().Add(8 * time.Hour)

	h.mu.Lock()

	for key, session := range h.sessions {
		if time.Now().After(session.ExpiresAt) {
			delete(h.sessions, key)
		}
	}

	if cookie, err := r.Cookie("session_id"); err == nil {
		delete(h.sessions, cookie.Value)
	}

	if len(h.sessions) >= 1000 {
		h.mu.Unlock()
		respond(w, 503, map[string]string{
			"message": "Session limit reached",
		})
		return
	}

	h.sessions[token] = Session{
		UserID:    id,
		ExpiresAt: expires,
	}
	h.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   os.Getenv("COOKIE_SECURE") == "true",
		SameSite: http.SameSiteStrictMode,
	})

	respond(w, 200, map[string]any{
		"message":   "Login successful",
		"id":        id,
		"full_name": fullName,
		"role":      role,
	})
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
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
			"message": "Session expired or invalid",
		})
		return
	}

	var id int64
	var fullName, email, role string

	err = h.db.QueryRow(r.Context(), `
        SELECT id, full_name, email, role
        FROM users
        WHERE id = $1 AND is_active = TRUE
    `, session.UserID).Scan(
		&id, &fullName, &email, &role,
	)

	if err != nil {
		respond(w, 401, map[string]string{
			"message": "User unavailable",
		})
		return
	}

	respond(w, 200, map[string]any{
		"id":        id,
		"full_name": fullName,
		"email":     email,
		"role":      role,
	})
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("session_id"); err == nil {
		h.mu.Lock()
		delete(h.sessions, cookie.Value)
		h.mu.Unlock()
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "session_id",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   os.Getenv("COOKIE_SECURE") == "true",
		SameSite: http.SameSiteStrictMode,
	})

	respond(w, 200, map[string]string{
		"message": "Logout successful",
	})
}
