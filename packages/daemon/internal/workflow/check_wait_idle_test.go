package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A closed issue whose pod only a pending production check keeps is the lifecycle pass's to close
// between looks, a root's and a lingering tree's member's included, under every fence a left pod's
// close keeps. An issue in verifying is still in the workflow, and the pass never takes its pod.
func TestAClosedIssuesPodThatOnlyAPendingCheckKeepsIsClosedBetweenLooks(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"verifying", "done", "closed-root", "lingering"} {
		t.Run(at, func(t *testing.T) {
			base := idleChild()
			base.CheckOpen = true
			base.Claims = base.Claims[:1]
			base.Phase, base.Status = phase.Done, "done"
			switch at {
			case "verifying":
				base.Phase, base.Status = phase.Verifying, "testing"
			case "closed-root":
				base.Tree = base.Issue
				base.Root.Phase, base.Root.Status = phase.Done, "done"
			case "lingering":
				base.Root.LingerUntil = &idleNow
			}
			for _, name := range []string{"idle", "active-look", "paused-active-look", "pause-held-active-look", "active-role", "paused", "operator-pause-hold",
				"operator-holds-another-role", "controller-holds-another-role", "retro-with-operator-hold", "unreported", "background", "unpushed", "delivery", "recent"} {
				t.Run(name, func(t *testing.T) {
					view := base
					view.Claims = append([]pods.IdleClaim(nil), base.Claims...)
					want := IdleHoldNone
					switch name {
					case "active-look":
						view.CheckLookOpen, want = true, IdleHoldTreeNotLive
					case "paused-active-look":
						view.CheckLookOpen, view.Paused, want = true, true, IdleHoldTreeNotLive
					case "pause-held-active-look":
						view.CheckLookOpen, view.PauseHeld, want = true, true, IdleHoldTreeNotLive
					case "operator-holds-another-role", "controller-holds-another-role", "retro-with-operator-hold":
						by := supervise.SuspendedByOperator
						if name == "controller-holds-another-role" {
							by = supervise.SuspendedByController
						}
						view.Claims = append(view.Claims, pods.IdleClaim{Token: "legion-legion-legion-209-architect", Role: claim.RoleArchitect,
							State: supervise.StateSuspended, SuspendedBy: by, UpdatedAt: idleNow.Add(-40 * time.Minute)})
						view.RetroHolds = name == "retro-with-operator-hold"
						want = IdleHoldUnownedSuspensionHolds
						if view.RetroHolds {
							want = IdleHoldTreeNotLive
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
					case "recent":
						view.Claims[0].UpdatedAt = idleNow.Add(-idlePeriod / 2)
						want = IdleHoldNotIdle
					}
					if at == "verifying" {
						want = IdleHoldTreeNotLive
					}
					decision := LeftPodClose(view, idleNow, idlePeriod)
					if decision.Hold != want || decision.Close != (want == IdleHoldNone) {
						t.Fatalf("%s/%s: %+v, want close=%t, hold=%s", at, name, decision, want == IdleHoldNone, want)
					}
					if decision.Close && (len(decision.Claims) != 1 || decision.Claims[0].Token != view.Claims[0].Token || decision.Read) {
						t.Fatalf("%s/%s: the close %+v, want it to suspend the live checker and read through it", at, name, decision)
					}
				})
			}
		})
	}
}
