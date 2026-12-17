package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The task of a fix (supervise.Delivery.Fix) runs beside the step its task stands at, so the
// supervisor's judge of a queued task (workflowRuntime.stepStands) reads it by the fix and not by
// that step's run (fixStands), and so does the outbox's fence of a fix's start
// (outboxStartStands). It stands while that fix is its task's running fix, whatever phase the issue
// stands in: in reviewing beside the reviewer's run, for a task of no run, for a task that names no
// plan task (the issue's task, record.TaskFixOf), and with the task held for the fix. It does not
// stand before the fix runs, while the fix still reads its failed job, on another run, for another
// fix while this one runs, once the fix ended, or once the next fix runs. A task of no fix keeps
// the run's rule, which is the control: in reviewing the reviewer's task stands and the
// implementer's, whose step runs no run, does not; once the task is held, the reviewer's does not
// either, while the fix's still does. These are the rows of record's PhaseHolds and HoldsStart
// tests (TestAFixTaskHoldsWhileItsFixRuns, and "a fix's start is fenced by its actual running
// number"), whose rule the run-based fence holds now that both functions are gone.
func TestAFixsTaskStandsWhileItsFixRunsWhateverThePhase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const (
		key  = "LEGION-208"
		head = "c0de0000000000000000000000000000000000aa"
	)
	task := planwords.DefaultTask
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "a fix beside the review", Phase: phase.Reviewing, Generation: 3, Status: "in_progress",
		Rank: "00000", LastDispatchSeq: 1}
	v := record.PlanVersion{Issue: key, Generation: 3, Version: 0, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: 3, Task: task, BlockText: "The project's default steps.", StepsByDefault: true,
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: 3, Task: task, Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"},
		{Issue: key, Generation: 3, Task: task, Position: 2, Role: "reviewer", Type: planwords.TypeReview, Agent: "reviewer"},
	}
	write := func(what string, f func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(ctx, pool, f); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("seed the plan of "+key, func(ctx context.Context, tx pgx.Tx) error { return records.PutPlan(ctx, tx, v, tasks, steps) })
	putOutboxIssue(t, pool, records, issue)
	// The reviewer's run of the task's step, under the reviewer's own claim: the run a task of no
	// fix is judged by.
	reviewer := supervise.Claim{Issue: key, Role: claim.RoleReviewer, Token: mustClaimToken(t, key, claim.RoleReviewer)}
	implementer := supervise.Claim{Issue: key, Role: claim.RoleImplementer, Token: mustClaimToken(t, key, claim.RoleImplementer)}
	write("start the reviewer's run", func(ctx context.Context, tx pgx.Tx) error {
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		old, found, err := records.LatestRun(ctx, tx, key, place.StepPlace(task))
		if err != nil {
			return err
		}
		if found && old.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
				return err
			}
		}
		at := time.Now().UTC()
		_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 3, task), place, record.RunStart{Claim: reviewer.Token,
			StartedAt: at, Entry: record.RunEntry{Entry: 1}, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
					Agent: string(reviewer.Token), Generation: 3, StartedAt: &at}
			}})
		return err
	})
	// fix n of the task at run 3, as its start writes it: reading its failed job, to run the task's
	// first step again. running is the same fix once its start raised its entry.
	fix := func(n int) record.TaskFix {
		return record.TaskFix{Issue: key, Generation: 3, Task: task, Fix: n, State: record.FixReading, Check: "k-ci", Head: head, Place: 1}
	}
	running := func(n int, entry int64) record.TaskFix {
		f := fix(n)
		f.State, f.Entry = record.FixRunning, entry
		return f
	}

	stands := (&workflowRuntime{pool: pool, records: records}).stepStands
	type ask struct {
		name string
		c    supervise.Claim
		d    supervise.Delivery
		want bool
	}
	// fixTask is the implementer's task of fix n, queued for phase implementing at generation, of
	// planTask ("" for none).
	fixTask := func(n int, generation uint64, planTask string) supervise.Delivery {
		return supervise.Delivery{ID: "fix-task", Phase: phase.Implementing, Generation: generation, PlanTask: planTask, Fix: n}
	}
	judge := func(when string, asks ...ask) {
		t.Helper()
		for _, a := range asks {
			got, err := stands(ctx, a.c, a.d)
			if err != nil || got != a.want {
				t.Errorf("%s: stepStands of %s = %t, %v; want %t", when, a.name, got, err, a.want)
			}
		}
	}
	// fence is the outbox's fence of the implementer's start of fix n (outboxStartStands).
	fence := func(when string, n int, want bool) {
		t.Helper()
		var got bool
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = outboxStartStands(ctx, tx, records, key, implementer.Token, record.SuperviseRequest{Op: "start", Tree: key,
				Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 3, PlanTask: task, Fix: n})
			return err
		})
		if err != nil || got != want {
			t.Errorf("%s: the outbox's fence of a start of fix %d = %t, %v; want %t", when, n, got, err, want)
		}
	}

	judge("before any fix", ask{"fix 1's task", implementer, fixTask(1, 3, task), false})
	fence("before any fix", 1, false)

	write("put fix 1 reading its job", func(ctx context.Context, tx pgx.Tx) error { return records.PutFix(ctx, tx, fix(1)) })
	judge("while fix 1 reads its job", ask{"fix 1's task", implementer, fixTask(1, 3, task), false})

	write("run fix 1", func(ctx context.Context, tx pgx.Tx) error { return records.UpdateFix(ctx, tx, running(1, 7)) })
	judge("while fix 1 runs in reviewing",
		ask{"fix 1's task", implementer, fixTask(1, 3, task), true},
		ask{"fix 1's task of no run", implementer, fixTask(1, 0, task), true},
		ask{"fix 1's task that names no plan task", implementer, fixTask(1, 3, ""), true},
		ask{"fix 1's task of another run", implementer, fixTask(1, 2, task), false},
		ask{"fix 2's task", implementer, fixTask(2, 3, task), false},
		ask{"the implementer's task of no fix", implementer, supervise.Delivery{ID: "task", Phase: phase.Implementing, Generation: 3, PlanTask: task}, false},
		ask{"the reviewer's task of no fix", reviewer, supervise.Delivery{ID: "task", Phase: phase.Reviewing, Generation: 3, PlanTask: task}, true})
	fence("while fix 1 runs in reviewing", 1, true)
	fence("while fix 1 runs in reviewing", 2, false)
	fence("while fix 1 runs in reviewing", 0, false)

	write("hold the task for its fix", func(ctx context.Context, tx pgx.Tx) error {
		return records.HoldTask(ctx, tx, storedTaskID(t, tx, records, key, 3, task), record.HoldForFix)
	})
	judge("with the task held for fix 1",
		ask{"fix 1's task", implementer, fixTask(1, 3, task), true},
		ask{"the reviewer's task of no fix", reviewer, supervise.Delivery{ID: "task", Phase: phase.Reviewing, Generation: 3, PlanTask: task}, false})
	fence("with the task held for fix 1", 1, true)

	ended := running(1, 7)
	ended.State = record.FixEnded
	write("end fix 1", func(ctx context.Context, tx pgx.Tx) error { return records.UpdateFix(ctx, tx, ended) })
	judge("once fix 1 ended", ask{"fix 1's task", implementer, fixTask(1, 3, task), false})
	fence("once fix 1 ended", 1, false)

	write("put fix 2 reading its job", func(ctx context.Context, tx pgx.Tx) error { return records.PutFix(ctx, tx, fix(2)) })
	judge("while fix 2 reads its job",
		ask{"fix 1's task", implementer, fixTask(1, 3, task), false},
		ask{"fix 2's task", implementer, fixTask(2, 3, task), false})

	write("run fix 2", func(ctx context.Context, tx pgx.Tx) error { return records.UpdateFix(ctx, tx, running(2, 8)) })
	judge("while fix 2 runs",
		ask{"fix 1's task", implementer, fixTask(1, 3, task), false},
		ask{"fix 2's task", implementer, fixTask(2, 3, task), true})
	fence("while fix 2 runs", 1, false)
	fence("while fix 2 runs", 2, true)
}
