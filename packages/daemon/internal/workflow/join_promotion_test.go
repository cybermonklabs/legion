package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A re-admitted tree's promotion of the reviewer of tester+reviewer, after the tester reported,
// starts the reviewer again at its own step: a new run of step 4 under a new entry, whose start is
// the reviewer's resume task. The task still stands at the tester's step, so the tester's run goes
// on untouched. The fault it catches is a promotion that hands the core the reviewer's start at
// step 4, which the core takes only at the place its task stands at: the reviewer's run ends and
// nothing starts it again, so it raises no entry and writes no record of what it took.
func TestPromotingAJoinedReviewerStartsItsOwnStepAgain(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	testerReports(t, pool, engine, root.Key, "pass", headOne, "test-1", 0)
	before := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)

	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.startPromotedOn(ctx, tx, issue, claim.RoleReviewer)
	})

	if got := joinStepStarts(t, pool, root.Key); got[3] != "1 open "+headOne || !strings.HasPrefix(got[4], "2 open ") {
		t.Fatalf("the starts of the join's steps after the reviewer's promotion = %v, want the tester's first run going on and the reviewer's second run open", got)
	}
	after := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)
	if after.Entry.Entry != before.Entry.Entry+1 || after.Ref.Place().Place != 4 {
		t.Fatalf("the reviewer's entry after its promotion = %d on %+v, want %d on step 4", after.Entry.Entry, after.Ref.Place(), before.Entry.Entry+1)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if !slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.ResumeTask && start.Entry == after.Entry.Entry && strings.Contains(start.Task, "Phase: reviewing.")
	}) {
		t.Fatalf("the reviewer's starts after its promotion = %+v, want a resume task of its own step, in reviewing, at entry %d", starts, after.Entry.Entry)
	}
}

// A re-admitted tree's promotion of tester+reviewer while both still run starts each of them again
// at its own step, as the promotion of a step of its own starts it: a new run under a new entry,
// whose start is that step's own resume task and names the re-admission. Admission promotes
// both in one fact, the tester first.
// The fault it catches is a fact that holds one start of a task for the core, the later
// promotion's, so the core's start of the group finds the tester started already, or composes a
// fresh start of it that is no resume task and names no re-admission.
func TestPromotingBothJoinedStepsStartsEachOnItsOwnResume(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	steps := []struct {
		role  claim.Role
		place int
		phase string
	}{{claim.RoleTester, 3, "Phase: testing."}, {claim.RoleReviewer, 4, "Phase: reviewing."}}
	before := map[claim.Role]int64{}
	for _, step := range steps {
		before[step.role] = roleEntryOf(t, pool, engine, root.Key, step.role).Entry.Entry
	}
	readmission := &record.Readmission{Issue: root.Key, Seq: 7}

	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		for _, step := range steps {
			s, err := engine.PromotedScope(ctx, tx, issue, step.role)
			if err != nil {
				return err
			}
			if _, err := engine.StartPromotedWorker(ctx, tx, s, step.role, false, readmission); err != nil {
				return err
			}
		}
		return nil
	})

	if got := joinStepStarts(t, pool, root.Key); !strings.HasPrefix(got[3], "2 open ") || !strings.HasPrefix(got[4], "2 open ") {
		t.Fatalf("the starts of the join's steps after the promotion = %v, want each step's second run open", got)
	}
	for _, step := range steps {
		after := roleEntryOf(t, pool, engine, root.Key, step.role)
		if after.Entry.Entry != before[step.role]+1 || after.Ref.Place().Place != step.place {
			t.Fatalf("the %s's entry after the promotion = %d on %+v, want %d on step %d", step.role, after.Entry.Entry, after.Ref.Place(),
				before[step.role]+1, step.place)
		}
		starts := roleStartsOf(t, pool, root.Key, step.role)
		if !slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
			return start.ResumeTask && start.Readmission != nil && *start.Readmission == *readmission && start.Entry == after.Entry.Entry &&
				strings.Contains(start.Task, step.phase)
		}) {
			t.Fatalf("the %s's starts after the promotion = %+v, want a resume task of its own step (%q) at entry %d naming the re-admission %+v",
				step.role, starts, step.phase, after.Entry.Entry, *readmission)
		}
	}
}

func TestPromotedWorkerWaitsForItsTaskJoin(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	joinWaits(t, pool, root.Key, root.Generation, "d")
	const work = "Carry the task's existing start through the join."
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.KeepWaitedStart(t.Context(), tx, root.Key, root.Generation, "d", record.WaitedStart{StartTask: work})
	})
	readmission := &record.Readmission{Issue: root.Key, Seq: 7}

	onTask(t, pool, engine, root.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		held, err := engine.StartPromotedWorker(ctx, tx, s, claim.RoleImplementer, false, readmission)
		if held {
			t.Fatal("the promotion held the issue for children, want only the task's join wait")
		}
		return err
	})

	if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "d"); len(starts) != 0 {
		t.Fatalf("promotion queued %d starts before the join ended, want none", len(starts))
	}
	assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitJoin)
	if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"d at 1"}) {
		t.Fatalf("promotion queued join rows %v, want d's join in generation 1", rows)
	}
	if kept := tasks["d"].WaitedStart; kept.Readmission == nil || *kept.Readmission != *readmission || kept.StartTask != work {
		t.Fatalf("promotion left waited start %+v, want the existing task and the re-admission", kept)
	}

	joinEnds(t, pool, engine, root.Key, "d")

	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "d")
	if len(starts) != 1 || starts[0].Readmission == nil || *starts[0].Readmission != *readmission ||
		!strings.Contains(starts[0].Task, work) {
		t.Fatalf("after the join ended, starts = %+v, want one start with the existing work and the re-admission", starts)
	}
}
