package supervise

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestPrivacyHoldsEveryLaunchWithoutChargingAndRetriesOnARead(t *testing.T) {
	t.Parallel()
	for _, c := range []Claim{queuedClaim(), {Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}} {
		t.Run(string(c.Role), func(t *testing.T) {
			var held atomic.Bool
			held.Store(true)
			h, _, _ := pauseHarness(t, c, func(d *Deps) {
				d.LaunchHold = func(context.Context, Claim) string {
					if held.Load() {
						return "stateUnread"
					}
					return ""
				}
			})
			h.must(RequestSpawn{Claim: h.token})
			h.wantState(StateLaunching)
			h.wantStarts(h.token, 0)
			h.must(PrivacyRead{Claim: h.token})
			h.wantStarts(h.token, 0)
			if got := h.m.View().Claim.Budgets.LaunchFailures; got != 0 {
				t.Fatalf("privacy hold charged %d failures", got)
			}
			if h.armed(TimerWake) || h.armed(TimerRelaunch) {
				t.Fatal("privacy hold armed its own retry")
			}
			held.Store(false)
			h.must(PrivacyRead{Claim: h.token})
			h.wantStarts(h.token, 1)
		})
	}
}

func TestAPodStartGrantedAfterThePrivacyReadFailedStartsNothing(t *testing.T) {
	t.Parallel()
	h := podHarness(t, "")
	var held atomic.Bool
	h.deps.LaunchHold = func(context.Context, Claim) string {
		if held.Load() {
			return "stateUnread"
		}
		return ""
	}
	first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.parks(second, RequestResume{Claim: second.token, By: SuspendedByOperator}, 0)
	held.Store(true)
	h.loadEnds(first)
	h.postsReturned()
	h.wantStarts(second.token, 0)
	if got := second.m.View().Claim.Budgets.LaunchFailures; got != 0 {
		t.Fatalf("held grant charged %d failures", got)
	}
	if holder := h.podHolder(); holder != "" {
		t.Fatalf("privacy-held grant retained the pod slot for %s", holder)
	}
	held.Store(false)
	h.mustPostTo(second.m, PrivacyRead{Claim: second.token})
	h.wantStarts(second.token, 1)
}

// The launch gate is asked about the claim it holds, so the daemon's hook reads that claim's
// issue for its repository's admission (the daemon's privacyLaunchHold): a written try's start
// and the PrivacyRead that retries it each hand the hook the launching claim. A repository hold
// starts nothing and charges nothing, as the state's holds do, and the try starts once the hook
// lets it out.
func TestTheLaunchGateIsAskedAboutTheClaimItHolds(t *testing.T) {
	t.Parallel()
	var held atomic.Bool
	held.Store(true)
	var asked atomic.Pointer[Claim]
	c := queuedClaim()
	h, _, _ := pauseHarness(t, c, func(d *Deps) {
		d.LaunchHold = func(_ context.Context, launching Claim) string {
			asked.Store(&launching)
			if held.Load() {
				return "repositoryNotAdmitted"
			}
			return ""
		}
	})
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 0)
	if got := asked.Load(); got == nil || got.Token != c.Token || got.Issue != c.Issue {
		t.Fatalf("the launch gate was asked about %+v, want the launching claim %s of %s", got, c.Token, c.Issue)
	}
	if got := h.m.View().Claim.Budgets.LaunchFailures; got != 0 {
		t.Fatalf("a repository hold charged %d failures", got)
	}
	asked.Store(nil)
	h.must(PrivacyRead{Claim: h.token})
	h.wantStarts(h.token, 0)
	if got := asked.Load(); got == nil || got.Token != c.Token || got.Issue != c.Issue {
		t.Fatalf("the read that retries the held try asked about %+v, want the launching claim %s of %s", got, c.Token, c.Issue)
	}
	held.Store(false)
	h.must(PrivacyRead{Claim: h.token})
	h.wantStarts(h.token, 1)
}

func TestPrivacyReadsRetryTasksHeldAfterAPlacementRoundEnds(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleController} {
		t.Run(string(role), func(t *testing.T) {
			c := queuedClaim()
			if role == claim.RoleController {
				c = Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: role, State: StateQueued}
			}
			var held atomic.Bool
			held.Store(true)
			h, _, _ := pauseHarness(t, c, func(d *Deps) {
				d.TaskHold = func(context.Context, Claim) string {
					if held.Load() {
						return "wrongPlacement"
					}
					return ""
				}
			})
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "new placement work"})
			h.wantPrompts(0)
			if role != claim.RoleController {
				h.must(PodUpdateOpen{Claim: h.token, Round: "pod:old-placement", Reasons: "placement"})
				if got := h.claim().UpdateRound; got != "pod:old-placement" {
					t.Fatalf("the task-hold scene opened no placement round: %q", got)
				}
				h.must(PodUpdateEnded{Claim: h.token, Round: "pod:old-placement"})
				if got := h.claim().UpdateRound; got != "" {
					t.Fatalf("the placement round did not end: %q", got)
				}
				h.wantPrompts(0)
			}
			h.must(PrivacyRead{Claim: h.token})
			h.wantPrompts(0)
			if pending := h.pending(); pending.Task != "new placement work" || !pending.ConfirmedAt.IsZero() {
				t.Fatalf("privacy hold lost or confirmed the pending task: %+v", pending)
			}
			held.Store(false)
			h.must(PrivacyRead{Claim: h.token})
			if prompts := h.wantPrompts(1); prompts[0].Message != "new placement work" {
				t.Fatalf("retried task = %q", prompts[0].Message)
			}
			h.must(PrivacyRead{Claim: h.token})
			h.wantPrompts(1)
		})
	}
}
