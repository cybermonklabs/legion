package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const actorOwnerCreateRequestVersion = 20270102030745

// The migration gives each actor owner record a create request ID, an activation and volumes. The table still takes
// the insert of the release before, which names none of the new columns, so a daemon rolled back to that release
// still writes its records: the store, not the table, refuses a new record with no request ID (ReserveActorOwner).
// The migration applies beside an open record with neither a UID nor a request ID, a record with a request ID reads
// it back, and the way back drops the columns. Control: with the check the migration first had
// (actor_owners_create_request), the same insert of the release before is refused.
func TestTheActorOwnerCreateRequestMigrationTakesTheInsertOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, actorOwnerCreateRequestVersion-1)
	before := schemaShape(t, st)
	// The columns the release before writes (legion-v59.3.0, ReserveActorOwner): none this migration adds.
	releaseBefore := func(name, key string) error {
		_, err := st.Pool().Exec(t.Context(), `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state)
			values ('legion-legion', $1, 'LEGION', 'issue', $2, 'legion-actor', 'running')`, name, key)
		return err
	}
	if err := releaseBefore("legion-1-aaaaaaaa", "LEGION-1"); err != nil {
		t.Fatal(err)
	}
	if applied := migrateThrough(t, st, actorOwnerCreateRequestVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations beside an open record with no UID and no request ID, want one", applied)
	}
	if err := releaseBefore("legion-2-bbbbbbbb", "LEGION-2"); err != nil {
		t.Fatalf("the insert of the release before, after the migration = %v, want the record written", err)
	}
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, create_request_id)
		values ('legion-legion', 'legion-3-cccccccc', 'LEGION', 'issue', 'LEGION-3', 'legion-actor', 'running', '0B7C6F9E-4A61-4F0E-9C1E-2D2B8F7A9C10')`)
	if got := rowsAsText(t, st, `select actor_name || ' ' || coalesce(create_request_id::text, 'none') || ' ' || activation_uid || ' ' || cardinality(volumes)::text
		from actor_owners order by actor_name`); !slices.Equal(got, []string{
		"legion-1-aaaaaaaa none  0", "legion-2-bbbbbbbb none  0", "legion-3-cccccccc 0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10  0",
	}) {
		t.Fatalf("the records read %q, want no request ID on the two the release before wrote, the new record's request ID in "+
			"lowercase, and no activation and no volume", got)
	}

	execAll(t, st, `alter table actor_owners add constraint actor_owners_create_request
		check (actor_uid is not null or deleted_at is not null or create_request_id is not null) not valid`)
	var pgErr *pgconn.PgError
	if err := releaseBefore("legion-4-dddddddd", "LEGION-4"); !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "actor_owners_create_request" {
		t.Fatalf("control: the insert of the release before under actor_owners_create_request = %v, want a check violation (23514) of it", err)
	}
	execAll(t, st, `alter table actor_owners drop constraint actor_owners_create_request`)

	if err := runWayBack(t, st, wayBackOf(t, actorOwnerCreateRequestVersion, "the release before the owner record holds the create's request ID")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the schema after the way back is\n%q\nwant the schema before the migration\n%q", got, before)
	}
}
