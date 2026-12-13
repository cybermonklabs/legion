package api

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestReachContinuationReservationKeepsStaleBootTokensRecognizable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testStore(t)
	tokens := NewBootTokens(st)
	recording := tokens.Recording(st)
	token, err := claim.NewToken(testProject, "LEGION-6998", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, testProject, "LEGION-6998", treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	c, err := recording.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: "LEGION-6998", Issue: "LEGION-6998", Role: claim.RoleReviewer,
		State: supervise.StateIdle, Generation: 4, Session: "ses-reviewer", SessionFile: "/sessions/reviewer.jsonl",
		BootTokenHash: supervise.HashBootToken("original-process"),
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31998:909998",
			Tmux: &runtime.TmuxLocator{Window: "@98", Pane: "%98"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	plan, err := runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{
		AttemptID: "reach-boot-token", Target: *c.Locator, Role: c.Role, Generation: c.Generation,
		StopGrace: 10 * time.Second, TmuxServer: "test-private-server",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := supervise.NewRelaunchAttempt("reach-boot-token", c, plan, "Envoy cannot reach the session", at)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := recording.BeginRelaunchAttempt(ctx, c, a); err != nil || !w.Confirmed() {
		t.Fatalf("begin = %+v, %v", w, err)
	}
	if w, err := recording.DispatchRelaunchAttempt(ctx, token, a.ID, "first-dispatch", plan); err != nil || !w.Confirmed() {
		t.Fatalf("dispatch = %+v, %v", w, err)
	}
	next := c
	next.Locator, next.State = nil, supervise.StateLaunching
	w, err := recording.SettleRelaunchAttempt(ctx, token, a.ID, supervise.EndedRelaunch{
		Expected: supervise.RelaunchStandingOf(c), Observation: runtime.Observation{Locator: a.Target, Kind: runtime.Gone},
		Next: next, Continue: true, At: at.Add(time.Minute),
	})
	if err != nil || !w.Confirmed() || w.Claim == nil || w.Attempt.Continuation.State != supervise.ContinuationQueued {
		t.Fatalf("end = %+v, %v", w, err)
	}
	c = *w.Claim
	allowance, budgets := c.LastRelaunch, c.Budgets
	for i, boot := range []string{"first-reserved-token", "later-reserved-token"} {
		next = c
		next.Generation++
		next.BootTokenHash = supervise.HashBootToken(boot)
		reservation := supervise.ReservedRelaunch{Expected: supervise.RelaunchStandingOf(c), Next: next,
			Generation: next.Generation, At: at.Add(time.Duration(i+2) * time.Minute)}
		w, err = recording.SettleRelaunchAttempt(ctx, token, a.ID, reservation)
		if err != nil || !w.Confirmed() || w.Claim == nil {
			t.Fatalf("reservation %d = %+v, %v", i, w, err)
		}
		c = *w.Claim
		if c.Generation != uint64(i+5) || !bytes.Equal(c.BootTokenHash, next.BootTokenHash) ||
			!c.LastRelaunch.Equal(allowance) || c.Budgets != budgets || w.Attempt.ID != a.ID ||
			w.Attempt.Continuation.State != supervise.ContinuationReserved {
			t.Fatalf("reservation %d changed the continuation or its accounting: %+v", i, c)
		}
		launch, known, err := tokens.Resolve(ctx, boot)
		if err != nil || !known || launch.Stale || launch.Claim != token || launch.Generation != next.Generation {
			t.Fatalf("current reservation %d resolves = %+v, %t, %v", i, launch, known, err)
		}
	}
	for _, tc := range []struct {
		boot       string
		generation uint64
		stale      bool
		known      bool
	}{
		{"first-reserved-token", 5, true, true},
		{"later-reserved-token", 6, false, true},
		{"never-minted-token", 0, false, false},
	} {
		launch, known, err := tokens.Resolve(ctx, tc.boot)
		if err != nil || known != tc.known || launch.Stale != tc.stale || launch.Generation != tc.generation ||
			known && launch.Claim != token {
			t.Errorf("resolve %q = %+v, %t, %v; want generation=%d stale=%t known=%t", tc.boot, launch, known, err,
				tc.generation, tc.stale, tc.known)
		}
	}
	read, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || read.Locator != nil || read.Generation != 6 ||
		read.RelaunchAttempt == nil || read.RelaunchAttempt.ID != a.ID ||
		read.RelaunchAttempt.Continuation.Generation != 6 || !read.LastRelaunch.Equal(allowance) || read.Budgets != budgets {
		t.Fatalf("durable final reservation = %+v, %t, %v", read, found, err)
	}
}
