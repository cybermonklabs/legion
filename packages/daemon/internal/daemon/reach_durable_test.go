package daemon

import (
	"context"
	"log/slog"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type anyTreeStore struct{ *store.Store }

func (anyTreeStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

type durableReach struct {
	t *testing.T
	st *store.Store
	logged *testlog.Buffer
	mu sync.Mutex
	now time.Time
	seen map[string]time.Time
	gate chan struct{}
	listing chan struct{}
}

type durableClock struct{ d *durableReach }
func (c durableClock) Now() time.Time { return c.d.clock() }
func (durableClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stopped{} }
func (durableClock) At(time.Time, func()) supervise.Cancel { return stopped{} }
func (durableClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func newDurableReach(t *testing.T) *durableReach {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil { t.Fatal(err) }
	t.Cleanup(st.Close)
	return &durableReach{t:t, st:st, logged:&testlog.Buffer{}, now:reachBoot, seen:map[string]time.Time{}}
}
func (d *durableReach) clock() time.Time { d.mu.Lock(); defer d.mu.Unlock(); return d.now }
func (d *durableReach) at(after time.Duration) { d.mu.Lock(); defer d.mu.Unlock(); d.now = reachBoot.Add(after) }
func (d *durableReach) list(ctx context.Context) ([]notify.ListedSession, error) {
	d.mu.Lock(); gate, listing := d.gate, d.listing; d.mu.Unlock()
	if gate != nil { close(listing); select { case <-gate: case <-ctx.Done(): return nil, ctx.Err() } }
	d.mu.Lock(); defer d.mu.Unlock()
	sessions := []notify.ListedSession{{Session:"non-legion-canary", State:notify.StateLive, LastSeen:d.now}}
	for session, at := range d.seen { sessions = append(sessions, notify.ListedSession{Session:session, State:notify.StateUnresponsive, LastSeen:at}) }
	return sessions, nil
}

func (d *durableReach) seed(c supervise.Claim) supervise.Claim {
	d.t.Helper(); ctx := context.Background()
	if err := d.st.PutClaim(ctx, c); err != nil { d.t.Fatal(err) }
	if known, err := d.st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At:reachBoot.Add(-50*time.Minute)}, reachBoot.Add(-50*time.Minute)); err != nil || !known { d.t.Fatalf("activity %t %v", known, err) }
	return c
}
func (d *durableReach) worker() supervise.Claim {
	token := mustClaimToken(d.t, "LEGION-208", claim.RoleImplementer)
	return d.seed(supervise.Claim{Token:token, Project:"legion", Tree:"LEGION-208", Issue:"LEGION-208", Role:claim.RoleImplementer, Generation:3,
		State:supervise.StateIdle, Session:"ses-implementer", SessionFile:d.t.TempDir()+"/session.jsonl", LastReady:reachBoot.Add(-time.Hour),
		Locator:pluginTestLocator(token), LastRelaunch:reachBoot.Add(-7*time.Hour), LastRelaunchGeneration:2, PluginContract:24})
}
func (d *durableReach) controller() supervise.Claim {
	token := claim.ControllerToken("legion")
	return d.seed(supervise.Claim{Token:token, Project:"legion", Role:claim.RoleController, Generation:3, State:supervise.StateIdle,
		Session:"ses-controller", SessionFile:d.t.TempDir()+"/session.jsonl", LastReady:reachBoot.Add(-time.Hour), PluginContract:24,
		Locator:&runtime.Locator{Runtime:runtime.RuntimeSandbox, Claim:token, Incarnation:"pod-c:3", Sandbox:&runtime.SandboxLocator{Namespace:"legion", Name:"legion-controller", PodUID:"pod-c", Container:"roles", Generation:3}}})
}

func (d *durableReach) daemon() (*supervision, *fake.Runtime) {
	d.t.Helper(); ctx := context.Background()
	sup, rt := newPluginSupervisor(d.t, api.DaemonAPIVersion(), true)
	sup.store = d.st
	sup.deps.Store, sup.deps.Clock, sup.deps.ClaimActivity, sup.deps.TurnActivityHeartbeatContract = anyTreeStore{d.st}, durableClock{d}, d.st.ClaimActivity, 24
	claims, err := d.st.EveryClaimOfProject(ctx, "legion")
	if err != nil { d.t.Fatal(err) }
	if _, err := sup.restore(ctx, claims); err != nil { d.t.Fatal(err) }
	return &supervision{log:quietLogger(), supervisor:sup}, rt
}
func (d *durableReach) keeper(s *supervision, controller bool) *reachKeeper {
	d.t.Helper()
	log := slog.New(slog.NewJSONHandler(d.logged, nil))
	k, err := newReachKeeper(reachKeeperOptions{log:log, project:"legion", boot:reachBoot, daemonController:controller, heartbeatContract:24,
		now:d.clock, list:d.list, put:d.st.PutClaimReach, operatorHolds:s.operatorHolds, alerts:fleetalert.New(log, "legion"),
		relaunch:s.relaunchByDaemon, step:d.st.ClaimStep, view:s.relaunchView, reconcile:s.reconcileRelaunch})
	if err != nil { d.t.Fatal(err) }
	return k
}
func (d *durableReach) stored() []supervise.Claim {
	d.t.Helper(); claims, err := d.st.EveryClaimOfProject(context.Background(), "legion"); if err != nil { d.t.Fatal(err) }; return claims
}
func (d *durableReach) claim(token claim.Token) supervise.Claim {
	d.t.Helper(); c, ok, err := d.st.ReadClaim(context.Background(), token); if err != nil || !ok { d.t.Fatalf("read %s: %t %v", token, ok, err) }; return c
}
func (d *durableReach) sweep(k *reachKeeper, at time.Duration) { d.t.Helper(); d.at(at); k.sweep(context.Background(), d.stored()); k.wait() }
func (d *durableReach) attempt(token claim.Token) supervise.RelaunchAttempt {
	d.t.Helper(); a, ok, err := d.st.ReadRelaunchAttempt(context.Background(), token); if err != nil || !ok { d.t.Fatalf("attempt %t %v", ok, err) }; return a
}

func TestARelaunchWhoseStopFailsSpendsNoAllowanceAcrossARestart(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker()
	s, rt := d.daemon(); k := d.keeper(s, false)
	rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind:runtime.RelaunchStopNotSent, NoSend:errors.New("the stop command was never begun")})
	d.sweep(k, 21*time.Minute)
	refused := d.attempt(c.Token); got := d.claim(c.Token)
	if refused.Phase != supervise.RelaunchRefusedPhase || !got.LastRelaunch.Equal(c.LastRelaunch) || got.LastRelaunchGeneration != c.LastRelaunchGeneration {
		t.Fatalf("refusal spent allowance: attempt %s, pair %s/%d", refused.Phase, got.LastRelaunch, got.LastRelaunchGeneration)
	}
	s2, rt2 := d.daemon(); k2 := d.keeper(s2, false)
	d.sweep(k2, 22*time.Minute)
	if calls := rt2.CallsOf("PrepareRelaunchStop"); len(calls) != 1 { t.Fatalf("next-minute attempts %d", len(calls)) }
	testwait.Eventually(t, "the later relaunch commits its allowance", func() bool {
		a, ok, err := d.st.ReadRelaunchAttempt(context.Background(), c.Token)
		return err == nil && ok && a.ID != refused.ID && a.Phase == supervise.RelaunchEndedPhase && d.claim(c.Token).LastRelaunch.After(c.LastRelaunch)
	})
	if deaths := d.claim(c.Token).Budgets.Deaths; deaths != c.Budgets.Deaths { t.Fatalf("relaunch charged deaths %d", deaths) }
}

