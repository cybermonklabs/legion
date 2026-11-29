package workflow

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A wake brings a released pod back. The release read the pod's workspace first and went on only
// where it held nothing that no branch or tag on origin holds; it suspended every claim of the pod
// with the source `released` and deleted the pod, its disk and its Sandbox, or, where the Sandbox
// owns a kept volume, kept that Sandbox Suspended with its volume. A wake resumes one of those
// claims, which relaunches its session in a fresh pod that provisions the workspace from the
// issue's pushed branch (WorkspaceAfterRelease), or mounts the kept volume as the roles left it.
// Five things wake a pod, and this file holds four of them: the CI settlement, the role message
// and the agent message the Envoy listener reports, and the stored backstop. The fifth — a
// delivery the daemon already had for a role of the pod — needs nothing here, because a delivery
// to a suspended claim already resumes it (supervise's deliverResuming) and the delivery is its
// own account of why the pod came back.
//
// Every wake acts only on a claim that is still `released`, of an issue still in the workflow
// whose tree is live, and a role comes back once while its pod is on its way: the role's one open
// resume is what says so, so one head that settles again as each of its checks finishes wakes the
// pod once.
//
// The listener's report of a message is also a mark on the claim it names, whatever that claim's
// state (listenerWake, dispatch://INFRA-5682 R1): a wake of that claim that waits in the daemon's
// pacing, or the one this report raises, goes ahead of the wakes that carry no message, because
// Envoy keeps a role's message an hour and then drops it.

// Pods is the daemon's record of its released pods as the workflow reads and writes it: the Envoy
// listener's liveness report, the claims a release left released, the wake that brings one back,
// and the backstop a wake fires. The daemon hands one in (Config.Pods, the store's own
// PodRecordsOf), which holds the project as the claim-keyed tables spell it, so the engine carries
// one project and reaches Postgres through an interface here as it does through record.Store.
//
// A wake is taken whole by TakePodWake: the resume recorded against the release the wake ends,
// or against the pause that holds it, which the claim's one open resume refuses a second of, and
// the woken claim's backstop cancelled. The store owns that order, and this package never writes a
// part of it.
type Pods interface {
	// RecordListenerReady stamps when the Envoy listener last said it is alive and reporting,
	// which is the whole of R7's gate.
	RecordListenerReady(ctx context.Context, tx pgx.Tx, at time.Time) error
	// ClaimByToken and ClaimBySession are the claim a listener's report names, by the claim token
	// a message was published to and by the session one was sent to, in whatever state it is.
	// Every daemon reads the report and only the one holding a claim of that name acts. A wake of a
	// claim the daemon names itself, a CI settlement's or a backstop's, reads it by its token here
	// too, and wakes it only where it stands released (supervise.Claim.Released).
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	// ClaimInReleaseBySession and ClaimInReleaseByToken are the live claim a listener's report
	// names while a release of its pod has not ended: a claim neither suspended, failed nor
	// retired, whose issue's release mark still stands. They answer the claim, when the release
	// was marked, and whether there is one. A wake that finds such a claim comes before the
	// release records the claim as released, and is applied again (listenerWake).
	ClaimInReleaseBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, time.Time, bool, error)
	ClaimInReleaseByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, time.Time, bool, error)
	// StartQueued is whether the outbox holds a start of issue's claim token, which holds role
	// now, at generation that names no phase and waits for no slot, such as the start a cancelled
	// release queues for each claim it suspended or the start a wake queues. The outbox resumes
	// the claim when that row runs, so the claim is already coming back
	// (store.PodRecords.StartQueued).
	StartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, generation uint64) (bool, error)
	// MarkMessage marks the claim token for an Envoy message that has waited since at, and
	// answers the mark it wrote, or else the mark that stands once it has: the earliest of the
	// marks the role has taken no turn since, and the zero time for a claim that takes none. A mark
	// written where none stood can be one the role has taken a turn since, which stands not at all
	// (the store's MarkClaimMessageTx).
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	// TakePodWake takes one wake of issue's role for the claim token it brings back, and answers
	// whether this call took it; false is a wake another pass already took, which is already
	// bringing the pod back. at is the time of the take, which the resume records as the wake's
	// time (wakeReleased). pause is the project pause that holds the wake, 0 for none: a held wake
	// records its pause and pairs with no release (decision 15 of dispatch://INFRA-3759).
	TakePodWake(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, token claim.Token, kind string, at time.Time, pause int64) (bool, error)
	// PauseOfWake is which pause holds a wake of the claim token, issue's role, by the store's one
	// rule of it (store's PodRecords.PauseOfWake), and which pause stopped the claim. mark is the
	// pause that held the outbox row the wake is taken for, which a wake of this package, taken
	// for no row, passes as 0. The wake is a held wake of held (decision 15), and the session it
	// brings back is one stopping stopped in a pod it kept (decision 16). It reads the issue's
	// newest release, so it locks the issue's release mark first, as the take does.
	PauseOfWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, mark int64) (held, stopping int64, err error)
	// ClosePodGoneResume closes the open resume of issue's claim token, which holds role now, when
	// the pod it was waiting for has gone away: a release of the issue recorded since that wake was
	// taken, or one whose teardown gave up on its record after it. It answers whether it closed a
	// row and, where it did, the issue's newest recorded release, which is 0 where it closed none.
	ClosePodGoneResume(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role) (newest int64, closed bool, err error)
	// FirePodBackstop marks the backstop fired and answers whether this call fired it.
	FirePodBackstop(ctx context.Context, tx pgx.Tx, id int64) (bool, error)
	// PodBackstopArmedAt is when the open backstop id was armed, and whether it is open. The
	// backstop of an issue the daemon records as waiting on another issue is measured from it
	// (podBackstopDue, WaitSilenceBound).
	PodBackstopArmedAt(ctx context.Context, tx pgx.Tx, id int64) (time.Time, bool, error)
	// VolumeNoticeCounts and RecordVolumeNotice are the bounds on what an issue's architect is
	// told about its pod's volume filling, counted in the store rather than in this process:
	// a daemon that restarts in the middle of a filling pod's episode must not start the count
	// over and tell that architect three more times (volumeNearFull). The read answers the
	// notices already written for this trimmer and episode and the newest notice of the pod
	// whatever line it was on; the write counts one against that line and answers the count it
	// now stands at. Both run inside the fact's transaction, the one that writes the notice's
	// outbox row, so a notice held for an absent architect has still spent its count.
	VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (store.VolumeNoticeCounts, error)
	RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error)
	// OpenPodBackstop is whether issue's claim token has a backstop armed and not yet fired: a
	// release that left the claim with its phase open armed it, so the backstop brings the pod
	// back. The cutover's repair reads it to pass over a merger something will still wake
	// (cutoverMergerRepair).
	OpenPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error)
	// SlotWaitingStarts is every start issue owes a worker that waits for its admission slot while
	// no slot of the issue stands (record.SuperviseRequest.NeedsSlot, which the outbox holds back
	// until the slot comes), each with the role, phase and run it was queued for, judged by
	// nothing. Which of them is the issue's current work is record.Issue.HoldsQueued's to say, on
	// the start's run, which podBackstopDue asks of each: an issue that owes one waits in the
	// admission line, and the slot's start is what brings its worker back, so its backstop wakes no
	// one. An older such start, or one of a step the task has left, brings no one back, since
	// admission finishes it without acting, so it silences no backstop.
	SlotWaitingStarts(ctx context.Context, tx pgx.Tx, issue string) ([]store.WaitingStart, error)
	// CancelPodBackstops drops every open backstop of issue, of each of its claims: a parent that
	// moves into awaiting_children has no phase for one to wake a claim of it into (awaitChildren).
	CancelPodBackstops(ctx context.Context, tx pgx.Tx, issue string) error
	// ArmPodBackstop arms the backstop of issue's claim token, which holds role, to come due at due,
	// armed at armed, in tx: the fire of an owner's backstop that told nothing, because the owner
	// was not silent yet, arms it again where that silence would begin (ownerBackstopFired). A
	// claim with an open backstop keeps the one it has.
	ArmPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, armed, due time.Time) error
}

