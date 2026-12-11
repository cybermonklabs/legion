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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// stepStartKey is the issue of the tests of a start or a task of one step of the phase step.
const stepStartKey = "LEGION-208"

// stepStartLinter is the role of step 3 of stepStartKey's plan `implementer checker linter`.
const stepStartLinter claim.Role = "linter"

// seedStepStartPlan writes key's plan `implementer checker linter` at generation with task a
// waiting. putOutboxIssue places task a at checker's step 2 and opens checker's run; callers that
// want step 3 (linter) call moveStepStartTask after putOutboxIssue.
func seedStepStartPlan(t *testing.T, pool *store.Pool, records record.Store, key string, generation uint64) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: string(stepChecker), Type: "testing"},
			{Issue: key, Generation: generation, Task: "a", Position: 3, Role: string(stepStartLinter), Type: "review"},
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the three-step plan of %s: %v", key, err)
	}
}

// moveStepStartTask ends every open run on issue's task a, moves task a to place, opens a run for
// role at that place, and updates issue's standing so observed_step_role reflects the new run.
func moveStepStartTask(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, place record.TaskPlace, role claim.Role) error {
	t.Helper()
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		id := storedTaskID(t, tx, records, issue.Key, issue.Generation, "a")
		runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("move task a of %s: its plan is missing", issue.Key)
		}
		step, found := record.StepAt(stored.Steps["a"], place)
		if !found {
			return fmt.Errorf("move task a of %s: its plan holds no step at %+v", issue.Key, place)
		}
		token := mustClaimToken(t, issue.Key, role)
		started := time.Now().UTC().Truncate(time.Microsecond)
		if _, err := records.StartRun(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: started,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: place.Position, Kind: place.Kind, Role: step.Role, Type: string(step.Type),
					Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
			}}); err != nil {
			return err
		}
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
	})
}

// the linter.
func TestAStartOfAnotherStepsRoleFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	const lintTask = "Lint it. Issue: LEGION-208. Phase: step."
	for _, tc := range []struct {
		name   string
		at     int
		role   claim.Role
		starts bool
	}{
		{"the linter's start of step 3 with the task back at the checker's step 2", 2, "checker", false},
		{"the control: the linter's start with the task at its step 3", 3, stepStartLinter, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedStepStartPlan(t, pool, records, stepStartKey, 2)
			issue := record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: stepStartKey,
				Title: "Workflow", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, issue)
			openTree(t, pool, "LEGION", issue.Tree)
			holdSlot(t, pool, issue.Key)
			if tc.at == 3 {
				if err := moveStepStartTask(t, ctx, pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, stepStartLinter); err != nil {
					t.Fatalf("move task to step 3: %v", err)
				}
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			var read *record.Issue
			var runs []record.Run
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				read, err = records.Issue(ctx, tx, stepStartKey)
				if err != nil {
					return err
				}
				runs, err = records.OpenRuns(ctx, tx, []string{stepStartKey})
				return err
			}); err != nil {
				t.Fatalf("read %s as the outbox does: %v", stepStartKey, err)
			}
			if worker := read.RunWorkerAt(runs, "", phase.Step); read.Phase != phase.Step || worker != tc.role {
				t.Fatalf("%s reads at %s with step role %q, want step and %q", stepStartKey, read.Phase, worker, tc.role)
			}
			start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: stepStartLinter, Generation: 2, Phase: phase.Step,
				Task: lintTask, Entry: 1}, time.Now())
			start.ID = 93
			execErr := runner.execute(ctx, start)
			machine, found := sup.Machine(mustClaimToken(t, stepStartKey, stepStartLinter))
			var pending string
			if found {
				machine.Wait()
				if p := machine.Claim().Pending; p != nil {
					pending = p.Task
				}
			}
			if found != tc.starts || execErr != nil {
				t.Fatalf("the linter's start at step %d: execute = %v, claim created %t (pending %q), want no error and created %t", tc.at, execErr, found, pending, tc.starts)
			}
		})
	}
}

