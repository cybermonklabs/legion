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

// IdleHold is why the close of a left pod kept the pod, or why a historical release stopped
// short, and IdleHoldNone when nothing held it. The daemon records the hold of every pod it keeps
// past the quiet grace, so the value is the vocabulary of that record and String is how it is
// written down.
type IdleHold int

const (
	// IdleHoldNone: nothing held the pod.
	IdleHoldNone IdleHold = iota
	// IdleHoldTreeNotLive: the issue or its tree root has left the workflow, or the root lingers,
	// and a close of the pod is still to come or still running (LeftPodClose). Such a pod is that
	// close's to stop.
	IdleHoldTreeNotLive
	// IdleHoldInTurn: a claim of the pod has a process in a turn, starting or stopping, or one
	// whose launch is not yet known.
	IdleHoldInTurn
	// IdleHoldDelivery: a task, notice, message or start waits for delivery to a role of the pod;
	// a start that waits for its pod, built before its role or unable to adopt its task's branch,
	// is none (pods.StartWaitsForPodSQL).
	IdleHoldDelivery
	// IdleHoldBackgroundWork: a live role's session reported background work of its own running.
	IdleHoldBackgroundWork
	// IdleHoldUnreported: a live role's session has reported nothing, or last reported before its
	// own last turn, so nothing says what it is doing now.
	IdleHoldUnreported
	// IdleHoldNotIdle: the pod did something inside the quiet grace, so the grace has not passed.
	IdleHoldNotIdle
	// IdleHoldNoPod: the record holds no such issue under the daemon's own project, so there is
	// no pod of the workflow's to close at all: a record another project's daemon keeps of the
	// issue is none of this daemon's (store.readIdleView).
	IdleHoldNoPod
	// IdleHoldReleasing: this daemon's own act on the pod is already under way, a historical
	// release's mark or the close's workspace check on the lane, so no second one starts behind
	// it.
	IdleHoldReleasing
	// IdleHoldUnpushedWork: the workspace check read the issue's workspace through a live role and
	// found a commit on a working copy or a local bookmark that no branch or tag on origin holds,
	// or a working-copy change, so the close was declined and the pod stays with the work in it.
	// The daemon pushes nothing for a role: it tells the role once that the close waits for its
	// push, and the pod stays until a role of it starts a turn or a process again or the pod is
	// replaced (pods.IdleDecline.Stands). A read after such a turn that finds the same work tells
	// nobody.
	IdleHoldUnpushedWork
	// IdleHoldWorkspaceUnread: the workspace check could not read the issue's workspace, so it
	// could not show that the workspace holds nothing unpushed, and the close was declined. The pod
	// stays until a role of it starts a turn or a process again, the pod is replaced, or
	// pods.DeclineUnreadRetry has passed.
	IdleHoldWorkspaceUnread
	// IdleHoldOvertaken: the pod was given work after a historical release was marked, so a row of
	// that release cancelled it and the roles go on in the same pod (store.ReleaseCauseOvertaken).
	IdleHoldOvertaken
	// IdleHoldUnauthorized: the store no longer authorized a historical release's teardown when it
	// asked — the run the release was taken against has moved on, the issue has left the
	// workflow, its tree lingers or its cleanup is reserved — so the teardown cancelled the release
	// instead of deleting the pod (store.ReleaseCauseUnauthorized).
	IdleHoldUnauthorized
	// IdleHoldUnownedClaimProcess: a stopped claim of the pod still records a process in it
	// (pods.IdleClaim.HasProcess), so something the daemon started is still running there and a
	// deletion would take it with the pod.
	IdleHoldUnownedClaimProcess
	// IdleHoldUnownedSuspensionHolds: a suspension that the operator or the controller holds over
	// an agent of the pod (pods.IdleClaim.SuspensionHolds, read from supervise's
	// SuspendSource.Holds), which no daemon rule undoes, and whose holder's resume brings that role
	// back into this pod. Its recorded name stays `unowned_operator_suspended`: a hold record holds
	// the hold's name and nothing else (idleHoldNames), the records already written carry this
	// one, and a deployment reads the hold by it (docs/kubernetes.md), so a new name would read one
	// hold as two.
	IdleHoldUnownedSuspensionHolds
	// IdleHoldPaused: the daemon's project is paused (pods.IdleView.Paused), and a pause closes
	// no pod; the daemon records it too for a historical release a pause cancelled at its
	// workspace check (releaseHold in internal/daemon).
	IdleHoldPaused
	// IdleHoldPauseHeld: a pause's hold stands on the pod (pods.IdleView.PauseHeld).
	IdleHoldPauseHeld
	// IdleHoldUnownedUnpushedWork: the hold of a left pod with no live claim whose disk a decline
	// says holds work that no branch or tag on origin holds (pods.IdleDecline.HoldsUnpushedWork).
	// No role runs in the pod to read it again, so the decline on record is the one word the daemon
	// has of that disk, and the pod stays with the work until a claim of the issue is started or
	// runs a turn and the launcher's read after it finds the work gone, or the pod is replaced, or
	// the issue or its tree closes or lingers. The same hold keeps such a pod after the pod's
	// launcher read its disk and found work there (IdleDecision.Read), since that read records the
	// same decline.
	IdleHoldUnownedUnpushedWork
	// IdleHoldUnownedWorkspaceUnread: the hold of a left pod with no live claim whose launcher
	// could not read its workspace (IdleDecision.Read). A read that cannot be made cannot show the
	// disk clean, so the pod stays, and the pass asks no new read while the decline stands
	// (pods.IdleDecline.Stands): until a start of a claim of the issue, another pod, or
	// pods.DeclineUnreadRetry.
	IdleHoldUnownedWorkspaceUnread
	// IdleHoldWorkspaceNoReader: no path of the pod can read the issue's workspace — no role shim
	// answers the read and no launcher makes it (runtime.ErrNoWorkspaceReader) — so nothing can
	// show that it holds nothing unpushed, and the close was declined. The issue's architect and the
	// project's controller are told once for the pod, and no timer reads it again: the same read of
	// the same pod gets the same answer. The pod stays until a role of it starts a turn or a process
	// again, the pod is replaced, or a person confirms that its workspace may go
	// (pods.IdleDecline.Confirmed).
	IdleHoldWorkspaceNoReader
	// IdleHoldUnownedWorkspaceNoReader: IdleHoldWorkspaceNoReader for a pod with no live claim
	// (NoRoleDiskHold), where the close deletes the disk.
	IdleHoldUnownedWorkspaceNoReader
)

