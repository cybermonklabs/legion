package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEveryWorkflowClaimKindUsesTheReachRules(t *testing.T) {
	t.Parallel()
	roles := append(slices.Clone(claim.Roles), claim.Role("code-checker"), claim.Role("acceptance"))
	for _, role := range roles {
		t.Run(string(role), func(t *testing.T) {
			r := newReachRig(t, true)
			c := reachClaim(t, "LEGION-208", "LEGION-209", role, "ses_"+string(role))
			r.sweepAt(21*time.Minute, c)
			r.sweepAt(41*time.Minute, r.with(c))
			if !r.reach(c.Token).Unreachable() || c.State != supervise.StateIdle || len(r.relaunched) != 1 || r.lines(fleetalert.ClaimUnreachable.Word) != 1 {
				t.Fatalf("role %s: reach %+v, relaunches %d, log %s", role, r.reach(c.Token), len(r.relaunched), r.logged.String())
			}
			if !keepsItsSession(supervise.ClaimView{Claim: c}) { t.Fatal("live workflow claim cannot hold its delivery") }
		})
	}
	for _, agent := range []claim.Agent{"implementer-2", "builder"} {
		t.Run(string(agent), func(t *testing.T) {
			r := newReachRig(t, false); c := settledWorker(t)
			token, err := claim.AgentToken("legion", c.Issue, agent); if err != nil { t.Fatal(err) }; c.Token = token
			r.sweepAt(21*time.Minute, c)
			if len(r.relaunched) != 1 || r.relaunched[0].Token != token || !keepsItsSession(supervise.ClaimView{Claim: c}) { t.Fatalf("slot %s excluded", agent) }
		})
	}
	for _, role := range append(slices.Clone(claim.PodNames), claim.RoleSubOwner) {
		t.Run("excluded-"+string(role), func(t *testing.T) {
			r := newReachRig(t, true); c := settledWorker(t); c.Role = role
			r.sweepAt(21*time.Minute, c)
			if r.reach(c.Token).Unreachable() || len(r.relaunched) != 0 { t.Fatalf("watched reserved role %s", role) }
		})
	}
	for _, daemon := range []bool{false, true} {
		t.Run(fmt.Sprintf("daemon-controller-%t", daemon), func(t *testing.T) {
			r := newReachRig(t, daemon); c := reachController(t)
			r.sweepAt(21*time.Minute, c); r.sweepAt(41*time.Minute, r.with(c))
			want := 0; if daemon { want = 1 }
			if len(r.relaunched) != want || r.lines(fleetalert.ControllerUnreachable.Word) != want { t.Fatalf("daemon %t: %s", daemon, r.logged.String()) }
		})
	}
}

func TestEveryClaimStateKeepsOrEndsItsReachEpisode(t *testing.T) {
	t.Parallel()
	rows := map[supervise.ClaimState]struct{ initial, retained bool }{
		supervise.StateReady: {true, true}, supervise.StateIdle: {true, true}, supervise.StateWorking: {true, true},
		supervise.StateLaunching: {false, true}, supervise.StateShimConnected: {false, true}, supervise.StateRegistered: {false, true},
		supervise.StateLaunchUncertain: {false, true}, supervise.StateQueued: {false, true},
		supervise.StateSuspended: {}, supervise.StateFailed: {}, supervise.StateRetired: {},
	}
	if len(rows) != len(supervise.States()) { t.Fatalf("state inventory %d, states %v", len(rows), supervise.States()) }
	for _, state := range supervise.States() {
		row, ok := rows[state]; if !ok { t.Fatalf("state %s has no reach row", state) }
		t.Run(string(state), func(t *testing.T) {
			r := newReachRig(t, false); r.k.relaunch = nil; c := settledWorker(t); c.State = state
			r.sweepAt(21*time.Minute, c)
			if got := r.reach(c.Token).Unreachable(); got != row.initial { t.Fatalf("initial %s marked %t", state, got) }
			r = newReachRig(t, false); r.k.relaunch = nil
			c.Reach = supervise.Reach{Session: c.Session, FirstReady: reachBoot.Add(-time.Hour), Since: reachBoot}
			r.sweepAt(21*time.Minute, c)
			if got := r.reach(c.Token).Unreachable(); got != row.retained { t.Fatalf("retained %s marked %t", state, got) }
		})
	}
	for _, event := range []string{"missing-session", "fresh-session", "claim-removed"} {
		t.Run(event, func(t *testing.T) {
			r := newReachRig(t, false); r.k.relaunch = nil; c := settledWorker(t)
			r.sweepAt(21*time.Minute, c); c = r.with(c)
			switch event { case "missing-session": c.Session = ""; case "fresh-session": c.Session = "fresh"; c.State = supervise.StateRegistered; case "claim-removed": r.sweep(); if len(r.k.records) != 0 { t.Fatal("removed claim retained") }; return }
			r.sweepAt(22*time.Minute, c)
			if r.reach(c.Token).Unreachable() { t.Fatalf("%s retained old episode", event) }
		})
	}
}

func reachController(t *testing.T) supervise.Claim {
	t.Helper()
	c := settledWorker(t); c.Token = claim.ControllerToken("legion"); c.Issue, c.Tree, c.Role, c.Session = "", "", claim.RoleController, "ses_controller"; c.Locator = pluginTestLocator(c.Token)
	return c
}
