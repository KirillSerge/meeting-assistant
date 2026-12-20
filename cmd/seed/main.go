package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/joho/godotenv"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"

	"github.com/KirillSerge/meeting-assistant/internal/repository"
)

func main() {
	_ = godotenv.Load()

	db, err := repository.NewPostgres()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	fmt.Print("Enter administrator password: ")

	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()

	if err != nil {
		log.Fatal(err)
	}

	if len(password) < 15 || len(password) > 72 {
		log.Fatal("Password must contain 15-72 bytes")
	}

	hash, err := bcrypt.GenerateFromPassword(password, 12)
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(), 10*time.Second,
	)
	defer cancel()

	tx, err := db.Begin(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer tx.Rollback(ctx)

	var departmentID int64

	err = tx.QueryRow(ctx, `
        INSERT INTO departments (name)
        VALUES ('Администрация')
        ON CONFLICT (name)
        DO UPDATE SET name = EXCLUDED.name
        RETURNING id
    `).Scan(&departmentID)

	if err != nil {
		log.Fatal(err)
	}

	result, err := tx.Exec(ctx, `
        INSERT INTO users
        (department_id, full_name, email,
         password_hash, role, is_active)
        VALUES ($1, $2, $3, $4, 'admin', TRUE)
      	ON CONFLICT (email) DO NOTHING
    `,
		departmentID,
		"Администратор",
		"admin@example.com",
		string(hash),
	)

	if err != nil {
		log.Fatal(err)
	}

	if err := tx.Commit(ctx); err != nil {
		log.Fatal(err)
	}

	if result.RowsAffected() == 0 {
		log.Println("Administrator already exists")
		return
	}

	log.Println("Administrator created successfully")
}
