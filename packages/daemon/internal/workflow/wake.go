package workflow

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Pods is the daemon's record of its released pods as the workflow reads and writes it: the Envoy
// listener's liveness report, the claims a release left released, the wake that brings one back,
// and the backstop a wake fires. The daemon hands one in (Config.Pods, the store's own
// PodRecordsOf), which holds the project as the claim-keyed tables spell it, so the engine carries
// one project and reaches Postgres through an interface here as it does through record.Store.
//
// A wake is taken whole by TakePodWake: the resume recorded against the release the wake ends,
// or against the pause that holds it, which the claim's one open resume refuses a second of. Only
// that claim's backstop is cancelled; another claim of the same role keeps its backstop.
// part of it.
type Pods interface {
	RecordListenerReady(ctx context.Context, tx pgx.Tx, at time.Time) error
	ReleasedClaimOfToken(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (supervise.Claim, bool, error)
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	ClaimInReleaseBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, time.Time, bool, error)
	ClaimInReleaseByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, time.Time, bool, error)
	StartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error)
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	TakePodWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, kind string, at time.Time, pause int64) (bool, error)
	PauseOfWake(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, mark int64) (held, stopping int64, err error)
	ClosePodGoneResume(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (newest int64, closed bool, err error)
	FirePodBackstop(ctx context.Context, tx pgx.Tx, id int64) (bool, error)
	PodBackstopArmedAt(ctx context.Context, tx pgx.Tx, id int64) (time.Time, bool, error)
	VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (store.VolumeNoticeCounts, error)
	RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error)
	OpenPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error)
	CancelPodBackstops(ctx context.Context, tx pgx.Tx, issue string) error
	ArmPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, armed, due time.Time) error
}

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

var wakePreamble = "Your issue's pod had been released while it was idle, and this wake brought it back. " +
	WorkspaceAfterRelease + " Your session is as you left it. "

const pauseWakePreamble = "Your project was paused, and its pause stopped your session. This wake started it again. " +
	"Your pod, your workspace and any work you had not pushed are as you left them. "

const exitWakePreamble = "Your session ended on its own, and its exit stopped your role. This wake started it again. " +
	"Your session is as you left it. "

const (
	releaseAway, pauseAway         = "while your pod was gone", "while your session was stopped"
	releaseBackstop, pauseBackstop = "the release's backstop", "your backstop"
)

const cancelledWakePreamble = "An idle release of your issue's pod stopped your role, and that release did not finish, " +
	"so your role goes on in the same pod. Your session, your workspace and any work you had not pushed are as you left them. "

// WakeStop is what stopped the session a wake brings back, which the wake's task names first.
type WakeStop int

const (
	// StoppedByRelease: an idle release stopped the session and took its pod, which the wake
	// brings back as a fresh pod. The release applies the workspace check before taking a disk;
	// a retained volume can outlive the pod (WorkspaceAfterRelease).
	StoppedByRelease WakeStop = iota
	// StoppedByPause: a project's pause stopped the session and kept its pod, its workspace and
	// its unpushed work as they were (decision 16 of dispatch://INFRA-3759).
	StoppedByPause
	stoppedByCancelledRelease
	// StoppedByExit: the agent's own exit stopped the session of a tree root's architect, which
	// the exit suspended rather than retired (supervise.SuspendedByExit). A message published to its
	// role topic, a message to its session or on a topic it follows, a notice the daemon holds for it,
	// or a task wakes it as a released claim is woken (listenerWakeExited).
	StoppedByExit
)

// WorkspaceAfterRelease is the shared workspace notice in the wake task of a role whose pod was
// released (WakeTask) and in the role plugin's notice when its launcher recreated the workspace
// (packages/pi-shared/src/workspace-recreated.ts). It describes what the workspace read protects
// before a release takes a disk, what a recreated workspace holds, and what work can still be lost.
// A retained volume can outlive the pod, so the text says what happens when the disk goes with it.
// The text is workspace-after-release.txt beside this file, embedded here and read by the plugin's
// test, which holds the plugin's copy to the data file; the file's final newline is not included.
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
// sentence of the review round (reviewround.RoundSentence), which the queue appends to it as to
// every task of the reviewer (queuedRow, namingTheReviewRound). The reason is the reviewer's
// normal path: one waiting for CI it cannot judge yet is released after the idle period and woken
// by the CI settlement, so the wake is its newest task.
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

