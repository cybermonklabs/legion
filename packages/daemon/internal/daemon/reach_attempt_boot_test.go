package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var (
	errReachProofWriteCut = errors.New("the database connection ended during the claim write")
	errReachProofFrameCut = errors.New("the launcher connection closed after the stop frame's write began")
)

// reachProofStillRunning is a stop whose frame reached the original process while that process
// is still inside its grace: the attempt stays dispatching.
var reachProofStillRunning = fake.ContinueResult{Kind: runtime.RelaunchStopUnresolved, Observation: runtime.Observation{Kind: runtime.Alive}}

func reachProofLocator(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31998:909998",
		Tmux: &runtime.TmuxLocator{Window: "@98", Pane: "%98"}}
}

func reachProofAttempt(t *testing.T, st supervise.Store, c supervise.Claim, id string, at time.Time) supervise.RelaunchAttempt {
	t.Helper()
	plan, err := runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{AttemptID: id, Target: *c.Locator,
		Role: c.Role, Generation: c.Generation, StopGrace: 10 * time.Second, TmuxServer: "test-private-server"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := supervise.NewRelaunchAttempt(id, c, plan, "Envoy cannot reach the session", at)
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.BeginRelaunchAttempt(context.Background(), c, a)
	if err != nil || w.Disposition != supervise.AttemptApplied || w.Attempt.Phase != supervise.RelaunchPrepared {
		t.Fatalf("begin %s = %+v, %v", id, w, err)
	}
	return w.Attempt
}

// reachProofContinuation is what an earlier daemon left durable: a dispatched stop whose original
// process ended with no independent cause, so its same-session launch is queued, and where reserved
// is set, that launch's next generation and boot token are reserved before any Resume.
func reachProofContinuation(t *testing.T, st supervise.Store, c supervise.Claim, reserved bool, at time.Time) supervise.Claim {
	t.Helper()
	ctx := context.Background()
	a := reachProofAttempt(t, st, c, "attempt-before-boot", at)
	if w, err := st.DispatchRelaunchAttempt(ctx, c.Token, a.ID, "dispatch-before-boot", a.Plan); err != nil || !w.Confirmed() {
		t.Fatalf("dispatch = %+v, %v", w, err)
	}
	next := c
	next.State, next.Locator, next.ProcessBackend = supervise.StateLaunching, nil, supervise.ProcessBackend{}
	w, err := st.SettleRelaunchAttempt(ctx, c.Token, a.ID, supervise.EndedRelaunch{
		Expected: supervise.RelaunchStandingOf(c), Observation: runtime.Observation{Locator: a.Target, Kind: runtime.Gone},
		Next: next, Continue: true, At: at.Add(time.Minute),
	})
	if err != nil || !w.Confirmed() || w.Claim == nil || w.Attempt.Continuation.State != supervise.ContinuationQueued {
		t.Fatalf("ended continuation = %+v, %v", w, err)
	}
	c = *w.Claim
	if reserved {
		next = c
		next.Generation++
		next.BootTokenHash = supervise.HashBootToken("the-reserved-launch-before-boot")
		w, err = st.SettleRelaunchAttempt(ctx, c.Token, a.ID, supervise.ReservedRelaunch{
			Expected: supervise.RelaunchStandingOf(c), Next: next, Generation: next.Generation, At: at.Add(2 * time.Minute),
		})
		if err != nil || !w.Confirmed() || w.Attempt.Continuation.State != supervise.ContinuationReserved {
			t.Fatalf("reserved continuation = %+v, %v", w, err)
		}
	}
	read, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || read.RelaunchAttempt == nil || read.RelaunchAttempt.ID != a.ID {
		t.Fatalf("read the continuation back = %+v, %t, %v", read, found, err)
	}
	return read
}

func TestAReservedContinuationRelaunchesOnlyAfterOrphanReconciliation(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, _ := claim.ProjectToken(cfg.Project)
	token, _ := claim.NewToken(project, "LEGION-4", claim.RoleReviewer)
	putClaim(t, cfg, supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-4", Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateIdle, Locator: reachProofLocator(token), Session: "ses-reviewer",
		SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion(),
		Budgets: supervise.Budgets{Deaths: 1, PromptFailures: 1}})
	writePrompt(t, cfg, token)
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	reserved := reachProofContinuation(t, st, storedClaim(t, cfg, token), true, time.Now().Add(-time.Hour))
	id, applied := reserved.RelaunchAttempt.ID, reserved.RelaunchAttempt.AppliedAt
	rt := &reconcileHold{Runtime: fake.NewRuntime()}
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	d := startDaemon(t, cfg, o)
	bootReconciliations := func() int {
		boots := 0
		for _, call := range rt.CallsOf("ReconcileOrphans") {
			if call.Grace == 0 {
				boots++
			}
		}
		return boots
	}
	testwait.Eventually(t, "repeated failed boot reconciliations", func() bool { return bootReconciliations() >= 2 })
	waiting := storedClaim(t, cfg, token)
	if waiting.State != supervise.StateLaunchUncertain || waiting.Locator != nil || waiting.Generation != 2 ||
		waiting.RelaunchAttempt == nil || waiting.RelaunchAttempt.ID != id ||
		waiting.RelaunchAttempt.Continuation.State != supervise.ContinuationReserved ||
		!waiting.LastRelaunch.Equal(applied) || waiting.Budgets != reserved.Budgets {
		t.Fatalf("failed orphan reconciliation changed the reserved launch: %+v", waiting)
	}
	if launched := len(rt.CallsOf("Resume")) + len(rt.CallsOf("Spawn")); launched != 0 {
		t.Fatalf("%d processes launched while orphan reconciliation failed: %+v", launched, rt.Calls())
	}
	failed := bootReconciliations()
	rt.release()
	testwait.Eventually(t, "the reserved continuation's recorded successor", func() bool {
		return d.claim(token).Locator != nil
	})
	d.stop()
	got := storedClaim(t, cfg, token)
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || len(rt.CallsOf("Spawn")) != 0 || resumes[0].Spec.Generation != 3 ||
		resumes[0].Spec.ResumeSession != reserved.Session || resumes[0].Previous != nil || got.Locator == nil || got.Generation != 3 ||
		got.RelaunchAttempt == nil || got.RelaunchAttempt.ID != id || got.RelaunchAttempt.Continuation.State != supervise.ContinuationStarted ||
		got.RelaunchAttempt.Continuation.Generation != 3 || got.RelaunchAttempt.Continuation.Incarnation != got.Locator.Incarnation ||
		!got.LastRelaunch.Equal(applied) || !got.RelaunchAttempt.AppliedAt.Equal(applied) || got.LastRelaunchGeneration != 3 ||
		got.Budgets != reserved.Budgets {
		t.Fatalf("boot did not start exactly one uncharged successor of the same continuation: claim=%+v resumes=%+v", got, resumes)
	}
	boots := 0
	for _, call := range rt.Calls() {
		if call.Method == "ReconcileOrphans" && call.Grace == 0 {
			boots++
		}
		if call.Method == "Resume" && boots <= failed {
			t.Fatalf("Resume followed %d boot reconciliations, none after the failures ended", boots)
		}
	}
	if unresolved, err := st.UnresolvedRelaunchAttempts(context.Background(), project); err != nil || len(unresolved) != 0 {
		t.Fatalf("post-halt rollback read = %+v, %v", unresolved, err)
	}
}

