package workflow

import (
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

	IdleHoldUnownedClaimProcess

	IdleHoldPaused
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

	IdleHoldUnownedClaimProcess: "unowned_claim_process",

	IdleHoldPaused: "paused",
}

func (h IdleHold) String() string {
	if name, ok := idleHoldNames[h]; ok {
		return name
	}
	return "unknown"
}

type IdleDecision struct {
	Close     bool
	Hold      IdleHold
	Claims    []store.ReleasedClaim
	HoldKinds []string
}

// LeftPodClose covers a child that left the workflow but runs under a tree that will not close it again.
func LeftPodClose(view pods.IdleView) IdleDecision {
	if !view.Found {
		return IdleDecision{Hold: IdleHoldNoPod}
	}
	if !leftUnderRunningTree(view) || view.RoleStopQueued || view.CheckLookOpen || view.RetroHolds {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	claims := liveReleaseClaims(view)
	if len(claims) == 0 && view.IssueSuspendQueued {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	for _, c := range view.Claims {
		if c.Live() && !idleStateReleasable(c) {
			return IdleDecision{Hold: IdleHoldInTurn}
		}
	}
	for _, c := range view.Claims {
		if !c.Live() && c.HasProcess {
			return IdleDecision{Hold: IdleHoldUnownedClaimProcess}
		}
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
	return IdleDecision{Close: true, Claims: claims}
}

func liveReleaseClaims(view pods.IdleView) []store.ReleasedClaim {
	var live []store.ReleasedClaim
	for _, c := range view.Claims {
		if c.Live() {
			live = append(live, store.ReleasedClaim{Token: c.Token, Role: c.Role})
		}
	}
	return live
}

func leftUnderRunningTree(view pods.IdleView) bool {
	return !view.IsRoot() && view.Phase == phase.Done && record.OutOfWorkflow(view.Status) &&
		view.LingerUntil == nil && view.Root.LingerUntil == nil &&
		view.RootStanding().InWorkflow(record.OutOfWorkflow)
}

func idleStateReleasable(c pods.IdleClaim) bool {
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		return true
	}
	return false
}
