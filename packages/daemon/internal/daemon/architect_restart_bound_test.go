package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// boundLimit is the launch failure limit of the restart bound scenarios.
const boundLimit = 2

// boundFailures is how many times a restart bound scenario's architect reaches ready and then fails or dies.
const boundFailures = 5

// boundRoot is the root of the restart bound scenarios, in implementing unless a scenario sets it elsewhere.
func boundRoot(at phase.Phase) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "the root", Phase: at, Generation: 1, Status: "in_progress", Rank: "U"}
}

// boundChild is the child of boundRoot whose own architect fails in the scoped owner scenarios.
func boundChild(at phase.Phase) record.Issue {
	parent := "LEGION-208"
	return record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Parent: &parent, Title: "the child whose architect fails", Phase: at, Generation: 1, Status: "needs_review", Rank: "V"}
}

// boundRig runs the supervisor, the workflow and the outbox on a real Postgres for the architect of one issue, as
// TestARootArchitectThatFailsAfterEachReadyIsNotStartedAgainWithoutBound does, and runs the outbox's rows by hand.
type boundRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	token   claim.Token
	machine *supervise.Machine
}

// newBoundRig seeds issues, the first of which is the root, and creates the queued claim of the architect of the
// issue architectOf, with a launch failure limit of limit.
func newBoundRig(t *testing.T, limit int, architectOf string, issues ...record.Issue) *boundRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	root := issues[0]
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, root.Key); err != nil {
		t.Fatalf("seed the root's admission slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = limit
	sup.store = openOutboxStore(t, pool)
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	trees := outboxTreeStore(t, pool, root.Key)
	workspaceDir := t.TempDir()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		stateDir: t.TempDir(), tokens: outboxTokens{}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, now: time.Now,
		trees: trees,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: workspaceDir, Bookmark: "legion/" + architectOf}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	token := mustClaimToken(t, architectOf, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: architectOf,
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the architect of %s: %v", architectOf, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return &boundRig{t: t, ctx: ctx, pool: pool, sup: sup, rt: rt, runner: runner, token: token, machine: machine}
}

func (r *boundRig) must(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T: %v", ev, err)
	}
}

func (r *boundRig) settle() {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

// ready brings the architect's launch to ready.
func (r *boundRig) ready() {
	r.t.Helper()
	generation := r.machine.Claim().Generation
	r.must(supervise.StreamHello{Claim: r.token, Generation: generation})
	r.must(supervise.RequestRegister{Claim: r.token, Generation: generation, Session: oldSession, SessionFile: oldSessionFile})
	r.must(supervise.RequestReady{Claim: r.token, Generation: generation, Session: oldSession})
	r.settle()
}

func (r *boundRig) launches() int { return len(launchesOf(r.rt, r.token)) }

// runOutbox runs what the outbox holds, three times over, as the provider row does.
func (r *boundRig) runOutbox(after string) {
	r.t.Helper()
	for range 3 {
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run what %s queued: %v", after, err)
		}
	}
	r.settle()
}

// failsAfterEachReady launches the architect, and then up to failures times brings it to ready and fails it for a
// provider error that cannot clear: the provider answers a turn it ran with HTTP 400. After each failure it runs the
// outbox. It answers how many times the outbox launched the architect again, and stops at the first failure after
// which nothing launched it.
func (r *boundRig) failsAfterEachReady(failures int) int {
	r.t.Helper()
	r.must(supervise.RequestSpawn{Claim: r.token})
	restarts := 0
	for failure := 1; failure <= failures; failure++ {
		r.ready()
		r.must(supervise.RequestTurnOutcome{Claim: r.token, Generation: r.machine.Claim().Generation, Sequence: uint64(failure), Refused: true,
			HTTPStatus: 400, Unprompted: true, Message: refusal400})
		r.settle()
		if got := r.machine.Claim(); got.State != supervise.StateFailed {
			r.t.Fatalf("premise: after failure %d the architect is %s (%q), want it failed", failure, got.State, got.Failure)
		}
		launched := r.launches()
		r.runOutbox("failure " + strconv.Itoa(failure))
		if r.launches() == launched {
			break
		}
		restarts++
	}
	return restarts
}

// wantRanOut fails the test unless the architect was started again exactly want times and its claim then ended as
// its launch failures ran out.
func (r *boundRig) wantRanOut(what string, restarts, want int) {
	r.t.Helper()
	got := r.machine.Claim()
	if restarts != want {
		r.t.Errorf("%s: the architect was started again %d times, want %d, its launch failure limit bounds the starts after its failures; "+
			"the claim is %s with failure %q and budgets %+v", what, restarts, want, got.State, got.Failure, got.Budgets)
	}
	if got.State != supervise.StateFailed || !strings.HasPrefix(got.Failure, launchesRanOut+": ") {
		r.t.Errorf("%s: at the end the claim is %s with failure %q and budgets %+v, want it failed as its launch failures ran out",
			what, got.State, got.Failure, got.Budgets)
	}
}

