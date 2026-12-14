package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A wake brings a released pod back. The release read the pod's workspace first and went on only
// where it held nothing that no branch or tag on origin holds; it suspended every claim of the pod
// with the source `released` and deleted the pod, its disk and its Sandbox, or, where the Sandbox
// owns a kept volume, kept that Sandbox Suspended with its volume. A wake resumes one of those
// claims, which relaunches its session in a fresh pod that provisions the workspace from the
// issue's pushed branch (workspace.Provision), or mounts the kept volume as the roles left it.
// Six things wake a pod, and this file holds five of them: the CI settlement, the role message,
// agent message and followed-topic message the Envoy listener reports, and the stored backstop.
// The sixth — a delivery the daemon already had for a role of the pod — needs nothing here,
// because a delivery to a suspended claim already resumes it (supervise's deliverResuming) and
// the delivery is its own account of why the pod came back.
//
// Every wake acts only on a claim that is still `released`. After an issue's close, a claim
// must serve a still-open production check or an eligible retro. Other claims stay stopped.
// A role comes back once while its pod is on its way: its one open resume prevents a duplicate.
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
// the woken role's backstop cancelled where the woken claim is its worker (store.OwnsBackstop). The store owns that order, and this package never writes a
// part of it.
type Pods interface {
	// RecordListenerReady stamps when the Envoy listener last said it is alive and reporting,
	// which is the whole of R7's gate.
	RecordListenerReady(ctx context.Context, tx pgx.Tx, at time.Time) error
	// ReleasedClaimOfToken is the released claim of issue whose token is token, and whether there
	// is one.
	ReleasedClaimOfToken(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (supervise.Claim, bool, error)
	// ClaimByToken and ClaimBySession are the claim a listener's report names, by the role token a
	// message was published to and by the session one was sent to, or that follows the topic one
	// was published on, in whatever state it is. Every daemon reads the report and only the one
	// holding a claim of that name acts.
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	// ClaimInReleaseBySession and ClaimInReleaseByToken are the live claim a listener's report
	// names while a release of its pod has not ended: a claim neither suspended, failed nor
	// retired, whose issue's release mark still stands. They answer the claim, when the release
	// was marked, and whether there is one. A wake that finds such a claim comes before the
	// release records the claim as released, and is applied again (listenerWake).
	ClaimInReleaseBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, time.Time, bool, error)
	ClaimInReleaseByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, time.Time, bool, error)
	// StartQueued is whether the outbox holds a start of issue's role at generation that names
	// no phase and waits for no slot, such as the start a cancelled release queues for each claim
	// it suspended or the start a wake queues. The outbox resumes the role when that row runs, so
	// the role is already coming back (store.PodRecords.StartQueued).
	StartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error)
	// MarkMessage marks the claim token for an Envoy message that has waited since at, and
	// answers the mark it wrote, or else the mark that stands once it has: the earliest of the
	// marks the role has taken no turn since, and the zero time for a claim that takes none. A mark
	// written where none stood can be one the role has taken a turn since, which stands not at all
	// (the store's MarkClaimMessageTx).
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	// TakePodWake takes one wake of issue's role and answers whether this call took it; false is
	// a wake another pass already took, which is already bringing the pod back. at is the time of
	// the take, which the resume records as the wake's time (wakeReleased). pause is the project
	// pause that holds the wake, 0 for none: a held wake records its pause and pairs with no
	// release (decision 15 of dispatch://INFRA-3759).
	TakePodWake(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, token claim.Token, kind string, at time.Time, pause int64) (bool, error)
	// PauseOfWake is which pause holds a wake of the claim token, issue's role, by the store's one
	// rule of it (store's PodRecords.PauseOfWake), and which pause stopped the claim. mark is the
	// pause that held the outbox row the wake is taken for, which a wake of this package, taken
	// for no row, passes as 0. The wake is a held wake of held (decision 15), and the session it
	// brings back is one stopping stopped (decision 16), in a pod that pause kept unless a later
	// release of the pod that did not stop the session took it. It reads the issue's newest
	// release, so it locks the issue's release mark first, as the take does.
	PauseOfWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, mark int64) (held, stopping int64, err error)
	// ClosePodGoneResume closes the open resume of issue's role when the pod it was waiting for
	// has gone away: a release of the issue recorded since that wake was taken, or one whose
	// teardown gave up on its record after it. It answers whether it closed a row and, where it
	// did, the issue's newest recorded release, which is 0 where it closed none.
	ClosePodGoneResume(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (newest int64, closed bool, err error)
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
	// OpenPodBackstop is whether issue's role has a backstop armed and not yet fired: a release
	// that left the role with its phase open armed it, so the backstop brings the pod back. The
	// cutover's repair reads it to pass over a merger something will still wake
	// (cutoverMergerRepair).
	OpenPodBackstop(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) (bool, error)
	// SlotWaitingStarts is every start issue owes a worker that waits for its admission slot while
	// no slot of the issue stands (record.SuperviseRequest.NeedsSlot, which the outbox holds back
	// until the slot comes), each with the role, phase and run it was queued for, judged by
	// nothing. Which of them is the issue's current work is record.Issue.HoldsQueued's to say, on
	// the start's run, which podBackstopDue asks of each: an issue that owes one waits in the
	// admission line, and the slot's start is what brings its worker back, so its backstop wakes no
	// one. An older such start, or one of a step the task has left, brings no one back, since
	// admission finishes it without acting, so it silences no backstop.
	SlotWaitingStarts(ctx context.Context, tx pgx.Tx, issue string) ([]store.WaitingStart, error)
	// CancelPodBackstops drops every open backstop of issue: a parent that moves into
	// awaiting_children has no phase for one to wake a role of it into (awaitChildren).
	CancelPodBackstops(ctx context.Context, tx pgx.Tx, issue string) error
	// ArmPodBackstop arms the backstop of issue's role to come due at due, armed at armed, in tx:
	// the fire of an owner's backstop that told nothing, because the owner was not silent yet,
	// arms it again where that silence would begin (ownerBackstopFired). A role with an open
	// backstop keeps the one it has.
	ArmPodBackstop(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, armed, due time.Time) error
}