var idleHoldNames = map[IdleHold]string{
	IdleHoldNone:                     "none",
	IdleHoldTreeNotLive:              "tree_not_live",
	IdleHoldInTurn:                   "in_turn",
	IdleHoldDelivery:                 "delivery_waiting",
	IdleHoldBackgroundWork:           "background_work",
	IdleHoldUnreported:               "unreported",
	IdleHoldNotIdle:                  "not_idle",
	IdleHoldNoPod:                    "no_pod",
	IdleHoldReleasing:                "releasing",
	IdleHoldUnpushedWork:             pods.DeclineUnpushedWork,
	IdleHoldWorkspaceUnread:          pods.DeclineWorkspaceUnread,
	IdleHoldOvertaken:                "overtaken",
	IdleHoldUnauthorized:             "unauthorized",
	IdleHoldUnownedClaimProcess:      "unowned_claim_process",
	IdleHoldUnownedSuspensionHolds:   "unowned_operator_suspended",
	IdleHoldPaused:                   "paused",
	IdleHoldPauseHeld:                "pause_held",
	IdleHoldUnownedUnpushedWork:      "unowned_unpushed_work",
	IdleHoldUnownedWorkspaceUnread:   "unowned_workspace_unread",
	IdleHoldWorkspaceNoReader:        pods.DeclineWorkspaceNoReader,
	IdleHoldUnownedWorkspaceNoReader: "unowned_workspace_no_reader",
}

