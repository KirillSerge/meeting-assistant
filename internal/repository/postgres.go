package repository

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func NewPostgres() (*pgxpool.Pool, error) {
	ctx, cancel := context.WithTimeout(
		context.Background(), 5*time.Second,
	)
	defer cancel()

	dsn := &url.URL{
		Scheme: "postgres",
		User: url.UserPassword(
			os.Getenv("POSTGRES_USER"),
			os.Getenv("POSTGRES_PASSWORD"),
		),
		Host: net.JoinHostPort(
			os.Getenv("POSTGRES_HOST"),
			os.Getenv("POSTGRES_PORT"),
		),
		Path: "/" + os.Getenv("POSTGRES_DB"),
	}

	query := dsn.Query()
	query.Set("sslmode", os.Getenv("POSTGRES_SSLMODE"))
	dsn.RawQuery = query.Encode()

	pool, err := pgxpool.New(ctx, dsn.String())
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database unavailable: %w", err)
	}

	return pool, nil
}
