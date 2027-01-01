//go:build twobuild

package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func queuedBackend(t *testing.T, database *store.Store, holder pgx.Tx, applications []string, statement *regexp.Regexp, except ...uint32) (uint32, string) {
	t.Helper()
	ctx := context.Background()
	type backend struct {
		PID   uint32
		Query string
	}
	var found backend
	testwait.Until(t, fmt.Sprintf("a backend of %v that runs a statement matching %s, PIDs %v aside, to queue behind the lock the test holds", applications, statement, except), func() ([]backend, bool) {
		rows, err := database.Pool.Query(ctx, `
			select pid, query from pg_stat_activity
			where datname = current_database() and split_part(application_name, ' ', 1) = any($1) and `+lockwaittest.Waiting, applications)
		if err != nil {
			t.Fatal(err)
		}
		backends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backend])
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range backends {
			if slices.Contains(except, candidate.PID) || !statement.MatchString(candidate.Query) {
				continue
			}
			if queued, err := storetest.QueuedBehind(ctx, holder, candidate.PID); err != nil {
				t.Fatal(err)
			} else if queued {
				found = candidate
				return backends, true
			}
		}
		return backends, false
	})
	return found.PID, found.Query
}

func holdInTransaction(t *testing.T, database *store.Store, statement string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction for %q: %v", statement, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return holder
}

func release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end the transaction that holds the lock: %v", err)
	}
}
