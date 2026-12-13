package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// movingRecords is the record store of a start a move back overtakes: once the start's fences
// have read the run of its claim (the entry fence's read, record.Store.RunOfClaim), its next read
// of an issue first commits move, as a fact that lands between the fences and the claim's re-role
// would.
type movingRecords struct {
	record.Store
	fencesRead, moved bool
	move              func()
}

func (s *movingRecords) RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (record.Run, bool, error) {
	s.fencesRead = true
	return s.Store.RunOfClaim(ctx, tx, issue, generation, token)
}

func (s *movingRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.fencesRead && !s.moved && s.move != nil {
		s.moved = true
		s.move()
	}
	return s.Store.Issue(ctx, tx, key)
}

// Key a's agent works the implementer's step and then the tester's in one claim, which holds the
// implementer's role and runs nothing, and the start of the tester's entry, which names that claim,
// would give it the tester's role and resume it with the tester's task. A move back to implementing
// that commits after the start's fences read the record and before the re-role — the tester's fail,
// which raises the implementer's entry on the same agent — leaves the step the start was for: the
// claim keeps the implementer's role, nothing resumes it as the tester, and the row finishes
// without acting, since the move back's own start gives the claim its role. The re-role judges the
// step again under the machine's lock (supervise.Machine.Rerole), on the start's own fence
// (startFenceOf). The control is the same start with no move: the claim takes the tester's role and
// is resumed on its session.
func TestAStartsReroleForAStepTheIssueLeftIsNotMade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move bool
	}{
		{name: "control: nothing moves the issue while the start runs"},
		{name: "a move back commits between the start's fences and its re-role", move: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			runner, sup, rt, pool := reroleRunner(t, phase.Testing, "testing")
			const issueKey = "LEGION-208"
			keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
			keyedRun(t, pool, runner.records, issueKey, claim.RoleImplementer, keyed, 1)
			keyedRun(t, pool, runner.records, issueKey, claim.RoleTester, keyed, 2)
			machine := suspendedKeyedClaim(t, sup, keyed, claim.RoleImplementer, "ses-a", supervise.SuspendedByDaemon, "its implementer's step ended")
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Fatalf("key a's claim is %s, want suspended: the case's premise", got)
			}
			records := runner.records
			moving := &movingRecords{Store: records}
			if tc.move {
				moving.move = func() {
					putOutboxIssue(t, pool, records, record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
						Tree: issueKey, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
					keyedRun(t, pool, records, issueKey, claim.RoleImplementer, keyed, 3)
				}
			}
			runner.records = moving
			resumes := len(rt.CallsOf("Resume"))

			start := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
				Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
			start.ID = 71
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the tester's start: %v", err)
			}
			if tc.move && !moving.moved {
				t.Fatal("the move never landed inside the start: the case saw no window")
			}
			calls := rt.CallsOf("Resume")[resumes:]
			if !tc.move {
				if got := machine.Claim().Role; got != claim.RoleTester || len(calls) != 1 || calls[0].Spec.Role != claim.RoleTester {
					t.Fatalf("with no move the claim holds %s and was relaunched as %+v, want the tester, resumed once", got, calls)
				}
				return
			}
			if got := machine.Claim().Role; got != claim.RoleImplementer {
				t.Errorf("after a move overtook the tester's start the claim holds the role %s, want the implementer it held", got)
			}
			if len(calls) != 0 {
				t.Errorf("after a move overtook the tester's start the claim was relaunched as %+v, want no relaunch for a step the issue left", calls)
			}
			if got := machine.Claim().State; got != supervise.StateSuspended {
				t.Errorf("after a move overtook the tester's start the claim is %s, want it suspended, running nothing", got)
			}
		})
	}
}

