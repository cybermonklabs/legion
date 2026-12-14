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
// close keeps. So is a closed root that does not linger once the last check of its run has closed,
// whose checker that close retired. An issue in verifying is still in the workflow, and the pass
// never takes its pod. Once no check is open, nor does it take the pod of a root that lingers, of a
// child under a closed tree, or of a closed root no check of this run was opened for, whose pod an
// operator's tree under its key can hold.
func TestAClosedIssuesPodThatOnlyAPendingCheckKeepsIsClosedBetweenLooks(t *testing.T) {
	t.Parallel()
	closes := map[string]bool{"done": true, "closed-root": true, "lingering": true, "checked-root": true}
	for _, at := range []string{"verifying", "done", "closed-root", "lingering",
		"checked-root", "checked-lingering-root", "checked-verifying-root", "checked-child", "unchecked-root"} {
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
			case "checked-root", "checked-lingering-root", "checked-verifying-root", "unchecked-root":
				base.CheckOpen, base.CheckedThisRun = false, at != "unchecked-root"
				base.Tree = base.Issue
				base.Root.Phase, base.Root.Status = phase.Done, "done"
				switch at {
				case "checked-lingering-root":
					base.LingerUntil, base.Root.LingerUntil = &idleNow, &idleNow
				case "checked-verifying-root":
					base.Phase, base.Status = phase.Verifying, "testing"
					base.Root.Phase, base.Root.Status = phase.Verifying, "testing"
				}
			case "checked-child":
				base.CheckOpen, base.CheckedThisRun = false, true
				base.Root.Phase, base.Root.Status = phase.Done, "done"
			}
			for _, name := range []string{"idle", "retired", "active-look", "paused-active-look", "pause-held-active-look", "active-role", "paused", "operator-pause-hold",
				"operator-holds-another-role", "controller-holds-another-role", "retro-with-operator-hold", "unreported", "background", "unpushed", "delivery", "recent"} {
				t.Run(name, func(t *testing.T) {
					view := base
					view.Claims = append([]pods.IdleClaim(nil), base.Claims...)
					want := IdleHoldNone
					switch name {
					case "retired":
						view.Claims[0].State = supervise.StateRetired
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
					if !closes[at] {
						want = IdleHoldTreeNotLive
					}
					decision := LeftPodClose(view, idleNow, idlePeriod)
					if decision.Hold != want || decision.Close != (want == IdleHoldNone) {
						t.Fatalf("%s/%s: %+v, want close=%t, hold=%s", at, name, decision, want == IdleHoldNone, want)
					}
					switch {
					case !decision.Close:
					case name == "retired":
						if len(decision.Claims) != 0 || !decision.Read {
							t.Fatalf("%s/%s: the close %+v, want it to stop no role and have the pod's launcher read the workspace", at, name, decision)
						}
					case len(decision.Claims) != 1 || decision.Claims[0].Token != view.Claims[0].Token || decision.Read:
						t.Fatalf("%s/%s: the close %+v, want it to suspend the live checker and read through it", at, name, decision)
					}
				})
			}
		})
	}
}
