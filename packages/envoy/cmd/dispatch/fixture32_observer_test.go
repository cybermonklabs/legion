package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func fixture32ObserveFromStart(t *testing.T) func() {
	t.Helper()
	root, err := twoBuildEvidenceRoot()
	if err != nil || root == "" {
		t.Fatalf("fixture32 observer needs its retained output directory: root=%q error=%v", root, err)
	}
	file, err := os.Create(filepath.Join(root, "fixture32-cold-start.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	testName := t.Name()
	emit := func(row map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		row["wall"] = time.Now().UTC().Format(time.RFC3339Nano)
		row["test"] = testName
		if err := json.NewEncoder(file).Encode(row); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "fixture32 observer write: %v\n", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	dsn := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if variable := os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM"); variable != "" && os.Getenv(variable) != "" {
		dsn = os.Getenv(variable)
	}
	emit(map[string]any{"boundary": "observer before first fixture", "database_url_present": dsn != ""})
	go func() {
		defer close(done)
		var conn *pgx.Conn
		defer func() {
			if conn != nil {
				closed, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				_ = conn.Close(closed)
			}
		}()
		for {
			began := time.Now()
			row := map[string]any{"boundary": "sample"}
			resource := map[string]string{}
			for _, name := range []string{"cpu.stat", "cpu.pressure", "memory.current", "memory.peak", "memory.events", "memory.events.local", "memory.pressure", "memory.stat", "io.pressure"} {
				if raw, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", name)); err == nil {
					resource[name] = string(raw)
				}
			}
			queryCtx, stop := context.WithTimeout(ctx, time.Second)
			if conn == nil && dsn != "" {
				var connErr error
				conn, connErr = pgx.Connect(queryCtx, dsn)
				if connErr != nil {
					row["sql_connect_error"] = connErr.Error()
				}
			}
			if conn != nil {
				var raw []byte
				queryErr := conn.QueryRow(queryCtx, `select coalesce(json_agg(json_build_object(
 					'pid', pid, 'database', datname, 'application', application_name,
 					'state', state, 'wait_type', wait_event_type, 'wait', wait_event,
 					'backend_start', backend_start, 'transaction_start', xact_start,
 					'query_start', query_start, 'blockers', pg_blocking_pids(pid),
 					'query', left(query, 2000))), '[]'::json)
 					from pg_stat_activity where pid <> pg_backend_pid() and backend_type = 'client backend'`).Scan(&raw)
				if queryErr != nil {
					row["sql_query_error"] = queryErr.Error()
				} else {
					row["activity"] = json.RawMessage(raw)
				}
			}
			stop()
			row["elapsed_ns"] = time.Since(began).Nanoseconds()
			emit(row)
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
		emit(map[string]any{"boundary": "observer after test body"})
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}
}
