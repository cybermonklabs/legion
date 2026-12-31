//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
