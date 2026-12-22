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
// the claim's run of that phase, and its launch must keep that run's task (StartWork.PlanTask): the
// launch gate and every relaunch then judge the launch at that task, not at the claim's history.
// Here the claim ran task a, whose run has ended, and runs task b, whose run raised no entry. The
// start launches for b's run and stores task b; the daemon's automatic relaunch of it after a death
// then stands on b's run at the gate (store.AdmitTry), where a launch of no plan task on a claim
// that ran two tasks binds to none (runfence.BoundTaskSQL).
//
// The negative control is the outbox without the pin (the three lines that set work.PlanTask for a
// start that gives no task): the launch stores no plan task, and the gate refuses the relaunch.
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
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase}); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		runs := map[string]record.Run{}
		for i, task := range []string{"a", "b"} {
			id := storedTaskID(t, tx, records, key, generation, task)
			if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
				return err
			}
			at := now.Add(time.Duration(i-2) * time.Second)
			// A run whose start raised no entry, as admission's start of a member's step and the
			// boot's run of a step no start counted open one.
			opened, err := records.OpenUncountedStep(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task, Step: 1, Kind: record.PlaceStep, Role: string(role), Agent: string(token),
						Generation: generation, StartedAt: &at}
				}})
			if err != nil || !opened {
				return fmt.Errorf("open task %s's uncounted run: opened=%t, error=%v", task, opened, err)
			}
			run, found, err := records.LatestRun(ctx, tx, key, place.StepPlace(task))
			if err != nil || !found || run.Entry.Entry != 0 {
				return fmt.Errorf("read task %s's entry-less run: found=%t, entry=%d, error=%v", task, found, run.Entry.Entry, err)
			}
			runs[task] = run
		}
		if _, ended, err := records.EndRun(ctx, tx, runs["a"].Ref, ""); err != nil || !ended {
			return fmt.Errorf("end task a's run: ended=%t, error=%v", ended, err)
		}
		if err := records.MoveTask(ctx, tx, runs["a"].Ref.Task(), place, record.TaskDone); err != nil {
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
		t.Fatalf("seed the claim's two runs and the work-free start: %v", err)
	}
	holdSlot(t, pool, key)
	claims := outboxTreeStore(t, pool, key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = claims
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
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
	if left := outboxRowsOfKind(t, pool, key, record.OutboxKindSupervise); left != 0 || len(rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the work-free start left %d supervise rows and made %d spawns, want it run and launched once: the case's own premise",
			left, len(rt.CallsOf("Spawn")))
	}
	got, found, err := claims.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("read the claim after the start: found=%t, error=%v", found, err)
	}
	if got.Start.PlanTask != "b" {
		t.Errorf("the work-free start's launch stores plan task %q, want %q, the task of the run its fence judged", got.Start.PlanTask, "b")
	}

	got.LaunchFrom, got.State = supervise.AutomaticLaunch(), supervise.StateLaunching
	if err := claims.PutClaim(ctx, got); err != nil {
		t.Fatalf("record the automatic relaunch after a death: %v", err)
	}
	facts, err := claims.AdmitTry(ctx, token)
	if err != nil || facts.LaunchFrom != supervise.AutomaticLaunch() {
		t.Fatalf("read the gate's facts of the relaunch: launch %+v, error %v; want the automatic launch", facts.LaunchFrom, err)
	}
	if !facts.StartStands {
		t.Errorf("the gate refuses the automatic relaunch of the work-free start (stored plan task %q); want it standing on task b's open run",
			facts.Start.PlanTask)
	}
}
