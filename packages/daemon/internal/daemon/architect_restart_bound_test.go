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

// boundOutcome answers how a restart bound scenario ended: the starts or relaunches that launched the architect again,
// whether its claim waits in the launch hold (supervise.WakeLaunchHeld), and whether it ended as its launch failures
// ran out.
func (r *boundRig) boundOutcome(restarts int) loopOutcome {
	got, wake := r.machine.Claim(), r.machine.View().WakeWaiting
	return loopOutcome{Restarts: restarts, Held: got.State == supervise.StateLaunching && wake != nil && wake.Kind == supervise.WakeLaunchHeld,
		RanOut: strings.HasPrefix(got.Failure, launchesRanOut)}
}

// wantHeld fails the test unless the architect was started again exactly want times and its claim then waits in the
// launch hold. On the join an architect at its launch failure limit is held until the oldest failed launch of the
// hour is an hour old, as INFRA-3570 holds it, and never ends as its launch failures ran out.
func (r *boundRig) wantHeld(what string, restarts, want int) {
	r.t.Helper()
	if got, w := r.boundOutcome(restarts), (loopOutcome{Restarts: want, Held: true, RanOut: false}); got != w {
		c := r.machine.Claim()
		r.t.Errorf("%s: ended as %+v, want %+v: its launch failure limit bounds the starts after its failures, and the start past "+
			"the limit waits in the launch hold; the claim is %s with failure %q, %d failed launches of the hour and budgets %+v",
			what, got, w, c.State, c.Failure, len(c.LaunchFailureTimes), c.Budgets)
	}
}

// A child issue's own architect owns its acceptance, which only it is told, so the workflow starts it again after
// it fails there. Each such start is a failed launch of the hour once it launches, as a root architect's start after
// a failure is, and ready keeps the hour: an architect that fails after each ready is started again boundLimit times,
// and the start after the next failure waits in the launch hold (the join's copy; on Task B alone the next failure
// ends the claim as its launch failures ran out). A launch refused past a limit of one is INFRA-3570's: the claim
// waits in the launch hold and does not fail, so the workflow does not start it again.
func TestAScopedOwnerThatFailsAtItsAcceptanceIsNotStartedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	t.Run("it fails after each ready", func(t *testing.T) {
		t.Parallel()
		child := boundChild(phase.Accepting)
		r := newBoundRig(t, boundLimit, child.Key, boundRoot(phase.Implementing), child)
		restarts := r.failsAfterEachReady(boundFailures)
		r.wantHeld("a child's architect that fails at its acceptance after each ready", restarts, boundLimit)
	})
	t.Run("every launch refused: the first refused launch holds the claim", func(t *testing.T) {
		t.Parallel()
		child := boundChild(phase.Accepting)
		r := newBoundRig(t, 1, child.Key, boundRoot(phase.Implementing), child)
		for range boundFailures {
			r.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the pane of the child's architect did not start")})
			r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pane of the child's architect did not start")})
		}
		_ = r.machine.Handle(r.ctx, supervise.RequestSpawn{Claim: r.token})
		r.settle()
		if got := r.boundOutcome(0); got != (loopOutcome{Held: true}) {
			c := r.machine.Claim()
			t.Fatalf("premise: after its refused launch the child's architect ended as %+v (%s, %q), want it held at its launch limit",
				got, c.State, c.Failure)
		}
		launched := r.launches()
		for round := range boundFailures {
			r.runOutbox("round " + strconv.Itoa(round+1))
		}
		r.wantHeld("a child's architect whose every launch is refused at its acceptance", r.launches()-launched, 0)
	})
}

// A root architect at its acceptance with no hold is its owner too. Its failures after each ready for a provider
// error that cannot clear fill the hour's failed launches in boundLimit starts, as they do wherever the root stands,
// and the start after the next failure waits in the launch hold (the join's copy; on Task B alone that failure ends
// the claim as its launch failures ran out and the workflow does not start it again at its acceptance).
func TestARootArchitectAtItsAcceptanceThatFailsAfterEachReadyIsNotStartedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	root := boundRoot(phase.Accepting)
	r := newBoundRig(t, boundLimit, root.Key, root)
	restarts := r.failsAfterEachReady(boundFailures)
	r.wantHeld("a root architect that fails at its acceptance after each ready", restarts, boundLimit)
}

// An architect that dies while idle after each ready is relaunched by its claim, and each relaunch after a death
// is a failed launch of the hour. Ready keeps the hour for an architect, so deaths soon after each ready fill it: with
// a limit of boundLimit the claim relaunches once, and the relaunch after the second death waits in the launch hold
// (the join's copy; on Task B alone the second death ends the claim as its launch failures ran out). The architect here is a child's, outside its acceptance, so the workflow does
// not start it again. The control runs each run for the launch failure window before it dies: such a run stayed up,
// so the count starts over at each death, and every death is relaunched.
func TestAnArchitectThatDiesIdleAfterEachReadyIsNotRelaunchedWithoutBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		up   time.Duration
		want loopOutcome
	}{
		{name: "each run dies a minute after its ready", up: time.Minute, want: loopOutcome{Restarts: boundLimit - 1, Held: true}},
		{name: "control: each run stays up for the launch failure window", up: launchFailureHour + time.Minute,
			want: loopOutcome{Restarts: boundFailures}},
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
			if got := r.boundOutcome(relaunches); got != tc.want {
				c := r.machine.Claim()
				t.Errorf("an architect that died idle %v after each ready, up to %d deaths, ended as %+v (relaunches, held, ran out), want %+v "+
					"with a launch failure limit of %d; the claim is %s with failure %q, %d failed launches of the hour and budgets %+v",
					tc.up, boundFailures, got, tc.want, boundLimit, c.State, c.Failure, len(c.LaunchFailureTimes), c.Budgets)
			}
		})
	}
}
