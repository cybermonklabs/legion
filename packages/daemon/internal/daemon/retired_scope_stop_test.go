package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type exactScopePeer struct {
	runtime.Runtime
	locator *runtime.Locator
}

func (r exactScopePeer) VerifyTaskScopePeer(_ context.Context, loc runtime.Locator, pid int) error {
	if !reflect.DeepEqual(&loc, r.locator) || pid != 4242 {
		return errors.New("a different worker sent the scope receipt")
	}
	return nil
}

func TestPlainTmuxScopeReceiptRequiresTheExactPeer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	loc := pluginTestLocator(token)
	r.sup.deps.Runtime = exactScopePeer{r.rt, loc}
	c := supervise.Claim{Token: token, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1, Locator: loc}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, suspect := range []struct {
		generation uint64
		pid        int
	}{{1, 4243}, {2, 4242}} {
		if err := r.sup.recordTaskScopeEnd(ctx, token, suspect.generation, suspect.pid); err == nil {
			t.Fatalf("scope receipt from generation %d PID %d was accepted", suspect.generation, suspect.pid)
		}
	}
	open, found, err := st.ReadExecutionScope(ctx, token, 1)
	if err != nil || !found || !open.EndedAt.IsZero() {
		t.Fatalf("scope after unauthorized receipts = %+v, found %t, %v", open, found, err)
	}
	if err := r.sup.recordTaskScopeEnd(ctx, token, 1, 4242); err != nil {
		t.Fatalf("receipt from the ordinary worker's exact peer: %v", err)
	}
	closed, found, err := st.ReadExecutionScope(ctx, token, 1)
	if err != nil || !found || closed.EndKind != runtime.ScopeLocalEnded || !reflect.DeepEqual(closed.Locator, loc) {
		t.Fatalf("scope after the exact receipt = %+v, found %t, %v", closed, found, err)
	}
}

func TestUnprovedTmuxStopKeepsTheStartWaitingWithAReason(t *testing.T) {
	t.Parallel()
	for name, cause := range map[string]error{
		"timeout": context.DeadlineExceeded, "crashed": errors.New("the launcher disappeared without a receipt"),
		"pane user": errors.New("the pane user is no longer allowed"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newProjectReleaseCustodyFixture(t, false, false)
			loc := pluginTestLocator(f.launch.Claim)
			loc.Tmux.Generation = 1
			rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
			f.rig.sup.deps.Runtime, f.rig.sup.deps.Clock = rt, &heldClock{at: fleetStart}
			rt.ScriptSpawn(fake.SpawnResult{Locator: *loc})
			c, _ := f.process(supervise.StateReady, true)
			m, found := f.rig.sup.Machine(c.Token)
			if !found {
				t.Fatal("the ready claim is not supervised")
			}
			refused := &fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.StopWorker, Class: fault.Transient,
				Code: "ScopeEndUnconfirmed", Err: errors.Join(errors.New(loc.Label()), cause)}
			rt.FailStop(refused)
			if err := m.Handle(ctx, supervise.RequestEnd{Claim: c.Token, Tree: c.Tree, CutsTurn: true}); !errors.Is(err, refused) {
				t.Fatalf("exact Stop returned %v, want %v", err, refused)
			}
			scope, found, err := f.store.ReadExecutionScope(ctx, c.Token, c.Generation)
			if err != nil || !found || scope.StopRequestedAt.IsZero() || !scope.EndedAt.IsZero() || !reflect.DeepEqual(loc, scope.Locator) {
				t.Fatalf("scope after the unproved Stop = %+v, found %t, %v", scope, found, err)
			}
			stored, found, err := f.store.ReadClaim(ctx, c.Token)
			if err != nil || !found || stored.InfrastructureFailure == nil || stored.InfrastructureFailure.Code != refused.Code ||
				!strings.Contains(stored.InfrastructureFailure.Detail, cause.Error()) ||
				stored.InfrastructureFailure.PendingStop == nil || stored.InfrastructureFailure.PendingStop.Generation != c.Generation ||
				stored.Budgets != c.Budgets {
				t.Fatalf("the unproved Stop reason is missing or charged the worker: %+v, found %t, %v", stored.InfrastructureFailure, found, err)
			}
			view := api.ClaimViewOf(stored).InfrastructureFailure
			if view == nil || !strings.Contains(view.Detail, cause.Error()) {
				t.Fatalf("claim view did not show the reason the Stop is pending: %+v", view)
			}
			if err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); !errors.Is(err, supervise.ErrLaunchWaits) {
				t.Fatalf("start before the scope ended = %v, want a wait", err)
			}
			if starts := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); starts != 1 {
				t.Fatalf("%d processes started before the receipt, want only the original", starts)
			}
		})
	}
}

