package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A run no start of this release counted is open only where this release's own end rule holds it
// open (runOver) and its generation started a run (generationStarted): the boot gives no row to
// any other, and the settle of a fact records none. Three runs that are not open:
//   - a member of a tree whose root left the workflow, awaiting no merge: its tree's run is over
//     (runOverByStanding). The control is the same member under a running root, whose run the boot
//     opens;
//   - a root a hand-over carried in, waiting for the promotion that opens its tree, with no slot
//     or with the row it carried from the tree it left: its carried phase starts its run at its
//     promotion, so its generation started none. The control is the same root promoted, holding
//     the slot its own tree granted it, whose run the boot opens;
//   - a member of a tree admitted again, whose root waits for the promotion that opens the tree
//     again: the promotion starts the member again. The control is the same root holding its
//     slot, whose member's run the boot opens.
//
// A fact that writes the issue — the member's rank, the person's park of the member — writes no
// record of the run that was not open.
func TestNoRunTheEndRuleHoldsOverOrNoStartBeganIsOpenedOrRecorded(t *testing.T) {
	t.Parallel()
	t.Run("a member of a tree whose root left the workflow", func(t *testing.T) {
		for _, left := range []bool{true, false} {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			if left {
				root.Phase, root.Status = phase.Done, "done"
			}
			seedAt(t, pool, root, root.Phase)
			seedTreeLifecycle(t, pool, root.Key)
			stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			countedNone(t, pool, "LEGION-208", "LEGION-209")
			engine := stepEngine(nil)
			// The running root's own run of implementing is open too; the root that left runs none.
			want, member := 2, 1
			if left {
				want, member = 0, 0
			}
			if opened := openUncountedRuns(t, pool, engine); opened != want || countStepStarts(t, pool, "LEGION-209") != member {
				t.Fatalf("root left %t: the boot opened %d runs, %d of the member; want %d, %d of the member", left, opened, countStepStarts(t, pool, "LEGION-209"), want, member)
			}
			if !left {
				continue
			}
			onStored(t, pool, engine, "LEGION-209", func(ctx context.Context, tx pgx.Tx, member record.Issue) error {
				member.Rank = "X"
				return recordtest.WriteIssue(ctx, tx, engine.store, member)
			})
			if writes := stepWrites(t, pool, "LEGION-209"); len(writes) != 0 || countStepStarts(t, pool, "LEGION-209") != 0 {
				t.Fatalf("a fact that wrote the member of the tree whose root left left step rows %+v and %d step_starts rows, want none: its run was over before it began",
					writes, countStepStarts(t, pool, "LEGION-209"))
			}
		}
	})
	t.Run("a carried root waiting for the promotion that opens its tree", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			// slotted gives the root a slot row; promoted is the promotion's write of the root: its
			// status in_progress and the hand-over's mark gone.
			slotted, promoted bool
			want              int
		}{
			{name: "with no slot"},
			{name: "with the row it carried from the tree it left", slotted: true},
			{name: "control: promoted, with the slot of its own tree", slotted: true, promoted: true, want: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				carried := record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-300",
					Project: "LEGION", Title: "carried", Phase: phase.Testing, Generation: 2, Status: "todo", Rank: "W", LastDispatchSeq: 1, HandedOver: true,
					HandedOverFrom: "LEGION-208"}
				if tc.promoted {
					carried.Status, carried.HandedOverFrom = "in_progress", ""
				}
				seedAt(t, pool, carried, phase.Testing)
				countedNone(t, pool, "LEGION-300")
				seedTreeLifecycle(t, pool, "LEGION-300")
				seedRecord(t, pool, func(tx pgx.Tx) error {
					store := record.NewStore()
					if err := recordtest.SeedHandedOverRoot(t.Context(), tx, record.HandedOverRoot{Issue: "LEGION-300", Generation: 2}); err != nil {
						return err
					}
					if !tc.slotted {
						return nil
					}
					return store.PutSlot(t.Context(), tx, record.Slot{Issue: "LEGION-300", Index: 0, AdmittedAt: stepClock})
				})
				engine := stepEngine(nil)
				if opened := openUncountedRuns(t, pool, engine); opened != tc.want {
					t.Fatalf("the boot opened %d runs, want %d", opened, tc.want)
				}
				if tc.promoted {
					return
				}
				applyFacts(t, pool, engine)("park", intake.DispatchIssue{Key: "LEGION-300", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
					Status: "backlog", Title: "carried", Rank: "W"})
				if writes := stepWrites(t, pool, "LEGION-300"); len(writes) != 0 || countStepStarts(t, pool, "LEGION-300") != 0 {
					t.Fatalf("the park of the carried root left step rows %+v and %d step_starts rows, want none: its generation started no run",
						writes, countStepStarts(t, pool, "LEGION-300"))
				}
			})
		}
	})
	t.Run("a member of a tree admitted again, waiting for its promotion", func(t *testing.T) {
		for _, slotted := range []bool{false, true} {
			pool := migratedPool(t)
			// The re-admission put the root back at admitted in todo at its next generation, and
			// left the lifecycle of the run that ended standing.
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Admitted)
			seedTreeLifecycle(t, pool, "LEGION-208")
			stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			countedNone(t, pool, "LEGION-209")
			if slotted {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: stepClock})
				})
			}
			engine := stepEngine(nil)
			want := 0
			if slotted {
				want = 1
			}
			if opened := openUncountedRuns(t, pool, engine); opened != want || countStepStarts(t, pool, "LEGION-209") != want {
				t.Fatalf("root holding its slot %t: the boot opened %d runs, %d of the member; want %d", slotted, opened, countStepStarts(t, pool, "LEGION-209"), want)
			}
			if slotted {
				continue
			}
			applyFacts(t, pool, engine)("park", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: "LEGION-209", Parent: "LEGION-208", Rank: "V"})
			if got := issueAt(t, pool, "LEGION-209"); got == phase.Testing {
				t.Fatalf("the park left LEGION-209 at %s, want it out of testing", got)
			}
			if writes := stepWrites(t, pool, "LEGION-209"); len(writes) != 0 || countStepStarts(t, pool, "LEGION-209") != 0 {
				t.Fatalf("the park of the member before its promotion left step rows %+v and %d step_starts rows, want none: its run was never started",
					writes, countStepStarts(t, pool, "LEGION-209"))
			}
		}
	})
}

