package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const sandboxInspectionTablesDroppedVersion = 20270102131838

// The three tables of the sandbox lost-work check: the declines of an idle release, the pods no
// path could read and the confirmations a person gave that a pod's workspace may go. The daemon
// reads no git status and looks for no lost work in a sandbox, so it keeps none of them.
var sandboxInspectionTables = []string{"idle_release_declines", "workspace_no_reader_observations", "workspace_release_confirmations"}

func tableNamed(t *testing.T, st *Store, table string) string {
	t.Helper()
	return rowsAsText(t, st, `select coalesce(to_regclass($1)::text, '')`, "public."+table)[0]
}

// TestNoSandboxInspectionTableOutlivesTheMigrations migrates an empty database through every
// migration: none of the three sandbox inspection tables is left. The same read finds claims, a
// table the migrations keep, so an empty answer is not a read that finds nothing.
func TestNoSandboxInspectionTableOutlivesTheMigrations(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := tableNamed(t, st, "claims"); got != "claims" {
		t.Fatalf("the read of the kept table claims = %q, want claims: this test proves nothing", got)
	}
	for _, table := range sandboxInspectionTables {
		if got := tableNamed(t, st, table); got != "" {
			t.Errorf("after every migration the database holds %s, want no such table", got)
		}
	}
}

// TestTheSandboxInspectionTablesDropAndTheirWayBackRestoresTheSchema drops the three tables with a
// row in each, runs the way back twice and wants the schema of the release before, with the tables
// empty, and then rolls forward again.
func TestTheSandboxInspectionTablesDropAndTheirWayBackRestoresTheSchema(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, sandboxInspectionTablesDroppedVersion-1)
	execAll(t, st, `insert into idle_release_declines (project, issue, declined_at, checked_at, role, reason)
		values ('legion', 'LEGION-100', now(), now(), 'architect', 'workspace_no_reader')`,
		`insert into workspace_no_reader_observations (project, issue, pod_uid, operation, observed_at, architect_outbox_id, controller_outbox_id)
		values ('legion', 'LEGION-100', 'pod-old', 'update_round', now(), 1, 2)`,
		`insert into workspace_release_confirmations (project, issue, pod_uid, caller_kind, confirmed_by, reason, confirmed_at, started_row)
		values ('legion', 'LEGION-100', 'pod-old', 'operator', 'operator', 'Replace the old pod.', now(), 0)`)
	const rows = `select (select count(*) from idle_release_declines)::text || ' ' ||
		(select count(*) from workspace_no_reader_observations)::text || ' ' ||
		(select count(*) from workspace_release_confirmations)::text`
	if got := rowsAsText(t, st, rows); !slices.Equal(got, []string{"1 1 1"}) {
		t.Fatalf("setup: the rows of the three tables = %q, want one in each", got)
	}
	before := schemaShape(t, st)

	applyVersion(t, st, sandboxInspectionTablesDroppedVersion)
	for _, table := range sandboxInspectionTables {
		if got := tableNamed(t, st, table); got != "" {
			t.Errorf("after the migration the database holds %s, want no such table", got)
		}
	}
	after := schemaShape(t, st)
	extra, missing := shapeDiff(after, before)
	if want := []string{fmt.Sprintf("version %d", sandboxInspectionTablesDroppedVersion)}; !slices.Equal(extra, want) {
		t.Errorf("the migration added %q to the schema, want only %q", extra, want)
	}
	if len(missing) == 0 {
		t.Error("the migration removed nothing from the schema, want the three tables")
	}
	for _, line := range missing {
		if !slices.ContainsFunc(sandboxInspectionTables, func(table string) bool { return strings.Contains(line, table) }) {
			t.Errorf("the migration removed %q, which names none of the three tables", line)
		}
	}

	back := wayBackOf(t, sandboxInspectionTablesDroppedVersion, "the sandbox inspection tables")
	for range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("run the way back: %v", err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Errorf("the schema after the way back has extra %q and lacks %q", extra, missing)
		}
		if got := rowsAsText(t, st, rows); !slices.Equal(got, []string{"0 0 0"}) {
			t.Errorf("the rows of the three tables after the way back = %q, want none: the way back restores no row", got)
		}
	}

	applyVersion(t, st, sandboxInspectionTablesDroppedVersion)
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Errorf("the schema after the roll forward has extra %q and lacks %q", extra, missing)
	}
}