// The outbox judges a start on its own read of the issue (record.Issue.HoldsQueued), and the
// workflow's move of the task does not wait on that read: the move can commit after it and before
// the start brings the claim back. Here the linter's start of step 3 passed the read with the task
// at step 3, and the task went back to the checker's step 2 while the start provisioned the
// workspace, before its spawn. The start judges its work again under the machine's lock, before it
// spawns (supervise.StartWork, the spawn's own judge): the linter's claim starts no process, holds
// no task, and the row finishes without an error. Without that judge the runtime started the
// linter's process, the task it was handed was dropped under the machine's lock once the agent was
// ready (StepStands), and the process stood ready with nothing to do for as long as its issue ran,
// as every role whose step has ended does. The control is the same start with the task left at
// step 3, which starts the linter and hands it its task.
func TestALateStartWhoseStepTheTaskLeftSpawnsNoProcess(t *testing.T) {
	t.Parallel()
	const lintTask = "Lint it. Issue: LEGION-208. Phase: step."
	for _, tc := range []struct {
		name   string
		moves  bool
		starts bool
	}{
		{"the task goes back to the checker's step 2 before the spawn", true, false},
		{"the control: the task stays at the linter's step 3", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedStepStartPlan(t, pool, records, stepStartKey, 2)
			issue := record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: stepStartKey, Title: "Workflow", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, issue)
			openTree(t, pool, "LEGION", stepStartKey)
			holdSlot(t, pool, stepStartKey)
			if err := moveStepStartTask(t, ctx, pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, stepStartLinter); err != nil {
				t.Fatalf("move task to step 3: %v", err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands // exactly what the daemon wires
			token := mustClaimToken(t, stepStartKey, stepStartLinter)
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(token, conn)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				// The workspace is provisioned after the outbox's read of the issue and before the
				// spawn: the move of the task lands here.
				provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					if tc.moves {
						if err := moveStepStartTask(t, ctx, pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, stepChecker); err != nil {
							t.Errorf("move the task back to step 2: %v", err)
						}
					}
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				},
			}
			start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: stepStartLinter, Generation: 2, Phase: phase.Step,
				Task: lintTask, Entry: 1}, time.Now())
			start.ID = 95
			execErr := runner.execute(ctx, start)
			machine, found := sup.Machine(token)
			if !found {
				t.Fatalf("the linter's start (execute = %v) created no claim, want the claim it creates before its spawn", execErr)
			}
			machine.Wait()
			spawned := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
			// What the started process then does: its agent comes up, and the task it was handed is
			// sent or dropped under the machine's lock (StepStands).
			if spawned > 0 {
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-linter", SessionFile: "/tmp/linter.jsonl", CapabilityHash: []byte("linter")},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-linter"},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("bring the linter's agent up: handle %T: %v", ev, err)
					}
				}
				machine.Wait()
			}
			after := machine.Claim()
			var pending string
			if after.Pending != nil {
				pending = after.Pending.Task
			}
			sent := len(conn.Prompts())
			if execErr != nil || (spawned > 0) != tc.starts || (sent > 0) != tc.starts {
				t.Fatalf("the linter's start, the task moved back %t: execute = %v; the runtime started %d processes, the claim stands %s holding %q, and %d prompts reached its agent; want no error and a process and its task %t",
					tc.moves, execErr, spawned, after.State, pending, sent, tc.starts)
			}
		})
	}
}

// promotionRig is a re-admission's promotion of stepStartKey on run 2: the member standing in the
// phase the rig is made at, with seedStepStartPlan's task at the checker's step 2 where that phase
// is step, and the supervisor whose judge of a start (StepStands) each test wires before it starts.
type promotionRig struct {
	pool    *store.Pool
	records record.Store
	member  record.Issue
	sup     *supervisor
	rt      *fake.Runtime
}

func newPromotionRig(t *testing.T, at phase.Phase) *promotionRig {
	t.Helper()
	r := &promotionRig{pool: isolatedOutboxPool(t), records: record.NewStore(), member: record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: stepStartKey, Title: "Workflow", Phase: at, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}}
	if at == phase.Step {
		seedStepStartPlan(t, r.pool, r.records, stepStartKey, 2)
	}
	putOutboxIssue(t, r.pool, r.records, r.member)
	openTree(t, r.pool, "LEGION", stepStartKey)
	holdSlot(t, r.pool, stepStartKey)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	return r
}

// start runs, as the outbox row id, a promotion start for role at generation and phase on role's
// claim suspended by the daemon on run 1. Under stored runs (#7811), startMidPhaseMembers writes an
// empty Phase for a promoted role with no open run, and the standing phase for a role with one.
func (r *promotionRig) start(t *testing.T, id int64, role claim.Role, generation uint64, at phase.Phase) (*supervise.Machine, int, error) {
	t.Helper()
	ctx := context.Background()
	token := mustClaimToken(t, stepStartKey, role)
	machine, _, err := r.sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: stepStartKey, Issue: stepStartKey,
		Role: role, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
		Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl"}, "")
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
	}
	start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: role,
		Generation: generation, Phase: at}, time.Now())
	start.ID = id
	execErr := runner.execute(ctx, start)
	machine.Wait()
	return machine, len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")), execErr
}