// wakeRow is the outbox row a wake writes: a `start` of the claim it woke, token, in the woken
// role, at the issue's current generation, naming no phase, carrying the task that says why the pod
// came back. It is the same row a phase start writes, which is the point — the outbox's start
// executor already resumes a suspended claim by rule (RequestRuleResume) and already delivers the
// row's task once the relaunched agent is ready. A row that names the claim starts the claim the
// wake found released and no other claim of its role; one that names none ("") starts the claim
// of the worker on the role's step (record.WorkerClaim) when it runs. A wake taken while a release
// of the pod still runs, after that release recorded the claim as `released`, does not cancel the
// release: its row waits for the release's teardown (record's outboxInOrder), so the claim starts
// once, in the pod that comes back (store.IssueRelease). Naming no phase keeps the row out of
// every phase fence: the issue's phase may move between the wake and the relaunch, and the wake's
// task is never the phase's work. It is queued as every worker's task is (queuedRow), so a woken
// reviewer of an issue in reviewing is told the entry of its round too (WakeTask says why).
//
// The row is marked with the wake's kind, so the start finishes without acting once a park, a
// close or a moved phase has taken the role over while the row waited (decision 10 of
// dispatch://INFRA-3759), and with the pause that held the wake, 0 for none (decision 15), which
// the outbox's lines of the start name. The outbox holds every start of a paused project, marked
// or not (record's outboxPauseFree). It carries the wake's detail beside its kind
// (record.SuperviseRequest.WakeDetail): task is WakeTask of that kind and detail, so a cancel or a
// release's record that tells the same wake in other words renders the task again from the two
// (retellWakeTask).
func wakeRow(issue record.Issue, role claim.Role, token claim.Token, kind, detail string, pause int64, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: token, Generation: issue.Generation, Task: task,
		WakeKind: kind, WakeDetail: detail, Pause: pause}
}

// PauseWakeRow is the start a project's pause owes the claim token it stopped, of role, with a
// launch owed: the row the stop transaction writes beside its held wake (pods.WakePause, decision
// 6 of dispatch://INFRA-3759), in wakeRow's shape, naming that claim, so the start brings back the
// claim the pause stopped and no other claim of its role, a keyed agent's on another role's step
// included. It is marked with the wake's kind and the pause, so it finishes without acting once a
// park, a close or a moved phase has taken the role over (decision 10). The outbox holds it while
// a pause stands, as it holds every start of a paused project. It carries no task and no detail:
// the task the claim holds pending, if any, is what its launch delivers.
func PauseWakeRow(issue record.Issue, role claim.Role, token claim.Token, pause int64) record.SuperviseRequest {
	return wakeRow(issue, role, token, pods.WakePause, "", pause, "")
}

// A wake report that finds its claim in a release that has not ended is applied again every
// wakeRetryInRelease, until WakeHeldForRelease after the report's own time. That limit is longer
// than INFRA's 610-second bound on a stop (runtime/sandbox), so a release that ends records the
// claim inside it. A release that has not ended by then has a fault of its own, and the wake is
// dropped with one warning (listenerWakeInRelease). WakeHeldForRelease is R3's bound on the
// release too (dispatch://INFRA-3589): a teardown whose record of the release cannot be written
// runs again until its first attempt at or past WakeHeldForRelease after the release's mark,
// which finishes without that record and clears the mark in the transaction that settles the
// wakes taken under it (internal/daemon's recordGivenUp and settleGivenUp).
const (
	wakeRetryInRelease = 30 * time.Second
	WakeHeldForRelease = 15 * time.Minute
)

// wakePreamble is the first sentences of the task of a wake whose session an idle release stopped
// (WakeTask, StoppedByRelease): the pod was released and this wake brought it back, with what the
// role finds of its workspace (WorkspaceAfterRelease). It is a var because that text is read from
// an embedded file.
var wakePreamble = "Your issue's pod had been released while it was idle, and this wake brought it back. " +
	WorkspaceAfterRelease + " Your session is as you left it. "

// pauseWakePreamble is the first sentences of the task of a wake whose session a project's pause
// stopped (WakeTask, StoppedByPause): the pause stopped the session and kept its pod.
const pauseWakePreamble = "Your project was paused, and its pause stopped your session. This wake started it again. " +
	"Your pod, your workspace and any work you had not pushed are as you left them. "

// The words of WakeTask for the time the woken role was away and for its backstop, by what
// stopped its session: an idle release, which took the pod, or a project's pause, which kept it.
const (
	releaseAway, pauseAway         = "while your pod was gone", "while your session was stopped"
	releaseBackstop, pauseBackstop = "the release's backstop", "your backstop"
)

// cancelledWakePreamble is the first two sentences of the task a cancelled release's resume
// carries in place of a wake it dropped (CancelledWakeTask): the release did not finish, so the
// pod never went away.
const cancelledWakePreamble = "An idle release of your issue's pod stopped your role, and that release did not finish, " +
	"so your role goes on in the same pod. Your session, your workspace and any work you had not pushed are as you left them. "

// WakeStop is what stopped the session a wake brings back, which the wake's task names first.
type WakeStop int

const (
	// StoppedByRelease: an idle release stopped the session and took its pod, which the wake
	// brings back as a fresh pod. The release took the pod only because no working copy and no
	// bookmark of its workspace held a commit origin does not hold and no working-copy change was in
	// it (WorkspaceAfterRelease).
	StoppedByRelease WakeStop = iota
	// StoppedByPause: a project's pause stopped the session and kept its pod, its workspace and
	// its unpushed work as they were (decision 16 of dispatch://INFRA-3759).
	StoppedByPause
	// stoppedByCancelledRelease: an idle release stopped the session and was cancelled, so the pod
	// never went away (TakenOverWakeTask). No wake is taken so: a wake's task names this stop only
	// when a cancel retells it.
	stoppedByCancelledRelease
)

// WorkspaceAfterRelease is what a role woken after an idle release is told of its workspace, in
// the daemon's wake task (WakeTask) and in the notice the role's plugin writes when its launcher
// finds the workspace made again (WORKSPACE_AFTER_RELEASE in
// packages/pi-shared/src/workspace-recreated.ts). The two say it in the same words, so a woken
// role reads one account of its workspace, and what they say is what the daemon knows: the
// release's check keeps a pod whose workspace holds a commit on a working copy or a local bookmark
// that no branch or tag on origin holds, or a working-copy change (internal/daemon's
// checkIssueWorkspace, workspace.WorkRevset), and a pod whose disk went with it comes
// back with a workspace that provisioning made from the issue's pushed branch. The read does not
// count a commit that no working copy and no bookmark reaches, a side head a role left with
// `jj new <base>`, so the release can take one, and the text says so: it never says that nothing
// unpushed was lost, nor that unpushed work was kept, since the daemon keeps none. A kept volume is
// the one disk that does not go, which is why the second sentence is conditional. The text is the data file
// workspace-after-release.txt beside this one, embedded here and read by the plugin's test
// (packages/pi-shared/src/workspace-recreated.test.ts), which holds its copy to it byte for byte;
// the file's one line ends in a newline, which the text does not carry.
var WorkspaceAfterRelease = strings.TrimSuffix(workspaceAfterReleaseFile, "\n")

//go:embed workspace-after-release.txt
var workspaceAfterReleaseFile string