func TestBootAdmitsOnlyTheRetiredTmuxGenerationThatOwesAStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	r.sup.deps.Clock = &heldClock{}
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	const bootToken = "retired-launcher-boot-token"
	c := putOverClaim(t, st, st.Pool(), supervise.Claim{Token: token, Project: "legion", Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, Generation: 2, BootTokenHash: supervise.HashBootToken(bootToken)})
	loc := pluginTestLocator(token)
	loc.Tmux.Generation = c.Generation
	scope := runtime.ExecutionScope{Claim: token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: loc}
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		t.Fatal(err)
	}
	s := &supervision{supervisor: r.sup, runtime: r.rt, log: quietLogger()}
	if !s.reconcileBootOrphans(ctx) {
		t.Fatal("boot did not reconcile the restart inventory")
	}
	close(r.sup.restored)
	if _, offered := r.sup.Machine(token); offered || r.sup.count() != 0 || r.sup.post(token, supervise.RequestSpawn{Claim: token}) {
		t.Fatal("boot offered the retired claim for work")
	}
	wrong := c
	wrong.Generation--
	resolveWrong := r.sup.workerHelloResolver(api.NewBootTokens(fixedClaimStore{claim: wrong, found: true}), time.Second, true)
	if _, _, _, known, err := resolveWrong(bootToken); err != nil || known {
		t.Fatalf("a generation with no Stop debt resolved: known=%t, %v", known, err)
	}
	tokens := api.NewBootTokens(st)
	resolveWorker := r.sup.helloResolver(tokens, time.Second)
	if _, _, _, known, err := resolveWorker(bootToken); err != nil || known {
		t.Fatalf("retired launcher's token admitted ordinary work: known=%t, %v", known, err)
	}
	r.sup.mu.RLock()
	retryMember := r.sup.retiredStops[token]
	r.sup.mu.RUnlock()
	if retryMember == nil {
		t.Fatal("the exact Stop retry was not restored")
	}
	r.sup.members.Store(token, retryMember)
	_, _, _, knownForWork, regularErr := resolveWorker(bootToken)
	r.sup.members.Delete(token)
	if regularErr != nil || knownForWork {
		t.Fatalf("an over claim that still had a machine admitted ordinary work: known=%t, %v", knownForWork, regularErr)
	}
	resolve := r.sup.workerHelloResolver(tokens, time.Second, true)
	got, generation, stale, known, err := resolve(bootToken)
	if err != nil || !known || stale || got != token || generation != c.Generation {
		t.Fatalf("retired launcher's hello = %s generation %d, known=%t stale=%t, %v", got, generation, known, stale, err)
	}
	if err := st.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{Claim: token, Generation: c.Generation,
		Locator: loc, Kind: runtime.ScopeLocalEnded, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, known, err := resolve(bootToken); err != nil || known {
		t.Fatalf("the retired launcher still resolved after its proof: known=%t, %v", known, err)
	}
}

