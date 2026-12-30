package access

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func notedChanges(t *testing.T, database *store.Store) int {
	t.Helper()
	var noted int
	if err := database.Pool.QueryRow(t.Context(), `with taken as (delete from access_list_changes returning 1) select count(*) from taken`).Scan(&noted); err != nil {
		t.Fatalf("count the noted changes: %v", err)
	}
	return noted
}

func TestEachWriteOfAnOwnerAListOrAGroupNotesItFirst(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `update projects set owner = $1 where key = 'PRIV'`, olga); err != nil {
		t.Fatal(err)
	}
	broker, by := events.NewBroker(), cookie(olga)
	listing := func(write func(context.Context, pgx.Tx, *events.Broker, string, string, string, model.Actor) (model.ProjectAccess, model.Event, error), kind, principal string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := write(ctx, tx, broker, "PRIV", kind, principal, by)
			return err
		}
	}
	for _, row := range []struct {
		name  string
		write func(context.Context, pgx.Tx) error
		notes bool
	}{
		{"the owner who is the owner already", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "PRIV", olga, by)
			return err
		}, true},
		{"an owner for a project without one", func(ctx context.Context, tx pgx.Tx) error {
			_, err := GiveOwnerless(ctx, tx, broker, "OTHER", olga, by)
			return err
		}, true},
		{"a person who is on the list already", listing(AddPrincipal, PrincipalPerson, carol), true},
		{"a person who is not on the list", listing(RemovePrincipal, PrincipalPerson, dave), true},
		{"a group onto the list", listing(AddPrincipal, PrincipalGroup, "crew"), true},
		{"a group off the list", listing(RemovePrincipal, PrincipalGroup, "crew"), true},
		{"a group as it is", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "crew", olga, []string{bob, dave}, by)
			return err
		}, true},
		{"a group's deletion", func(ctx context.Context, tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, broker, "crew", by)
			return err
		}, true},
		{"a project's visibility", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPublic, by)
			return err
		}, false},
		{"a member's kind", func(ctx context.Context, tx pgx.Tx) error {
			_, err := SetMemberKind(ctx, tx, dave, model.MemberRestricted)
			return err
		}, false},
		{"a new project", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := CreateProject(ctx, tx, broker, NewProject{Key: "NEW", Name: "New", DefaultAssignee: olga}, by)
			return err
		}, false},
	} {
		notedChanges(t, database)
		recorder := &storetest.StatementRecorder{}
		if err := pgx.BeginFunc(t.Context(), storetest.TracedStore(t, database, recorder).Pool, func(tx pgx.Tx) error { return row.write(t.Context(), tx) }); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if noted := notedChanges(t, database) > 0; noted != row.notes {
			t.Errorf("%s: noted %t, want %t", row.name, noted, row.notes)
		}
		statements := slices.DeleteFunc(recorder.Statements(), func(sql string) bool {
			return strings.HasPrefix(sql, "begin") || strings.Contains(sql, "statement_timeout")
		})
		if row.notes && !strings.Contains(statements[0], "access_list_note_change()") {
			t.Errorf("%s: the first statement is %q, before the lock of the access lists", row.name, statements[0])
		}
	}
}

func TestEachStatementByHandOnAnOwnerAListOrAGroupIsNoted(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	for _, row := range []struct {
		statement string
		notes     bool
	}{
		{`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'dave@example.com', '{}')`, true},
		{`update project_access set added_at = now() where project_key = 'PRIV'`, true},
		{`delete from project_access where project_key = 'NOSUCH'`, true},
		{`insert into access_groups (name, owner) values ('guests', 'olga@example.com')`, true},
		{`update access_groups set owner = 'carol@example.com' where name = 'guests'`, true},
		{`delete from access_groups where name = 'guests'`, true},
		{`insert into access_group_members (group_name, person) values ('crew', 'alice@example.com')`, true},
		{`update access_group_members set person = 'carol@example.com' where person = 'alice@example.com'`, true},
		{`delete from access_group_members where person = 'carol@example.com'`, true},
		{`truncate project_access`, true},
		{`truncate access_group_members`, true},
		{`update projects set owner = 'olga@example.com' where key = 'NOSUCH'`, true},
		{`update projects set name = 'Renamed' where key = 'PRIV'`, false},
		{`update projects set visibility = 'public' where key = 'PRIV'`, false},
		{`insert into projects (key, name, default_assignee, owner) values ('NEW', 'New', 'olga@example.com', 'olga@example.com')`, false},
		{`update people set member_kind = 'restricted' where email = 'dave@example.com'`, false},
	} {
		notedChanges(t, database)
		if _, err := database.Pool.Exec(t.Context(), row.statement); err != nil {
			t.Fatalf("%s: %v", row.statement, err)
		}
		if noted := notedChanges(t, database) > 0; noted != row.notes {
			t.Errorf("%s: noted %t, want %t", row.statement, noted, row.notes)
		}
	}
}

// Whatever takes the lock of the access lists is ended after a minute without a statement, and a
// shorter bound that its session has stays.
func TestAWriteOfAccessIsEndedAfterAMinuteIdle(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	for _, row := range []struct{ session, want string }{{"0", "1min"}, {"10min", "1min"}, {"20s", "20s"}} {
		for _, statement := range []string{`select access_list_note_change()`, `delete from project_access where false`, `select access_list_bound_idle()`} {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var bound, after string
			if _, err := tx.Exec(t.Context(), `set idle_in_transaction_session_timeout = '`+row.session+`'`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&bound); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `commit and chain`); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if bound != row.want {
				t.Errorf("%s with a session bound of %s: %s, want %s", statement, row.session, bound, row.want)
			}
			if after != row.session {
				t.Errorf("%s: the next transaction's bound is %s, want the session's %s", statement, after, row.session)
			}
		}
	}
}