// WakeTask is the one task a woken role is given, the sentence its first turn reads before
// anything else: what stopped its session, which wake brought it back and what that wake was
// about. A message Envoy kept for the role can reach the woken session as a card before this task
// does, so the role message sentence says so. R6 asks for exactly one such task or message per
// wake, and the outbox row that carries it is written in the wake's own transaction, so a wake
// that commits has its task and one that does not has neither.
//
// The first sentences name what stopped the session: an idle release, which took the pod, or a
// project's pause, which kept it (stop, decision 16 of dispatch://INFRA-3759).
//
// The texts of the two message wakes hold whether or not Envoy stored the message. The wake
// report does not say whether it did, so each text says what happens to a message Envoy stored
// and to one it did not.
//
// The wake's task is never the phase's work, and for the reviewer it still ends with the daemon's
// two sentences of the review round (reviewround.Sentences), which the queue appends to it as to
// every task of the reviewer (queuedRow, namingTheReviewRound): in reviewing, while the row holds
// the task of an entry, they name that entry. The reason is the reviewer's normal path: one
// waiting for CI it cannot judge yet is released after the idle period and woken by the CI
// settlement, so the wake is its newest task, and the review it then submits moves the commit it
// read only when its footer names the entry that stands. The text here names no entry itself.
func WakeTask(kind, detail string, stop WakeStop) string {
	preamble, away, backstop := wakeWords(stop)
	switch kind {
	case pods.WakeChecks:
		return preamble + "The wake is a CI settlement on " + settledOn(detail) +
			". Read the checks before you decide anything."
	case pods.WakeRoleMessage:
		return preamble + "The wake is a message somebody published to your role topic (" + detail +
			") " + away + ". A message that Envoy kept for your role reaches this session, " +
			"for one hour after Envoy kept it. It comes as an Envoy card that shows kept_at, possibly " +
			"before this task. When that hour ends before a session takes the message, Envoy drops it " +
			"and tells its sender. A message that Envoy did not keep, such as one sent with keep: false, " +
			"does not reach you, and its sender must send it again."
	case pods.WakeAgentMessage:
		return preamble + "The wake is a message somebody sent to your session (" + detail +
			") " + away + ". A message that Envoy or Dispatch stored for your session reaches this " +
			"session, for 72 hours after it was stored. A message that neither stored, such as a direct send " +
			"that Envoy refused, does not reach you, and its sender must send it again."
	case pods.WakeBackstop:
		return preamble + "The wake is " + backstop + " running out: " + detail +
			". Nothing else asked for you, so take up your phase where you left it."
	default:
		return preamble + "The wake is " + kind + ": " + detail + "."
	}
}

// wakeWords are the words of WakeTask that name what stopped the session: the preamble, the
// words for the time the woken role was away, and the words for its backstop. A release that was
// cancelled stopped the session and kept the pod, so its time away is the pause's words, which
// say that the session was stopped, and its backstop is the release's, which armed it.
func wakeWords(stop WakeStop) (preamble, away, backstop string) {
	switch stop {
	case StoppedByPause:
		return pauseWakePreamble, pauseAway, pauseBackstop
	case stoppedByCancelledRelease:
		return cancelledWakePreamble, pauseAway, releaseBackstop
	}
	return wakePreamble, releaseAway, releaseBackstop
}

// CancelledWakeTask is the task a cancelled release's resume of a role carries in place of the
// wake the cancel dropped (store.CancelIssueRelease): kind and detail are the dropped wake's, as
// its start records them (record.SuperviseRequest.WakeKind and WakeDetail), and task is the task
// of the start it dropped. A wake taken after the release recorded the role does not cancel the
// release, but a cancel for another cause can still follow it, and then the pod never went away.
//
// Two wakes reach the role only through that task: a CI settlement, whose woken role is told no
// message of its own (tellChecks), and the backstop. For those the answer depends on what stopped
// the session the task was written for. A task that begins with WakeTask of the wake for a
// session an idle release stopped (StoppedByRelease) says that the pod was released, which the
// cancel makes false. Its answer is WakeTask of the same wake for a release that did not finish
// (stoppedByCancelledRelease), and then the rest of the task, so the review round's sentences the
// queue appended stay: the retell TakenOverWakeTask makes (retellWakeTask). A task that begins
// with WakeTask of the wake for a session a project's pause stopped (StoppedByPause) was taken
// while the release stood (store.PodRecords.PauseOfWake). It says that the pod was kept. The
// cancel kept the pod, so those words stay true, and the answer is that task as it is: the role
// must still read the settlement or the backstop. A task that begins with neither is no task this
// daemon wrote for that wake, and answers "".
//
// Every other wake answers "": a message wake's message reaches the session anyway, so the
// resume needs none of its text. The text of a message wake for a session a release stopped also
// says that the message came "while your pod was gone", which the cancel makes false. The one
// resume that carries a message wake's task is that of a root architect a retro's finding woke,
// whose builder takes the task from TakenOverWakeTask instead.
func CancelledWakeTask(kind, detail, task string) string {
	if kind != pods.WakeChecks && kind != pods.WakeBackstop {
		return ""
	}
	if strings.HasPrefix(task, WakeTask(kind, detail, StoppedByPause)) {
		return task
	}
	if told, ok := retellWakeTask(kind, detail, task, StoppedByRelease, stoppedByCancelledRelease); ok {
		return told
	}
	return ""
}

// PausedWakeTask is the task of a wake that a cancel of an idle release keeps while the project
// is paused (store.CancelIssueRelease, store.ReleaseCancelPause.WakeTask, decision 12 of
// dispatch://INFRA-3759): kind and detail are the wake's, as its start records them, and task is
// the task its start carries, which WakeTask wrote for a session an idle release stopped
// (StoppedByRelease). That release did not finish, so it took no pod. The cancel records the role
// as stopped by the pause, and the pause's resume starts the role in the pod it was in. So the
// answer is the task WakeTask writes for a session the pause stopped (StoppedByPause): the same
// wake and detail, under the pause's words. The review round's sentences that the queue appended
// stay. A task that does not begin with WakeTask of the wake for a session a release stopped is
// answered as it is. ReleasedWakeTask is its inverse.
func PausedWakeTask(kind, detail, task string) string {
	told, _ := retellWakeTask(kind, detail, task, StoppedByRelease, StoppedByPause)
	return told
}

// ReleasedWakeTask is the task of a wake that a release's record retells (store.RecordPodRelease,
// store.PodRelease.WakeTask): kind and detail are the wake's, as its start records them, and task
// is the task its start carries. A wake of a role that a project's pause stopped, taken while a
// release that recorded the role still stood, is told the pause's words (WakeTask,
// StoppedByPause), which say that the pod was kept. The release's record is the moment that
// release takes the pod: the role comes back in a new pod, with a workspace made again from what
// was pushed (WorkspaceAfterRelease).
// So the answer is the task WakeTask writes for a session an idle release stopped
// (StoppedByRelease): the same wake and detail, under the release's words. The review round's
// sentences that the queue appended stay. A task that does not begin with WakeTask of the wake for
// a session the pause stopped is answered as it is. It is the inverse of PausedWakeTask.
func ReleasedWakeTask(kind, detail, task string) string {
	told, _ := retellWakeTask(kind, detail, task, StoppedByPause, StoppedByRelease)
	return told
}

// TakenOverWakeTask is the task of a wake's start that a cancel of an idle release keeps, paused
// or not, for a role that release stopped and no cancel resumes (store.CancelIssueRelease,
// store.ReleaseCancelPause.TakenOverWakeTask): a role whose claim a close, a linger or an operator
// took over after the wake, and a role whose stop suspended its claim as `released` without the
// record of that on the release's mark. kind and detail are the wake's, as its start records them,
// and task is the task the start carries. That start brings the role back: it finishes without
// acting under a close or a linger, it runs when an operator resumes the claim, and it resumes a
// claim that is still `released` in the pod that stayed. WakeTask wrote its task for a session an
// idle release stopped (StoppedByRelease), and it says that the pod was released. The cancel made
// that false: the release did not finish, and the pod never went away. So the answer is the same
// wake and detail in the words of a release that did not finish (stoppedByCancelledRelease). The
// wake's own sentences stay, a message wake's among them, because the role reads this start's task
// when it comes back. The review round's sentences that the queue appended stay too. A task that
// does not begin with WakeTask of the wake for a session a release stopped is answered as it is.
//
// The cancel's resume of a tree root's architect that a retro's finding woke (the daemon's
// releaseResume, record.SuperviseRequest.RetroWake) carries the task of the wake's start it
// dropped in the same words, a message wake's included: that task is what makes the architect's
// delivery a retro wake's, which retroWakeOwed reads as the wake still owed.
func TakenOverWakeTask(kind, detail, task string) string {
	told, _ := retellWakeTask(kind, detail, task, StoppedByRelease, stoppedByCancelledRelease)
	return told
}

// retellWakeTask is task, which WakeTask wrote for a wake of kind and detail whose session from
// stopped, as WakeTask writes the same wake for a session that to stopped, and whether task begins
// with WakeTask(kind, detail, from). It renders WakeTask both ways and cuts no words out of a
// sentence: WakeTask(kind, detail, from) is cut from the start of task as one prefix,
// WakeTask(kind, detail, to) takes its place, and what follows the wake's own text, such as the
// review round's sentences, stays. A task that does not begin with WakeTask(kind, detail, from) is
// answered as it is, with false, so a new wake kind or new words of WakeTask need nothing here.
func retellWakeTask(kind, detail, task string, from, to WakeStop) (string, bool) {
	rest, ok := strings.CutPrefix(task, WakeTask(kind, detail, from))
	if !ok {
		return task, false
	}
	return WakeTask(kind, detail, to) + rest, true
}

