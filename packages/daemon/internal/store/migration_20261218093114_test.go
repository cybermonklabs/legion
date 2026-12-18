package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// 20261218093114 gives the attester that returned the inputs its failure failed its own wait,
// 'returned', apart from the wait of a task at its merge's gate. Migrated through the version
// below it, every such task waits 'attestation' and the check takes four words. The migration
// takes the fifth word, moves each running task waiting 'attestation' whose row at its own place
// failed — a verdict of fail, or a review that asked for changes — to 'returned', and leaves the
// task at its gate, whose row passed, as it was. Its way back, run twice, maps the word back and
// leaves the schema of the version below; the roll forward applies it again.
//
// The fault it catches is a migration that widens the check and moves nothing (its control: the
// update dropped, where the returned attester still reads 'attestation'), one that moves every
// waiting task (the gate's task reads 'returned'), and a way back that leaves the new word in the
// check or in a row (its control: the way back without its update, where the release before's
// check refuses the row it finds).
func TestTheReturnedWaitUpgradeWayBackAndRollForward(t *testing.T) {
	t.Parallel()
	const version = 20261218093114
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	before := schemaShape(t, st)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %q: %v", sql, err)
		}
	}
	// LEGION-208 holds two running tasks that wait 'attestation': r, whose tester's row failed, is
	// the attester that returned its input, and g, whose tester's row passed, stands at its merge's
	// gate. LEGION-209 holds a reviewer that asked for changes, the other failure the move reads.
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`, key)
		exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, key)
	}
	task := func(key, id string) {
		t.Helper()
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position,
			step_wait, step_wait_since) values ($1, 1, $2, 1, 'Build the widget.', 'running', 'step', 2, 'attestation', now())`, key, id)
	}
	row := func(key, role, id string, verdict string, decision any) {
		t.Helper()
		exec(`insert into phases (issue, role, claim, handoff_commit, verdict, decision, step_task, step_place)
			values ($1, $2, $2 || '-claim', '', $3, $4, $5, 2)`, key, role, verdict, decision, id)
	}
	task("LEGION-208", "r")
	task("LEGION-208", "g")
	task("LEGION-209", "c")
	row("LEGION-208", "tester", "r", "fail", nil)
	row("LEGION-208", "merger", "g", "pass", nil)
	row("LEGION-209", "reviewer", "c", "", `{"state":"changes_requested"}`)
	const waits = `select task || ' ' || step_wait from plan_tasks order by issue, task`
	want := []string{"LEGION-208 g attestation", "LEGION-208 r attestation", "LEGION-209 c attestation"}
	if got := rowsAsText(t, st, `select issue || ' ' || task || ' ' || step_wait from plan_tasks order by issue, task`); !slices.Equal(got, want) {
		t.Fatalf("waits before the migration = %q, want %q: this case proves nothing", got, want)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want 1", applied)
	}
	want = []string{"LEGION-208 g attestation", "LEGION-208 r returned", "LEGION-209 c returned"}
	if got := rowsAsText(t, st, `select issue || ' ' || task || ' ' || step_wait from plan_tasks order by issue, task`); !slices.Equal(got, want) {
		t.Fatalf("waits after the migration = %q, want %q: the two failures returned, the gate's task left at its gate", got, want)
	}
	upgraded := schemaShape(t, st)

	block := wayBackOf(t, version, "returned wait")
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Fatalf("way back run %d left a schema other than the version below's: extra %q; missing %q", run, extra, missing)
		}
	}
	if got := rowsAsText(t, st, waits); !slices.Equal(got, []string{"g attestation", "r attestation", "c attestation"}) {
		t.Fatalf("waits after the way back = %q, want each one 'attestation': the release before reads one word for both", got)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want 1", applied)
	}
	if got := schemaShape(t, st); !slices.Equal(got, upgraded) {
		extra, missing := shapeDiff(got, upgraded)
		t.Fatalf("roll forward changed the upgraded schema: extra %q; missing %q", extra, missing)
	}
}
