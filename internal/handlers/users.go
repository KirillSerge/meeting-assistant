package handlers

import (
	"encoding/json"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

type UserInfo struct {
	ID           int64  `json:"id"`
	DepartmentID int64  `json:"department_id"`
	FullName     string `json:"full_name"`
	Email        string `json:"email"`
	Role         string `json:"role"`
	IsActive     bool   `json:"is_active"`
}

func (h *AuthHandler) GetUsers(
	w http.ResponseWriter,
	r *http.Request,
) {
	rows, err := h.db.Query(r.Context(), `
        SELECT id, department_id, full_name,
               email, role, is_active
        FROM users
        ORDER BY id
    `)

	if err != nil {
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	defer rows.Close()

	users := make([]UserInfo, 0)

	for rows.Next() {
		var user UserInfo

		err := rows.Scan(
			&user.ID,
			&user.DepartmentID,
			&user.FullName,
			&user.Email,
			&user.Role,
			&user.IsActive,
		)

		if err != nil {
			respond(w, 500, map[string]string{
				"message": "Read error",
			})
			return
		}

		users = append(users, user)
	}

	if rows.Err() != nil {
		respond(w, 500, map[string]string{
			"message": "Database error",
		})
		return
	}

	respond(w, 200, users)
}

func (h *AuthHandler) CreateUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req struct {
		DepartmentID int64  `json:"department_id"`
		FullName     string `json:"full_name"`
		Email        string `json:"email"`
		Password     string `json:"password"`
		Role         string `json:"role"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8192)

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respond(w, 400, map[string]string{
			"message": "Invalid request",
		})
		return
	}

	req.FullName = strings.TrimSpace(req.FullName)
	req.Email = strings.TrimSpace(req.Email)

	if req.FullName == "" || req.Email == "" ||
		req.DepartmentID <= 0 ||
		len(req.Password) < 15 ||
		len(req.Password) > 72 {

		respond(w, 400, map[string]string{
			"message": "Invalid user data",
		})
		return
	}

	if req.Role != "employee" && req.Role != "manager" {
		respond(w, 400, map[string]string{
			"message": "Invalid role",
		})
		return
	}

	hash, err := bcrypt.GenerateFromPassword(
		[]byte(req.Password),
		12,
	)

	if err != nil {
		respond(w, 500, map[string]string{
			"message": "Password hashing error",
		})
		return
	}

	var id int64

	err = h.db.QueryRow(r.Context(), `
        INSERT INTO users (
            department_id,
            full_name,
            email,
            password_hash,
            role
        )
        VALUES ($1, $2, $3, $4, $5)
        RETURNING id
    `,
		req.DepartmentID,
		req.FullName,
		req.Email,
		string(hash),
		req.Role,
	).Scan(&id)

	if err != nil {
		respond(w, 400, map[string]string{
			"message": "Unable to create user",
		})
		return
	}

	respond(w, 201, map[string]any{
		"message": "User created successfully",
		"id":      id,
		"role":    req.Role,
	})
}