func TestAReplacedTmuxBootTokenResolvesOnlyItsOwedStopAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newProjectReleaseCustodyFixture(t, false, false)
	loc := pluginTestLocator(f.launch.Claim)
	loc.Tmux.Generation = 1
	rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
	f.rig.sup.deps.Runtime, f.rig.sup.deps.Clock = rt, &heldClock{at: fleetStart}
	rt.ScriptSpawn(fake.SpawnResult{Locator: *loc})
	c, _ := f.process(supervise.StateIdle, true)
	m, found := f.rig.sup.Machine(c.Token)
	if !found {
		t.Fatal("the original claim is not supervised")
	}
	rt.FailStop(&fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.StopWorker, Class: fault.Transient,
		Code: "ScopeEndUnconfirmed", Err: errors.New("the original launcher has not replied")})
	_ = m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.StaleAddress}})
	next, found, err := f.store.ReadClaim(ctx, c.Token)
	if err != nil || !found || next.Generation != c.Generation+1 ||
		reflect.DeepEqual(next.BootTokenHash, c.BootTokenHash) || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("launch did not rotate the token and refuse the previous Stop: generation=%d, found=%t, stops=%d, %v",
			next.Generation, found, len(rt.CallsOf("Stop")), err)
	}
	f.rig.sup.stop()
	putOverClaim(t, f.store, f.store.Pool(), next)
	restarted := newIssueRig(t)
	onTheClaimsStore(restarted.sup, f.store, false)
	restarted.sup.deps.Runtime = exactScopePeer{restarted.rt, loc}
	restarted.sup.deps.Clock = &heldClock{at: fleetStart.Add(time.Minute)}
	boot := &supervision{supervisor: restarted.sup, runtime: restarted.sup.deps.Runtime, log: quietLogger()}
	if !boot.reconcileBootOrphans(ctx) {
		t.Fatal("restart did not reconcile the old Stop")
	}
	close(restarted.sup.restored)
	tokens := api.NewBootTokens(f.store)
	const oldBootToken = "project-release-worker-boot"
	if _, _, _, known, err := restarted.sup.helloResolver(tokens, time.Second)(oldBootToken); err != nil || known {
		t.Fatalf("the old token admitted ordinary work: known=%t, %v", known, err)
	}
	resolveStop := restarted.sup.workerHelloResolver(tokens, time.Second, true)
	token, generation, stale, known, err := resolveStop(oldBootToken)
	if err != nil || !known || stale || token != c.Token || generation != c.Generation {
		t.Fatalf("the old token resolved to %s generation %d, known=%t stale=%t, %v", token, generation, known, stale, err)
	}
	if err := restarted.sup.recordTaskScopeEnd(ctx, token, generation, 4242); err != nil {
		t.Fatal(err)
	}
	closed, found, err := f.store.ReadExecutionScope(ctx, token, generation)
	if err != nil || !found || closed.EndKind != runtime.ScopeLocalEnded {
		t.Fatalf("the old scope did not accept its authenticated receipt: %+v, found=%t, %v", closed, found, err)
	}
	if _, _, _, known, err := resolveStop(oldBootToken); err != nil || known {
		t.Fatalf("the old token resolved after its Stop was proved: known=%t, %v", known, err)
	}
}