// listenerWake applies one wake report of the Envoy listener (intake.ListenerWake). A
// `listener_ready` report is the positive liveness signal R7's gate reads and wakes nothing. A
// role or agent report names a role token or a session, and this daemon acts only on one of its
// own claims under that name: every daemon consumes the subject, because the listener does not
// know which daemon owns a session and must not learn.
//
// A live claim whose pod a release is still taking makes the report wait for the release to end
// (listenerWakeInRelease). Any other claim of that name the report marks for the message it
// carried, in this transaction and whatever the claim's state (markMessage, dispatch://INFRA-5682
// R1), so a wake of the claim that already waits in the pacing moves to the message queue. A
// claim that is released is woken as well (listenerWakeReleased), and the start that wake queues
// finds the claim marked. A role report that names a claim that is not released may still name the
// architect of a tree root the tree's close took over, which the wake of a retro's finding brings
// back while its tree takes it (retroWake).
//
// The claim in a release is read first, and the claim of that name in any state only when there
// is none. The two reads are two statements of one READ COMMITTED transaction, so a release can
// record the claim as released between them. A claim moves only from live to released, so in
// this order the first read finds it live or the second finds it released. In the other order,
// the first read could find it live and the second, once the release recorded it, miss it, and
// the report would wake nothing.
func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	if fact.Kind == intake.ListenerWakeReady {
		return intake.Result{}, e.cfg.Pods.RecordListenerReady(ctx, tx, fact.At)
	}
	kind, detail := pods.WakeRoleMessage, fact.Role
	readInRelease, readNamed := e.cfg.Pods.ClaimInReleaseByToken, e.cfg.Pods.ClaimByToken
	if fact.Kind == intake.ListenerWakeAgent {
		kind, detail = pods.WakeAgentMessage, fact.Session
		readInRelease, readNamed = e.cfg.Pods.ClaimInReleaseBySession, e.cfg.Pods.ClaimBySession
	}
	held, marked, found, err := readInRelease(ctx, tx, detail)
	if err != nil {
		return intake.Result{}, err
	}
	if found {
		return intake.Result{}, e.listenerWakeInRelease(ctx, tx, held, marked, kind, detail, fact)
	}
	named, found, err := readNamed(ctx, tx, detail)
	if err != nil || !found {
		return intake.Result{}, err
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	switch {
	case named.Released():
		return intake.Result{}, e.listenerWakeReleased(ctx, tx, named, kind, detail)
	case fact.Kind == intake.ListenerWakeRole:
		return intake.Result{}, e.retroWake(ctx, tx, named)
	}
	return intake.Result{}, nil
}

// markMessage marks the claim token for the message a listener's report carried, which has
// waited since at (Pods.MarkMessage), and once the fact commits tells the claim's machine the mark
// the store holds (Config.MessageMarked).
func (e *Engine) markMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) error {
	mark, err := e.cfg.Pods.MarkMessage(ctx, tx, token, at)
	if err != nil {
		return err
	}
	if notify := e.cfg.MessageMarked; notify != nil && !mark.IsZero() {
		store.OnCommit(ctx, func() { notify(token, mark) })
	}
	return nil
}

// listenerWakeReleased wakes the released claim a listener's report names. It reads the issue and
// hands it to wakeReleased, so the wake reads the issue once, and wakeReleased reads every gate,
// the start the outbox already holds for the claim among them (Pods.StartQueued). The report's own
// time (fact.At) is not the resume's time: wakeReleased records the take's.
func (e *Engine) listenerWakeReleased(ctx context.Context, tx pgx.Tx, released supervise.Claim, kind, detail string) error {
	issue, err := e.store.Issue(ctx, tx, released.Issue)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.wakeReleased(ctx, tx, issue, released, kind, detail)
	return err
}

// listenerWakeInRelease is a report that found held, a live claim whose issue's release mark,
// marked then, still stands (Pods.ClaimInReleaseBySession, Pods.ClaimInReleaseByToken). A release
// stops a role's process before it records the claim as released, and that record waits for the
// stop to end. The report is then applied again after wakeRetryInRelease (intake.RetryLater,
// Waiting): once the release records the claim, the report marks and wakes it, and once a cancel
// ends the release, the report finds the claim live or its start queued, and marks it. A report
// still in that gap WakeHeldForRelease after its own time drops its wake with one warning, once
// the fact that drops it commits, and marks the claim as every other report marks the claim it
// names (markMessage): the message still waits for the role, whatever wake brings it back.
func (e *Engine) listenerWakeInRelease(ctx context.Context, tx pgx.Tx, held supervise.Claim, marked time.Time, kind, detail string, fact intake.ListenerWake) error {
	deadline := fact.At.Add(WakeHeldForRelease)
	if !e.now().Before(deadline) {
		e.warnOnCommit(ctx, "wake: a wake that came during a release was dropped: the release did not end within 15 minutes of the report",
			"issue", held.Issue, "role", held.Role, "kind", kind, "detail", detail, "report", fact.Report, "at", fact.At)
		return e.markMessage(ctx, tx, held.Token, fact.At)
	}
	return &intake.RetryLater{After: wakeRetryInRelease, Waiting: true, Err: fmt.Errorf(
		"the %s wake for %s finds %s's %s in a release marked at %s; it is applied again until the release ends, at the latest until %s",
		kind, detail, held.Issue, held.Role, marked.UTC().Format(time.RFC3339), deadline.UTC().Format(time.RFC3339))}
}

