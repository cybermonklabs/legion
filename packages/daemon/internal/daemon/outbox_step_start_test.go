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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// stepStartKey is the issue of the tests of a start or a task of one step of the phase step.
const stepStartKey = "LEGION-208"

// stepStartLinter is the role of step 3 of stepStartKey's plan `implementer checker linter`.
const stepStartLinter claim.Role = "linter"

// seedStepStartPlan records the linter's first run and, at step 2, the checker's replacement run.
// Their entries belong to those runs, so the stale linter start cannot borrow the checker's entry.
func seedStepStartPlan(t *testing.T, pool *store.Pool, records record.Store, at int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: stepStartKey, Generation: 2, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, stepStartKey, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: stepStartKey, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: stepStartKey, Generation: 2, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: stepStartKey, Generation: 2, Task: "a", Position: 2, Role: "checker", Type: "testing"},
			{Issue: stepStartKey, Generation: 2, Task: "a", Position: 3, Role: string(stepStartLinter), Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, stepStartKey)
		if err != nil {
			return err
		}
		if issue == nil {
			issue = &record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: stepStartKey, Title: "Workflow", Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
		}
		issue.Generation = 2
		seeded, err := seedIssueAt(ctx, tx, records, *issue, phase.Implementing)
		if err != nil {
			return err
		}
		taskID := storedTaskID(t, tx, records, stepStartKey, 2, "a")
		positions := []int{3}
		if at != 3 {
			positions = append(positions, at)
		}
		for _, position := range positions {
			open, err := records.OpenRuns(ctx, tx, []string{stepStartKey})
			if err != nil {
				return err
			}
			for _, run := range open {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
			place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
			if err := records.MoveTask(ctx, tx, taskID, place, record.TaskRunning); err != nil {
				return err
			}
			step := steps[position-1]
			role := claim.Role(step.Role)
			token := mustClaimToken(t, stepStartKey, role)
			started := time.Now().UTC()
			if _, err := records.StartRun(ctx, tx, taskID, place, record.RunStart{Claim: token, StartedAt: started,
				Entry: record.RunEntry{Entry: 1, Task: "Lint it. Issue: LEGION-208. Phase: step."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(stepStartKey, 2, ref.Place(), ref.Starts()),
						Task: "a", Step: position, Kind: record.PlaceStep, Role: step.Role, Type: string(step.Type),
						Agent: string(token), Generation: 2, StartedAt: &started}
				}}); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: stepStartKey, Role: role, Claim: token,
				StepTask: "a", StepPlace: position}); err != nil {
				return err
			}
		}
		seeded.OwnState = record.IssueStateNone
		return workflow.New(records, workflow.Config{Project: seeded.Project}, quietLogger(), workflowtest.Core).WriteIssue(ctx, tx, seeded)
	}); err != nil {
		t.Fatalf("seed the plan of %s at step %d: %v", stepStartKey, at, err)
	}
}

// Every role the deployment defines runs as the phase step, so a start that names the phase alone
// does not say which step it is of. The linter's start of step 3 of `implementer checker linter`
// was queued, under the transition's lock, while the task stood at step 3. It waited on its row's
// backoff (an operator's suspension of the claim, or a pod built before the role); meanwhile a
// move back sent the work to the checker's step 2, and the task now stands there, still at the phase
// step, with the checker's run open and the linter's ended, each holding its own entry, so the
// start's generation, phase and entry all pass. The outbox's fence reads the claim's open stored
// run (record.Store.StepStands) and finishes
// the stale start without acting: no linter claim is created and no task
// reaches it. The control is the same row with the task at the linter's own step 3, which starts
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
			issue := record.Issue{Key: stepStartKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: stepStartKey,
				Title: "Workflow", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			seedStepStartPlan(t, pool, records, tc.at)
			openTree(t, pool, "LEGION", issue.Tree)
			holdSlot(t, pool, issue.Key)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				acts: outboxActs{
					provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
					},
				},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
			}
			read, err := runner.issue(ctx, stepStartKey)
			if err != nil {
				t.Fatalf("read %s as the outbox does: %v", stepStartKey, err)
			}
			role := read.RunWorkerAt(nil, "a", phase.Step)
			if read.Phase != phase.Step || role != tc.role {
				t.Fatalf("%s reads at %s with the step role %q, want step and %q", stepStartKey, read.Phase, role, tc.role)
			}
			start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: stepStartLinter, Generation: 2, Phase: phase.Step,
				Task: lintTask, Entry: 1}, time.Now())
			start.ID = 93
			execErr := runner.execute(ctx, start)
			machine, found := sup.Machine(mustClaimToken(t, stepStartKey, stepStartLinter))
			var pending string
			if found {
				testwait.Returns(t, "the linter's machine's decisions in flight to end", machine.Wait)
				if p := machine.Claim().Pending; p != nil {
					pending = p.Task
				}
			}
			if found != tc.starts || execErr != nil {
				t.Fatalf("the linter's start of step 3 with the task at step %d (%s running): execute = %v, linter claim created %t (pending task %q), want no error and created %t",
					tc.at, role, execErr, found, pending, tc.starts)
			}
		})
	}
}

