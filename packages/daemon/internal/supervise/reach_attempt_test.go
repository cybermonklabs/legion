package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type reachRuntime struct {
	*fake.Runtime
	finding runtime.RelaunchStopFindingKind
	failure error
	stops int
	prepares int
}

func (r *reachRuntime) PrepareRelaunchStop(_ context.Context, loc runtime.Locator, role claim.Role, generation uint64, replace bool, id string) (runtime.RelaunchStopPlan, error) {
	r.prepares++
	return runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{AttemptID: id, Target: loc, Role: role, Generation: generation, StopGrace: 10*time.Second, TmuxServer: "/test/tmux"})
}
func (r *reachRuntime) ContinueRelaunchStop(_ context.Context, p runtime.RelaunchStopPlan, send bool) (runtime.RelaunchStopFinding, error) {
	if send { r.stops++ }
	finding := runtime.RelaunchStopFinding{Kind: r.finding}
	if r.finding == runtime.RelaunchStopEnded { finding.Observation = runtime.Observation{Locator: p.Data().Target, Kind: runtime.Gone} }
	return finding, r.failure
}

func reachHarness(t *testing.T) (*harness, *reachRuntime) {
	t.Helper()
	h := newHarness(t)
	r := &reachRuntime{Runtime: h.rt, finding: runtime.RelaunchStopUnresolved}
	h.deps.Runtime = r
	h.start(h.store.load(h.token))
	h.reach(StateIdle)
	h.clock.Advance(UnreachableAfter + time.Minute)
	h.store.reportActivity(h.token, h.generation(), ActivityReport{At: h.clock.Now().Add(-UnreachableAfter-time.Second)})
	return h, r
}

func requestReach(h *harness) error {
	return h.m.Handle(h.ctx, RequestRelaunch{Claim: h.token, Step: h.store.load(h.token).Step, Cause: "Envoy cannot reach its session", At: h.clock.Now()})
}

func TestUnsettledRelaunchSurvivesAnOrdinaryWriteAndBlocksAnotherLaunch(t *testing.T) {
	t.Parallel()
	h, r := reachHarness(t)
	if err := requestReach(h); !errors.Is(err, ErrRelaunchPending) { t.Fatalf("unsettled dispatch = %v", err) }
	first := h.claim().RelaunchAttempt.ID
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile, PluginContract: h.deps.PluginContract})
	if a := h.store.load(h.token).RelaunchAttempt; a == nil || a.ID != first || a.Phase != RelaunchDispatching { t.Fatalf("ordinary write erased attempt: %+v", a) }
	_ = requestReach(h)
	if r.prepares != 1 || len(h.rt.CallsOf("Resume")) != 0 || !h.claim().LastRelaunch.IsZero() { t.Fatalf("pending recovery started a competing launch: prepares=%d resumes=%d claim=%+v", r.prepares, len(h.rt.CallsOf("Resume")), h.claim()) }
}

func TestAnUnknownRelaunchDispatchRemainsPending(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, errors.New("connection closed"), errors.New("launcher answered false")} {
		t.Run(failure.Error(), func(t *testing.T) {
			h, r := reachHarness(t)
			r.failure = failure
			_ = requestReach(h)
			a := h.store.load(h.token).RelaunchAttempt
			if a == nil || a.Phase != RelaunchDispatching || a.Refusal != nil || !h.claim().LastRelaunch.IsZero() || len(h.rt.CallsOf("Resume")) != 0 { t.Fatalf("possible-effect error aborted recovery: %+v", h.claim()) }
		})
	}
}

func TestPendingRelaunchOwnsItsTargetAcrossHaltAndRebuild(t *testing.T) {
	t.Parallel()
	h, r := reachHarness(t)
	old := h.locator()
	_ = requestReach(h)
	id := h.claim().RelaunchAttempt.ID
	h.restart()
	r.finding = runtime.RelaunchStopEnded
	if err := h.m.ReconcileRelaunch(h.ctx); err != nil { t.Fatal(err) }
	got := h.claim()
	if got.RelaunchAttempt.ID != id || got.RelaunchAttempt.Continuation.State != ContinuationStarted || got.Locator == nil || got.Locator.Incarnation == old.Incarnation || len(h.rt.CallsOf("Resume")) != 1 { t.Fatalf("restored attempt did not continue exactly once: %+v", got) }
	if err := h.m.ReconcileRelaunch(h.ctx); err != nil { t.Fatal(err) }
	if len(h.rt.CallsOf("Resume")) != 1 { t.Fatal("terminal attempt launched twice") }
}

