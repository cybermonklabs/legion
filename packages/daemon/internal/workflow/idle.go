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
	IdleHoldUnpushedWork
	IdleHoldWorkspaceUnread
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

	IdleHoldUnownedUnpushedWork
	IdleHoldUnownedWorkspaceUnread

	IdleHoldWorkspaceNoReader
	IdleHoldUnownedWorkspaceNoReader

	IdleHoldVerifying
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
	IdleHoldOvertaken:       "overtaken",
	IdleHoldUnauthorized:    "unauthorized",

	IdleHoldUnownedClaimLive:    "unowned_claim_live",
	IdleHoldUnownedNoClaim:      "unowned_no_claim",
	IdleHoldUnownedSandboxGone:  "unowned_sandbox_gone",
	IdleHoldUnownedClaimProcess: "unowned_claim_process",
	IdleHoldUnownedDelivery:     "unowned_delivery_waiting",
	IdleHoldUnownedTreeNotLive:  "unowned_tree_not_live",
	IdleHoldUnownedReleasing:    "unowned_releasing",
	IdleHoldUnownedNotIdle:      "unowned_not_idle",

	IdleHoldPaused: "paused",

	IdleHoldUnownedUnpushedWork:    "unowned_unpushed_work",
	IdleHoldUnownedWorkspaceUnread: "unowned_workspace_unread",
	IdleHoldVerifying:              "verifying",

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
	Release   bool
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
	return d.Read || d.Hold == IdleHoldUnownedWorkspaceUnread || d.Hold == IdleHoldUnownedWorkspaceNoReader
}

func LeftPodClose(view pods.IdleView, now time.Time, idle time.Duration) IdleDecision {
	if view.Found && view.WorkspaceCheckQueued {
		return IdleDecision{Hold: IdleHoldReleasing}
	}
	decision := leftPodStops(view)
	if !decision.Close {
		return decision
	}
	if since, ok := view.QuietSince(); !ok || now.Sub(since) < idle {
		return IdleDecision{Hold: IdleHoldNotIdle}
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
	if view.Releasing {
		return IdleDecision{Hold: IdleHoldReleasing}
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
	if hold := NoRoleDiskHold(view, now); hold != IdleHoldNone {
		return IdleDecision{Hold: hold}
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	if view.Phase == phase.Verifying {
		return IdleDecision{Hold: IdleHoldVerifying}
	}
	return IdleDecision{Release: true, Read: !view.KeptVolume}
}

func idleStateReleasable(c pods.IdleClaim) bool {
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		return true
	}
	return false
}
