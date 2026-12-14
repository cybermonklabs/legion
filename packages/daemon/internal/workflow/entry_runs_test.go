package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A phase worker's entry is its run's (record.RunEntry, spec R17 of dispatch://INFRA-4113): the
// helpers below seed it there and read it there, as the engine's readers with no walk do, and seed
// a run of a place the test names, for a seed the role's place where the task stands does not reach
// (an earlier generation's run, several runs of one role).

// storedTaskID reads a task's identity in the caller's transaction and fails if the plan holds none.
func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// seedEntry seeds entry, raised at raised, as the entry role of key stands on, on the run the raise
// of a worker's entry starts (recordtest.SeedEntry): the open run role works ends and its place
// starts again with the entry, or, where role works none, the run of its step where key's task
// stands starts with it and ends. It answers that run.
func seedEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raised time.Time) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(t.Context(), tx, record.NewStore(), key, role, entry, raised)
		return err
	})
	return run
}

// seedStandingEntry is seedEntry for an issue whose plan the test wrote with no runs (a plan of
// its own, standAsRows): where role's step is the step key's one task runs at and no run of that
// place has started, the start of that step opens its run, under the role's claim (stepClaim),
// with entry, raised at raised, and the run stays open, as the step it stands for runs; the boot
// opens no uncounted run of a place a start counted (Engine.OpenUncountedRuns). Every other case is
// seedEntry's.
func seedStandingEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raised time.Time) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("seed the %s's entry of %s: the store holds it %t, error %v", role, key, issue != nil, err)
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored != nil && len(stored.Tasks) == 1 && stored.Tasks[0].State == record.TaskRunning {
			task := stored.Tasks[0]
			merging, merges := stored.MergingTask()
			place, placed := record.RunPlaceAt(role, task.Task, task.Place, stored.Steps[task.Task], merges && merging == task.Task,
				record.StandsAtOf(issue.Phase, issue.Hold))
			_, ran, err := records.LatestRun(ctx, tx, key, place)
			if err != nil {
				return err
			}
			if placed && place == task.Place.StepPlace(task.Task) && !ran {
				token, err := stepClaim(*issue, key, role)
				if err != nil {
					return err
				}
				run, err = records.StartRun(ctx, tx, task.ID, task.Place, record.RunStart{Claim: token, StartedAt: raised, Entry: entry,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: StepID(key, issue.Generation, place, ref.Starts()), Task: place.Task, Step: place.Place, Kind: place.Kind,
							Role: string(role), Agent: string(token), Generation: issue.Generation, StartedAt: &raised}
					}})
				return err
			}
		}
		run, err = recordtest.SeedEntry(ctx, tx, records, key, role, entry, raised)
		return err
	})
	return run
}

// entryOf is role's entry on key as a reader with no walk reads it: the run whose start raised the
// highest entry role holds (record.RoleEntryRun over record.Store.EntryRuns), whatever its step,
// its mark and its generation, and the zero Run where role raised none.
func entryOf(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(t.Context(), tx, []string{key})
		run, _ = record.RoleEntryRun(runs, key, role)
		return err
	})
	return run
}

// roleEntryRuns is, of role on key, the run of each place whose start raised that place's highest
// entry (record.Store.EntryRuns), by the step of the row that place's runs stand on (runStep).
func roleEntryRuns(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) map[rowStep]record.Run {
	t.Helper()
	byStep := map[rowStep]record.Run{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		runs, err := record.NewStore().EntryRuns(t.Context(), tx, []string{key})
		for _, run := range runs {
			if run.Role == role {
				byStep[runStep(run)] = run
			}
		}
		return err
	})
	return byStep
}

// runStep is the step of the phases row run's step keeps (record.PhaseRow.StepTask, StepPlace):
// its task and its place, 0 for the retro and the merge.
func runStep(run record.Run) rowStep {
	place := run.Ref.Place()
	return rowStep{task: place.Task, place: place.Place}
}

// rowNowOf is role's row of key now, read with no walk (record.RoleRowNowRun): the row of the step of
// the run whose start raised the role's highest entry, whichever step's, the step the role works
// now or worked last.
func rowNowOf(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		runs, err := records.EntryRuns(ctx, tx, []string{key})
		row = recordtest.RowNow(rows, runs, key, role)
		return err
	})
	return row
}

