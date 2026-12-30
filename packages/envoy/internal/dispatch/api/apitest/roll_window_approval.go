//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RegisterTwoBuilds(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $2, now() + interval '1 hour', $5),
		       (gen_random_uuid(), 'this-release', $3, $4, now() + interval '1 hour', $5)
	`, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process of each of two builds: %v", err)
	}
}

func WhileTheReleaseBeforeServes(t *testing.T, database *store.Store, write func()) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $2, now() + interval '1 hour', $3) returning instance::text
	`, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process of the release before: %v", err)
	}
	write()
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("remove the release before's process: %v", err)
	}
}