// The start of the tester's entry finds key a's claim in a turn as the implementer, so the
// suspension it asks is judged on the step then and held for the turn's end (reroleForStep). A
// move back to implementing that commits before the turn ends raises the implementer's entry on
// the same claim, and the held suspension lands at the turn's end on the judgment it passed when it
// was asked. What that costs is one suspension and one resume of the claim on its own session, and
// nothing else: the tester's start finishes without acting on its next attempt (the issue left
// testing), the claim keeps the implementer's role, and the move back's own start resumes it as the
// implementer on the session it recorded and hands it the implementer's task.
func TestAHeldSuspensionAMoveBackOvertakesCostsOneSuspendAndResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, rt, pool := reroleRunner(t, phase.Testing, "testing")
	const issueKey = "LEGION-208"
	keyed := mustClaimToken(t, issueKey, claim.RoleImplementer)
	keyedRun(t, pool, runner.records, issueKey, claim.RoleImplementer, keyed, 1)
	keyedRun(t, pool, runner.records, issueKey, claim.RoleTester, keyed, 2)
	machine := launchedClaimAs(t, sup, issueKey, issueKey, claim.RoleImplementer, "ses-a", keyed)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: keyed}); err != nil {
		t.Fatalf("key a's agent's turn: %v", err)
	}
	suspends, resumes := len(rt.CallsOf("Suspend")), len(rt.CallsOf("Resume"))

	tester := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleTester, Claim: keyed,
		Phase: phase.Testing, Entry: 2, Task: "Test it.", Generation: 1}, time.Now())
	tester.ID = 71
	if err := runner.execute(ctx, tester); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the tester's start during the implementer's turn = %v, want a wait", err)
	}
	if view := machine.View(); !view.SuspensionHeld || view.State != supervise.StateWorking {
		t.Fatalf("key a's claim is %s with a suspension held = %t, want working with the suspension held: the case's premise", view.State, view.SuspensionHeld)
	}
	// The tester's fail: the issue moves back to implementing, and the implementer's entry rises
	// on the same claim.
	putOutboxIssue(t, pool, runner.records, record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: issueKey, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	keyedRun(t, pool, runner.records, issueKey, claim.RoleImplementer, keyed, 3)

	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: keyed}); err != nil {
		t.Fatalf("end key a's agent's turn: %v", err)
	}
	if err := runner.execute(ctx, tester); err != nil {
		t.Fatalf("the tester's start after the move back: %v", err)
	}
	implementer := mustOutboxRow(t, issueKey, record.SuperviseRequest{Op: "start", Tree: issueKey, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Entry: 3, Task: "Implement it again.", Generation: 1}, time.Now())
	implementer.ID = 72
	if err := runner.execute(ctx, implementer); err != nil {
		t.Fatalf("the move back's start of the implementer: %v", err)
	}

	if got := len(rt.CallsOf("Suspend")) - suspends; got != 1 {
		t.Fatalf("the claim's process was stopped %d times, want the one held suspension", got)
	}
	calls := rt.CallsOf("Resume")[resumes:]
	if len(calls) != 1 || calls[0].Spec.Role != claim.RoleImplementer || calls[0].Spec.ResumeSessionFile != "/tmp/a.jsonl" {
		t.Fatalf("the claim was relaunched as %+v, want once, as the implementer, on its own session /tmp/a.jsonl", calls)
	}
	if got := machine.Claim(); got.Role != claim.RoleImplementer || got.Pending == nil || got.Pending.ID != "outbox:72" {
		t.Fatalf("the claim holds the role %s and the task %+v, want the implementer holding the move back's task outbox:72", got.Role, got.Pending)
	}
}

// stepCritic is a second role the deployment defines, which runs as the phase step as stepChecker
// does.
const stepCritic claim.Role = "critic"

// keyedCheckerCriticRunner is an outbox runner over LEGION-208 at the phase step on the plan
// `implementer checker:k critic:k`, its task at the critic's step 3, and key k's claim (the token
// of its first step's role, the checker) recorded on the checker's run at checkerEntry, ended, and
// on the critic's run at criticEntry, open, as the move off the checker's step and the entry into
// the critic's leave them. It answers the runner, its supervisor and fake runtime, k's token and
// the critic's run.
func keyedCheckerCriticRunner(t *testing.T, checkerEntry, criticEntry int64) (*outbox, *supervisor, *fake.Runtime, claim.Token, record.Run) {
	t.Helper()
	ctx := context.Background()
	const key = "LEGION-208"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(stepChecker), AgentKey: "k", Type: "testing"},
			{Issue: key, Generation: 1, Task: "a", Position: 3, Role: string(stepCritic), AgentKey: "k", Type: "review"},
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("write the plan of %s: %v", key, err)
	}
	runner, sup := runnerOn(t, pool, records, phase.Step, "in_progress", &outboxPublisher{}, quietLogger())
	runner.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
		return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
	}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 3}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("move %s's task to the critic's step: %v", key, err)
	}
	keyed := mustClaimToken(t, key, stepChecker)
	keyedRun(t, pool, records, key, stepChecker, keyed, checkerEntry)
	critic := keyedRun(t, pool, records, key, stepCritic, keyed, criticEntry)
	return runner, sup, sup.deps.Runtime.(*fake.Runtime), keyed, critic
}