// reachProofFaultStore is the real store with a cut beside the transaction: one claim write into
// failState answers an owed error, and afterReserved runs once just after a reservation commits.
type reachProofFaultStore struct {
	*store.Store
	mu            sync.Mutex
	failState     supervise.ClaimState
	afterReserved func()
}

func (s *reachProofFaultStore) claimCut(c supervise.Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failState != "" && c.State == s.failState {
		s.failState = ""
		return errReachProofWriteCut
	}
	return nil
}

func (s *reachProofFaultStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	if err := s.claimCut(c); err != nil {
		return err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *reachProofFaultStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	if err := s.claimCut(c); err != nil {
		return err
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s *reachProofFaultStore) RetireDelivery(ctx context.Context, c supervise.Claim, id string) error {
	if err := s.claimCut(c); err != nil {
		return err
	}
	return s.Store.RetireDelivery(ctx, c, id)
}

func (s *reachProofFaultStore) SettleRelaunchAttempt(ctx context.Context, token claim.Token, id string, settlement supervise.RelaunchSettlement) (supervise.AttemptWrite, error) {
	w, err := s.Store.SettleRelaunchAttempt(ctx, token, id, settlement)
	if _, reserved := settlement.(supervise.ReservedRelaunch); reserved && err == nil && w.Confirmed() {
		s.mu.Lock()
		hook := s.afterReserved
		s.afterReserved = nil
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	return w, err
}

type reachProofCut int

const (
	reachProofNoCut reachProofCut = iota
	reachProofCutBeforeCommit
	reachProofCutAfterCommit
)

// reachProofRun is one claim of the pause rig's LEGION-208 on real PostgreSQL, its machine over
// the fake runtime, a held clock and the pause's real stop transaction.
type reachProofRun struct {
	t        *testing.T
	r        *pauseRig
	sup      *supervisor
	rt       *fake.Runtime
	clock    *heldClock
	faults   *reachProofFaultStore
	machine  *supervise.Machine
	token    claim.Token
	role     claim.Role
	base     int
	before   supervise.Budgets
	attempt  string
	original string
	mu       sync.Mutex
	cut      reachProofCut
}

func newReachProofRun(t *testing.T, role claim.Role) *reachProofRun {
	t.Helper()
	r := newPauseRig(t)
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", pauseIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	sup, rt := r.supervisor()
	run := &reachProofRun{t: t, r: r, sup: sup, rt: rt, clock: &heldClock{}, faults: &reachProofFaultStore{Store: r.st},
		token: mustClaimToken(t, pauseIssue, role), role: role}
	sup.deps.Store, sup.deps.Clock, sup.deps.ClaimActivity = run.faults, run.clock, r.st.ClaimActivity
	sup.deps.TurnActivityHeartbeatContract = api.TurnActivityHeartbeatContract()
	sup.deps.PauseStopped = run.pauseStopped
	rt.Now = run.clock.Now
	r.pauses.supervisor = sup
	return run
}

func (run *reachProofRun) pauseStopped(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
	run.mu.Lock()
	cut := run.cut
	run.cut = reachProofNoCut
	run.mu.Unlock()
	switch cut {
	case reachProofCutBeforeCommit:
		return errReachProofWriteCut
	case reachProofCutAfterCommit:
		if err := run.r.pauses.stopped(ctx, c, stop); err != nil {
			return err
		}
		return errReachProofWriteCut
	}
	return run.r.pauses.stopped(ctx, c, stop)
}

func (run *reachProofRun) cutNextStop(cut reachProofCut) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.cut = cut
}

func (run *reachProofRun) launch() {
	run.t.Helper()
	launchedClaim(run.t, run.sup, pauseIssue, pauseIssue, run.role)
	run.machine, _ = run.sup.Machine(run.token)
	run.base = len(run.rt.CallsOf("Spawn")) + len(run.rt.CallsOf("Resume"))
	run.before = run.machine.Claim().Budgets
	run.activity(false)
}

func (run *reachProofRun) activity(background bool) {
	run.t.Helper()
	c := run.machine.Claim()
	at := run.clock.Now()
	report := claim.SessionActivity{At: at}
	if background {
		report.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
	}
	if known, err := run.r.st.PutClaimActivity(run.r.ctx, c.Token, c.Generation, report, at); err != nil || !known {
		run.t.Fatalf("report the original process's activity = %t, %v", known, err)
	}
}

func (run *reachProofRun) request() error {
	run.t.Helper()
	step, err := run.r.st.ClaimStep(run.r.ctx, run.token)
	if err != nil {
		run.t.Fatal(err)
	}
	err = run.machine.Handle(run.r.ctx, supervise.RequestRelaunch{Claim: run.token, Step: step,
		Cause: "Envoy cannot reach the session", At: run.clock.Now()})
	run.machine.Wait()
	return err
}

// cutRelaunch begins the attempt with its stop frame cut after its write began; with background,
// the launcher reconnects after the original process starts a background job, so the guard
// forbids the reach stop from being sent again.
func (run *reachProofRun) cutRelaunch(background bool) {
	run.t.Helper()
	run.rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind: runtime.RelaunchStopUnresolved, Err: errReachProofFrameCut})
	if err := run.request(); !errors.Is(err, supervise.ErrRelaunchPending) {
		run.t.Fatalf("cut stop frame = %v, want the attempt pending", err)
	}
	a := run.stored().RelaunchAttempt
	if a == nil || a.Phase != supervise.RelaunchDispatching || a.DispatchSequence != 1 {
		run.t.Fatalf("cut attempt = %+v", a)
	}
	run.attempt, run.original = a.ID, a.Target.Incarnation
	if !background {
		return
	}
	run.activity(true)
	if err := run.machine.ReconcileRelaunch(run.r.ctx); !errors.Is(err, supervise.ErrRelaunchPending) {
		run.t.Fatalf("reconnected sweep = %v, want the attempt pending", err)
	}
	calls := run.rt.CallsOf("ContinueRelaunchStop")
	if a := run.stored().RelaunchAttempt; len(calls) != 2 || calls[1].MaySend || a.Phase != supervise.RelaunchDispatching || a.DispatchSequence != 1 {
		run.t.Fatalf("the guard did not keep the reconnected stop observing only: calls=%+v attempt=%+v", calls, a)
	}
}

