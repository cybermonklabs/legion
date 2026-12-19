package daemon

// A task_branch row decides which needs to join on its read of the plan, joins them on GitHub
// holding no transaction, and then applies the end of the join as a fact, which the workflow
// writes onto the task where the task's step waits for that join. Each test here opens that window
// inside the row's own GitHub call, the merge of the need c, and makes there the store writes of a
// fact that can land in it, under the lock every fact applies under (intake.SerializeFacts), as
// that fact makes them. A plan of several tasks with needs, which register_plan takes, reaches the
// window; these plans are the state the start of tasks leaves it in.

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// newWindowRig is newTaskBranchRig whose fake GitHub runs during once, outside any transaction of
// the executor, when it is asked to merge task c's head into another branch: between the row's read
// of the plan and its write of the join's conflicts. A nil during runs nothing.
func newWindowRig(t *testing.T, during func(rig *taskBranchRig), tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	rig := newTaskBranchRig(t, tasks...)
	c := rig.branch(t, "c")
	var once sync.Once
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if during == nil || r.Method != http.MethodPost || r.URL.Path != "/repos/acme/widgets/merges" {
			return false
		}
		head, err := rig.github.TryHead(c)
		if err != nil {
			t.Errorf("read task c's head for the window: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		if requestFields(t, r)["head"] == head {
			once.Do(func() { during(rig) })
		}
		return false
	})
	return rig
}

// asAFact runs write in a transaction of its own that first takes the lock every fact applies
// under (serializedTx), as each fact whose store writes it makes does. It runs on the fake
// GitHub's goroutine, so a failure is reported, not fatal.
func asAFact(t *testing.T, rig *taskBranchRig, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := serializedTx(context.Background(), rig.pool, "take the fact lock", write); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

// laterVersionDropsC is the store writes of the owner's stop of task d (taskStopped's StopTask)
// and of a later version that changes d's needs to a alone (planGiven: givenRows through PutPlan,
// then the start again of the changed stopped task at its first step, whose step waits for the
// join of its needs again, one attempt after the last: startAgain).
func laterVersionDropsC(ctx context.Context, rig *taskBranchRig, tx pgx.Tx) error {
	issue := taskBranchIssue
	v2 := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(2, []plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: []string{"a"}}})
	task, err := recordtest.TaskOf(ctx, tx, rig.records, issue.Key, issue.Generation, "d")
	if err != nil {
		return err
	}
	if err := rig.records.StopTask(ctx, tx, task, "task d of LEGION-208 was stopped by its owner"); err != nil {
		return err
	}
	if err := rig.records.PutPlan(ctx, tx, v2, rows, steps); err != nil {
		return err
	}
	return rig.startAgain(ctx, tx, "d", "the owner gave version 2 of the plan while task d was stopped")
}

// readmitted is the store writes of admission's re-admission of the issue as an orphan root of
// its own (admit's readmit): the plan carried to the next generation, with its run (carried) or
// from its start, the record of a carried run's start with it (CarryRunRetro), and the record at
// that generation where the carried rows put it.
func readmitted(ctx context.Context, rig *taskBranchRig, tx pgx.Tx, carried bool) error {
	next := taskBranchIssue
	next.Generation++
	if err := rig.records.CarryPlan(ctx, tx, next.Key, taskBranchIssue.Generation, next.Generation, carried); err != nil {
		return err
	}
	if carried {
		if err := rig.records.CarryRunRetro(ctx, tx, next.Key, taskBranchIssue.Generation, next.Generation, next.Tree); err != nil {
			return err
		}
	}
	return daemontest.WriteIssue(ctx, tx, rig.records, next)
}

// conflictingNeeds gives tasks a and c work that conflicts and starts d once they finished
// (begin), so the join of c into d's branch, which starts at a's head, is refused as a conflict,
// and answers a's head.
func conflictingNeeds(t *testing.T, rig *taskBranchRig) string {
	t.Helper()
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")
	rig.begin(t, "d")
	return a
}

// holdsOnlyItsNeeds fails where task d's row records as a conflict the join of a need d does not
// hold.
func holdsOnlyItsNeeds(t *testing.T, rig *taskBranchRig) {
	t.Helper()
	d := rig.task(t, "d")
	for _, id := range d.JoinConflicts {
		if !slices.Contains(d.Needs, id) {
			t.Errorf("task d (version %d) needs %v and its row records the join of %s as a conflict: a need it does not hold", d.PlanVersion, d.Needs, id)
		}
	}
}

