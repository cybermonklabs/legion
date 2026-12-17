package workflow

import (
	"context"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The Envoy listener reports each message it holds for a role, an agent or a followed topic. The
// report is a mark on the claim it names, whatever that claim's state (listenerWake): a launch of
// that claim that waits in the daemon's pacing goes ahead of
// the launches that carry no message, because Envoy keeps a role's message an hour and then drops
// it. A role report may also wake the architect of a tree root whose tree takes the wake of a
// retro's finding (retroWake).

// Pods is the daemon's record of its issue pods as the workflow reads and writes it: the claims a
// listener's report names and their message marks, and the notices of a pod's filling volume. The
// daemon hands one in (Config.Pods, the store's own PodRecordsOf), which holds the project as the
// claim-keyed tables spell it, so the engine carries one project and reaches Postgres through an
// interface here as it does through record.Store.
type Pods interface {
	// ClaimByToken and ClaimBySession are the claim a listener's report names, by the role token a
	// message was published to and by the session one was sent to, or that follows the topic one
	// was published on, in whatever state it is. Every daemon reads the report and only the one
	// holding a claim of that name acts.
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	// MarkMessage marks the claim token for an Envoy message that has waited since at, and
	// answers the mark it wrote, or else the mark that stands once it has: the earliest of the
	// marks the role has taken no turn since, and the zero time for a claim that takes none. A mark
	// written where none stood can be one the role has taken a turn since, which stands not at all
	// (the store's MarkClaimMessageTx).
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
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
}

// wakeRow is the outbox row a wake writes: a `start` of the woken role at the generation a start of
// that role serves (record.Issue.GenerationOf: the tree's run for a root's architect, the issue's
// own generation for every other role), naming no phase, carrying the task that says why the role
// came back. It is the same row a phase start writes: the outbox's start executor resumes a
// suspended claim by rule (RequestRuleResume) and delivers the row's task once the relaunched agent
// is ready. Naming no phase keeps the row out of every phase fence: the issue's phase may move
// between the wake and the relaunch, and the wake's task is never the phase's work.
//
// The row is marked with the wake's kind, so the start finishes without acting once a park, a
// close or a moved phase has taken the role over while the row waited, and carries the wake's
// detail beside its kind
// (record.SuperviseRequest.WakeDetail). The outbox holds every start of a paused project.
func wakeRow(issue record.Issue, role claim.Role, kind, detail, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
<<<<<<< ours
		WakeKind: kind, WakeDetail: detail, Pause: pause}
}

