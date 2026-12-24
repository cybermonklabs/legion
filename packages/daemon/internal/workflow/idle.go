package workflow

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type IdleHold int

const (
	IdleHoldNone IdleHold = iota
	IdleHoldTreeNotLive
	IdleHoldAwaitingPerson
	IdleHoldImage
	IdleHoldRepository
	IdleHoldUpdateRound
	IdleHoldInTurn
	IdleHoldCheckLookOpen
	IdleHoldDelivery
	IdleHoldBackgroundWork
	IdleHoldUnreported
	// comes to it: its timer asks the owed route and sends nothing on that answer. A reported
	// wake should not hold such a pod until the issue leaves the phase.
	IdleHoldReminder
	IdleHoldNotIdle
	IdleHoldNoPod
	IdleHoldReleasing
	IdleHoldUnpushedWork
	IdleHoldWorkspaceUnread
	IdleHoldOvertaken
	IdleHoldUnauthorized
	IdleHoldNoLiveClaim

	IdleHoldUnownedClaimLive
	IdleHoldUnownedNoClaim
	IdleHoldUnownedSandboxGone
	IdleHoldUnownedClaimProcess
	IdleHoldUnownedSuspensionHolds
	IdleHoldUnownedDelivery
	IdleHoldUnownedTreeNotLive
	IdleHoldUnownedReleasing
	IdleHoldUnownedNotIdle

	IdleHoldPaused
	IdleHoldPauseHeld
	IdleHoldUnownedPauseHeld

	IdleHoldUnownedUnpushedWork
	IdleHoldUnownedWorkspaceUnread

	IdleHoldPauseStoppedAfterCheck

	IdleHoldWorkspaceNoReader
	IdleHoldUnownedWorkspaceNoReader

	IdleHoldVerifying
)