func TestALatePutBackNeverMovesANewerRelaunchBack(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker()
	newer := c; newer.LastRelaunch, newer.LastRelaunchGeneration = reachBoot.Add(time.Hour), 5
	if err := d.st.PutClaim(context.Background(), newer); err != nil { t.Fatal(err) }
	if err := d.st.PutClaim(context.Background(), c); err != nil { t.Fatal(err) }
	if got := d.claim(c.Token); !got.LastRelaunch.Equal(newer.LastRelaunch) || got.LastRelaunchGeneration != 5 { t.Fatalf("late write moved pair to %s/%d", got.LastRelaunch, got.LastRelaunchGeneration) }
}

func TestAStaleSweepSnapshotCannotSpendARefusedRelaunch(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		t.Run(map[bool]string{true:"refused", false:"unresolved"}[refused], func(t *testing.T) {
			d := newDurableReach(t); c := d.worker(); s, rt := d.daemon(); k := d.keeper(s, false)
			entered, release := make(chan struct{}), make(chan struct{}); var once sync.Once
			rt.OnContinueRelaunchStop = func(context.Context, runtime.RelaunchStopPlan, bool) error { once.Do(func(){ close(entered); <-release }); return nil }
			if refused { rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind:runtime.RelaunchStopNotSent, NoSend:errors.New("never begun")}) } else { rt.ScriptContinueRelaunchStop(fake.ContinueResult{}, fake.ContinueResult{}) }
			m, _ := s.supervisor.Machine(c.Token); done := make(chan error, 1)
			go func(){ done <- m.Handle(context.Background(), supervise.RequestRelaunch{Claim:c.Token, Cause:relaunchedByDaemon, At:reachBoot.Add(21*time.Minute)}) }()
			testwait.Receive(t, "the relaunch dispatches", entered)
			snapshot := d.stored(); first := d.attempt(c.Token)
			d.mu.Lock(); d.gate, d.listing = make(chan struct{}), make(chan struct{}); gate, listing := d.gate, d.listing; d.mu.Unlock()
			d.at(21*time.Minute); swept := make(chan struct{})
			go func(){ k.sweep(context.Background(), snapshot); close(swept) }()
			testwait.Receive(t, "the stale list read starts", listing)
			close(release); <-done; close(gate); testwait.Receive(t, "the stale sweep ends", swept); k.wait()
			after := d.attempt(c.Token); got := d.claim(c.Token)
			if after.ID != first.ID || len(rt.CallsOf("PrepareRelaunchStop")) != 1 || !got.LastRelaunch.Equal(c.LastRelaunch) || strings.Contains(d.logged.String(), fleetalert.ClaimUnreachable.Word) {
				t.Fatalf("stale snapshot recreated or spent attempt: %+v, pair %s, log %s", after, got.LastRelaunch, d.logged.String())
			}
			if refused != (after.Phase == supervise.RelaunchRefusedPhase) || !refused && !after.Pending() { t.Fatalf("attempt phase %s", after.Phase) }
		})
	}
}