// A child issue's own architect owns its acceptance, which only it is told, so the workflow starts it again after
// it fails there. Each such start counts toward the claim's launch failure limit, as a root architect's start after
// a failure does, and a failure after ready counts unless the run stayed up for the launch failure window: an
// architect that fails after each ready is started again boundLimit times, and the next failure ends its claim as
// its launch failures ran out. A failure that already spent the launch budget, here a launch refused past a limit of
// one, is not started again: the restart would hand out the count the budget just ended.
func TestAScopedOwnerThatFailsAtItsAcceptanceIsNotStartedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	t.Run("it fails after each ready", func(t *testing.T) {
		t.Parallel()
		child := boundChild(phase.Accepting)
		r := newBoundRig(t, boundLimit, child.Key, boundRoot(phase.Implementing), child)
		restarts := r.failsAfterEachReady(boundFailures)
		r.wantRanOut("a child's architect that fails at its acceptance after each ready", restarts, boundLimit)
	})
	t.Run("every launch refused: the first failure spends the launch budget", func(t *testing.T) {
		t.Parallel()
		child := boundChild(phase.Accepting)
		r := newBoundRig(t, 1, child.Key, boundRoot(phase.Implementing), child)
		for range boundFailures {
			r.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the pane of the child's architect did not start")})
			r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pane of the child's architect did not start")})
		}
		_ = r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token})
		r.settle()
		if got := r.machine.Claim(); got.State != supervise.StateFailed || !strings.HasPrefix(got.Failure, launchesRanOut+": ") {
			t.Fatalf("premise: after its refused launch the child's architect is %s (%q), want it failed as its launch failures ran out",
				got.State, got.Failure)
		}
		launched := r.launches()
		for round := range boundFailures {
			r.runOutbox("round " + strconv.Itoa(round+1))
		}
		r.wantRanOut("a child's architect whose every launch is refused at its acceptance", r.launches()-launched, 0)
	})
}

// A root architect at its acceptance with no hold is its owner too. Its failures after each ready for a provider
// error that cannot clear spend its launch budget in boundLimit starts, as they do wherever the root stands, and the
// failure that then ends its claim as its launch failures ran out is not started again at its acceptance with a new
// budget: that start would spend the whole budget again, and again, for as long as the issue is open.
func TestARootArchitectAtItsAcceptanceThatFailsAfterEachReadyIsNotStartedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	root := boundRoot(phase.Accepting)
	r := newBoundRig(t, boundLimit, root.Key, root)
	restarts := r.failsAfterEachReady(boundFailures)
	r.wantRanOut("a root architect that fails at its acceptance after each ready", restarts, boundLimit)
}

// An architect that dies while idle after each ready is relaunched by its claim, and each relaunch after a death
// counts toward the claim's launch failure limit. Ready keeps that count, so deaths soon after each ready end the
// claim as its launch failures ran out once they reach the limit: with a limit of boundLimit the claim relaunches
// once, and the second death ends it. The architect here is a child's, outside its acceptance, so the workflow does
// not start it again. The control runs each run for the launch failure window before it dies: such a run stayed up,
// so the count starts over at each death, and every death is relaunched.
func TestAnArchitectThatDiesIdleAfterEachReadyIsNotRelaunchedWithoutBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		up     time.Duration
		want   int
		ranOut bool
	}{
		{name: "each run dies a minute after its ready", up: time.Minute, want: boundLimit - 1, ranOut: true},
		{name: "control: each run stays up for the launch failure window", up: launchFailureHour + time.Minute, want: boundFailures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			child := boundChild(phase.Implementing)
			r := newBoundRig(t, boundLimit, child.Key, boundRoot(phase.Implementing), child)
			clock := r.sup.deps.Clock.(*hourClock)
			r.must(supervise.RequestSpawn{Claim: r.token})
			relaunches := 0
			for death := 1; death <= boundFailures; death++ {
				r.ready()
				clock.pass(tc.up)
				loc := r.machine.Claim().Locator
				if loc == nil {
					t.Fatalf("premise: the architect's run %d has no process to die", death)
				}
				launched := r.launches()
				_ = r.machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: clock.Now()}})
				r.settle()
				r.runOutbox("death " + strconv.Itoa(death))
				if r.launches() == launched {
					break
				}
				relaunches++
			}
			got := r.machine.Claim()
			if relaunches != tc.want {
				t.Errorf("an architect that died idle %v after each ready was relaunched %d times after up to %d deaths, want %d with a launch failure limit of %d; "+
					"the claim is %s with failure %q and budgets %+v", tc.up, relaunches, boundFailures, tc.want, boundLimit, got.State, got.Failure, got.Budgets)
			}
			if ranOut := got.State == supervise.StateFailed && strings.HasPrefix(got.Failure, launchesRanOut); ranOut != tc.ranOut {
				t.Errorf("an architect that died idle %v after each ready ends %s with failure %q and budgets %+v, want its launch failures ran out %v",
					tc.up, got.State, got.Failure, got.Budgets, tc.ranOut)
			}
		})
	}
}
