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

// LeftPodClose decides whether the pod of an issue that left the workflow can close. It asks work of a live claim
// only when nothing else holds the pod, and of no more claims once one holds it.
func LeftPodClose(view pods.IdleView, work func(pods.IdleClaim) claim.SessionWork) IdleDecision {
	if !view.Found {
		return IdleDecision{Hold: IdleHoldNoPod}
	}
	if !leftToThePodPass(view) || view.RoleStopQueued || view.CheckLookOpen || view.RetroHolds {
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
		switch work(c) {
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

func leftToThePodPass(view pods.IdleView) bool {
	if view.Phase != phase.Done || !record.OutOfWorkflow(view.Status) {
		return false
	}
	if view.Root.LingerUntil != nil {
		return view.Status == record.DoneStatus
	}
	return !view.IsRoot() && view.LingerUntil == nil && view.RootStanding().InWorkflow(record.OutOfWorkflow)
}

func idleStateReleasable(c pods.IdleClaim) bool {
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		return true
	}
	return false
}
