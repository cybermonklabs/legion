package activity

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const reader = "carol@example.com"

func seedReach(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full'), ('carol@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values
			('ACT', 'Activity', 'olga@example.com', 'private'),
			('OTH', 'Other', 'olga@example.com', 'private'),
			('SEC', 'Secret', 'olga@example.com', 'private');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('ACT', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('OTH', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}');
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, labels) values
			('ACT-1', 'ACT', 1, 'Root', '{"kind":"user","id":"olga@example.com"}', 'U', null, '{red}'),
			('ACT-2', 'ACT', 2, 'Child', '{"kind":"user","id":"olga@example.com"}', 'V', 'ACT-1', '{}'),
			('OTH-1', 'OTH', 1, 'Across', '{"kind":"user","id":"olga@example.com"}', 'U', 'ACT-2', '{red}'),
			('ACT-3', 'ACT', 3, 'Under another project', '{"kind":"user","id":"olga@example.com"}', 'W', 'OTH-1', '{}'),
			('ACT-4', 'ACT', 4, 'Apart', '{"kind":"user","id":"olga@example.com"}', 'X', null, '{red}'),
			('ACT-5', 'ACT', 5, 'Over a secret', '{"kind":"user","id":"olga@example.com"}', 'Y', null, '{}'),
			('SEC-1', 'SEC', 1, 'Secret child', '{"kind":"user","id":"olga@example.com"}', 'U', 'ACT-5', '{}');
		insert into session_projects (session_id, project_key) values
			('act-run', 'ACT'), ('shared-run', 'ACT'), ('shared-run', 'OTH');
	`); err != nil {
		t.Fatalf("seed the projects, the access and the issues: %v", err)
	}
	return database
}

func signedIn(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: &model.Credential{Scopes: model.Scopes}}
}

func recheckOf(database *store.Store, project string, selector Selector) func(context.Context) (Scope, error) {
	return func(ctx context.Context) (Scope, error) {
		viewer, err := access.Resolve(ctx, database.Pool, signedIn(reader))
		if err != nil {
			return Scope{}, err
		}
		return Resolve(ctx, database.Pool, viewer, project, selector)
	}
}

func setAccess(t *testing.T, database *store.Store, project string, granted bool) {
	t.Helper()
	statement := `delete from project_access where project_key = $1 and principal = $2`
	if granted {
		statement = `insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, '{"kind":"user","id":"olga@example.com"}')`
	}
	if _, err := database.Pool.Exec(t.Context(), statement, project, reader); err != nil {
		t.Fatalf("set the reader's access to %s to %v: %v", project, granted, err)
	}
}

func requireRefused(t *testing.T, what string, scope Scope, err error) {
	t.Helper()
	if !errors.Is(err, ErrOutOfReach) {
		t.Errorf("%s: got %v with the keys %v, want ErrOutOfReach", what, err, scope.Issues)
	}
	if scope.Issues != nil || scope.Project != "" {
		t.Errorf("%s: a refusal answered the scope %+v, want no result of the project", what, scope)
	}
}

// TestATreeThatReachesAProjectTheViewerDoesNotReadIsRefusedBeforeAndAfterTheRead holds a read of a
// root's tree to the check of access before the read and again after it: a tree that reaches an
// issue of a project the viewer does not read is refused with ErrOutOfReach and no key, before any
// read, and a tree that reaches a project the viewer stops reading during the read, or that gains an
// issue of such a project during it, is refused by the Recheck after the read. The scopes that do not
// reach the lost project are still served, and a tree that reaches a project the viewer reads keeps
// the keys of its own project alone.
func TestATreeThatReachesAProjectTheViewerDoesNotReadIsRefusedBeforeAndAfterTheRead(t *testing.T) {
	t.Parallel()
	database := seedReach(t)
	ctx := t.Context()

	across := recheckOf(database, "ACT", Selector{Root: "ACT-1"})
	scope, err := across(ctx)
	if err != nil {
		t.Fatalf("a tree through a project the viewer reads: %v", err)
	}
	if want := []string{"ACT-1", "ACT-2"}; !slices.Equal(scope.Issues, want) {
		t.Errorf("a tree through a project the viewer reads: got %v, want %v", scope.Issues, want)
	}

	secret, err := recheckOf(database, "ACT", Selector{Root: "ACT-5"})(ctx)
	requireRefused(t, "a tree that reaches a project the viewer never read, before the read", secret, err)

	apart := recheckOf(database, "ACT", Selector{Root: "ACT-4"})
	if scope, err := apart(ctx); err != nil || !slices.Equal(scope.Issues, []string{"ACT-4"}) {
		t.Fatalf("a tree apart from the other projects: got %v, %v, want [ACT-4]", scope.Issues, err)
	}

	setAccess(t, database, "OTH", false)
	scope, err = across(ctx)
	requireRefused(t, "the Recheck after the read of a tree whose project OTH the viewer lost", scope, err)
	for _, c := range []struct {
		name     string
		selector Selector
		keys     []string
	}{
		{"a tree that does not reach OTH", Selector{Root: "ACT-4"}, []string{"ACT-4"}},
		{"every issue of the project", Selector{}, []string{"ACT-1", "ACT-2", "ACT-3", "ACT-4", "ACT-5"}},
		{"a label", Selector{Label: "red"}, []string{"ACT-1", "ACT-4"}},
	} {
		scope, err := recheckOf(database, "ACT", c.selector)(ctx)
		if err != nil || !slices.Equal(scope.Issues, c.keys) {
			t.Errorf("%s after the viewer lost OTH: got %v, %v, want %v", c.name, scope.Issues, err, c.keys)
		}
	}
	setAccess(t, database, "OTH", true)
	if scope, err := across(ctx); err != nil || !slices.Equal(scope.Issues, []string{"ACT-1", "ACT-2"}) {
		t.Errorf("the tree once the viewer reads OTH again: got %v, %v, want [ACT-1 ACT-2]", scope.Issues, err)
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, labels) values
			('SEC-2', 'SEC', 2, 'Secret grandchild', '{"kind":"user","id":"olga@example.com"}', 'V', 'ACT-4', '{}')`); err != nil {
		t.Fatalf("add an issue of SEC under ACT-4 during the read: %v", err)
	}
	scope, err = apart(ctx)
	requireRefused(t, "the Recheck after the read of a tree that gained an issue of a project the viewer never read", scope, err)
}