func TestPendingRelaunchResumesOnLateReconnectWithoutAnotherBoot(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker(); s, rt := d.daemon(); k := d.keeper(s, false)
	rt.ScriptContinueRelaunchStop(fake.ContinueResult{Err:runtime.ErrLauncherNotConnected})
	d.sweep(k, 21*time.Minute); first := d.attempt(c.Token)
	if !first.Pending() || strings.Count(d.logged.String(), fleetalert.ClaimRelaunchRefused.Word) != 1 { t.Fatalf("disconnected stop %+v log %s", first, d.logged.String()) }
	d.sweep(k, 22*time.Minute)
	testwait.Eventually(t, "the same attempt ends after reconnect", func() bool { a := d.attempt(c.Token); return a.ID == first.ID && a.Phase == supervise.RelaunchEndedPhase })
	if len(rt.CallsOf("PrepareRelaunchStop")) != 1 { t.Fatal("late reconnect began another attempt") }
}

func TestRecoveredRelaunchCountsOnceAcrossRepeatedRestarts(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker(); s, rt := d.daemon(); k := d.keeper(s, false)
	rt.ScriptContinueRelaunchStop(fake.ContinueResult{})
	d.sweep(k, 21*time.Minute); first := d.attempt(c.Token)
	for i, result := range []*fake.ContinueResult{{}, nil} {
		s, rt := d.daemon(); k := d.keeper(s, false)
		if result != nil { rt.ScriptContinueRelaunchStop(*result) }
		d.sweep(k, time.Duration(22+i)*time.Minute)
		if len(rt.CallsOf("PrepareRelaunchStop")) != 0 { t.Fatalf("restart %d began a new attempt", i+1) }
	}
	testwait.Eventually(t, "the original attempt ends", func() bool { a := d.attempt(c.Token); return a.ID == first.ID && a.Phase == supervise.RelaunchEndedPhase })
	once := d.claim(c.Token)
	s, rt = d.daemon(); k = d.keeper(s, false); d.sweep(k, 30*time.Minute)
	if got := d.claim(c.Token); !got.LastRelaunch.Equal(once.LastRelaunch) || got.LastRelaunchGeneration != once.LastRelaunchGeneration || len(rt.CallsOf("PrepareRelaunchStop")) != 0 { t.Fatal("repeated recovery counted the relaunch again") }
}

