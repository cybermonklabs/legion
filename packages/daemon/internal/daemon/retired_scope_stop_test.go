package daemon

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
