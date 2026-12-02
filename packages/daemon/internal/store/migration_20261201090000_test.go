package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// retroBesideMergeVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const retroBesideMergeVersion = 20261201090000

// retroBesideMergeRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const retroBesideMergeRelease = "the release that runs the retro beside the merge"

// 20261201090000 adds run_retros.retro_beside_merge (record.RunRetro.RetroBesideMerge): false on
// every row the table holds, each a run that started before the release and walks the line it
// started on, and true on each row inserted after it that names no value, as a run's start writes
// its row (record.Postgres.MarkRunStarted). The negative control is the store before the
// migration, whose table holds no such column. Its way back, the last paragraph of the migration's
// header (migrations.WayBack), drops the column and deletes the migration's version row, so the
// roll-forward's Migrate applies the file again, which writes false on every row, the rows the
// release before inserted meanwhile among them.
func TestTheRunsBeforeTheRetroBesideTheMergeKeepTheirLineAndItsWayBackDropsTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, retroBesideMergeVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	insertRun := func(issue string) {
		t.Helper()
		exec(`insert into run_retros (issue, generation, tree, started_at) values ($1, 1, $1, now())`, issue)
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'run_retros' and column_name = 'retro_beside_merge'`
	const marks = `select issue || ' ' || retro_beside_merge::text from run_retros order by issue`
	insertRun("LEGION-208")
	if got := rowsAsText(t, store, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, store, retroBesideMergeVersion)
	insertRun("LEGION-209")
	if got, want := rowsAsText(t, store, marks), []string{"LEGION-208 false", "LEGION-209 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the migration = %v, want %v: the run that started before it on its line, a run that starts after it beside the merge", got, want)
	}

	exec(wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease))
	const version = `select count(*)::text from schema_version where version = 20261201090000`
	if got := rowsAsText(t, store, column+` union all `+version); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("the column and the version row after the way back = %v, want neither", got)
	}
	insertRun("LEGION-210")

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, marks), []string{"LEGION-208 false", "LEGION-209 false", "LEGION-210 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the roll-forward = %v, want %v: every run the table held then on the line it started on", got, want)
	}
}

// On the line of the retro beside the merge this release holds a parent for its children from
// merging, its task at its merge's place (workflow's holdBeforeRetro). The way back of
// 20261201090000 writes each such parent as the release before holds it: held from retro, its task
// at its retro's place, running, the rows this release writes for a parent held so on a run whose
// row holds retro_beside_merge false, which the release before reads and releases. LEGION-208 is
// held from merging on a run that started after the migration, on the line of the retro beside the
// merge, and LEGION-209 from retro on a run that started before it, on the line of the release
// before; the record's own writers write both, the task's move (record.Postgres.MoveTask) and the
// issue's write (record.Postgres.PutIssue). After the way back LEGION-208's issue and task rows are
// LEGION-209's. A hold from merging for another reason is one the release before writes itself, so
// LEGION-210, escalated, and LEGION-211, whose task its owner stopped at its merge, keep theirs.
func TestTheWayBackOfTheRetroBesideTheMergeHoldsAParentForItsChildrenAsTheReleaseBeforeDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, retroBesideMergeVersion-1)
	if _, err := store.Pool().Exec(ctx, `insert into run_retros (issue, generation, tree, started_at) values ('LEGION-209', 1, 'LEGION-209', now())`); err != nil {
		t.Fatalf("start the run of LEGION-209 before the migration: %v", err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the retro beside the merge: %v", err)
	}
	records := record.NewStore()
	given := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	seeds := []struct {
		key   string
		hold  record.Hold
		place record.TaskPlace
	}{
		{"LEGION-208", record.Hold{From: phase.Merging, Reason: record.HoldForChildren}, record.TaskPlace{Kind: record.PlaceMerge}},
		{"LEGION-209", record.Hold{From: phase.Retro, Reason: record.HoldForChildren}, record.TaskPlace{Kind: record.PlaceRetro}},
		{"LEGION-210", record.Hold{From: phase.Merging, Reason: record.HoldEscalated}, record.TaskPlace{Kind: record.PlaceMerge}},
		{"LEGION-211", record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}, record.TaskPlace{Kind: record.PlaceMerge}},
	}
	if err := Transact(ctx, store.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range seeds {
			version := record.PlanVersion{Issue: seed.key, Generation: 1, Version: 1, ArtifactID: "artifact-plan", Source: record.PlanSourceOwner,
				GivenBy: "legion-legion-legion-208-architect", GivenAt: given}
			task := record.PlanTask{Issue: seed.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
			steps := []record.PlanStep{
				{Issue: seed.key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
				{Issue: seed.key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
			}
			if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, seed.key, 1, "a", seed.place, record.TaskRunning); err != nil {
				return err
			}
			if seed.hold.Reason == record.HoldTaskStopped {
				if err := records.StopTask(ctx, tx, seed.key, 1, "a", "The owner stopped the merge."); err != nil {
					return err
				}
			}
			hold := seed.hold
			if err := records.PutIssue(ctx, tx, record.Issue{Key: seed.key, Tree: seed.key, Project: "LEGION", Title: seed.key, Phase: phase.Held, Hold: &hold,
				Generation: 1, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}); err != nil {
				return err
			}
			if err := records.MarkRunStarted(ctx, tx, seed.key, 1, seed.key, given); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the held issues: %v", err)
	}
	const marks = `select issue || ' ' || retro_beside_merge::text from run_retros order by issue`
	if got, want := rowsAsText(t, store, marks), []string{"LEGION-208 true", "LEGION-209 false", "LEGION-210 true", "LEGION-211 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the lines of the runs = %v, want %v: LEGION-209's run started before the migration, every other run after it", got, want)
	}
	// holds is each issue's phase, held_from and hold_reason, then its task's running_kind,
	// position and state, by the issue's key.
	holds := func() map[string]string {
		t.Helper()
		rows := map[string]string{}
		for _, row := range rowsAsText(t, store, `select i.key || ' ' || i.phase || ' ' || coalesce(i.held_from, '') || ' ' || coalesce(i.hold_reason, '')
			|| ' ' || t.running_kind || ' ' || t.position::text || ' ' || t.state
			from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation order by i.key`) {
			key, rest, _ := strings.Cut(row, " ")
			rows[key] = rest
		}
		return rows
	}
	before := holds()
	if want := map[string]string{
		"LEGION-208": "held merging children merge 0 running",
		"LEGION-209": "held retro children retro 0 running",
		"LEGION-210": "held merging escalated merge 0 running",
		"LEGION-211": "held merging task-stopped merge 0 stopped",
	}; !reflect.DeepEqual(before, want) {
		t.Fatalf("the holds before the way back = %v, want %v", before, want)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	after := holds()
	if after["LEGION-208"] != after["LEGION-209"] || after["LEGION-209"] != before["LEGION-209"] {
		t.Errorf("LEGION-208 after the way back = %q, want %q, LEGION-209's, as the release before holds a parent for its children (LEGION-209 after it: %q)",
			after["LEGION-208"], before["LEGION-209"], after["LEGION-209"])
	}
	for _, kept := range []string{"LEGION-210", "LEGION-211"} {
		if after[kept] != before[kept] {
			t.Errorf("%s after the way back = %q, want its hold from merging kept, %q", kept, after[kept], before[kept])
		}
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'run_retros' and column_name = 'retro_beside_merge'`
	const version = `select count(*)::text from schema_version where version = 20261201090000`
	if got := rowsAsText(t, store, column+` union all `+version); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("the column and the version row after the way back = %v, want neither", got)
	}
}