func TestControllerReplacementCompletesTheOriginalReachAttempt(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.controller(); s, rt := d.daemon(); k := d.keeper(s, true)
	rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind:runtime.RelaunchStopNeedsPodSuspension}, fake.ContinueResult{Kind:runtime.RelaunchStopEnded})
	d.sweep(k, 21*time.Minute)
	continues := rt.CallsOf("ContinueRelaunchStop")
	a := d.attempt(c.Token)
	if len(rt.CallsOf("PrepareRelaunchStop")) != 1 || len(continues) != 2 || continues[1].DispatchSequence <= continues[0].DispatchSequence || a.Phase != supervise.RelaunchEndedPhase || !a.Plan.Data().PodSuspension {
		t.Fatalf("controller replacement attempt %+v continues %+v", a, continues)
	}
}

func TestPendingRelaunchDoesNotEscapeThroughBootOrRefusalRebuild(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker(); s, rt := d.daemon(); k := d.keeper(s, false)
	rt.ScriptContinueRelaunchStop(fake.ContinueResult{})
	d.sweep(k, 21*time.Minute); pending := d.attempt(c.Token)
	_, rebooted := d.daemon()
	if calls := append(rebooted.CallsOf("Spawn"), rebooted.CallsOf("Resume")...); len(calls) != 0 { t.Fatalf("boot launched around pending attempt: %+v", calls) }
	escaped := d.claim(c.Token); escaped.Generation++; escaped.Locator = nil; escaped.State = supervise.StateLaunching
	var refused *supervise.RowRefusedError
	if err := d.st.PutClaim(context.Background(), escaped); !errors.As(err, &refused) || refused.Rule != supervise.RuleRelaunchFence { t.Fatalf("ordinary launch write escaped: %v", err) }
	if a := d.attempt(c.Token); a.ID != pending.ID || !a.Pending() { t.Fatalf("refusal rebuilt attempt %+v", a) }
}

func TestARelaunchIsRefusedForSixHoursAcrossARefusedReachWriteAndARestart(t *testing.T) {
	t.Parallel()
	d := newDurableReach(t); c := d.worker(); s, _ := d.daemon(); k := d.keeper(s, false)
	d.sweep(k, 21*time.Minute)
	testwait.Eventually(t, "the first relaunch commits", func() bool { return d.claim(c.Token).LastRelaunch.After(c.LastRelaunch) })
	if _, err := d.st.Pool().Exec(context.Background(), `create function refuse_reach_write() returns trigger language plpgsql as $$ begin raise exception 'reach write refused'; end $$;
		create trigger refuse_reach_write before update of reach on claims for each row execute function refuse_reach_write()`); err != nil { t.Fatal(err) }
	s2, rt2 := d.daemon(); k2 := d.keeper(s2, false)
	d.mu.Lock(); d.seen[c.Session] = reachBoot.Add(30*time.Minute); d.mu.Unlock()
	d.sweep(k2, 30*time.Minute); d.sweep(k2, 51*time.Minute)
	if len(rt2.CallsOf("PrepareRelaunchStop")) != 0 || strings.Count(d.logged.String(), fleetalert.ClaimUnreachable.Word) != 1 { t.Fatalf("second relaunch inside six hours: %s", d.logged.String()) }
}
