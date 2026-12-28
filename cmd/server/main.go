package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/KirillSerge/meeting-assistant/internal/handlers"
	"github.com/KirillSerge/meeting-assistant/internal/repository"
	"github.com/joho/godotenv"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("Using environment variables")
	}

	db, err := repository.NewPostgres()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	log.Println("PostgreSQL connected successfully")

	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		http.ServeFile(w, r, "web/index.html")
	})

	auth := handlers.NewAuthHandler(db)

	auth.StartNotificationWorker()

	mux.HandleFunc("POST /api/auth/login", auth.Login)
	mux.HandleFunc("GET /api/auth/me", auth.Me)

	mux.HandleFunc("POST /api/auth/logout", auth.Logout)

	mux.HandleFunc(
		"POST /api/meetings",
		auth.RequireRole("manager", auth.CreateMeeting),
	)

	mux.HandleFunc(
		"GET /api/meetings",
		auth.RequireRole("manager", auth.GetMeetings),
	)

	mux.HandleFunc(
		"POST /api/meetings/{id}/analyze",
		auth.RequireRole("manager", auth.AnalyzeMeeting),
	)

	mux.HandleFunc(
		"GET /api/users",
		auth.RequireRole("admin", auth.GetUsers),
	)

	mux.HandleFunc(
		"GET /api/meetings/{id}/protocol",
		auth.RequireRole("manager", auth.GetProtocol),
	)

	mux.HandleFunc(
		"PUT /api/protocols/{id}",
		auth.RequireRole("manager", auth.UpdateProtocol),
	)

	mux.HandleFunc(
		"POST /api/users",
		auth.RequireRole("admin", auth.CreateUser),
	)

	mux.HandleFunc(
		"POST /api/protocols/{id}/approve",
		auth.RequireRole("manager", auth.ApproveProtocol),
	)

	mux.HandleFunc(
		"GET /api/protocols/{id}/download",
		auth.RequireRole("manager", auth.DownloadProtocol),
	)

	mux.HandleFunc("GET /api/health",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(
				"Content-Type", "application/json",
			)

			ctx, cancel := context.WithTimeout(
				r.Context(), 3*time.Second,
			)
			defer cancel()

			if err := db.Ping(ctx); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)

				json.NewEncoder(w).Encode(map[string]string{
					"service":  "Meeting Assistant",
					"status":   "error",
					"database": "unavailable",
				})
				return
			}

			json.NewEncoder(w).Encode(map[string]string{
				"service":  "Meeting Assistant",
				"status":   "ok",
				"database": "connected",
			})
		})

	// Swagger UI uses the same origin as the REST API.
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, "openapi.yaml")
	})
	mux.Handle("GET /swagger/", http.StripPrefix("/swagger/", http.FileServer(http.Dir("web/swagger"))))

	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Println("Meeting Assistant started on port 8080")
	log.Fatal(server.ListenAndServe())
}