func TestAReopenedTreeKeepsItsActiveMembersRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		staleMark    uint64
		want         record.StepRun
		bootOpens    int
	}{
		{name: "active member", status: "in_progress", want: record.RunOpen, bootOpens: 1},
		{name: "parked member", status: "backlog", want: record.RunEnded},
		{name: "epoch does not match the mark", status: "in_progress", staleMark: 1, want: record.RunEnded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, member = "LEGION-208", "LEGION-209"
			pool := migratedPool(t)
			engine := stepEngine(nil)
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "sjawhar/legion",
				DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Generation: 1, Status: "in_progress"}, phase.Done)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := testpg.Held(t, t.Context())
				lifecycle, err := engine.store.OpenTreeLifecycle(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow)
				if err != nil {
					return err
				}
				return engine.store.MarkTreeReopened(ctx, tx, root, lifecycle.Epoch+tc.staleMark)
			})
			child := stepChildRecord(member, phase.Testing, nil)
			child.Status = tc.status
			seedAt(t, pool, child, phase.Testing)
			place := placeOf("step", 3)
			if got := readStepStartRow(t, pool, member, place); got.run != record.RunOpen {
				t.Fatalf("member's run before the root write = %s, want open", got.run)
			}
			onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				issue.Rank = "X"
				return recordtest.WriteIssue(ctx, tx, engine.store, issue)
			})
			if got := readStepStartRow(t, pool, member, place); got.run != tc.want {
				t.Fatalf("member's run after the root write = %s, want %s", got.run, tc.want)
			}

			countedNone(t, pool, member)
			if opened := openUncountedRuns(t, pool, engine); opened != tc.bootOpens {
				t.Fatalf("the boot opened %d runs, want %d", opened, tc.bootOpens)
			}
		})
	}
}

// countStepStarts is how many rows of step_starts issue has.
func countStepStarts(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the step_starts rows of %s: %v", issue, err)
	}
	return count
}

// countedNone deletes every run of keys, as the release before this one left the store, which
// counted no start: the seed of an issue in a step (seedAt) writes the runs this release's starts
// write, an ended run of each place before the one it stands at and an open run there, and these
// cases are of runs no start of this release counted.
func countedNone(t *testing.T, pool *pgxpool.Pool, keys ...string) {
	t.Helper()
	execSQL(t, pool, `delete from step_starts where issue = any($1)`, keys)
}