// The join's conflicts are written onto the task only where its step waits for that join: a later
// version that changes the task's needs while the row joins them on GitHub starts the task again,
// whose start waits for a join of its own, so the end of the row's join changes nothing, and the
// next row joins the needs the task holds then. The controls: a conflict of a need the task holds
// is recorded, and a later version taken before the row runs is joined as it stands.
func TestTheJoinsConflictsNameOnlyNeedsTheTaskHolds(t *testing.T) {
	t.Parallel()
	t.Run("control: a conflict of a need d holds is recorded", func(t *testing.T) {
		rig := newWindowRig(t, nil, twoNeeds...)
		conflictingNeeds(t, rig)
		rig.run(t, "d")
		if got := rig.task(t, "d").JoinConflicts; !slices.Equal(got, []string{"c"}) {
			t.Fatalf("task d's join conflicts = %v, want [c]", got)
		}
		holdsOnlyItsNeeds(t, rig)
	})
	t.Run("control: the later version before the row", func(t *testing.T) {
		rig := newWindowRig(t, nil, twoNeeds...)
		conflictingNeeds(t, rig)
		asAFact(t, rig, "give the later version that drops c from d's needs", func(ctx context.Context, tx pgx.Tx) error {
			return laterVersionDropsC(ctx, rig, tx)
		})
		rig.run(t, "d")
		if d := rig.task(t, "d"); d.PlanVersion != 2 || !slices.Equal(d.Needs, []string{"a"}) || len(d.JoinConflicts) != 0 {
			t.Fatalf("task d = version %d, needs %v, join conflicts %v; want version 2, needs [a], none", d.PlanVersion, d.Needs, d.JoinConflicts)
		}
	})
	t.Run("the later version inside the row's window", func(t *testing.T) {
		rig := newWindowRig(t, func(rig *taskBranchRig) {
			asAFact(t, rig, "give the later version that drops c from d's needs", func(ctx context.Context, tx pgx.Tx) error {
				return laterVersionDropsC(ctx, rig, tx)
			})
		}, twoNeeds...)
		a := conflictingNeeds(t, rig)
		row, err := rig.queue("d")
		if err != nil {
			t.Fatalf("queue task d's row: %v", err)
		}

		if err := rig.execute(row); err != nil {
			t.Fatalf("the row whose task changed while it joined answered %v, want it run: the end of its join changes nothing", err)
		}

		holdsOnlyItsNeeds(t, rig)
		if d := rig.task(t, "d"); d.StepWait != record.StepWaitJoin {
			t.Fatalf("task d after the row whose join it no longer waits for waits for %q, want its own join", d.StepWait)
		}
		rig.run(t, "d")
		d := rig.task(t, "d")
		if d.PlanVersion != 2 || !slices.Equal(d.Needs, []string{"a"}) || len(d.JoinConflicts) != 0 {
			t.Fatalf("task d after the row's next run = version %d, needs %v, join conflicts %v; want version 2, needs [a], none", d.PlanVersion, d.Needs, d.JoinConflicts)
		}
		if head := rig.github.Head(t, d.BranchOf(taskBranchIssue.Key)); head != a {
			t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
		}
	})
}