// seedRunAt starts a run of place on key at generation under token at started, as the daemon's
// start writes it (startStep), with entry, the phase entry that start raised (record.RunStart.Entry,
// the zero RunEntry for none), and ends it unless open, as the move off that step leaves it. The
// open run of place, which the store holds one of, is ended first, as the start settles it
// (settleStart). The run's role is the one its place gives it (record.Run.Role).
func seedRunAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, place record.StepPlace, token claim.Token, entry record.RunEntry,
	started time.Time, open bool,
) record.Run {
	t.Helper()
	var seeded record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		latest, ran, err := records.LatestRun(ctx, tx, key, place)
		if err != nil {
			return err
		}
		if ran && latest.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
				return err
			}
		}
		task := storedTaskID(t, tx, records, key, generation, place.Task)
		run, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: place.Kind, Position: place.Place}, record.RunStart{Claim: token, StartedAt: started, Entry: entry,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(key, generation, place, ref.Starts()), Task: place.Task, Step: place.Place, Kind: place.Kind,
					Agent: string(token), Generation: generation, StartedAt: &started}
			}})
		if err != nil || open {
			seeded = run
			return err
		}
		seeded, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	})
	return seeded
}

// A phase worker's start of a step it ran before raises its entry one above the highest entry the
// role's runs hold (record.RoleEntryRun), and writes it on the run that start opens, the place's
// second, and on no phases row (record.Store.PutPhase): on the plan `implementer tester`, the move
// out of admitted raises the implementer's entry 1 on the first run of its step, the tester's fail
// starts that step again, and its second run holds entry 2, while the first keeps its 1. No
// worker's row holds an entry, so a raise that read the rows alone would raise 1 again. The
// architect runs no step: its raise (EnterArchitect) reads its own phases row
// (record.ArchitectRow), writes the number one above that row's there, with its task and the
// moment of the raise, and raises the entry of no run.
//
// The control: effects.go's enter reading `entry := record.PhaseRowsEntry(rows, role) + 1` in place
// of `entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)) + 1`, under which the
// second start's run holds entry 1 where the test wants 2.
func TestAWorkersSecondStartOfAStepRaisesItsEntryOneAboveItsRuns(t *testing.T) {
	t.Parallel()
	t.Run("a worker's second start of its step", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := stepEngine(nil)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
		for _, trigger := range []TriggerKind{TriggerFirstPhase, TriggerImplementationReady, TriggerTesterFailed} {
			move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
		}
		runs := runRows(t, pool, root.Key)
		first, ran := runOfKey(runs, "a/step/1/1")
		second, again := runOfKey(runs, "a/step/1/2")
		if !ran || !again || first.role != string(claim.RoleImplementer) || second.role != string(claim.RoleImplementer) || first.entry != 1 || second.entry != 2 {
			t.Fatalf("the implementer's runs of its step = %+v (%t) and %+v (%t), want its first at entry 1 and its second at entry 2, one above the role's runs",
				first, ran, second, again)
		}
		if run := entryOf(t, pool, root.Key, claim.RoleImplementer); run.Entry.Entry != 2 || run.Ref.Starts() != 2 || runStep(run) != (rowStep{task: "a", place: 1}) {
			t.Fatalf("the implementer stands on the run %+v, want its step's second run, at entry 2", run)
		}
		for step, row := range rolesRows(t, pool, root.Key, claim.RoleImplementer) {
			if row.Entry != 0 || row.EntryTask != "" {
				t.Fatalf("the implementer's row of step %+v holds entry %d with the task %q, want none: a worker's entry is its run's", step, row.Entry, row.EntryTask)
			}
		}
	})
	t.Run("the architect's raise", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := stepEngine(nil)
		root := stepRoot(t, pool, phase.Implementing)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleArchitect, Claim: "architect", Entry: 3, EntryTask: "Work the tree.",
			EntryRaisedAt: seededRaisedAt})
		var raised int64
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			var err error
			raised, err = engine.EnterArchitect(ctx, tx, issue, "Accept the change.", nil)
			return err
		})
		row := record.ArchitectRow(issuePhases(t, pool, root.Key))
		if raised != 4 || row.Entry != 4 || row.EntryTask != "Accept the change." || !row.EntryRaisedAt.Equal(stepClock) || row.EntryAwaiting != nil {
			t.Fatalf("the architect's raise answered entry %d and left its row %+v, want entry 4, one above its row's 3, with its task, raised at %s",
				raised, row, stepClock)
		}
		if run := entryOf(t, pool, root.Key, claim.RoleArchitect); run.Entry.Entry != 0 {
			t.Fatalf("the architect stands on the run %+v, want none: the architect runs no step, and its entry is its row's", run)
		}
	})
}
