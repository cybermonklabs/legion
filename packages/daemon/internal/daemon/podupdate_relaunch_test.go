package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func relaunchRoundClaim(t *testing.T, attempt *supervise.RelaunchAttempt, opened time.Time) supervise.Claim {
	t.Helper()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	return supervise.Claim{Token:token, Issue:"LEGION-208", Role:claim.RoleImplementer, State:supervise.StateLaunching, Session:"ses-implementer",
		UpdateRound:podUpdateRound, UpdateOpenedAt:&opened, RelaunchAttempt:attempt}
}

func TestAPodRoundDoesNotWaitForARelaunchWhoseStopWasRefused(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	clock := roundClock{now:opened.Add(time.Minute), grace:time.Hour}
	for _, attempt := range []*supervise.RelaunchAttempt{
		{Phase:supervise.RelaunchRefusedPhase},
		{Phase:supervise.RelaunchEndedPhase, Continuation:supervise.RelaunchContinuation{State:supervise.ContinuationCanceled}},
	} {
		c := relaunchRoundClaim(t, attempt, opened)
		if ends, why := roundPodEnds([]supervise.Claim{c}, podUpdateRound, clock); !ends { t.Fatalf("settled attempt %s/%s kept the round: %s", attempt.Phase, attempt.Continuation.State, why) }
		if ends, why := launchRoundPodEnds([]supervise.Claim{c}, c, podUpdateRound, clock); !ends { t.Fatalf("launch kept the round for settled attempt: %s", why) }
	}
}

func TestAnUnresolvedRelaunchStopHoldsItsRoundUntilThatAttemptSettles(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for _, launch := range []string{"immediate", "delayed"} {
		for _, attempt := range []*supervise.RelaunchAttempt{
			{Phase:supervise.RelaunchPrepared}, {Phase:supervise.RelaunchDispatching},
			{Phase:supervise.RelaunchEndedPhase, Continuation:supervise.RelaunchContinuation{State:supervise.ContinuationQueued}},
			{Phase:supervise.RelaunchEndedPhase, Continuation:supervise.RelaunchContinuation{State:supervise.ContinuationReserved, Generation:2}},
		} {
			t.Run(launch+"/"+string(attempt.Phase)+"/"+string(attempt.Continuation.State), func(t *testing.T) {
				now := opened.Add(time.Minute); if launch == "delayed" { now = opened.Add(59*time.Minute) }
				clock := roundClock{now:now, grace:time.Hour}
				c := relaunchRoundClaim(t, attempt, opened)
				asked := c; asked.Token, asked.Role, asked.State, asked.RelaunchAttempt = mustClaimToken(t, "LEGION-208", claim.RoleTester), claim.RoleTester, supervise.StateIdle, nil
				group := []supervise.Claim{c, asked}
				if ends, why := roundPodEnds(group, podUpdateRound, clock); ends || !strings.Contains(why, "relaunching on its same session") { t.Fatalf("sweep ended round over unresolved relaunch: %t %q", ends, why) }
				if ends, why := launchRoundPodEnds(group, c, podUpdateRound, clock); ends || !strings.Contains(why, "relaunching on its same session") { t.Fatalf("launch ended round over unresolved relaunch: %t %q", ends, why) }
				settled := c; settled.RelaunchAttempt = &supervise.RelaunchAttempt{Phase:supervise.RelaunchRefusedPhase}
				if ends, why := roundPodEnds([]supervise.Claim{settled}, podUpdateRound, clock); !ends { t.Fatalf("same attempt settlement still held the round: %s", why) }
				clock.now = opened.Add(time.Hour)
				if ends, _ := roundPodEnds(group, podUpdateRound, clock); !ends { t.Fatal("pending relaunch held the round beyond its existing bound") }
			})
		}
	}
}

// The relaunch of the last process in a round's pod, whose ask never reached it, ends that process
// before its continuation launches. The durable attempt, read from the store at each decision,
// keeps the pod for the sweep's replacement by issue and for the continuation's own launch, both
// when the launch follows the stop at once and when the first launch try fails and waits.
func TestARelaunchOfTheLastProcessUnderARoundItsAskNeverReachedKeepsThePod(t *testing.T) {
	t.Parallel()
	for _, delayed := range []bool{false, true} {
		t.Run(map[bool]string{false: "immediate", true: "delayed"}[delayed], func(t *testing.T) {
			t.Parallel()
			implementer := podUpdateRole{role: claim.RoleImplementer, state: supervise.StateIdle, session: true, inPod: true,
				contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, unasked: true}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{}, implementer, answeredThenSuspended(claim.RoleTester))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.reportsNothingRunning(claim.RoleImplementer)
			rig.intoRoundPod(claim.RoleImplementer)
			var failed atomic.Bool
			if delayed {
				rig.rt.OnResume = func(context.Context) error {
					if failed.CompareAndSwap(false, true) {
						return errors.New("the first try of the continuation's launch failed")
					}
					return nil
				}
			}
			token := rig.tokens[claim.RoleImplementer]
			rig.handle(claim.RoleImplementer, supervise.RequestRelaunch{Claim: token, Cause: relaunchedByDaemon, At: rig.clock.Now()})
			if delayed {
				rig.awaitClaim(claim.RoleImplementer, "its continuation to wait for another try", func(c supervise.Claim) bool {
					return c.Locator == nil && c.RelaunchAttempt != nil && c.RelaunchAttempt.OwnsContinuation()
				})
				rig.settleAll()
				for range 3 {
					rig.tick()
				}
				rig.settleAll()
				if asked := rig.byIssueAsks(); len(asked) != 0 {
					t.Fatalf("the sweep replaced the pod by issue %+v while the relaunch still owned its continuation", asked)
				}
				if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
					t.Fatalf("the implementer is in round %q after the sweeps, want the round kept open over its pod", c.UpdateRound)
				}
				if fired := rig.clock.fire(time.Millisecond) + rig.clock.fire(time.Second); fired == 0 {
					t.Fatal("no timer of the continuation's next try to fire")
				}
			}
			c := rig.awaitClaim(claim.RoleImplementer, "its continuation to record its process", func(c supervise.Claim) bool {
				return c.Locator != nil && c.Generation > 1
			})
			if pod := podOf(c.Locator); pod != podUpdatePod {
				t.Fatalf("the relaunch brought the implementer up in pod %s, want the round's pod %s kept before its bound", pod, podUpdatePod)
			}
			if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 0 {
				t.Fatalf("the continuation's launch replaced %+v as the round's replacement, want the pod kept", replaced)
			}
			if asked := rig.byIssueAsks(); len(asked) != 0 {
				t.Fatalf("the pod was replaced by issue %+v, want it kept", asked)
			}
			reasons := rig.launchKeptBecause(claim.RoleImplementer)
			if len(reasons) != 1 || !strings.Contains(reasons[0], "on its same session") {
				t.Fatalf("the launch kept the pod because %q, want once for the claim's own relaunch", reasons)
			}
		})
	}
}
