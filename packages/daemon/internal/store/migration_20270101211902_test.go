package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const actorOwnerCreateRequestVersion = 20270101211902

// The migration gives each actor owner record a create request ID, an activation and volumes. It refuses while an open
// record holds neither a UID nor a request ID, whose create no owner could send again with its own ID, and changes
// nothing then. Once applied, an open record with neither is refused, a record with a request ID reads it back, and
// the way back drops the columns. Control: the migration without actor_owners_create_request applies beside the open
// record with neither, and the insert with neither goes through.
func TestTheActorOwnerCreateRequestMigrationKeepsARequestIDOnEachRecordWithNoUID(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, actorOwnerCreateRequestVersion-1)
	before := schemaShape(t, st)
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state)
		values ('legion-legion', 'legion-1-aaaaaaaa', 'LEGION', 'issue', 'LEGION-1', 'legion-actor', 'running')`)
	checkViolation := func(what string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "actor_owners_create_request" {
			t.Fatalf("%s = %v, want a check violation (23514) of actor_owners_create_request", what, err)
		}
	}
	_, err := st.pool.pg.Migrate(t.Context(), migrationsThrough(t, actorOwnerCreateRequestVersion))
	checkViolation("the migration beside an open record with no UID and no request ID", err)
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the refused migration changed the schema:\n%q\nwant\n%q", got, before)
	}

	execAll(t, st, `update actor_owners set intended_state = 'deleted', delete_reason = 'unbound', deleted_at = clock_timestamp()
		where actor_name = 'legion-1-aaaaaaaa'`)
	if applied := migrateThrough(t, st, actorOwnerCreateRequestVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations once no open record lacks both, want one", applied)
	}
	_, err = st.Pool().Exec(t.Context(), `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state)
		values ('legion-legion', 'legion-1-bbbbbbbb', 'LEGION', 'issue', 'LEGION-1', 'legion-actor', 'running')`)
	checkViolation("a new open record with no UID and no request ID", err)
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, create_request_id)
		values ('legion-legion', 'legion-1-cccccccc', 'LEGION', 'issue', 'LEGION-1', 'legion-actor', 'running', '0B7C6F9E-4A61-4F0E-9C1E-2D2B8F7A9C10')`)
	if got := rowsAsText(t, st, `select create_request_id::text || ' ' || activation_uid || ' ' || cardinality(volumes)::text
		from actor_owners where actor_name = 'legion-1-cccccccc'`); !slices.Equal(got, []string{"0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10  0"}) {
		t.Fatalf("the new record reads %q, want its request ID in lowercase, no activation and no volume", got)
	}

	if err := runWayBack(t, st, wayBackOf(t, actorOwnerCreateRequestVersion, "the release before the owner record holds the create's request ID")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the schema after the way back is\n%q\nwant the schema before the migration\n%q", got, before)
	}
}