// wakeRow is the outbox row a wake writes: a `start` of the woken role at the generation a start of
// that role serves (record.Issue.GenerationOf: the tree's run for a root's architect, the issue's
// own generation for every other role), naming no phase, carrying the task that says why the pod
// came back. It is the same row a phase start writes, which is the point — the outbox's start
// executor already resumes a suspended claim by rule (RequestRuleResume) and already delivers the
// row's task once the relaunched agent is ready. A wake taken while a release of the pod still
// runs, after that release recorded the role's claim as `released`, does not cancel the release:
// its row waits for the release's teardown (record's outboxInOrder), so the role starts once, in
// the pod that comes back (store.IssueRelease). Naming no phase keeps the row out of every phase
// fence: the issue's phase may move between the wake and the relaunch, and the wake's task is
// never the phase's work. It is queued as every worker's task is (queuedRow), so a woken reviewer
// of an issue in reviewing is told the entry of its round too (PodWake says why).
//
// The row is marked with the wake's kind, so the start finishes without acting once a park, a
// close or a moved phase has taken the role over while the row waited (decision 10 of
// dispatch://INFRA-3759), and with the pause that held the wake, 0 for none (decision 15), which
// the outbox's lines of the start name. The outbox holds every start of a paused project, marked
// or not (record's outboxPauseFree). It carries the wake's detail beside its kind
// (record.SuperviseRequest.WakeDetail): task is WakeTask of that kind and detail, so a cancel or a
// release's record that tells the same wake with another stop reads the task as WakeTask writes it
// for that kind and detail, and writes it again naming that stop (retellWakeTask).
func wakeRow(issue record.Issue, role claim.Role, kind, detail string, pause int64, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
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

// WakeStop is what stopped the session a wake brings back, which the wake's record names
// (texts.PodWakeRecord.StoppedBy).
type WakeStop int

const (
	// StoppedByRelease: an idle release stopped the session and took its pod, which the wake
	// brings back as a fresh pod. The release took the pod only because no working copy and no
	// bookmark of its workspace held a commit origin does not hold and no working-copy change was in
	// it (internal/daemon's checkIssueWorkspace, workspace.WorkRevset). The wake's record
	// names the stop and carries no sentence of the workspace: the role's prompt does, in its
	// passage on a `pod-wake` task with `stopped_by: release` and in its passage on the notice its
	// plugin writes when its launcher finds the workspace made again (`notice: workspace
	// recreated`), in internal/prompts' roles/pod.md.
	// Those words say what the release keeps, what a workspace made again holds, and that a commit
	// no working copy and no bookmark reaches, a side head a role left with `jj new <base>`, is not
	// kept: never that nothing unpushed was lost, nor that unpushed work was kept, since the daemon
	// keeps none.
	StoppedByRelease WakeStop = iota
	// StoppedByPause: a project's pause stopped the session and kept its pod, its workspace and
	// its unpushed work as they were (decision 16 of dispatch://INFRA-3759), unless a later release
	// of the pod that did not stop the session, one that suspended other roles alone or none, took
	// the pod, which the wake then brings back as a fresh pod.
	StoppedByPause
	// stoppedByCancelledRelease: an idle release stopped the session and was cancelled, so the pod
	// never went away (TakenOverWakeTask). No wake is taken so: a wake's task names this stop only
	// when a cancel retells it.
	stoppedByCancelledRelease
)

// word is the stop as the pod-wake record names it (texts.StoppedByRelease, texts.StoppedByPause,
// texts.StoppedByCancelledRelease).
func (s WakeStop) word() string {
	switch s {
	case StoppedByPause:
		return texts.StoppedByPause
	case stoppedByCancelledRelease:
		return texts.StoppedByCancelledRelease
	}
	return texts.StoppedByRelease
}

// roleMessageKeep is how long Envoy keeps a message published to a role topic while no session
// holds the role (dispatch://INFRA-2846's R7), which a role-message wake names.
const roleMessageKeep = time.Hour

// storedMessageKeep is how long a message that Envoy or Dispatch stored for a session reaches it
// after it was stored, which an agent-message wake names (texts.PodWakeRecord.StoredFor).
const storedMessageKeep = 72 * time.Hour

// PodWake is the one task a woken role is given, as the record of its kind: which wake brought
// its pod back to issue (kind, the pods.Wake words) and what that wake was about, other than a CI
// settlement (SettlementWake). detail is the role token a message was published to
// (pods.WakeRoleMessage), named as its topic with the facts dispatch://INFRA-2846's R7 requires: how
// long Envoy keeps a role message, that a kept message reaches the session as a card that shows
// kept_at, possibly before this task, unless its hour ended before the session came back, that
// Envoy tells its sender when it drops one, and that a message sent with keep: false is not kept
// and its sender sends it again. It is the session a message was sent to (pods.WakeAgentMessage),
// named with the facts dispatch://INFRA-3360's R3 puts in this task: a message that Envoy or
// Dispatch stored for the session reaches it in this session, and a direct Envoy message that
// Envoy refused reaches it when its sender sends it again. It is the topic a message was
// published on that a released session follows (pods.WakeFollowedTopic), named with the facts that
// Envoy kept the session's subscriptions and that the message and every other one on the topics it
// follows reach the session from its own consumer, possibly before this task. It is the role a
// backstop was armed for (pods.WakeBackstop), and what any other wake was about. R6 asks for
// exactly one such task or message per wake, and the outbox row that carries it is written in the
// wake's own transaction, so a wake that commits has its task and one that does not has neither.
//
// What stopped the session (stopped_by) is the wake's to name once it has read it
// (wakeReleased, decision 16 of dispatch://INFRA-3759): an idle release, which took the pod, or a
// project's pause, which kept it unless a later release of the pod that did not stop the session
// took it. The record PodWake builds leaves it for that.
//
// The texts of the two message wakes hold whether or not Envoy stored the message. The wake
// report does not say whether it did, so each text says what happens to a message Envoy stored
// and to one it did not.
//
// The wake's task is never the phase's work, and for the reviewer it still ends with the daemon's
// two sentences of the review round (reviewround.Ending), which the queue appends to it as to
// every task of the reviewer (queuedRow, namingTheReviewRound): in reviewing, while the row holds
// the task of an entry, they name that entry. The reason is the reviewer's normal path: one
// waiting for CI it cannot judge yet is released after the idle period and woken by the CI
// settlement, so the wake is its newest task, and the review it then submits moves the commit it
// read only when its footer names the entry that stands. The record here names no entry itself.
func PodWake(issue, kind, detail string) texts.PodWakeRecord {
	wake := texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: issue}, Wake: kind}
	switch kind {
	case pods.WakeRoleMessage:
		wake.Topic, wake.KeptFor, wake.KeptCardField = notify.RoleTopicPrefix+detail, roleMessageKeep.String(), "kept_at"
		wake.KeptCardMayComeFirst, wake.ExpiredDoesNotReach = true, true
		wake.SenderToldOfDrop, wake.NotKeptWith, wake.SenderSendsAgain = true, "keep: false", true
	case pods.WakeAgentMessage:
		wake.Session, wake.StoredReachesSession, wake.RefusedSenderSendsAgain = detail, true, true
		wake.StoredFor = storedMessageKeep.String()
	case pods.WakeFollowedTopic:
		wake.Topic, wake.SubscriptionsKept, wake.FollowedFromOwnConsumer, wake.FollowedMayComeFirst = detail, true, true, true
	case pods.WakeBackstop:
		wake.ArmedFor = detail
	default:
		wake.Detail = detail
	}
	return wake
}