// wakeOnSettlement wakes a released pod on a CI settlement the daemon records for the head of its
// issue's pull request, which is R2. It runs before the settlement is applied, so the woken role
// is told of the settlement the same transaction records.
//
// A settlement wakes only where it is the settlement checks applies for the record's head: the
// wake builds the candidate checks applies (settlementCandidate) and asks the apply step itself
// (classify.ApplyCheckSettlement), and wakes only when that applies it and leaves the record with
// the settlement's head as its head and as the head its checks stand at. The second half is not
// implied by the first while a head run is open, where applied says only that the replay with the
// settlement changed the judgement. The answer is read and dropped here: checks applies the
// settlement and stores it in this same transaction. So a settlement of another head wakes
// nobody, whether an old head's or one of a head the record has not reached yet (its synchronize
// has not arrived), and checks' drop line names it (logUnappliedSettlement); and a redelivery of a
// settlement already applied wakes nobody either, since it applies nothing (dispatch://INFRA-4135
// R4; dispatch://INFRA-945 R3 item 2 wakes on a settlement the daemon records for the head of the
// issue's pull request). Nor does a settlement that applies and whose only change is runs of
// checks it names skipped, each new to the head or a newer run of its name, beside newer runs of
// checks that keep the word success (settledView.changesOnlySkippedRuns,
// dispatch://INFRA-6293 R6): every review, each reply to a review thread among them, starts a
// Large PR lanes run whose jobs skip on all but a trusted approval of a large pull request, and
// every title or body edit runs pr-title again, a newer run that stays success, beside the
// skipped run of the Large PR label job; checks tells no role of such a settlement (tellChecks),
// and a wake whose task named it would be that CI message by another road, bringing a pod back
// for a settlement that says nothing new of the head's CI: its skipped checks ran nothing, and
// each other check it ran again stayed success. A newer settlement in which no run changed still
// wakes, and so does one whose only change is newer runs that keep their word, with no skipped
// run among them. So does one in which a check told failed or cancelled, or by any word but
// success, has a newer run, whatever skipped runs stand beside it: a re-run that fails again
// settles so, beside newer runs of the jobs that depend on it, which `gh run rerun --failed` runs
// again and which skip again, and beside the skipped runs of a review or an edit that landed
// while it ran; the worker that re-ran the red check is woken by that result, as
// skills/legion-worker/references/results.md says, even where its line is the one told already
// and checks tells no role of it.
//
// The settlement wakes the claim whose business it is (settlementWaker): the worker of the issue's
// open phase; at a step of the owner's other than its acceptance (record.Issue.OwnersPlace: a step
// of the key owner, the owner's retro), the owner, the issue's own architect by rule
// (record.OwnerClaim), which does the step as a worker of its role would and so waits for the
// checks as that worker waits; or, while the issue stands in accepting, which no worker holds, the
// architect that owns its acceptance, which reads the settlement as the evidence its sign_off or
// its move back weighs. Without that wake an approved issue whose checks settle after its
// architect's pod was released waits until something else wakes the architect, since the outbox
// ends a role message to a released role undelivered (the daemon's outbox.roleMessage): INFRA-5570
// waited so on 2026-11-28 from its checks going green at 22:07Z until another agent woke its
// sub-architect at 23:05Z. An architect at no such place reads the settlement from its own
// notices. The worker is the claim of the agent that works the phase's step (Engine.workerClaim),
// and the architect its own claim, and each is woken only where it stands released: another
// released claim of the worker's role, an earlier version's agent, does not work the step. The
// architect is woken whatever run its claim served last, since an architect is told its steps by
// notices, which no delivery of a run carries. A head that settles again as each of its checks
// finishes wakes the pod no second time, because the claim's resume is still open. It answers the
// claim it woke, "" where it woke none: that claim's task names the settlement, so the
// settlement's role messages leave it out, whichever of its roles they name (tellChecks).
//
// Asking the apply step also keeps a settlement delivered late, or replayed from a message the
// intake gave up on, however late, from waking anyone where the record will not take it for the
// pull request's head now (dispatch://INFRA-1575 R1): one of a head the pull request has left, or
// one of its head older than what the record already took. The apply step weighs it against the
// fence the record would apply it to (classify.SettlementFor), which is the one the record
// remembers for the head when its fence was reset, so it is stale exactly where it is with the
// fence standing, and the woken worker's task would otherwise name a verdict that is no longer
// the head's.
func (e *Engine) wakeOnSettlement(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecks) (claim.Token, error) {
	if e.cfg.Pods == nil || fact.HeadSHA == "" {
		return "", nil
	}
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return "", err
	}
	if settled, applied := classify.ApplyCheckSettlement(*pr, settlementCandidate(fact)); !applied ||
		settled.CheckedHead != fact.HeadSHA || settled.HeadSHA != fact.HeadSHA ||
		settledViewOf(settled).changesOnlySkippedRuns(settledViewOf(*pr)) {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	wakes, role, err := e.settlementWaker(ctx, tx, issue)
	if err != nil || role == "" {
		return "", err
	}
	// A worker is woken only while it serves the issue's current run. An architect's claim serves
	// no run that says whether it owns the acceptance or the step: a child's own architect is
	// launched with no task (childArchitectStart) and hears its catch-up and its notices as notices,
	// so it confirms no task of a run, the owner walk, which chose it, reads no generation either,
	// and the owner at a step of its own is the issue's own architect by rule (record.OwnerClaim),
	// whatever run its claim served last.
	var worker claim.Token
	if role == claim.RoleArchitect {
		worker, err = stepClaim(*wakes, wakes.Key, claim.RoleArchitect)
	} else {
		worker, err = e.workerClaim(ctx, tx, *wakes, role)
	}
	if err != nil {
		return "", err
	}
	released, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(worker))
	if err != nil || !found || !released.Released() || (role != claim.RoleArchitect && released.ServingGeneration != issue.Generation) {
		return "", err
	}
	// The role is the settlement's to tell only when this call is what woke it: a wake another
	// pass took is already bringing the pod back with a task of its own, and a claim this
	// settlement did not wake is told as any live role is (tellChecks).
	//
	// A list of commit statuses the decoder could not read names none, and the pull request keeps
	// the statuses it holds for the head when the settlement is applied, since a context a
	// settlement leaves out stays as it is kept (classify.ApplySettlement), so the task names the
	// failed ones of those, as the CI message does.
	if fact.StatusesUnread {
		fact.Statuses = keptStatuses(*pr, fact.HeadSHA)
	}
	detail := settlementDetail(fact)
	if role == claim.RoleArchitect && issue.Phase == phase.Accepting {
		detail = acceptanceSettled(fact, pr.Number, issue.Key)
	}
	woken, err := e.wakeReleased(ctx, tx, wakes, released, pods.WakeChecks, detail)
	if err != nil || !woken {
		return "", err
	}
	return worker, nil
}

// settlementWaker is the claim a CI settlement of issue's pull request wakes where that claim is
// released, as the issue whose claim it is and the claim's role, and no role where it wakes none.
// At a step of the owner's other than its acceptance (record.Issue.OwnersPlace: a step of the key
// owner, the owner's retro) it is the owner, issue's own architect by rule (record.OwnerClaim),
// which does the step as a worker of its role would. Elsewhere it is the worker of issue's open
// phase (OpenRoleOf), which at step is the role of the running step, a role of the deployment
// among them. An issue in the workflow that stands in accepting, a phase the architect holds,
// wakes the architect that owns its acceptance (owningArchitect, the one tellChecks tells): issue's
// own architect while its claim holds its role, a released claim among them (supervise.HoldsRole),
// else the nearest one above it whose claim does, else the tree root's. The wake is that owner's,
// of its own issue at its own generation (wakeReleased), since its pod is that issue's. Admitted,
// the architect's other phase, has no pull request that settles, and every other phase has no role
// a settlement wakes.
func (e *Engine) settlementWaker(ctx context.Context, tx pgx.Tx, issue *record.Issue) (*record.Issue, claim.Role, error) {
	if issue.OwnersPlace() && issue.Phase != phase.Accepting {
		return issue, claim.RoleArchitect, nil
	}
	if role := OpenRoleOf(*issue); role != "" {
		return issue, role, nil
	}
	if issue.Phase != phase.Accepting || !record.InWorkflow(*issue) {
		return nil, "", nil
	}
	key, err := e.owningArchitect(ctx, tx, *issue)
	if err != nil {
		return nil, "", err
	}
	if key == issue.Key {
		return issue, claim.RoleArchitect, nil
	}
	owner, err := e.store.Issue(ctx, tx, key)
	if err != nil || owner == nil {
		return nil, "", err
	}
	return owner, claim.RoleArchitect, nil
}

// acceptanceHead opens the detail of an architect's settlement wake (acceptanceSettled), which
// names the pull request first, since an architect can own the acceptance of an issue beneath its
// own: WakeTask then says the settlement is on the head of that pull request (settledOn), never on
// "your pull request". A worker's detail opens with the head (settlementDetail), which never
// begins so.
const acceptanceHead = "the head of pull request #"

// settledOn is what WakeTask says a CI settlement wake's detail is on: the detail itself where it
// names its pull request first (acceptanceHead), else the woken worker's own pull request's head,
// and then the detail. It reads the detail alone, so each retell of a wake's task, which renders
// WakeTask again from the kind and the detail its start records (retellWakeTask), writes the same
// words.
func settledOn(detail string) string {
	if strings.HasPrefix(detail, acceptanceHead) {
		return detail
	}
	return "your pull request's head: " + detail
}

// acceptanceSettled is the detail of the task of an architect a settlement woke (settlementWaker).
// It names first the pull request and the issue the settlement is of (acceptanceHead), since an
// architect can own the acceptance of an issue beneath its own; then what the settlement came to,
// as settlementDetail says it but with each check name and each commit status context quoted
// (strconv.Quote), since an architect's task has no older wording to keep; then the acceptance the
// architect owes, in the words of its catch-up (TreeCatchUp), with the issue named again, so that
// the sentence does not read as a skipped check's or a commit status's.
func acceptanceSettled(fact intake.PullRequestChecks, number int, issue string) string {
	return fmt.Sprintf("%s%d of %s: %s; %s waits in accepting for your acceptance, which no worker gives: "+
		"read the evidence, then sign_off or request_backward_move", acceptanceHead, number, issue, describeSettlement(fact, strconv.Quote), issue)
}