func wakeWords(stop WakeStop) (preamble, away, backstop string) {
	switch stop {
	case StoppedByPause:
		return pauseWakePreamble, pauseAway, pauseBackstop
	case stoppedByCancelledRelease:
		return cancelledWakePreamble, pauseAway, releaseBackstop
	case StoppedByExit:
		return exitWakePreamble, pauseAway, pauseBackstop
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

func retellWakeTask(kind, detail, task string, from, to WakeStop) (string, bool) {
	rest, ok := strings.CutPrefix(task, WakeTask(kind, detail, from))
	if !ok {
		return task, false
	}
	return WakeTask(kind, detail, to) + rest, true
}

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
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		if fact.Kind == intake.ListenerWakeRole && fact.Kept {
			return intake.Result{}, e.firstMessageWake(ctx, tx, claim.Token(fact.Role))
		}
		return intake.Result{Unspent: fact.Kind == intake.ListenerWakeFollowed}, nil
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	switch {
	case named.Released():
		return intake.Result{}, e.listenerWakeReleased(ctx, tx, named, kind, detail)
	case named.ExitSuspended():
		return intake.Result{}, e.listenerWakeExited(ctx, tx, named, kind, detail, fact.Kind)
	case fact.Kind == intake.ListenerWakeRole:
		return intake.Result{}, e.retroWake(ctx, tx, named)
	}
	return intake.Result{}, nil
}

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

func (e *Engine) listenerWakeReleased(ctx context.Context, tx pgx.Tx, released supervise.Claim, kind, detail string) error {
	issue, err := e.store.Issue(ctx, tx, released.Issue)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.wakeReleased(ctx, tx, issue, released, kind, detail, "")
	return err
}

func (e *Engine) listenerWakeExited(ctx context.Context, tx pgx.Tx, exited supervise.Claim, kind, detail, reportKind string) error {
	issue, err := e.store.Issue(ctx, tx, exited.Issue)
	if err != nil || issue == nil {
		return err
	}
	root := issue
	if issue.Tree != issue.Key {
		root, err = e.store.Issue(ctx, tx, issue.Tree)
		if err != nil || root == nil {
			return err
		}
	}
	if !pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow) {
		if reportKind == intake.ListenerWakeRole {
			return e.retroWake(ctx, tx, exited)
		}
		return nil
	}
	pause, _, err := e.cfg.Pods.PauseOfWake(ctx, tx, issue.Key, exited.Token, 0)
	if err != nil {
		return err
	}
	if queued, err := e.startAlreadyQueued(ctx, tx, issue, exited.Token, exited.Role, kind, detail); err != nil || queued {
		return err
	}
	e.logOnCommit(ctx, "wake: a role its own exit stopped is starting again", "issue", issue.Key, "role", exited.Role,
		"kind", kind, "detail", detail, "pause", pause)
	start := wakeRow(*issue, exited.Role, kind, detail, pause, WakeTask(kind, detail, StoppedByExit))
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	if start.Claim, err = record.SuperviseClaimNamed(project, issue.Key, exited.Role, exited.Token); err != nil {
		return fmt.Errorf("the woken claim %s of %s: %w", exited.Token, issue.Key, err)
	}
	start.ExitWake = true
	return e.enqueue(ctx, tx, issue.Key, start)
}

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
		if record.StepTakesWork(hold, step) && !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	if accepting && record.InWorkflow(issue) {
		roles = append(roles, claim.RoleArchitect)
	}
	return roles
}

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

const acceptanceHead = "the head of pull request #"

func settledOn(detail string) string {
	if strings.HasPrefix(detail, acceptanceHead) {
		return detail
	}
	return "your pull request's head: " + detail
}

func acceptanceSettled(fact intake.PullRequestChecks, number int, issue string) string {
	return fmt.Sprintf("%s%d of %s: %s; %s waits in accepting for your acceptance, which no worker gives: "+
		"read the evidence, then sign_off or request_backward_move", acceptanceHead, number, issue, describeSettlement(fact, strconv.Quote), issue)
}

func settlementDetail(fact intake.PullRequestChecks) string {
	return describeSettlement(fact, func(name string) string { return name })
}

const summaryLeftOut = " and %d more"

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

const wakeChecksBytes = 8 << 10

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

func checksListed(pr record.PullRequest, statusesUnread bool) string {
	checks, statuses := ciListed(pr, statusesUnread)
	return checks + statuses
}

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
	if queued, err := e.startAlreadyQueued(ctx, tx, issue, released.Token, released.Role, kind, detail); err != nil || queued {
		return false, err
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

func (e *Engine) startAlreadyQueued(ctx context.Context, tx pgx.Tx, issue *record.Issue, token claim.Token, role claim.Role, kind, detail string) (bool, error) {
	queued, err := e.cfg.Pods.StartQueued(ctx, tx, issue.Key, token, issue.GenerationOf("start", role))
	if err != nil || !queued {
		return false, err
	}
	e.logOnCommit(ctx, "wake: the role is coming back on a start already queued; this wake takes nothing",
		"issue", issue.Key, "role", role, "kind", kind, "detail", detail)
	return true, nil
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

// RetroWakeOf is the retro after a close that a wake of issue's claim token is for, at now: run is
// the run of the issue's open retro after its close where token is that retro's agent, and
// architect is true where issue is its tree's root, token is that root's own architect and the tree
// takes the wake of a retro's finding (record.Store.TreeTakesRetroWake: a retro after a close of an
// issue of the tree is open, or the last one ended within the hour Envoy keeps the finding's
// message, pods.RetroWakeWindow, since the retro's agent reports a moment after it publishes);
// neither where the claim serves no such retro. It is the one rule of which claims a retro after a
// close holds the pod for (pods.Standing.RetroHolds), which the workflow's wake of a released claim
// (wakeReleased), its wake of a root architect a role message names (retroWake), the outbox's wake
// for a delivery it holds (internal/daemon's retroHoldsClaim) and the boot's start of a claim the
// project release stopped (OutOfWorkflowStartOf) each read in the transaction it runs in, so they
// bring the same claims back.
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