// WakeTask is PodWake's record as the woken role reads it, naming stop as what stopped its
// session.
func WakeTask(issue, kind, detail string, stop WakeStop) string {
	wake := PodWake(issue, kind, detail)
	wake.StoppedBy = stop.word()
	return taskText(wake)
}

// CancelledWakeTask is the task a cancelled release's resume of a role carries in place of the
// wake the cancel dropped (store.CancelIssueRelease): kind and detail are the dropped wake's, as
// its start records them (record.SuperviseRequest.WakeKind and WakeDetail), and task is the task
// of the start it dropped. A wake taken after the release recorded the role does not cancel the
// release, but a cancel for another cause can still follow it, and then the pod never went away.
//
// Two wakes reach the role only through that task: a CI settlement, whose woken role is told no
// message of its own (tellChecks), and the backstop. For those the answer depends on what stopped
// the session the task was written for. A task whose record names an idle release
// (StoppedByRelease) says that the pod was released, which the cancel makes false. Its answer is
// the same task naming a release that did not finish (stoppedByCancelledRelease), so the review
// round's sentences the queue appended stay: the retell TakenOverWakeTask makes (retellWakeTask).
// A task whose record names a project's pause (StoppedByPause) was taken while the release stood
// (store.PodRecords.PauseOfWake). It says that the pod was kept. The cancel kept the pod, so that
// stays true, and the answer is that task as it is: the role must still read the settlement or
// the backstop. A task whose record names neither is no task this daemon wrote for that wake, and
// answers "".
//
// Every other wake answers "": a message wake's message reaches the session anyway, so the
// resume needs none of its task. A message wake's task for a session a release stopped also says
// that the pod was released, which the cancel makes false. The one resume that carries a message
// wake's task is that of a root architect a retro's finding woke, whose builder takes the task
// from TakenOverWakeTask instead.
func CancelledWakeTask(kind, detail, task string) string {
	if kind != pods.WakeChecks && kind != pods.WakeBackstop || !namesWakeOf(task, kind, detail) {
		return ""
	}
	if stoppedByAt(task, StoppedByPause) >= 0 {
		return task
	}
	if at := stoppedByAt(task, StoppedByRelease); at >= 0 {
		return swapStop(task, at, StoppedByRelease, stoppedByCancelledRelease)
	}
	return ""
}