// String is the hold's recorded name, which a reader of the daemon's release records reads.
func (h IdleHold) String() string {
	if name, ok := idleHoldNames[h]; ok {
		return name
	}
	return "unknown"
}

// IdleDecision is what LeftPodClose or LeftPodCloseAfterCheck decided about one pod: whether it
// is closed, the hold that kept it when it is not, and the live claims the close suspends.
type IdleDecision struct {
	// Close is the decision to finish the close of an issue the workflow has taken out: each live
	// claim of its pod, named in Claims, is suspended for the daemon, as the issue's departure
	// suspended it, but the worker of a pending production check, which is suspended `released`
	// (checkOnlyPod), and the issue's Sandbox goes with its pod and its disk (record.IssueSuspend).
	Close bool
	Hold  IdleHold
	// Claims is the live claims the close suspends, each by its token beside the role it holds
	// (store.ReleasedClaim), in the order the view read them, so a role that holds two claims — a
	// numbered agent `<role>-<n>` of it beside the role's own claim (record.WorkerClaim) — has an
	// entry for each, and each stop names its own claim (record.SuperviseClaimNamed).
	Claims []store.ReleasedClaim
	// Read is a close of a pod in which no role process runs, whose disk the close deletes and no
	// read has shown clean: the daemon has the pod's launcher read the workspace first
	// (runtime.PodWorkspaceReader, record.IssueWorkspaceCheck.Launcher), and deletes the disk only
	// where that read finds nothing that origin does not hold.
	Read bool
	// HoldKinds names the hold more closely for the one hold that has more to say:
	// IdleHoldBackgroundWork carries the kinds the held session reported (`subagent`,
	// `async-job`, `claude-background-task`), which is what tells an operator reading the hold
	// whether a pod is kept by a subagent or by a background job. Every other hold leaves it nil.
	HoldKinds []string
}

// Roles is the role each of the decision's suspended claims holds (Claims), in the view's order,
// which the workspace check reads to find the claim it tells (checkOf, checkClaim) and the close
// records as its CloseRoles.
func (d IdleDecision) Roles() []claim.Role {
	roles := make([]claim.Role, len(d.Claims))
	for i, c := range d.Claims {
		roles[i] = c.Role
	}
	return roles
}

// LeftPodClose decides the pod of a child that left the workflow while its tree runs on
// (leftUnderRunningTree): parked in backlog, icebox or triage, or closed as done, under a root
// still in the workflow. Its departure was its one close: it suspended or closed each of its
// claims and deleted its Sandbox with the pod and the disk (record.IssueSuspend), and nothing of
// its running tree closes it again. A claim that runs there after that close runs in a pod built
// again for it, because an operator's resume, task or retry and the controller's fresh session
// each start a claim without reading its issue's standing. It decides as well the pod of a closed
// issue that only a pending production check keeps (checkOnlyPod), whose close spared the checking
// role: that pod is closed between looks as a left pod is, and the daemon suspends the check's own
// worker claim `released`, with no release record, so a message to it starts the same session in a
// new pod (internal/daemon's suspend op, CheckWakeOf). And it decides the pod of a closed root that
// does not linger once the last check of its run has closed (checkedRootPod). The daemon's
// lifecycle pass hands it every such pod with a claim, live or stopped (store.LeftPods).
//
// The pod is decided by what still works in it, and where nothing does the rule finishes the close
// the departure made (IdleDecision.Close). The pod is kept, and the first of these that holds is
// the hold reported, while:
//
//   - another close of it is under way or still to come: a role stop of the issue is queued, a
//     look of its production check or a retro after its close is open, or no claim is live and
//     its Sandbox suspension is queued (IdleHoldTreeNotLive);
//   - the project is paused, or a pause holds the pod (IdleHoldPaused, IdleHoldPauseHeld);
//   - a live claim is in a turn, starting or stopping (IdleHoldInTurn);
//   - a stopped claim still records a process, or a suspension that holds, the operator's or the
//     controller's, is over a claim (IdleHoldUnownedClaimProcess, IdleHoldUnownedSuspensionHolds);
//   - a task, notice, message or start waits for delivery to a role of the pod (IdleHoldDelivery);
//   - a live role's session has reported nothing since its last turn, or reported background
//     work of its own running (IdleHoldUnreported, IdleHoldBackgroundWork);
//   - the pod did something inside the quiet grace, idle (IdleHoldNotIdle);
//   - a decline of the workspace check stands (declineHold, NoRoleDiskHold).
//
// A close deletes a disk, so it reads that disk first. With a live claim the decision names the
// live roles, and the daemon queues the workspace check alone (record.IssueWorkspaceCheck,
// CloseRoles), which reads through one of them and queues the stops and the suspension only where
// it finds nothing that origin does not hold (LeftPodCloseAfterCheck). With no live claim no role
// runs to read through, so the decision is Read: the check is the pod's launcher's. While that
// check waits on the lane, the pod is held as this daemon's own act under way (IdleHoldReleasing,
// pods.IdleView.WorkspaceCheckQueued), which no record counts.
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

