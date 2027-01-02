package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const actorOwnersVersion = 20270101090740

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
	// The daemon binds a UID only to a live row: bind the first actor's, and then record it intended deleted and gone.
	execAll(t, st, `update actor_owners set actor_uid = 'uid-1' where actor_name = 'legion-1-aaaaaaaa'`)
	execAll(t, st, `update actor_owners set intended_state = 'deleted', delete_reason = 'cleanup' where actor_name = 'legion-1-aaaaaaaa'`)
	refused("a new actor of LEGION-1 while its first is intended deleted and not recorded gone", "actor_owners_live",
		insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"))
	execAll(t, st, `update actor_owners set deleted_at = clock_timestamp() where actor_name = 'legion-1-aaaaaaaa'`)
	if err := insert("legion-1-bbbbbbbb", "issue", "LEGION-1", "running"); err != nil {
		t.Fatalf("insert a new live actor of LEGION-1 once its first is recorded gone: %v", err)
	}
	refused("a third running actor of LEGION-1", "actor_owners_live", insert("legion-1-cccccccc", "issue", "LEGION-1", "running"))
	refused("the name of the first actor again", "actor_owners_pkey", insert("legion-1-aaaaaaaa", "issue", "LEGION-2", "running"))
	_, err := st.Pool().Exec(t.Context(), `update actor_owners set actor_uid = 'uid-1' where actor_name = 'legion-1-bbbbbbbb'`)
	refused("the UID of the first actor on the second", "actor_owners_actor_uid_key", err)

	// The way back refuses while a live row stands: the controller's actor, intended deleted and not recorded gone,
	// the second actor of LEGION-1, whose UID the daemon never recorded, and the actor of LEGION-2, which CreateActor
	// never made. The refusal changes nothing.
	execAll(t, st, `update actor_owners set actor_uid = 'uid-c', intended_state = 'deleted', delete_reason = 'cleanup' where actor_name = 'controller-aaaaaaaa'`)
	if err := insert("legion-2-aaaaaaaa", "issue", "LEGION-2", "running"); err != nil {
		t.Fatalf("insert the actor of LEGION-2: %v", err)
	}
	block := wayBackOf(t, actorOwnersVersion, "the release before the daemon owns Agent Substrate actors")
	if err := runWayBack(t, st, block); err == nil || !strings.Contains(err.Error(), "actor_owners holds a live row") {
		t.Fatalf("the way back while three rows are live = %v, want its refusal", err)
	}
	if got := rowsAsText(t, st, `select actor_name from actor_owners where deleted_at is null order by actor_name`); !slices.Equal(got,
		[]string{"controller-aaaaaaaa", "legion-1-bbbbbbbb", "legion-2-aaaaaaaa"}) {
		t.Fatalf("the live rows after the refused way back are %q, want the three that were live", got)
	}

	// The operator closes each row with the statements of the header, once its actor is gone. A statement picks its row
	// by the atespace, the name and the UID: a row of the atespace legion-other with the name of a row that the operator
	// closes stays open, and a close of the controller's row with a UID that the row does not hold changes no row.
	deleted, unbound := closeStatements(t)
	closeRow := func(statement, atespace, name, uid string) (int64, string, error) {
		statement = strings.NewReplacer("<atespace>", atespace, "<actor_name>", name, "<uid>", uid).Replace(statement)
		tag, err := st.Pool().Exec(t.Context(), statement)
		return tag.RowsAffected(), statement, err
	}
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state)
		values ('legion-other', 'legion-1-bbbbbbbb', 'OTHER', 'issue', 'OTHER-1', 'legion-actor', 'running'),
			('legion-other', 'legion-2-aaaaaaaa', 'OTHER', 'issue', 'OTHER-2', 'legion-actor', 'running')`)
	if changed, statement, err := closeRow(deleted, "legion-legion", "controller-aaaaaaaa", "uid-x"); err != nil || changed != 0 {
		t.Fatalf("the header's close of controller-aaaaaaaa with the UID uid-x, which its row does not hold, changed %d rows, %v; want none: %s",
			changed, err, statement)
	}
	// The controller's actor closes by the UID its row holds, the second actor of LEGION-1 by the UID that GetActor
	// found, and the actor of LEGION-2, which GetActor did not find, as unbound.
	for _, row := range []struct{ statement, name, uid string }{
		{deleted, "controller-aaaaaaaa", "uid-c"},
		{deleted, "legion-1-bbbbbbbb", "uid-b"},
		{unbound, "legion-2-aaaaaaaa", ""},
	} {
		if changed, statement, err := closeRow(row.statement, "legion-legion", row.name, row.uid); err != nil || changed != 1 {
			t.Fatalf("the header's close of %s changed %d rows, %v; want one: %s", row.name, changed, err, statement)
		}
	}
	if got := rowsAsText(t, st, `select atespace || ' ' || actor_name || ' ' || coalesce(actor_uid, 'no-uid') || ' ' ||
		coalesce(nullif(delete_reason, ''), 'no-reason') || ' ' || (deleted_at is not null) from actor_owners order by atespace, actor_name`); !slices.Equal(got, []string{
		"legion-legion controller-aaaaaaaa uid-c cleanup true", "legion-legion legion-1-aaaaaaaa uid-1 cleanup true",
		"legion-legion legion-1-bbbbbbbb uid-b rescued true", "legion-legion legion-2-aaaaaaaa no-uid unbound true",
		"legion-other legion-1-bbbbbbbb no-uid no-reason false", "legion-other legion-2-aaaaaaaa no-uid no-reason false"}) {
		t.Fatalf("the rows after the header's closes are %q, want each row of legion-legion closed, with its UID and its reason, and each row of legion-other open", got)
	}
	// The actors of legion-other were never made: their rows close as unbound, and then no row is live.
	for _, name := range []string{"legion-1-bbbbbbbb", "legion-2-aaaaaaaa"} {
		if changed, statement, err := closeRow(unbound, "legion-other", name, ""); err != nil || changed != 1 {
			t.Fatalf("the header's close of %s of legion-other changed %d rows, %v; want one: %s", name, changed, err, statement)
		}
	}
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("run the way back once every row is closed: %v", err)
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

// closeStatements reads the two statements that the header of the actor_owners migration gives the operator to close a
// row before the way back: the close of a row whose actor the operator deleted, and the close of a row whose actor
// CreateActor never made.
func closeStatements(t *testing.T) (deleted, unbound string) {
	t.Helper()
	name, lines := headerLines(t)
	for _, statement := range lines {
		switch {
		case !strings.HasPrefix(statement, "update actor_owners "):
		case strings.Contains(statement, "'unbound'"):
			unbound = statement
		default:
			deleted = statement
		}
	}
	if deleted == "" || unbound == "" {
		t.Fatalf("the header of %s gives the close of a deleted actor's row %q and of a row with no actor %q, want both", name, deleted, unbound)
	}
	return deleted, unbound
}

// headerLines returns the name of the actor_owners migration and each line of its header, the comment before its first
// statement, with the comment's dashes and the indent taken off.
func headerLines(t *testing.T) (string, []string) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == actorOwnersVersion })
	if i < 0 {
		t.Fatalf("no embedded migration has the version %d", actorOwnersVersion)
	}
	var lines []string
	for line := range strings.SplitSeq(all[i].SQL, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		lines = append(lines, strings.TrimSpace(comment))
	}
	return all[i].Name, lines
}

// Each rule below is a check constraint of actor_owners, so plain SQL cannot write a row that breaks it. These rules
// hold within one row. The one-way changes of a row (a UID is written once, a record intended deleted stays so, a
// closed record stays closed) are no constraint of the table: the store keeps them. Each subtest writes a row that
// breaks one rule and wants Postgres to refuse it with that rule's constraint, and writes the nearest row that keeps
// the rule, which Postgres must take.
func TestTheActorOwnersTableRefusesARowThatBreaksARule(t *testing.T) {
	t.Parallel()
	// Each row holds a create request ID, which an open row with no actor UID needs (actor_owners_create_request).
	const columns = `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, delete_reason,
		deleted_at, actor_uid, create_request_id) values `
	for _, rule := range []struct {
		name, constraint, broken, kept string
	}{
		{"a controller's key is its project", "actor_owners_controller_key",
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'OTHER', 'legion-actor', 'running', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'TEST', 'legion-actor', 'running', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a project is in capitals", "actor_owners_project_check",
			`('legion-test', 'controller-aaaaaaaa', 'test', 'controller', 'test', 'legion-actor', 'running', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'controller-aaaaaaaa', 'TEST', 'controller', 'TEST', 'legion-actor', 'running', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a record intended deleted holds a reason", "actor_owners_reason_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'cleanup', null, 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a reason belongs to a record intended deleted", "actor_owners_reason_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'suspended', 'rescued', null, 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'suspended', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"only a record intended deleted is closed", "actor_owners_closed_when_deleted",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', clock_timestamp(), null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', clock_timestamp(), null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"an actor UID is never empty", "actor_owners_uid_not_empty",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, '', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a row closed as unbound holds no actor UID", "actor_owners_unbound",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', clock_timestamp(), 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', clock_timestamp(), null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a row with the reason unbound is closed", "actor_owners_unbound",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'unbound', clock_timestamp(), null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a row intended deleted for cleanup holds its actor UID", "actor_owners_bound",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'cleanup', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'cleanup', null, 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"a row closed for rescued holds its actor UID", "actor_owners_bound",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'rescued', clock_timestamp(), null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'deleted', 'rescued', clock_timestamp(), 'uid-1', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
		{"an open row with no actor UID holds its create request ID", "actor_owners_create_request",
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, null, null)`,
			`('legion-test', 'test-1-aaaaaaaa', 'TEST', 'issue', 'TEST-1', 'legion-actor', 'running', '', null, null, '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`},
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
