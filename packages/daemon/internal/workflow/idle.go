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

// IdleHold is why a pod the idle rule read was not released, or IdleHoldNone when it was. The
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
	// IdleHoldAwaitingPerson: the pod is a root's, and the root waits on an answer a person has
	// not given. Its children's pods are not held by it.
	IdleHoldAwaitingPerson
	// IdleHoldImage: the runtime could not read the pod's image (runtime.PodImageUnread), so
	// nothing says which pod a release would take. A pod on another image is not held for it.
	IdleHoldImage
	// IdleHoldRepository: the pod was built from a repository the issue's record no longer
	// holds, because Dispatch moved the issue and the daemon's record followed it
	// (record.Store.CorrectIssueRepository). Such a pod is a replacement's to take and never a
	// release's: every role in it works a clone of the repository the issue has left, and the
	// update round replaces it with a pod of the repository the record holds, since that drift
	// breaks the pod (runtime.DriftRepository).
	IdleHoldRepository
	// IdleHoldUpdateRound: an update round of the pod is open on a live claim of it, so the pod
	// is already being replaced and the replacement is waiting for its workers to do the steps of
	// the update message (supervise.UpdateTask).
	IdleHoldUpdateRound
	// IdleHoldInTurn: a claim of the pod has a process in a turn, starting or stopping, or one
	// whose launch is not yet known.
	IdleHoldInTurn
	// IdleHoldCheckLookOpen: a look of the production check of an issue that waits in verifying
	// is open (pods.IdleView.CheckLookOpen). The look runs in the checking role's session until
	// its report or its bound, whether or not a turn of it is running, so the pod is kept for it.
	IdleHoldCheckLookOpen
	// IdleHoldDelivery: a task, notice, message or start waits for delivery to a role of the pod;
	// a start that waits for its pod, built before its role or unable to adopt its task's branch,
	// is none (pods.StartWaitsForPodSQL).
	IdleHoldDelivery
	// IdleHoldBackgroundWork: a live role's session reported background work of its own running.
	IdleHoldBackgroundWork
	// IdleHoldUnreported: a live role's session has reported nothing, or last reported before its
	// own last turn, so nothing says what it is doing now.
	IdleHoldUnreported
	// IdleHoldReminder: a live phase worker whose phase is open and that owes that phase, by the
	// owed answer's rule (record.PhaseOwed), has a phase reminder due inside the idle period,
	// which is a turn due. A claim that owes nothing holds no pod on its reminder: no reminder
	// comes to it, since its timer asks the owed route and sends nothing on that answer, and the
	// silence sweep does not nudge a role whose completion stands (PhaseWorkerOwedTurn), so a
	// wake such a claim reported would hold its pod until the issue left the phase.
	IdleHoldReminder
	// IdleHoldNotIdle: the pod did something inside the idle period, so the period has not passed.
	IdleHoldNotIdle
	// IdleHoldNoPod: the record holds no such issue under the daemon's own project, so there is
	// no pod of the workflow's to release at all: a record another project's daemon keeps of the
	// issue is none of this daemon's (store.readIdleView). An issue the record does hold whose
	// claims have all stopped is IdleHoldNoLiveClaim instead: a pod stands there, and this rule
	// is simply not the one that decides it.
	IdleHoldNoPod
	// IdleHoldReleasing: a release of this pod is already in progress. It is the idle tick's own
	// word for "my release is already running", never a release that stopped short: a release
	// cancelled at one of its own rows records IdleHoldOvertaken or IdleHoldUnauthorized.
	IdleHoldReleasing
	// IdleHoldUnpushedWork: the release's check read the issue's workspace and found a commit on a
	// working copy or a local bookmark that no branch or tag on origin holds, or a working-copy
	// change, so the release was declined and the pod stays with the work in it. The daemon pushes
	// nothing for a role: it tells the role once that the release waits for its push, and the pod
	// stays until a role of it starts a turn or a process again or the pod is replaced
	// (pods.IdleDecline.Stands). A read after such a turn that finds the same work tells nobody.
	IdleHoldUnpushedWork
	// IdleHoldWorkspaceUnread: the release's check could not read the issue's workspace, so it
	// could not show that the workspace holds nothing unpushed, and the release was declined. The
	// pod stays until a role of it starts a turn or a process again, the pod is replaced, or
	// pods.DeclineUnreadRetry has passed.
	IdleHoldWorkspaceUnread
	// IdleHoldOvertaken: the pod was given work after its release was marked — a claim of it was
	// started or resumed, or holds a process, at any of the release's role stops or at its
	// teardown, or, at the first of the stops, before any role process was stopped, a task,
	// notice, message or start reached a role of the pod, a start that waits for its pod excepted
	// — so that row cancelled the release
	// and the roles go on in the same pod. It is one hold wherever the release read it, because
	// it is one thing that happened (store.ReleaseCauseOvertaken).
	IdleHoldOvertaken
	// IdleHoldUnauthorized: the store no longer authorized the teardown when it asked — the run
	// the release was taken against has moved on, the issue has left the workflow, its tree
	// lingers or its cleanup is reserved — so the teardown cancelled the release instead of
	// deleting the pod (store.ReleaseCauseUnauthorized).
	IdleHoldUnauthorized
	// IdleHoldNoLiveClaim: the record holds the issue, and every claim of it has failed, been
	// retired or been suspended, so this rule finds no live role to read the workspace through and no
	// claim to suspend. The pod stands all the same, with nobody in it: that is the state the
	// second rule acts on (UnownedPodRelease), which is why it is a hold of its own rather than
	// IdleHoldNoPod, whose name says there is no pod.
	IdleHoldNoLiveClaim

	// The nine holds below are the second rule's, the release of a pod no claim owns
	// (UnownedPodRelease). Every one of their names carries the unowned_ prefix because a hold
	// record holds the hold's name and nothing else, and a reader of one must be able to tell
	// which of the two rules kept the pod. The close of a pod whose issue left the workflow
	// (LeftPodClose) answers two of them, unowned_claim_process and unowned_operator_suspended,
	// for the same two states of a stopped claim, which keep that pod for the same reasons. The
	// idle rule answers unowned_operator_suspended too, for a pod that only an open production
	// check keeps the release's (IdleRelease), which that close would otherwise have decided.

	// IdleHoldUnownedClaimLive: a claim of the pod is still live, so the pod is a role's to use
	// and the idle rule's to decide. This rule takes only a pod every claim of which has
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
	// IdleHoldUnownedSuspensionHolds: a suspension that the operator or the controller holds over
	// an agent of the pod (pods.IdleClaim.SuspensionHolds, read from
	// supervise's SuspendSource.Holds), which no daemon rule undoes, and whose holder's resume
	// brings that role back into this pod. Its recorded name stays `unowned_operator_suspended`,
	// from when the operator's was the one suspension that held: a release record holds the
	// hold's name and nothing else (idleHoldNames), the records already written carry this one,
	// and a deployment reads the hold by it (docs/kubernetes.md), so a new name would read one
	// hold as two across the records written before and after it.
	IdleHoldUnownedSuspensionHolds
	// IdleHoldUnownedDelivery: a task, notice, message or start waits for delivery to a role of
	// the pod, and the delivery is what brings a role back into it. A start that waits for its pod
	// is none, since the next pod serves it.
	IdleHoldUnownedDelivery
	// IdleHoldUnownedTreeNotLive: the issue or its tree root has left the workflow, or one of
	// them lingers. Such a pod is a close's to stop, as it is for the idle rule
	// (IdleHoldTreeNotLive).
	IdleHoldUnownedTreeNotLive
	// IdleHoldUnownedReleasing: a release of this pod is already in progress, so this rule's own
	// release is already running on the lane.
	IdleHoldUnownedReleasing
	// IdleHoldUnownedNotIdle: the pod did something inside the quiet period, so the period has
	// not passed and the pod is not this rule's to take yet.
	IdleHoldUnownedNotIdle

	// The three holds below are a project's pause's (decision 12 of dispatch://INFRA-3759).
	// IdleHoldPaused is both rules' (IdleRelease, UnownedPodRelease), and the daemon records it
	// too for a release a pause cancelled at its workspace check (releaseHold in internal/daemon);
	// IdleHoldPauseHeld is the idle rule's; and IdleHoldUnownedPauseHeld is the second rule's,
	// whose name carries the unowned_ prefix as the nine above do.

	// IdleHoldPaused: the daemon's project is paused (pods.IdleView.Paused), and a pause starts
	// no release.
	IdleHoldPaused
	// IdleHoldPauseHeld: a pause's hold stands on the pod (pods.IdleView.PauseHeld). The idle
	// rule takes no held pod; once no claim of it is live, a held pod is the second rule's
	// (UnownedPodRelease, IdleHoldUnownedPauseHeld).
	IdleHoldPauseHeld
	// IdleHoldUnownedPauseHeld: a pause's hold stands on a pod no claim can use now, and the pod
	// is still needed: pods.IdleView.PauseUnused is false (the store's unusedPausePod says what
	// needs it), or a claim of the issue records an open update round, which decides the pod
	// itself.
	IdleHoldUnownedPauseHeld

	// IdleHoldUnownedUnpushedWork: the hold of a pod with no live claim whose disk a decline of the
	// issue's idle release says holds work that no branch or tag on origin holds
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

	// The two holds below are a pod no path can read (pods.DeclineWorkspaceNoReader): the read of
	// its workspace found no role shim that answers the read and no launcher that makes it
	// (runtime.ErrNoWorkspaceReader). The first is the idle rule's and the close's of a left pod
	// with a live claim, and the second, which carries the unowned_ prefix as the holds above it
	// do, the second rule's and the close's of a left pod with no live claim.

	// IdleHoldWorkspaceNoReader: no path of the pod can read the issue's workspace, so nothing can
	// show that it holds nothing unpushed, and the release or the close was declined. The issue's
	// architect and the project's controller are told once for the pod, and no timer reads it
	// again: the same read of the same pod gets the same answer. The pod stays until a role of it
	// starts a turn or a process again, the pod is replaced, or a person confirms that its
	// workspace may go (pods.IdleDecline.Confirmed).
	IdleHoldWorkspaceNoReader
	// IdleHoldUnownedWorkspaceNoReader: IdleHoldWorkspaceNoReader for a pod with no live claim
	// (NoRoleDiskHold), where the act deletes the disk.
	IdleHoldUnownedWorkspaceNoReader
)

