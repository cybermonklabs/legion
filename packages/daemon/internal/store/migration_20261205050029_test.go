package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// planDocumentVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const planDocumentVersion = 20261205050029

// planDocumentRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const planDocumentRelease = "the release that keeps the reference of a plan version's document on the version's row"

// runThePlanDocumentAndHeldWordsWaysBack runs, on conn, the ways back of two migrations, newest
// first, as a rollback past them runs them after the way back of every migration above them
// (runTheReleaseHoldsWayBack, then 20261205154717_claim_starting_since's) and before every other:
// the plan document's, which drops issue_plans.document, and the held start words', which drops
// plan_tasks.children_wait_words. A way back below them that drops or recreates either table then
// finds none of their columns.
func runThePlanDocumentAndHeldWordsWaysBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	for _, wayBack := range []struct {
		version int
		release string
	}{{planDocumentVersion, planDocumentRelease}, {taskHeldWordsVersion, taskHeldWordsRelease}} {
		if _, err := conn.run(t, wayBackOf(t, wayBack.version, wayBack.release), ""); err != nil {
			t.Fatalf("run the way back of %s: %v", wayBack.release, err)
		}
	}
}

// planDocumentBelow is the write of version $2 of the plan of LEGION-208 at generation $1 in the
// columns of issue_plans below this migration: the insert the release before's PutPlan makes, which
// names no reference.
const planDocumentBelow = `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
	values ('LEGION-208', $1, $2, 'owner', '6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80', 'legion-legion-legion-208-architect', '2026-12-05T04:00:00Z')`

// planDocumentCarryBelow is the release before's carry of the versions of LEGION-208 from
// generation $1 to $2 (its CarryPlan), which names no reference.
const planDocumentCarryBelow = `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers)
	select issue, $2, version, source, artifact_id, given_by, given_at, earlier_givers from issue_plans where issue = 'LEGION-208' and generation = $1`

// planDocumentStands is each version of LEGION-208, as text in generation and version order, by
// the columns below this migration.
const planDocumentStands = `select generation::text || ' v' || version::text || ' ' || source || ' ' || artifact_id || ' by ' || given_by
	from issue_plans where issue = 'LEGION-208' order by generation, version`

// planDocumentKept is the reference each version of LEGION-208 keeps, as text in generation and
// version order, null for none.
const planDocumentKept = `select generation::text || ' v' || version::text || ' ' || coalesce(document, 'null')
	from issue_plans where issue = 'LEGION-208' order by generation, version`

// 20261205050029 keeps, on the row of a plan version, the reference register_plan read the version
// against (issue_plans.document), which a plan-not-taken notice links the version by. The database
// is migrated through every version below this one, with two versions written by plain SQL in the
// columns those versions hold: document is unknown before the migration, which is what shows the
// fixture is the shape below it. No release before this one kept the reference, so each version the
// migration finds keeps where it stands and reads no reference. A version written, and a plan
// carried, in the columns below the migration (the release before's PutPlan and CarryPlan, which
// name no reference) is still written after it, and reads none. The way back the migration's header
// gives, run after one version kept its reference, drops the column and deletes the version row,
// leaves each version as it stood, and the same writes land after it. Migrate then adds the column
// again, with no reference on any version. The way back runs again with no error, as each project's
// session of a rollback runs it: where the column is gone, and where issue_plans is gone, which the
// way back of 20261117034837 drops.
//
// The fault it catches is a column added with no default, which refuses the release before's write
// of a version on a database the two releases share (its control: document not null with no
// default, under which that write fails), and a way back that leaves the column standing or the
// version recorded.
func TestMigrationPlanDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, planDocumentVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	for _, version := range []int{1, 2} {
		if err := exec(planDocumentBelow, 1, version); err != nil {
			t.Fatalf("record version %d of the plan of LEGION-208 before the migration: %v", version, err)
		}
	}
	if err := exec(`update issue_plans set document = null`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of issue_plans.document before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, planDocumentStands)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the reference of a plan version's document: %v", err)
	}
	if got := rowsAsText(t, st, planDocumentStands); !slices.Equal(got, standsBefore) {
		t.Fatalf("the versions after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(planDocumentBelow, 1, 3); err != nil {
		t.Fatalf("the write of version 3 in the columns below the migration, after it = %v, want it written: a write that names no reference still lands", err)
	}
	if err := exec(planDocumentCarryBelow, 1, 2); err != nil {
		t.Fatalf("the carry of generation 1 in the columns below the migration, after it = %v, want it written", err)
	}
	none := []string{"1 v1 null", "1 v2 null", "1 v3 null", "2 v1 null", "2 v2 null", "2 v3 null"}
	if got := rowsAsText(t, st, planDocumentKept); !slices.Equal(got, none) {
		t.Fatalf("the references after the migration are %v, want %v: no release before this one kept a version's reference", got, none)
	}
	if err := exec(`update issue_plans set document = 'dispatch://LEGION-208/artifact/plan-md' where generation = 1 and version = 3`); err != nil {
		t.Fatalf("version 3 keeps the reference register_plan read it against: %v", err)
	}
	standsKept := rowsAsText(t, st, planDocumentStands)

	wayBack := wayBackOf(t, planDocumentVersion, planDocumentRelease)
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`update issue_plans set document = null`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a write of issue_plans.document after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261205050029`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, planDocumentStands); !slices.Equal(got, standsKept) {
		t.Fatalf("the versions after the way back stand %v, want %v, where they stood", got, standsKept)
	}
	if err := exec(planDocumentBelow, 3, 1); err != nil {
		t.Fatalf("the write of a version in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got, want := rowsAsText(t, st, planDocumentKept), append(slices.Clone(none), "3 v1 null"); !slices.Equal(got, want) {
		t.Fatalf("the references after the roll forward are %v, want %v: the way back drops what the release before neither writes nor carries", got, want)
	}

	// The way back of 20261117034837 drops issue_plans, and a project's session after the first
	// runs this way back again once the table is gone.
	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the column again: %v", err)
	}
	if err := exec(`drop table issue_plans cascade`); err != nil {
		t.Fatalf("drop issue_plans as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once issue_plans is gone: %v, want each statement to run with no error", err)
	}
}