// A run that no start of this release counted — one the release before this one started, with no
// row, or one an earlier release started after a rollback, whose row the roll forward marked
// uncounted — gets an open row at the daemon's boot (OpenUncountedRuns): at the count its end
// would have taken, with the agent and the moment its start would have named, and with no record
// queued. A second boot opens nothing. A child in accepting, whose step's start no entry records,
// gets the owner of its acceptance, its own architect (record.OwnerClaim), though that architect
// has no claim, and no moment. An issue in a phase that runs no step, and one in a tree
// the operator holds, get no row. The run's end is then the settle's end of an open run, written
// once, under that count's id.
func TestTheBootOpensTheRunOfEachIssueInAStepNoStartCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// uncounted marks the tester's counted row uncounted, as the roll forward of a rollback
		// does, where false deletes it, as the release before left the store.
		uncounted bool
		count     int64
	}{
		{name: "a run the release before started", count: 0},
		{name: "a run an earlier release started after a rollback", uncounted: true, count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
			move(t, pool, stepEngine(nil), "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			raised := stepClock.Add(30 * time.Minute)
			if tc.uncounted {
				// An earlier release running after a rollback raises the worker's entry and its
				// moment on phases, leaving step_starts as the roll forward marked it (uncounted).
				releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleTester, 2, raised)
				execSQL(t, pool, `update step_starts set run = 'uncounted' where issue = 'LEGION-208'`)
			} else {
				// The release before raised the tester's entry on its row, before the runs held
				// entries, and kept no run of it.
				releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleTester, 1, raised)
				countedNone(t, pool, "LEGION-208")
			}
			stepChild(t, pool, "LEGION-209", phase.Accepting, nil)
			stepChild(t, pool, "LEGION-210", phase.Admitted, nil)
			seedAt(t, pool, record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-300",
				Project: "LEGION", Title: "operator", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Testing)
			countedNone(t, pool, "LEGION-209", "LEGION-300")
			seedOperatorTree(t, pool, "LEGION-300")
			written := len(stepWrites(t, pool, "LEGION-208"))

			engine := stepEngine(nil)
			if opened := openUncountedRuns(t, pool, engine); opened != 2 {
				t.Fatalf("the boot opened %d runs, want the tester's and the acceptance's", opened)
			}
			testing3 := placeOf("step", 3)
			tester := treeRoleToken(t, "LEGION-208", claim.RoleTester)
			want := stepStartRow{starts: tc.count, agent: tester, startedAt: raised, run: record.RunOpen,
				id: StepID("LEGION-208", 1, testing3, tc.count), generation: 1}
			opened := readStepStartRow(t, pool, "LEGION-208", testing3)
			if opened != want {
				t.Fatalf("the tester's row after the boot = %+v, want %+v", opened, want)
			}
			accepting5 := placeOf("step", 5)
			acceptance := stepStartRow{starts: 0, agent: treeRoleToken(t, "LEGION-209", claim.RoleArchitect), run: record.RunOpen,
				id: StepID("LEGION-209", 3, accepting5, 0), generation: 3}
			if got := readStepStartRow(t, pool, "LEGION-209", accepting5); got != acceptance {
				t.Fatalf("the acceptance's row after the boot = %+v, want %+v, with no moment", got, acceptance)
			}
			var momentless bool
			if err := pool.QueryRow(t.Context(), `select started_at is null and record->'started_at' is null from step_starts where issue = 'LEGION-209'`).
				Scan(&momentless); err != nil || !momentless {
				t.Fatalf("the acceptance's row holds a moment = %t, %v; want none in the column and none in the kept record", !momentless, err)
			}
			var others int
			if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue not in ('LEGION-208', 'LEGION-209')`).Scan(&others); err != nil || others != 0 {
				t.Fatalf("rows of the other issues = %d, %v; want none for an issue at admitted or in the operator's tree", others, err)
			}
			if got := len(stepWrites(t, pool, "LEGION-209")); got != 0 {
				t.Fatalf("the boot queued %d step records of the acceptance, want none", got)
			}
			if got := len(stepWrites(t, pool, "LEGION-208")); got != written {
				t.Fatalf("the boot queued %d step records, want none", got-written)
			}
			if again := openUncountedRuns(t, pool, engine); again != 0 || readStepStartRow(t, pool, "LEGION-208", testing3) != want {
				t.Fatalf("a second boot opened %d runs and left the row %+v; want none and the row unchanged", again, readStepStartRow(t, pool, "LEGION-208", testing3))
			}

			move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			after := stepWrites(t, pool, "LEGION-208")[written:]
			if len(after) != 2 {
				t.Fatalf("writes after the move = %+v, want the end of the tester's run and the start of reviewing", after)
			}
			assertEnd(t, after[0], "step", 3, 1, "passed", nil)
			if end := after[0]; end.ID != want.id || end.Agent != tester || end.StartedAt == nil || !end.StartedAt.Equal(raised) {
				t.Fatalf("the end = %+v, want the record %s, the tester's, started at %s", end, want.id, raised)
			}
			want.run = record.RunEnded
			if ended := readStepStartRow(t, pool, "LEGION-208", testing3); ended != want {
				t.Fatalf("the tester's row after its end = %+v, want %+v", ended, want)
			}
		})
	}
}

// openUncountedRuns runs the boot's pass in a transaction of its own and answers how many runs it
// opened.
func openUncountedRuns(t *testing.T, pool *pgxpool.Pool, engine *Engine) int {
	t.Helper()
	var opened int
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		opened, err = engine.OpenUncountedRuns(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatalf("open the uncounted runs: %v", err)
	}
	return opened
}

// stepStartRow is what step_starts holds of the latest run of one place: its count, the claim and
// the moment of its start, its mark, and the id and the generation of the record that start kept.
type stepStartRow struct {
	starts     int64
	agent      string
	startedAt  time.Time
	run        record.StepRun
	id         string
	generation uint64
}

// readStepStartRow is the latest run of place on issue.
func readStepStartRow(t *testing.T, pool *pgxpool.Pool, issue string, place record.StepPlace) stepStartRow {
	t.Helper()
	var row stepStartRow
	var at *time.Time
	if err := pool.QueryRow(t.Context(), `select starts, claim, started_at, run, coalesce(record->>'id', ''), coalesce((record->>'generation')::bigint, 0)
		from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1`, issue, place.Task, place.Kind, place.Place).
		Scan(&row.starts, &row.agent, &at, &row.run, &row.id, &row.generation); err != nil {
		t.Fatalf("read the row of %s %+v: %v", issue, place, err)
	}
	if at != nil {
		row.startedAt = at.UTC()
	}
	return row
}