// declineHold is the hold a standing decline of a pod with a live claim puts on it, named by the
// decline's reason (LeftPodClose).
func declineHold(declined pods.IdleDecline) IdleHold {
	switch declined.Reason {
	case pods.DeclineWorkspaceUnread:
		return IdleHoldWorkspaceUnread
	case pods.DeclineWorkspaceNoReader:
		return IdleHoldWorkspaceNoReader
	}
	return IdleHoldUnpushedWork
}

// NoRoleDiskHold is the hold the decline on record puts on a pod in which no role process runs,
// and IdleHoldNone where it puts none: the close of a left pod with no live claim reads it before
// it asks the pod's launcher for a read of its own. A decline that says this pod's disk holds work
// keeps the pod (pods.IdleDecline.HoldsUnpushedWork, IdleHoldUnownedUnpushedWork). A decline whose
// read failed keeps it while that decline stands (pods.IdleDecline.Stands,
// IdleHoldUnownedWorkspaceUnread), so a launcher that cannot read is asked again only after a
// start, another pod or pods.DeclineUnreadRetry, and not at every pass; and so does a decline of a
// pod no path can read (IdleHoldUnownedWorkspaceNoReader), which no timer ends: only a start,
// another pod or a person's confirmation (pods.IdleDecline.Confirmed). The close deletes the
// Sandbox with any volume it holds, so every such decline holds the disk.
func NoRoleDiskHold(view pods.IdleView, now time.Time) IdleHold {
	if view.Declined.HoldsUnpushedWork(view) {
		return IdleHoldUnownedUnpushedWork
	}
	if !view.Declined.Stands(view, now) {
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

// LeftPodCloseAfterCheck decides, once the close's workspace check has read the workspace and found
// nothing that origin does not hold, whether the close still stops the pod's roles and suspends its
// Sandbox (internal/daemon's checkLeftPodWorkspace). turnStart is the newest turn start of the
// issue's claims in the view the pass queued the check from (record.IssueWorkspaceCheck.TurnStart,
// pods.IdleView.NewestTurnStart). It reads every conjunct of LeftPodClose but three: the check is
// the one queued, the quiet period was read when the check was queued, and the read it made is
// newer than any decline on record. A claim of the issue that started a turn after turnStart may
// have made work the read did not see: a turn that starts before the read and ends while it runs
// commits after the read's snapshot, and the read's own moment does not show it. So the close waits
// for the next pass and its next read (IdleHoldNotIdle), as a release's role stop is cancelled by a
// turn after its mark. A turn that starts after this decision holds the close's stop of its role
// instead (record.SuperviseRequest.TurnStart).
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

// leftPodStops is LeftPodClose's conjuncts on what works in the pod, in its order, and the live
// roles of a close none of them holds.
func leftPodStops(view pods.IdleView) IdleDecision {
	if !view.Found {
		return IdleDecision{Hold: IdleHoldNoPod}
	}
	if view.Releasing {
		return IdleDecision{Hold: IdleHoldReleasing}
	}
	if !leftUnderRunningTree(view) && !checkOnlyPod(view) && !checkedRootPod(view) || view.RoleStopQueued || view.CheckLookOpen || view.RetroHolds {
		return IdleDecision{Hold: IdleHoldTreeNotLive}
	}
	var claims []store.ReleasedClaim
	for _, c := range view.Claims {
		if c.Live() {
			claims = append(claims, store.ReleasedClaim{Token: c.Token, Role: c.Role})
		}
	}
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

// leftUnderRunningTree is whether the pod's issue is a child that left the workflow while its tree
// runs on: its phase done and its status one that takes it out of the workflow, neither it nor its
// root lingering, and its root in the workflow. It is the shape in which store.IssueSuspension
// authorizes a child's close, so the suspension LeftPodClose decides is one that acts.
func leftUnderRunningTree(view pods.IdleView) bool {
	return !view.IsRoot() && view.Phase == phase.Done && record.OutOfWorkflow(view.Status) &&
		view.LingerUntil == nil && view.Root.LingerUntil == nil &&
		view.RootStanding().InWorkflow(record.OutOfWorkflow)
}

// checkOnlyPod is whether the pod's issue is closed — done, a root or a child under any tree —
// and only a pending production check keeps its pod the workflow's: a check of the issue is open
// (pods.IdleView.CheckOpen), no look of one is open, and no retro after the close uses the pod.
// The close spared the checking role for that check, and the pod is the lifecycle pass's between
// looks, so it is not held for the check's whole bound. An issue in verifying is still in the
// workflow and keeps its pod. It is a shape in which store.IssueSuspension authorizes a left pod's
// close too.
func checkOnlyPod(view pods.IdleView) bool {
	return view.CheckOpen && !view.CheckLookOpen && !view.RetroHolds &&
		view.Phase == phase.Done && record.OutOfWorkflow(view.Status)
}

// checkedRootPod is whether the pod's issue is a closed root that does not linger, whose current
// run a production check was opened for (pods.IdleView.CheckedThisRun), with no check of it open
// and no retro after the close using the pod. The close of its last check stopped the checking role
// (checkClosed), and the Sandbox suspension that close queued acts on a root only while its tree
// lingers (store.IssueSuspension), so nothing else takes the pod. A closed root no check of this
// run was opened for is no such pod: nothing of its run spared the pod, which an operator's tree
// under the root's key can hold (leaveUnderOperator). It is a shape in which store.IssueSuspension
// authorizes a left pod's close, which carries its turn start.
func checkedRootPod(view pods.IdleView) bool {
	return view.CheckedThisRun && !view.CheckOpen && !view.RetroHolds && view.IsRoot() && view.LingerUntil == nil &&
		view.Phase == phase.Done && record.OutOfWorkflow(view.Status)
}

// idleStateReleasable is whether a live claim's state is one a release may suspend: an agent that
// finished booting and is waiting for work (ready), or one that finished a turn (idle). Every
// other live state is a process in a turn, one starting, or one whose launch is not yet known.
func idleStateReleasable(c pods.IdleClaim) bool {
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		return true
	}
	return false
}

// IdleOpenSteps is the steps of view's issue that take work (OpenStepsOf of the running steps the
// view reads with the issue, pods.StepStanding, read as the issue's own record reads them,
// record.IssueStanding).
func IdleOpenSteps(view pods.IdleView) []record.RunningStep {
	return OpenStepsOf(record.IssueStanding(view.Issue, view.StepStanding))
}
