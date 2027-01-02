//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

func startReplacesSessions(ctx context.Context, store string) (string, error) {
	u, err := url.Parse(store)
	if err != nil || u.Host == "" || strings.TrimPrefix(u.Path, "/") == "" {
		return "", errors.New("the store's DSN is no postgres:// URL with a host and a database")
	}
	database := strings.TrimPrefix(u.Path, "/") + "_sessions"
	u.Path = "/" + database
	conn, err := pgx.Connect(ctx, store)
	if err != nil {
		return "", fmt.Errorf("connect to the store: %w", err)
	}
	defer conn.Close(ctx)
	var made bool
	if err := conn.QueryRow(ctx, `select exists (select 1 from pg_database where datname = $1)`, database).Scan(&made); err != nil {
		return "", fmt.Errorf("look for the database %s: %w", database, err)
	}
	if !made {
		if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{database}.Sanitize()); err != nil {
			return "", fmt.Errorf("create the database %s: %w", database, err)
		}
	}
	sessions, err := ompsessions.ConnectURL(ctx, u.String())
	if err != nil {
		return "", fmt.Errorf("connect to the session store: %w", err)
	}
	defer func() { _ = sessions.Close(ctx) }()
	return u.String(), ompsessions.CreateTables(ctx, sessions)
}

func dropStartReplacesSessions(ctx context.Context, store, sessions string) error {
	u, err := url.Parse(sessions)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, store)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "drop database if exists "+pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize()+" with (force)")
	return err
}

func startReplacesRelay(t *testing.T, listener net.Listener, target string) {
	t.Helper()
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer server.Close()
				done := make(chan struct{}, 2)
				for _, way := range [][2]net.Conn{{client, server}, {server, client}} {
					go func() {
						_, _ = io.Copy(way[0], way[1])
						done <- struct{}{}
					}()
				}
				<-done
			}()
		}
	}()
}

func startReplacesThrough(dsn, address string) (through, target string, err error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", "", err
	}
	target = u.Host
	if u.Port() == "" {
		target = net.JoinHostPort(u.Hostname(), "5432")
	}
	u.Host = address
	query := u.Query()
	if query.Get("sslmode") == "" {
		query.Set("sslmode", "disable")
	}
	u.RawQuery = query.Encode()
	return u.String(), target, nil
}
