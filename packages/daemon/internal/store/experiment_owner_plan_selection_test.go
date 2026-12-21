package store

import (
	"slices"
	"testing"
)

const ownerPlanSelectionVersion = 20261221115720

func TestOwnerPlanSelectionMigrationBackfillsOnlyProvenSelections(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, ownerPlanSelectionVersion-1)
	s := rollBackStore{t: t, store: st}
	s.issue("LEGION-1", "LEGION-1", "admitted", "", 2)
	s.issue("LEGION-2", "LEGION-2", "admitted", "", 1)
	s.issue("LEGION-3", "LEGION-3", "admitted", "", 1)
	execAll(t, st, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, plan)
		select key, 'planning', 'issue', 'baseline', 'random', '2026-12-21T00:00:00Z', 'default' from issues`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
			('LEGION-1', 1, 1, 'owner', 'selected-owner', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-1', 2, 0, 'default', '', '', '2026-12-21T02:00:00Z'),
			('LEGION-2', 1, 1, 'owner', 'pending-owner', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-3', 1, 0, 'default', '', '', '2026-12-21T01:00:00Z'),
			('LEGION-3', 1, 1, 'owner', 'later-edit', 'owner', '2026-12-21T02:00:00Z')`)
	s.row("LEGION-1", "step", 1, "ended")
	s.row("LEGION-3", "step", 1, "ended")
	execAll(t, st, `update step_starts set started_at = '2026-12-21T01:02:00Z' where issue in ('LEGION-1', 'LEGION-3')`,
		`update step_starts set plan_version = 1, plan_artifact = 'selected-owner' where issue = 'LEGION-1'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, plan_version, plan_artifact, branch, role)
			values ('LEGION-3', 1, 'default', 'step', 1, 3, 'later-claim', '2026-12-21T02:00:00Z', 'open', 2, 1, 'later-edit', 'legion/LEGION-3', 'implementer')`)

	const draws = `select issue_key || ' ' || plan from experiment_assignments order by issue_key`
	drawsBefore := rowsAsText(t, st, draws)
	if !slices.Equal(drawsBefore, []string{"LEGION-1 default", "LEGION-2 default", "LEGION-3 default"}) {
		t.Fatalf("seeded draws = %q", drawsBefore)
	}
	migrate := func() {
		t.Helper()
		if n, err := st.Migrate(t.Context()); err != nil || n != 1 {
			t.Fatalf("migrate the selection record: applied %d migrations, %v", n, err)
		}
	}
	assertRows := func() {
		t.Helper()
		if got := rowsAsText(t, st, `select issue_key || ' ' || generation from experiment_owner_plan_selections order by issue_key`); !slices.Equal(got, []string{"LEGION-1 1"}) {
			t.Fatalf("recorded selections = %q; want only the earliest proved owner plan, not the pending offer or a later edit", got)
		}
		if got := rowsAsText(t, st, draws); !slices.Equal(got, drawsBefore) {
			t.Fatalf("draws changed: %q, want %q", got, drawsBefore)
		}
	}
	migrate()
	assertRows()

	// The historical plan can be gone on the upgraded daemon. Keep the selection across
	// rollback, so that a re-upgrade does not require rereading evidence no longer in the store.
	execAll(t, st, `delete from issue_plans where issue = 'LEGION-1' and generation = 1`)
	wayBack := wayBackOf(t, ownerPlanSelectionVersion, "the lifetime owner-plan selection record")
	execAll(t, st, wayBack, wayBack)
	assertRows()
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, ownerPlanSelectionVersion); len(got) != 0 {
		t.Fatalf("the way back kept the migration's version: %v", got)
	}
	migrate()
	assertRows()
}
