//go:build testhooks

package access

import (
	"context"
	"regexp"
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

var writesRows = regexp.MustCompile(`(?i)\b(insert into|delete from|update [a-z_]+ set)\b`)

func TestEachWriteOfAnOwnerAListOrAGroupNotesItBetweenItsLocksAndItsFirstRow(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `
		alter table projects disable trigger projects_owner_from_default;
		insert into projects (key, name, default_assignee) values ('STRAY', 'Stray', 'olga@example.com');
		alter table projects enable trigger projects_owner_from_default;
	`); err != nil {
		t.Fatal(err)
	}
	broker, by := events.NewBroker(), cookie(olga)
	listing := func(write func(context.Context, pgx.Tx, *events.Broker, string, string, string, model.Actor) (model.ProjectAccess, model.Event, error), kind, principal string) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := write(ctx, tx, broker, "PRIV", kind, principal, by)
			return err
		}
	}
	const project, groupName, groupOwner, person, sessions = "owner_lock", "'access_group:'", "'dispatch-group-owner'", "for share", "'dispatch-session-owner'"
	for _, row := range []struct {
		name  string
		write func(context.Context, pgx.Tx) error
		notes bool
		waits []string
	}{
		{"the owner who is the owner already", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "PRIV", olga, by)
			return err
		}, true, []string{project, person}},
		{"an owner for a project without one", func(ctx context.Context, tx pgx.Tx) error {
			_, err := GiveOwnerless(ctx, tx, broker, "STRAY", olga, by)
			return err
		}, true, []string{project, person}},
		{"an owner for a project that has one by then", func(ctx context.Context, tx pgx.Tx) error {
			_, err := GiveOwnerless(ctx, tx, broker, "STRAY", carol, by)
			return err
		}, true, []string{project}},
		{"another owner", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "OTHER", carol, by)
			return err
		}, true, []string{project, person, sessions}},
		{"a person who is on the list already", listing(AddPrincipal, PrincipalPerson, carol), true, []string{project}},
		{"a person who is not on the list", listing(RemovePrincipal, PrincipalPerson, dave), true, []string{project, sessions}},
		{"a group onto the list", listing(AddPrincipal, PrincipalGroup, "crew"), true, []string{groupName, project}},
		{"a group off the list", listing(RemovePrincipal, PrincipalGroup, "crew"), true, []string{groupName, project, sessions}},
		{"a group as it is", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "crew", olga, []string{bob, dave}, by)
			return err
		}, true, []string{groupName, person}},
		{"a group without one of its members", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "crew", olga, []string{bob}, by)
			return err
		}, true, []string{groupName, person, sessions}},
		{"a new group", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "guests", olga, []string{dave}, by)
			return err
		}, true, []string{groupName, person, groupOwner}},
		{"a group's deletion", func(ctx context.Context, tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, broker, "crew", by)
			return err
		}, true, []string{groupName, project, sessions}},
		{"a project's visibility", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPublic, by)
			return err
		}, false, nil},
		{"a member's kind", func(ctx context.Context, tx pgx.Tx) error {
			_, err := SetMemberKind(ctx, tx, dave, model.MemberRestricted)
			return err
		}, false, nil},
		{"a new project", func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := CreateProject(ctx, tx, broker, NewProject{Key: "NEW", Name: "New", DefaultAssignee: olga}, by)
			return err
		}, false, nil},
	} {
		notedChanges(t, database)
		recorder := &storetest.StatementRecorder{}
		if err := pgx.BeginFunc(t.Context(), storetest.TracedStore(t, database, recorder).Pool, func(tx pgx.Tx) error { return row.write(t.Context(), tx) }); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if noted := notedChanges(t, database) > 0; noted != row.notes {
			t.Errorf("%s: noted %t, want %t", row.name, noted, row.notes)
		}
		if !row.notes {
			continue
		}
		statements := recorder.Statements()
		first := func(part string) int {
			return slices.IndexFunc(statements, func(sql string) bool { return strings.Contains(sql, part) })
		}
		note := first("access_list_note_change()")
		if note < 0 {
			t.Errorf("%s: no statement of its own notes the change", row.name)
			continue
		}
		if written := slices.IndexFunc(statements, writesRows.MatchString); written >= 0 && written < note {
			t.Errorf("%s: writes a row before it notes the change: %q", row.name, statements[written])
		}
		for _, wait := range row.waits {
			if taken := first(wait); taken < 0 || taken > note {
				t.Errorf("%s: the wait %q is statement %d and the note is statement %d, want the wait first", row.name, wait, taken, note)
			}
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
