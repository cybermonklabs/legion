package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type claimFailures struct {
	mu   sync.Mutex
	seen []intake.ClaimFailed
}

func (h *claimFailures) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if failed, ok := fact.(intake.ClaimFailed); ok {
		h.mu.Lock()
		h.seen = append(h.seen, failed)
		h.mu.Unlock()
	}
	return intake.Result{}, nil
}

func (h *claimFailures) applied() []intake.ClaimFailed {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]intake.ClaimFailed(nil), h.seen...)
}

func TestTheFailedClaimFactNamesTheFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	limits := supervise.Limits{LaunchFailures: 2, PromptFailures: 3, PromptRetires: 2}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.PluginRelaunchable = true
	sup.deps.Limits = limits
	facts := &claimFailures{}
	w := &workflowRuntime{pool: pool, records: record.NewStore(), handlers: []intake.Handler{facts}, log: quietLogger()}
	w.attach(&supervision{supervisor: sup, log: quietLogger()})

	const issue = "LEGION-208"
	planner, err := claim.NewToken("legion", issue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(planner, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	for range 3 {
		if err := machine.Handle(ctx, supervise.RequestRegister{Claim: planner, Generation: machine.Claim().Generation,
			Session: "ses-plan", SessionFile: "/tmp/plan.jsonl", CapabilityHash: []byte("planner-capability"), PluginContract: 1}); err == nil {
			t.Fatal("a registration on a contract this daemon does not speak was taken, want it refused")
		}
	}
	failed := machine.Claim()
	if failed.State != supervise.StateExhausted {
		t.Fatalf("the planner is %s after its relaunches onto the current plugin ran out, want %s", failed.State, supervise.StateExhausted)
	}
	if failed.Failure == "" {
		t.Fatal("the failed planner carries no sentence, so the fact below proves nothing of the one the daemon applies")
	}

	if failed.FailedAt.IsZero() {
		t.Fatal("the failed planner carries no failure time, so the fact below proves nothing of the one the daemon applies")
	}

	want := intake.ClaimFailed{Issue: issue, Role: claim.RolePlanner, Reason: failed.Failure,
		Cause: supervise.CauseStalePlugin, Budgets: supervise.Budgets{LaunchFailures: 2}, Limits: limits}
	var applied []intake.ClaimFailed
	testwait.Eventually(t, "the planner's failure to reach the workflow", func() bool {
		applied = facts.applied()
		return len(applied) > 0
	})
	// The fact names the claim's failure time, which the workflow weighs against the time a retro opened. The clock's
	// monotonic reading does not travel, so the time is compared as a time, and the rest of the fact exactly.
	if len(applied) != 1 || !applied[0].FailedAt.Equal(failed.FailedAt) {
		t.Fatalf("the workflow was told %+v, want one fact that names the failure time %s of the claim", applied, failed.FailedAt)
	}
	want.FailedAt = applied[0].FailedAt
	if applied[0] != want {
		t.Fatalf("the workflow was told %+v, want exactly %+v failed at %s: the cause, the counters the failure left, the limits they ran "+
			"out against and the failure time travel with the sentence", applied, want, failed.FailedAt)
	}
}

func TestAFailedWorkersRestartAtTheBoundIsHeldAndTellsNoOneMore(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	limits := supervise.Limits{LaunchFailures: 2, PromptFailures: 3, PromptRetires: 2}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.PluginRelaunchable = true
	sup.deps.Limits = limits
	facts := &claimFailures{}
	w := &workflowRuntime{pool: pool, records: record.NewStore(), handlers: []intake.Handler{facts}, log: quietLogger()}
	w.attach(&supervision{supervisor: sup, log: quietLogger()})

	const issue = "LEGION-208"
	planner, err := claim.NewToken("legion", issue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(planner, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}
	for range 3 {
		if err := machine.Handle(ctx, supervise.RequestRegister{Claim: planner, Generation: machine.Claim().Generation,
			Session: "ses-plan", SessionFile: "/tmp/plan.jsonl", CapabilityHash: []byte("planner-capability"), PluginContract: 1}); err == nil {
			t.Fatal("a registration on a contract this daemon does not speak was taken, want it refused")
		}
	}
	if state := machine.Claim().State; state != supervise.StateExhausted {
		t.Fatalf("the planner is %s after its launches failed to the limit, want %s: the case proves nothing", state, supervise.StateExhausted)
	}
	testwait.Eventually(t, "the planner's failure to reach the workflow", func() bool { return len(facts.applied()) > 0 })

	if err := machine.Handle(ctx, supervise.RequestRetry{Claim: planner}); err != nil {
		t.Fatalf("the workflow's retry of the failed planner: %v", err)
	}
	if wake := machine.WaitingWake(); wake == nil || wake.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("the retried planner waits on %+v, want its launch held for its failed launches (%s)", wake, supervise.WakeLaunchHeld)
	}
	if state := machine.Claim().State; supervise.IsGone(state) {
		t.Fatalf("the held planner is %s, want it waiting to launch: the hold ends nothing", state)
	}
	if got := facts.applied(); len(got) != 1 {
		t.Fatalf("the workflow was told %d failures of the planner, want one: the hold at the bound tells no one more", len(got))
	}
}
