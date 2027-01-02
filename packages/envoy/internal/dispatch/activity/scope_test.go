package activity

import (
	"errors"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func seedScope(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values
			('ACT', 'Activity', 'olga@example.com', 'private'),
			('OTH', 'Other', 'olga@example.com', 'private');
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, labels) values
			('ACT-1', 'ACT', 1, 'Root', '{"kind":"user","id":"olga@example.com"}', 'U', null, '{red}'),
			('ACT-2', 'ACT', 2, 'Child', '{"kind":"user","id":"olga@example.com"}', 'V', 'ACT-1', '{}'),
			('ACT-3', 'ACT', 3, 'Grandchild', '{"kind":"user","id":"olga@example.com"}', 'W', 'ACT-2', '{red}'),
			('ACT-4', 'ACT', 4, 'Apart', '{"kind":"user","id":"olga@example.com"}', 'X', null, '{}'),
			('OTH-1', 'OTH', 1, 'Elsewhere', '{"kind":"user","id":"olga@example.com"}', 'U', null, '{red}');
	`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	return database
}

// TestTheScopeHoldsTheIssuesOfOneProjectThatTheViewerReads holds Resolve to the rule every reader
// of GET /api/v2/activity shares: a viewer who does not read the project gets ErrOutOfReach and no
// key, a root gives its whole tree and nothing beside it, a label gives the issues that carry it,
// and no issue of another project is ever in the scope. The viewer who reads nothing is the control
// that the clause can refuse: it must take the keys away that the reading viewer gets.
func TestTheScopeHoldsTheIssuesOfOneProjectThatTheViewerReads(t *testing.T) {
	t.Parallel()
	database := seedScope(t)
	reads := model.Viewer{Person: "olga@example.com", Sees: []string{"ACT"}}
	blind := model.Viewer{Person: "mallory@example.com", Sees: []string{"OTH"}}

	if _, err := Resolve(t.Context(), database.Pool, blind, "ACT", Selector{}); !errors.Is(err, ErrOutOfReach) {
		t.Fatalf("a viewer who does not read the project: got %v, want ErrOutOfReach", err)
	}
	for _, c := range []struct {
		name     string
		selector Selector
		keys     []string
	}{
		{"every issue", Selector{}, []string{"ACT-1", "ACT-2", "ACT-3", "ACT-4"}},
		{"the tree of a root", Selector{Root: "ACT-1"}, []string{"ACT-1", "ACT-2", "ACT-3"}},
		{"a leaf as the root", Selector{Root: "ACT-3"}, []string{"ACT-3"}},
		{"a label", Selector{Label: "red"}, []string{"ACT-1", "ACT-3"}},
	} {
		scope, err := Resolve(t.Context(), database.Pool, reads, "ACT", c.selector)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := scope.Issues; len(got) != len(c.keys) || !equalKeys(got, c.keys) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.keys)
		}
		if scope.Viewer.Person != reads.Person || !scope.Viewer.Reads("ACT") {
			t.Errorf("%s: the scope carries the viewer %+v, want the one it was resolved for", c.name, scope.Viewer)
		}
	}
	if _, err := Resolve(t.Context(), database.Pool, reads, "ACT", Selector{Root: "OTH-1"}); !errors.Is(err, ErrRootNotFound) {
		t.Errorf("a root of another project: got %v, want ErrRootNotFound", err)
	}
	if _, err := Resolve(t.Context(), database.Pool, reads, "ACT", Selector{Root: "ACT-9"}); !errors.Is(err, ErrRootNotFound) {
		t.Errorf("a root that is no issue: got %v, want ErrRootNotFound", err)
	}
	empty, err := Resolve(t.Context(), database.Pool, reads, "ACT", Selector{Label: "blue"})
	if err != nil || empty.Issues == nil || len(empty.Issues) != 0 {
		t.Errorf("a label no issue carries: got %v, %v, want an empty scope", empty.Issues, err)
	}
}

func equalKeys(got, want []string) bool {
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
