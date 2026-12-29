package main

// PROBE ONLY (INFRA-9347 ReadAndEdit statement costs; never merged).

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// probePGStatements resets pg_stat_statements when called and prints, when the test ends, the
// statements by total execution time (every database of the server, nested statements included),
// and the functions by self time.
func probePGStatements(t *testing.T, url string) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT connect: %v\n", err)
		return
	}
	if _, err := conn.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT create extension: %v\n", err)
	}
	if _, err := conn.Exec(ctx, `select pg_stat_statements_reset()`); err != nil {
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT reset: %v\n", err)
	}
	if _, err := conn.Exec(ctx, `select pg_stat_reset()`); err != nil {
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT reset functions: %v\n", err)
	}
	began := time.Now()
	t.Cleanup(func() {
		defer conn.Close(ctx)
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT %s window %s\n", t.Name(), time.Since(began).Round(time.Millisecond))
		var total float64
		var calls int64
		_ = conn.QueryRow(ctx, `select coalesce(sum(total_exec_time), 0), coalesce(sum(calls), 0) from pg_stat_statements where toplevel`).Scan(&total, &calls)
		fmt.Fprintf(os.Stderr, "PROBE PGSTAT toplevel total_exec_ms=%.0f calls=%d\n", total, calls)
		for _, q := range []struct{ label, sql string }{
			{"top", `select toplevel, calls, total_exec_time, rows, shared_blks_hit + shared_blks_read, left(regexp_replace(query, '\s+', ' ', 'g'), 400)
				from pg_stat_statements order by total_exec_time desc limit 60`},
			{"calls", `select toplevel, calls, total_exec_time, rows, shared_blks_hit + shared_blks_read, left(regexp_replace(query, '\s+', ' ', 'g'), 400)
				from pg_stat_statements order by calls desc limit 30`},
		} {
			rows, err := conn.Query(ctx, q.sql)
			if err != nil {
				fmt.Fprintf(os.Stderr, "PROBE PGSTAT %s: %v\n", q.label, err)
				continue
			}
			for rows.Next() {
				var top bool
				var n, r, blocks int64
				var ms float64
				var text string
				if rows.Scan(&top, &n, &ms, &r, &blocks, &text) == nil {
					fmt.Fprintf(os.Stderr, "PROBE PGSTAT %s top=%v calls=%d ms=%.0f mean=%.2f rows=%d blocks=%d | %s\n", q.label, top, n, ms, ms/float64(max(n, 1)), r, blocks, text)
				}
			}
			rows.Close()
		}
		rows, err := conn.Query(ctx, `select schemaname || '.' || funcname, calls, total_time, self_time from pg_stat_user_functions order by self_time desc limit 30`)
		if err == nil {
			for rows.Next() {
				var name string
				var n int64
				var totalMS, selfMS float64
				if rows.Scan(&name, &n, &totalMS, &selfMS) == nil {
					fmt.Fprintf(os.Stderr, "PROBE PGSTAT func %s calls=%d total_ms=%.0f self_ms=%.0f\n", name, n, totalMS, selfMS)
				}
			}
			rows.Close()
		}
	})
}