// TestAViewerWhoLosesTheProjectDuringAReadGetsNoScopeOfIt holds the Recheck contract of every
// selector: the scope resolves before the read, the viewer loses the project during it, and the
// Recheck before the answer answers ErrOutOfReach with no key of the project, though the scope of the
// earlier snapshot still says that the viewer reads it, while a project the viewer still reads is
// served. A Recheck reads the issues again too, not the earlier snapshot's keys. Once the viewer reads
// the project again, the Recheck serves it.
func TestAViewerWhoLosesTheProjectDuringAReadGetsNoScopeOfIt(t *testing.T) {
	t.Parallel()
	database := seedReach(t)
	ctx := t.Context()
	selectors := []Selector{{}, {Root: "ACT-4"}, {Label: "red"}}
	earlier := map[Selector]Scope{}
	for _, selector := range selectors {
		scope, err := recheckOf(database, "ACT", selector)(ctx)
		if err != nil || len(scope.Issues) == 0 {
			t.Fatalf("%+v before the read: got %v, %v, want the keys of ACT", selector, scope.Issues, err)
		}
		earlier[selector] = scope
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, labels) values
			('ACT-6', 'ACT', 6, 'New child', '{"kind":"user","id":"olga@example.com"}', 'Z', 'ACT-4', '{red}')`); err != nil {
		t.Fatalf("add ACT-6 under ACT-4 during the read: %v", err)
	}
	if scope, err := recheckOf(database, "ACT", Selector{Root: "ACT-4"})(ctx); err != nil || !slices.Equal(scope.Issues, []string{"ACT-4", "ACT-6"}) {
		t.Errorf("the Recheck of the tree of ACT-4 after ACT-6 was added: got %v, %v, want [ACT-4 ACT-6], not the earlier %v",
			scope.Issues, err, earlier[Selector{Root: "ACT-4"}].Issues)
	}

	setAccess(t, database, "ACT", false)
	for _, selector := range selectors {
		if stale := earlier[selector]; !stale.Viewer.Reads("ACT") || !slices.Contains(stale.Visible, "ACT") {
			t.Fatalf("%+v: the earlier snapshot %+v does not read ACT, so it cannot tell a Recheck from it", selector, stale.Viewer)
		}
		scope, err := recheckOf(database, "ACT", selector)(ctx)
		requireRefused(t, "the Recheck before the answer of ACT with the selector "+selector.Root+selector.Label, scope, err)
	}
	if scope, err := recheckOf(database, "OTH", Selector{})(ctx); err != nil || !slices.Equal(scope.Issues, []string{"OTH-1"}) {
		t.Errorf("the project the viewer still reads: got %v, %v, want [OTH-1]", scope.Issues, err)
	}

	setAccess(t, database, "ACT", true)
	for _, selector := range selectors {
		if scope, err := recheckOf(database, "ACT", selector)(ctx); err != nil || len(scope.Issues) == 0 {
			t.Errorf("%+v once the viewer reads ACT again: got %v, %v, want the keys of ACT", selector, scope.Issues, err)
		}
	}
}

// TestAViewerWithoutTheProjectOrWithoutAVisibilitySnapshotGetsNoScopeOfIt holds Resolve to the
// refusal of a viewer that reads no row of the project: a person with no access to it, a viewer with
// no visible projects, and a viewer whose visible projects are empty all get ErrOutOfReach and no
// key for every selector, never every project's rows. WithheldSessions withholds every session from
// a viewer with no visibility at all, and the reader who reads the project is the control that the
// same selectors answer.
func TestAViewerWithoutTheProjectOrWithoutAVisibilitySnapshotGetsNoScopeOfIt(t *testing.T) {
	t.Parallel()
	database := seedReach(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('dave@example.com', 'full')`); err != nil {
		t.Fatalf("add a person with no access: %v", err)
	}
	outsider, err := access.Resolve(ctx, database.Pool, signedIn("dave@example.com"))
	if err != nil {
		t.Fatalf("resolve the person with no access: %v", err)
	}
	selectors := []Selector{{}, {Root: "ACT-1"}, {Root: "ACT-4"}, {Label: "red"}}
	for _, selector := range selectors {
		if _, err := recheckOf(database, "ACT", selector)(ctx); err != nil {
			t.Fatalf("%+v for the reader of ACT: %v", selector, err)
		}
	}
	for _, c := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a person with no access to ACT", outsider},
		{"a viewer with no visibility snapshot", model.Viewer{}},
		{"an open viewer whose visible projects are unset", model.Viewer{Person: reader, Open: true, AnyPrivate: true}},
		{"an open viewer whose visible projects are empty", model.Viewer{Person: reader, Open: true, AnyPrivate: true, Sees: []string{}}},
	} {
		for _, selector := range selectors {
			scope, err := Resolve(ctx, database.Pool, c.viewer, "ACT", selector)
			requireRefused(t, c.name+" with the selector "+selector.Root+selector.Label, scope, err)
		}
	}
	sessions := []string{"act-run", "shared-run", "unplaced-run"}
	withheld, err := WithheldSessions(ctx, database.Pool, Scope{}, sessions)
	if err != nil {
		t.Fatalf("the sessions of a scope with no viewer: %v", err)
	}
	for _, session := range sessions {
		if !withheld[session] {
			t.Errorf("a scope with no viewer names %s, want every session withheld", session)
		}
	}
}