func (run *reachProofRun) stored() supervise.Claim {
	run.t.Helper()
	c, found, err := run.r.st.ReadClaim(run.r.ctx, run.token)
	if err != nil || !found {
		run.t.Fatalf("read %s = %t, %v", run.token, found, err)
	}
	return c
}

func (run *reachProofRun) launches() int {
	return len(run.rt.CallsOf("Spawn")) + len(run.rt.CallsOf("Resume")) - run.base
}

func (run *reachProofRun) runner() *outbox {
	return &outbox{pool: run.r.pool, records: record.NewStore(), supervisor: run.sup, trees: run.r.st, project: "legion",
		dispatchProject: "LEGION", stateDir: run.t.TempDir(), tokens: outboxTokens{}, notices: &outboxPublisher{},
		log: quietLogger(), now: time.Now}
}

func (run *reachProofRun) pauseStop(pause int64) error {
	return run.runner().execute(run.r.ctx, mustOutboxRow(run.t, pauseIssue, record.SuperviseRequest{Op: "pause_stop",
		Tree: pauseIssue, Role: run.role, Generation: 1, Pause: pause, Reason: "project LEGION is paused"}, time.Now()))
}

func (run *reachProofRun) closeTree() error {
	until := time.Now().Add(-time.Minute)
	root := podIssueRecord()
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(run.t, run.r.pool, record.NewStore(), root)
	return run.runner().execute(run.r.ctx, mustOutboxRow(run.t, pauseIssue, record.SuperviseRequest{Op: "tree_close",
		Tree: pauseIssue, Role: run.role, Claim: run.token, Generation: 1, Linger: 1}, time.Now()))
}

