package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARoleNamesTheSameProjectsInGoAndInSQL: the lists and routes read a role's name in Go, references read it in SQL. For each
// form of a name, access.RoleClause has to hide the role exactly where projectsNamedByRole gives the hidden project.
func TestARoleNamesTheSameProjectsInGoAndInSQL(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	seedExec(t, database, "a seen and a hidden project", `insert into projects (key, name, default_assignee, visibility) values
		('SEEN', 'Seen', 'alice', 'public'), ('PRIV', 'Hidden', 'alice', 'private')`)
	var names []string
	for _, claim := range []string{"", "PRIV.", "SEEN.", "_.", "priv.", "P.", "PRIV.x."} {
		for _, role := range []string{
			"tester", "legion-priv-tester", "legion-seen-tester", "legion-PRIV-tester", "legion-priv-", "legion-priv", "legion-priv-a.b",
			"legion-seen-priv-7-tester", "legion-priv-seen-7-tester", "legion-7-priv-7-tester", "legion-seen-priv-tester", "legion-seen-priv-x-tester",
			"legion-seen-priv-7-controller", "legion-seen-priv-7-controllers", "legion-seen-priv-7-", "legion-seen-priv-7-Tester",
			"legion-seen-priv-7-" + strings.Repeat("a", 32), "legion-seen-priv-7-" + strings.Repeat("a", 33), "",
		} {
			names = append(names, claim+role)
		}
	}
	viewer := model.Viewer{Person: "bob@example.com", Open: true, AnyPrivate: true, Sees: []string{"SEEN"}}
	rows, err := database.Pool.Query(t.Context(), `select asked.name from unnest($2::text[]) with ordinality asked(name, place)
		where not `+access.RoleClause("asked.name", "$1")+` order by asked.place`, access.VisibilityArgument(viewer), names)
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !slices.Contains(projectsNamedByRole(name), "PRIV") })
	if len(want) == 0 || len(want) == len(names) {
		t.Fatalf("projectsNamedByRole finds the hidden project in %d of %d names, so this test proves nothing", len(want), len(names))
	}
	if !slices.Equal(hidden, want) {
		t.Errorf("SQL hides the roles %q, want %q", hidden, want)
	}
}
