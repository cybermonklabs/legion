//go:build multiprocess

package main

// PROBE ONLY (INFRA-9347 frozen-publisher cause probe; never merged).

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// probeLockDump prints each advisory lock of the test's database, with the session that holds or
// waits for it.
func probeLockDump(t *testing.T, database *store.Store, when string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var text string
	err := database.Pool.QueryRow(ctx, `
		select coalesce(string_agg(format('pid=%s app=%s state=%s xact_age=%ss state_age=%ss wait=%s/%s lock=%s/%s/%s granted=%s query=%s',
			a.pid, coalesce(a.application_name, ''), coalesce(a.state, ''),
			round(coalesce(extract(epoch from now() - a.xact_start), -1)::numeric, 3),
			round(coalesce(extract(epoch from now() - a.state_change), -1)::numeric, 3),
			coalesce(a.wait_event_type, ''), coalesce(a.wait_event, ''),
			l.classid, l.objid, l.objsubid, l.granted,
			left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 400)), E'\n' order by l.granted desc, a.pid), 'none')
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and a.datname = current_database()`).Scan(&text)
	if err != nil {
		text = "read: " + err.Error()
	}
	fmt.Fprintf(os.Stderr, "PROBE LOCKS %s %s %s:\n%s\n", time.Now().UTC().Format("15:04:05.000"), t.Name(), when, text)
}

// probeOwed prints the count and age of the database's owed document settlements.
func probeOwed(t *testing.T, database *store.Store, when string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var owed int
	var oldest float64
	err := database.Pool.QueryRow(ctx, `
		select count(*), coalesce(extract(epoch from now() - min(marked_at)), 0)::float8 from doc_settlements_pending`).Scan(&owed, &oldest)
	fmt.Fprintf(os.Stderr, "PROBE OWED %s %s %s: %d owed, oldest %.3fs (%v)\n", time.Now().UTC().Format("15:04:05.000"), t.Name(), when, owed, oldest, err)
}