var idleHoldNames = map[IdleHold]string{
	IdleHoldNone:           "none",
	IdleHoldTreeNotLive:    "tree_not_live",
	IdleHoldAwaitingPerson: "awaiting_person",
	IdleHoldImage:          "image",
	IdleHoldRepository:     "repository",
	IdleHoldUpdateRound:    "update_round",
	IdleHoldInTurn:         "in_turn",
	IdleHoldCheckLookOpen:  "check_look_open",
	IdleHoldDelivery:       "delivery_waiting",
	IdleHoldBackgroundWork: "background_work",
	IdleHoldUnreported:     "unreported",
	IdleHoldReminder:       "reminder_due",
	IdleHoldNotIdle:        "not_idle",
	IdleHoldNoPod:          "no_pod",
	IdleHoldReleasing:      "releasing",
	// The two decline holds are named by the reasons the decline records (store's
	// idle_release_declines), so the daemon records a decline under its hold's own name.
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

	// Named by the reason the decline records, as the two decline holds above are.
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

// IdleDecision is what one of the pod rules, IdleRelease, UnownedPodRelease or LeftPodClose,
// decided about one pod: whether it is released, whether it is closed, the hold that kept it when
// it is neither, and the roles whose live claims a release or a close suspends, in the order the
// view read them. A pod no claim owns has no such role, so UnownedPodRelease names none.
type IdleDecision struct {
	Release bool
	// Close is LeftPodClose's decision to finish the close of an issue the workflow has taken
	// out: each live claim of its pod, named in Claims, is suspended for the daemon, as the
	// issue's departure suspended it, and the issue's Sandbox goes with its pod and its disk
	// (record.IssueSuspend). It is never set with Release.
	Close bool
	Hold  IdleHold
	// Claims is the live claims a release or a close suspends, each by its token beside the role it
	// holds (store.ReleasedClaim), in the order the view read them: the claim token a release or a
	// close stops, so a role that holds two claims — a numbered agent `<role>-<n>` of it beside the
	// role's own claim (record.WorkerClaim) — has an entry for each, and each stop and release row
	// names its own claim (record.SuperviseClaimNamed) rather than the role's own token alone. A pod
	// no claim owns has none, as it has no role.
	Claims []store.ReleasedClaim
	// Read is a release by UnownedPodRelease, or a close by LeftPodClose, of a pod in which no role
	// process runs, whose disk the release or the close deletes and no read has shown clean: the
	// daemon has the pod's launcher read the workspace first (runtime.PodWorkspaceReader,
	// record.IssueWorkspaceCheck.Launcher), and deletes the disk only where that read finds
	// nothing that origin does not hold (R6 of #5285). A release of a pod whose
	// Sandbox keeps a volume the issue's next pod mounts deletes no disk, and reads nothing.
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

// IdleRelease decides whether an issue's pod may be released now. It is the whole rule and it is
// pure: the view the store read (pods.IdleView), the clock, the idle period and the read of the
// pod's image (runtime.PodImage) are all it reads, so every condition below is one row of a table
// test.
//
// A pod is released only when all of these hold, and the first that does not is the hold the
// decision reports:
//
//   - the issue and its tree are live, or an open production check or a retro after a close
//     still uses the pod (pods.InWorkflowNotLingering). An open check keeps its saved session,
//     not idle compute. Every other pod outside the workflow is a close's to stop, and so is one
//     outside the workflow whose check has a look open (LeftPodClose);
//
//   - the daemon's project is not paused (IdleHoldPaused), and no pause holds the pod
//     (IdleHoldPauseHeld). A pause keeps every pod of its project and starts no release (decision
//     12 of dispatch://INFRA-3759); after the resume, a held pod that no claim uses is the second
//     rule's (UnownedPodRelease);
//
//   - no look of the production check of an issue that waits in verifying is open
//     (IdleHoldCheckLookOpen): the look holds the pod until its report or its bound. An open look
//     outside verifying is no look of the change the issue works now — the issue runs again
//     (record.RunsAgain), or works its next change while the check stays open — and it holds
//     nothing of that change's pod, which the conditions below decide;
//
//   - the pod is not a root's that waits on an answer a person has not given. A root whose answer
//     has come waits only for the pass that resumes it on its slot and qualifies, and the children of a root that waits on a
//     person qualify whatever their root is waiting for;
//
//   - the runtime read the pod's image. A pod on the configured image and a pod on another image
//     are released alike, and so is a pod whose live claims speak another plugin contract than
//     this daemon's, Oh My Pi or Claude Code: such a pod keeps working on its image and its
//     plugins until this release, and the issue's next pod takes the configured image and the
//     daemon's plugins. A pod whose image was not read (runtime.PodImageUnread: no Sandbox, no
//     pod, a foreign pod, an ended pod, a key with no Sandbox name, or a failed store read) is
//     held (IdleHoldImage), since nothing then says which pod a release would take;
//
//   - the pod was built from the repository the issue's record holds now (repositoryDrifted,
//     which the daemon reads of the pod itself against that record). A correction of the
//     repository in Dispatch leaves the pod a clone of the repository the issue has left, a drift
//     that breaks the pod (runtime.DriftRepository), and the update round that replaces it opens
//     on a later sweep. The pod is replaced rather than released;
//
//   - no update round of the pod is open on a live claim of it (sjawhar/legion#2538, read from
//     supervise.Claim.UpdateRound with supervise.IsPodRound, the predicate Claim.InPodRound()
//     is): such a pod is already being replaced, and the replacement waits until every role in
//     it has answered the update message, no turn runs and no claim's activity report holds it
//     (internal/daemon's roundEnd.holding), or until the round's bound. A release that deleted the
//     pod under that wait would leave the round to read its own pod as one that went, and to
//     tell the issue that the workers which had not answered lost what they had not pushed. A
//     claim's own plugin round is not this condition's: only a daemon of an earlier release opened
//     one, it covers that one claim, and it keeps the pod and the disk;
//
//   - no claim of the pod has a process in a turn, starting or stopping, or whose launch is not
//     yet known. Failed, retired and already suspended claims stay as they are and hold nothing;
//
//   - where only an open production check keeps the pod the release's — the issue has left the
//     workflow or its tree lingers, and no retro after the close uses the pod — no claim of it is
//     under a suspension that holds, the operator's or the controller's
//     (IdleHoldUnownedSuspensionHolds), as LeftPodClose keeps such a pod: no daemon rule ends that
//     suspension, and its holder's resume brings that role back into this pod. A pod in the
//     workflow is released over such a suspension: the holder's resume brings the role back in
//     the issue's next pod;
//
//   - no task, notice, message or start waits for delivery to a role of the pod, but a start
//     queued for news alone, or a worker start that waits for an admission slot its issue does not
//     hold, each of which wakes the claim a release suspends when it runs, and a start that waits
//     for its pod (pods.IdleView.Waiting);
//
//   - each live role's session reported, after its last turn, that it runs no background work. A
//     claim with no report, or one whose report predates its last turn, is never released: that
//     is what makes a host that cannot report degrade safely;
//
//   - no live phase worker whose phase is open and that owes it has a phase reminder due inside
//     the idle period. A phase worker's phase is open when the issue's current phase is that
//     worker's role and its claim serves the current generation (idlePhaseOpen), and it owes the
//     phase by the rule the owed answer reads (record.PhaseOwed): its run is the issue's, it is
//     neither behind nor above the entry its role's phases row stands on, the row records no
//     completion of it, no merge forward holds its role, and the issue does not stand in merging
//     with its pull request merged (record.MergedInMerging);
//
//   - the pod has done nothing the daemon recorded for the whole idle period;
//
//   - no decline of the issue's release stands (pods.IdleDecline.Stands). A release's check reads
//     the workspace before any role stops, and declines where it finds work that no branch or tag
//     on origin holds, cannot read it, or finds no path of the pod that can read it
//     (IdleHoldUnpushedWork, IdleHoldWorkspaceUnread, IdleHoldWorkspaceNoReader). The
//     decline holds the pod, with no new mark and no new read, until a role of it starts a turn
//     or a process again or the runtime holds another pod for the issue, so a pod that keeps its
//     work is asked once and not at every pass; the read after a turn that finds the same work
//     keeps the decline and tells nobody, so the turn the decline's message starts is followed by
//     one read and no second message. A person's confirmation that the workspace of a pod no path
//     can read may go ends that decline too, and the release it lets this rule mark finds the
//     confirmation at its check. It comes last, so a pod whose period has not passed reads
//     not_idle rather than the decline.
//
// A pod round is a live claim's, as the claim records it, and a claim that left the round keeps
// the round it left (supervise.Claim.UpdateRound): the round is over for every claim of it only
// when the daemon clears it, so a pod is released once the round's own end has run and not
// before.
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
	// Where neither the issue's own standing nor a retro after its close keeps the pod live, the
	// open check alone makes it the release's. Without the check LeftPodClose would decide such a
	// pod, and the hold that rule keeps for a suspension that holds stays here (below).
	withoutCheck := issue
	withoutCheck.CheckOpen = false
	checkOnly := !pods.InWorkflowNotLingering(withoutCheck, root, record.OutOfWorkflow)
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	if view.PauseHeld {
		return IdleDecision{Hold: IdleHoldPauseHeld}
	}
	// A look open here is on a live issue. In verifying it is the look of the change the issue
	// verifies, and it holds the pod until its report or its bound, whether or not a turn of it
	// runs. Outside verifying it is not the look of the change the issue works now, whether a new
	// run (record.RunsAgain) or the next change while the check stays open, and it holds nothing
	// of that change's pod, which the rules below decide.
	if view.CheckOpen && view.CheckLookOpen && issue.Phase == phase.Verifying {
		return IdleDecision{Hold: IdleHoldCheckLookOpen}
	}
	if view.IsRoot() && view.Root.AwaitingPerson && !view.Root.Answered {
		return IdleDecision{Hold: IdleHoldAwaitingPerson}
	}
	var claims []store.ReleasedClaim
	for _, c := range view.Claims {
		if !c.Live() {
			continue
		}
		claims = append(claims, store.ReleasedClaim{Token: c.Token, Role: c.Role})
	}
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
	if checkOnly {
		for _, c := range view.Claims {
			if c.SuspensionHolds() {
				return IdleDecision{Hold: IdleHoldUnownedSuspensionHolds}
			}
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
	// A reminder is a turn due only of a claim that owes its phase, by the owed answer's rule
	// (record.PhaseOwed, which api's owedBy reads too), read of the run and the entry the claim
	// serves as the owed answer reads them (supervise.Claim.ServingAt, which the idle view's
	// claims carry: pods.IdleClaim.ReadServing), so a fresh claim whose first task of the run is
	// not yet delivered owes its phase here too. No reminder comes to a claim that owes nothing,
	// and the silence sweep does not nudge a role whose completion stands, so a past-due wake such
	// a claim reported would hold the pod until the issue left its phase.
	open := IdleOpenSteps(view)
	for _, c := range view.Claims {
		if !c.Live() || !idlePhaseOpen(view, open, c) || !record.PhaseOwed(c.ServingGeneration, view.Generation,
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
	if view.Declined.Stands(view, now) {
		return IdleDecision{Hold: declineHold(view.Declined)}
	}
	return IdleDecision{Release: true, Claims: claims}
}

// LeftPodClose decides the pod of an issue the workflow has taken out: one whose issue or tree
// root has left the workflow, or lingers (pods.InWorkflowNotLingering is false). IdleRelease hands
// it such pods with live claims, including one with a still-active production-check look.
// A pending open check instead uses ordinary idle release, which, where the check alone makes the
// pod the release's, still keeps it for a suspension that holds as this rule does
// (IdleHoldUnownedSuspensionHolds). The daemon's close pass supplies pods whose claims have all
// stopped (store.LeftPods). The rule is pure.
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
// still in the workflow. Its departure was its one close (leave): it suspended or closed each of
// its claims and deleted its Sandbox with the pod and the disk (record.IssueSuspend), and nothing
// of its running tree closes it again. A claim that runs there after that close runs in a pod
// built again for it, because an operator's resume, an operator's task to a suspended claim, an
// operator's retry and the controller's fresh session each start a claim without reading its
// issue's standing (the api's resumeEvent, deliverEvent, machineRetry and freshSession). Once its
// turns end nothing stops it. Held as IdleHoldTreeNotLive, that pod stood for as long as its
// issue did, and every pass recorded a close that was not coming.
//
// So that pod is decided by what still works in it, as an idle pod is, and where nothing does the
// rule finishes the close the departure made (IdleDecision.Close): each live claim is suspended
// for the daemon with its session kept, as the departure suspended it, and the issue's Sandbox
// goes with its pod and its disk. The pod is kept, and the first of these that holds is the hold
// reported, while:
//
//   - a role stop of the issue is still queued (pods.IdleView.RoleStopQueued): a close or a
//     release is stopping its roles now (IdleHoldTreeNotLive);
//   - a look of the issue's production check is open (pods.IdleView.CheckLookOpen): its report
//     or its bound ends that active ownership (IdleHoldTreeNotLive). A pending check then uses
//     ordinary idle release rather than closing an otherwise-messageable checker;
//   - a retro after the issue's close is open (pods.IdleView.RetroHolds): the retro's agent works
//     in the pod, and the retro's end stops it and deletes the Sandbox (the workflow's
//     finishRetroAfterClose) (IdleHoldTreeNotLive);
//   - no claim is live and the issue's Sandbox suspension is still queued
//     (pods.IdleView.IssueSuspendQueued): the close is taking the pod now (IdleHoldTreeNotLive).
//     Beside a live claim a queued suspension is no close under way: it waits for that claim to
//     stop (store.IssueSuspension), and nothing but this rule will stop it;
//   - the project is paused, or a pause holds the pod (IdleHoldPaused, IdleHoldPauseHeld);
//   - a live claim is in a turn, starting or stopping (IdleHoldInTurn);
//   - a stopped claim still records a process, which the suspension would wait on for as long as
//     it stands (IdleHoldUnownedClaimProcess), or a suspension that holds, the operator's or
//     the controller's, is over a claim, which keeps the pod for its holder as
//     UnownedPodRelease keeps it (IdleHoldUnownedSuspensionHolds);
//   - a task, notice, message or start waits for delivery to a role of the pod (IdleHoldDelivery);
//   - a live role's session has reported nothing since its last turn, or reported background
//     work of its own running (IdleHoldUnreported, IdleHoldBackgroundWork);
//   - the pod did something inside the idle period (IdleHoldNotIdle);
//   - a live claim stands and a decline of the issue's idle release stands (pods.IdleDecline.Stands):
//     the last read of the workspace found work that origin does not hold, could not read it, or
//     found no path of the pod that can read it (IdleHoldUnpushedWork, IdleHoldWorkspaceUnread,
//     IdleHoldWorkspaceNoReader);
//   - no claim is live and a decline says the disk of this pod holds work that origin does not hold
//     (pods.IdleDecline.HoldsUnpushedWork): a role read through after an operator's resume left
//     that work, and its claim then stopped, or the pod's launcher read it. The pod is kept as the
//     release of a pod no claim owns keeps such a pod (IdleHoldUnownedUnpushedWork), and so is a
//     pod whose launcher could not read its disk, or that no path can read, while that decline
//     stands (IdleHoldUnownedWorkspaceUnread, IdleHoldUnownedWorkspaceNoReader, NoRoleDiskHold).
//
// A close deletes a disk, so it reads that disk first, as the idle release does. With a live claim
// the decision names the live roles, and the daemon queues the workspace check alone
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
// It reads nothing of the image, the plugin contract, an update round or a person's wait: each
// of those is about the pod a release brings back, and this close brings no pod back. The issue's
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

// declineHold is the hold a standing decline of a pod with a live claim puts on it, named by the
// decline's reason (IdleRelease, LeftPodClose).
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
	if !leftUnderRunningTree(view) || view.RoleStopQueued || view.CheckLookOpen || view.RetroHolds {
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

// UnownedPodRelease decides whether an issue's pod may be released because no claim of the issue
// can use it. It is the daemon's second pod-release rule, beside IdleRelease, and it exists
// because an issue every claim of which has failed, been retired or been suspended still holds
// its Kubernetes pod and the pod's reservation (2 CPU and 8 GiB at the defaults), with nobody in
// it: a claim in any of those three states runs no process (pods.IdleClaim.Live), so no role is
// in that pod and none is coming back to it on its own. Nothing else takes such a pod back, and
// it stands for as long as the record holds the issue.
//
// It is pure, as IdleRelease is, and it reads less than that rule: no image, no turn and no
// reminder. Each of those is a fact about a live role — the image of the pod a live role works
// in, the turn a process is in, the reminder armed in a phase worker's session — and this rule
// acts only where there is no live role to have one. A role's process makes the idle release's
// read (runtime.WorkspaceWorkReader), and a pod this rule reads runs none, so the pod's launcher
// makes this release's read (IdleDecision.Read, below). Nor is the idle rule's hold for a root
// waiting on a person (IdleHoldAwaitingPerson): that hold keeps the pod of a root whose architect
// is live and idle, so the answer reaches the session it is waiting in, and a root this rule
// reads has no live architect to answer in any pod. The answer promotes the root and the daemon
// queues the architect's start, which builds the Sandbox, the pod and the workspace again.
//
// The pod is released only when all of these hold, and the first that does not is the hold the
// decision reports:
//
//   - the record holds the issue and at least one claim of it. An issue the record does not
//     hold, or one no claim of which ever ran, has no pod of this workflow's to take back
//     (IdleHoldUnownedNoClaim);
//
//   - no claim of the issue is live. A live claim is a role the pod is there for, so such a pod
//     is the idle rule's to decide and this rule leaves it alone (IdleHoldUnownedClaimLive);
//
//   - no release of this Sandbox is already under way, which is this rule's own release already
//     running on the lane (IdleHoldUnownedReleasing);
//
//   - the issue and its tree are the workflow's: neither the issue nor its root has left the
//     workflow, and neither lingers (pods.InWorkflowNotLingering). A pod in that state is a
//     close's to stop, exactly as it is for the idle rule (IdleHoldUnownedTreeNotLive);
//
//   - the runtime holds the issue's Sandbox. Where it does not, the pod this rule would release
//     is already gone and nothing of it is reserved (IdleHoldUnownedSandboxGone);
//
//   - no claim records a process (pods.IdleClaim.HasProcess). A stopped claim that still records
//     a locator is one the teardown's own fence refuses (claimMayRun in internal/store/claims.go,
//     read through issueStopFences), so a release marked for such an issue could never finish:
//     the mark would stand while the teardown waited for a process nothing is going to stop;
//
//   - no pause's hold still needs the pod (IdleHoldUnownedPauseHeld). Where a hold stands
//     (pods.IdleView.PauseHeld), the store reads it unused (pods.IdleView.PauseUnused, the store's
//     unusedPausePod), and no claim records an open update round, which decides the pod itself.
//     This rule reads no disk: where the release reads the disk of a held pod (Read), the daemon
//     asks the launcher for its all-heads read
//     (workspace.ReadAllWork, through record.IssueWorkspaceCheck.AllHeads in internal/daemon's
//     unownedReleaseRows), and a read that finds work, cannot be made, or comes from a launcher
//     that cannot make it keeps the pod and its hold;
//
//   - no claim is under a suspension that holds (pods.IdleClaim.SuspensionHolds): the operator's
//     or the controller's (supervise's SuspendSource.Holds). Those are the
//     suspensions the daemon never ends by itself (supervise.Claim.RuleMayResume), and the one
//     who suspended the role may want the workspace as its roles left it. Such a pod stands for
//     as long as its holder leaves it standing: the holder ends it by resuming the agent, which
//     starts the role in the pod that is still there, or by stopping it, which retires the agent
//     and leaves the issue to this rule (IdleHoldUnownedSuspensionHolds);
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
//     claim row of the issue (view.QuietSince, compared as IdleRelease compares it)
//     (IdleHoldUnownedNotIdle);
//
//   - no decline of the issue's idle release says the disk of this pod holds work that no branch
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
//     says what kept it (IdleHoldPaused).
//
// The quiet conjunct comes before the last three, where the idle rule's comes last but for its
// decline, so that a pass records a hold only for a pod that has already stood past the period: a
// pod inside it is simply not this rule's yet, while every other hold names something true of a
// pod that has stood past it. The pause's comes last, since a pause keeps only a pod this rule
// would release.
//
// The decision names no roles. There is no live claim to suspend, so the release this answers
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
	if hold := NoRoleDiskHold(view, now); hold != IdleHoldNone {
		return IdleDecision{Hold: hold}
	}
	if view.Paused {
		return IdleDecision{Hold: IdleHoldPaused}
	}
	return IdleDecision{Release: true, Read: !view.KeptVolume}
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

// idlePhaseOpen is whether the claim is the worker of one of open (IdleOpenSteps), serving the
// current generation as the owed answer reads the run a claim serves (pods.IdleClaim.ServingGeneration,
// supervise.Claim.ServingAt): the one shape of claim whose phase reminder holds a pod. The worker
// of a step is the claim the record gives its role's step (record.WorkerClaim over the role's
// phases row, pods.IdleView.Phases): the claim the row names while it runs a step, and the role's
// own token otherwise. A reminder due on another claim of that role holds no pod. A retro after
// a close arms the reminder too (api's owedBy owes "the retro after the close of
// <KEY>"), but its issue is done, so it has no step that takes work (OpenStepsOf) and its reminder
// holds no pod: its agent is released once its turn ends, for a message to its role to wake it.
func idlePhaseOpen(view pods.IdleView, open []record.RunningStep, c pods.IdleClaim) bool {
	if c.ServingGeneration != view.Generation {
		return false
	}
	if _, ok := openStepIn(open, c.Role); !ok {
		return false
	}
	row := view.Phases[c.Role]
	worker, err := record.WorkerClaim(view.Project, view.Issue, c.Role,
		[]record.PhaseRow{{Issue: view.Issue, Role: c.Role, Claim: row.Claim, StepTask: row.StepTask}})
	return err == nil && worker == c.Token
}