// settlementDetail names the head and what its settlement came to, which is what the woken role's
// task carries: the checks the settlement names failed, then the ones it names cancelled, and
// `passed every check` when it names neither. After either of the first two it names each failed
// commit status of fact.Statuses (record.CommitStatus.Failed), in context order: the
// settlement's own, or, where the decoder could not read its list, the ones the pull request keeps
// for the head (wakeOnSettlement). A settlement that names a failed status and neither a failed
// nor a cancelled check run says the head passed every check run and then names the statuses,
// since the head did not pass every check. With no failed status the text is the one it was before
// the daemon read statuses.
//
// A check whose run GitHub skipped is named skipped, in name order, with the sentence that a
// skipped check ran nothing on this head, after the failed or the cancelled checks and before the
// failed statuses. A run of fact.CheckRuns that neither Failing nor Cancelled names is skipped
// when its conclusion is skipped (record.RunSkipped: the settlement's skipped group named it) or
// when GitHub's word for it is skipped (record.AttemptRun.GitHubConclusion): a settlement whose
// skipped group the decoder could not read carries the word and no skipped conclusion, and the CI
// message the roles are told names such a run by its word (settledChecks, shownAs), so the task
// names it skipped too and the two texts agree. Where the settlement names no check failed or
// cancelled the text then says the head had none, and never that it passed every check or every
// check run: a skipped check ran nothing, and a woken role that read it as a pass would believe a
// suite held back for the merge queue passed on a head where it never ran (dispatch://INFRA-4135
// R1).
//
// Each skipped name is quoted as a Go string (strconv.Quote), as the CI message quotes every
// check name: a check run's name is whoever wrote the workflow's text, and this task is read into
// an agent's prompt, so the quotes bound it, and a quote or a newline inside it is escaped rather
// than closing the one around it. The failed and cancelled names, and the failed commit status
// contexts, stay unquoted in a worker's task, as they were before the daemon read the skipped
// group, so a settlement with no skipped run gives the task it gave before, word for word
// (dispatch://INFRA-4135 R3), whatever other word GitHub gave each run: the word of a check that
// passed (success or neutral, which R1 counts as passed) adds nothing to `passed every check`, and
// the CI message is where each check is named by its word. An architect's task quotes them too
// (acceptanceSettled).
func settlementDetail(fact intake.PullRequestChecks) string {
	return describeSettlement(fact, func(name string) string { return name })
}

// describeSettlement is settlementDetail's text, with each failed or cancelled check name and
// each failed commit status context written as name writes it; a skipped name is always quoted.
func describeSettlement(fact intake.PullRequestChecks, name func(string) string) string {
	named := func(list []string) string {
		written := make([]string, len(list))
		for i, one := range list {
			written[i] = name(one)
		}
		return strings.Join(written, ", ")
	}
	head := fact.HeadSHA
	if len(head) > 12 {
		head = head[:12]
	}
	var failed []string
	for _, status := range fact.Statuses {
		if status.Failed() {
			failed = append(failed, status.Context)
		}
	}
	slices.Sort(failed)
	var skipped []string
	for _, run := range fact.CheckRuns {
		ranNothing := run.Conclusion == record.RunSkipped || run.GitHubConclusion == string(record.RunSkipped)
		if ranNothing && !slices.Contains(fact.Failing, run.Name) && !slices.Contains(fact.Cancelled, run.Name) {
			skipped = append(skipped, run.Name)
		}
	}
	slices.Sort(skipped)
	for i, name := range skipped {
		skipped[i] = strconv.Quote(name)
	}
	var detail string
	switch {
	case len(fact.Failing) > 0:
		detail = head + " failed " + named(fact.Failing)
	case len(fact.Cancelled) > 0:
		detail = head + " had " + named(fact.Cancelled) + " cancelled"
	case len(skipped) > 0:
		detail = head + " had no failed or cancelled check"
	case len(failed) > 0:
		detail = head + " passed every check run"
	default:
		return head + " passed every check"
	}
	if len(skipped) > 0 {
		detail += "; skipped " + strings.Join(skipped, ", ") + ": " + skippedRanNothing
	}
	switch len(failed) {
	case 0:
		return detail
	case 1:
		return detail + "; failed commit status " + name(failed[0])
	default:
		return detail + "; failed commit statuses " + named(failed)
	}
}

// podBackstopDue wakes a released pod on its backstop, which is R5: backstop_minutes after the
// release, whatever else did or did not happen. That is for a claim that owes its phase work: a
// claim that owes it nothing — its completion recorded while the issue stays in the phase, a
// merge forward holding it, its merging finished by a merged pull request, behind its entry or
// still serving an earlier run (record.PhaseOwed) — is armed no backstop (internal/daemon's
// armBackstops, dispatch://INFRA-2746 R1), since any work it gets later comes as a task or a
// message of the daemon's, which wakes the pod once it is sent. Two kinds of such claim are the
// exception, each holding a task of the issue's run and phase that no turn has confirmed and that
// nothing else sends again, a task of the phase or a task of news alone; internal/daemon's
// getsBackstop is the one statement of that rule. The row is fired under a conditional update, so
// a backstop two passes read fires once, and the row survives a restart, so one that came due
// while the daemon was down fires at the first pass after it starts. The claim it wakes is the one
// it was armed for, where that claim stands released: a worker's is the fact's (fact.Claim, the
// claim BackstopTargetAt read at the release, the one the record gives the open phase's step), and
// an architect's is the owner's by rule (below).
//
// The backstop of an issue the daemon records as waiting on another issue
// (record.Issue.ReleasedForWaitAt) wakes its pod only WaitSilenceBound after the release armed
// it (backstopWaits), in place of backstop_minutes (dispatch://INFRA-2746 R9). Inside that bound
// the fact leaves the row unfired and is not spent (intake.Result.Unspent), so the next wake tick
// reads the same row again: past the bound it wakes the pod, and once the mark clears, at the
// issue's next slot, it wakes the pod at the first tick after. The wake tick passes over such a
// row itself (internal/daemon's fireDueBackstops), so this is the rule for a tick whose read of
// the mark was older than this transaction.
//
// A backstop of an issue that waits for its admission slot fires and wakes no one. The issue gave
// its slot back to wait on another, or had its work come back, and owes its worker a start that the
// outbox holds until the slot comes (Pods.SlotWaitingStarts); the idle rule releases its pod
// meanwhile. A wake would tell that worker to take up its phase while the admission cap says the
// issue may not run, and its pod would go idle, be released and be woken again, each idle period
// and backstop, for the whole wait. The slot's start brings the worker back, with its task. An
// issue the daemon records as waiting on another issue owes no such start while that mark stands,
// so its backstop is read by the bound above first.
//
// Only a start of the issue's current work counts: one of its run (generation) that the issue
// holds by the rule's one statement (record.Issue.HoldsQueued), so of its phase and, at the phase
// step, of the role of the step its task stands at. Every role a deployment defines runs as the one
// phase step, so a task moved from one such role's step to another's in one run leaves the first
// role's start at the same phase and run. Any other start stays in the outbox until admission
// finishes it without acting (admit's finishFencedStarts, which asks the same question of the same
// rows), which a pause defers and a dead lane's lease delays, so it brings no worker back; a
// backstop it silenced would leave the released worker with nothing to wake it once that row goes.
// The run and HoldsQueued are the whole judgement here although finishFencedStarts also finishes a
// row whose issue left the workflow or whose tree lingers, and one a retired claim's stop outlived:
// the wake refuses the first two itself (wakeReleased reads pods.InWorkflowNotLingering), and a
// retired claim is never the released claim the backstop wakes.
//
// The backstop of an architect is an owner's: the release of its pod armed it for the owner at a
// step of its own (BackstopTarget), or the first wake tick after the boot armed it for an owner the
// release before released with none (internal/daemon's armMissedOwnerBackstops). The claim its fire
// wakes is the owner by that same rule, the issue's own architect (record.OwnerClaim), read from
// the issue, as a backstop that names a role alone (an architect's) reads it, so it needs no claim
// in the fact. Its fire tells the owner its step and wakes it only where the owner is silent
// (ownerBackstopFired).
func (e *Engine) podBackstopDue(ctx context.Context, tx pgx.Tx, fact intake.PodBackstopDue) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	waits, err := e.backstopWaits(ctx, tx, fact)
	if err != nil || waits {
		return intake.Result{Unspent: waits}, err
	}
	fired, err := e.cfg.Pods.FirePodBackstop(ctx, tx, fact.ID)
	if err != nil || !fired {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	token := fact.Claim
	if fact.Role == claim.RoleArchitect {
		if token, err = record.OwnerClaim(*issue); err != nil {
			return intake.Result{}, nil
		}
	}
	released, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(token))
	if err != nil || !found || !released.Released() {
		return intake.Result{}, err
	}
	starts, err := e.cfg.Pods.SlotWaitingStarts(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if slices.ContainsFunc(starts, func(s store.WaitingStart) bool {
		return s.Generation == issue.Generation && issue.HoldsQueued(s.Role, s.Phase)
	}) {
		e.logOnCommit(ctx, "wake: the backstop of an issue that waits for its admission slot wakes no one; the slot's start brings the role back",
			"issue", fact.Issue, "role", fact.Role)
		return intake.Result{}, nil
	}
	if fact.Role == claim.RoleArchitect {
		return intake.Result{}, e.ownerBackstopFired(ctx, tx, issue, released)
	}
	detail := fmt.Sprintf("the backstop armed for %s's %s came due", fact.Issue, fact.Role)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail)
	return intake.Result{}, err
}