// Key k's agent works the checker's step and then the critic's in one claim. Both are roles the
// deployment defines, so both steps run as the phase step, and each role counts its entries apart.
// A level resume of the checker (record.SuperviseRequest.LevelResume), queued while k worked the
// checker's step, waits in the outbox while k finishes that step, the critic's run opens and the
// claim takes the critic's role; then it runs. The step fence holds for it, since the claim runs an
// open run at the phase step, the critic's. The start fence finishes it, since the claim's run is
// the critic's and the row names the checker (fenceRun): the claim keeps the critic's role and
// nothing resumes it as the checker. Where the checker's entry is at or above the critic's, the
// entry fence alone would let the row through, so those cases are the run's role holding it; below,
// the entry fence would finish it too. The control is the critic's own start on the same records
// from a claim that still holds the checker's role: it passes the fences, re-roles k to the critic
// and resumes it.
func TestALevelResumeOfAStepTheKeyHasLeftReRolesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		checkerEntry, criticEntry int64
		criticStart               bool
	}{
		{name: "control: the critic's own start re-roles k to the critic", checkerEntry: 1, criticEntry: 1, criticStart: true},
		{name: "the checker's entry equals the critic's", checkerEntry: 1, criticEntry: 1},
		{name: "the checker's entry is above the critic's", checkerEntry: 2, criticEntry: 1},
		{name: "the checker's entry is below the critic's", checkerEntry: 1, criticEntry: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			runner, sup, rt, keyed, critic := keyedCheckerCriticRunner(t, tc.checkerEntry, tc.criticEntry)
			held := stepCritic
			request := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: stepChecker, Claim: keyed, Phase: phase.Step,
				Entry: tc.checkerEntry, PlanTask: critic.Ref.Task().String(), Task: "Resume the checker's step.", Generation: 1,
				ResumeTask: true, ResendEntry: true}
			if tc.criticStart {
				held = stepChecker
				request = record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: stepCritic, Claim: keyed, Phase: phase.Step,
					Entry: tc.criticEntry, PlanTask: critic.Ref.Task().String(), Task: "Critique the widget.", Generation: 1}
			}
			machine := suspendedKeyedClaim(t, sup, keyed, held, "ses-k", supervise.SuspendedByDaemon, "its step ended")
			resumes := len(rt.CallsOf("Resume"))

			start := mustOutboxRow(t, "LEGION-208", request, time.Now())
			start.ID = 73
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the %s's start: %v", request.Role, err)
			}
			calls := rt.CallsOf("Resume")[resumes:]
			got := machine.Claim()
			if tc.criticStart {
				if got.Role != stepCritic || len(calls) != 1 || calls[0].Spec.Role != stepCritic {
					t.Fatalf("the critic's start left the claim holding %s and relaunched it as %+v, want the critic, resumed once", got.Role, calls)
				}
				return
			}
			if got.Role != stepCritic {
				t.Errorf("the checker's stale level resume left the claim holding %s, want the critic it holds", got.Role)
			}
			if len(calls) != 0 {
				t.Errorf("the checker's stale level resume relaunched the claim as %+v, want no relaunch", calls)
			}
			if got.State != supervise.StateSuspended || got.Pending != nil {
				t.Errorf("the checker's stale level resume left the claim %s holding %+v, want it suspended with no task", got.State, got.Pending)
			}
		})
	}
}

// A start of the critic's own entry, on the claim that works the critic's run, that names another
// plan task than the one that run is of is no work of that run: the start fence finishes it
// (fenceRun), nothing resumes the claim and it is handed no task. The control is the same start
// naming the run's own task, which resumes the claim as the critic.
func TestAStartOfAnotherPlanTaskThanItsClaimsRunResumesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		otherTask bool
	}{
		{name: "control: the start names the task of the claim's run"},
		{name: "the start names another plan task", otherTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			runner, sup, rt, keyed, critic := keyedCheckerCriticRunner(t, 1, 1)
			task := critic.Ref.Task().String()
			if tc.otherTask {
				task = "b"
			}
			machine := suspendedKeyedClaim(t, sup, keyed, stepCritic, "ses-k", supervise.SuspendedByDaemon, "its turn ended")
			resumes := len(rt.CallsOf("Resume"))

			start := mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: stepCritic, Claim: keyed,
				Phase: phase.Step, Entry: 1, PlanTask: task, Task: "Critique the widget.", Generation: 1}, time.Now())
			start.ID = 74
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("the critic's start naming task %q: %v", task, err)
			}
			calls := rt.CallsOf("Resume")[resumes:]
			got := machine.Claim()
			if !tc.otherTask {
				if len(calls) != 1 || calls[0].Spec.Role != stepCritic {
					t.Fatalf("the critic's start naming its run's task relaunched the claim as %+v, want the critic, resumed once", calls)
				}
				return
			}
			if len(calls) != 0 {
				t.Errorf("the critic's start naming task %q relaunched the claim as %+v, want no relaunch", task, calls)
			}
			if got.Role != stepCritic || got.State != supervise.StateSuspended || got.Pending != nil {
				t.Errorf("the critic's start naming task %q left the claim %s as %s holding %+v, want the critic suspended with no task",
					task, got.State, got.Role, got.Pending)
			}
		})
	}
}
