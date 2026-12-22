package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimStartPlanTaskVersion = 20261204140411

// A parked launch the earlier schema wrote reads back with the phase and generation of its start and
// no task, and once migrated it keeps the task of its start. The way back drops start_plan_task
// alone and this version's row: every other claims column, those of the later migrations the store
// holds among them, stays, and so does the claim with its start's phase and generation. The roll
// forward reads the start back as the earlier schema left it.
func TestTheClaimStartTaskSurvivesRestoreAndItsWayBackKeepsTheStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, claimStartPlanTaskVersion-1)
	const columns = `select column_name::text from information_schema.columns where table_name = 'claims' order by column_name`
	before := rowsAsText(t, st, columns)
	if slices.Contains(before, "start_plan_task") {
		t.Fatal("the database before this migration already has start_plan_task")
	}
	const token = "legion-legion-legion-209-tester"
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, start_phase, start_generation)
		values ($1, 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, '', '', 'launching', 0, 0, 0, 0, 0, 'testing', 2)`, token); err != nil {
		t.Fatalf("write a parked launch with the earlier schema: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the earlier database: %v", err)
	}
	assertStart := func(want supervise.StartWork) supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || c.Start != want || c.Pending != nil {
			t.Fatalf("restored claim: found %t, start %+v, pending %+v, err %v; want start %+v with no delivery", found, c.Start, c.Pending, err, want)
		}
		return c
	}
	legacy := supervise.StartWork{Phase: phase.Testing, Generation: 2}
	c := assertStart(legacy)
	c.Start.PlanTask = "b"
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("save the task of the parked launch: %v", err)
	}
	assertStart(c.Start)

	block := wayBackOf(t, claimStartPlanTaskVersion, "the release that keeps the task of a claim's unfinished start")
	migrated := rowsAsText(t, st, columns)
	if !slices.Contains(migrated, "start_plan_task") {
		t.Fatalf("claims columns before the way back = %v, want start_plan_task among them", migrated)
	}
	if _, err := st.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the claim start task way back: %v", err)
	}
	got := rowsAsText(t, st, columns)
	if want := slices.DeleteFunc(slices.Clone(migrated), func(column string) bool { return column == "start_plan_task" }); !slices.Equal(got, want) {
		t.Fatalf("claims columns after the way back = %v, want %v: start_plan_task gone and every other column kept", got, want)
	}
	// A later migration that drops a column of the earlier schema (20261222043458: stopped_at) has
	// taken it before this way back runs, so the earlier columns this way back must keep are those
	// the migrated database still holds.
	for _, column := range before {
		if slices.Contains(migrated, column) && !slices.Contains(got, column) {
			t.Fatalf("claims columns after the way back = %v, want %s, a column of the schema before this migration, kept", got, column)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261204140411`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want zero", got)
	}
	if got := rowsAsText(t, st, `select start_phase || ' ' || start_generation::text from claims`); !slices.Equal(got, []string{"testing 2"}) {
		t.Fatalf("parked start after the way back = %v, want its phase and generation", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	assertStart(legacy)
}