// halt stops the daemon's machines and reads the rollback precondition a downgrade reads then.
func (run *reachProofRun) halt() []supervise.RelaunchAttempt {
	run.t.Helper()
	run.sup.stop()
	pending, err := run.r.st.UnresolvedRelaunchAttempts(run.r.ctx, "legion")
	if err != nil {
		run.t.Fatal(err)
	}
	return pending
}

// rebuild is the next daemon's boot over the same database and runtime.
func (run *reachProofRun) rebuild() []claim.Token {
	run.t.Helper()
	run.sup.stop()
	sup := newSupervisor(run.r.ctx, run.r.st, "legion", run.t.TempDir(), quietLogger())
	sup.deps = run.sup.deps
	run.t.Cleanup(sup.stop)
	claims, err := run.r.st.EveryClaimOfProject(run.r.ctx, "legion")
	if err != nil {
		run.t.Fatal(err)
	}
	unfinished, err := sup.restore(run.r.ctx, claims)
	if err != nil {
		run.t.Fatal(err)
	}
	machine, found := sup.Machine(run.token)
	if !found {
		run.t.Fatalf("the boot restored no machine of %s", run.token)
	}
	run.sup, run.machine, run.r.pauses.supervisor = sup, machine, sup
	return unfinished
}

func (run *reachProofRun) launchUnfinished(unfinished []claim.Token) {
	run.t.Helper()
	s := &supervision{log: quietLogger(), supervisor: run.sup, refreshGate: supervise.NewRefreshGate(0)}
	if refused := s.launchUnfinished(run.r.ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		run.t.Fatalf("boot relaunch refused %v", refused)
	}
	run.machine.Wait()
}

func (run *reachProofRun) endPause() {
	run.t.Helper()
	ended := run.r.resume()
	if err := run.machine.Handle(run.r.ctx, supervise.ResumePause{Claim: run.token, Pause: ended.ID}); err != nil {
		run.t.Fatalf("the resume's event: %v", err)
	}
	run.machine.Wait()
}

// resumeProject ends the pause and runs the start the pause's stop queued for its owed launch.
func (run *reachProofRun) resumeProject() {
	run.t.Helper()
	run.endPause()
	if err := run.runner().RunOnce(run.r.ctx); err != nil {
		run.t.Fatalf("run the resume's held start: %v", err)
	}
	run.machine.Wait()
}

// wantSends holds that every stop the attempt sent re-drove its one frozen stop of the original
// target under a fresh durable dispatch, and that it sent n.
func (run *reachProofRun) wantSends(n int) {
	run.t.Helper()
	var sends []fake.Call
	for _, call := range run.rt.CallsOf("ContinueRelaunchStop") {
		if call.MaySend {
			sends = append(sends, call)
		}
	}
	if len(sends) != n {
		run.t.Fatalf("stop sends = %d, want %d: %+v", len(sends), n, sends)
	}
	for i, call := range sends {
		var plan runtime.RelaunchStopPlan
		if err := json.Unmarshal(call.Plan, &plan); err != nil {
			run.t.Fatal(err)
		}
		d := plan.Data()
		if d.AttemptID != run.attempt || d.Target.Incarnation != run.original || call.DispatchSequence != uint64(i+1) {
			run.t.Fatalf("send %d = %+v, want attempt %s's frozen stop of %s at dispatch %d", i, d, run.attempt, run.original, i+1)
		}
	}
	if suspends := run.rt.CallsOf("Suspend"); len(suspends) != 0 {
		run.t.Fatalf("an ordinary stop was sent beside the attempt's: %+v", suspends)
	}
}

