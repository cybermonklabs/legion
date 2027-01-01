package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestViewsAddNoListenConnection reads the LISTEN sessions of one process from Postgres's own list of
// connections, before and after a page opens fifty views of issues: the views add none. The process
// runs alone on its database, and a session is known by its last statement, a LISTEN or the ping
// that a listener sends while nothing arrives.
func TestViewsAddNoListenConnection(t *testing.T) {
	t.Parallel()
	pair := newPair(t)
	issues := legiontest.Seed(t, pair.database.Pool, legiontest.Spec{Trees: 10}).Keys
	process := pair.startProcess(t, nil)
	process.waitHealthy(t)
	listening := func() (sessions int) {
		t.Helper()
		if err := pair.database.Pool.QueryRow(testwait.Context(t), `
			select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and (query ilike 'listen %' or query = '-- ping')
		`).Scan(&sessions); err != nil {
			t.Fatalf("read the LISTEN sessions: %v", err)
		}
		return sessions
	}
	const beforeViews = 3
	testwait.Until(t, "the process to hold the LISTEN sessions of its listener, its outbox and its test hooks", func() (int, bool) {
		sessions := listening()
		return sessions, sessions == beforeViews
	})

	live := process.openLiveFrames(t)
	views := make([]map[string]any, 50)
	for n := range views {
		views[n] = map[string]any{"kind": "legion_issue", "issue": issues[n]}
	}
	subscribeViews(t, live, views)
	if after := listening(); after != beforeViews {
		t.Fatalf("the process holds %d LISTEN sessions with %d views open, want the %d it held before", after, len(views), beforeViews)
	}
}