// backstopWaits is whether the backstop fact names a row of an issue the daemon records as
// waiting on another issue that was armed less than WaitSilenceBound ago. The mark is read first,
// so the backstop of every other issue reads one record and no arm time. A row that is no longer
// open waits for nothing: FirePodBackstop then fires nothing.
func (e *Engine) backstopWaits(ctx context.Context, tx pgx.Tx, fact intake.PodBackstopDue) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.ReleasedForWaitAt == nil {
		return false, err
	}
	armed, open, err := e.cfg.Pods.PodBackstopArmedAt(ctx, tx, fact.ID)
	if err != nil || !open {
		return false, err
	}
	return !PastBound(armed, WaitSilenceBound, e.now()), nil
}

// wakeReleased is the one act every wake of this file performs. issue is the issue of released,
// which the caller read and hands in. It reads every gate of a wake, on that one issue: the claim
// the caller read is released, its issue is one this daemon records (the caller reads no record of
// another project's issue, and then does not call this), its tree is live — neither the issue nor
// its root has left the workflow and neither lingers (pods.InWorkflowNotLingering) — and the claim
// is not already coming back on a start the outbox holds for it (Pods.StartQueued, which reads a
// start by the claim it names, and by its role for one an earlier daemon queued naming none). A
// pod in any other state is a close's to stop or an operator's to resume, never a wake's — but one:
// a retro after a close holds the pod of its own agent, released once its turn ended, and of the
// tree root's architect while its tree takes the wake of a retro's finding (RetroWakeOf: a retro
// after a close of the tree open, or the last one ended within the hour). Such a wake's start is
// marked as the retro's (record.SuperviseRequest.RetroRun for its agent, RetroWake for the
// architect), which the outbox fences on the retro's record rather than on the issue's standing.
//
// The start the outbox holds is read for every kind of wake: a listener's report, a CI settlement
// and a backstop. A cancelled release queues a start for each claim it suspended, and the claim
// reads `released` until that start runs (store.CancelIssueRelease). The pod never went away, so a
// wake taken then would record a resume of a pod no release took and queue a second start for a
// claim that needs neither. A start a wake already queued is such a start too, and so is an
// architect's start, but not an architect's start queued for news alone, which can finish without
// acting (Pods.StartQueued). Such a wake takes nothing and answers false, and what each kind owes
// the role still reaches it. A listener's report is of a message Envoy keeps or stores for the
// role, which reaches the session the start brings back. A CI settlement that woke no role is told
// to the phase's worker by a role message, as it is told to any live role (tellChecks, which tells
// every role a settlement did not wake). A backstop owes the role only its return, which the start
// brings. The start is read after the release mark's lock (PauseOfWake), as the delivery wake
// reads it (store.Store.TakeDeliveryWake): a cancel that held the mark has committed its start
// before this read begins.
//
// A claim of another project's issue, which the operator's spawn makes under this daemon's token
// and a project's pause stops as released, finds no record here, even where the database it shares
// with that project's daemon holds that daemon's record of the issue: the daemon's store reads no
// record of another project (internal/daemon's projectRecords, which says why). Read as this
// daemon's, that record would also leave the resume this wake took open, refusing every later wake
// of the role. So such a wake is refused as the wake of every operator's spawn of an issue with no
// record is: it takes nothing and queues nothing. What brings such a claim back is what brings back
// every operator's spawn: the resume of the pause that stopped it owing a launch
// (internal/daemon's resumeOwedSpawns), or the operator's own resume or delivery
// (`legion claims resume`, `legion claims deliver`).
//
// A wake of a role whose resume is already open wakes nothing a second time: that pod is coming
// back, and the start row of the wake that took it carries the task. A wake that takes it records
// itself against the release it ends and cancels the woken role's backstop (Pods.TakePodWake), and
// writes the one outbox row that resumes the role and gives it the task naming the wake. Both are
// this transaction's, so a wake this daemon took is a wake whose start row is queued: a take that
// committed without one is what wedges a role, which is why the outbox's own delivery wake, which
// resumes a claim in process instead, heals a refused wake (wakeForDelivery).
//
// The resume's time is the take's: the engine's clock now (e.now()). The stuck warning
// (internal/daemon's warnStuckResumes) and the stranded report (Stranded, StrandedReleaseWake)
// count from it, and the pod starts to come back at the take. A wake taken while its release
// stands is dated again: one taken after a release recorded the role as `released` and before
// that release's teardown recorded it. Its start waits for the teardown, so its pod starts to come
// back only when the release takes the old pod. The release's record therefore moves the resume's
// time and its stuck clock to the release's own time where they are earlier
// (store.Store.RecordPodRelease). A listener's report has a time of its own
// (intake.ListenerWake.At). That time stays the report's: it bounds how long the report waits for
// a release (listenerWakeInRelease), and that wait's warning names it. It is never the resume's
// time, because a report can wait up to WakeHeldForRelease before the take, and a stuck rule that
// counted that wait would report a pod that is still being built.
//
// Which pause holds the wake is the store's one rule of it (Pods.PauseOfWake, decision 15 of
// dispatch://INFRA-3759), read on this fact's own transaction. A wake of this file is taken for no
// outbox row, so it passes no row's mark. A held wake is recorded on the resume, which pairs with
// no release, and on the start row, which the outbox holds while a pause stands: what kept the
// role down was the pause, not a release. The pause that stopped the role is also what the task
// names as what stopped the session (WakeTask, decision 16): the pause where one stopped it, and
// the release otherwise. PauseOfWake reads the issue's newest release, so it locks the issue's
// release mark first, and the close and the take below run under that lock.
//
// One row would refuse a wake wrongly, and it is closed before the take rather than read out of a
// refusal: the resume of a pod that has gone away. A release of a pod no claim of the issue can
// use ends no wake and so closes no resume, and it still takes the pod, leaving a row that would
// otherwise refuse every later wake of that role — a CI settlement queueing nothing, and R5's
// backstop spent on a refusal, since podBackstopDue fires the row before it calls this. So each
// wake first closes a resume of this role written before the issue's newest release, recorded or
// given up on (Pods.ClosePodGoneResume), which matches nothing while a pod is on its way back,
// since such a resume was itself written after every release there is, or dated to the give-up of
// the release it was taken under.
func (e *Engine) wakeReleased(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim, kind, detail string) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return false, err
	}
	var retroRun uint64
	var retroWake bool
	if !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		if retroRun, retroWake, err = RetroWakeOf(ctx, e.store, tx, *issue, released.Token, e.now()); err != nil || retroRun == 0 && !retroWake {
			return false, err
		}
	}
	pause, stopping, err := e.cfg.Pods.PauseOfWake(ctx, tx, issue.Key, released.Token, 0)
	if err != nil {
		return false, err
	}
	queued, err := e.cfg.Pods.StartQueued(ctx, tx, issue.Key, released.Token, released.Role, issue.Generation)
	if err != nil {
		return false, err
	}
	if queued {
		e.logOnCommit(ctx, "wake: the role is coming back on a start already queued; this wake takes nothing",
			"issue", issue.Key, "role", released.Role, "claim", released.Token, "kind", kind, "detail", detail)
		return false, nil
	}
	newest, closed, err := e.cfg.Pods.ClosePodGoneResume(ctx, tx, issue.Key, released.Token, released.Role)
	if err != nil {
		return false, err
	}
	if closed {
		e.warnOnCommit(ctx, "wake: a pod went away under an open resume of a released role; this wake closes that resume and takes its own",
			"issue", issue.Key, "role", released.Role, "newest_release", newest, "kind", kind, "detail", detail)
	}
	taken, err := e.cfg.Pods.TakePodWake(ctx, tx, issue.Key, released.Role, released.Token, kind, e.now(), pause)
	if err != nil || !taken {
		return false, err
	}
	stop := StoppedByRelease
	if stopping != 0 {
		stop = StoppedByPause
	}
	e.logOnCommit(ctx, "wake: a released pod is coming back", "issue", issue.Key, "role", released.Role, "claim", released.Token,
		"kind", kind, "detail", detail, "pause", pause, "stopped_by_pause", stopping)
	row := wakeRow(*issue, released.Role, released.Token, kind, detail, pause, WakeTask(kind, detail, stop))
	row.RetroRun, row.RetroWake = retroRun, retroWake
	// The owner's claim kept for the retro after its issue's close is told that retro only as an
	// owner-step (tellOwner), so its wake only launches it: the ready of the launch tells the
	// owner-step to a session that was not told it (claimReady), and no task of the wake's own
	// reaches the owner beside it.
	if retroRun != 0 && released.Role == claim.RoleArchitect {
		row.Task = ""
	}
	return true, e.enqueue(ctx, tx, issue.Key, row)
}