// wantRetired holds the close's end: the claim retired with this attempt's own settlement, no
// successor, the tree's reserved cleanup confirmed, and the accounting of the end the original
// process had: an independent cause on the ordinary death path, any other end counted once.
func (run *reachProofRun) wantRetired(independent bool) {
	run.t.Helper()
	got := run.stored()
	a := got.RelaunchAttempt
	if got.State != supervise.StateRetired || got.Locator != nil || a == nil || a.ID != run.attempt ||
		a.Phase != supervise.RelaunchEndedPhase || run.launches() != 0 || got.Budgets != run.before {
		run.t.Fatalf("the close did not retire the claim with its attempt alone: %+v", got)
	}
	if cause, retiring := a.Held.Retirement(); !retiring || cause == "" {
		run.t.Fatalf("the attempt settled without its held retirement: %+v", a)
	}
	switch {
	case independent && (a.Continuation.State != supervise.ContinuationNone || !got.LastRelaunch.IsZero() ||
		a.Evidence == nil || !a.Evidence.OutOfMemory || got.LastDeathCause == ""):
		run.t.Fatalf("the independent end was not settled on the ordinary death path: %+v", got)
	case !independent && (a.Continuation.State != supervise.ContinuationCanceled || !got.LastRelaunch.Equal(a.AppliedAt)):
		run.t.Fatalf("the ambiguous end was not counted once with its continuation canceled: %+v", got)
	}
	cleaned := false
	for _, call := range run.rt.CallsOf("CleanupTree") {
		cleaned = cleaned || call.Tree == pauseIssue
	}
	opened, err := run.r.st.OpenTreeLifecycle(run.r.ctx, "legion", pauseIssue, treelifecycle.AuthorityWorkflow)
	if !cleaned || err != nil || opened.Epoch != 2 {
		run.t.Fatalf("the reserved cleanup did not confirm: cleaned=%t lifecycle=%+v err=%v", cleaned, opened, err)
	}
}

// wantPauseStopped holds the pause's end of a dispatched stop: suspended for the pause, unretired,
// its continuation canceled with the attempt counted once, and the stop owing the role a launch.
func (run *reachProofRun) wantPauseStopped(held store.Pause) {
	run.t.Helper()
	got := run.stored()
	a := got.RelaunchAttempt
	if got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByReleased || got.Locator != nil ||
		a == nil || a.ID != run.attempt || a.Continuation.State != supervise.ContinuationCanceled ||
		!got.LastRelaunch.Equal(a.AppliedAt) || got.Budgets != run.before || run.launches() != 0 {
		run.t.Fatalf("the pause did not end the dispatched stop as a pause: %+v", got)
	}
	if stops := run.r.stops(held.ID, run.role); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		run.t.Fatalf("the pause's stops = %+v, want one stopped owing a launch", stops)
	}
}

// wantRelaunchedOnItsSession holds one ordinary launch since the pause's stop, resuming the
// claim's own session, with the canceled continuation left as it was.
func (run *reachProofRun) wantRelaunchedOnItsSession(session string) {
	run.t.Helper()
	got := run.stored()
	resumes := run.rt.CallsOf("Resume")
	if run.launches() != 1 || len(resumes) != 1 || resumes[0].Spec.ResumeSession != session || got.Locator == nil ||
		got.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled || got.Budgets != run.before {
		run.t.Fatalf("the resume did not relaunch the claim once on its session: %+v resumes=%+v", got, resumes)
	}
}

