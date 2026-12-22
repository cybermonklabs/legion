package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start that names a phase and gives no task, as a re-admission's start of a member's other role
// writes it (admit's startMidPhaseMembers: no task, plan task or entry), is judged by the outbox at
// the claim's run of that phase, and its launch must keep that run's task (StartWork.PlanTask), so
// the launch gate judges the launch at that task and never picks one again from the claim's runs.
// Here the outbox judges the start at the claim's open run of task a, which raised no entry. While
// the start's spawn spec is built, after the outbox's fence and before the gate's read, a's run ends
// and the same claim opens a run of task b. The stored start names task a, and the gate refuses the
// launch: nothing is spawned.
//
// The negative control is the outbox without the pin (the lines that set work.PlanTask for a start
// that gives no task): the stored start names no task, the gate's blank task adds no restriction,
// and b's open run lets the launch start, so the runtime is asked for one process.
func TestAWorkFreeStartKeepsTheTaskOfTheRunItsFenceJudged(t *testing.T) {
	t.Parallel()
	const (
		key        = "LEGION-214"
		role       = claim.RoleImplementer
		generation = 1
	)
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
		Generation: generation, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	token := mustClaimToken(t, key, role)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "two-task-plan", GivenBy: "owner", GivenAt: now}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Implement " + task + ".",
			State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: 1, Role: string(role),
			Type: "implementation", AgentKey: "worker", Agent: "implementer"})
	}
	// openRun opens the claim's run of task at place, one whose start raised no entry, as
	// admission's start of a member's step and the boot's run of a step no start counted open one.
	openRun := func(ctx context.Context, tx pgx.Tx, task string, at time.Time) (record.Run, error) {
		id := storedTaskID(t, tx, records, key, generation, task)
		if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
			return record.Run{}, err
		}
		opened, err := records.OpenUncountedStep(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: 1, Kind: record.PlaceStep, Role: string(role), Agent: string(token),
					Generation: generation, StartedAt: &at}
			}})
		if err != nil || !opened {
			return record.Run{}, fmt.Errorf("open task %s's uncounted run: opened=%t, error=%v", task, opened, err)
		}
		run, found, err := records.LatestRun(ctx, tx, key, place.StepPlace(task))
		if err != nil || !found || run.Entry.Entry != 0 || run.Mark != record.RunOpen {
			return record.Run{}, fmt.Errorf("read task %s's entry-less open run: found=%t, entry=%d, mark=%q, error=%v",
				task, found, run.Entry.Entry, run.Mark, err)
		}
		return run, nil
	}
	var runA record.Run
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		var err error
		if runA, err = openRun(ctx, tx, "a", now.Add(-2*time.Second)); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: role, Generation: generation,
			Phase: phase.Implementing}, now)
		if err != nil {
			return err
		}
		_, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("seed the claim's run of task a and the work-free start: %v", err)
	}
	holdSlot(t, pool, key)
	claims := outboxTreeStore(t, pool, key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = claims
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	// The boundary runs once, at the first spawn spec: it reads the stored start, then ends a's run and
	// opens b's. moved is set only once that write committed, and boundaryErr keeps any failure, since
	// the outbox's lane does not return a row's error (RunOnce).
	var stored string
	var called, moved bool
	var boundaryErr error
	sup.deps.Specs = finalTaskFenceSpecs{base: sup.deps.Specs, after: func(ctx context.Context, _ supervise.Claim) error {
		if called {
			return nil
		}
		called = true
		got, found, err := claims.ReadClaim(ctx, token)
		if err != nil || !found {
			boundaryErr = fmt.Errorf("read the stored start at its spawn spec: found=%t, error=%v", found, err)
			return boundaryErr
		}
		stored = got.Start.PlanTask
		boundaryErr = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, ended, err := records.EndRun(ctx, tx, runA.Ref, ""); err != nil || !ended {
				return fmt.Errorf("end task a's run: ended=%t, error=%v", ended, err)
			}
			if err := records.MoveTask(ctx, tx, runA.Ref.Task(), place, record.TaskDone); err != nil {
				return err
			}
			_, err := openRun(ctx, tx, "b", now.Add(-time.Second))
			return err
		})
		moved = boundaryErr == nil
		return boundaryErr
	}}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
		Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the queued claim: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: claims, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: func() time.Time { return now.Add(time.Minute) }}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the work-free start: %v", err)
	}
	machine.Wait()
	if !moved || boundaryErr != nil {
		t.Fatalf("the boundary at the spawn spec ran: %t, moved a's run to b's: %t, error %v; want it run once and moved: the case's own premise",
			called, moved, boundaryErr)
	}
	if left := outboxRowsOfKind(t, pool, key, record.OutboxKindSupervise); left != 0 {
		t.Fatalf("the work-free start left %d supervise rows, want its row finished, not retried", left)
	}
	if stored != "a" {
		t.Errorf("the work-free start's launch stores plan task %q at its spawn spec, want %q, the task of the run its fence judged", stored, "a")
	}
	if n := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); n != 0 {
		t.Errorf("the launch of the work-free start judged at task a asked the runtime for %d processes after a's run ended and b's opened; want none",
			n)
	}
}