// BackstopTarget is who a backstop of issue's pod is armed for, as a role and, where one claim is
// meant by rule, its token: where the owner works its place (record.Issue.OwnersPlace: a step of
// the key owner of any role, the owner's retro, or an acceptance the owner does) the architect and
// the owner's token, the issue's own architect by rule (record.OwnerClaim), since an architect is
// told its steps by notices, which no delivery of a run carries, and the step may wait on
// something no CI settlement reports; the fire of that backstop tells the owner its step only where
// the owner is silent (ownerBackstopFired), so an owner whose children's notices keep it busy is
// not woken for nothing; at any other place the worker of the open phase (OpenRoleOf) and no
// token, since its claim is read from the record (BackstopTargetAt); and no role where none is
// armed.
func BackstopTarget(issue record.Issue) (claim.Role, claim.Token) {
	if issue.OwnersPlace() {
		owner, err := record.OwnerClaim(issue)
		if err != nil {
			return "", ""
		}
		return claim.RoleArchitect, owner
	}
	return OpenRoleOf(issue), ""
}

// BackstopTargetAt is the claim a backstop of issue's pod is armed for, as its role and its token,
// read in tx: the owner's where BackstopTarget names it, and otherwise the claim the record gives
// the step of the open phase's role (record.ReadWorkerClaim over the issue's phases rows), which can
// be a keyed agent's, whose token names another role, beside the role's own claim of an earlier
// version of the plan, so a role does not name it. Every path that arms a backstop reads it: the
// release (the daemon's armBackstops, in a transaction of its own), a pause's stop of a released
// claim (the daemon's projectPause.stopTx) and a cancel of a release while the project is paused
// (store.ReleaseCancelPause.BackstopTarget, which the daemon's outbox reads the issue's record for
// in the cancel's own transaction). project is the project's token, as record.WorkerClaim takes it.
// A worker's claim then gets one only where the daemon's getsBackstop says so; the owner's is
// armed without asking it, since its claim is no phase's worker.
func BackstopTargetAt(ctx context.Context, phases record.PhaseReader, tx pgx.Tx, project string, issue record.Issue) (claim.Role, claim.Token, error) {
	role, owner := BackstopTarget(issue)
	if role == "" || owner != "" {
		return role, owner, nil
	}
	worker, err := record.ReadWorkerClaim(ctx, phases, tx, project, issue.Key, role)
	if err != nil {
		return "", "", fmt.Errorf("the %s of %s: %w", role, issue.Key, err)
	}
	return role, worker, nil
}

// RetroBackstopTarget is the claim a backstop of issue's pod is armed for where issue is out of
// the workflow and BackstopTarget names none, read in tx: the owner's claim (record.OwnerClaim)
// where the retro after the issue's close is open and its agent, the claim the close kept, is the
// owner, and none otherwise. The release of that owner's pod arms the owner's backstop for it (the
// daemon's armBackstops), and its fire tells the owner the retro and wakes it where the owner is
// silent (ownerBackstopFired, owedOwnersStep), as at a step of its own in the workflow.
func RetroBackstopTarget(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue) (claim.Token, error) {
	if record.InWorkflow(issue) {
		return "", nil
	}
	open, err := records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return "", err
	}
	owner, err := record.OwnerClaim(issue)
	if err != nil || open.Agent != owner {
		return "", nil
	}
	return owner, nil
}

// RetroWakeOf is the retro after a close that a wake of issue's claim token is for, at now: run is
// the run of the issue's open retro after its close where token is that retro's agent, and
// architect is true where issue is its tree's root, token is that root's own architect and the tree
// takes the wake of a retro's finding (record.Store.TreeTakesRetroWake: a retro after a close of an
// issue of the tree is open, or the last one ended within the hour Envoy keeps the finding's
// message, pods.RetroWakeWindow, since the retro's agent reports a moment after it publishes);
// neither where the claim serves no such retro. It is the one rule of which claims a retro after a
// close holds the pod for (pods.Standing.RetroHolds), which the workflow's wake of a released claim
// (wakeReleased), its wake of a root architect a role message names (retroWake) and the outbox's
// wake for a delivery it holds (internal/daemon's retroHoldsClaim) each read in their own
// transaction, so they bring the same claims back.
func RetroWakeOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, now time.Time) (run uint64, architect bool, err error) {
	open, err := records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return 0, false, err
	}
	if open != nil && open.Agent == token {
		return open.Generation, false, nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return 0, false, nil
	}
	own, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil || own != token {
		return 0, false, err
	}
	architect, err = records.TreeTakesRetroWake(ctx, tx, issue.Tree, now)
	return 0, architect, err
}

// OpenRoleAt is OpenRoleOf of an issue at phase p whose running step's role is stepRole: the reader
// that holds the two and not the whole issue (pods.IdleView) names the worker of the open phase
// through it. There is no reading of the phase alone: at step the worker is the role the issue's
// plan names, so a reader that names it from the phase names none there, and a role of the
// deployment would get no workspace check and no place first at the pod start gate. It answers
// which role a workspace check reads through and which live claim's phase reminder holds a pod.
// The agent of a retro after a close arms a reminder too, but its issue is done, so this names no
// role for it and its reminder holds no pod. Backstops name their claim through BackstopTarget
// instead, and each writer of one then asks getsBackstop (internal/daemon) about any worker claim,
// told the issue's phase and the role of its running step.
func OpenRoleAt(p phase.Phase, stepRole claim.Role) claim.Role {
	return OpenRoleOf(record.Issue{Phase: p, StepRole: stepRole})
}

// OpenRoleOf is the worker of issue's open phase, and "" where there is none: the role that works
// the issue at its phase (record.Issue.RoleAt), read with the issue, which is the role of the claim
// that works its task's place (at step the role of its running step), and none where that role is
// the architect: at a place the owner works (a step of the key owner, the owner's retro), and at
// admitted and accepting on an issue with no plan rows, which are the architect's own turn rather
// than a worker's, nor for a phase no role works. It is the one statement of "the worker of the
// open phase" each path that brings a worker back to its work reads: which ready claim is sent its
// phase's task (readyWorkerTask), which suspended claim the boot resumes (suspendedPhaseOwners),
// which claim the silence repair prompts (phaseWorkerRecord), which worker a CI settlement wakes
// off the owner's place (settlementWaker, which wakes the owner at a step of its own and the
// architect that owns an acceptance in accepting beside it), which start the pod start gate puts
// first (internal/daemon's workflowRuntime.phaseRole), and which role a release, a pause's stop of
// a released claim and a cancel of a release while the project is paused may arm a backstop for off
// the owner's place (BackstopTarget). So each path that starts or resumes a phase's worker skips
// the owner's step. A held issue stands in held, which no role works, so none of those paths gives
// its worker anything until a release of the hold gives the phase back.
func OpenRoleOf(issue record.Issue) claim.Role {
	if role := issue.RoleAt(issue.Phase); role != claim.RoleArchitect {
		return role
	}
	return ""
}