func TestTheClaimWriteFunnelCancelsAContinuation(t *testing.T) {
	t.Parallel()
	for _, reserved := range []bool{false, true} {
		for _, cut := range []reachProofCut{reachProofCutBeforeCommit, reachProofCutAfterCommit} {
			t.Run(fmt.Sprintf("pause/reserved=%t/after-commit=%t", reserved, cut == reachProofCutAfterCommit), func(t *testing.T) {
				t.Parallel()
				run := newReachProofRun(t, claim.RoleTester)
				var held store.Pause
				if reserved {
					run.faults.afterReserved = func() { held = run.r.pauseLegion() }
				} else {
					run.rt.OnContinueRelaunchStop = func(context.Context, runtime.RelaunchStopPlan, bool) error {
						if held.ID == 0 {
							held = run.r.pauseLegion()
						}
						return nil
					}
				}
				run.launch()
				session := run.machine.Claim().Session
				if err := run.request(); err != nil {
					t.Fatalf("the relaunch whose continuation the pause holds: %v", err)
				}
				waiting := run.stored()
				want := supervise.ContinuationQueued
				if reserved {
					want = supervise.ContinuationReserved
				}
				if a := waiting.RelaunchAttempt; a == nil || a.Continuation.State != want || waiting.Locator != nil || run.launches() != 0 ||
					reserved && a.Continuation.Generation != waiting.Generation {
					t.Fatalf("the pause's gate did not hold a %s continuation: %+v", want, waiting)
				}
				run.attempt = waiting.RelaunchAttempt.ID
				run.cutNextStop(cut)
				if err := run.pauseStop(held.ID); !errors.Is(err, errReachProofWriteCut) {
					t.Fatalf("the cut pause stop = %v", err)
				}
				mid := run.stored()
				if committed := cut == reachProofCutAfterCommit; committed != (mid.State == supervise.StateSuspended) ||
					committed != (mid.RelaunchAttempt.Continuation.State == supervise.ContinuationCanceled) {
					t.Fatalf("the claim and its continuation crossed different commits: %+v", mid)
				}
				if err := run.pauseStop(held.ID); err != nil {
					t.Fatalf("the pause stop asked again: %v", err)
				}
				run.wantPauseStopped(held)
				if mid.RelaunchAttempt.Continuation.Generation != run.stored().RelaunchAttempt.Continuation.Generation {
					t.Fatalf("the cancellation moved the reservation's generation: %+v", run.stored().RelaunchAttempt)
				}
				if pending := run.halt(); len(pending) != 0 {
					t.Fatalf("post-halt rollback read = %+v", pending)
				}
				run.rebuild()
				run.r.resume()
				if err := run.machine.Handle(run.r.ctx, supervise.RequestResume{Claim: run.token, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("an ordinary resume after the cancellation: %v", err)
				}
				run.machine.Wait()
				run.wantRelaunchedOnItsSession(session)
				reachProofAttempt(t, run.r.st, run.stored(), "a-new-attempt-after-the-pause", run.clock.Now())
			})
		}
	}
	for _, ending := range []string{"failLaunch", "startLeft"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			run := newReachProofRun(t, claim.RoleTester)
			c := supervise.Claim{Token: run.token, Project: "legion", Tree: pauseIssue, Issue: pauseIssue, Role: claim.RoleTester,
				State: supervise.StateIdle, Generation: 1, ServingGeneration: 1, Locator: reachProofLocator(run.token),
				Session: "ses-tester", SessionFile: "/sessions/tester.jsonl"}
			if ending == "startLeft" {
				c.Start = supervise.StartWork{Phase: phase.Testing, Generation: 1}
				run.sup.deps.PhaseHolds = func(context.Context, supervise.Claim, supervise.Delivery) (bool, error) { return false, nil }
			} else {
				run.faults.failState = supervise.StateFailed
				run.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the launcher refused the first start")},
					fake.SpawnResult{Err: errors.New("the launcher refused the second start")})
			}
			admitted, err := run.r.st.AdmitClaim(run.r.ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			seeded := reachProofContinuation(t, run.r.st, admitted, false, run.clock.Now().Add(-time.Hour))
			run.attempt, run.before = seeded.RelaunchAttempt.ID, seeded.Budgets
			applied := seeded.LastRelaunch
			run.launchUnfinished(run.rebuild())
			wantState, wantResumes := supervise.StateSuspended, 0
			if ending == "failLaunch" {
				wantState, wantResumes = supervise.StateFailed, 2
				if owed := run.stored(); owed.State == supervise.StateFailed || owed.RelaunchAttempt.Continuation.State != supervise.ContinuationReserved {
					t.Fatalf("the failed launch's cut write was not left owed beside its reservation: %+v", owed)
				}
				if err := run.machine.ReconcileRelaunch(run.r.ctx); err != nil {
					t.Fatalf("the sweep's repair of the owed failed write: %v", err)
				}
			}
			got := run.stored()
			if got.State != wantState || got.RelaunchAttempt.ID != run.attempt || got.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled ||
				got.Budgets.LaunchFailures != wantResumes || got.Budgets.Deaths != 0 || got.Budgets.PromptFailures != 0 || got.Budgets.PromptRetires != 0 ||
				!got.LastRelaunch.Equal(applied) || !got.RelaunchAttempt.AppliedAt.Equal(applied) ||
				len(run.rt.CallsOf("Resume")) != wantResumes || len(run.rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("%s did not cancel exactly its continuation: %+v calls=%+v", ending, got, run.rt.Calls())
			}
			if ending == "startLeft" && got.SuspendedBy != supervise.SuspendedByDaemon {
				t.Fatalf("the start left suspended the claim by %q, want the daemon", got.SuspendedBy)
			}
			for _, call := range run.rt.CallsOf("Resume") {
				if call.Spec.ResumeSession != c.Session {
					t.Fatalf("the continuation's try resumed %q, want %q", call.Spec.ResumeSession, c.Session)
				}
			}
			if pending := run.halt(); len(pending) != 0 {
				t.Fatalf("post-halt rollback read = %+v", pending)
			}
			run.rebuild()
			var ordinary supervise.Event = supervise.RequestResume{Claim: run.token, By: supervise.SuspendedByOperator}
			if ending == "failLaunch" {
				ordinary = supervise.RequestRetry{Claim: run.token}
			}
			if err := run.machine.Handle(run.r.ctx, ordinary); err != nil {
				t.Fatalf("an ordinary launch after %s: %v", ending, err)
			}
			run.machine.Wait()
			got = run.stored()
			if got.Locator == nil || len(run.rt.CallsOf("Resume")) != wantResumes+1 || len(run.rt.CallsOf("Spawn")) != 0 ||
				got.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled || !got.LastRelaunch.Equal(applied) {
				t.Fatalf("the ordinary launch after %s stayed fenced: %+v calls=%+v", ending, got, run.rt.Calls())
			}
			reachProofAttempt(t, run.r.st, got, "a-new-attempt-after-"+ending, run.clock.Now())
		})
	}
}