// The outbox judges a start on its own read of the claim's run (record.Store.StepStands), and the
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
			seedStepStartPlan(t, pool, records, 3)
			openTree(t, pool, "LEGION", stepStartKey)
			holdSlot(t, pool, stepStartKey)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
			token := mustClaimToken(t, stepStartKey, stepStartLinter)
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(token, conn)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				// The workspace is provisioned after the outbox's read of the issue and before the
				// spawn: the move of the task lands here.
				acts: outboxActs{
					provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						if tc.moves {
							if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
								run, found, err := records.RunOfClaim(ctx, tx, stepStartKey, 2, token)
								if err != nil {
									return err
								}
								if !found {
									return fmt.Errorf("the linter has no run to leave")
								}
								if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
									return err
								}
								taskID := run.Ref.Task()
								place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
								if err := records.MoveTask(ctx, tx, taskID, place, record.TaskRunning); err != nil {
									return err
								}
								started := time.Now().UTC()
								_, err = records.StartRun(ctx, tx, taskID, place, record.RunStart{
									Claim: mustClaimToken(t, stepStartKey, stepChecker), StartedAt: started,
									Record: func(ref record.StepRef) record.StepRecord {
										return record.StepRecord{ID: workflow.StepID(stepStartKey, 2, ref.Place(), ref.Starts()),
											Task: "a", Step: 2, Kind: record.PlaceStep, Role: string(stepChecker), Type: "testing",
											Generation: 2, StartedAt: &started}
									}})
								return err
							}); err != nil {
								t.Errorf("move the task back to step 2: %v", err)
							}
						}
						return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
					},
				},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
			}
			start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: stepStartLinter, Generation: 2, Phase: phase.Step,
				Task: lintTask, Entry: 1}, time.Now())
			start.ID = 95
			execErr := runner.execute(ctx, start)
			machine, found := sup.Machine(token)
			if !found {
				t.Fatalf("the linter's start (execute = %v) created no claim, want the claim it creates before its spawn", execErr)
			}
			testwait.Returns(t, "the linter's machine's decisions in flight to end", machine.Wait)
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
				testwait.Returns(t, "the linter's machine's decisions in flight to end", machine.Wait)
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

// promotionRig restores a claim that ran on an earlier admission while another claim works.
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
	initial := r.member
	if at == phase.Step {
		initial.Phase = phase.Admitted
	}
	putOutboxIssue(t, r.pool, r.records, initial)
	openTree(t, r.pool, "LEGION", stepStartKey)
	holdSlot(t, r.pool, stepStartKey)
	if at == phase.Step {
		seedStepStartPlan(t, r.pool, r.records, 2)
	}
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	return r
}

// start runs, as the outbox row id, the row the promotion writes for the implementer, a role that
// has run and is not the phase's own, on the implementer's claim suspended by the daemon on run 1.
// It answers that claim's machine once the machine has acted on the row, the processes the runtime
// started, and execute's error.
func (r *promotionRig) start(t *testing.T, id int64, generation uint64) (*supervise.Machine, int, error) {
	t.Helper()
	ctx := context.Background()
	token := mustClaimToken(t, stepStartKey, claim.RoleImplementer)
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: stepStartKey, Issue: stepStartKey,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
		Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"}, "")
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	start := mustOutboxRow(t, stepStartKey, record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: claim.RoleImplementer,
		Generation: generation}, time.Now())
	start.ID = id
	execErr := runner.execute(ctx, start)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	return machine, len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")), execErr
}

// Promotion restores inactive claims without naming another claim's phase or task.
// The generation still refuses a row from an admission that is over.
func TestAPromotionsStartOfARoleThatRanComesBackAtAnotherRolesStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		phase      phase.Phase
		generation uint64
		starts     bool
	}{
		{"the member at the checker's step 2", phase.Step, 2, true},
		{"the member at another worker's phase", phase.Testing, 2, true},
		{"the control: a start from an earlier admission", phase.Step, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPromotionRig(t, tc.phase)
			rig.sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: rig.records}).stepStands
			machine, spawned, execErr := rig.start(t, 97, tc.generation)
			if execErr != nil || (spawned > 0) != tc.starts || machine.Claim().Pending != nil {
				t.Fatalf("promotion at %s: execute = %v, started %d processes, pending = %+v; want no error, start %t and no task",
					tc.phase, execErr, spawned, machine.Claim().Pending, tc.starts)
			}
		})
	}
}

// A queued custom-step task follows its claim's run, not another custom role at the same phase.
func TestStepStandsAnswersFromTheClaimsCustomStep(t *testing.T) {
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
			seedStepStartPlan(t, pool, records, tc.at)
			holds := (&workflowRuntime{pool: pool, records: records}).stepStands
			got, err := holds(context.Background(), supervise.Claim{Token: mustClaimToken(t, stepStartKey, tc.role),
				Issue: stepStartKey, Role: tc.role}, supervise.Delivery{Phase: phase.Step, Generation: 2})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands of the %s's step task with the task at step %d = %v, want %v", tc.role, tc.at, got, tc.want)
			}
		})
	}
}
