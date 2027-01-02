//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RegisterProcess(t *testing.T, database *store.Store, build string, ageSeconds float64) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, dashboard_build, signing_keys, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', now() - make_interval(secs => $2), $3, $4, $5)
		returning instance::text`, build, ageSeconds, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process on build %q: %v", build, err)
	}
	return instance
}

func PublishBuild(t *testing.T, database *store.Store, build, entry string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)`, build, entry, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish build %q: %v", build, err)
	}
}

func RegisterTestDashboard(t *testing.T, database *store.Store) {
	t.Helper()
	const build = "test-dashboard"
	PublishBuild(t, database, build, CurrentPageBuild)
	registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
		DashboardBuild: build, SigningKeys: []string{"fingerprint"},
		SchemaVersion: pmdoc.SchemaVersion(), SchemaCreatable: pmdoc.SchemaCreatable(),
	}, nil)
	if err != nil {
		t.Fatalf("register the test dashboard: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), processes.HeartbeatInterval)
		defer cancel()
		if err := registration.Deregister(ctx); err != nil {
			t.Errorf("deregister the test dashboard: %v", err)
		}
	})
}