func bootRetiredScope(t *testing.T, located, stopping bool, refusal string) (*supervision, *heldClock, *scopeReceiptRuntime, runtime.ExecutionScope) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	c := putOverClaim(t, st, st.Pool(), supervise.Claim{Token: token, Project: "legion", Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, Generation: 2, LastStartRow: 51})
	scope := runtime.ExecutionScope{Claim: token, Generation: 1, Project: c.Project, Issue: c.Issue, Tree: c.Tree}
	if located {
		scope.Locator = podUpdateLocator(token, c.Issue, podUpdatePod)
	}
	if stopping {
		if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
			t.Fatal(err)
		}
	} else if err := st.OpenExecutionScope(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if refusal != "" {
		class := fault.Transient
		if refusal == "Forbidden" {
			class = fault.Permanent
		}
		failure := map[string]any{"id": "before-retirement", "stage": fault.StopWorker, "class": class.String(), "code": refusal,
			"boundary": fault.WorkerRuntimeBoundary, "cause": supervise.CauseStopRefused, "at": time.Now().UTC().Add(-time.Hour),
			"pendingStop": map[string]any{"locator": scope.Locator, "generation": scope.Generation}}
		if _, err := st.Pool().Exec(ctx, `update claims set infrastructure_failure = $2::jsonb where token = $1`, token, failure); err != nil {
			t.Fatal(err)
		}
	}
	r := newIssueRig(t)
	onTheClaimsStore(r.sup, st, false)
	clock, rt := &heldClock{}, &scopeReceiptRuntime{Runtime: r.rt}
	r.sup.deps.Clock, r.sup.deps.Runtime = clock, rt
	s := &supervision{supervisor: r.sup, runtime: rt, log: quietLogger()}
	live, err := r.sup.LiveClaims(ctx)
	if err != nil || len(live) != 0 {
		t.Fatalf("live claims before restore = %+v, %v", live, err)
	}
	if unfinished, err := r.sup.restore(ctx, live); err != nil || len(unfinished) != 0 {
		t.Fatalf("boot launches = %v, %v", unfinished, err)
	}
	if !s.reconcileBootOrphans(ctx) {
		t.Fatal("boot did not reconcile the runtime inventory")
	}
	calls := rt.CallsOf("ReconcileOrphans")
	if len(calls) != 1 || len(calls[0].Known) != 1 || !calls[0].Known[0].UnresolvedScope || calls[0].Known[0].Claim != token ||
		calls[0].Known[0].Generation != scope.Generation || !reflect.DeepEqual(calls[0].Known[0].Locator, scope.Locator) {
		t.Fatalf("boot did not protect the unresolved generation: %+v", calls)
	}
	if _, offered := r.sup.Machine(token); offered || r.sup.count() != 0 || r.sup.post(token, supervise.RequestSpawn{Claim: token}) {
		t.Fatal("boot offered the retired claim for work")
	}
	t.Cleanup(func() {
		if len(rt.CallsOf("Spawn"))+len(rt.CallsOf("Resume"))+len(rt.CallsOf("Release")) != 0 {
			t.Errorf("recovery started or released a worker: %+v", rt.Calls())
		}
	})
	return s, clock, rt, scope
}

func TestBootRetriesOnlyTheRetiredClaimsExactStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failure string
		acquire       bool
	}{
		{"persisted_transient", "ScopeEndUnconfirmed", false},
		{"ordinary_acquisition", "ScopeEndUnconfirmed", true},
		{"scope_only", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, clock, rt, scope := bootRetiredScope(t, true, true, tc.failure)
			if n := clock.liveOfKind(supervise.TimerInfrastructureStop); n != 1 {
				t.Fatalf("boot armed %d stop retries for the retired generation, want one", n)
			}
			rt.receipt.Store(podUpdateLocator(scope.Claim, scope.Issue, podUpdateReplacementPod))
			if err := s.reconcileScopeInventory(ctx, nil, time.Minute); err != nil {
				t.Fatal(err)
			}
			if tc.acquire {
				before := s.supervisor.retiredStops[scope.Claim].machine
				m, release, found, err := s.supervisor.MachineOf(ctx, scope.Claim)
				if err != nil || !found || m != before {
					t.Fatalf("ordinary lookup replaced the retry machine: got %p, want %p, found %t, %v", m, before, found, err)
				}
				release()
				if _, offered := s.supervisor.Machine(scope.Claim); offered || s.supervisor.count() != 0 {
					t.Fatal("a released lookup left the retired claim available for work")
				}
			}
			for attempt := 1; attempt <= 2; attempt++ {
				if n := clock.fireKind(supervise.TimerInfrastructureStop); n != 1 {
					t.Fatalf("attempt %d fired %d stop timers, want one", attempt, n)
				}
				calls := rt.CallsOf("Stop")
				if len(calls) != attempt || !reflect.DeepEqual(calls[attempt-1].Locator, *scope.Locator) {
					t.Fatalf("attempt %d did not stop the original locator exactly once: %+v", attempt, calls)
				}
				pending, err := s.supervisor.store.UnresolvedClaimScopes(ctx, scope.Claim)
				if err != nil || len(pending) != 1 || pending[0].Generation != scope.Generation || pending[0].StopRequestedAt.IsZero() {
					t.Fatalf("a different pod's receipt lost the stop: %+v, %v", pending, err)
				}
			}
			rt.receipt.Store(scope.Locator)
			if n := clock.fireKind(supervise.TimerInfrastructureStop); n != 1 || len(rt.CallsOf("Stop")) != 2 {
				t.Fatalf("receipt should settle one retry without another stop, timers %d, calls %+v", n, rt.CallsOf("Stop"))
			}
			ended, found, err := s.supervisor.store.ReadExecutionScope(ctx, scope.Claim, scope.Generation)
			if err != nil || !found || ended.EndKind != runtime.ScopeEnded || ended.EndedAt.IsZero() || !reflect.DeepEqual(ended.Locator, scope.Locator) {
				t.Fatalf("original scope after its receipt = %+v, found %t, %v", ended, found, err)
			}
			c, found, err := s.supervisor.store.ReadClaim(ctx, scope.Claim)
			if err != nil || !found || !supervise.ClaimOver(&c) || c.Generation != 2 || c.LastStartRow != 51 || c.ExecutionStopOwed || c.UnresolvedExecutionScopes || c.Budgets != (supervise.Budgets{}) {
				t.Fatalf("retired claim after proof = %+v, found %t, %v", c, found, err)
			}
			if clock.liveOfKind(supervise.TimerInfrastructureStop) != 0 || s.supervisor.count() != 0 || len(s.supervisor.retiredStops) != 0 {
				t.Fatal("the resolved retired claim retained a retry or a supervised machine")
			}
		})
	}
}

