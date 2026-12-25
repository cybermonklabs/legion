package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func diagnostic9444TestPhase(t testing.TB, phase string) {
	fields := map[string]any{"phase": phase, "test": t.Name()}
	if end, ok := testwait.GiveUpAt(t); ok {
		fields["give_up_at"] = end.UTC().Format(time.RFC3339Nano)
		fields["remaining_ns"] = time.Until(end).Nanoseconds()
	}
	diagnostic9444Record("test_phase", fields)
}

func diagnostic9444Postgres() func() {
	if diagnostic9444State.file == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		config, err := pgx.ParseConfig(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
		if err != nil {
			diagnostic9444Record("postgres_unavailable", map[string]any{"probe": "parse test server URL"})
			return
		}
		config.Database = "postgres"
		config.RuntimeParams["application_name"] = "diagnostic9444-observer"
		config.RuntimeParams["default_transaction_read_only"] = "on"
		config.RuntimeParams["statement_timeout"] = "500ms"
		config.ConnectTimeout = time.Second
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			diagnostic9444Record("postgres_unavailable", map[string]any{"probe": "connect isolated test server"})
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			queryCtx, stop := context.WithTimeout(ctx, 750*time.Millisecond)
			var body []byte
			err := conn.QueryRow(queryCtx, `select jsonb_build_object(
				'at', clock_timestamp(),
				'activity', coalesce((select jsonb_agg(jsonb_build_object(
					'pid', pid, 'database', datname, 'application', application_name,
					'state', state, 'wait_type', wait_event_type, 'wait_event', wait_event,
					'backend_type', backend_type,
					'query_age_s', extract(epoch from clock_timestamp() - query_start),
					'transaction_age_s', extract(epoch from clock_timestamp() - xact_start),
					'blockers', case when wait_event_type = 'Lock' then pg_blocking_pids(pid) else '{}'::int[] end,
					'query', left(regexp_replace(query, '''([^'']|'''')*''', '?', 'g'), 1000)))
					from pg_stat_activity where pid <> pg_backend_pid()), '[]'::jsonb),
				'waiting_locks', coalesce((select jsonb_agg(jsonb_build_object(
					'pid', pid, 'type', locktype, 'mode', mode, 'database', database,
					'relation', relation, 'transaction', transactionid, 'class', classid,
					'object', objid, 'granted', granted, 'wait_start', waitstart))
					from pg_locks where not granted), '[]'::jsonb))`).Scan(&body)
			stop()
			if err != nil {
				diagnostic9444Record("postgres_sample_unavailable", map[string]any{"probe": "activity and lock snapshot", "context_done": ctx.Err() != nil})
			} else {
				diagnostic9444Record("postgres_sample", map[string]any{"snapshot": json.RawMessage(body)})
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