// PausedWakeTask is the task of a wake that a cancel of an idle release keeps while the project
// is paused (store.CancelIssueRelease, store.ReleaseCancelPause.WakeTask, decision 12 of
// dispatch://INFRA-3759): kind and detail are the wake's, as its start records them, and task is
// the task its start carries, whose record names an idle release (StoppedByRelease). That release
// did not finish, so it took no pod. The cancel records the role as stopped by the pause, and the
// pause's resume starts the role in the pod it was in. So the answer is the same task naming the
// pause (StoppedByPause). The review round's sentences that the queue appended stay. A task whose
// record does not name a release is answered as it is. ReleasedWakeTask is its inverse.
func PausedWakeTask(kind, detail, task string) string {
	told, _ := retellWakeTask(kind, detail, task, StoppedByRelease, StoppedByPause)
	return told
}

// ReleasedWakeTask is the task of a wake that a release's record retells (store.RecordPodRelease,
// store.PodRelease.WakeTask), and that the finish of a replacement that took a pod a pause held
// retells (store.Store.FinishPodReplacement): kind and detail are the wake's, as its start records
// them, and task is the task its start carries. A wake of a role that a project's pause stopped,
// taken while a release that recorded the role still stood, or before such a replacement ended the
// pause's hold, names the pause (StoppedByPause), which kept the pod. That record, or that finish,
// is the moment the pod goes: the role comes back in a new pod, with a workspace made again from
// what was pushed. So the answer is the same task naming an idle release (StoppedByRelease). The
// review round's sentences that the queue appended stay. A task whose record does not name the
// pause is answered as it is. It is the inverse of PausedWakeTask.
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
// claim that is still `released` in the pod that stayed. Its record names an idle release
// (StoppedByRelease), which says that the pod was released. The cancel made that false: the
// release did not finish, and the pod never went away. So the answer is the same task naming a
// release that did not finish (stoppedByCancelledRelease). The wake's own fields stay, a message
// wake's among them, because the role reads this start's task when it comes back. The review
// round's sentences that the queue appended stay too. A task whose record does not name a release
// is answered as it is.
//
// The cancel's resume of a tree root's architect that a retro's finding woke (the daemon's
// releaseResume, record.SuperviseRequest.RetroWake) carries the task of the wake's start it
// dropped in the same way, a message wake's included: that task is what makes the architect's
// delivery a retro wake's, which retroWakeOwed reads as the wake still owed.
func TakenOverWakeTask(kind, detail, task string) string {
	told, _ := retellWakeTask(kind, detail, task, StoppedByRelease, stoppedByCancelledRelease)
	return told
}

