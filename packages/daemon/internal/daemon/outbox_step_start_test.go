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

const stepStartKey = "LEGION-208"

const stepStartLinter claim.Role = "linter"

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

func TestLeasedLegacyWorkerStartFollowsIssueMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedStepStartPlan(t, pool, records, 3)
			openTree(t, pool, "LEGION", stepStartKey)
			holdSlot(t, pool, stepStartKey)
			now := time.Now().UTC()
			payload := record.SuperviseRequest{Op: "start", Tree: stepStartKey, Role: stepStartLinter, Generation: 2, Phase: phase.Step,
				Task: "Lint it. Issue: LEGION-208. Phase: step.", Entry: 1}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, stepStartKey, payload, now))
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: stepStartKey, Project: "LEGION",
					Status: "in_progress", Revision: 1, RunEpoch: 1, Mode: mode, ModeEpoch: 1, Legion: true, AppliedEventSeq: 1})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if err != nil {
				t.Fatal(err)
			}
			machine, found := sup.Machine(mustClaimToken(t, stepStartKey, stepStartLinter))
			if found {
				testwait.Returns(t, "the linter's machine's decisions in flight to end", machine.Wait)
			}
			wantSpawn := mode == "a1"
			if spawns := len(rt.CallsOf("Spawn")); found != wantSpawn || (spawns == 1) != wantSpawn || spawns > 1 {
				t.Fatalf("%s legacy start created a claim: %t and called Spawn %d times; want a claim and one launch only in A1", mode, found, spawns)
			}
			if got := outboxRowsOfKind(t, pool, stepStartKey, record.OutboxKindSupervise); got != 0 {
				t.Fatalf("the leased start still has %d rows", got)
			}
		})
	}
}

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
