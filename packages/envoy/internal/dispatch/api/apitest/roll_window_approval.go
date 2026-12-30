//go:build testhooks

package apitest

import (
	"context"
	"net/http"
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

func RequireCarriedTo(t *testing.T, handler http.Handler, artifactID string, from, number int, what string) {
	t.Helper()
	read := ReadApproval(t, handler, artifactID)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.CarriesVersion == nil || *read.Approval.CarriesVersion != from {
		t.Fatalf("%s: the spec's approval = %s, want approved by alice at version %d, carrying version %d",
			what, DescribeApproval(read), number, from)
	}
}
