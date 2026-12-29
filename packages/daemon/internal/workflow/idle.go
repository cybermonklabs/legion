package workflow

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	IdleHoldUnpushedWork
	IdleHoldWorkspaceUnread

	IdleHoldUnownedClaimProcess

	IdleHoldPaused

	IdleHoldUnownedUnpushedWork
	IdleHoldUnownedWorkspaceUnread

	IdleHoldWorkspaceNoReader
	IdleHoldUnownedWorkspaceNoReader
)

var idleHoldNames = map[IdleHold]string{
	IdleHoldNone:            "none",
	IdleHoldTreeNotLive:     "tree_not_live",
	IdleHoldInTurn:          "in_turn",
	IdleHoldDelivery:        "delivery_waiting",
	IdleHoldBackgroundWork:  "background_work",
	IdleHoldUnreported:      "unreported",
	IdleHoldNotIdle:         "not_idle",
	IdleHoldNoPod:           "no_pod",
	IdleHoldReleasing:       "releasing",
	IdleHoldUnpushedWork:    pods.DeclineUnpushedWork,
	IdleHoldWorkspaceUnread: pods.DeclineWorkspaceUnread,

	IdleHoldUnownedClaimProcess: "unowned_claim_process",

	IdleHoldPaused: "paused",

	IdleHoldUnownedUnpushedWork:    "unowned_unpushed_work",
	IdleHoldUnownedWorkspaceUnread: "unowned_workspace_unread",

	IdleHoldWorkspaceNoReader:        pods.DeclineWorkspaceNoReader,
	IdleHoldUnownedWorkspaceNoReader: "unowned_workspace_no_reader",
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
	Read      bool
	HoldKinds []string
}

func (d IdleDecision) Roles() []claim.Role {
	roles := make([]claim.Role, len(d.Claims))
	for i, c := range d.Claims {
		roles[i] = c.Role
	}
	return roles
}

func (d IdleDecision) TurnsOnKeptVolume() bool {
	return d.Hold == IdleHoldUnownedWorkspaceUnread || d.Hold == IdleHoldUnownedWorkspaceNoReader
}

func LeftPodClose(view pods.IdleView, now time.Time) IdleDecision {
	if view.Found && view.WorkspaceCheckQueued {
		return IdleDecision{Hold: IdleHoldReleasing}
	}
	decision := leftPodStops(view)
	if !decision.Close {
		return decision
	}
	if len(decision.Claims) > 0 {
		if view.Declined.Stands(view, now) {
			return IdleDecision{Hold: declineHold(view.Declined)}
		}
		return decision
	}
	if hold := NoRoleDiskHold(view, now); hold != IdleHoldNone {
		return IdleDecision{Hold: hold}
	}
	decision.Read = true
	return decision
}

func declineHold(declined pods.IdleDecline) IdleHold {
	switch declined.Reason {
	case pods.DeclineWorkspaceUnread:
		return IdleHoldWorkspaceUnread
	case pods.DeclineWorkspaceNoReader:
		return IdleHoldWorkspaceNoReader
	}
	return IdleHoldUnpushedWork
}

func NoRoleDiskHold(view pods.IdleView, now time.Time) IdleHold {
	if view.Declined.HoldsUnpushedWork(view) {
		return IdleHoldUnownedUnpushedWork
	}
	if view.KeptVolume || !view.Declined.Stands(view, now) {
		return IdleHoldNone
	}
	switch view.Declined.Reason {
	case pods.DeclineWorkspaceUnread:
		return IdleHoldUnownedWorkspaceUnread
	case pods.DeclineWorkspaceNoReader:
		return IdleHoldUnownedWorkspaceNoReader
	}
	return IdleHoldNone
}

func LeftPodCloseAfterCheck(view pods.IdleView, turnStart time.Time) IdleDecision {
	decision := leftPodStops(view)
	if !decision.Close {
		return decision
	}
	if view.NewestTurnStart().After(turnStart) {
		return IdleDecision{Hold: IdleHoldNotIdle}
	}
	return decision
}

func leftPodStops(view pods.IdleView) IdleDecision {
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
