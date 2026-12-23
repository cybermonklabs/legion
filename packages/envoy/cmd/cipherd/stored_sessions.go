package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/metrics"
)

var storedSessionColumns = []struct{ table, column string }{
	{"enrollments", "session_id"},
	{"requests", "session_id"},
	{"oauth_session_bindings", "session"},
	{"oauth_pod_sessions", "session"},
	{"pod_session_registrars", "session_name"},
	{"result_grants", "session"},
	{"approve_grants", "session"},
}

// Count each distinct non-empty name once per column. The same invalid name in two columns
// requires two storage fixes, so it counts twice.
func countUnusableStoredSessions(ctx context.Context, db *pgxpool.Pool) (int, error) {
	count := 0
	for _, c := range storedSessionColumns {
		rows, err := db.Query(ctx, fmt.Sprintf(`select distinct %[2]s from %[1]s where %[2]s is not null and %[2]s <> ''`, c.table, c.column))
		if err != nil {
			return 0, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return 0, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
			}
			if !exchange.ValidStoredSession(name) {
				count++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
	}
	return count, nil
}

const unusableStoredSessionsMessage = "broker: stored session names the session rule refuses"

// A slow or failed census must not delay broker startup or publish a zero it did not read.
func logUnusableStoredSessions(ctx context.Context, db *pgxpool.Pool, registry *metrics.Registry, log *slog.Logger) {
	// One word holds both the count and whether it was read (-1 until then), so a scrape never
	// pairs a count of before the read with the mark of after it.
	var value atomic.Int64
	value.Store(-1)
	registry.NewOptionalGaugeFunc("broker_unusable_stored_session_names",
		"Stored session names the session rule (exchange.ValidStoredSession) refuses, counted once at start; no sample until counted.",
		func() (int64, bool) {
			n := value.Load()
			return n, n >= 0
		})
	go func() {
		reading, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		n, err := countUnusableStoredSessions(reading, db)
		if err != nil {
			log.Warn("broker: the stored session names the session rule refuses could not be counted", "error", err)
			return
		}
		log.Info(unusableStoredSessionsMessage, "count", n)
		value.Store(int64(n))
	}()
}