func TestATreeCloseStopsTheOriginalTargetDespiteTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("close", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		run.cutRelaunch(true)
		if err := run.closeTree(); err != nil {
			t.Fatalf("the tree close: %v", err)
		}
		run.wantSends(2)
		run.wantRetired(false)
	})
	t.Run("pause", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		session := run.machine.Claim().Session
		run.cutRelaunch(true)
		held := run.r.pauseLegion()
		run.rt.ScriptContinueRelaunchStop(reachProofStillRunning)
		if err := run.pauseStop(held.ID); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the pause stop while its stop is in grace = %v, want ErrSuspendHeld's wait", err)
		}
		c := run.stored()
		if request, suspending := c.RelaunchAttempt.Held.Suspension(); !suspending || request.Pause != held.ID ||
			c.RelaunchAttempt.Phase != supervise.RelaunchDispatching || c.Locator == nil || c.State == supervise.StateSuspended {
			t.Fatalf("the pause was not held over the dispatched stop: %+v", c)
		}
		if err := run.machine.ReconcileRelaunch(run.r.ctx); err != nil {
			t.Fatalf("the sweep that sees the original end: %v", err)
		}
		run.wantSends(3)
		run.wantPauseStopped(held)
		run.resumeProject()
		run.wantRelaunchedOnItsSession(session)
	})
	t.Run("halt between the ended settlement and the pause write", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		run.cutRelaunch(true)
		held := run.r.pauseLegion()
		run.cutNextStop(reachProofCutBeforeCommit)
		if err := run.pauseStop(held.ID); !errors.Is(err, errReachProofWriteCut) {
			t.Fatalf("the pause stop cut before its write = %v", err)
		}
		if c := run.stored(); c.State == supervise.StateSuspended || c.Locator != nil ||
			c.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled {
			t.Fatalf("the ended settlement did not commit its canceled continuation alone: %+v", c)
		}
		if pending := run.halt(); len(pending) != 0 {
			t.Fatalf("post-halt rollback read = %+v, want no queued continuation", pending)
		}
		run.launchUnfinished(run.rebuild())
		if err := run.pauseStop(held.ID); err != nil {
			t.Fatalf("the boot's pause stop: %v", err)
		}
		run.wantSends(2)
		run.wantPauseStopped(held)
	})
	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleArchitect)
		run.launch()
		session := run.machine.Claim().Session
		run.cutRelaunch(false)
		held := run.r.pauseLegion()
		if err := run.pauseStop(held.ID); err != nil {
			t.Fatalf("the idle claim's pause stop: %v", err)
		}
		run.wantSends(2)
		run.wantPauseStopped(held)
		run.resumeProject()
		run.wantRelaunchedOnItsSession(session)
	})
	for _, independent := range []bool{false, true} {
		t.Run(fmt.Sprintf("halt between the held close and the observed end/independent=%t", independent), func(t *testing.T) {
			t.Parallel()
			run := newReachProofRun(t, claim.RoleImplementer)
			run.launch()
			run.cutRelaunch(true)
			run.rt.ScriptContinueRelaunchStop(reachProofStillRunning)
			if err := run.closeTree(); !errors.Is(err, supervise.ErrRelaunchPending) {
				t.Fatalf("the close whose stop is in grace = %v, want the attempt pending", err)
			}
			run.rebuild()
			c := run.stored()
			if _, retiring := c.RelaunchAttempt.Held.Retirement(); !retiring || c.State == supervise.StateRetired ||
				c.RelaunchAttempt.Phase != supervise.RelaunchDispatching || run.launches() != 0 {
				t.Fatalf("the boot did not keep the held close in the attempt row: %+v", c)
			}
			if independent {
				run.rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind: runtime.RelaunchStopEnded, Observation: runtime.Observation{
					Kind: runtime.Gone, OutOfMemory: true, EndSource: runtime.ProcessEndTerminatedContainer}})
			}
			if err := run.closeTree(); err != nil {
				t.Fatalf("the close asked again: %v", err)
			}
			run.wantSends(3)
			run.wantRetired(independent)
		})
	}
	t.Run("held suspension halt", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		run.cutRelaunch(true)
		run.rt.ScriptContinueRelaunchStop(reachProofStillRunning)
		if err := run.machine.Handle(run.r.ctx, supervise.RequestSuspend{Claim: run.token, By: supervise.SuspendedByOperator,
			Reason: "the operator drains the daemon"}); !errors.Is(err, supervise.ErrSuspendHeld) {
			t.Fatalf("the operator's suspend over the dispatched stop = %v", err)
		}
		run.rebuild()
		if err := run.machine.ReconcileRelaunch(run.r.ctx); err != nil {
			t.Fatalf("the boot's sweep with the restored hold: %v", err)
		}
		run.wantSends(3)
		got := run.stored()
		if got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByOperator || got.Locator != nil ||
			got.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled || !got.LastRelaunch.Equal(got.RelaunchAttempt.AppliedAt) ||
			got.Budgets != run.before || run.launches() != 0 {
			t.Fatalf("the restored operator hold did not end the claim suspended: %+v", got)
		}
	})
	t.Run("operator suspension over a held pause and a restart", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		run.cutRelaunch(false)
		held := run.r.pauseLegion()
		run.rt.ScriptContinueRelaunchStop(reachProofStillRunning, reachProofStillRunning)
		if err := run.pauseStop(held.ID); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the pause stop = %v", err)
		}
		if err := run.machine.Handle(run.r.ctx, supervise.RequestSuspend{Claim: run.token, By: supervise.SuspendedByOperator,
			Reason: "the operator holds the claim"}); !errors.Is(err, supervise.ErrSuspendHeld) {
			t.Fatalf("the operator's suspend over the held pause = %v", err)
		}
		if request, _ := run.stored().RelaunchAttempt.Held.Suspension(); request.By != supervise.SuspendedByOperator || request.Pause != 0 {
			t.Fatalf("the operator's suspension did not replace the held pause in the row: %+v", request)
		}
		run.rebuild()
		run.endPause()
		if err := run.machine.ReconcileRelaunch(run.r.ctx); err != nil {
			t.Fatalf("the sweep after the resume: %v", err)
		}
		run.wantSends(4)
		got := run.stored()
		if got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByOperator ||
			got.RelaunchAttempt.Continuation.State != supervise.ContinuationCanceled || !got.LastRelaunch.Equal(got.RelaunchAttempt.AppliedAt) ||
			got.Budgets != run.before || run.launches() != 0 {
			t.Fatalf("the restart restored the pause's hold rather than the operator's: %+v", got)
		}
	})
	t.Run("close over a held pause that then ends", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		run.cutRelaunch(false)
		held := run.r.pauseLegion()
		run.rt.ScriptContinueRelaunchStop(reachProofStillRunning, reachProofStillRunning)
		if err := run.pauseStop(held.ID); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the pause stop = %v", err)
		}
		if err := run.closeTree(); !errors.Is(err, supervise.ErrRelaunchPending) {
			t.Fatalf("the close over the held pause = %v", err)
		}
		run.endPause()
		if cause, retiring := run.stored().RelaunchAttempt.Held.Retirement(); !retiring || cause == "" {
			t.Fatalf("the pause's end cleared the row's close: %+v", run.stored().RelaunchAttempt)
		}
		if err := run.closeTree(); err != nil {
			t.Fatalf("the close asked again: %v", err)
		}
		run.wantSends(4)
		run.wantRetired(false)
	})
	t.Run("held pause, restart, resume and end", func(t *testing.T) {
		t.Parallel()
		run := newReachProofRun(t, claim.RoleImplementer)
		run.launch()
		session := run.machine.Claim().Session
		run.cutRelaunch(false)
		held := run.r.pauseLegion()
		run.rt.ScriptContinueRelaunchStop(reachProofStillRunning)
		if err := run.pauseStop(held.ID); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the pause stop = %v", err)
		}
		run.rebuild()
		run.endPause()
		if !run.stored().RelaunchAttempt.Held.Empty() {
			t.Fatalf("the resume left the ended pause held in the row: %+v", run.stored().RelaunchAttempt)
		}
		if err := run.machine.ReconcileRelaunch(run.r.ctx); err != nil {
			t.Fatalf("the sweep that sees the original end: %v", err)
		}
		run.wantSends(3)
		got := run.stored()
		resumes := run.rt.CallsOf("Resume")
		if a := got.RelaunchAttempt; run.launches() != 1 || len(resumes) != 1 || resumes[0].Spec.ResumeSession != session ||
			got.Locator == nil || a.ID != run.attempt || a.Continuation.State != supervise.ContinuationStarted ||
			a.Continuation.Incarnation != got.Locator.Incarnation || !got.LastRelaunch.Equal(a.AppliedAt) || got.Budgets != run.before {
			t.Fatalf("the ended stop did not relaunch the claim once on its session: %+v resumes=%+v", got, resumes)
		}
	})
}
