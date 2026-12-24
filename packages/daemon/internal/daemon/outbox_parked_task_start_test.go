package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestOutboxKeepsTheCurrentTasksStartBehindAParkedLaunchOfAnEndedTask(t *testing.T) {
	t.Parallel()
	const (
		key        = "LEGION-208"
		role       = claim.RoleImplementer
		generation = 1
	)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := &waveClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Shared worker", Phase: phase.Implementing,
		Generation: generation, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	token := mustClaimToken(t, key, role)
	ids := make(map[string]record.TaskID, 2)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "shared-worker-plan", GivenBy: "owner", GivenAt: clock.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, name := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: name, PlanVersion: 1,
				BlockText: "Implement task " + name + ".", State: record.TaskWaiting})
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: name, Position: place.Position,
				Role: string(role), Type: "implementation", AgentKey: "worker", Agent: "implementer"})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			id := storedTaskID(t, tx, records, key, generation, task.Task)
			ids[task.Task] = id
			if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the plan of two tasks sharing a worker: %v", err)
	}
	holdSlot(t, pool, key)
	claims := outboxTreeStore(t, pool, key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	w := &workflowRuntime{pool: pool, records: records}
	sup.deps.Store, sup.deps.StepStands, sup.deps.LeftWorkflow = claims, w.stepStands, record.OutOfWorkflow
	sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, time.Minute)
	var built atomic.Pointer[supervise.Claim]
	sup.deps.Specs = finalTaskFenceSpecs{base: recordSpecs{read: w.recordedIssue}, after: func(_ context.Context, c supervise.Claim) error {
		built.Store(&c)
		return nil
	}}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
		Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the shared worker: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: claims, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: clock.Now}
	runOutbox := func() {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		machine.Wait()
	}
	start := func(task string, entry int64) (record.Run, int64) {
		t.Helper()
		var run record.Run
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.MoveTask(ctx, tx, ids[task], place, record.TaskRunning); err != nil {
				return err
			}
			at, work := clock.Now(), "Implement task "+task+"."
			var err error
			run, err = records.StartRun(ctx, tx, ids[task], place, record.RunStart{Claim: token, StartedAt: at,
				Entry: record.RunEntry{Entry: entry, Task: work, Given: work}, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, generation, ref.Place(), ref.Starts()), Task: task, Step: 1,
						Kind: record.PlaceStep, Role: string(role), Agent: string(token), Generation: generation, StartedAt: &at}
				}})
			if err != nil {
				return err
			}
			return workflow.StartOrOwe(ctx, tx, records, key, record.SuperviseRequest{Op: "start", Tree: key, Role: role,
				Phase: issue.Phase, PlanTask: task, Entry: entry, Task: work, Generation: generation, Agent: "key:worker"}, at)
		}); err != nil {
			t.Fatalf("queue the start of %s: %v", task, err)
		}
		var row int64
		if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'planTask' = $2`, key, task).Scan(&row); err != nil {
			t.Fatalf("read the queued start of %s: %v", task, err)
		}
		return run, row
	}

	a, rowA := start("a", 1)
	runOutbox()
	parked := machine.View()
	if parked.WakeWaiting == nil || parked.WakeWaiting.Kind != supervise.WakeLaunch || parked.Claim.State != supervise.StateLaunching ||
		parked.Claim.Locator != nil || parked.Claim.LaunchFrom != supervise.WorkflowLaunch(rowA) || parked.Claim.Start.PlanTask != "a" || built.Load() != nil {
		t.Fatalf("task A row %d must be parked before the runtime or spec: claim %+v, wake %+v, built %+v", rowA, parked.Claim, parked.WakeWaiting, built.Load())
	}

	b, rowB := start("b", 2)
	runOutbox()
	var retryAt time.Time
	var attempts int
	err = pool.QueryRow(ctx, `select next_at, attempts from outbox where id = $1`, rowB).Scan(&retryAt, &attempts)
	switch {
	case err == nil:
		if attempts == 0 {
			t.Fatalf("task B row %d was still unattempted while A waited", rowB)
		}
	case errors.Is(err, pgx.ErrNoRows):
		if got := machine.Claim().LastStartRow; got != rowB {
			t.Fatalf("task B row %d vanished without reaching the claim; LastStartRow=%d", rowB, got)
		}
	default:
		t.Fatalf("read the fate of task B row %d: %v", rowB, err)
	}
	if got := launchesOf(rt, token); len(got) != 0 {
		t.Fatalf("the shared worker started before the pacing released it: %+v", got)
	}

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, ended, err := records.EndRun(ctx, tx, a.Ref, ""); err != nil || !ended {
			return fmt.Errorf("end A's exact run: ended=%t, error=%v", ended, err)
		}
		live, found, err := records.Run(ctx, tx, b.Ref)
		if err != nil || !found || live.Mark != record.RunOpen {
			return fmt.Errorf("B's exact run must remain open: found=%t, mark=%q, error=%v", found, live.Mark, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clock.advanceTo(parked.WakeWaiting.At)
	machine.Wait()
	if len(launchesOf(rt, token)) == 0 {
		clock.advanceTo(retryAt)
		runOutbox()
		if wake := machine.View().WakeWaiting; wake != nil && wake.Kind == supervise.WakeLaunch {
			clock.advanceTo(wake.At)
			machine.Wait()
		}
	}

	launches, spec := launchesOf(rt, token), built.Load()
	if len(launches) != 1 || spec == nil || spec.LaunchFrom != supervise.WorkflowLaunch(rowB) ||
		spec.Start.PlanTask != "b" || launches[0].Spec.Generation != spec.Generation {
		t.Fatalf("task B row %d must start once under its own authority after task A row %d ends; got %d launches, built %+v, claim %+v",
			rowB, rowA, len(launches), spec, machine.Claim())
	}
	got, found, err := claims.ReadClaim(ctx, token)
	if err != nil || !found || got.Locator == nil || got.Pending == nil || got.Pending.ID != fmt.Sprintf("outbox:%d", rowB) ||
		got.Pending.PlanTask != "b" || got.Pending.Entry != b.Entry.Entry || got.Pending.Task != "Implement task b." ||
		outboxRowsOfKind(t, pool, key, record.OutboxKindSupervise) != 0 {
		t.Fatalf("task B row %d must finish with its own pending work and process: found=%t, error=%v, claim %+v", rowB, found, err, got)
	}
}

type finalTaskFenceSpecs struct {
	base  supervise.Specs
	after func(context.Context, supervise.Claim) error
}

func (s finalTaskFenceSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.base.SpawnSpec(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	return spec, s.after(ctx, c)
}
