//go:build testhooks

package apitest

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RegisterQualifiedNeedFixtureProcess registers a live process at block schema schema. One below 25
// stands for a process that registered before the reader floor refused each of them, so this turns the
// floor off for its row.
func RegisterQualifiedNeedFixtureProcess(t *testing.T, database *store.Store, schema int) string {
	t.Helper()
	var instance string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		const floor = ` trigger server_processes_qualified_need_reader_floor`
		if _, err := tx.Exec(t.Context(), `alter table public.server_processes disable`+floor); err != nil {
			return err
		}
		if err := tx.QueryRow(t.Context(), `
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake, heartbeat_at)
			values (gen_random_uuid(), 'qualified-need-fixture', '', '{fingerprint}', $1, $1, '', false, $2, 1, clock_timestamp())
			returning instance::text`, schema, store.OwnerLockProtocol).Scan(&instance); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `alter table public.server_processes enable`+floor)
		return err
	}); err != nil {
		t.Fatalf("register fixture process at block schema %d: %v", schema, err)
	}
	return instance
}

func BeginQualifiedNeedFixtureActivation(t *testing.T, database *store.Store, want []string) string {
	t.Helper()
	RegisterQualifiedNeedFixtureProcess(t, database, 25)
	fence := uuid.NewString()
	var captured []string
	if err := database.Pool.QueryRow(t.Context(), `
		select public.begin_qualified_need_activation($1::uuid)::text[]`, fence).Scan(&captured); err != nil || captured == nil || !slices.Equal(captured, want) {
		t.Fatalf("begin fixture activation %s captured %v, want exactly %v (non-null): %v", fence, captured, want, err)
	}
	return fence
}

func FinishQualifiedNeedFixtureActivation(t *testing.T, database *store.Store, fence string, departed []string) {
	t.Helper()
	var activated bool
	if err := database.Pool.QueryRow(t.Context(), `
		select public.finish_qualified_need_activation($1::uuid, $2::text[]::uuid[])`, fence, departed).Scan(&activated); err != nil || !activated {
		t.Fatalf("certify departure of %v for fixture fence %s: activated=%t, err=%v", departed, fence, activated, err)
	}
}

func ActivateQualifiedNeedFixture(t *testing.T, database *store.Store) {
	t.Helper()
	departed := []string{}
	fence := BeginQualifiedNeedFixtureActivation(t, database, departed)
	FinishQualifiedNeedFixtureActivation(t, database, fence, departed)
}

func UseQualifiedNeedWriterSchema(t *testing.T, version int) {
	t.Helper()
	restore, err := pmdoc.UseManifestForTest(ManifestAsOf(t, version))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
}