// A re-admission's promotion brings back each role of a mid-phase member that has run and is not
// the phase's own with a start that hands it nothing, the row admit's startMidPhaseMembers writes:
// the role comes back and is told nothing. Under stored runs that row names no phase for a role
// with no open run, so its generation is what fences it (stepStandsIn). On a member at the
// checker's step 2 of `implementer checker linter`, the implementer that ran step 1 comes back.
// The control is the same row of an earlier generation, which finishes without acting.
func TestAPromotionsStartOfARoleThatRanComesBackAtAnotherRolesStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rowGen uint64
		starts bool
	}{
		{"the member at the checker's step 2 on the row's generation", 2, true},
		{"the control: the member moved past the row's generation", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPromotionRig(t, phase.Step)
			rig.sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: rig.records}).stepStands // exactly what the daemon wires
			machine, spawned, execErr := rig.start(t, 97, claim.RoleImplementer, tc.rowGen, "")
			if execErr != nil || (spawned > 0) != tc.starts || machine.Claim().Pending != nil {
				t.Fatalf("promotion row gen %d: execute = %v, started %d processes, pending = %+v; want no error, start %t and no task",
					tc.rowGen, execErr, spawned, machine.Claim().Pending, tc.starts)
			}
		})
	}
}

// The promotion's start of the checker that runs step 2 is judged again by the machine under its
// own lock, as every other start is (supervise.StartWork, startHolds). The workflow's move does
// not wait on the outbox's read. Here the move commits after that read and before the machine's
// judge: the task leaves the checker's step for the implementer's step 1, and the checker starts
// no process. A start handed to the machine with no work to judge (the zero StartWork) would be
// judged by nothing and start a process.
func TestAPromotionsStartAtAStepIsJudgedAgainByTheMachine(t *testing.T) {
	t.Parallel()
	rig := newPromotionRig(t, phase.Step)
	daemonStands := (&workflowRuntime{pool: rig.pool, records: rig.records}).stepStands
	var judged []supervise.Delivery
	rig.sup.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		if len(judged) == 0 {
			moved := rig.member
			moved.Phase = phase.Implementing
			if err := moveStepStartTask(t, ctx, rig.pool, rig.records, moved, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, claim.RoleImplementer); err != nil {
				t.Errorf("move %s back to implementing: %v", stepStartKey, err)
			}
		}
		judged = append(judged, d)
		return daemonStands(ctx, c, d)
	}
	_, spawned, execErr := rig.start(t, 98, stepChecker, 2, phase.Step)
	if len(judged) == 0 || judged[0].Phase != phase.Step || judged[0].Generation != 2 {
		t.Fatalf("the machine judged the start %+v, want it judged for step at run 2", judged)
	}
	if execErr != nil || spawned != 0 {
		t.Fatalf("the brought-back start after the member left step: execute = %v, started %d processes; want no error and none", execErr, spawned)
	}
}

// The answer supervise asks for before it sends a queued task, at the phase step: a task queued
// for the step of one role is not the work of the step of another, though both run as step. The
// linter's task of step 3 is dropped while the task stands at the checker's step 2, and held at
// its own step 3; the checker's task is held at step 2. The rest of the rule is
// TestStepStandsAnswersFromTheClaimsOpenRun's.
func TestPhaseHoldsAnswersFromTheRoleOfTheRunningStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   int
		role claim.Role
		want bool
	}{
		{"the linter's task of step 3 with the task at the checker's step 2", 2, stepStartLinter, false},
		{"the control: the checker's task with the task at its step 2", 2, "checker", true},
		{"the control: the linter's task with the task at its step 3", 3, stepStartLinter, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedStepStartPlan(t, pool, records, stepStartKey, 2)
			issue := record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: stepStartKey, Title: "Workflow", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, issue)
			if tc.at == 3 {
				if err := moveStepStartTask(t, context.Background(), pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, stepStartLinter); err != nil {
					t.Fatalf("move task to step 3: %v", err)
				}
			}
			stands := (&workflowRuntime{pool: pool, records: records}).stepStands
			got, err := stands(context.Background(), supervise.Claim{Token: mustClaimToken(t, stepStartKey, tc.role), Issue: stepStartKey, Role: tc.role},
				supervise.Delivery{Phase: phase.Step, Generation: 2})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands of the %s's step task with the task at step %d = %v, want %v", tc.role, tc.at, got, tc.want)
			}
		})
	}
}
