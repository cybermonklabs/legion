package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const actorOwnersVersion = 20261231153345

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
	execAll(t, st, `update actor_owners set intended_state = 'deleted', delete_reason = 'cleanup' where actor_name = 'legion-1-aaaaaaaa'`)
	refused("a new actor of LEGION-1 while its first is intended deleted and not recorded gone", "actor_owners_live",
		insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"))
	execAll(t, st, `update actor_owners set deleted_at = clock_timestamp() where actor_name = 'legion-1-aaaaaaaa'`)
	if err := insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"); err != nil {
		t.Fatalf("insert a new live actor of LEGION-1 once its first is recorded gone: %v", err)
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

// Each rule of actor_owners that the store keeps is also a constraint of the table, so plain SQL cannot break it. Each
// subtest writes a row that breaks one rule and wants Postgres to refuse it with that rule's constraint, and writes
// the nearest row that keeps the rule, which Postgres must take.
func TestTheActorOwnersTableRefusesARowThatBreaksARule(t *testing.T) {
	t.Parallel()
	const columns = `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, delete_reason,
		deleted_at, actor_uid) values `
	for _, rule := range []struct {
		name, constraint, broken, kept string
	}{
		{"a controller's key is its project", "actor_owners_controller_key",
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'OTHER', 'legion-actor', 'running', '', null, null)`,
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'TEST', 'legion-actor', 'running', '', null, null)`},
		{"a project is in capitals", "actor_owners_project_check",
			`('legion-test', 'controller-aaaaaaaa', 'test', 'controller', 'test', 'legion-actor', 'running', '', null, null)`,
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'TEST', 'legion-actor', 'running', '', null, null)`},
		{"a record intended deleted holds a reason", "actor_owners_reason_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', '', null, null)`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'cleanup', null, null)`},
		{"a reason belongs to a record intended deleted", "actor_owners_reason_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'suspended', 'rescued', null, null)`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'suspended', '', null, null)`},
		{"only a record intended deleted is closed", "actor_owners_closed_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', clock_timestamp(), null)`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', clock_timestamp(), null)`},
		{"an actor UID is never empty", "actor_owners_uid_not_empty",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, '')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, 'uid-1')`},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			_, err := st.Pool().Exec(t.Context(), columns+rule.broken)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != rule.constraint {
				t.Fatalf("a row that breaks the rule = %v, want a check violation (23514) of %s", err, rule.constraint)
			}
			if _, err := st.Pool().Exec(t.Context(), columns+rule.kept); err != nil {
				t.Fatalf("the row that keeps the rule = %v, want it written", err)
			}
		})
	}
}