// retellWakeTask is task, a pod-wake task of the wake of kind and detail whose record names from as
// what stopped its session (stoppedByAt), with that record naming to instead, and whether task is
// such a task. Only the record's stopped_by line changes: every other field of the wake stays, and
// so does what follows the record, such as the review round's sentences the queue appended
// (reviewround.Ending). A task that is no pod-wake record of that wake naming from, or that names
// another detail than the wake's (namesOtherDetail), is answered as it is, with false, so a new
// wake kind or a new field of the record needs nothing here.
func retellWakeTask(kind, detail, task string, from, to WakeStop) (string, bool) {
	at := stoppedByAt(task, from)
	if at < 0 || !namesWakeOf(task, kind, detail) {
		return task, false
	}
	return swapStop(task, at, from, to), true
}

// swapStop is task with the line at at, which names from as what stopped the session, naming to.
func swapStop(task string, at int, from, to WakeStop) string {
	return task[:at] + stoppedByLine(to) + task[at+len(stoppedByLine(from)):]
}

// namesWakeOf says whether task, a pod-wake task, is of the wake of kind and detail: it names kind
// as the wake that brought its role back (texts.PodWakeRecord.Wake), and names no other detail.
func namesWakeOf(task, kind, detail string) bool {
	return lineAt(task, wakeLine(kind)) >= 0 && !namesOtherDetail(task, kind, detail)
}

// namesOtherDetail says whether task holds, for a field that the wake's detail fills (PodWake), a
// value other than the one detail gives: the task is of another wake of that kind. The fields are
// those that PodWake writes differently for detail than for none. A task that holds no such field,
// as the task of a CI settlement names the head and not its detail, names no other detail.
func namesOtherDetail(task, kind, detail string) bool {
	issue := wakeIssue(task)
	without := "\n" + taskText(PodWake(issue, kind, "")) + "\n"
	for _, line := range strings.Split(taskText(PodWake(issue, kind, detail)), "\n") {
		if strings.Contains(without, "\n"+line+"\n") {
			continue
		}
		key, _, _ := strings.Cut(line, ": ")
		if holdsField(task, key+": ") && lineAt(task, line) < 0 {
			return true
		}
	}
	return false
}

// holdsField says whether a line of task opens with field, `key: `.
func holdsField(task, field string) bool {
	return strings.HasPrefix(task, field) || strings.Contains(task, "\n"+field)
}

// wakeIssue is the issue a pod-wake task names, in the second line of its record as Render writes
// it (texts.TaskHead), which PodWake needs to write the record again.
func wakeIssue(task string) string {
	_, second, _ := strings.Cut(task, "\n")
	line, _, _ := strings.Cut(second, "\n")
	issue, _ := strings.CutPrefix(line, "issue: ")
	if unquoted, err := strconv.Unquote(issue); err == nil {
		return unquoted
	}
	return issue
}

// stoppedByAt is the offset in task of the line that names stop as what stopped the session
// (texts.PodWakeRecord.StoppedBy), where task is a pod-wake task (its first line the record's kind
// line, as Render writes it), and -1 where it is not or its record names another stop. The record
// holds no block, so its lines are task's first lines, and a sentence appended after it is never
// such a line.
func stoppedByAt(task string, stop WakeStop) int {
	if !strings.HasPrefix(task, podWakeKindLine+"\n") {
		return -1
	}
	return lineAt(task, stoppedByLine(stop))
}

// lineAt is the offset in task of the first line that is line, and -1 where none is.
func lineAt(task, line string) int {
	for at := 0; at < len(task); {
		end := strings.IndexByte(task[at:], '\n')
		if end < 0 {
			end = len(task) - at
		}
		if task[at:at+end] == line {
			return at
		}
		at += end + 1
	}
	return -1
}

// podWakeKindLine is the first line of every pod-wake task, the record's kind as Render writes it.
var podWakeKindLine, _, _ = strings.Cut(taskText(texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake}}), "\n")

// stoppedByLines is the line of a pod-wake task that names each stop as what stopped the session,
// as Render writes it: the record's last field. Each is rendered once.
var stoppedByLines = func() map[WakeStop]string {
	lines := map[WakeStop]string{}
	for _, stop := range []WakeStop{StoppedByRelease, StoppedByPause, stoppedByCancelledRelease} {
		text := taskText(texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake}, StoppedBy: stop.word()})
		lines[stop] = text[strings.LastIndexByte(text, '\n')+1:]
	}
	return lines
}()