func TestBootProtectsRetiredScopesWithoutAStopRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failure     string
		located, stopping bool
	}{
		{"permanent", "Forbidden", true, true},
		{"locatorless", "", false, true},
		{"no_stop_requested", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, clock, rt, scope := bootRetiredScope(t, tc.located, tc.stopping, tc.failure)
			if n := clock.fireKind(supervise.TimerInfrastructureStop); n != 0 || len(rt.CallsOf("Stop")) != 0 {
				t.Fatalf("unexpected retries %d, stops %+v", n, rt.CallsOf("Stop"))
			}
			pending, err := s.supervisor.store.UnresolvedClaimScopes(t.Context(), scope.Claim)
			if err != nil || len(pending) != 1 || !reflect.DeepEqual(pending[0].Locator, scope.Locator) {
				t.Fatalf("lost protected scope: %+v, %v", pending, err)
			}
			if tc.failure != "" {
				c, found, err := s.supervisor.store.ReadClaim(t.Context(), scope.Claim)
				if err != nil || !found || c.InfrastructureFailure == nil || c.InfrastructureFailure.Code != tc.failure || c.InfrastructureFailure.Class != fault.Permanent.String() {
					t.Fatalf("stored refusal = %+v, found %t, %v", c.InfrastructureFailure, found, err)
				}
			}
		})
	}
}

func TestAReadmittedIssueInheritsItsRetiredStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, clock, rt, scope := bootRetiredScope(t, true, true, "ScopeEndUnconfirmed")
	moveIssueRow(t, s.supervisor.store.Pool(), scope.Issue, "in_progress")
	s.supervisor.takeOverMove(ctx, scope.Issue, false)
	m, ok := s.supervisor.Machine(scope.Claim)
	if !ok || m.Published().Over || s.supervisor.count() != 1 || len(s.supervisor.retiredStops) != 0 {
		t.Fatal("readmission did not transfer the claim to normal supervision")
	}
	if n := clock.fireKind(supervise.TimerInfrastructureStop); n != 1 {
		t.Fatalf("readmission fired %d stop retries, want one", n)
	}
	if calls := rt.CallsOf("Stop"); len(calls) != 1 || !reflect.DeepEqual(calls[0].Locator, *scope.Locator) {
		t.Fatalf("readmission lost the pending stop: %+v", calls)
	}
	rt.receipt.Store(scope.Locator)
	if n := clock.fireKind(supervise.TimerInfrastructureStop); n != 1 {
		t.Fatalf("readmission dropped a newly armed retry, fired %d", n)
	}
	if pending, err := s.supervisor.store.UnresolvedClaimScopes(ctx, scope.Claim); err != nil || len(pending) != 0 {
		t.Fatalf("readmitted claim after the receipt: %+v, %v", pending, err)
	}
}
