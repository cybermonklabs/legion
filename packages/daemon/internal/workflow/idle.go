package workflow

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type IdleHold int

const (
	IdleHoldNone IdleHold = iota
	IdleHoldTreeNotLive
	IdleHoldInTurn
	IdleHoldDelivery
	IdleHoldBackgroundWork
	IdleHoldUnreported
	IdleHoldNotIdle
	IdleHoldNoPod
	IdleHoldReleasing
	// IdleHoldOvertaken: the pod was given work after the release of it was marked — a claim of it
	// was started or resumed, or holds a process, at the release's teardown — so the teardown
	// cancelled the release and the roles go on in the same pod (store.ReleaseCauseOvertaken).
	IdleHoldOvertaken
	IdleHoldUnauthorized

	IdleHoldUnownedClaimLive
	IdleHoldUnownedNoClaim
	IdleHoldUnownedSandboxGone
	IdleHoldUnownedClaimProcess
	IdleHoldUnownedDelivery
	IdleHoldUnownedTreeNotLive
	IdleHoldUnownedReleasing
	IdleHoldUnownedNotIdle

	IdleHoldPaused
	IdleHoldVerifying
)

var idleHoldNames = map[IdleHold]string{
	IdleHoldNone:           "none",
	IdleHoldTreeNotLive:    "tree_not_live",
	IdleHoldInTurn:         "in_turn",
	IdleHoldDelivery:       "delivery_waiting",
	IdleHoldBackgroundWork: "background_work",
	IdleHoldUnreported:     "unreported",
	IdleHoldNotIdle:        "not_idle",
	IdleHoldNoPod:          "no_pod",
	IdleHoldReleasing:      "releasing",
	IdleHoldOvertaken:      "overtaken",
	IdleHoldUnauthorized:   "unauthorized",

	IdleHoldUnownedClaimLive:    "unowned_claim_live",
	IdleHoldUnownedNoClaim:      "unowned_no_claim",
	IdleHoldUnownedSandboxGone:  "unowned_sandbox_gone",
	IdleHoldUnownedClaimProcess: "unowned_claim_process",
	IdleHoldUnownedDelivery:     "unowned_delivery_waiting",
	IdleHoldUnownedTreeNotLive:  "unowned_tree_not_live",
	IdleHoldUnownedReleasing:    "unowned_releasing",
	IdleHoldUnownedNotIdle:      "unowned_not_idle",

	IdleHoldPaused:    "paused",
	IdleHoldVerifying: "verifying",
}

func (h IdleHold) String() string {
	if name, ok := idleHoldNames[h]; ok {
		return name
	}
	return "unknown"
}

type IdleDecision struct {
	Release   bool
	Close     bool
	Hold      IdleHold
	Claims    []store.ReleasedClaim
	HoldKinds []string
}

// LeftPodClose covers a child that left the workflow but runs under a tree that will not close it again.
func LeftPodClose(view pods.IdleView, now time.Time, idle time.Duration) IdleDecision {
	if !view.Found {
		return IdleDecision{Hold: IdleHoldNoPod}
	}
	if view.Releasing {
		return IdleDecision{Hold: IdleHoldReleasing}
	}
	if !leftUnderRunningTree(view) || view.RoleStopQueued || view.CheckLookOpen || view.RetroHolds {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	var liveCount int
	var busy, stoppedWithProcess bool
	for i := range view.Claims {
		c := &view.Claims[i]
		if c.Live() {
			liveCount++
			busy = busy || (c.State != supervise.StateReady && c.State != supervise.StateIdle)
		} else {
			stoppedWithProcess = stoppedWithProcess || c.HasProcess
		}
	}
	if liveCount == 0 && view.IssueSuspendQueued {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	if busy {
		return IdleDecision{Hold: IdleHoldInTurn}
	}
	if stoppedWithProcess {
		return IdleDecision{Hold: IdleHoldUnownedClaimProcess}
	}
	if view.Waiting {
		return IdleDecision{Hold: IdleHoldDelivery}
	}
	for _, c := range view.Claims {
		if !c.Live() {
			continue
		}
		switch claim.ReadSessionWork(c.ActivityAt, c.LastTurnAt, c.ActivityBackground) {
		case claim.WorkUnreported:
			return IdleDecision{Hold: IdleHoldUnreported}
		case claim.WorkRunning:
			return IdleDecision{Hold: IdleHoldBackgroundWork, HoldKinds: c.ActivityKinds}
		}
	}
	if since, ok := view.QuietSince(); !ok || now.Sub(since) < idle {
		return IdleDecision{Hold: IdleHoldNotIdle}
	}
	var claims []store.ReleasedClaim
	if liveCount > 0 {
		claims = make([]store.ReleasedClaim, 0, liveCount)
		for i := range view.Claims {
			c := &view.Claims[i]
			if c.Live() {
				claims = append(claims, store.ReleasedClaim{Token: c.Token, Role: c.Role})
			}
		}
	}
	return IdleDecision{Close: true, Claims: claims}
}

func leftUnderRunningTree(view pods.IdleView) bool {
	return !view.IsRoot() && view.Phase == phase.Done && record.OutOfWorkflow(view.Status) &&
		view.LingerUntil == nil && view.Root.LingerUntil == nil &&
		view.RootStanding().InWorkflow(record.OutOfWorkflow)
}

func UnownedPodRelease(view pods.IdleView, now time.Time, idle time.Duration, sandboxPresent bool) IdleDecision {
	if !view.Found || len(view.Claims) == 0 {
		return IdleDecision{Hold: IdleHoldUnownedNoClaim}
	}
	for _, c := range view.Claims {
		if c.Live() {
			return IdleDecision{Hold: IdleHoldUnownedClaimLive}
		}
	}
	if view.Releasing {
		return IdleDecision{Hold: IdleHoldUnownedReleasing}
	}
	if !pods.InWorkflowNotLingering(view.Standing(), view.RootStanding(), record.OutOfWorkflow) {
		return IdleDecision{Hold: IdleHoldUnownedTreeNotLive}
	}
	if !sandboxPresent {
		return IdleDecision{Hold: IdleHoldUnownedSandboxGone}
	}
	for _, c := range view.Claims {
		if c.HasProcess {
			return IdleDecision{Hold: IdleHoldUnownedClaimProcess}
		}
	}
	if view.Waiting {
		return IdleDecision{Hold: IdleHoldUnownedDelivery}
	}
	if since, ok := view.QuietSince(); !ok || now.Sub(since) < idle {
		return IdleDecision{Hold: IdleHoldUnownedNotIdle}
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	if view.Phase == phase.Verifying {
		return IdleDecision{Hold: IdleHoldVerifying}
	}
	return IdleDecision{Release: true}
}