// stoppedByLine is the line of a pod-wake task that names stop as what stopped the session.
func stoppedByLine(stop WakeStop) string { return stoppedByLines[stop] }

// wakeLine is the line of a pod-wake task that names kind as the wake, as Render writes it
// (texts.PodWakeRecord.Wake).
func wakeLine(kind string) string {
	for _, line := range strings.Split(taskText(texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake}, Wake: kind}), "\n") {
		if strings.HasPrefix(line, "wake: ") {
			return line
		}
	}
	return ""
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
func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	if fact.Kind == intake.ListenerWakeReady {
		return intake.Result{}, e.cfg.Pods.RecordListenerReady(ctx, tx, fact.At)
	}
	kind, name, detail := pods.WakeRoleMessage, fact.Role, fact.Role
	readInRelease, readNamed := e.cfg.Pods.ClaimInReleaseByToken, e.cfg.Pods.ClaimByToken
	switch fact.Kind {
	case intake.ListenerWakeAgent:
		kind, name, detail = pods.WakeAgentMessage, fact.Session, fact.Session
		readInRelease, readNamed = e.cfg.Pods.ClaimInReleaseBySession, e.cfg.Pods.ClaimBySession
	case intake.ListenerWakeFollowed:
		kind, name, detail = pods.WakeFollowedTopic, fact.Session, fact.Topic
		readInRelease, readNamed = e.cfg.Pods.ClaimInReleaseBySession, e.cfg.Pods.ClaimBySession
		if detail == "" {
			detail = fact.Session
		}
	}
	held, marked, found, err := readInRelease(ctx, tx, name)
	if err != nil {
		return intake.Result{}, err
	}
	if found {
		return intake.Result{}, e.listenerWakeInRelease(ctx, tx, held, marked, kind, detail, fact)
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
// the start the outbox already holds for the role among them (Pods.StartQueued). The report's own
// time (fact.At) is not the resume's time: wakeReleased records the take's.
func (e *Engine) listenerWakeReleased(ctx context.Context, tx pgx.Tx, released supervise.Claim, kind, detail string) error {
	issue, err := e.store.Issue(ctx, tx, released.Issue)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.wakeReleased(ctx, tx, issue, released, PodWake(released.Issue, kind, detail), detail)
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
// step that takes work (OpenStepsOf) of the task whose branch the pull request is on
// (settlementReach, ownSteps), and, where that task stands at the owner's acceptance in accepting,
// a step no worker runs, the issue's own architect, which owns that acceptance and reads the
// settlement as the evidence its sign_off or its move back weighs. No step of another task is
// woken by it. An issue of one task, a run with no plan rows, and a pull request on a branch no
// one task of a plan of several holds wake the workers of each step of the issue and the owner of
// any acceptance a task stands at, as before tasks held branches of their own. Without that wake
// an approved issue whose checks settle after its architect's pod was released waits until
// something else wakes the architect, since the outbox ends a role message to a released role
// undelivered (the daemon's outbox.roleMessage). A head that settles again as each of its checks
// finishes wakes the pod no second time, because the role's resume is still open.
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
		settledChecks(settled).changesOnlySkippedRuns(settledChecks(*pr)) {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	reached, task, err := e.settlementReach(ctx, tx, *issue, *pr)
	if err != nil {
		return nil, err
	}
	roles := settlementWakeRoles(*issue, reached, task)
	if len(roles) == 0 {
		return nil, nil
	}
	fact.Statuses = keptStatuses(settled, fact.HeadSHA)
	fact.Failing, fact.Cancelled = settled.Failing, settled.Cancelled
	// The claim a role's wake brings back is the claim of the worker on that role's step
	// (record.WorkerClaim, over one read of the issue's phases rows), which for the architect, whose
	// row runs no step, is its own. A claim that works the steps of two of the roles is woken once.
	workers, err := e.workersOf(ctx, tx, *issue)
	if err != nil {
		return nil, err
	}
	var woke, asked []claim.Token
	for _, role := range roles {
		worker, err := workers.of(role)
		if err != nil {
			return nil, err
		}
		if slices.Contains(asked, worker) {
			continue
		}
		asked = append(asked, worker)
		// Workers must serve the current run. Acceptance belongs to the issue's own
		// architect, whose claim need not serve the accepting task's generation.
		released, found, err := e.cfg.Pods.ClaimByToken(ctx, tx, string(worker))
		if err != nil {
			return nil, err
		}
		if !found || !released.Released() || (role != claim.RoleArchitect && released.ServingGeneration != issue.Generation) {
			continue
		}
		// The role is the settlement's to tell only when this call is what woke it: a wake another
		// pass took is already bringing the pod back with a task of its own, and a claim this
		// settlement did not wake is told as any live role is (tellChecks).
		woken, err := e.wakeReleased(ctx, tx, issue, released, SettlementWake(issue.Key, issue.Phase, pr.Repo, fact), fact.HeadSHA)
		if err != nil {
			return nil, err
		}
		if woken {
			woke = append(woke, worker)
		}
	}
	return woke, nil
}

// settlementWakeRoles names the issue's own roles to wake on a CI settlement of a pull request of
// issue, reached being the copy of issue the settlement reaches and task its task
// (settlementReach): the worker of each step of that task that takes work (OpenStepsOf, ownSteps),
// each role once, in the steps' order, and after them, where that task stands at its owner's
// acceptance (taskAtAcceptance) and issue is in the workflow, the issue's own architect, which
// never falls back to an ancestor's. An issue of one task, a run with no plan rows and a pull
// request on a branch no one task holds reach every step of issue (task ""). An issue of one task
// in accepting has no step that takes work, so it wakes its architect alone.
func settlementWakeRoles(issue, reached record.Issue, task string) []claim.Role {
	var roles []claim.Role
	for _, step := range ownSteps(OpenStepsOf(reached), task) {
		if !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	if taskAtAcceptance(reached, task) && record.InWorkflow(issue) {
		roles = append(roles, claim.RoleArchitect)
	}
	return roles
}

// taskAtAcceptance says whether a step of task of issue (ownSteps, every step of issue for task "")
// stands at its owner's acceptance: a running step of issue in accepting (record.Issue.RunningAt),
// which is the architect's, while neither the issue's hold nor its own task's
// (record.RunningStep.Held) holds it.
func taskAtAcceptance(issue record.Issue, task string) bool {
	return issue.Hold == nil && slices.ContainsFunc(ownSteps(issue.RunningAt(phase.Accepting), task), func(step record.RunningStep) bool { return !step.Held })
}

// SettlementWake is the task of the role whose released pod a CI settlement on the pull request of
// issue, in phase p, woke (pods.WakeChecks), as the record of its kind: the pull request (of
// repo), the head the settlement is for, the phase, each check that did not pass with what it came
// to, each check GitHub skipped with the field that says once that such a check ran nothing
// (texts.EachSkippedCheck), each commit status of fact.Statuses in state failure or error with
// its state, the count of the checks that passed, the count of the statuses that passed, and the
// command that lists every check (tallyChecks). issue is the issue whose pull request settled: the
// woken worker's own, or, for an architect woken for the acceptance it owns (settlementWakeRoles),
// the issue in accepting that architect owns. It reads the settlement's checks
// as settledChecks reads the record's (shownChecks): a check the settlement names failed or
// cancelled is that, one whose run GitHub skipped - its conclusion skipped, or GitHub's word for it
// skipped where the decoder could not read the skipped group - is named skipped, so the task and
// the CI message of the same settlement agree, and the woken role never reads a skipped check as a
// pass (dispatch://INFRA-4135 R1). The settlement this one wake names is the fact's own, since the
// wake runs before the fact is applied (wakeOnSettlement). Its statuses are the ones the pull
// request keeps for the head once the settlement is applied, which wakeOnSettlement puts in
// fact.Statuses.
func SettlementWake(issue string, p phase.Phase, repo string, fact intake.PullRequestChecks) texts.PodWakeRecord {
	tally := tallyChecks(shownChecks(fact.CheckRuns, fact.Cancelled, fact.Failing), fact.Statuses)
	return texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: issue}, Wake: pods.WakeChecks,
		PullRequest: texts.PullRequestRef(repo, fact.Number), Head: fact.HeadSHA, Phase: p, NotPassed: tally.notPassed,
		Skipped: tally.skipped, EachSkippedCheck: texts.EachSkippedCheck(tally.skipped), Neutral: tally.neutral, NotPassedStatuses: tally.notPassedStatuses,
		Passed: &tally.passed, PassedStatuses: tally.passedStatuses, ListPassed: texts.ListPassed(repo, fact.Number)}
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
	// The role's one backstop belongs to the claim that works its step (store.OwnsBackstop,
	// the one rule of which backstop belongs to which claim), so the fire wakes that claim, read
	// here: a second claim of the role, which the released set holds too, is no backstop's to wake.
	worker, err := e.workerClaim(ctx, tx, *issue, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	released, found, err := e.cfg.Pods.ReleasedClaimOfToken(ctx, tx, fact.Issue, worker)
	if err != nil || !found {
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
	_, err = e.wakeReleased(ctx, tx, issue, released, PodWake(fact.Issue, pods.WakeBackstop, string(fact.Role)), string(fact.Role))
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
// its root has left the workflow and neither lingers (pods.InWorkflowNotLingering) — and the role
// is not already coming back on a start the outbox holds (Pods.StartQueued). A pod in any other
// state is a close's to stop or an operator's to resume, except a waiting production check's
// worker (CheckWakeOf) or a claim an eligible retro uses (RetroWakeOf). A checker's start carries
// CheckOpenedAt with no CheckLook, so it resumes the saved session without opening a look.
// A retro's start keeps its RetroRun or RetroWake mark. The outbox rechecks each exception
// against its own record, rather than reopening the issue or bypassing its lifecycle fences.
// Every wake's start names the released claim where it is not its role's own token (claimNamed), so the start brings
// back the claim the release took, the retro's agent among them, whatever the step it worked holds
// by the time the row runs.
//
// The start the outbox holds is read for every kind of wake: a listener's report, a CI settlement
// and a backstop. A cancelled release queues a start for each claim it suspended, and the claim
// reads `released` until that start runs (store.CancelIssueRelease). The pod never went away, so a
// wake taken then would record a resume of a pod no release took and queue a second start for a
// role that needs neither. A start a wake already queued is such a start too, and so is an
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
// A wake of a role whose resume is already open wakes nothing a second time: that pod is coming
// back, and the start row of the wake that took it carries the task. A wake that takes it records
// itself against the release it ends and cancels the woken role's backstop where the woken claim is its worker (Pods.TakePodWake, store.OwnsBackstop), and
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
// names as what stopped the session (stopped_by, decision 16): the pause where one stopped it, and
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
//
// wake is the task's record (PodWake, SettlementWake), whose stopped_by this sets, and detail what
// the start records of the wake beside its kind (record.SuperviseRequest.WakeDetail).
func (e *Engine) wakeReleased(ctx context.Context, tx pgx.Tx, issue *record.Issue, released supervise.Claim, wake texts.PodWakeRecord,
	detail string) (bool, error) {
	kind := wake.Wake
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
	taken, err := e.cfg.Pods.TakePodWake(ctx, tx, issue.Key, released.Role, released.Token, kind, e.now(), pause)
	if err != nil || !taken {
		return false, err
	}
	stop := StoppedByRelease
	if stopping != 0 {
		stop = StoppedByPause
	}
	wake.StoppedBy = stop.word()
	e.logOnCommit(ctx, "wake: a released pod is coming back", "issue", issue.Key, "role", released.Role, "kind", kind, "detail", detail,
		"pause", pause, "stopped_by_pause", stopping)
	row := wakeRow(*issue, released.Role, kind, detail, pause, taskText(wake))
	if row.Claim, err = claimNamed(*issue, released.Role, released.Token); err != nil {
		return false, fmt.Errorf("the woken claim %s of %s: %w", released.Token, issue.Key, err)
	}
	row.RetroRun, row.RetroWake = retroRun, retroWake
	if check != nil {
		row.CheckOpenedAt = check.OpenedAt
	}
	return true, e.enqueue(ctx, tx, issue.Key, row)
}

// OpenWorkers is the role of the worker of each of issue's steps that take work (OpenStepsOf),
// each role once, in the order of its first such step, and none where no step takes work. It
// answers which roles a pause's stop, a release and a cancel of a release while the project is
// paused arm a backstop for — an architect gets none, because nothing of its own is due and a
// sub-architect woken for nothing would hold a pod open for the backstop period.
func OpenWorkers(issue record.Issue) []claim.Role {
	var workers []claim.Role
	for _, step := range OpenStepsOf(issue) {
		if !slices.Contains(workers, step.Role) {
			workers = append(workers, step.Role)
		}
	}
	return workers
}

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

// IssueAtStep is issue as a reader that gives step its work reads it: the issue standing at the
// phase step runs as, so what the reader queues for the step names that phase, and two steps of
// one issue at two phases are two starts rather than one start of the issue's phase. For an
// issue whose one task runs, that is the issue's own phase.
func IssueAtStep(issue record.Issue, step record.RunningStep) record.Issue {
	issue.Phase = step.Phase
	return issue
}

// PromotedOwners is the roles a promotion brings back on a member's own work (admit's
// startMidPhaseMembers): the role of each of its steps that take work (OpenStepsOf), in task id
// order, each once. A held member and one at an architect's step (accepting) have none, and so
// has one that stands at no step.
func PromotedOwners(member record.Issue) []claim.Role {
	return OpenWorkers(member)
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
