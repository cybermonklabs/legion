package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const actorOwnersVersion = 20261231031637

func TestTheActorOwnersMigrationKeepsOneLiveActorForEachOwnerAndItsWayBackDropsTheTable(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, actorOwnersVersion-1)
	before := schemaShape(t, st)
	if applied := migrateThrough(t, st, actorOwnersVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want one", applied)
	}
	insert := func(name, kind, key, state string) error {
		_, err := st.Pool().Exec(t.Context(), `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state)
			values ('legion-legion', $1, 'LEGION', $2, $3, 'legion-actor', $4)`, name, kind, key, state)
		return err
	}
	refused := func(what, constraint string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != constraint {
			t.Fatalf("%s = %v, want a unique violation (23505) of %s", what, err, constraint)
		}
	}
	if err := insert("legion-1-aaaaaaaa", "issue", "LEGION-1", "running"); err != nil {
		t.Fatalf("insert the first live actor of LEGION-1: %v", err)
	}
	refused("a second running actor of LEGION-1", "actor_owners_live", insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"))
	refused("a suspended second actor of LEGION-1", "actor_owners_live", insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "suspended"))
	if err := insert("controller-aaaaaaaa", "controller", "LEGION", "running"); err != nil {
		t.Fatalf("insert the controller actor of LEGION beside the actor of LEGION-1: %v", err)
	}
	execAll(t, st, `update actor_owners set intended_state = 'deleted' where actor_name = 'legion-1-aaaaaaaa'`)
	if err := insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"); err != nil {
		t.Fatalf("insert a new live actor of LEGION-1 once its first is intended deleted: %v", err)
	}
	refused("a third running actor of LEGION-1", "actor_owners_live", insert("legion-1-cccccccc", "issue", "LEGION-1", "running"))
	refused("the name of the first actor again", "actor_owners_pkey", insert("legion-1-aaaaaaaa", "issue", "LEGION-2", "running"))
	execAll(t, st, `update actor_owners set actor_uid = 'uid-1' where actor_name = 'legion-1-aaaaaaaa'`)
	_, err := st.Pool().Exec(t.Context(), `update actor_owners set actor_uid = 'uid-1' where actor_name = 'legion-1-bbbbbbbb'`)
	refused("the UID of the first actor on the second", "actor_owners_actor_uid_key", err)

	block := wayBackOf(t, actorOwnersVersion, "the release before the daemon owns Agent Substrate actors")
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.tables
		where table_schema = current_schema() and table_name = 'actor_owners'`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("after the way back the count of tables named actor_owners is %v, want 0", got)
	}
	if extra, missing := shapeDiff(schemaShape(t, st), before); len(extra) != 0 || len(missing) != 0 {
		t.Fatalf("after the way back the schema holds %q more and %q less than before the migration, want the same", extra, missing)
	}
	if applied := migrateThrough(t, st, actorOwnersVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want one", applied)
	}
}