var idleHoldNames = map[IdleHold]string{
	IdleHoldNone:            "none",
	IdleHoldTreeNotLive:     "tree_not_live",
	IdleHoldAwaitingPerson:  "awaiting_person",
	IdleHoldImage:           "image",
	IdleHoldRepository:      "repository",
	IdleHoldUpdateRound:     "update_round",
	IdleHoldInTurn:          "in_turn",
	IdleHoldCheckLookOpen:   "check_look_open",
	IdleHoldDelivery:        "delivery_waiting",
	IdleHoldBackgroundWork:  "background_work",
	IdleHoldUnreported:      "unreported",
	IdleHoldReminder:        "reminder_due",
	IdleHoldNotIdle:         "not_idle",
	IdleHoldNoPod:           "no_pod",
	IdleHoldReleasing:       "releasing",
	IdleHoldUnpushedWork:    pods.DeclineUnpushedWork,
	IdleHoldWorkspaceUnread: pods.DeclineWorkspaceUnread,
	IdleHoldOvertaken:       "overtaken",
	IdleHoldUnauthorized:    "unauthorized",
	IdleHoldNoLiveClaim:     "no_live_claim",

	IdleHoldUnownedClaimLive:       "unowned_claim_live",
	IdleHoldUnownedNoClaim:         "unowned_no_claim",
	IdleHoldUnownedSandboxGone:     "unowned_sandbox_gone",
	IdleHoldUnownedClaimProcess:    "unowned_claim_process",
	IdleHoldUnownedSuspensionHolds: "unowned_operator_suspended",
	IdleHoldUnownedDelivery:        "unowned_delivery_waiting",
	IdleHoldUnownedTreeNotLive:     "unowned_tree_not_live",
	IdleHoldUnownedReleasing:       "unowned_releasing",
	IdleHoldUnownedNotIdle:         "unowned_not_idle",

	IdleHoldPaused:           "paused",
	IdleHoldPauseHeld:        "pause_held",
	IdleHoldUnownedPauseHeld: "unowned_pause_held",

	IdleHoldUnownedUnpushedWork:    "unowned_unpushed_work",
	IdleHoldUnownedWorkspaceUnread: "unowned_workspace_unread",
	IdleHoldVerifying:              "verifying",

	IdleHoldPauseStoppedAfterCheck: "pause_stopped_after_check",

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

func IdleRelease(view pods.IdleView, now time.Time, idle time.Duration, image runtime.PodImage, repositoryDrifted bool) IdleDecision {
	if !view.Found {
		return IdleDecision{Hold: IdleHoldNoPod}
	}
	if view.Releasing {
		return IdleDecision{Hold: IdleHoldReleasing}
	}
	issue, root := view.Standing(), view.RootStanding()
	ordinary := issue
	ordinary.RetroHolds = false
	ordinary.CheckOpen = false
	if !pods.InWorkflowNotLingering(issue, root, record.OutOfWorkflow) ||
		view.CheckLookOpen && !pods.InWorkflowNotLingering(ordinary, root, record.OutOfWorkflow) {
		return LeftPodClose(view, now, idle)
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	if view.PauseHeld {
		return IdleDecision{Hold: IdleHoldPauseHeld}
	}
	if issue.Phase == phase.Verifying {
		if view.CheckOpen && view.CheckLookOpen {
			return IdleDecision{Hold: IdleHoldCheckLookOpen}
		}
		return IdleDecision{Hold: IdleHoldVerifying}
	}
	if view.IsRoot() && view.Root.AwaitingPerson && !view.Root.Answered {
		return IdleDecision{Hold: IdleHoldAwaitingPerson}
	}
	claims := liveReleaseClaims(view)
	if len(claims) == 0 {
		return IdleDecision{Hold: IdleHoldNoLiveClaim}
	}
	if image == runtime.PodImageUnread {
		return IdleDecision{Hold: IdleHoldImage}
	}
	if repositoryDrifted {
		return IdleDecision{Hold: IdleHoldRepository}
	}
	for _, c := range view.Claims {
		if c.Live() && supervise.IsPodRound(c.UpdateRound) {
			return IdleDecision{Hold: IdleHoldUpdateRound}
		}
	}
	for _, c := range view.Claims {
		if c.Live() && !idleStateReleasable(c) {
			return IdleDecision{Hold: IdleHoldInTurn}
		}
	}
	withoutCheck := issue
	withoutCheck.CheckOpen = false
	checkOnly := !pods.InWorkflowNotLingering(withoutCheck, root, record.OutOfWorkflow)
	if checkOnly {
		for _, c := range view.Claims {
			if c.SuspensionHolds() {
				return IdleDecision{Hold: IdleHoldUnownedSuspensionHolds}
			}
		}
	}
	if decision := idleQuiet(view, now, idle); decision.Hold != IdleHoldNone {
		return decision
	}
	// A confirmation is not the clean read of every head that a pause stop requires.
	if view.PauseStopCovers() {
		view.Declined.Confirmation = pods.ReleaseConfirmation{}
	}
	if view.Declined.Stands(view, now) {
		return IdleDecision{Hold: declineHold(view.Declined)}
	}
	return IdleDecision{Release: true, Claims: claims}
}

// ActorIdle uses the same quiet-work facts as pod release. A retained actor
// needs neither an image check nor a workspace check, and may wait for people
// and production checks without keeping its compute.
func ActorIdle(view pods.IdleView, now time.Time, quiet time.Duration) IdleDecision {
	if !view.Found || view.Releasing || view.Paused || view.PauseHeld ||
		!pods.InWorkflowNotLingering(view.Standing(), view.RootStanding(), record.OutOfWorkflow) {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	claims := liveReleaseClaims(view)
	if len(claims) == 0 {
		return IdleDecision{Hold: IdleHoldNoLiveClaim}
	}
	for _, c := range view.Claims {
		if c.Live() && (supervise.IsPodRound(c.UpdateRound) || !idleStateReleasable(c)) {
			return IdleDecision{Hold: IdleHoldInTurn}
		}
	}
	if decision := idleQuiet(view, now, quiet); decision.Hold != IdleHoldNone {
		return decision
	}
	return IdleDecision{Release: true, Claims: claims}
}

func idleQuiet(view pods.IdleView, now time.Time, idle time.Duration) IdleDecision {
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
	open := IdleOpenSteps(view)
	for _, c := range view.Claims {
		if !c.Live() || c.WaitStanding || !idlePhaseOpen(view, open, c) || !record.PhaseOwed(c.ServingGeneration, view.Generation,
			c.ServingEntry, c.RowEntry, c.RowCompleted, c.MergeForwardHeld, c.MergedInMerging) {
			continue
		}
		if due := c.ActivityNextReminderAt; !due.IsZero() && !due.After(now) {
			return IdleDecision{Hold: IdleHoldReminder}
		}
	}
	since, ok := view.QuietSince()
	if !ok || now.Sub(since) < idle {
		return IdleDecision{Hold: IdleHoldNotIdle}
	}
	return IdleDecision{}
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
	if view.PauseHeld {
		return IdleDecision{Hold: IdleHoldPauseHeld}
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
	for _, c := range view.Claims {
		if c.SuspensionHolds() {
			return IdleDecision{Hold: IdleHoldUnownedSuspensionHolds}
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
	if view.PauseHeld && (!view.PauseUnused || slices.ContainsFunc(view.Claims, func(c pods.IdleClaim) bool { return c.UpdateRound != "" })) {
		return IdleDecision{Hold: IdleHoldUnownedPauseHeld}
	}
	for _, c := range view.Claims {
		if c.SuspensionHolds() {
			return IdleDecision{Hold: IdleHoldUnownedSuspensionHolds}
		}
	}
	if view.Waiting {
		return IdleDecision{Hold: IdleHoldUnownedDelivery}
	}
	if since, ok := view.QuietSince(); !ok || now.Sub(since) < idle {
		return IdleDecision{Hold: IdleHoldUnownedNotIdle}
	}
	if view.PauseStopCovers() {
		view.Declined.Confirmation = pods.ReleaseConfirmation{}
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

func IdleOpenSteps(view pods.IdleView) []record.RunningStep {
	return OpenStepsOf(record.IssueStanding(view.Issue, view.StepStanding))
}

func idlePhaseOpen(view pods.IdleView, open []record.RunningStep, c pods.IdleClaim) bool {
	if c.ServingGeneration != view.Generation || c.WorkTask == "" {
		return false
	}
	for _, step := range open {
		if step.Task == c.WorkTask && step.Role == c.WorkRole && step.Phase == c.WorkPhase {
			return true
		}
	}
	return false
}
