package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnInterLookWaitUsesOrdinaryIdleReleaseWithoutBypassingItsFences(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"verifying", "done", "tree-left"} {
		t.Run(at, func(t *testing.T) {
			base := idleChild()
			base.CheckOpen = true
			base.Claims = base.Claims[:1]
			base.Phase, base.Status = phase.Verifying, "testing"
			if at != "verifying" {
				base.Phase, base.Status = phase.Done, "done"
			}
			if at == "tree-left" {
				base.Root.Phase, base.Root.Status = phase.Done, "done"
			}
			for _, name := range []string{"idle", "active-look", "paused-active-look", "pause-held-active-look", "active-role", "paused", "operator-pause-hold",
				"operator-holds-another-role", "controller-holds-another-role", "retro-with-operator-hold", "unreported", "background", "unpushed", "delivery"} {
				t.Run(name, func(t *testing.T) {
					view := base
					view.Claims = append([]pods.IdleClaim(nil), base.Claims...)
					want := IdleHoldNone
					switch name {
					case "active-look":
						view.CheckLookOpen = true
						want = IdleHoldCheckLookOpen
						if at != "verifying" {
							want = IdleHoldTreeNotLive
						}
					case "paused-active-look":
						// A verifying pod's open look is held after the project's pause, as every
						// hold of the idle rule is; a left pod's look is its close's.
						view.CheckLookOpen, view.Paused, want = true, true, IdleHoldPaused
						if at != "verifying" {
							want = IdleHoldTreeNotLive
						}
					case "pause-held-active-look":
						view.CheckLookOpen, view.PauseHeld, want = true, true, IdleHoldPauseHeld
						if at != "verifying" {
							want = IdleHoldTreeNotLive
						}
					case "operator-holds-another-role", "controller-holds-another-role", "retro-with-operator-hold":
						// Another role is under a suspension that holds. Only the open check
						// keeps the pod of a done issue, or of one whose tree left the workflow,
						// eligible, unless a retro also uses it. A retro's pod, like a verifying
						// issue's, uses the ordinary rule without the checker-only suspension hold.
						by := supervise.SuspendedByOperator
						if name == "controller-holds-another-role" {
							by = supervise.SuspendedByController
						}
						view.Claims = append(view.Claims, pods.IdleClaim{Token: "legion-legion-legion-209-architect", Role: claim.RoleArchitect,
							State: supervise.StateSuspended, SuspendedBy: by, UpdatedAt: idleNow.Add(-40 * time.Minute)})
						view.RetroHolds = name == "retro-with-operator-hold"
						if at != "verifying" && !view.RetroHolds {
							want = IdleHoldUnownedSuspensionHolds
						}
					case "active-role":
						other := view.Claims[0]
						other.State = supervise.StateWorking
						view.Claims = append(view.Claims, other)
						want = IdleHoldInTurn
					case "paused":
						view.Paused, want = true, IdleHoldPaused
					case "operator-pause-hold":
						view.PauseHeld, want = true, IdleHoldPauseHeld
					case "unreported":
						view.Claims[0].ActivityAt = idleNow.Add(-30 * idlePeriod)
						want = IdleHoldUnreported
					case "background":
						view.Claims[0].ActivityBackground, want = true, IdleHoldBackgroundWork
					case "unpushed":
						view.Declined = pods.IdleDecline{At: idleNow, CheckedAt: idleNow, Reason: pods.DeclineUnpushedWork, Work: true}
						want = IdleHoldUnpushedWork
					case "delivery":
						view.Waiting, want = true, IdleHoldDelivery
					}
					decision := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false)
					if decision.Hold != want || decision.Release != (want == IdleHoldNone) || decision.Close {
						t.Fatalf("%s/%s: %+v, want ordinary release=%t, close=false, hold=%s", at, name, decision, want == IdleHoldNone, want)
					}
				})
			}
		})
	}
}