// PauseWakeRow is the start a project's pause owes a role it stopped with a launch owed: the row
// the stop transaction writes beside its held wake (pods.WakePause, decision 6 of
// dispatch://INFRA-3759), in wakeRow's shape, marked with the wake's kind and the pause, so it
// finishes without acting once a park, a close or a moved phase has taken the role over (decision
// 10). The outbox holds it while a pause stands, as it holds every start of a paused project. It
// carries no task and no detail: the task the role holds pending, if any, is what its launch
// delivers.
func PauseWakeRow(issue record.Issue, role claim.Role, pause int64) record.SuperviseRequest {
	return wakeRow(issue, role, pods.WakePause, "", pause, "")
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
		return preamble + "The wake is a CI settlement on " + settledOn(detail) + "."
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
	case pods.WakeFollowedTopic:
		return preamble + "The wake is a message published on a topic your session follows (" + codeSpan(detail) +
			") " + away + ". Envoy kept your subscriptions: that message, and every other one published on the topics " +
			"you follow while you were away, reaches this session from its own consumer, possibly before this task."
	case pods.WakeWaitTime:
		return preamble + detail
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
// Three wakes reach the role only through that task: a CI settlement, whose woken role is told no
// message of its own (tellChecks), the backstop, and the time of a declared wait, whose task is the
// wait's own text (waitDue). For those the answer depends on what stopped the session the task was
// written for. A task that begins with WakeTask of the wake for a
// session an idle release stopped (StoppedByRelease) says that the pod was released, which the
// cancel makes false. Its answer is WakeTask of the same wake for a release that did not finish
// (stoppedByCancelledRelease), and then the rest of the task, so the review round's sentences the
// queue appended stay: the retell TakenOverWakeTask makes (retellWakeTask). A task that begins
// with WakeTask of the wake for a session a project's pause stopped (StoppedByPause) was taken
// while the release stood (store.PodRecords.PauseOfWake). It says that the pod was kept. The
// cancel kept the pod, so those words stay true, and the answer is that task as it is: the role
// must still read the settlement, the backstop or the wait's text. A task that begins with neither
// is no task this daemon wrote for that wake, and answers "".
//
// Every other wake answers "": a message wake's message reaches the session anyway, so the
// resume needs none of its text. The text of a message wake for a session a release stopped also
// says that the message came "while your pod was gone", which the cancel makes false. The one
// resume that carries a message wake's task is that of a root architect a retro's finding woke,
// whose builder takes the task from TakenOverWakeTask instead.
func CancelledWakeTask(kind, detail, task string) string {
	if kind != pods.WakeChecks && kind != pods.WakeBackstop && kind != pods.WakeWaitTime {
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
// store.PodRelease.WakeTask), and that the finish of a replacement that took a pod a pause held
// retells (store.Store.FinishPodReplacement): kind and detail are the wake's, as its start records
// them, and task is the task its start carries. A wake of a role that a project's pause stopped,
// taken while a release that recorded the role still stood, or before such a replacement ended the
// pause's hold, is told the pause's words (WakeTask, StoppedByPause), which say that the pod was
// kept. That record, or that finish, is the moment the pod goes: the role comes back in a new pod,
// with a workspace made again from what was pushed (WorkspaceAfterRelease).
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
// role report names a role token, and an agent or followed-topic report names a session. This
// daemon acts only on one of its own claims under that name: every daemon consumes the subject,
// because the listener does not know which daemon owns a session and must not learn.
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
||||||| base
		WakeKind: kind, WakeDetail: detail, Pause: pause}
}

// PauseWakeRow is the start a project's pause owes a role it stopped with a launch owed: the row
// the stop transaction writes beside its held wake (pods.WakePause, decision 6 of
// dispatch://INFRA-3759), in wakeRow's shape, marked with the wake's kind and the pause, so it
// finishes without acting once a park, a close or a moved phase has taken the role over (decision
// 10). The outbox holds it while a pause stands, as it holds every start of a paused project. It
// carries no task and no detail: the task the role holds pending, if any, is what its launch
// delivers.
func PauseWakeRow(issue record.Issue, role claim.Role, pause int64) record.SuperviseRequest {
	return wakeRow(issue, role, pods.WakePause, "", pause, "")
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
	case pods.WakeFollowedTopic:
		return preamble + "The wake is a message published on a topic your session follows (" + codeSpan(detail) +
			") " + away + ". Envoy kept your subscriptions: that message, and every other one published on the topics " +
			"you follow while you were away, reaches this session from its own consumer, possibly before this task."
	case pods.WakeWaitTime:
		return preamble + detail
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
// Three wakes reach the role only through that task: a CI settlement, whose woken role is told no
// message of its own (tellChecks), the backstop, and the time of a declared wait, whose task is the
// wait's own text (waitDue). For those the answer depends on what stopped the session the task was
// written for. A task that begins with WakeTask of the wake for a
// session an idle release stopped (StoppedByRelease) says that the pod was released, which the
// cancel makes false. Its answer is WakeTask of the same wake for a release that did not finish
// (stoppedByCancelledRelease), and then the rest of the task, so the review round's sentences the
// queue appended stay: the retell TakenOverWakeTask makes (retellWakeTask). A task that begins
// with WakeTask of the wake for a session a project's pause stopped (StoppedByPause) was taken
// while the release stood (store.PodRecords.PauseOfWake). It says that the pod was kept. The
// cancel kept the pod, so those words stay true, and the answer is that task as it is: the role
// must still read the settlement, the backstop or the wait's text. A task that begins with neither
// is no task this daemon wrote for that wake, and answers "".
//
// Every other wake answers "": a message wake's message reaches the session anyway, so the
// resume needs none of its text. The text of a message wake for a session a release stopped also
// says that the message came "while your pod was gone", which the cancel makes false. The one
// resume that carries a message wake's task is that of a root architect a retro's finding woke,
// whose builder takes the task from TakenOverWakeTask instead.
func CancelledWakeTask(kind, detail, task string) string {
	if kind != pods.WakeChecks && kind != pods.WakeBackstop && kind != pods.WakeWaitTime {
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
// store.PodRelease.WakeTask), and that the finish of a replacement that took a pod a pause held
// retells (store.Store.FinishPodReplacement): kind and detail are the wake's, as its start records
// them, and task is the task its start carries. A wake of a role that a project's pause stopped,
// taken while a release that recorded the role still stood, or before such a replacement ended the
// pause's hold, is told the pause's words (WakeTask, StoppedByPause), which say that the pod was
// kept. That record, or that finish, is the moment the pod goes: the role comes back in a new pod,
// with a workspace made again from what was pushed (WorkspaceAfterRelease).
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
// role report names a role token, and an agent or followed-topic report names a session. This
// daemon acts only on one of its own claims under that name: every daemon consumes the subject,
// because the listener does not know which daemon owns a session and must not learn.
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
=======
		WakeKind: kind, WakeDetail: detail}
}

// listenerWake applies one wake report of the Envoy listener (intake.ListenerWake). A role report
// names a role token, and an agent or followed-topic report names a session. This daemon acts only
// on one of its own claims under that name: every daemon consumes the subject, because the
// listener does not know which daemon owns a session and must not learn. It marks the claim of
// that name for the message it carried, in this transaction and whatever the claim's state
// (markMessage), so a launch of the claim that waits in the pacing moves
// to the message queue. A role report that names the architect of a tree root the tree's close took
// over wakes it while its tree takes the wake of a retro's finding (retroWake). A report of the
// earlier release's `listener_ready` names no claim and does nothing.
>>>>>>> theirs
func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	name, readNamed := fact.Role, e.cfg.Pods.ClaimByToken
	switch fact.Kind {
	case intake.ListenerWakeAgent, intake.ListenerWakeFollowed:
		name, readNamed = fact.Session, e.cfg.Pods.ClaimBySession
	case intake.ListenerWakeRole:
	default:
		return intake.Result{}, nil
	}
	named, found, err := readNamed(ctx, tx, name)
	if err != nil || !found {
		// A followed-topic report can name a session this daemon never held. Leave no
		// permanent processed mark for a report that did no work here.
		return intake.Result{Unspent: err == nil && fact.Kind == intake.ListenerWakeFollowed}, err
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	if fact.Kind == intake.ListenerWakeRole {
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
		pg.OnCommit(ctx, func() { notify(token, mark) })
	}
	return nil
}

<<<<<<< ours
// listenerWakeReleased wakes the released claim a listener's report names. It reads the issue and
// hands it to wakeReleased, so the wake reads the issue once, and wakeReleased reads every gate,
// the start the outbox already holds for the role among them (Pods.StartQueued). The report's own
// time (fact.At) is not the resume's time: wakeReleased records the take's.
func (e *Engine) listenerWakeReleased(ctx context.Context, tx pgx.Tx, released supervise.Claim, kind, detail string) error {
	issue, err := e.store.Issue(ctx, tx, released.Issue)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.wakeReleased(ctx, tx, issue, released, kind, detail, "")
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
// dispatch://INFRA-6293 R6): checks tells no role of such a settlement (tellChecks), and a wake
// whose task named it would be that CI message by another road, bringing a pod back for a
// settlement that says nothing new of the head's CI: its skipped checks ran nothing, and each
// other check it ran again stayed success. A newer settlement in which no run changed still
// wakes, and so does one whose only change is newer runs that keep their word, with no skipped
// run among them. So does one in which a check told failed or cancelled, or by any word but
// success, has a newer run, whatever skipped runs stand beside it: a re-run that fails again
// settles so, beside newer runs of the jobs that depend on it, which `gh run rerun --failed` runs
// again and which skip again, and beside the skipped runs of a review or an edit that landed
// while it ran; the worker that re-ran the red check is woken by that result, even where its line
// is the one told already and checks tells no role of it.
//
// The settlement wakes the roles whose business it is (settlementWakeRoles): the worker of each
// step that takes work of the task whose branch the pull request is on (the task-filtered steps
// settlementReach reads), and, where that task stands at the owner's acceptance in accepting,
// a step no worker runs, the architect that owns that acceptance, which reads the settlement as the
// evidence its sign_off or its move back weighs. No step of another task is woken by it, whatever
// the plan's count of tasks. A run with no plan rows, and a pull request on a branch no one task of
// the plan holds, wake the workers of each step of the issue and the owner of any acceptance a task
// stands at, as before tasks held branches of their own. Without that wake an approved issue
// whose checks settle after its
// architect's pod was released waits until something else wakes the architect, since the outbox
// ends a role message to a released role undelivered (the daemon's outbox.roleMessage). A head that
// settles again as each of its checks finishes wakes the pod no second time, because the role's
// resume is still open.
// It answers each claim it woke, in the steps' order, none where it woke none: each such claim's
// task names the settlement, so the settlement's role messages leave it out (tellChecks).
//
// Asking the apply step also keeps a settlement delivered late, or replayed from a message the
// intake gave up on, however late, from waking anyone where the record will not take it for the
// pull request's head now (dispatch://INFRA-1575 R1): one of a head the pull request has left, or
// one of its head older than what the record already took. The apply step weighs it against the
// fence the record would apply it to (classify.SettlementFor), which is the one the record
// remembers for the head when its fence was reset, so it is stale exactly where it is with the
// fence standing, and the woken worker's task would otherwise name a verdict that is no longer
// the head's.
func (e *Engine) wakeOnSettlement(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecks) ([]claim.Token, error) {
	if e.cfg.Pods == nil || fact.HeadSHA == "" {
		return nil, nil
	}
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return nil, err
	}
	settled, applied := classify.ApplyCheckSettlement(*pr, settlementCandidate(fact))
	if !applied || settled.CheckedHead != fact.HeadSHA || settled.HeadSHA != fact.HeadSHA ||
		settledViewOf(settled).changesOnlySkippedRuns(settledViewOf(*pr)) {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	scope, steps, selected, err := e.settlementReach(ctx, tx, *issue, *pr)
	if err != nil || issue.Phase == phase.AwaitingChildren {
		return nil, err
	}
	hold := issue.Hold
	if selected {
		_, hold = scope.standing()
	}
	roles := settlementWakeRoles(*issue, hold, steps)
	if len(roles) == 0 {
		return nil, nil
	}
	// The task names the checks failing and cancelled, and the failed commit statuses, as the
	// record reads them once the settlement applies (classify.ApplySettlement), which is what its
	// list and the CI message name too (ciListed), rather than the settlement's own lists. The two
	// differ where the settlement is a part of the head's CI: a check whose latest run GitHub
	// skipped, beside an older run of it that failed - a pull_request run that skips a job a
	// dispatched run of the same head ran - is failing in the record and in no list of the
	// settlement, which names it skipped; a failure the settlement does not report at all stands in
	// the record; a newer run an earlier settlement reported decides its name whatever list this one
	// gives it; a status the settlement carries older than the one kept for its context does not
	// replace it; and a settlement whose statuses the decoder could not read names none, while the
	// record keeps those it held. A worker woken by the settlement reads the task and not the CI
	// message (tellChecks leaves it out), so the task must not say a check the head still fails
	// passed or was skipped, nor name a status state beside another for the same context.
	fact.Failing, fact.Cancelled, fact.Statuses = settled.Failing, settled.Cancelled, keptStatuses(settled, fact.HeadSHA)
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	var listed string
	var woke, asked []claim.Token
	for _, role := range roles {
		for _, task := range tasksOfRole(steps, role) {
			var worker claim.Token
			if task == "" {
				worker, err = RoleWorker(project, issue.Key, role, runs)
			} else {
				s, ok := scopeOrNoPlan(*issue, stored, task)
				if !ok {
					return nil, fmt.Errorf("read the settlement worker of task %s of %s: the plan holds no such task", task, issue.Key)
				}
				worker, err = mergeForwardAskedWorker(s, role, runs)
			}
			if err != nil {
				return nil, err
			}
			if slices.Contains(asked, worker) {
				continue
			}
			asked = append(asked, worker)
			released, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(worker))
			if err != nil {
				return nil, err
			}
			if !found || !released.Released() || role != claim.RoleArchitect && released.ServingGeneration != issue.Generation {
				continue
			}
			if listed == "" {
				listed = checksListed(settled, fact.StatusesUnread)
			}
			detail := settlementDetail(fact) + listed
			if role == claim.RoleArchitect {
				detail = acceptanceSettled(fact, pr.Number, issue.Key) + listed
			}
			woken, err := e.wakeReleased(ctx, tx, issue, released, pods.WakeChecks, detail, "")
			if err != nil {
				return nil, err
			}
			if woken {
				woke = append(woke, worker)
			}
		}
	}
	return woke, nil
}

// settlementWakeRoles names the issue's own roles to wake from the task-filtered running steps
// settlementReach read, under that task's hold, or the whole issue's steps and hold where no task
// was selected. Each worker whose step takes work is named once, in step order. An unheld
// acceptance also wakes the issue's own architect, last, only while the issue is in the workflow.
func settlementWakeRoles(issue record.Issue, hold *record.Hold, steps []record.RunningStep) []claim.Role {
	if hold != nil {
		return nil
	}
	var roles []claim.Role
	accepting := false
	for _, step := range steps {
		if step.Held {
			continue
		}
		if step.Phase == phase.Accepting {
			accepting = true
		}
		// An owner's acceptance is its own turn, not a phase worker's (Issue.TakesWork).
		if record.StepTakesWork(hold, step) && !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	if accepting && record.InWorkflow(issue) {
		roles = append(roles, claim.RoleArchitect)
	}
	return roles
}

// tasksOfRole lists the unheld tasks whose steps this settlement reaches. A role with no step,
// such as the issue's architect, is addressed on the issue itself.
func tasksOfRole(steps []record.RunningStep, role claim.Role) []string {
	var tasks []string
	for _, step := range steps {
		if step.Role == role && !step.Held {
			tasks = append(tasks, step.Task)
		}
	}
	if len(tasks) == 0 {
		return []string{""}
	}
	return tasks
}

// acceptanceHead distinguishes an architect's wake detail, which names the
// pull request, from a worker's detail, which begins with the head.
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

// acceptanceSettled is the detail of the task of an architect a settlement woke
// (settlementWakeRoles).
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
// task carries: the checks fact names failed, then the ones it names cancelled, and `passed every
// check` when it names neither. A woken role's fact names them as the record reads them once the
// settlement applied (wakeOnSettlement), so a check whose latest run GitHub skipped and whose
// older run failed is named failed, not skipped. After either of the first two it names each failed
// commit status of fact.Statuses (record.CommitStatus.Failed), in context order: for a woken role,
// the ones the record keeps for the head once the settlement applied (wakeOnSettlement), which are
// the ones the task's list names. A settlement that names a failed status and neither a failed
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
// A run the skipped group names whose own word is neutral ran, and proved nothing: the listener
// groups a neutral run skipped, by the one table of conclusion classes, and the CI message names
// it by its word. The text names it neutral, in name order, after the skipped checks, and says of
// it neither that it ran nothing nor that the head passed every check. It decides as any skipped
// run does.
//
// Each skipped or neutral name is quoted as a Go string (strconv.Quote), as the CI message quotes
// every check name: a check run's name is whoever wrote the workflow's text, and this task is read
// into an agent's prompt, so the quotes bound it, and a quote or a newline inside it is escaped
// rather than closing the one around it. The failed and cancelled names, and the failed commit
// status contexts, stay unquoted in a worker's task, as they were before the daemon read the
// skipped group, so a settlement with no skipped or neutral run gives the task it gave before,
// word for word, whatever other word GitHub gave each run: the word of a
// check that passed adds nothing to `passed every check`, and the CI message is where each check
// is named by its word. An architect's task quotes them too (acceptanceSettled).
func settlementDetail(fact intake.PullRequestChecks) string {
	return describeSettlement(fact, func(name string) string { return name })
}

// summaryLeftOut is what a summary (describeSettlement) writes after the names of a list its bound
// took, with the count of names it left out.
const summaryLeftOut = " and %d more"

// describeSettlement is settlementDetail's text, with each failed or cancelled check name and
// each failed commit status context written as name writes it; a skipped or neutral name is
// always quoted. A settlement can name thousands of checks, and the text is read into the woken
// agent's prompt, so its names share one bound of wakeChecksBytes, in the order the text names
// them, and a list the bound cut says how many names it left out (summaryLeftOut).
func describeSettlement(fact intake.PullRequestChecks, name func(string) string) string {
	budget := wakeChecksBytes
	bounded := func(list []string, write func(string) string) string {
		written := make([]string, 0, len(list))
		for _, one := range list {
			named := write(one)
			if len(named)+len(", ") > budget {
				budget = 0
				break
			}
			budget -= len(named) + len(", ")
			written = append(written, named)
		}
		text := strings.Join(written, ", ")
		if left := len(list) - len(written); left > 0 {
			text += fmt.Sprintf(summaryLeftOut, left)
		}
		return text
	}
	named := func(list []string) string {
		return bounded(list, name)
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
	var skipped, neutral []string
	for _, run := range fact.CheckRuns {
		inSkippedGroup := run.Conclusion == record.RunSkipped || run.GitHubConclusion == string(record.RunSkipped)
		if !inSkippedGroup || slices.Contains(fact.Failing, run.Name) || slices.Contains(fact.Cancelled, run.Name) {
			continue
		}
		if run.GitHubConclusion == neutralWord {
			neutral = append(neutral, run.Name)
		} else {
			skipped = append(skipped, run.Name)
		}
	}
	quoted := func(names []string) string {
		slices.Sort(names)
		return bounded(names, strconv.Quote)
	}
	var detail string
	switch {
	case len(fact.Failing) > 0:
		detail = head + " failed " + named(fact.Failing)
	case len(fact.Cancelled) > 0:
		detail = head + " had " + named(fact.Cancelled) + " cancelled"
	case len(skipped) > 0 || len(neutral) > 0:
		detail = head + " had no failed or cancelled check"
	case len(failed) > 0:
		detail = head + " passed every check run"
	default:
		return head + " passed every check"
	}
	if len(skipped) > 0 {
		detail += "; skipped " + quoted(skipped) + ": " + skippedRanNothing
	}
	if len(neutral) > 0 {
		detail += "; neutral " + quoted(neutral)
	}
	switch len(failed) {
	case 0:
		return detail
	case 1:
		return detail + "; failed commit status " + named(failed)
	default:
		return detail + "; failed commit statuses " + named(failed)
	}
}

// wakeChecksBytes bounds the entries of a settlement wake's list of check runs and commit statuses
// (checksListed). A settlement can name thousands of checks, up to the listener's bound on its
// bytes, near a megabyte, and the task is read into the woken agent's prompt.
const wakeChecksBytes = 8 << 10

// The fixed words of the list of a head's CI that ciListed writes, each named so a test builds or
// reads a list back from them and from its own data rather than from the words: the lead of the
// check runs, the text for none, the count of entries the bound left out, the parts of a check's
// parenthesis (its red run, its App, no App), the lead of the commit statuses, the sentence for a
// settlement whose statuses the decoder could not read, and the sentence that ends the list.
const (
	listedChecksLead     = ". Check runs, the newest of each name: "
	listedNoChecks       = ". Check runs: none listed"
	listedLeftOut        = "; %d more not listed"
	listedRun            = "run "
	listedApp            = "App "
	listedNoApp          = "no App named"
	listedStatusesLead   = ". Commit statuses, each context's last state that reached an end (no pending state is recorded): "
	listedStatusesUnread = ". This settlement's commit statuses were unread"
	listedStatusesEnd    = ". A commit status's current state is on GitHub"
)

// checksListed is what the task of a role a settlement wakes says after what the settlement came
// to (settlementDetail, acceptanceSettled): the two parts of ciListed, in order.
func checksListed(pr record.PullRequest, statusesUnread bool) string {
	checks, statuses := ciListed(pr, statusesUnread)
	return checks + statuses
}

// ciListed is the head's CI as a role reads it from a settlement wake's task (checksListed) and
// from the CI message a live role is told (tellChecks), in two parts. checks is each check of pr's
// settlement as settledChecks names it, quoted, with the word it is named by, the id of the run
// whose log tells why the check failed or was cancelled (its own run, or the older run that
// decides it beside a newer one GitHub skipped), and the App that posted the run, or that no
// settlement named one. statuses is each commit status pr keeps for the checked head, with its
// state, which is the context's last state that reached an end: the listener records no pending
// status (cistore's RecordStatus), and a context run again keeps its older state until another
// ends. So statuses says that a status's current state is on GitHub, and, where statusesUnread
// says the decoder could not read this settlement's statuses (intake.PullRequestChecks
// .StatusesUnread), that they were unread. The checks that failed or were cancelled come first,
// then the rest, each in name order. wakeChecksBytes bounds the entries, taken in this order: the
// failed and cancelled checks, then the statuses, then the checks that passed, so a cut takes the
// passed checks first and never a failed check's run id for a status. Each list says how many
// entries the bound left out of it, the statuses keep their lead whenever pr keeps any, and the
// sentence on where a status's state is always ends statuses. pr is the record once the settlement
// applied, whose checked head is the settlement's (wakeOnSettlement, Engine.checks).
func ciListed(pr record.PullRequest, statusesUnread bool) (checks, statuses string) {
	view := settledViewOf(pr)
	runs := make(map[string]record.AttemptRun, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		runs[run.Name] = run
	}
	redNames := make(map[string]struct{}, len(pr.Failing)+len(pr.Cancelled))
	for _, name := range slices.Concat(pr.Failing, pr.Cancelled) {
		redNames[name] = struct{}{}
	}
	red := func(name string) bool {
		_, isRed := redNames[name]
		return isRed
	}
	names := slices.Sorted(maps.Keys(view.shown))
	slices.SortStableFunc(names, func(a, b string) int {
		switch redA, redB := red(a), red(b); {
		case redA && !redB:
			return -1
		case redB && !redA:
			return 1
		}
		return 0
	})
	budget := wakeChecksBytes
	fits := func(entry string) bool {
		if len(entry)+len(", ") > budget {
			budget = 0
			return false
		}
		budget -= len(entry) + len(", ")
		return true
	}
	entry := func(name string) string {
		run := runs[name]
		var about []string
		// A red check whose newest run GitHub skipped is red by an older run of it (its verdict,
		// record.AttemptRun.Verdict), and that run's log holds the failure: the skipped one ran
		// nothing.
		logRunID := run.ID
		if run.RanNothing() && run.Verdict.ID != 0 {
			logRunID = run.Verdict.ID
		}
		if logRunID > 0 && red(name) {
			about = append(about, listedRun+strconv.FormatInt(logRunID, 10))
		}
		if run.AppID > 0 {
			about = append(about, listedApp+strconv.FormatInt(run.AppID, 10))
		} else {
			about = append(about, listedNoApp)
		}
		return strconv.Quote(name) + " " + view.shown[name] + " (" + strings.Join(about, ", ") + ")"
	}
	reds := 0
	for reds < len(names) && red(names[reds]) {
		reds++
	}
	// Once an entry does not fit, fits has spent the budget and no later entry fits, so each loop
	// stops there rather than write entries the bound would drop.
	var listedChecks, listedStatuses []string
	for _, name := range names[:reds] {
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	kept := keptStatuses(pr, pr.CheckedHead)
	for _, status := range kept {
		if budget == 0 {
			break
		}
		listed := strconv.Quote(status.Context) + " " + string(status.State)
		if !fits(listed) {
			break
		}
		listedStatuses = append(listedStatuses, listed)
	}
	for _, name := range names[reds:] {
		if budget == 0 {
			break
		}
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	checks = listedChecksLead + strings.Join(listedChecks, ", ")
	if len(listedChecks) == 0 {
		checks = listedNoChecks
	}
	if left := len(names) - len(listedChecks); left > 0 {
		checks += fmt.Sprintf(listedLeftOut, left)
	}
	if len(kept) > 0 {
		statuses = listedStatusesLead + strings.Join(listedStatuses, ", ")
	}
	if left := len(kept) - len(listedStatuses); left > 0 {
		statuses += fmt.Sprintf(listedLeftOut, left)
	}
	if statusesUnread {
		statuses += listedStatusesUnread
	}
	return checks, statuses + listedStatusesEnd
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
// while the daemon was down fires at the first pass after it starts.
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
// outbox holds until the slot comes (record.Store.WaitsForItsSlot); the idle rule releases its pod
// meanwhile. A wake would tell that worker to take up its phase while the admission cap says the
// issue may not run, and its pod would go idle, be released and be woken again, each idle period
// and backstop, for the whole wait. The slot's start brings the worker back, with its task. An
// issue the daemon records as waiting on another issue owes no such start while that mark stands,
// so its backstop is read by the bound above first.
//
// Only a start of the issue's current run and task counts. WaitsForItsSlot uses the same task/run
// fence as admission (record.Store.OwedStarts), so a start left behind by a move between custom
// steps cannot silence the worker's only backstop.
//
// The backstop of an architect is an owner's: the release of its pod armed it while its
// acceptance waits (internal/daemon's armBackstops), and its fire tells the owner its acceptance
// and wakes it only where the owner is silent (ownerBackstopFired).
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
	released, found, err := e.cfg.Pods.ReleasedClaimOfToken(ctx, tx, fact.Issue, fact.Claim)
	if err != nil || !found {
		return intake.Result{}, err
	}
	waits, err = e.store.WaitsForItsSlot(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if waits {
		e.logOnCommit(ctx, "wake: the backstop of an issue that waits for its admission slot wakes no one; the slot's start brings the role back",
			"issue", fact.Issue, "role", fact.Role)
		return intake.Result{}, nil
	}
	if fact.Role == claim.RoleArchitect {
		return intake.Result{}, e.ownerBackstopFired(ctx, tx, issue, released)
	}
	detail := fmt.Sprintf("the backstop armed for %s's %s came due", fact.Issue, fact.Role)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail, "")
	return intake.Result{}, err
}

// backstopWaits is whether the backstop fact's claim stands in a declared wait of its run
// (StandingWait), or the fact names a row of an issue the daemon records as waiting on another
// issue that was armed less than WaitSilenceBound ago. The standing wait and then the mark are
// read first, so the backstop of every other issue reads its record and no arm time. A row that is
// no longer open waits for nothing: FirePodBackstop then fires nothing.
func (e *Engine) backstopWaits(ctx context.Context, tx pgx.Tx, fact intake.PodBackstopDue) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	if _, stands, err := StandingWait(ctx, e.store, tx, *issue, fact.Claim); err != nil || stands {
		return stands, err
	}
	if issue.ReleasedForWaitAt == nil {
		return false, err
	}
	armed, open, err := e.cfg.Pods.PodBackstopArmedAt(ctx, tx, fact.ID)
	if err != nil || !open {
		return false, err
	}
	return !PastBound(armed, WaitSilenceBound, e.now()), nil
}

// wakeReleased is the one act every wake of this file, and the time of a declared wait (waitDue),
// performs. issue is the issue of released, which the caller read and hands in. It reads every
// gate of a wake, on that one issue: the claim
// the caller read is released, its issue is one this daemon records (the caller reads no record of
// another project's issue, and then does not call this), its tree is live — neither the issue nor
// its root has left the workflow and neither lingers (pods.InWorkflowNotLingering) — and the role
// is not already coming back on a start the outbox holds (Pods.StartQueued). A pod in any other
// state is a close's to stop or an operator's to resume, except a waiting production check's
// worker (CheckWakeOf) or a claim an eligible retro uses (RetroWakeOf). A checker's start carries
// CheckOpenedAt with no CheckLook, so it resumes the saved session without opening a look.
// A retro's start keeps its RetroRun or RetroWake mark. The outbox rechecks each exception
// against its own record, rather than reopening the issue or bypassing its lifecycle fences.
// Every wake's start names the released claim where it is not its role's own token
// (record.SuperviseClaimNamed), so the start brings back the claim the release took, the retro's
// agent among them, whatever the step it worked holds by the time the row runs.
//
// The start the outbox holds is read for every kind of wake: a listener's report, a CI settlement,
// a backstop and a wait's time. A cancelled release queues a start for each claim it suspended,
// and the claim
// reads `released` until that start runs (store.CancelIssueRelease). The pod never went away, so a
// wake taken then would record a resume of a pod no release took and queue a second start for a
// role that needs neither. A start a wake already queued is such a start too, and so is an
// architect's start, but not an architect's start queued for news alone, which can finish without
// acting (Pods.StartQueued). Such a wake takes nothing and answers false, and what each kind owes
// the role still reaches it. A listener's report is of a message Envoy keeps or stores for the
// role, which reaches the session the start brings back. A CI settlement that woke no role is told
// to the phase's worker by a role message, as it is told to any live role (tellChecks, which tells
// every role a settlement did not wake). A backstop owes the role only its return, which the start
// brings, and a wait's time that wakes no role queues the start of the wait's task itself (waitDue).
// The start is read after the release mark's lock (PauseOfWake), as the delivery wake
// reads it (store.Store.TakeDeliveryWake): a cancel that held the mark has committed its start
// before this read begins.
//
// A marked merger phase start is not an unconditional resume: it can finish without acting once
// its entry is left, so it must not make this wake disappear. This wake still queues its normal
// start. Before that start mutates the claim, the outbox waits for any marked start of the same
// claim and generation to run, and while its marked first launch is still owed, including one
// restored at boot (outbox.waitForMarkedMergerStart). The wake stays queued with no phase fence, so
// it can still resume the role if the marked start finishes without acting.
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
// A wake of a claim whose resume is already open wakes nothing a second time: that pod is coming
// back, and the start row of the wake that took it carries the task. A wake that takes it records
// itself against the release it ends and cancels only the woken claim's backstop, and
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
// wake first closes a resume of this claim written before the issue's newest release, recorded or
// given up on (Pods.ClosePodGoneResume), which matches nothing while a pod is on its way back,
// since such a resume was itself written after every release there is, or dated to the give-up of
// the release it was taken under.
func (e *Engine) wakeReleased(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim, kind, detail, waitID string) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return false, err
	}
	var retroRun uint64
	var retroWake bool
	var check *record.ProductionCheck
	if !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		retroRun, retroWake, err = RetroWakeOf(ctx, e.store, tx, *issue, released.Token, e.now())
		if err != nil {
			return false, err
		}
		if retroRun == 0 && !retroWake {
			check, err = CheckWakeOf(ctx, e.store, tx, *issue, released.Token, time.Time{})
			if err != nil || check == nil {
				return false, err
			}
		}
	}
	pause, stopping, err := e.cfg.Pods.PauseOfWake(ctx, tx, issue.Key, released.Token, 0)
	if err != nil {
		return false, err
	}
	queued, err := e.cfg.Pods.StartQueued(ctx, tx, issue.Key, released.Token, issue.GenerationOf("start", released.Role))
	if err != nil {
		return false, err
	}
	if queued {
		e.logOnCommit(ctx, "wake: the role is coming back on a start already queued; this wake takes nothing",
			"issue", issue.Key, "role", released.Role, "kind", kind, "detail", detail)
		return false, nil
	}
	newest, closed, err := e.cfg.Pods.ClosePodGoneResume(ctx, tx, issue.Key, released.Token)
	if err != nil {
		return false, err
	}
	if closed {
		e.warnOnCommit(ctx, "wake: a pod went away under an open resume of a released role; this wake closes that resume and takes its own",
			"issue", issue.Key, "role", released.Role, "newest_release", newest, "kind", kind, "detail", detail)
	}
	taken, err := e.cfg.Pods.TakePodWake(ctx, tx, issue.Key, released.Token, released.Role, kind, e.now(), pause)
	if err != nil || !taken {
		return false, err
	}
	if kind != pods.WakeBackstop && kind != pods.WakePause && kind != pods.WakeWaitTime {
		run, stands, err := StandingWait(ctx, e.store, tx, *issue, released.Token)
		if err != nil {
			return false, err
		}
		if stands {
			if _, err := endRunWait(ctx, tx, e.store, run, "wake: "+kind, "wake:"+kind, e.now()); err != nil {
				return false, err
			}
		}
	}
	stop := StoppedByRelease
	if stopping != 0 {
		stop = StoppedByPause
	}
	e.logOnCommit(ctx, "wake: a released pod is coming back", "issue", issue.Key, "role", released.Role, "kind", kind, "detail", detail,
		"pause", pause, "stopped_by_pause", stopping)
	row := wakeRow(*issue, released.Role, kind, detail, pause, WakeTask(kind, detail, stop))
	row.WaitID = waitID
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	if row.Claim, err = record.SuperviseClaimNamed(project, issue.Key, released.Role, released.Token); err != nil {
		return false, fmt.Errorf("the woken claim %s of %s: %w", released.Token, issue.Key, err)
	}
	row.RetroRun, row.RetroWake = retroRun, retroWake
	if check != nil {
		row.CheckOpenedAt = check.OpenedAt
	}
	return true, e.enqueue(ctx, tx, issue.Key, row)
}

||||||| base
// listenerWakeReleased wakes the released claim a listener's report names. It reads the issue and
// hands it to wakeReleased, so the wake reads the issue once, and wakeReleased reads every gate,
// the start the outbox already holds for the role among them (Pods.StartQueued). The report's own
// time (fact.At) is not the resume's time: wakeReleased records the take's.
func (e *Engine) listenerWakeReleased(ctx context.Context, tx pgx.Tx, released supervise.Claim, kind, detail string) error {
	issue, err := e.store.Issue(ctx, tx, released.Issue)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.wakeReleased(ctx, tx, issue, released, kind, detail, "")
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
// dispatch://INFRA-6293 R6): checks tells no role of such a settlement (tellChecks), and a wake
// whose task named it would be that CI message by another road, bringing a pod back for a
// settlement that says nothing new of the head's CI: its skipped checks ran nothing, and each
// other check it ran again stayed success. A newer settlement in which no run changed still
// wakes, and so does one whose only change is newer runs that keep their word, with no skipped
// run among them. So does one in which a check told failed or cancelled, or by any word but
// success, has a newer run, whatever skipped runs stand beside it: a re-run that fails again
// settles so, beside newer runs of the jobs that depend on it, which `gh run rerun --failed` runs
// again and which skip again, and beside the skipped runs of a review or an edit that landed
// while it ran; the worker that re-ran the red check is woken by that result, even where its line
// is the one told already and checks tells no role of it.
//
// The settlement wakes the roles whose business it is (settlementWakeRoles): the worker of each
// step that takes work of the task whose branch the pull request is on (the task-filtered steps
// settlementReach reads), and, where that task stands at the owner's acceptance in accepting,
// a step no worker runs, the architect that owns that acceptance, which reads the settlement as the
// evidence its sign_off or its move back weighs. No step of another task is woken by it, whatever
// the plan's count of tasks. A run with no plan rows, and a pull request on a branch no one task of
// the plan holds, wake the workers of each step of the issue and the owner of any acceptance a task
// stands at, as before tasks held branches of their own. Without that wake an approved issue
// whose checks settle after its
// architect's pod was released waits until something else wakes the architect, since the outbox
// ends a role message to a released role undelivered (the daemon's outbox.roleMessage). A head that
// settles again as each of its checks finishes wakes the pod no second time, because the role's
// resume is still open.
// It answers each claim it woke, in the steps' order, none where it woke none: each such claim's
// task names the settlement, so the settlement's role messages leave it out (tellChecks).
//
// Asking the apply step also keeps a settlement delivered late, or replayed from a message the
// intake gave up on, however late, from waking anyone where the record will not take it for the
// pull request's head now (dispatch://INFRA-1575 R1): one of a head the pull request has left, or
// one of its head older than what the record already took. The apply step weighs it against the
// fence the record would apply it to (classify.SettlementFor), which is the one the record
// remembers for the head when its fence was reset, so it is stale exactly where it is with the
// fence standing, and the woken worker's task would otherwise name a verdict that is no longer
// the head's.
func (e *Engine) wakeOnSettlement(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecks) ([]claim.Token, error) {
	if e.cfg.Pods == nil || fact.HeadSHA == "" {
		return nil, nil
	}
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return nil, err
	}
	settled, applied := classify.ApplyCheckSettlement(*pr, settlementCandidate(fact))
	if !applied || settled.CheckedHead != fact.HeadSHA || settled.HeadSHA != fact.HeadSHA ||
		settledViewOf(settled).changesOnlySkippedRuns(settledViewOf(*pr)) {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	scope, steps, selected, err := e.settlementReach(ctx, tx, *issue, *pr)
	if err != nil || issue.Phase == phase.AwaitingChildren {
		return nil, err
	}
	hold := issue.Hold
	if selected {
		_, hold = scope.standing()
	}
	roles := settlementWakeRoles(*issue, hold, steps)
	if len(roles) == 0 {
		return nil, nil
	}
	// A list of commit statuses the decoder could not read names none, and the pull request keeps
	// the statuses it holds for the head when the settlement is applied, since a context a
	// settlement leaves out stays as it is kept (classify.ApplySettlement), so the task names the
	// failed ones of those, as the CI message does.
	if fact.StatusesUnread {
		fact.Statuses = keptStatuses(*pr, fact.HeadSHA)
	}
	// The task names the checks failing and cancelled as the record reads them once the settlement
	// applies (classify.ApplySettlement), which is what the CI message names too (settledChecks),
	// rather than the settlement's own lists. The two differ where the settlement is a part of the
	// head's CI: a check whose latest run GitHub skipped, beside an older run of it that failed -
	// a pull_request run that skips a job a dispatched run of the same head ran - is failing in the
	// record and in no list of the settlement, which names it skipped; a failure the settlement
	// does not report at all stands in the record; and a newer run an earlier settlement reported
	// decides its name whatever list this one gives it. A worker woken by the settlement reads the
	// task and not the CI message (tellChecks leaves it out), so the task must not say a check
	// the head still fails passed or was skipped.
	fact.Failing, fact.Cancelled = settled.Failing, settled.Cancelled
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	var woke, asked []claim.Token
	for _, role := range roles {
		for _, task := range tasksOfRole(steps, role) {
			var worker claim.Token
			if task == "" {
				worker, err = RoleWorker(project, issue.Key, role, runs)
			} else {
				s, ok := scopeOrNoPlan(*issue, stored, task)
				if !ok {
					return nil, fmt.Errorf("read the settlement worker of task %s of %s: the plan holds no such task", task, issue.Key)
				}
				worker, err = mergeForwardAskedWorker(s, role, runs)
			}
			if err != nil {
				return nil, err
			}
			if slices.Contains(asked, worker) {
				continue
			}
			asked = append(asked, worker)
			released, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(worker))
			if err != nil {
				return nil, err
			}
			if !found || !released.Released() || role != claim.RoleArchitect && released.ServingGeneration != issue.Generation {
				continue
			}
			detail := settlementDetail(fact)
			if role == claim.RoleArchitect {
				detail = acceptanceSettled(fact, pr.Number, issue.Key)
			}
			woken, err := e.wakeReleased(ctx, tx, issue, released, pods.WakeChecks, detail, "")
			if err != nil {
				return nil, err
			}
			if woken {
				woke = append(woke, worker)
			}
		}
	}
	return woke, nil
}

// settlementWakeRoles names the issue's own roles to wake from the task-filtered running steps
// settlementReach read, under that task's hold, or the whole issue's steps and hold where no task
// was selected. Each worker whose step takes work is named once, in step order. An unheld
// acceptance also wakes the issue's own architect, last, only while the issue is in the workflow.
func settlementWakeRoles(issue record.Issue, hold *record.Hold, steps []record.RunningStep) []claim.Role {
	if hold != nil {
		return nil
	}
	var roles []claim.Role
	accepting := false
	for _, step := range steps {
		if step.Held {
			continue
		}
		if step.Phase == phase.Accepting {
			accepting = true
		}
		// An owner's acceptance is its own turn, not a phase worker's (Issue.TakesWork).
		if record.StepTakesWork(hold, step) && !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	if accepting && record.InWorkflow(issue) {
		roles = append(roles, claim.RoleArchitect)
	}
	return roles
}

// tasksOfRole lists the unheld tasks whose steps this settlement reaches. A role with no step,
// such as the issue's architect, is addressed on the issue itself.
func tasksOfRole(steps []record.RunningStep, role claim.Role) []string {
	var tasks []string
	for _, step := range steps {
		if step.Role == role && !step.Held {
			tasks = append(tasks, step.Task)
		}
	}
	if len(tasks) == 0 {
		return []string{""}
	}
	return tasks
}

// acceptanceHead distinguishes an architect's wake detail, which names the
// pull request, from a worker's detail, which begins with the head.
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

// acceptanceSettled is the detail of the task of an architect a settlement woke
// (settlementWakeRoles).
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
// task carries: the checks fact names failed, then the ones it names cancelled, and `passed every
// check` when it names neither. A woken role's fact names them as the record reads them once the
// settlement applied (wakeOnSettlement), so a check whose latest run GitHub skipped and whose
// older run failed is named failed, not skipped. After either of the first two it names each failed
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
// A run the skipped group names whose own word is neutral ran, and proved nothing: the listener
// groups a neutral run skipped, by the one table of conclusion classes, and the CI message names
// it by its word. The text names it neutral, in name order, after the skipped checks, and says of
// it neither that it ran nothing nor that the head passed every check. It decides as any skipped
// run does.
//
// Each skipped or neutral name is quoted as a Go string (strconv.Quote), as the CI message quotes
// every check name: a check run's name is whoever wrote the workflow's text, and this task is read
// into an agent's prompt, so the quotes bound it, and a quote or a newline inside it is escaped
// rather than closing the one around it. The failed and cancelled names, and the failed commit
// status contexts, stay unquoted in a worker's task, as they were before the daemon read the
// skipped group, so a settlement with no skipped or neutral run gives the task it gave before,
// word for word, whatever other word GitHub gave each run: the word of a
// check that passed adds nothing to `passed every check`, and the CI message is where each check
// is named by its word. An architect's task quotes them too (acceptanceSettled).
func settlementDetail(fact intake.PullRequestChecks) string {
	return describeSettlement(fact, func(name string) string { return name })
}

// describeSettlement is settlementDetail's text, with each failed or cancelled check name and
// each failed commit status context written as name writes it; a skipped or neutral name is
// always quoted.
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
	var skipped, neutral []string
	for _, run := range fact.CheckRuns {
		inSkippedGroup := run.Conclusion == record.RunSkipped || run.GitHubConclusion == string(record.RunSkipped)
		if !inSkippedGroup || slices.Contains(fact.Failing, run.Name) || slices.Contains(fact.Cancelled, run.Name) {
			continue
		}
		if run.GitHubConclusion == neutralWord {
			neutral = append(neutral, run.Name)
		} else {
			skipped = append(skipped, run.Name)
		}
	}
	quoted := func(names []string) string {
		slices.Sort(names)
		for i, name := range names {
			names[i] = strconv.Quote(name)
		}
		return strings.Join(names, ", ")
	}
	var detail string
	switch {
	case len(fact.Failing) > 0:
		detail = head + " failed " + named(fact.Failing)
	case len(fact.Cancelled) > 0:
		detail = head + " had " + named(fact.Cancelled) + " cancelled"
	case len(skipped) > 0 || len(neutral) > 0:
		detail = head + " had no failed or cancelled check"
	case len(failed) > 0:
		detail = head + " passed every check run"
	default:
		return head + " passed every check"
	}
	if len(skipped) > 0 {
		detail += "; skipped " + quoted(skipped) + ": " + skippedRanNothing
	}
	if len(neutral) > 0 {
		detail += "; neutral " + quoted(neutral)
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
// while the daemon was down fires at the first pass after it starts.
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
// outbox holds until the slot comes (record.Store.WaitsForItsSlot); the idle rule releases its pod
// meanwhile. A wake would tell that worker to take up its phase while the admission cap says the
// issue may not run, and its pod would go idle, be released and be woken again, each idle period
// and backstop, for the whole wait. The slot's start brings the worker back, with its task. An
// issue the daemon records as waiting on another issue owes no such start while that mark stands,
// so its backstop is read by the bound above first.
//
// Only a start of the issue's current run and task counts. WaitsForItsSlot uses the same task/run
// fence as admission (record.Store.OwedStarts), so a start left behind by a move between custom
// steps cannot silence the worker's only backstop.
//
// The backstop of an architect is an owner's: the release of its pod armed it while its
// acceptance waits (internal/daemon's armBackstops), and its fire tells the owner its acceptance
// and wakes it only where the owner is silent (ownerBackstopFired).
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
	released, found, err := e.cfg.Pods.ReleasedClaimOfToken(ctx, tx, fact.Issue, fact.Claim)
	if err != nil || !found {
		return intake.Result{}, err
	}
	waits, err = e.store.WaitsForItsSlot(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if waits {
		e.logOnCommit(ctx, "wake: the backstop of an issue that waits for its admission slot wakes no one; the slot's start brings the role back",
			"issue", fact.Issue, "role", fact.Role)
		return intake.Result{}, nil
	}
	if fact.Role == claim.RoleArchitect {
		return intake.Result{}, e.ownerBackstopFired(ctx, tx, issue, released)
	}
	detail := fmt.Sprintf("the backstop armed for %s's %s came due", fact.Issue, fact.Role)
	_, err = e.wakeReleased(ctx, tx, issue, released, pods.WakeBackstop, detail, "")
	return intake.Result{}, err
}

// backstopWaits is whether the backstop fact's claim stands in a declared wait of its run
// (StandingWait), or the fact names a row of an issue the daemon records as waiting on another
// issue that was armed less than WaitSilenceBound ago. The standing wait and then the mark are
// read first, so the backstop of every other issue reads its record and no arm time. A row that is
// no longer open waits for nothing: FirePodBackstop then fires nothing.
func (e *Engine) backstopWaits(ctx context.Context, tx pgx.Tx, fact intake.PodBackstopDue) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	if _, stands, err := StandingWait(ctx, e.store, tx, *issue, fact.Claim); err != nil || stands {
		return stands, err
	}
	if issue.ReleasedForWaitAt == nil {
		return false, err
	}
	armed, open, err := e.cfg.Pods.PodBackstopArmedAt(ctx, tx, fact.ID)
	if err != nil || !open {
		return false, err
	}
	return !PastBound(armed, WaitSilenceBound, e.now()), nil
}

// wakeReleased is the one act every wake of this file, and the time of a declared wait (waitDue),
// performs. issue is the issue of released, which the caller read and hands in. It reads every
// gate of a wake, on that one issue: the claim
// the caller read is released, its issue is one this daemon records (the caller reads no record of
// another project's issue, and then does not call this), its tree is live — neither the issue nor
// its root has left the workflow and neither lingers (pods.InWorkflowNotLingering) — and the role
// is not already coming back on a start the outbox holds (Pods.StartQueued). A pod in any other
// state is a close's to stop or an operator's to resume, except a waiting production check's
// worker (CheckWakeOf) or a claim an eligible retro uses (RetroWakeOf). A checker's start carries
// CheckOpenedAt with no CheckLook, so it resumes the saved session without opening a look.
// A retro's start keeps its RetroRun or RetroWake mark. The outbox rechecks each exception
// against its own record, rather than reopening the issue or bypassing its lifecycle fences.
// Every wake's start names the released claim where it is not its role's own token
// (record.SuperviseClaimNamed), so the start brings back the claim the release took, the retro's
// agent among them, whatever the step it worked holds by the time the row runs.
//
// The start the outbox holds is read for every kind of wake: a listener's report, a CI settlement,
// a backstop and a wait's time. A cancelled release queues a start for each claim it suspended,
// and the claim
// reads `released` until that start runs (store.CancelIssueRelease). The pod never went away, so a
// wake taken then would record a resume of a pod no release took and queue a second start for a
// role that needs neither. A start a wake already queued is such a start too, and so is an
// architect's start, but not an architect's start queued for news alone, which can finish without
// acting (Pods.StartQueued). Such a wake takes nothing and answers false, and what each kind owes
// the role still reaches it. A listener's report is of a message Envoy keeps or stores for the
// role, which reaches the session the start brings back. A CI settlement that woke no role is told
// to the phase's worker by a role message, as it is told to any live role (tellChecks, which tells
// every role a settlement did not wake). A backstop owes the role only its return, which the start
// brings, and a wait's time that wakes no role queues the start of the wait's task itself (waitDue).
// The start is read after the release mark's lock (PauseOfWake), as the delivery wake
// reads it (store.Store.TakeDeliveryWake): a cancel that held the mark has committed its start
// before this read begins.
//
// A marked merger phase start is not an unconditional resume: it can finish without acting once
// its entry is left, so it must not make this wake disappear. This wake still queues its normal
// start. Before that start mutates the claim, the outbox waits for any marked start of the same
// claim and generation to run, and while its marked first launch is still owed, including one
// restored at boot (outbox.waitForMarkedMergerStart). The wake stays queued with no phase fence, so
// it can still resume the role if the marked start finishes without acting.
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
// A wake of a claim whose resume is already open wakes nothing a second time: that pod is coming
// back, and the start row of the wake that took it carries the task. A wake that takes it records
// itself against the release it ends and cancels only the woken claim's backstop, and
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
// wake first closes a resume of this claim written before the issue's newest release, recorded or
// given up on (Pods.ClosePodGoneResume), which matches nothing while a pod is on its way back,
// since such a resume was itself written after every release there is, or dated to the give-up of
// the release it was taken under.
func (e *Engine) wakeReleased(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim, kind, detail, waitID string) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return false, err
	}
	var retroRun uint64
	var retroWake bool
	var check *record.ProductionCheck
	if !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		retroRun, retroWake, err = RetroWakeOf(ctx, e.store, tx, *issue, released.Token, e.now())
		if err != nil {
			return false, err
		}
		if retroRun == 0 && !retroWake {
			check, err = CheckWakeOf(ctx, e.store, tx, *issue, released.Token, time.Time{})
			if err != nil || check == nil {
				return false, err
			}
		}
	}
	pause, stopping, err := e.cfg.Pods.PauseOfWake(ctx, tx, issue.Key, released.Token, 0)
	if err != nil {
		return false, err
	}
	queued, err := e.cfg.Pods.StartQueued(ctx, tx, issue.Key, released.Token, issue.GenerationOf("start", released.Role))
	if err != nil {
		return false, err
	}
	if queued {
		e.logOnCommit(ctx, "wake: the role is coming back on a start already queued; this wake takes nothing",
			"issue", issue.Key, "role", released.Role, "kind", kind, "detail", detail)
		return false, nil
	}
	newest, closed, err := e.cfg.Pods.ClosePodGoneResume(ctx, tx, issue.Key, released.Token)
	if err != nil {
		return false, err
	}
	if closed {
		e.warnOnCommit(ctx, "wake: a pod went away under an open resume of a released role; this wake closes that resume and takes its own",
			"issue", issue.Key, "role", released.Role, "newest_release", newest, "kind", kind, "detail", detail)
	}
	taken, err := e.cfg.Pods.TakePodWake(ctx, tx, issue.Key, released.Token, released.Role, kind, e.now(), pause)
	if err != nil || !taken {
		return false, err
	}
	if kind != pods.WakeBackstop && kind != pods.WakePause && kind != pods.WakeWaitTime {
		run, stands, err := StandingWait(ctx, e.store, tx, *issue, released.Token)
		if err != nil {
			return false, err
		}
		if stands {
			if _, err := endRunWait(ctx, tx, e.store, run, "wake: "+kind, "wake:"+kind, e.now()); err != nil {
				return false, err
			}
		}
	}
	stop := StoppedByRelease
	if stopping != 0 {
		stop = StoppedByPause
	}
	e.logOnCommit(ctx, "wake: a released pod is coming back", "issue", issue.Key, "role", released.Role, "kind", kind, "detail", detail,
		"pause", pause, "stopped_by_pause", stopping)
	row := wakeRow(*issue, released.Role, kind, detail, pause, WakeTask(kind, detail, stop))
	row.WaitID = waitID
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	if row.Claim, err = record.SuperviseClaimNamed(project, issue.Key, released.Role, released.Token); err != nil {
		return false, fmt.Errorf("the woken claim %s of %s: %w", released.Token, issue.Key, err)
	}
	row.RetroRun, row.RetroWake = retroRun, retroWake
	if check != nil {
		row.CheckOpenedAt = check.OpenedAt
	}
	return true, e.enqueue(ctx, tx, issue.Key, row)
}