// The join's conflicts reach the generation the run goes on at: admission's re-admission of the
// issue as an orphan root, which carries the run to a new generation in the same branches, lands
// while the row joins, so the end of the row's join, of the generation the issue left, changes
// nothing, and the row of the join the settle of the re-admission queues at the new generation
// (workflow's joinAgain) writes what its join found onto the carried task. The controls: a
// re-admission after the row carries the conflicts the row wrote, and a re-admission that starts
// the plan from its start gets none, since its task's first start there joins its needs itself.
func TestTheJoinsConflictsReachTheGenerationTheRunGoesOnAt(t *testing.T) {
	t.Parallel()
	next := taskBranchIssue.Generation + 1
	t.Run("control: the re-admission after the row", func(t *testing.T) {
		rig := newWindowRig(t, nil, twoNeeds...)
		conflictingNeeds(t, rig)
		rig.run(t, "d")
		asAFact(t, rig, "re-admit the orphan with its run", func(ctx context.Context, tx pgx.Tx) error {
			return readmitted(ctx, rig, tx, true)
		})
		if got := rig.taskAt(t, next, "d").JoinConflicts; !slices.Equal(got, []string{"c"}) {
			t.Fatalf("task d at generation %d holds join conflicts %v, want [c]", next, got)
		}
	})
	t.Run("the re-admission that carries the run inside the row's window", func(t *testing.T) {
		rig := newWindowRig(t, func(rig *taskBranchRig) {
			asAFact(t, rig, "re-admit the orphan with its run", func(ctx context.Context, tx pgx.Tx) error {
				return readmitted(ctx, rig, tx, true)
			})
		}, twoNeeds...)
		conflictingNeeds(t, rig)
		rig.run(t, "d")
		if got := rig.taskAt(t, next, "d").JoinConflicts; len(got) != 0 {
			t.Fatalf("task d at generation %d after the row of generation %d holds join conflicts %v, want none: that join ended at a generation the issue left",
				next, taskBranchIssue.Generation, got)
		}
		row, err := rig.queueAt(next, "d")
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.execute(row); err != nil {
			t.Fatalf("execute the branch row of task d at generation %d: %v", next, err)
		}
		if got := rig.taskAt(t, next, "d").JoinConflicts; !slices.Equal(got, []string{"c"}) {
			t.Fatalf("task d at generation %d, the run carried on, holds join conflicts %v after its own row; its branch lacks c's work, want [c]", next, got)
		}
	})
	t.Run("control: the re-admission that starts the plan from its start inside the row's window", func(t *testing.T) {
		rig := newWindowRig(t, func(rig *taskBranchRig) {
			asAFact(t, rig, "re-admit the orphan without its run", func(ctx context.Context, tx pgx.Tx) error {
				return readmitted(ctx, rig, tx, false)
			})
		}, twoNeeds...)
		conflictingNeeds(t, rig)
		rig.run(t, "d")
		if d := rig.taskAt(t, next, "d"); d.State != record.TaskWaiting || d.Branch != "" || len(d.JoinConflicts) != 0 {
			t.Fatalf("task d at generation %d = %s on branch %q with join conflicts %v, want waiting with no branch and none: its first start joins its needs",
				next, d.State, d.Branch, d.JoinConflicts)
		}
	})
}

// The end of the join applies under the lock every fact applies under, not merely again: a later
// version whose fact holds that lock when the row comes to apply it is the version the end of the
// join reads, so the row waits for the fact's commit, and its end changes nothing, since the task
// no longer waits for that join; the row of the task's next join joins the needs the task holds
// then. An end read beside the lock would read the version the fact has
// not committed yet, and write c's conflict onto a task that no longer needs c.
func TestTheJoinsConflictsAreJudgedUnderTheFactLock(t *testing.T) {
	t.Parallel()
	held := make(chan pgx.Tx, 1)
	rig := newWindowRig(t, func(rig *taskBranchRig) {
		ctx := context.Background()
		tx, err := rig.pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
		if err != nil {
			t.Errorf("begin the later version's fact: %v", err)
			return
		}
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			t.Errorf("take the fact lock: %v", err)
		}
		if err := laterVersionDropsC(ctx, rig, tx); err != nil {
			t.Errorf("give the later version that drops c from d's needs: %v", err)
		}
		held <- tx
	}, twoNeeds...)
	a := conflictingNeeds(t, rig)
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- rig.execute(row) }()
	var fact pgx.Tx
	select {
	case fact = <-held:
	case err := <-done:
		t.Fatalf("the row answered %v before the later version's fact held the lock", err)
	}
	testwait.Eventually(t, "the row's write to wait for the fact that holds the lock", func() bool {
		var waiting int
		if err := rig.pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			return false
		}
		return waiting == 1
	})
	if err := fact.Commit(context.Background()); err != nil {
		t.Fatalf("commit the later version's fact: %v", err)
	}

	err = <-done

	holdsOnlyItsNeeds(t, rig)
	if err != nil {
		t.Errorf("the row whose task a fact changed while it waited to apply its end answered %v, want it run: its end changes nothing", err)
	}
	rig.run(t, "d")
	d := rig.task(t, "d")
	if d.PlanVersion != 2 || !slices.Equal(d.Needs, []string{"a"}) || len(d.JoinConflicts) != 0 {
		t.Fatalf("task d after the row's next run = version %d, needs %v, join conflicts %v; want version 2, needs [a], none", d.PlanVersion, d.Needs, d.JoinConflicts)
	}
	if head := rig.github.Head(t, d.BranchOf(taskBranchIssue.Key)); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
}