// TestASessionThatWorksInAProjectTheViewerLostIsWithheldAndStillCounted holds WithheldSessions to
// the rule of a session in the rows: a session that also works in a private project the viewer
// stops reading is withheld, so a reader shows no title or transcript of it, and it is still one of
// the sessions the reader counts. A session of the scope's project alone, and one that no project
// places, are never withheld, and nothing is withheld while the viewer reads every project the
// sessions work in.
func TestASessionThatWorksInAProjectTheViewerLostIsWithheldAndStillCounted(t *testing.T) {
	t.Parallel()
	database := seedReach(t)
	ctx := t.Context()
	sessions := []string{"act-run", "shared-run", "unplaced-run"}
	withheldOf := func(what string) map[string]bool {
		t.Helper()
		scope, err := recheckOf(database, "ACT", Selector{Root: "ACT-4"})(ctx)
		if err != nil {
			t.Fatalf("%s: resolve the scope: %v", what, err)
		}
		withheld, err := WithheldSessions(ctx, database.Pool, scope, sessions)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return withheld
	}

	if withheld := withheldOf("before the viewer loses OTH"); len(withheld) != 0 {
		t.Errorf("before the viewer loses OTH: withheld %v, want none", withheld)
	}
	setAccess(t, database, "OTH", false)
	withheld := withheldOf("after the viewer lost OTH")
	if len(withheld) != 1 || !withheld["shared-run"] {
		t.Errorf("after the viewer lost OTH: withheld %v, want shared-run alone", withheld)
	}
	for _, session := range sessions {
		if session != "shared-run" && withheld[session] {
			t.Errorf("after the viewer lost OTH: %s is withheld, want it named", session)
		}
	}
	if empty, err := WithheldSessions(ctx, database.Pool, Scope{Viewer: model.Viewer{Person: reader}}, nil); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("no session: got %v, %v, want an empty set", empty, err)
	}
}
