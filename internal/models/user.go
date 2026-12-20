package models

type User struct {
	ID           int64  `json:"id"`
	DepartmentID int64  `json:"department_id"`
	FullName     string `json:"full_name"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"`
	Role         string `json:"role"`
	IsActive     bool   `json:"is_active"`
}
