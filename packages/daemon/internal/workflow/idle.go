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

// IdleHold is why a pod was not released, or IdleHoldNone when it was. The
// daemon records the hold of every pod it keeps past the idle period, so the value is the
// vocabulary of that record and String is how it is written down.
type IdleHold int

const (
	// IdleHoldNone: nothing held the pod and it is released.
	IdleHoldNone IdleHold = iota
	// IdleHoldTreeNotLive: the issue or its tree root has left the workflow, or the root lingers,
	// and a close of the pod is still to come or still running (LeftPodClose). Such a pod is that
	// close's to stop, not a release's.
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
	// IdleHoldNotIdle: the pod did something inside the idle period, so the period has not passed.
	IdleHoldNotIdle
	// IdleHoldNoPod: the record holds no such issue under the daemon's own project, so there is
	// no pod of the workflow's to release at all: a record another project's daemon keeps of the
	// issue is none of this daemon's (store.readIdleView).
	IdleHoldNoPod
	// IdleHoldReleasing: a release of this pod is already in progress. It is the idle tick's own
	// word for "my release is already running", never a release that stopped short: a release
	// cancelled at one of its own rows records the hold of its cancel, IdleHoldOvertaken,
	// IdleHoldUnauthorized, IdleHoldPaused.
	IdleHoldReleasing
	// IdleHoldUnpushedWork: the close's check found a commit that no branch or tag on origin
	// holds, or a working-copy change, so the close was declined. The daemon pushes nothing for
	// a role: it tells the role once that the close waits for its push, and the pod stays until a
	// role starts a turn or a process again or the pod is replaced (pods.IdleDecline.Stands). A read
	// after such a turn that finds the same work tells nobody.
	IdleHoldUnpushedWork
	// IdleHoldWorkspaceUnread: the close's check could not read the issue's workspace, so it
	// could not show that the workspace holds nothing unpushed, and the close was declined. The
	// pod stays until a role of it starts a turn or a process again, the pod is replaced, or
	// pods.DeclineUnreadRetry has passed.
	IdleHoldWorkspaceUnread
	// IdleHoldOvertaken: the pod was given work after its release was marked — a claim of it was
	// started, or holds a process, at its
	// teardown — so that row cancelled the release
	// and the roles go on in the same pod. It is one hold wherever the release read it, because
	// it is one thing that happened (store.ReleaseCauseOvertaken).
	IdleHoldOvertaken
	// IdleHoldUnauthorized: the store withheld permission to tear down the pod. The issue
	// started verifying, its run moved on, it left the workflow, its tree lingers, or its
	// cleanup is reserved. The teardown cancelled the release (store.ReleaseCauseUnauthorized).
	IdleHoldUnauthorized

	// IdleHoldUnownedClaimLive: a claim of the pod is still live, so the pod is a role's to use.
	// This rule takes only a pod every claim of which has
	// stopped.
	IdleHoldUnownedClaimLive
	// IdleHoldUnownedNoClaim: the issue holds no claim at all, so there is no pod of its own
	// that any claim of it ever ran in.
	IdleHoldUnownedNoClaim
	// IdleHoldUnownedSandboxGone: the cluster holds no Sandbox for the issue, so the pod this
	// rule would release is already gone and nothing of it is reserved. The hold also means a
	// Sandbox that owns the issue's kept volume, kept Suspended by an earlier release, that runs
	// no pod: its volume waits for the issue's next pod, and there is no pod to release.
	IdleHoldUnownedSandboxGone
	// IdleHoldUnownedClaimProcess: a stopped claim of the pod still records a process in it
	// (pods.IdleClaim.HasProcess), so something the daemon started is still running there and a
	// deletion would take it with the pod.
	IdleHoldUnownedClaimProcess
	// IdleHoldUnownedDelivery: a task, notice, message or start waits for delivery to a role of
	// the pod, and the delivery is what brings a role back into it. A start that waits for its pod
	// is none, since the next pod serves it.
	IdleHoldUnownedDelivery
	// IdleHoldUnownedTreeNotLive: the issue or its tree root has left the workflow, or one of
	// them lingers. Such a pod is a close's to stop (IdleHoldTreeNotLive).
	IdleHoldUnownedTreeNotLive
	// IdleHoldUnownedReleasing: a release of this pod is already in progress, so this rule's own
	// release is already running on the lane.
	IdleHoldUnownedReleasing
	// IdleHoldUnownedNotIdle: the pod did something inside the quiet period, so the period has
	// not passed and the pod is not this rule's to take yet.
	IdleHoldUnownedNotIdle

	// IdleHoldPaused: the daemon's project is paused (pods.IdleView.Paused), and a pause starts
	// no release.
	IdleHoldPaused

	// IdleHoldUnownedUnpushedWork: the hold of a pod with no live claim whose disk a decline says
	// holds work that no branch or tag on origin holds
	// (pods.IdleDecline.HoldsUnpushedWork): the second rule's (UnownedPodRelease), and the close's
	// of a left pod with no live claim (LeftPodClose). No role runs in the pod to read it again, so
	// the decline on record is the one word the daemon has of that disk, and the pod stays with the
	// work until a claim of the issue is started or runs a turn and the launcher's read after it
	// finds the work gone, or the pod is replaced, or the issue or its tree closes or lingers.
	// The same hold keeps such a pod after the pod's launcher read its disk and found work there
	// (IdleDecision.Read), since that read records the same decline.
	IdleHoldUnownedUnpushedWork
	// IdleHoldUnownedWorkspaceUnread: the hold of a pod with no live claim whose launcher could not
	// read its workspace (IdleDecision.Read): the second rule's and the left pod close's, as
	// IdleHoldUnownedUnpushedWork is. A read that cannot be made cannot show the disk clean, so the
	// pod stays, and the pass asks no new read while the decline stands (pods.IdleDecline.Stands):
	// until a start of a claim of the issue, another pod, or pods.DeclineUnreadRetry.
	IdleHoldUnownedWorkspaceUnread

	// IdleHoldWorkspaceNoReader: no path of the pod can read the issue's workspace, so nothing can
	// show that it holds nothing unpushed, and the close was declined. The issue's
	// architect and the project's controller are told once for the pod, and no timer reads it
	// again: the same read of the same pod gets the same answer. The pod stays until a role of it
	// starts a turn or a process again, the pod is replaced, or a person confirms that its
	// workspace may go (pods.IdleDecline.Confirmed).
	IdleHoldWorkspaceNoReader
	// IdleHoldUnownedWorkspaceNoReader: IdleHoldWorkspaceNoReader for a pod with no live claim
	// (NoRoleDiskHold), where the act deletes the disk.
	IdleHoldUnownedWorkspaceNoReader

	// The issue keeps its pod while its close awaits verification, even with no live claim.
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

// String is the hold's recorded name.
func (h IdleHold) String() string {
	if name, ok := idleHoldNames[h]; ok {
		return name
	}
	return "unknown"
}

// IdleDecision is what one of the pod rules, UnownedPodRelease or LeftPodClose,
// decided about one pod: whether it is released, whether it is closed, the hold that kept it when
// it is neither, and the live claims, in the order the view read them.
// An unowned pod has no live claim, so UnownedPodRelease names none.
type IdleDecision struct {
	Release   bool
	Close     bool
	Hold      IdleHold
	Claims    []store.ReleasedClaim
	Read      bool
	HoldKinds []string
}

// Roles is the role each of the decision's claims holds (Claims), in the view's order,
// which the workspace check reads to find the claim it tells (checkOf, checkClaim) and the close
// records as its CloseRoles.
func (d IdleDecision) Roles() []claim.Role {
	roles := make([]claim.Role, len(d.Claims))
	for i, c := range d.Claims {
		roles[i] = c.Role
	}
	return roles
}

// TurnsOnKeptVolume is whether a decision UnownedPodRelease made with pods.IdleView.KeptVolume
// false is one the kept volume changes, so the daemon asks the runtime whether the issue's Sandbox
// keeps one and decides again: a release that reads the disk it deletes (Read), and a pod held
// because the read of that disk failed or no path can make it (IdleHoldUnownedWorkspaceUnread,
// IdleHoldUnownedWorkspaceNoReader). A kept volume the issue's next pod mounts is not deleted, so
// the release owes it no read and a failed read holds nothing (NoRoleDiskHold). No other decision
// turns on it.
func (d IdleDecision) TurnsOnKeptVolume() bool {
	return d.Read || d.Hold == IdleHoldUnownedWorkspaceUnread || d.Hold == IdleHoldUnownedWorkspaceNoReader
}

// LeftPodClose decides the pod of an issue the workflow has taken out: one whose issue or tree
// root has left the workflow, or lingers (pods.InWorkflowNotLingering is false). The rule is pure.
//
// Such a pod is a close's to stop, and in every shape but one that close is still to come or
// still running, so the rule keeps the pod for it (IdleHoldTreeNotLive). A tree that lingers is
// closed when its linger ends, by the linger's close of every member and the cleanup that takes
// their pods. A root out of the workflow that does not linger has had its tree's close already,
// or is a root the operator runs a tree under, whose claims and pod are the operator's
// (leaveUnderOperator).
//
// The one shape no close reaches again is a child that left the workflow while its tree runs on
// (leftUnderRunningTree): parked in backlog, icebox or triage, or closed as done, under a root
// still in the workflow. Its departure was its one close (leave): it closed each of
// its claims and deleted its Sandbox with the pod and the disk (record.IssueSuspend), and nothing
// of its running tree closes it again. A claim that runs there after that close runs in a pod
// built again for it, because an operator's task to a claim, an
// operator's retry and the controller's fresh session each start a claim without reading its
// issue's standing (the api's deliverEvent, machineRetry and freshSession). Once its
// turns end nothing stops it. Held as IdleHoldTreeNotLive, that pod stood for as long as its
// issue did, and every pass recorded a close that was not coming.
//
// So that pod is decided by what still works in it, and where nothing does the
// rule finishes the close the departure made (IdleDecision.Close): the issue's Sandbox
// goes with its pod and its disk. The pod is kept, and the first of these that holds is the hold
// reported, while:
//
//   - a role stop of the issue is still queued (pods.IdleView.RoleStopQueued): a close
//     is stopping its roles now (IdleHoldTreeNotLive);
//   - a look of the issue's production check is open (pods.IdleView.CheckLookOpen): its report
//     or its bound ends that active ownership (IdleHoldTreeNotLive);
//   - a retro after the issue's close is open (pods.IdleView.RetroHolds): the retro's agent works
//     in the pod, and the retro's end stops it and deletes the Sandbox (the workflow's
//     finishRetroAfterClose) (IdleHoldTreeNotLive);
//   - no claim is live and the issue's Sandbox suspension is still queued
//     (pods.IdleView.IssueSuspendQueued): the close is taking the pod now (IdleHoldTreeNotLive).
//     Beside a live claim a queued suspension is no close under way: it waits for that claim to
//     stop (store.IssueSuspension), and nothing but this rule will stop it;
//   - the project is paused (IdleHoldPaused);
//   - a live claim is in a turn, starting or stopping (IdleHoldInTurn);
//   - a stopped claim still records a process, which the suspension would wait on for as long as
//     it stands (IdleHoldUnownedClaimProcess);
//   - a task, notice, message or start waits for delivery to a role of the pod (IdleHoldDelivery);
//   - a live role's session has reported nothing since its last turn, or reported background
//     work of its own running (IdleHoldUnreported, IdleHoldBackgroundWork);
//   - the pod did something inside the idle period (IdleHoldNotIdle);
//   - a live claim stands and a decline stands (pods.IdleDecline.Stands):
//     the last read of the workspace found work that origin does not hold, could not read it, or
//     found no path of the pod that can read it (IdleHoldUnpushedWork, IdleHoldWorkspaceUnread,
//     IdleHoldWorkspaceNoReader);
//   - no claim is live and a decline says the disk of this pod holds work that origin does not hold
//     (pods.IdleDecline.HoldsUnpushedWork): a role read through left
//     that work, and its claim then stopped, or the pod's launcher read it. The pod is kept as the
//     release of a pod no claim owns keeps such a pod (IdleHoldUnownedUnpushedWork), and so is a
//     pod whose launcher could not read its disk, or that no path can read, while that decline
//     stands (IdleHoldUnownedWorkspaceUnread, IdleHoldUnownedWorkspaceNoReader, NoRoleDiskHold).
//
// A close deletes a disk, so it reads that disk first. With a live claim
// the decision carries the live claims (Claims), and the daemon queues the workspace check alone
// (record.IssueWorkspaceCheck, CloseRoles), which reads through one of them and queues the stops
// and the suspension only where it finds nothing that origin does not hold
// (LeftPodCloseAfterCheck). With no live claim no role runs to read through, so the decision is
// Read: the check is the pod's launcher's (record.IssueWorkspaceCheck, Launcher and Close), and
// its clean read queues the suspension alone, fenced on the turn start the pass read (R6 of
// #5285). A read that finds work, or that fails, records a decline instead, and
// the pod stays with its work. While that check waits on the lane, the pod is held as this
// daemon's own act under way (IdleHoldReleasing, pods.IdleView.WorkspaceCheckQueued), which no
// record counts.
//
// It reads nothing of the image, the plugin contract, an update round or a person's wait: this
// close brings no pod back. The issue's
// next run, a todo that re-enters it, builds its pod afresh.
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

// NoRoleDiskHold is the hold the decline on record puts on a pod in which no role process runs,
// and IdleHoldNone where it puts none: the release of a pod no claim owns and the close of a left
// pod with no live claim read it before they ask the pod's launcher for a read of their own. A
// decline that says this pod's disk holds work keeps the pod (pods.IdleDecline.HoldsUnpushedWork,
// IdleHoldUnownedUnpushedWork), whether or not the act deletes the disk. Where it does, a decline
// whose read failed keeps it while that decline stands (pods.IdleDecline.Stands,
// IdleHoldUnownedWorkspaceUnread), so a launcher that cannot read is asked again only after a
// start, another pod or pods.DeclineUnreadRetry, and not at every pass; and so does a decline of a
// pod no path can read (IdleHoldUnownedWorkspaceNoReader), which no timer ends: only a start,
// another pod or a person's confirmation (pods.IdleDecline.Confirmed). The act deletes the disk
// unless the issue's Sandbox keeps a volume the issue's next pod mounts (pods.IdleView.KeptVolume),
// which only the release of a pod no claim owns keeps and reads: a close deletes the Sandbox with
// any volume it holds, and its view never carries it.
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

// LeftPodCloseAfterCheck decides, once the close's workspace check has read the workspace and found
// nothing that origin does not hold, whether the close still stops the pod's roles and suspends its
// Sandbox (internal/daemon's checkLeftPodWorkspace). turnStart is the newest turn start of the
// issue's claims in the view the pass queued the check from (record.IssueWorkspaceCheck.TurnStart,
// pods.IdleView.NewestTurnStart). It reads every conjunct of LeftPodClose but three: the check is
// the one queued, the quiet period was read when the check was queued, and the read it made is
// newer than any decline on record. A claim of the issue that started a turn after turnStart may
// have made work the read did not see: a turn that starts before the read and ends while it runs
// commits after the read's snapshot, and the read's own moment does not show it. So the close waits
// for the next pass and its next read (IdleHoldNotIdle). A turn that starts after this decision
// holds the close's stop of its role instead (record.SuperviseRequest.TurnStart).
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

// UnownedPodRelease decides whether an issue's pod may be released because no claim of the issue
// can use it. It exists
// because an issue every claim of which has failed or had its session ended still holds
// its Kubernetes pod and the pod's reservation (2 CPU and 8 GiB at the defaults), with nobody in
// it: a claim in any of those states runs no process (pods.IdleClaim.Live), so no role is
// in that pod and none is coming back to it on its own. Nothing else takes such a pod back, and
// it stands for as long as the record holds the issue.
//
// It is pure, and it reads no image, no turn and no
// reminder. Each of those is a fact about a live role — the image of the pod a live role works
// in, the turn a process is in, the reminder armed in a phase worker's session — and this rule
// acts only where there is no live role to have one.
//
// The pod is released only when all of these hold, and the first that does not is the hold the
// decision reports:
//
//   - the record holds the issue and at least one claim of it. An issue the record does not
//     hold, or one no claim of which ever ran, has no pod of this workflow's to take back
//     (IdleHoldUnownedNoClaim);
//
//   - no claim of the issue is live. A live claim is a role the pod is there for, so
//     this rule leaves it alone (IdleHoldUnownedClaimLive);
//
//   - no release of this Sandbox is already under way, which is this rule's own release already
//     running on the lane (IdleHoldUnownedReleasing);
//
//   - the issue and its tree are the workflow's: neither the issue nor its root has left the
//     workflow, and neither lingers (pods.InWorkflowNotLingering). A pod in that state is a
//     close's to stop (IdleHoldUnownedTreeNotLive);
//
//   - the runtime holds the issue's Sandbox. Where it does not, the pod this rule would release
//     is already gone and nothing of it is reserved (IdleHoldUnownedSandboxGone);
//
//   - no claim records a process (pods.IdleClaim.HasProcess). A stopped claim that still records
//     a locator is one the teardown's own fence refuses (claimMayRun in internal/store/claims.go,
//     read through issueStopFences), so a release marked for such an issue could never finish:
//     the mark would stand while the teardown waited for a process nothing is going to stop;
//
//   - nothing waits for delivery to a role of the issue. A start queued for a stopped claim is
//     the one delivery such an issue carries, and it is what brings a role back into this pod; a
//     release taken under it would leave that start to find its pod gone and to provision the
//     workspace afresh (IdleHoldUnownedDelivery). A worker start that waits for an admission slot
//     its issue does not hold is not counted (pods.IdleView.Waiting): the issue waits in the
//     admission line, which can take days, and when the slot comes the start provisions the
//     workspace afresh from origin, as it would after any release. The release reads the disk
//     before it deletes it, so no work that origin lacks goes with it (Read);
//
//   - the pod has recorded nothing for the whole idle period, read as the newest write to any
//     claim row of the issue (view.QuietSince) (IdleHoldUnownedNotIdle);
//
//   - no decline says the disk of this pod holds work that no branch
//     or tag on origin holds (pods.IdleDecline.HoldsUnpushedWork): the last read that could read
//     the workspace found such work, the pod is the one that read was made in, and no claim of
//     the issue was started or ran a turn since that read. A failed read after it keeps that work.
//     A role whose claims all stopped after such a decline — relaunches that ran out, say — left
//     that work on this disk, and the release would delete it (IdleHoldUnownedUnpushedWork). A
//     start or a turn since the read ends the hold, since the role can have pushed the work, and
//     the release then reads the disk again before it deletes it (Read);
//
//   - where the release deletes the disk, no decline whose read failed stands
//     (IdleHoldUnownedWorkspaceUnread, NoRoleDiskHold): the pod's launcher could not read the disk,
//     so nothing shows it clean, and it is asked again only after a start, another pod or
//     pods.DeclineUnreadRetry; nor a decline of a pod no path can read
//     (IdleHoldUnownedWorkspaceNoReader), which only a start, another pod or a person's
//     confirmation ends (pods.IdleDecline.Confirmed);
//
//   - the daemon's project is not paused (pods.IdleView.Paused). The release's own transaction
//     marks no release while the project is paused (store.Store.ReleaseIdleIssue, decision 12 of
//     dispatch://INFRA-3759), so a pod this rule would otherwise release is kept, and the hold
//     says what kept it (IdleHoldPaused);
//
//   - the issue is not verifying (IdleHoldVerifying). The pod stays even though no live claim
//     owns it.
//
// The quiet conjunct comes before the verifying, disk and pause holds, so a pass records those
// holds only for a pod that has stood past the idle period. A verifying hold does not hide
// a workspace problem or a pause that already keeps the pod.
//
// The decision names no roles. There is no live claim, so the release this answers
// changes no claim at all: it takes the Sandbox, the pod and the disk, and every path that starts
// a claim of the issue again builds all three afresh. It deletes that disk only after a read shows
// it clean (R6 of #5285): the release is Read, and its first row has the pod's
// launcher read the workspace (record.IssueWorkspaceCheck.Launcher). Where the issue's Sandbox
// keeps a volume the issue's next pod mounts (pods.IdleView.KeptVolume), the release keeps that
// Sandbox and its volume, so it deletes no disk and reads nothing.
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