func TestReachContinuationReservesItsGenerationBeforeResume(t *testing.T) {
	t.Parallel()
	h, r := reachHarness(t)
	r.finding = runtime.RelaunchStopEnded
	before := h.claim().Budgets
	h.rt.OnResume = func(context.Context) error {
		stored := h.store.load(h.token)
		if stored.RelaunchAttempt == nil || stored.RelaunchAttempt.Continuation.State != ContinuationReserved || stored.RelaunchAttempt.Continuation.Generation != stored.Generation || len(stored.BootTokenHash) == 0 || stored.Locator != nil { t.Errorf("Resume preceded its reservation: %+v", stored) }
		return nil
	}
	if err := requestReach(h); err != nil { t.Fatal(err) }
	got := h.claim()
	if got.RelaunchAttempt.Continuation.State != ContinuationStarted || got.Budgets != before || got.ContinuedFence != nil { t.Fatalf("continuation = %+v", got) }
}

func TestALaterGuardRefusalCannotAbortADispatchedRelaunch(t *testing.T) {
	t.Parallel()
	h, r := reachHarness(t)
	_ = requestReach(h)
	sends := r.stops
	h.store.reportActivity(h.token, h.generation(), ActivityReport{At: h.clock.Now(), Background: true, Kinds: []string{"bash"}})
	_ = h.m.ReconcileRelaunch(h.ctx)
	if r.stops != sends || h.claim().RelaunchAttempt.Phase != RelaunchDispatching { t.Fatalf("new guard did not preserve old attempt: %+v", h.claim()) }
	r.finding = runtime.RelaunchStopEnded
	if err := h.m.Handle(h.ctx, RequestStop{Claim: h.token, By: SuspendedByOperator}); err != nil && !errors.Is(err, ErrRelaunchPending) { t.Fatal(err) }
	if err := h.m.ReconcileRelaunch(h.ctx); err != nil { t.Fatal(err) }
	if got := h.claim(); got.State != StateRetired || got.RelaunchAttempt.Continuation.State != ContinuationCanceled || len(h.rt.CallsOf("Resume")) != 0 { t.Fatalf("retirement lost to reach guard: %+v", got) }
}

func TestEveryEndingOfAClaimCancelsItsContinuation(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByOperator, SuspendedByController, SuspendedByDaemon, SuspendedByReleased} {
		t.Run(string(by), func(t *testing.T) {
			h, r := reachHarness(t)
			_ = requestReach(h)
			if err := h.m.Handle(h.ctx, RequestSuspend{Claim: h.token, By: by, Reason: "stop"}); err != nil && !errors.Is(err, ErrSuspendHeld) && !errors.Is(err, ErrRelaunchPending) { t.Fatal(err) }
			r.finding = runtime.RelaunchStopEnded
			if err := h.m.ReconcileRelaunch(h.ctx); err != nil { t.Fatal(err) }
			if got := h.claim(); got.State != StateSuspended || got.SuspendedBy != by || got.RelaunchAttempt.Continuation.State != ContinuationCanceled || len(h.rt.CallsOf("Resume")) != 0 { t.Fatalf("held ending = %+v", got) }
		})
	}
}

func TestReachRelaunchSendsNoCleanStopAcrossRestart(t *testing.T) {
	t.Parallel()
	h, r := reachHarness(t)
	clean := 0
	h.deps.SessionGone = func(string) { clean++ }
	h.start(h.store.load(h.token))
	_ = requestReach(h)
	h.restart()
	r.finding = runtime.RelaunchStopEnded
	if err := h.m.ReconcileRelaunch(h.ctx); err != nil { t.Fatal(err) }
	if clean != 0 || h.m.View().Stopping { t.Fatalf("same-session recovery clean stops=%d, stopping=%t", clean, h.m.View().Stopping) }
}
