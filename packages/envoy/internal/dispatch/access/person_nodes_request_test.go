package access

import (
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestARequestReadsPersonNodesWhereItsViewerSeesEveryRow compares the rule of the two tables with SeesEveryRow, which the list
// of a person's nodes asks before it reads them, for each caller in each state of the projects.
func TestARequestReadsPersonNodesWhereItsViewerSeesEveryRow(t *testing.T) {
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	ctx := t.Context()
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := func(viewer model.Viewer) (nodes, hours int) {
		t.Helper()
		if err := requests.Pool.QueryRow(store.WithViewer(ctx, requestViewer(viewer)),
			`select (select count(*) from person_nodes), (select count(*) from person_node_hours)`).Scan(&nodes, &hours); err != nil {
			t.Fatal(err)
		}
		return nodes, hours
	}
	exec(`insert into person_nodes (kind, id, login, wrote, received, project_key, at) values
		('comment', 'c1', 'alice@example.com', true, false, 'PUB', now()), ('interaction', 'i1', 'bob@other.example', false, true, null, null)`)
	exec(`insert into person_node_hours (login, project_key, hour, entries) values ('alice@example.com', 'PUB', date_trunc('hour', now()), 1)`)
	compared := map[bool]int{}
	for _, state := range []struct{ name, enter string }{
		{"two projects are private", `select`},
		{"every project is public", `update projects set visibility = 'public'`},
		{"one is being prepared to be private", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PUB', 1, 'preparing', 'olga@example.com', now())`},
		{"that was given up", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PUB', 2, 'cancelled', 'olga@example.com', now())`},
	} {
		exec(state.enter)
		for _, caller := range seededCallers() {
			viewer, err := Resolve(ctx, database.Pool, caller.actor)
			if err != nil {
				t.Fatalf("%s, %s: %v", state.name, caller.name, err)
			}
			every := SeesEveryRow(viewer)
			compared[every]++
			nodes, hours := read(viewer)
			if every && (nodes != 2 || hours != 1) || !every && (nodes != 0 || hours != 0) {
				t.Errorf("%s: %s reads %d rows of person_nodes and %d of person_node_hours, and SeesEveryRow says %t", state.name, caller.name, nodes, hours, every)
			}
		}
	}
	if compared[true] == 0 || compared[false] == 0 {
		t.Errorf("SeesEveryRow was true %d times and false %d times, so one side of the rule was compared with nothing", compared[true], compared[false])
	}

	limited, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil {
		t.Fatal(err)
	}
	exec(`alter policy dispatch_row_security on person_nodes using (true)`)
	exec(`alter policy dispatch_row_security on person_node_hours using (true)`)
	if nodes, hours := read(limited); nodes != 2 || hours != 1 {
		t.Errorf("control: with both rules open, a limited member reads %d and %d rows, want each", nodes, hours)
	}
}

// TestARequestWritesNoPersonNodes: the triggers write the three tables as their owner.
func TestARequestWritesNoPersonNodes(t *testing.T) {
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: olga, Open: true})
	for _, statement := range []string{
		`insert into person_nodes (kind, id, login, wrote, received) values ('comment', 'c1', 'olga@example.com', true, false)`,
		`update person_nodes set wrote = true`, `delete from person_nodes`,
		`insert into person_node_hours (login, project_key, hour, entries) values ('olga@example.com', 'PUB', now(), 1)`,
		`update person_node_hours set entries = 0`, `delete from person_node_hours`,
		`insert into person_node_notes (login) values ('olga@example.com')`, `select from person_node_notes`, `delete from person_node_notes`,
	} {
		if _, err := requests.Pool.Exec(ctx, statement); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("a request's %q ended with %v, want insufficient_privilege", statement, err)
		}
	}
}
