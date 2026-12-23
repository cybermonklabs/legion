package store

import (
	"slices"
	"testing"
)

const ownerPlanSelectionVersion = 20261221115720

// ownerPlanSelectionRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const ownerPlanSelectionRelease = "the lifetime owner-plan selection record"

func TestOwnerPlanSelectionMigrationBackfillsOnlyProvenSelections(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, ownerPlanSelectionVersion-1)
	s := rollBackStore{t: t, store: st}
	s.issue("LEGION-1", "LEGION-1", "admitted", "", 2)
	s.issue("LEGION-2", "LEGION-2", "admitted", "", 1)
	s.issue("LEGION-3", "LEGION-3", "admitted", "", 1)
	s.issue("LEGION-4", "LEGION-4", "admitted", "", 1)
	s.issue("LEGION-5", "LEGION-5", "admitted", "", 1)
	s.issue("LEGION-6", "LEGION-6", "admitted", "", 1)
	s.issue("LEGION-7", "LEGION-7", "admitted", "", 2)
	s.issue("LEGION-8", "LEGION-8", "admitted", "", 1)
	s.issue("LEGION-9", "LEGION-9", "admitted", "", 1)
	execAll(t, st, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, plan)
		select key, 'planning', 'issue', 'baseline', 'random', '2026-12-21T00:00:00Z', 'default' from issues`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
			('LEGION-1', 1, 1, 'owner', 'selected-owner', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-1', 2, 0, 'default', '', '', '2026-12-21T02:00:00Z'),
			('LEGION-2', 1, 1, 'owner', 'pending-owner', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-3', 1, 0, 'default', '', '', '2026-12-21T01:00:00Z'),
			('LEGION-3', 1, 1, 'owner', 'later-edit', 'owner', '2026-12-21T02:00:00Z'),
			('LEGION-4', 1, 0, 'default', '', '', '2026-12-21T01:00:00Z'),
			('LEGION-4', 1, 1, 'owner', 'later-stamp', 'owner', '2026-12-21T02:00:00Z'),
			('LEGION-5', 1, 0, 'default', '', '', '2026-12-21T01:00:00Z'),
			('LEGION-5', 1, 1, 'owner', 'after-untimed', 'owner', '2026-12-21T02:00:00Z'),
			('LEGION-6', 1, 1, 'owner', 'restart', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-7', 1, 0, 'default', '', '', '2026-12-21T01:00:00Z'),
			('LEGION-7', 2, 1, 'owner', 'next-generation', 'owner', '2026-12-21T02:00:00Z'),
			('LEGION-8', 1, 1, 'owner', 'overridden-version', 'owner', '2026-12-21T01:00:00Z'),
			('LEGION-8', 1, 2, 'default', '', '', '2026-12-21T02:00:00Z'),
			('LEGION-9', 1, 1, 'owner', 'uncounted', 'owner', '2026-12-21T01:00:00Z')`)
	s.row("LEGION-1", "step", 1, "ended")
	s.row("LEGION-3", "step", 1, "ended")
	execAll(t, st, `update step_starts set started_at = '2026-12-21T01:02:00Z', starts = 1 where issue in ('LEGION-1', 'LEGION-3')`,
		`update step_starts set plan_version = 1, plan_artifact = 'selected-owner' where issue = 'LEGION-1'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, plan_version, plan_artifact, branch, role) values
			('LEGION-3', 1, 'default', 'step', 1, 2, 'later-claim', '2026-12-21T02:00:00Z', 'open', 2, 1, 'later-edit', 'legion/LEGION-3', 'implementer'),
			('LEGION-4', 1, 'default', 'step', 1, 1, 'first-claim', '2026-12-21T01:02:00Z', 'ended', 1, 1, 'later-stamp', 'legion/LEGION-4', 'implementer'),
			('LEGION-5', 1, 'default', 'step', 1, 1, 'first-claim', null, 'ended', 1, 0, '', 'legion/LEGION-5', 'implementer'),
			('LEGION-5', 1, 'default', 'step', 1, 2, 'later-claim', '2026-12-21T02:01:00Z', 'open', 2, 1, 'after-untimed', 'legion/LEGION-5', 'implementer'),
			('LEGION-6', 1, 'default', 'step', 1, 2, 'later-claim', '2026-12-21T02:00:00Z', 'open', 2, 1, 'restart', 'legion/LEGION-6', 'implementer'),
			('LEGION-7', 1, 'default', 'step', 1, 1, 'first-claim', '2026-12-21T01:02:00Z', 'ended', 1, 0, '', 'legion/LEGION-7', 'implementer'),
			('LEGION-7', 2, 'default', 'step', 1, 2, 'later-claim', '2026-12-21T02:01:00Z', 'open', 2, 1, 'next-generation', 'legion/LEGION-7', 'implementer'),
			('LEGION-8', 1, 'default', 'step', 1, 1, 'first-claim', '2026-12-21T02:01:00Z', 'open', 1, 1, 'overridden-version', 'legion/LEGION-8', 'implementer'),
			('LEGION-9', 1, 'default', 'step', 1, 1, 'first-claim', '2026-12-21T02:01:00Z', 'uncounted', 1, 1, 'uncounted', 'legion/LEGION-9', 'implementer')`)

	const draws = `select issue_key || ' ' || plan from experiment_assignments order by issue_key`
	drawsBefore := rowsAsText(t, st, draws)
	if !slices.Equal(drawsBefore, []string{"LEGION-1 default", "LEGION-2 default", "LEGION-3 default", "LEGION-4 default",
		"LEGION-5 default", "LEGION-6 default", "LEGION-7 default", "LEGION-8 default", "LEGION-9 default"}) {
		t.Fatalf("seeded draws = %q", drawsBefore)
	}
	migrate := func() {
		t.Helper()
		if n := migrateThrough(t, st, ownerPlanSelectionVersion); n != 1 {
			t.Fatalf("migrate the selection record: applied %d migrations, want only %d", n, ownerPlanSelectionVersion)
		}
	}
	assertRows := func() {
		t.Helper()
		if got := rowsAsText(t, st, `select issue_key || ' ' || generation from experiment_owner_plan_selections order by issue_key`); !slices.Equal(got, []string{"LEGION-1 1", "LEGION-7 2"}) {
			t.Fatalf("recorded selections = %q; want only the two runs that prove first selection", got)
		}
		if got := rowsAsText(t, st, draws); !slices.Equal(got, drawsBefore) {
			t.Fatalf("draws changed: %q, want %q", got, drawsBefore)
		}
	}
	migrate()
	assertRows()

	// The way back restores the release before's schema, so the roll forward seeds again only what
	// the remaining runs and plan rows prove: LEGION-1's selection, whose plan rows are gone, is lost.
	execAll(t, st, `delete from issue_plans where issue = 'LEGION-1' and generation = 1`)
	wayBack := wayBackOf(t, ownerPlanSelectionVersion, ownerPlanSelectionRelease)
	execAll(t, st, wayBack, wayBack)
	if tableExists(t, st, "experiment_owner_plan_selections") {
		t.Fatal("the way back kept experiment_owner_plan_selections, which the release before does not have")
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, ownerPlanSelectionVersion); len(got) != 0 {
		t.Fatalf("the way back kept the migration's version: %v", got)
	}
	if got := rowsAsText(t, st, draws); !slices.Equal(got, drawsBefore) {
		t.Fatalf("draws after the way back = %q, want %q", got, drawsBefore)
	}
	migrate()
	if got := rowsAsText(t, st, `select issue_key || ' ' || generation from experiment_owner_plan_selections order by issue_key`); !slices.Equal(got, []string{"LEGION-7 2"}) {
		t.Fatalf("selections after the roll forward = %q; want only LEGION-7's, which its runs and plan rows still prove", got)
	}
}