=======
>>>>>>> theirs
// OpenStepsOf is each running step of issue that takes work (record.Issue.Running), in task id
// order. An issue that stands at no step has none (record.RunningOf: admitted, awaiting_person,
// awaiting_children, verifying and done), a stopped task's step is no running step, and a held
// issue's or a held task's steps come back only with a release of the hold. For an issue of one
// task it answers the one step whose role works the phase it stands in, and none where no worker
// does. Whether a step takes work is record.Issue.TakesWork.
func OpenStepsOf(issue record.Issue) []record.RunningStep {
	var open []record.RunningStep
	for _, step := range issue.Running {
		if issue.TakesWork(step) {
			open = append(open, step)
		}
	}
	return open
}

// RetroWakeOf is the retro after a close that a wake of issue's claim token is for, at now: run is
// the run of the issue's open retro after its close where token is that retro's agent, and
// architect is true where issue is its tree's root, token is that root's own architect and the tree
// takes the wake of a retro's finding (record.Store.TreeTakesRetroWake: a retro after a close of an
// issue of the tree is open, or the last one ended within the hour Envoy keeps the finding's
// message, pods.RetroWakeWindow, since the retro's agent reports a moment after it publishes);
// neither where the claim serves no such retro. It is the one rule of which claims a retro after a
// close holds the pod for (pods.Standing.RetroHolds), which the workflow's wake of a root architect
// a role message names (retroWake) reads.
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
