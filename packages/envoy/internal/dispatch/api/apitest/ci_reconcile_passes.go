//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func OpenCIPass(t *testing.T, database *store.Store, instance string, startedAgo time.Duration) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into ci_reconcile_passes (instance, started_at)
		values ($1, now() - make_interval(secs => $2))
		returning id
	`, instance, startedAgo.Seconds()).Scan(&id); err != nil {
		t.Fatalf("seed an open CI reconcile pass: %v", err)
	}
	return id
}

func EndedCIPass(t *testing.T, database *store.Store, instance string, startedAgo time.Duration, outcome string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into ci_reconcile_passes (
			instance, started_at, ended_at, outcome,
			graphql_queries, graphql_points, rest_requests, rest_not_modified,
			heads_over_rest, records, heads, heads_known,
			cursor_repository, cursor_from, cursor_number, cursor_rest, cursor_counted)
		values ($1, now() - make_interval(secs => $2), now(), $3,
			7, 42, 3, 2, 1, 5, 20, 45, 'acme/widgets', 21, 23, true, true)
		returning id
	`, instance, startedAgo.Seconds(), outcome).Scan(&id); err != nil {
		t.Fatalf("seed an ended CI reconcile pass: %v", err)
	}
	return id
}

func SeedServerProcess(t *testing.T, database *store.Store, heartbeatAge time.Duration) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), now() - make_interval(secs => $1), $2, $3, $4)
		returning instance::text
	`, heartbeatAge.Seconds(), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("seed a server process: %v", err)
	}
	return instance
}

type CiPassView struct {
	ID        int64      `json:"id"`
	Instance  string     `json:"instance"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	State     string     `json:"state"`
	Counts    *struct {
		RESTRequests int `json:"rest_requests"`
		Records      int `json:"records"`
		Heads        int `json:"heads"`
		HeadsKnown   int `json:"heads_known"`
	} `json:"counts"`
}
