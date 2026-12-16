package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PhaseFinished says whether issue's phase is over by its own terminating fact rather than by its
// worker's completion, so no worker of it is started or resumed for it. Merging's fact is the pull
// request of the task that merges being merged, the issue's merge (a merged pull request of
// another task of its plan finishes no merging), which it reads by the one statement of that rule
// (record.MergedInMerging, where a pull request the record does not hold is not merged): the merger
// merges, the daemon merges nothing, and the merge then moves the issue on to verifying
// (closeMerged), where its close waits for its checks and for the issues beneath it, except a merge
// into another issue's branch (record.PullRequest.MergedIntoIssueBase), which moves nothing and
// still leaves the merger nothing to merge. A merge in hand whose close a pull request of the
// issue's set still holds (setHolds) moves nothing either (dispatch://INFRA-5910 D4), and leaves
// merging unfinished: its merger keeps working them. Accepting's is the architect's sign-off, which
// moves the issue on in the transaction that records it, so an issue standing in accepting is
// always still waiting for it; every other phase ends with its worker's completion, which moves
// the issue too. A recorded completion answers nothing here: the merger's is recorded and moves no
// issue. The pull request's state is what it reads, so it reads the row alone: the one the run of
// the merging task's place names, an ended run's too, and, where that place has no run yet, the
// row the record ranks for the merge (record.Store.MergeRunPullRequestRow); and of a merge in hand
// the links of the issue's set, under the configured renames.
func PhaseFinished(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue) (bool, error) {
	pr, err := phaseFinishedByRun(ctx, store, renames, tx, issue.Key, issue.Phase)
	return pr != nil, err
}

// phaseFinishedBy is the pull request whose merge finished the phase at of the issue keyed key by
// PhaseFinished's rule, under renames, read once, nil where that phase is not finished, for a
// reader that asks it of a phase the issue's copy does not name yet, the step it is about to start
// before any run of it has (startAgent, recordUpgradedMerge): it reads the row the record ranks for
// the merge (record.Store.MergePullRequestRow).
func phaseFinishedBy(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, key string, at phase.Phase) (*record.PullRequest, error) {
	if at != phase.Merging {
		return nil, nil
	}
	pr, err := store.MergePullRequestRow(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return mergeFinishedBy(ctx, store, renames, tx, key, pr)
}

// phaseFinishedByRun is phaseFinishedBy for a reader of a step of the issue keyed key that has a
// run, as a carried root's start reads where that merge went (ArchitectStartOf), the ready of a
// worker (readyWorkerTask), a silence (PhaseWorkerOwedTurn) and the boot's and the promotion's
// passes over the issues at work (PhaseFinished): the merge it judges is the pull request the run
// of the merging task's place names, an ended run's too, and, where that place has no run of the
// issue's generation, the row phaseFinishedBy reads (record.Store.MergeRunPullRequestRow).
func phaseFinishedByRun(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, key string, at phase.Phase) (*record.PullRequest, error) {
	if at != phase.Merging {
		return nil, nil
	}
	pr, err := store.MergeRunPullRequestRow(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return mergeFinishedBy(ctx, store, renames, tx, key, pr)
}

// mergeFinishedBy is pr, the merge row phaseFinishedBy or phaseFinishedByRun read for the issue
// keyed key standing in merging, where it finished merging: merged (record.MergedInMerging) with no
// pull request of the issue's set holding its close (setHolds); nil otherwise.
func mergeFinishedBy(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, key string, pr *record.PullRequest) (*record.PullRequest, error) {
	if !record.MergedInMerging(pr, phase.Merging) {
		return nil, nil
	}
	holds, err := setHolds(ctx, store, renames, tx, key)
	if err != nil || len(holds) > 0 {
		return nil, err
	}
	return pr, nil
}

func (e *Engine) phaseFinished(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	return PhaseFinished(ctx, e.store, e.cfg.RepositoryRenames, tx, issue)
}

// PastBound is whether at is more than bound before now. A zero at is no recorded moment, and a
// bound of zero or less is one no deployment can set (config's readMinutes and readHours refuse
// it), so both answer false.
func PastBound(at time.Time, bound time.Duration, now time.Time) bool {
	if at.IsZero() || bound <= 0 {
		return false
	}
	return at.Add(bound).Before(now)
}

// ReportExplainsQuiet is whether a claim's own session's report explains why it takes no turn:
// it found background work of its own running, or its phase reminder is due later than now. The
// launch that replaces a process clears its report (store's putClaim), and a report is written
// only onto the launch whose secret authenticated it (store's PutClaimActivity), so the report
// read is the running process's. A reminder already due explains nothing: it is the timer a
// silence repair backs up.
//
// An issue the daemon records as waiting on another issue explains no quiet here. That record
// changes the bound the quiet is judged against (SilenceBound, WaitSilenceBound), and it is read
// from the issue, not from the claim's report.
func ReportExplainsQuiet(background bool, nextReminder time.Time, now time.Time) bool {
	return background || nextReminder.After(now)
}

// WaitSilenceBound is how long a phase worker may be quiet before the daemon calls it silent
// while its issue is one the daemon records as waiting on another issue: the issue gave its
// admission slot back for a Dispatch blocker that is not done, or for an open child its own first
// phase waits for (record.Issue.ReleasedForWaitAt, admit's releaseSlotsForWaits). It is used in
// place of `worker_silence_minutes` by the silence rule (SilentPhaseWorker) and in place of
// `backstop_minutes` by the idle backstop (podBackstopDue, internal/daemon's fireDueBackstops).
//
// It is 24 hours because that is the longest wait dispatch://INFRA-2040 lets a worker declare,
// so a quiet by the worker's own word and a quiet by the daemon's record both leave a worker
// unseen for at most one day (dispatch://INFRA-2746 R9). It is a bound and not a full quiet: the
// mark does not say the worker has nothing to do, so a worker that stopped with work undone is
// still named to its architect within a day.
const WaitSilenceBound = 24 * time.Hour

// SilenceBound is the bound a phase worker of issue is judged silent against: WaitSilenceBound
// while the daemon records issue as waiting on another issue (record.Issue.ReleasedForWaitAt,
// which Store.ReleaseSlotForWait sets and ClearReleasedForWait clears when admission gives the
// issue a slot again), and configured, the deployment's `worker_silence_minutes`, otherwise. The
// mark is read from the record at each pass, so the end of a wait needs no event of its own: the
// first pass after the issue holds a slot again reads configured.
func SilenceBound(issue record.Issue, configured time.Duration) time.Duration {
	if issue.ReleasedForWaitAt != nil {
		return WaitSilenceBound
	}
	return configured
}

// SilentPhaseWorker is whether role's claim in run is a phase worker nothing will prompt, at the
// phase current of its selected task's step: a claim unpromptedPhaseWorker holds, whose session's
// report does not explain its quiet (ReportExplainsQuiet), and whose agent's last recorded step is
// past the bound issue's worker is judged against (PastBound, SilenceBound): bound, the deployment's
// `worker_silence_minutes`, or WaitSilenceBound while the daemon records issue as waiting on another
// issue. A live claim holding no task is owed nothing by the daemon, and the timer that carries a
// worker through its phase runs in its own process (packages/pi-shared/src/phase-reminder.ts), so
// it dies with that process.
//
// The silence handler (workerSilent), admission's tick list (admit's silentWorkers) and its
// stalled-tree measure (admit's workingTrees) all read this one rule, so a worker of a waiting
// issue is silent to each of them only past WaitSilenceBound.
//
// Terms the code does not show:
//   - a suspension held for the agent's turn is not a term: no record carries it
//     (supervise.Claim.SuspensionHeld), and the outbox refuses the start while it holds.
//   - a finished phase or an accepted completion is not a term: this reads no store, so its
//     callers ask PhaseWorkerOwedTurn as well.
func SilentPhaseWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, current phase.Phase, run record.RoleRun,
	bound time.Duration, now time.Time,
) bool {
	if !unpromptedPhaseWorker(issue, root, gate, role, current, run) {
		return false
	}
	c := run.Claim
	if ReportExplainsQuiet(c.ActivityBackground, c.ActivityNextReminderAt, now) {
		return false
	}
	return PastBound(c.Step.LastStep(), SilenceBound(issue, bound), now)
}

// unpromptedPhaseWorker is the half of SilentPhaseWorker that is not about a moment: a live claim
// of the worker of one of issue's steps that take work (OpenStepsOf), on an issue at work in a
// tree that does not linger, up and between turns, in no update round, holding no task it still
// works, with no acting stop and no queued start and recorded in root's tree. Ready and idle are
// both a process waiting to be prompted; the role, not the state, tells a fault from health. The
// last three terms are StartFor's, read the other way, so no claim a start of the daemon's is
// already on its way to is named. Admission's repair of a role behind its entry (admit's
// owedEntryRoles) can name the same claim when it is behind the entry its run names, and
// both then send that entry's work (repairSilence, SendOwedEntry); whichever writes first leaves a
// queued start the other's rule reads and passes over. BackgroundStalledWorker stands on it too,
// so the two rules agree on which claim they are about. current is the phase of the selected
// task's step, not issue.Phase, which can describe another task's work.
func unpromptedPhaseWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, current phase.Phase, run record.RoleRun) bool {
	if run.Claim == nil {
		return false
	}
	if _, ok := readyStep(issue, role); !ok {
		return false
	}
	if !record.AtWork(issue, gate) || root.Lingers() {
		return false
	}
	c := run.Claim
	if c.State != supervise.StateReady && c.State != supervise.StateIdle {
		return false
	}
	if c.UpdateRound != "" {
		return false
	}
	if c.Pending != nil && c.Pending.StillWorked(issue.Generation, current, c.State) {
		return false
	}
	stop := actingStop(run, root)
	return stop == 0 && c.Tree == root.Key && !queuedStartActs(run, stop, current)
}

// PhaseWorkerOwedTurn is whether the worker of a step of issue, at phase current of its selected
// task and whose row is row (the role's row where that task stands, read on its scope: phaseRowOn),
// is still owed a turn, the half of a silence only the store can answer: false for a phase whose
// terminating fact has arrived (phaseFinishedByRun, under renames) and for a role whose completion
// of this phase entry the workflow accepted (row's CompletedAt, which the next phase's start
// clears in clearHandoff). Both the phase and the row are the selected task's, never another
// task's standing or the role's row now across the issue.
func PhaseWorkerOwedTurn(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue, current phase.Phase,
	row record.PhaseRow,
) (bool, error) {
	finished, err := phaseFinishedByRun(ctx, store, renames, tx, issue.Key, current)
	if err != nil || finished != nil {
		return false, err
	}
	return row.CompletedAt.IsZero(), nil
}

func (e *Engine) enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueueAt(ctx, tx, issue, payload, e.now())
}

// enqueueAt enqueues payload for issue due at at: a deadline row (a linger's close, a production
// check's bounds), where enqueue's rows are due now.
func (e *Engine) enqueueAt(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload, at time.Time) error {
	row, err := queuedRow(ctx, tx, e.store, issue, payload, at)
	if err != nil {
		return err
	}
	if start, ok := payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Task != "" {
		recorded, err := e.store.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if recorded != nil {
			if err := endWaitForStart(ctx, tx, e.store, *recorded, start, e.now()); err != nil {
				return err
			}
		}
	}
	return e.store.Enqueue(ctx, tx, row)
}

// queuedRow builds an outbox row. A worker start passes through startRowOnPlan here or through
// startOrOwe, which already has the started task's plan. Both paths give the worker its branch and,
// for the reviewer and a role of the deployment or of the plan (NamesTheRound), name the review
// round in its task when the text does not already name it. The reviewer's task ends with the
// daemon's two sentences of the review round (namingTheReviewRound) in each phase, and a review
// step of a role of the deployment or of the plan with the one sentence of the commit it read
// last, or of the commit another agent's review read, so a kind of task added later cannot be
// queued without them.
//
// The selected run owns the entry and the reviewed-head row. RoundNamed carries the composition
// fact through the queue, so neither a later row update nor task text can compose it twice.
// A start whose task holds the sentences already comes with that fact, and is queued as it is
// before any read. Two kinds do: the stored task of its entry - the start of the transition that
// raised the entry, whose task enter stored through namingTheReviewRound in the same
// transaction, the promoted worker's and the owed entry's - and the reviewer's resume task that a
// ready worker's catch-up and the send of an owed entry whose row stores no task name from the
// reviewer's row their caller read (readyWorkerTask, sendOwedEntry). That is a fact the start
// carries and never a reading of the task's text, which can quote either sentence, a retry's
// reason among it.
func queuedRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload, at time.Time) (record.OutboxRow, error) {
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		return record.NewOutboxRow(issue, payload, at)
	}
	return StartRow(ctx, tx, store, issue, start, at)
}

// StartRow builds a worker's start, including a start queued for news alone.
func StartRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time) (record.OutboxRow, error) {
	return startRowOnPlan(ctx, tx, store, issue, start, at, nil)
}

// startRowOnPlan uses the caller's plan when it already read the scope of this start.
func startRowOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time, stored *record.StoredPlan) (record.OutboxRow, error) {
	if start.Op != "start" || (start.Task == "" && !start.News) {
		return record.NewOutboxRow(issue, start, at)
	}
	if start.Phase != "" && start.Role != claim.RoleArchitect && start.RetroRun == 0 {
		if err := nameStartBranch(ctx, tx, store, issue, &start, stored); err != nil {
			return record.OutboxRow{}, err
		}
	}
	if start.Task != "" && NamesTheRound(start.Role) && !start.RoundNamed {
		named, err := roundTaskOnPlan(ctx, tx, store, issue, &start, stored)
		if err != nil {
			return record.OutboxRow{}, err
		}
		start.Task, start.RoundNamed = named, true
	}
	return record.NewOutboxRow(issue, start, at)
}

// RoundTask names the round of the stored run this start addresses, never another task's role row.
// A task at a join whose review step runs (TaskScope.reviewOpen, tester+reviewer in testing) is
// named as in reviewing, since the reviewer works its round there.
func RoundTask(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest) (string, error) {
	return roundTaskOnPlan(ctx, tx, store, issue, start, nil)
}

func roundTaskOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest, stored *record.StoredPlan) (string, error) {
	if start.RoundNamed || !NamesTheRound(start.Role) {
		return start.Task, nil
	}
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	if standing == nil {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	project, err := claim.ProjectToken(standing.Project)
	if err != nil {
		return "", err
	}
	token, err := start.ClaimOf(project, issue)
	if err != nil {
		return "", err
	}
	var run record.Run
	var found bool
	if start.PlanTask != "" && start.Entry == 0 {
		run, found, err = store.LastRunOfRole(ctx, tx, issue, standing.Generation, start.PlanTask, start.Role)
	} else if start.Entry != 0 {
		run, found, err = store.RunOfEntry(ctx, tx, issue, standing.Generation, token, start.Role, start.Entry)
	} else {
		run, found, err = store.RunOfClaim(ctx, tx, issue, standing.Generation, token)
	}
	if err != nil {
		return "", err
	}
	if !found || run.Role != start.Role || start.PlanTask != "" && run.Ref.Task().String() != start.PlanTask {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	if stored == nil {
		stored, err = store.Plan(ctx, tx, issue, standing.Generation)
		if err != nil {
			return "", err
		}
	}
	rows, err := store.Phases(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
	at, _ := run.Phase()
	if scope, ok := scopeOn(*standing, stored, run.Ref.Task().String()); ok {
		at = scope.at()
		// A task at a join whose review step runs is named as in reviewing (RoundTask).
		if scope.reviewOpen() {
			at = phase.Reviewing
		}
	}
	var roles []record.PlanRole
	if stored != nil {
		roles = stored.Roles
	}
	if !keepsOneReviewCommit(roles, start.Role) {
		row, err = reviewHistoryRow(ctx, tx, store, *standing, run.Ref.Task().String(), row, []record.Run{run})
		if err != nil {
			return "", err
		}
	}
	row = reviewRunRow(row, run)
	other, err := otherReviewForRound(ctx, tx, store, *standing, at, stored, rows, row)
	if err != nil {
		return "", err
	}
	return namingReviewRun(start.Task, run.Role, at, stored, row, run, other), nil
}

// A stored run keeps its type when a later plan changes the role or type at its place.
func namingReviewRun(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, run record.Run, other string) string {
	if claim.IsDeploymentRole(role) {
		if !stepTypeNamesTheRound(role, at) || plan.Type(run.Kept.Type) != plan.TypeReview {
			return task
		}
		return namingReviewHead(task, row.ReviewedHead, other)
	}
	return namingTheReviewRound(task, role, at, stored, row, other)
}

// status queues the Dispatch write for a status the workflow has just given issue. reason is the
// text the write posts on the issue before the status lands (record.StatusWrite.Reason), which
// transition gives only for a move nothing else on Dispatch explains (moveReason), and is empty
// for every other write. A move that writes no status, since its target phase shares the status
// the issue already shows (implementing back to planning, both in_progress; accepting back to
// reviewing; merging back to retro) or has none, still posts its reason, as a message of its own:
// carried only on a status row, the reason would reach no issue, which would then show nothing of
// the move at all. A status that reads as out of the workflow is the daemon's own close — the
// done a merge writes — and it goes as a close row, fenced on the run it ends
// (record.CloseStatusWrite): the ordinary rule drops a row whose issue has left the workflow, which
// is every close, so a close judged by it would be lost on its first ISSUE_CHANGED and leave the
// issue open in Dispatch for good.
func (e *Engine) status(ctx context.Context, tx pgx.Tx, issue record.Issue, status, reason string) error {
	if status == "" || issue.Status == status {
		if reason == "" {
			return nil
		}
		return e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: reason})
	}
	if record.OutOfWorkflow(status) {
		return e.enqueue(ctx, tx, issue.Key, record.CloseStatusWrite(status, issue.Status, "", issue.Generation))
	}
	return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(status, issue.Status, reason))
}

// moveReason is what a move's status write posts on the issue, for the one move nothing else on
// Dispatch explains: a worker's backward move (TriggerBackward, request_backward_move). The request
// reaches the daemon's API and no Dispatch record, so an architect's send-back from accepting
// showed a bare status change, with its reason only in the notice and the next role's task over
// Envoy. Every other move is recorded on Dispatch by the act that makes it, a tester's or a
// reviewer's hand-off, so it posts nothing: transition also carries a review's whole body, which
// does not go on the issue a second time. A person reads this text on the issue, so a backward
// move's names the role that asked, by, and gives its words.
func moveReason(trigger TriggerKind, from, to phase.Phase, by claim.Role, reason string) string {
	if trigger != TriggerBackward {
		return ""
	}
	return backwardMoveReason(from, to, by, reason)
}

// backwardMoveReason is a worker's backward move as the issue shows it: the phase it left, the one
// it went to, the role that asked, by (the role running the step left, which backward holds the
// requester to: at step the role the deployment defines) and that role's own words, or that it
// gave none.
func backwardMoveReason(from, to phase.Phase, by claim.Role, reason string) string {
	asked := fmt.Sprintf("Legion moved this issue from %s back to %s at the %s's request", from, to, by)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return asked + ", which gave no reason."
	}
	if strings.HasSuffix(reason, ".") || strings.HasSuffix(reason, "!") || strings.HasSuffix(reason, "?") {
		return asked + ": " + reason
	}
	return asked + ": " + reason + "."
}

// backwardReasonRefusal is the refusal code and message for a backward move whose post Dispatch
// would refuse, and two empty strings for one it takes. The move posts its reason on the issue
// (moveReason), and Dispatch refuses a body past the bounds it publishes, or one that holds an
// ask block, on every attempt: refused at the post, the reason would reach no issue and the
// worker would never learn why. So backward refuses it before anything moves, as closeRoot does a
// close's reason (api's closeRoot). The text measured is the post the outbox makes, this move's
// sentence under its marker (record.LongestPost), read by the server's own reader
// (dispatchbody.Check), so the daemon refuses exactly what Dispatch refuses.
func backwardReasonRefusal(from, to phase.Phase, by claim.Role, reason string) (string, string) {
	over := dispatchbody.Check(record.LongestPost(backwardMoveReason(from, to, by, reason)))
	if over == nil {
		return "", ""
	}
	if dispatchbody.IsDecisionBlock(over) {
		return "BACKWARD_REASON_DECISION_BLOCK", fmt.Sprintf("the reason holds an ask block, and the move posts the reason on the issue as a message, where nobody can answer one: %s; the move was not applied, so ask again with a reason that states what is wrong rather than asking a question", over)
	}
	return "BACKWARD_REASON_TOO_LONG", fmt.Sprintf("the reason makes a message Dispatch refuses: %s; the move was not applied, so ask again with a shorter reason", over)
}

// notice tells the architect that owns the issue; a notice of no kind (noticeFor's, for a move
// that tells it nothing) enqueues nothing.
func (e *Engine) notice(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice) error {
	if notice.Kind == "" {
		return nil
	}
	return e.enqueue(ctx, tx, issue, notice)
}

// noticeWithController tells the architect that owns the issue and, in an outbox row of its own,
// the project's controller: the two publishes retry apart, so a controller's role topic that keeps
// failing never sends the architect the same notice again. Two notices are told this way, each one
// the controller acts on: the architect's escalation of a hold, which hands the held issue to the
// controller, and a claim write the store refused, which the controller files as a defect of the
// daemon (retryOrEscalate, claimWriteRefused). The tree architect's own failed claim reaches both
// too while its root is not done, since every notice of the tree that no child's own architect
// takes reaches that architect, but in two rows that differ, which claimFailed writes itself.
func (e *Engine) noticeWithController(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice) error {
	if err := e.notice(ctx, tx, issue, notice); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, record.ControllerNotice(notice))
}

// logOnCommit writes one Info line once the fact's transaction commits (store.OnCommit), so a
// fact rolled back writes nothing and one retried after a failed commit writes it once.
func (e *Engine) logOnCommit(ctx context.Context, msg string, args ...any) {
	store.OnCommit(ctx, func() { e.log.Info(msg, args...) })
}

// warnOnCommit is logOnCommit at Warn, for a committed fact that stalls a round and tells nobody
// else: a log monitor keys on it where an Info line would drown.
func (e *Engine) warnOnCommit(ctx context.Context, msg string, args ...any) {
	store.OnCommit(ctx, func() { e.log.Warn(msg, args...) })
}

// refused is a committed 409: the fact changed nothing, and the caller is told why.
func refused(code, message string) intake.Result {
	return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: code, Message: message}}
}

// refusedLingering refuses a worker's request on issue while its tree lingers: linger holds the
// member where it stood (record.TreeLingers), so the request changed nothing.
func refusedLingering(issue record.Issue, request string) intake.Result {
	return refused("TREE_LINGERING", fmt.Sprintf("the tree %s is lingering after it left the workflow, so %s of %s changed nothing", issue.Tree, request, issue.Key))
}

// clearHandoff empties the handoff a role reported for its previous phase — its commit, the
// Dispatch handoff record the daemon wrote of its report, that report and the session it was
// written for, its verdict and summary, and the review round's decision, which ends with the
// round — keeping its claim and the review rounds, when a transition starts it on a new phase. A
// role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect reports no handoff, so it has none to clear:
// its phases row holds only the entry it was handed work on (EnterArchitect), which no move
// between phases clears. The row cleared is role's row where w's task stands (phaseRowOn), so a
// step that runs again clears its own row and leaves the report of every other step of the role.
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	if role == claim.RoleReviewer {
		if err := e.clearLinkedDecisions(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return nil
	}
	if recordsSteps(issue) && !e.keepsOneCommit(w, role) && len(row.Reviews) == 0 && row.ReviewedHead != "" {
		prepared, err := reviewHistoryRow(ctx, tx, e.store, issue, w.Task, row, nil)
		if err != nil {
			return err
		}
		row.Reviews = prepared.Reviews
	}
	return e.store.PutPhase(ctx, tx, phaseHandoff{}.onto(row))
}

// clearLinkedDecisions empties the decision of a review round each pull request issue links holds
// of its own (record.PullRequest.ReviewDecision), as the reviewer's start on a new round empties
// the decision on its row (clearHandoff).
func (e *Engine) clearLinkedDecisions(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused != "" {
			continue
		}
		row, err := e.pullRequestRow(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if row == nil || row.Issue != issue || row.ReviewDecision == nil {
			continue
		}
		pr, err := e.pullRequest(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr == nil {
			continue
		}
		pr.ReviewDecision = nil
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	return nil
}

// phaseHandoff is the handoff a role reported for one phase, which is the one list of the fields
// clearHandoff empties. Both halves of that clear are derived from this list: the write is the
// empty handoff put back on the row (onto), and the decision to write compares the handoff the
// row carries with that same empty one, so the fields cleared and the fields the decision stands
// on cannot drift apart. It is a struct of its own, and not record.PhaseRow, because the decision
// is a comparison and a phase row cannot be compared: the row holds the map of its backward moves
// (record.PhaseRow.BackwardMoves), and Go refuses == on a struct type that holds a map whatever
// its values are, two nil maps included.
type phaseHandoff struct {
	commit         string
	dispatchRecord string
	version        int
	report         string
	session        string
	verdict        string
	summary        string
	decision       *record.ReviewDecision
	completedAt    time.Time
}

// handoffOf is the handoff row carries.
func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		report: row.HandoffReport, session: row.HandoffSession, verdict: row.Verdict, summary: row.Summary, decision: row.Decision,
		completedAt: row.CompletedAt,
	}
}

// onto is row carrying h, with every other field of the row — its claim, its rounds and their
// counts — left as it stands.
func (h phaseHandoff) onto(row record.PhaseRow) record.PhaseRow {
	row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = h.commit, h.dispatchRecord, h.version
	row.HandoffReport, row.HandoffSession = h.report, h.session
	row.Verdict, row.Summary, row.Decision = h.verdict, h.summary, h.decision
	row.CompletedAt = h.completedAt
	return row
}

// suspend stops every claim role holds on issue, for reason, which each suspended claim logs: a
// role can hold two claims (a second agent's numbered claim beside its own) — and each gets a
// suspend row naming it (claimTargets, record.SuperviseRequest.Claim), which the executor reads to
// suspend that claim (record.SuperviseRequest.ClaimOf). A role with no claim enqueues the role's
// own suspend, which the executor finds no claim for and finishes.
func (e *Engine) suspend(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, reason string) error {
	targets, err := e.claimTargets(ctx, tx, issue)
	if err != nil {
		return err
	}
	found := false
	for _, target := range targets {
		if target.role != role {
			continue
		}
		found = true
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: role,
			Claim: target.token, Generation: issue.Generation, Reason: reason}); err != nil {
			return err
		}
	}
	if found {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: role, Generation: issue.Generation, Reason: reason})
}

// testerVerdictLabel labels the tester's verdict a started worker's task carries.
const testerVerdictLabel = "Tester's verdict"

// reviewerVerdictLabel labels the review's decision, with the head it read, that the task of the
// start after a join carries beside the tester's verdict (joinedStartReport): approved or
// changes_requested, as the reviewer's phases row keeps it (record.ReviewDecision.State).
const reviewerVerdictLabel = "Reviewer's verdict"

// start is startWith with no mark of its caller's.
func (e *Engine) start(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, pull taskPull) error {
	return e.startWith(ctx, tx, s, role, begun, startMarks{}, pull)
}

// startWaited sends a persisted start after its join or agent wait, with marks. An explicit
// first-start mark keeps its text free of an own pull request and resolves it at the actual start
// (resolvedFirst), neither from its origin phase nor from its text. Otherwise a known selection
// decides the new run, while unknown legacy work keeps its old text and selection.
func (e *Engine) startWaited(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks) error {
	if begun.StartFirst {
		return e.startWith(ctx, tx, s, role, begun, marks, firstStartPull)
	}
	pull, err := e.savedPull(ctx, tx, s, begun.StartPull)
	if err != nil {
		return err
	}
	return e.startWith(ctx, tx, s, role, begun, marks, pull)
}

// startWith starts what a move of issue into the phase it now stands in starts, from being the
// phase the move left, with marks, its caller's beside the round's sentences every start of a step
// carries (startMarks.roundNamed). Its callers are startMove, for the transition and the release of
// a retro held for children (StartHeldRetro), and, through start with no mark, the return out of
// awaiting_children (ReturnFromChildren), the start of each ready task at its first step
// (startReady), the start again of a stopped task there (startAtFirstStep) and the start the
// workflow core makes once a freed agent takes a waiting step (StartWaitedStep), so a move into a
// phase starts the same things whichever makes it: a held
// accepting whose pull request merged during the wait goes back on today's path into accepting.
//
// A phase worker, role, is started on work, the task composed for it, in a start stamped with that
// phase and with the entry it raises for that role (enter), which keeps work as the task the role
// was given for that entry and answers the text the worker is sent: work with the daemon's
// decorations of a send, the base-merge sentence of a testing task of a parent and the reviewer's
// round sentences. Its start carries the mark that what it sends, the task enter stored, holds
// the round's sentences already (startMarks.roundNamed), and, from startMove alone, the mark of
// the owner's sign-off; no other, a fresh session among them: the operator's
// `legion claims retry --fresh-session` reaches a retry of a held phase (restart) and never a
// transition's start.
// begun says how the entry is raised, from the phase the move into that phase left
// (record.WaitedStart.StepWaitFrom) and whether that move was a move back (StartMovedBack), each
// the caller's, since the issue record already names the phase it moved into by the time a start
// is made, and what the task tells beside where the work stands (startTaskOf). A phase with no
// worker starts nobody.
//
// The architect's two phases, admitted and accepting (the owner's acceptance, record.PlaceRole),
// start no worker: the architect is already started — admission starts a root's with its tree
// and a child's own starts with the child's first phase (StartFirstPhase). They start the step
// the issue stands in, which no worker's start begins (startStandingStep): accepting's step, and
// nothing for admitted, which runs none (stepAt). The start of the owner's acceptance tells its
// owner, the issue's own architect, the step as one owner-step with the task told composes
// (tellOwnersAcceptance), so accepting is told the whole task a worker's start is given.
//
// Every phase start of a child, the move into accepting among them, first starts the child's own
// architect again when its claim has failed (reviveArchitect). This function is the one place in
// the workflow that does this, since its six callers above are the only phase starts. Outside the
// workflow, a re-admission brings a mid-phase child's failed architect back with the member's
// other roles (admit's startMidPhaseMembers), and so does an operator's retry. A restart of a held
// phase (restart), a promoted start (StartPromotedWorker), an owed entry (SendOwedEntry) and a
// resume task each hand a role the work of a phase the issue already stands in, and the owed-entry
// sweep runs every minute, so none of them revives the architect.
//
// One selection must govern the given text, start commit and new run; an ended run at the
// destination cannot select the restart's pull request. A deferred first start resolves after
// its wait without adding an own-pull-request line to its text.
//
// It is the one place a phase worker's step starts, and an agent does one step at a time: where
// the step's agent does a step of another task, or a step of another task has waited for it since
// earlier, the step waits for its agent instead (agentBusyFor), and nothing of it starts: no entry
// is raised, no start is counted, no start is queued and no record of the step is written. The
// workflow core holds the one wait for that agent (awaitAgent): the task stands at the step, and
// its row keeps begun whole (record.Store.KeepWaitedStart) with the core's wait's mark, so the start
// after the wait, which the core makes once the agent is free (its agent_available, at the settle
// of a fact, StartWaitedStep), raises the entry and sends the work this start kept. A start waiting
// for its join queues that join first.
// The merge never waits for an agent, so its sign-off mark is never lost in this queue.
//
// The start names the person's re-admission that produced it (startMarks.readmission), which
// resets each claim it reaches once: the one begun keeps
// (record.WaitedStart.Readmission) — a start that waited for its agent or for the join of its
// task's needs, the return out of awaiting_children of a start a re-admission's held
// (ReturnFromChildren), the first step of a task a held root's release left waiting at no act
// (startReady) — else the one a held root's release names on ctx (withReadmission), which begun
// takes before the join's check, so it keeps it through a wait for the join or for its agent,
// else, for the first step's start of a generation a re-admission opened — the move out of
// admitted, whose phase the wait keeps (record.WaitedStart.StepWaitFrom) — that re-admission
// (record.Issue.Readmitted), read when the start is made. Every other start names none.
//
// Where the task stands at a join (Walk.joins, tester+reviewer), each step of it whose report the
// join has not taken starts here, together, on the head begun names (stepsToStart): role is the
// role of the join's first step, and each later step starts on its own view of s (stepView), as
// its own role, with its role's handoff cleared as the transition clears the first's
// (clearHandoff), so no report of an earlier round stands for it. Every start of the join clears
// them once, whether its steps then wait for their agents or start, but the start after the join's
// wait for its agents (the walk waited for its agent, Walk.Wait): that start clears nothing, so a
// person's decision given during the wait stands in the round it raises, as it does for a step of
// its own. Each of them names the re-admission begun keeps, so each claim the join reaches resets
// once, and carries marks and the one pull request the start selected.
// They wait for their agents as one: where the agent of any of them is busy, the join waits, and
// the hand-on starts it whole.
func (e *Engine) startWith(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks, pull taskPull) error {
	if begun.Readmission == nil {
		begun.Readmission = readmissionIn(ctx, s.issue.Key)
	}
	if role == "" && s.walk.Wait != record.StepWaitJoin {
		return nil
	}
	var err error
	switch {
	case pull.decided || pull.first || pull.legacy:
	case begun.StartPull.Known || begun.StartTask != "":
		if pull, err = e.savedPull(ctx, tx, s, begun.StartPull); err != nil {
			return err
		}
	default:
		if pull, err = e.startPull(ctx, tx, s, pull); err != nil {
			return err
		}
	}
	if !pull.legacy {
		begun.StartPull = pull.snapshot()
	}
	begun.StartFirst = pull.first
	if s.walk.Wait == record.StepWaitJoin {
		return e.waitForJoin(ctx, tx, s, role, begun)
	}
	if err := e.reviveArchitect(ctx, tx, s.issue, s.workPhase()); err != nil {
		return err
	}
	if role == claim.RoleArchitect {
		if err := e.startStandingStep(ctx, tx, s, pull); err != nil {
			return err
		}
		return e.tellOwnersAcceptance(ctx, tx, s, pull, func(at Standing) string { return startTaskOf(begun, s.issue, at) })
	}
	waited := s.walk.Wait == record.StepWaitAgent
	if begun.AgentWaitEffect > 0 {
		return e.awaitAgent(ctx, tx, s, begun)
	}
	waits, err := e.agentBusyFor(ctx, tx, &s, role, marks.owedEffect != 0)
	if err != nil {
		return err
	}
	if !waited {
		for _, step := range s.stepsToStart() {
			if step.join == "" {
				continue
			}
			if err := e.clearHandoff(ctx, tx, step.issue, step.walk, step.walk.endingRole(step.walk.placePhase())); err != nil {
				return err
			}
		}
	}
	if waits {
		return e.awaitAgent(ctx, tx, s, begun)
	}
	if pull, err = e.resolvedFirst(ctx, tx, s, pull); err != nil {
		return err
	}
	for _, step := range s.stepsToStart() {
		stepRole, told := role, begun
		if step.join != "" {
			// A later step of the join is told a task of its own, composed from begun's report and
			// reason at its own standing, never the task begun holds as written, which is the
			// first step's (ReturnFromChildren).
			stepRole, told.StartTask = step.walk.endingRole(step.walk.placePhase()), ""
		}
		if err := e.startOne(ctx, tx, step, stepRole, told, marks, pull); err != nil {
			return err
		}
	}
	return nil
}

// startOne starts role's worker on the step s's task stands at, which waits for no agent: the
// entry it raises (enter), with the task composed from where the work stands and begun
// (startTaskOf), and the start that sends it (started) with marks, startWith's, on pull, the pull
// request startWith selected.
func (e *Engine) startOne(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks, pull taskPull) error {
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, startTaskOf(begun, s.issue, at), begun.StepWaitFrom, begun.StartMovedBack, nil, pull)
	if err != nil {
		return err
	}
	marks.roundNamed, marks.readmission = true, begun.Readmission
	if marks.readmission == nil && begun.StepWaitFrom == phase.Admitted {
		marks.readmission = s.issue.Readmitted()
	}
	return e.started(ctx, tx, s, role, sent, entry, marks)
}

// waitForJoin queues the join of the needs of s's task, the task_branch row of the attempt its step
// waits for (record.TaskBranch, Walk.JoinAttempt), and keeps begun, what the start that waits would
// have raised and told, on the task's row (record.Store.KeepWaitedStart), so the start after the
// join raises the entry and tells the task this start would have. Nothing of the step starts: no
// entry is raised, no start is counted or queued and no record of the step is written.
func (e *Engine) waitForJoin(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart) error {
	issue, w := s.issue, s.walk
	if err := e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: w.Task, Attempt: w.JoinAttempt}); err != nil {
		return err
	}
	if err := e.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, w.Task, begun); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step waits for the join of its task's needs", "issue", issue.Key, "tree", issue.Tree, "task", w.Task,
		"place", placeWords(w.Place), "role", role, "needs", w.Needs, "attempt", w.JoinAttempt)
	return nil
}

// startTaskOf is what a start of a step (Engine.start) begun tells the worker of issue, s's copy,
// at the standing at, which the start reads itself (standingPart): the task begun holds as written
// (record.WaitedStart.StartTask), the task the return out of awaiting_children hands its start,
// and else the task composed from where the work stands, begun's report (startReport, which keeps
// only the commit of a deployment step whose verdict and summary at names:
// deploymentReportInStanding), its saved selection and its reason (taskReported). A start whose
// step waits for its agent keeps begun whole on its task's row, and the start after the wait is that
// start again, so a move back keeps its report, its reason and its mark through the wait, a move
// forward the report of the step
// before, and a return from children its task.
func startTaskOf(begun record.WaitedStart, issue record.Issue, at Standing) string {
	if begun.StartTask != "" {
		return begun.StartTask
	}
	if !begun.StartPull.Known {
		// The preceding renderer kept the own pull request and its notes inside StartReport.
		// Keep those bytes in place, and append only the standing's linked pull requests.
		at.own, at.pullNotes = "", ""
	}
	return taskReported(issue, at, begun.StartReport, begun.StartReason)
}

// agentBusyFor says whether the step at the place of s's task must wait for its agent rather than
// start. Both the logical agent and the actual claim must be free, and, for a start the workflow
// core did not owe (decided false), no step of another task may wait for either from earlier: a step
// the record holds waiting for it (record.Store.AgentWaiters), or a busy start of the same fact that
// the fact's settle hands the core (handOff). The core's owed start was decided on the core's own
// queue of the agent's waits (its agentBusy, agent_available), which the engine does not judge
// again: only an agent that turned busy since then holds it. It replaces the deleted waitForAgent,
// which wrote the legacy wait; it writes no wait: the core holds it (awaitAgent). A step that starts
// ends the wait its row records, and any busy start of it this fact still holds. At a join, every
// step of it is a step at the task's place (stepAgentsOfPlace, Walk.joinAt), and the join waits
// where the agent of any of them is busy.
func (e *Engine) agentBusyFor(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, decided bool) (bool, error) {
	issue, w := s.issue, &s.walk
	agents := stepAgentsForStart(*s)
	if len(agents) == 0 {
		if w.Wait == record.StepWaitAgent {
			if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitNone, nil); err != nil {
				return false, err
			}
			w.Wait, w.WaitSince = record.StepWaitNone, nil
			running, err := e.running(ctx, tx, *s)
			if err != nil {
				return false, err
			}
			s.issue.Running = running
		}
		return false, nil
	}
	on := issue
	if issue.ChildrenWait != nil {
		stored, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return false, err
		}
		if stored == nil {
			return false, fmt.Errorf("read whether agents %v of %s are busy for task %s: the record holds no such issue", placedNames(agents), issue.Key, w.Task)
		}
		on = *stored
	}
	running, err := e.running(ctx, tx, *s)
	if err != nil {
		return false, err
	}
	var (
		holder  record.RunningStep
		busy    bool
		named   stepAgents
		behind  string
		waiters []record.RunningStep
	)
	for at := range agents {
		named = agents[at].agents
		for _, step := range running {
			if step.Task == w.Task && agents[at].stands(step) && step.RunsAsAgent != "" {
				named.claim = step.RunsAsAgent
				break
			}
		}
		if holder, busy = agentBusyIn(running, on, s.plan, named, w.Task); busy {
			break
		}
		if decided {
			continue
		}
		first := false
		if at == 0 {
			if waiters, err = e.store.AgentWaiters(ctx, tx, issue.Key, issue.Generation); err != nil {
				return false, err
			}
		}
		for _, waiter := range waiters {
			if !named.holds(waiter) || record.StartHeldByChildren(on, s.plan, waiter.Task, waiter.Phase) {
				continue
			}
			if waiter.Task != w.Task {
				behind = waiter.Task
			}
			first = waiter.Task == w.Task
			break
		}
		if behind == "" && !first {
			behind = handedOffBefore(ctx, issue.Key, w.Task, named)
		}
		if behind != "" {
			break
		}
	}
	if !busy && behind == "" {
		dropHandOffs(ctx, issue.Key, w.Task)
		if w.Wait == record.StepWaitNone {
			return false, nil
		}
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitNone, nil); err != nil {
			return false, err
		}
		w.Wait, w.WaitSince = record.StepWaitNone, nil
		s.issue.Running, err = e.running(ctx, tx, *s)
		return false, err
	}
	args := []any{"issue", issue.Key, "tree", issue.Tree, "task", w.Task, "place", placeWords(w.Place), "role", role, "agent", named.name()}
	if busy {
		args = append(args, "runs", fmt.Sprintf("%s %d", holder.Task, holder.Place.Position))
	} else {
		args = append(args, "behind", behind)
	}
	e.logOnCommit(ctx, "workflow: a step waits for its agent", args...)
	return true, nil
}

// awaitAgent holds begun, the start of s's step whose agent agentBusyFor found busy, on the workflow
// core's one wait for that agent, and makes nothing of the step. The start the core's own wait makes
// (the carrier of its await_agent, whose start obligation begun.AgentWaitEffect names) writes that
// wait on the record as the core keeps it: the step waits for its agent from now where its row
// records no such wait (the move into the place ended the wait the core's save wrote), and its row
// keeps begun with the wait's mark (record.Store.KeepWaitedStart), so the start after the wait is
// this start (StartWaitedStep). Every other start is handed to the core (handOff), which the fact's
// settle gives it (CoreEvents.AwaitAgent): the core opens the one wait, or keeps the one it holds,
// and its carrier keeps begun on the row. The engine writes no wait of its own.
func (e *Engine) awaitAgent(ctx context.Context, tx pgx.Tx, s TaskScope, begun record.WaitedStart) error {
	w := s.walk
	if begun.AgentWaitEffect == 0 {
		return e.handOff(ctx, s, begun)
	}
	if w.Wait != record.StepWaitAgent || w.WaitSince == nil {
		since := e.now()
		if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, w.Task, record.StepWaitAgent, &since); err != nil {
			return err
		}
	}
	return e.store.KeepWaitedStart(ctx, tx, s.issue.Key, s.issue.Generation, w.Task, begun)
}

// handOff is a start of a step the engine found its agent busy for (agentBusyFor), which the
// fact's settle hands the workflow core (CoreEvents.AwaitAgent): the issue, the task, the place
// its step stands at and the agents that step reserves, and begun, the start whole.
type handOff struct {
	issue  string
	task   string
	place  record.TaskPlace
	agents stepAgents
	begun  record.WaitedStart
}

// handOff holds begun, the busy start of s's step, for the fact's settle to hand the core, in place
// of the start of the same task the fact held before; errOutsideFact where no fact holds it.
func (e *Engine) handOff(ctx context.Context, s TaskScope, begun record.WaitedStart) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	agents, _ := stepAgentsAt(s.walk)
	dropHandOffs(ctx, s.issue.Key, s.walk.Task)
	runs.handOffs = append(runs.handOffs, handOff{issue: s.issue.Key, task: s.walk.Task, place: s.walk.Place, agents: agents, begun: begun})
	return nil
}

// dropHandOffs forgets each busy start of task of issue ctx's fact holds for the core: the task
// starts, or holds a later start.
func dropHandOffs(ctx context.Context, issue, task string) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.handOffs = slices.DeleteFunc(runs.handOffs, func(h handOff) bool { return h.issue == issue && h.task == task })
	}
}

// handedOffBefore is the task of the first busy start of another task of issue ctx's fact holds for
// the core whose step reserves either of agents, "" for none: a step that waits for that agent since
// earlier in the fact.
func handedOffBefore(ctx context.Context, issue, task string, agents stepAgents) string {
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		return ""
	}
	for _, h := range runs.handOffs {
		if h.issue == issue && h.task != task && (h.agents.claim == agents.claim || agents.planned != "" && h.agents.planned == agents.planned) {
			return h.task
		}
	}
	return ""
}

// stepAgents reserves both the stored claim's name and the plan's logical agent.
type stepAgents struct{ claim, planned claim.Agent }

// stepAgentsAt reads both names through PlaceAgents. No agent reserves an unstored walk,
// a merge, or a step of the key owner.
func stepAgentsAt(w Walk) (stepAgents, bool) {
	return stepAgentsOf(w, w.Place, w.endingRole(w.placePhase()))
}

// stepAgentsOf reads both names of the agent of the step at place of w's task, whose role is role,
// through PlaceAgents, as stepAgentsAt reads the step at the task's place.
func stepAgentsOf(w Walk, place record.TaskPlace, role claim.Role) (stepAgents, bool) {
	step, ok := w.stepAt(place)
	planned, claimAgent := record.PlaceAgents(step, ok, role)
	agents := stepAgents{claim: claimAgent, planned: planned}
	return agents, ok && agents.claim != ""
}

// placedAgents is the agents of the step at place, one step at the place of a task.
type placedAgents struct {
	place  record.TaskPlace
	agents stepAgents
}

// stands says whether step, a running step of the task, is the step at a's place: its own place
// (record.RunningStep.At), or the task's place where the running step names no place of its own.
func (a placedAgents) stands(step record.RunningStep) bool {
	if step.At != (record.TaskPlace{}) {
		return step.At == a.place
	}
	return step.Place == a.place
}

// stepAgentsOfPlace is the agents of each step at the place of w's task: the step at w.Place
// (stepAgentsAt), and, where the task stands at a join (Walk.joinAt), each later step of it at its
// own place with its own role (record.PlaceRoleAt), in place order, since the steps of a join wait
// for their agents as one. A step whose agent reserves nothing (stepAgentsOf's false) is left out.
func stepAgentsOfPlace(w Walk) []placedAgents {
	var all []placedAgents
	if agents, ok := stepAgentsAt(w); ok {
		all = append(all, placedAgents{place: w.Place, agents: agents})
	}
	if places := w.joinAt(w.Place); len(places) > 1 {
		for _, at := range places[1:] {
			place := record.TaskPlace{Kind: record.PlaceStep, Position: at}
			if agents, ok := stepAgentsOf(w, place, record.PlaceRoleAt(w.Steps, place)); ok {
				all = append(all, placedAgents{place: place, agents: agents})
			}
		}
	}
	return all
}

// stepAgentsForStart leaves out joined steps whose reports are already held. They are not being
// started again, so their agents cannot hold a stale step's retry in another task.
func stepAgentsForStart(s TaskScope) []placedAgents {
	agents := stepAgentsOfPlace(s.walk)
	if !s.walk.joins() || s.plan == nil {
		return agents
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return agents
	}
	return slices.DeleteFunc(agents, func(agent placedAgents) bool {
		return slices.Contains(task.JoinReported, agent.place.Position)
	})
}

// placedNames is the name of the agent of each of agents (stepAgents.name), as an error names them.
func placedNames(agents []placedAgents) []claim.Agent {
	names := make([]claim.Agent, len(agents))
	for i, placed := range agents {
		names[i] = placed.agents.name()
	}
	return names
}

// holds says whether step reserves either the same claim or the same nonempty plan name.
func (a stepAgents) holds(step record.RunningStep) bool {
	return step.RunsAsAgent == a.claim || a.planned != "" && step.Agent == a.planned
}

// name is the agent a's log lines and errors name: the plan's where it names one, else the claim's.
func (a stepAgents) name() claim.Agent {
	if a.planned != "" {
		return a.planned
	}
	return a.claim
}

// agentBusyIn is the step of running, the issue's running steps, that holds agents busy for a step
// of task, and whether there is one: a step either of the agents works for another task
// (stepAgents.holds), whose own start issue's wait on its open children does not hold
// (record.StartHeldByChildren, on issue and plan). A step whose start that wait holds has no start
// under way, so it holds its agent for no other step. It is the one busy rule of a step's agent that
// the engine's start reads (agentBusyFor); the core's own agent model reads its RunningAgents.
func agentBusyIn(running []record.RunningStep, issue record.Issue, plan *record.StoredPlan, agents stepAgents, task string) (record.RunningStep, bool) {
	at := slices.IndexFunc(running, func(step record.RunningStep) bool {
		return agents.holds(step) && step.Task != task && !record.StartHeldByChildren(issue, plan, step.Task, step.Phase)
	})
	if at < 0 {
		return record.RunningStep{}, false
	}
	return running[at], true
}

// placeWords is place as a log line names it: `step <i>`, `retro` or `merge`.
func placeWords(place record.TaskPlace) string {
	if place.Kind == record.PlaceStep {
		return fmt.Sprintf("step %d", place.Position)
	}
	return place.Kind
}

// startStandingStep starts the step s's task stands in on s's walk (standingStep), under the agent
// that step names (startNamedStep), and nothing where it stands in no step: the start of a step no
// phase worker's start begins, accepting's (start) and a merge GitHub has already made
// (startMove).
func (e *Engine) startStandingStep(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull) error {
	step, ok := standingStep(s)
	if !ok {
		return nil
	}
	return e.startNamedStep(ctx, tx, s, step, pull)
}

// reviveArchitect queues the start of the architect of issue, a child, when the store records its
// claim failed and holds no start of it queued that the outbox will act on: a failed sub-architect
// starts again at its child's next phase start (dispatch://INFRA-3915 R2), and until then its
// child's notices go to the architect above it (record.OwningArchitect). The outbox's start
// retries a failed claim with fresh budgets (supervise.RequestRetry), in the session it recorded,
// or a new one once supervise's Machine.forgetSession has dropped it. This start asks for no new
// session itself. A tree root's architect is admission's, started with its tree,
// so a root revives nothing here.
//
// The claim's state is read in the transaction, and no row carries a mark that asks for the
// revive: an older daemon's strict decoder refuses an outbox row with a field it does not know
// (record.DecodeOutboxPayload), and a row it refuses fails every read of its role's runs
// (record.Store.RoleRuns), each admission pass of the issue among them. The child's architect
// starts without a phase, entry, slot mark or kept decisions, but with the request's task when
// its open next change carries a request for new work (requestedTask). A failed claim stays
// failed until started, and an already queued start with no phase or with the phase at which the
// task stands (architectStartQueued) prevents a second start. An issue whose key makes no claim
// token has no claim to revive (ownArchitectRun).
func (e *Engine) reviveArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child {
		return err
	}
	if run.Claim == nil || run.Claim.State != supervise.StateFailed {
		return nil
	}
	if architectStartQueued(run, at) {
		return nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a child's phase start starts its failed architect again", "issue", issue.Key, "tree", issue.Tree, "phase", at)
	return nil
}

// ownArchitectRun is the run of issue's own architect at issue's generation, its queued rows and
// its claim (record.Store.RoleRun), and false for an issue with no architect of its own to start:
// a tree root, whose architect is admission's, started with its tree, and an issue whose key makes
// no claim token. reviveArchitect reads it.
func (e *Engine) ownArchitectRun(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.RoleRun, bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return record.RoleRun{}, false, nil
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return record.RoleRun{}, false, err
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return record.RoleRun{}, false, nil
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
	return run, err == nil, err
}

// architectStartQueued is whether run, an issue's own architect's, holds a queued start the outbox
// will act on for the issue standing in current: one of no phase, as a phase start queues
// (childArchitectStart), or of current, as a re-admission brings a mid-phase child's architect
// back (admit's startMidPhaseMembers). The outbox finishes, without acting, a start of a phase the
// issue has left, so a start of another phase does not count. It is queuedStartActs with no stop
// weighed against it (a stop of 0, which every row's id is above): every such start counts,
// whatever stop is queued beside it.
func architectStartQueued(run record.RoleRun, current phase.Phase) bool {
	return queuedStartActs(run, 0, "") || queuedStartActs(run, 0, current)
}

// childArchitectStart is the start of issue's own architect, with no phase, entry, slot mark or
// kept decisions. A child's first phase start queues it (gateOpened), and so does its next phase
// start while the claim has failed (reviveArchitect). The restart of a failed owner at its
// acceptance queues it too, a root's architect among them (restartFailedOwner): that start is
// the claim's retry, and the root's catch-up at the ready tells it its acceptance. A root
// architect's start at its tree's admission carries the task its record derives and the entry it
// raises instead (StartArchitect), and the rule that closes the difference between an architect's
// owed and held work reaches a tree's root alone (ArchitectAtWork).
//
// Every such start names the re-admission that opened the issue's generation
// (record.Issue.Readmitted), the revive's and the owner restart's too. Only the first start of it
// that reaches the claim resets the hour of the claim's failed launches: the claim takes it there
// whatever its state, a running claim's included (supervise.Machine.TakeReadmission), so these
// later starts of the workflow's leave the failures counted since.
//
// Every start through this function, the restart at acceptance included, carries the request's
// instruction as its task (D17, requestedTask) while the issue's open next change carries a
// request for new work, read in the caller's transaction (changeCarriesRequest). That task names
// none of the change's reasons: the first start of the change's phase names each. Otherwise the
// start carries no task, and its catch-up at its launch's ready is its first instruction
// (claimReady).
func (e *Engine) childArchitectStart(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.SuperviseRequest, error) {
	requested, err := changeCarriesRequest(ctx, tx, e.store, issue)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.GenerationOf("start", claim.RoleArchitect),
		Readmission: issue.Readmitted()}
	if requested {
		start.Task = requestedTask(issue)
	}
	return start, nil
}

// restart starts the phase worker of a phase entry the issue never left: the architect's or the
// operator's retry of a held phase, which puts the issue back in the phase its worker's claim
// failed in, with a task of its own that names the retry's reason. It hands the role the entry
// that run already names, raising none, because the entry is the one the worker is still on: a
// claim whose task went unconfirmed keeps it (the outbox delivers no second copy of a task its
// claim still works), and a completion of it would otherwise be refused for an entry nothing
// ever delivered, for good.
// Carrying the run's own number rather than nothing keeps the fence live for a worker the retry
// does start afresh: its start names that entry, so a later entry of the same phase still refuses
// this one's completion. A retry told not to resume the claim's recorded session passes that on,
// freshSession, and only the operator's `legion claims retry --fresh-session` does
// (record.SuperviseRequest's FreshSession).
//
// The start is marked a resend (record.SuperviseRequest.ResendEntry), because it hands the role
// the work of the entry its run already names: a claim that confirmed that entry's last task and
// whose turn then ended holds that entry as its given one and no pending delivery, so the entry
// test alone would decline the retry's task and relaunch the worker with no prompt
// (supervise.Machine.queue). Its task is told as start's is, from the standing it reads only for
// a worker it starts.
//
// The retry's task is written on the run of that entry first, as the task the role was given for
// that entry, as it was composed (record.RunEntry.Given, record.Store.GiveRunTask), beside the
// text the entry was raised with, which it leaves as the transition wrote it, or empty where a
// generation's clear emptied it (record.RunEntry.Task): that text is what a claim behind the
// entry is sent again (sendOwedEntry), and the reviewer's round reads it (namingTheReviewRound,
// reviewedCommitStays). The given task keeps the retry's task on the record once the outbox row
// and the claim's pending delivery that carried it are gone, so the admission pass's stop of a
// parent whose start has not reached its worker, or whose worker is in the middle of its phase,
// holds it, after the turn that took it has ended too (entryWork, StopForChildren). The start
// sends it decorated: with the base-merge sentence where the issue is a parent in testing
// (withBaseMergeRun) and, for the reviewer, the round's sentences the queue adds (queuedRow). So a
// held start keeps neither, and the return decorates it once. The entry is the one the run of the
// role's step where the task stands raised (entryRunIn); a role whose runs raised none there hands
// no entry, and no run keeps the retry's task.
//
// restart sends the held task's work again, using the pull request already read for its retry.
func (e *Engine) restart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, pull taskPull, told func(Standing) string, freshSession bool) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if pull, err = e.readTaskPull(ctx, tx, s, pull); err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, rows, pull)
	if err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	work := told(at)
	if entry.Entry.Entry != 0 {
		if err := e.store.GiveRunTask(ctx, tx, entry.Ref, work, pull.snapshot()); err != nil {
			return err
		}
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, s.workPhase(), work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, role, sent, entry.Entry.Entry, startMarks{resend: true, freshSession: freshSession})
}

// SendOwedEntry sends role the work of the entry its run stands on, at that entry, for a claim
// that is behind it. run is that run, read by the caller: the admission pass weighs the claim
// against the entry of the open run of the role's step and hands it here, so the run the rule was
// weighed against is the run whose work is sent (admit's owedEntryRoles).
//
// The run's entry task is that work (record.RunEntry.Task): the text the transition composed and
// wrote on the run in the same transaction as the number it raised (enter), so it is sent as it
// stands, but for its working copy line, which every send of a worker's task writes again for the
// repository the process it goes to works (WorkingCopyAtSend).
//
// A run carrying no task is sent the phase's resume task instead (ResumeTask), which says to carry
// the work on rather than beginning it. Two runs are in that state: one the upgrade to the entry
// left with no task, since the release before it recorded none, and one a re-admission reset
// (Engine.ClearGeneration). The reviewer's resume task names its round from the reviewer's row
// where the task stands and the run's entry (namingTheReviewRound).
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry.
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run) error {
	if err := e.sendOwedEntry(ctx, tx, s, role, run, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, role, run.Claim, nil)
}

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's resume by rule and of
// the cutover's repair of a merger the `awaiting_merge` cutover left released (resume.go's
// startSuspendedOwner) and the silence repair (silence.go's repairSilence) share, with the marks
// of the door the start comes through (startMarks). A mark names that door and not the task's
// text, so what a claim behind its entry is sent is composed in one place however the start is
// made, and the boot's resume of a claim the daemon suspended goes on telling the outbox whose
// launch budget is at risk. run is the run whose entry the claim is behind. rows is the issue's
// phases rows where the caller read them in this fact (the ready's), nil for none, which the resume
// task of a run that stores no task is composed from (resumeTaskFrom), so the ready reads the rows
// once.
//
// Every start it writes is a re-assertion (startMarks.reasserts), whichever door it came
// through: the admission pass's sweep of the claims behind their entry, on every pass and on the
// sweep of its own each minute, its repair of a slot whose worker has no task, readyWorkerTask,
// the boot's resume by rule, the cutover's repair and the silence repair. Each of them sends work the record already
// owes the role — the entry and its task were written by the fact that raised the number, and
// that fact marked the issue moved where it wrote them (enter's two callers, start and
// StartPromotedWorker, both come through started as news of the issue) — so the movement is the
// fact that created the entry and not each delivery of it. R3 counts the daemon's own
// re-assertions as no movement (dispatch://INFRA-2560), and these must be among them: the minute
// sweep alone would otherwise reset a stuck tree's quiet time sixty times an hour, and the
// measure would never reach the bound on the stop it most needs to see. It is set here, once,
// rather than by each door, so no door can send an owed entry as news.
//
// Where the start begins its worker's working copy is started's one rule, which no door names:
// the branch of a next change until the start there has run in the generation.
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run,
	rows []record.PhaseRow, marks startMarks) error {
	marks.roundNamed = run.Entry.Task != ""
	marks.reasserts = true
	work := run.Entry.Task
	if work == "" {
		var err error
		// The resume task is composed for the role's own step, a later step of a join among them
		// (TaskScope.of).
		if work, err = e.resumeTaskFrom(ctx, tx, s.of(role), rows); err != nil {
			return err
		}
		// The resume task of the reviewer, and of a review step of a role of the deployment or of
		// the plan, names its round at the phase the task stands at, reviewing where the reviewer's
		// step runs at a join (TaskScope.reviewOpen).
		if NamesTheRound(role) {
			at := s.at()
			if s.reviewOpen() {
				at = phase.Reviewing
			}
			if rows == nil {
				if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
					return err
				}
			}
			row := phaseRowIn(rows, s.issue, s.walk, role)
			if !e.keepsOneCommit(s.walk, role) {
				row, err = reviewHistoryRow(ctx, tx, e.store, s.issue, s.walk.Task, row, []record.Run{run})
				if err != nil {
					return err
				}
			}
			row = reviewRunRow(row, run)
			other, err := otherReviewForRound(ctx, tx, e.store, s.issue, at, s.plan, rows, row)
			if err != nil {
				return err
			}
			work, marks.roundNamed = namingReviewRun(work, role, at, s.plan, row, run, other), true
		}
	}
	return e.started(ctx, tx, s, role, work, run.Entry.Entry, marks)
}

// entryWork is the task the worker of run's entry was given for it, as it was composed, before the
// daemon decorated its send: the given task where it was given for that entry in the issue's
// generation (record.Run.GivenFor; record.RunEntry.Given, which the raise of the entry and each
// retry of it write, enter and restart), whatever the run's entry task holds, so a retry after a
// generation's clear emptied that task is held too. It is what the admission pass holds for a
// start that has not reached its worker and for a phase it stops in the middle (StopForChildren),
// read from the run alone, so it holds the same task whether or not the turn that took it has
// ended, and the return decorates it once.
//
// The reviewer and a deployment role's review step can carry the old round's suffix in their
// stored entry text. Without a saved composed task, they need a fresh undecorated resume task so
// the return adds the new suffix once, after the children that merged. Other steps keep their
// entry's reason, which a generic resume task would lose.
func (e *Engine) entryWork(ctx context.Context, tx pgx.Tx, s TaskScope, run record.Run) (string, record.PullRequestSnapshot, error) {
	if given, ok := run.GivenFor(s.issue.Generation); ok {
		return given, run.Entry.GivenPull, nil
	}
	if run.Entry.Task != "" && run.Role != claim.RoleReviewer &&
		!(claim.IsDeploymentRole(run.Role) && plan.Type(run.Kept.Type) == plan.TypeReview) {
		return run.Entry.Task, record.PullRequestSnapshot{}, nil
	}
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return "", record.PullRequestSnapshot{}, err
	}
	work, err := e.resumeTaskOn(ctx, tx, s, nil, pull)
	return work, pull.snapshot(), err
}

// StartPromotedWorker starts the phase worker of a mid-phase member a re-admitted tree's first run
// brings back — its promotion, or the admission pass that finds the tree running when its design
// gate opened first (admit's startMidPhaseMembers, returnMembersOfRunningTrees) — on the resume
// task of the phase it stands in (resumeTaskOn), on s, the scope of the task of the role's step
// (OpenStepWorkers' Scope), and the entry it raises, which the start ends, for the tester of a parent, with
// the sentence that asks it to test the head merged with its base's tip (enter). Both are the
// promotion's start here: the pass's return is the one the promotion would have made. Its start
// names the plan task of the step (startRequest), as every start of a run with plan rows does.
//
// It raises the entry, where the promotion's other role starts raise none: the promotion is
// handing that role its work again, and the re-admission cleared the task its entry named with
// the rest of the generation (Engine.ClearTreeGeneration), so the entry the record now
// holds names work nothing would send. The start is marked a resume task, so the outbox still
// hands no second prompt to a claim that holds its phase's task
// (record.SuperviseRequest.ResumeTask), and it sends the task enter stored, which holds the
// round's sentences already (startMarks.roundNamed). The entry it raises is of no move back: the
// promotion hands the role the phase it already stands in, and moves the issue nowhere. It names
// readmission, the re-admission of the tree that brings the member back (startMarks.readmission):
// a person's or the controller's todo, which starts the hour of the worker's failed launches over
// once; nil for a caller that brings back no re-admission's member.
//
// R9 holds this start as it holds other starts of planning through accepting. It returns held
// when the issue moved to awaiting_children without launching a worker or raising an entry.
// carriedSlot is k12's exemption whole (HoldPromotedStart): a root that came to the promotion in
// implementing, holding a slot and the hand-over mark record.QueuedRoot reads.
func (e *Engine) StartPromotedWorker(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, carriedSlot bool,
	readmission *record.Readmission) (held bool, err error) {
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return false, err
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil, pull)
	if err != nil {
		return false, err
	}
	if held, err := e.HoldPromotedStart(ctx, tx, s, role, task, pull.snapshot(), carriedSlot, readmission); err != nil || held {
		return held, err
	}
	waits, err := e.agentBusyFor(ctx, tx, &s, role, false)
	if err != nil {
		return false, err
	}
	if waits {
		return false, e.awaitAgent(ctx, tx, s, record.WaitedStart{StartTask: task, StartPull: pull.snapshot(), Readmission: readmission})
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, task, "", false, nil, pull)
	if err != nil {
		return false, err
	}
	return false, e.started(ctx, tx, s, role, sent, entry, startMarks{resumeTask: true, roundNamed: true, readmission: readmission})
}

// startMarks are the marks a start's request carries beside its entry, which tell the outbox and
// the claim's machine how to read that entry and that task, and how to start the claim
// (record.SuperviseRequest), and the one mark the record reads instead, whether the start is news
// of its issue. The zero value marks none of them, which is a start of the work of an entry the
// claim is behind, resuming the session the claim records, and news of the issue.
type startMarks struct {
	// resend marks work of the entry the run already names: a held phase's retry or
	// a level-entry resume. The latter uses that entry to fence its start row and queues its
	// delivery at entry zero. An owed-entry send needs no mark: its claim is behind the entry.
	resend bool
	// resumeTask says the task is the phase's resume task (ResumeTask), so a claim that
	// already holds a task of this generation and phase is given it once it is ready and the
	// start delivers none (record.SuperviseRequest.ResumeTask). The promotion's start of a
	// mid-phase worker sets it (StartPromotedWorker), and so do the boot's resume, the cutover's
	// repair and the silence repair of a claim level with the entry its run names
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence).
	resumeTask bool
	// roundNamed says the task ends with the daemon's sentences of the round already
	// (record.SuperviseRequest.RoundNamed), so the queue adds none (queuedRow). The three starts
	// that send the stored task of the entry they carry (record.RunEntry.Task), as enter
	// stored it with the sentences, word for word as the record holds it, set it: a transition's
	// start and the promotion's start of a mid-phase worker, each sending what enter answers
	// (start, StartPromotedWorker), and the send of an owed entry whose run stores a task
	// (sendOwedEntry). An owed run with no stored task composes its own round from its entry and
	// step row. NamesTheRound limits the mark to roles whose tasks can carry these sentences.
	roundNamed bool
	// ruleResume says the start is the boot's start of a claim the daemon itself suspended, so the
	// outbox finishes the row rather than retrying the claim it resumed when that claim spends its
	// launch budget (record.SuperviseRequest.RuleResume). The boot sets it on the two starts it
	// makes of such a claim, and no other start carries it: its resume by rule (booted) and the
	// cutover's one-time repair of a merger the idle release suspended (cutoverMergerRepair), whose
	// starts one builder makes (startSuspendedOwner). The mark names the door the start comes
	// through — the boot's resume of a claim the daemon suspended, where the outbox finishes the
	// row rather than retrying a claim that is spending its launch budget — and not the task's
	// text. So each of the two carries it on the work of the entry its role's run names as
	// well as on the phase's resume task (sendOwedEntry), and changing what the task says does not
	// change whose budget is at risk.
	ruleResume bool
	// freshSession says the start must not resume the session the claim records but begin one of
	// its own (record.SuperviseRequest.FreshSession). Only the operator's `legion claims retry
	// --fresh-session` asks for it, which reaches the retry of a held phase alone (restart).
	freshSession bool
	// readmission names the person's re-admission that produced the start
	// (record.SuperviseRequest.Readmission), which starts the hour of its claim's failed launches
	// over once for each claim: the promotion's start of a mid-phase
	// worker names the tree's (StartPromotedWorker), and a step's start names what start reads for
	// it, the re-admission its wait kept or the first step's of a generation a re-admission opened
	// (start). Every start of a held root that a person's todo on it writes names that todo,
	// whatever door it comes through (started, withReadmission). No other phase worker's start
	// names one.
	readmission *record.Readmission
	// reasserts says the start sends work the record already owes the role rather than carrying
	// a fact new to the record, so it marks no movement of the issue (reassertion, startOrOwe). It
	// rides on no request: started reads it to tell startOrOwe which movement the start is, and
	// the outbox never sees it. sendOwedEntry sets it on every start it writes, which is where
	// the rule for the sends of an owed entry stands, and the three doors that send a claim level
	// with its entry the phase's resume task set it too, the boot's resume by rule, the cutover's
	// repair of a merger the `awaiting_merge` cutover left stopped and the silence repair
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence), since
	// that resume is the same work sent again. The other three starts are news of the issue and
	// leave it unset: a transition's start and the promotion's start of a mid-phase worker, each
	// raising the entry it hands (enter), and the held phase's retry, which an architect's or an
	// operator's own request brings (restart).
	reasserts bool
	// afterSignOff belongs only to the first merge start caused by that sign-off.
	afterSignOff bool
	// owedEffect is the workflow core's id of the owe_task effect the start carries out
	// (record.SuperviseRequest.OwedEffect), which the outbox names when it tells the core the task
	// reached its claim; 0 for every start the core did not owe.
	owedEffect int64
	// obligation is the original episode of an owed start, not a resend's newer effect.
	obligation           *record.ObligationRef
	obligationGeneration uint64
}

// started enqueues the start each of its six callers makes, each of which has held role to one
// that works a phase and composed the task itself. A level resume carries the run's existing entry
// as its start row's fence; its delivery carries entry zero. Each caller names its own marks. This is
// the one place a start of a phase worker is built, so a reader
// asking what such a row carries reads this request and no other, and a field added here
// reaches every one of those starts. The agent of the step the start is a run of
// (record.SuperviseRequest.Agent, plan.AgentID) comes from role's own step on s's task.
// startRequest uses s.of(role) and stepAgent, including a later joined step.
// The same rule applies to every phase-worker start. Its agent is
// "" only where stepAgent names none: an issue whose key records no steps, a walk with
// no plan rows, the merge, and a step of the key owner. The claim a named start reaches records
// that agent as its session's, resuming its session where it holds that agent already and beginning
// a session of its own where its session is another agent's (supervise.Claim.SessionAgent). It
// goes through startOrOwe, so the worker comes back on
// the one row that carries its new task, and that row waits for the issue's admission slot where
// the phase it starts holds one: a transition's start into a phase that keeps a slot puts a
// worker to work on the change, which is exactly what the cap counts. The issue carries the
// phase the transition wrote on it, so the rule reads the phase the start is for. Whether the
// start is news of its issue is marks.reasserts, handed on as the movement startOrOwe marks or
// leaves unmarked. The start names the claim of the worker on role's step of s's task, the claim
// of that task's open run the role works (taskWorkerNamed, taskWorker: the run its entry opened on
// the claim the start's rule chose, record.StepRunClaim), which the executor reaches where it is
// not the role's own token.
//
// It is also the one rule of where a start of a phase worker begins its working copy
// (record.SuperviseRequest.StartAt, startAtOf), read here so every start names it alike whichever
// door it came through. A start of an issue on a next change, on the issue's own working copy,
// names the issue's branch, which the merge the change starts from moved (nextChangeStartAt),
// until the issue's mark says the start at that branch has run in the issue's generation
// (record.Issue.BranchStartedGeneration), and names none from then on; a change whose run before
// merged nothing in the issue's own repository names none at all.
// The mark is the one fact read, not the door, the claim or the other phases rows: the supervisor
// writes it once the shim has started the working copy at the branch and before the task reaches
// the agent (record.Store.MarkBranchStarted), so a start written before it — the change's first
// start, a retry or an owed send of an entry whose start never ran, the return out of
// awaiting_children of a parent whose start the pass ended or retired — names the branch, and a
// start written after it — a later entry of any role, on a working copy that holds the change's
// work — names none. A copy of the issue read before the mark names the branch once more, which
// costs nothing: the supervisor reads the mark before it asks the shim and skips a start that
// has run, and the shim changes nothing where the working copy already stands at the branch's
// commit (workspace.StartAtBranch).
// A task with a branch of its own starts from its needs' work instead, through the join of those
// branches.
//
// One of the six is called from outside the engine's own transitions: sendOwedEntry, which
// admission calls through SendOwedEntry for the claims it sweeps and for the slot it repairs
// (admit's owedEntryRoles and resumeSlottedWorkers), which readyWorkerTask calls for a worker
// whose agent has just reported ready while its claim stands below the entry its run
// names (catch_up.go), which the boot's resume by rule and the cutover's repair call for a
// suspended claim standing below it (startSuspendedOwner, for booted's claims and for the
// released mergers of cutoverMergerRepair), and which the silence repair calls for a silent claim
// standing below it (repairSilence). A ready worker level with that row is given the phase's
// resume task instead, and that one start is enqueued directly rather than through startOrOwe, for
// the reason StartOrOwe's own comment gives, built by the same builder (startRequest).
func (e *Engine) started(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, entry int64, marks startMarks) error {
	move := newsOfTheIssue
	if marks.reasserts {
		move = reassertion
	}
	worker, err := e.taskWorkerNamed(ctx, tx, s, role)
	if err != nil {
		return err
	}
	if marks.readmission == nil {
		marks.readmission = readmissionIn(ctx, s.issue.Key)
	}
	start := startRequest(s, role, worker, task, entry, marks)
	start.StartAt = startAtOf(s)
	return startOrOwe(ctx, tx, e.store, e.cfg.SlotRule, s.issue, start, e.now(), move, s.plan)
}

// readmissionKey is the context key of the re-admission withReadmission names.
type readmissionKey struct{}

// withReadmission answers ctx naming r, a person's re-admission that opens no generation: a todo on
// a held root, which releases the hold in the root's own generation (releaseHeldRoot). Every start
// of r's issue written on the answered ctx names r (started): the held phase's retry (restart), the
// start of a review round the retry settles and the restart of a stopped task at its first step
// (startAtFirstStep), each a start of that one move, so each claim it reaches starts the hour of its
// failed launches over once for it. A start the move leaves to a later
// fact keeps r on the wait that holds it, which the start the wait later writes names: the held
// start of a wait on open children (childrenHold.Readmission, record.ChildrenWait.Readmission), the
// start of a step that waits for its agent (start, record.WaitedStart.Readmission) and the first
// step of a stopped task left waiting at no act (waitAtNoAct, startReady). The re-admission the
// record keeps for a generation one opened (record.Issue.Readmitted) is read where that generation's
// first phase starts instead, since those starts come in later facts.
func withReadmission(ctx context.Context, r record.Readmission) context.Context {
	return context.WithValue(ctx, readmissionKey{}, r)
}

// readmissionIn is the re-admission ctx names (withReadmission) where it is of issue, and nil
// otherwise.
func readmissionIn(ctx context.Context, issue string) *record.Readmission {
	if r, ok := ctx.Value(readmissionKey{}).(record.Readmission); ok && r.Issue == issue {
		return &r
	}
	return nil
}

// startAtOf is where a start of s's step begins its worker's working copy (started's rule): the
// issue's branch, which the merge it starts from moved (nextChangeStartAt), for a start of an issue
// on a next change whose start there has not run in its generation
// (record.Issue.BranchStartedGeneration), and none otherwise, a change whose run before merged
// nothing in the issue's own repository among them. The branch is legion/<KEY>, the issue's own,
// and the merge is the newest merge of the run the change left in that repository
// (record.Issue.NextChangeStart), never the merge snapshot, which can be a linked merge of another
// repository. So only a start on the issue's own working copy names it: a run with no plan rows,
// which every next change is until a plan of its generation is registered, and a task of a plan
// that holds the issue's branch (Walk.Branch). The start of a task on a branch of its own starts
// that branch from its needs' work (record.TaskBranch), in a working copy of its own, and names
// none, so the start at the branch, the mark it raises and the head it fills
// (record.Store.FillNextChangeStartHead) are the issue's working copy's alone.
func startAtOf(s TaskScope) *record.StartAt {
	issue := s.issue
	if issue.BranchStartedGeneration >= issue.Generation || s.walk.Branch != "" && s.walk.Branch != claim.IssueBranch(issue.Key) {
		return nil
	}
	return nextChangeStartAt(issue)
}

// startRequest is the start of role's worker on s's step, at entry, with task and the marks of its
// door: the one builder of a phase worker's start, which started writes for its doors and the
// ready of a claim level with its entry enqueues as it is (readyWorkerTask). It names the plan task
// whose step it starts (record.SuperviseRequest.PlanTask) for every start of a run with plan rows,
// and none for a run with none (the task pullRequestTask answers), which is what
// Store.EnqueueStart matches a pending start by, the phase of the place of that step
// (TaskScope.workPhase), or the join's lead phase for each joined step (TaskScope.join), which
// record.Store.StepStands uses to fence delivery. It names the generation the start serves
// (record.Issue.GenerationOf), worker's claim (record.SuperviseClaimNamed), and the agent of the
// role's own step (s.of(role), stepAgent), including a later joined step.
func startRequest(s TaskScope, role claim.Role, worker claim.Token, task string, entry int64, marks startMarks) record.SuperviseRequest {
	issue := s.issue
	view := s.of(role)
	queuedPhase := s.workPhase()
	if s.join != "" {
		queuedPhase = s.join
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: worker, Task: task, PlanTask: s.pullRequestTask(),
		Generation: issue.GenerationOf("start", role), Phase: queuedPhase, Entry: entry, ResendEntry: marks.resend,
		ResumeTask: marks.resumeTask, RoundNamed: marks.roundNamed && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, AfterSignOff: marks.afterSignOff && role == claim.RoleMerger, Agent: stepAgent(view),
		Readmission: marks.readmission, OwedEffect: marks.owedEffect, Obligation: marks.obligation, ObligationGeneration: marks.obligationGeneration}
}

// movement says whether a start of a phase worker is news of its issue, which startOrOwe marks
// (record.Store.MarkIssueMoved). It is a type of its own rather than a bare bool because it is
// handed beside the start's own moment and request, where a bare bool says nothing at the call
// site of what it decides.
type movement bool

const (
	// newsOfTheIssue is a start that carries a fact new to the record: a transition putting a
	// worker to work on the entry it raised, the promotion's start of a mid-phase member, which
	// raises one too, and a held phase's retry.
	newsOfTheIssue movement = true
	// reassertion is the daemon sending a phase worker again work the record already owes it:
	// every send of an owed entry (sendOwedEntry) and the phase's resume task sent to a claim
	// level with its entry by the boot's resume by rule, by the cutover's one-time repair
	// (cutoverMergerRepair) and by the silence repair. It is no movement of the issue (startOrOwe
	// says why).
	reassertion movement = false
)

// StartOrOwe writes the start of a phase worker as one outbox row in the caller's own
// transaction: the caller's own request, the task on it. The outbox's start case does the whole
// start on that row — it stops the role elsewhere, re-points a carried claim at this tree,
// provisions the workspace and creates the claim when there is none, records the start against
// the claim, spawns, resumes or retries it by state, and delivers the task — so a worker that
// comes back comes back with its work, rather than spending a turn asking what it is for.
//
// It is exported for the tests of other packages that queue a start the way the engine does
// (internal/admit's slot cases, internal/daemon's outbox cases), so that what those cases write
// is the row production writes. The one production caller is Engine.started, which is where the
// entry a start hands and each of its marks are set, so production code adds no caller here: a
// request composed at this call would carry no entry and no mark. Admission's start of a
// mid-phase worker goes through started too, by way of Engine.StartPromotedWorker (admit's
// startMidPhaseMembers).
//
// A start whose issue keeps one of the cap's slots in the phase it starts is marked for it,
// and the outbox holds such a row unclaimable while the issue holds no slot (store.go's
// outboxInOrder). A start in accepting, retro or merging requires a live binding for that mark.
// The cap counts the issues the daemon has started that keep a slot, each holding its row from
// its start while it stands where the rule keeps one, except while it waits on another issue
// (record.KeepsSlot, blockers.waitsOf), so a start claimable at once
// would put a worker to work on an issue holding no slot — where the cap is full that is what
// it would do — and a worker put to work on an issue the cap has not admitted is what a start
// of a phase worker may never be. A transition's start, admission's start of a mid-phase member,
// the boot's resume by rule, the silence repair and the cutover's one-time start of a merger the
// `awaiting_merge` cutover left released (cutoverMergerRepair) all come through here, and all five
// come through Engine.started, so each of them waits where the issue keeps a slot at the phase
// it starts. The mark is this function's and not the caller's: it is the slot rule's reading
// of the issue's record and the phase the start carries (record.SlotRule.KeepsSlotAt) — the
// daemon's own here, and the engine's own for every start Engine.started writes (Config.SlotRule)
// — never a decision of one request. StartOrOwe reads the issue in the caller's transaction;
// Engine.started already has the record, including any binding the transition just wrote.
// Every caller writes the phase on the record before it calls, so the payload's phase is the
// phase the issue stands in. The row carries its task while it waits, so the delivery is made as
// soon as the slot comes and the worker is up.
//
// A start the rule leaves unmarked stands in no waiting line — Store.OwedStarts lists a marked
// row alone, since that line is about slot-waiting — and it is coalesced like every other start
// of a phase worker. Store.EnqueueStart takes out the issue's pending start that names a phase,
// carries that phase's task and waits for what this start waits for, so a retro's or a merger's
// start is written in place of the start the issue already holds rather than beside it: two
// rows serving the phase the issue stands in, at its own generation and at one entry, would
// start its worker twice for one piece of work, and no fence of the outbox's ends the second.
// That pair is what the held phase's retry writes (restart, which sends the entry its row
// already names), while the first start is still queued. The one row is claimable the moment it
// commits, since no slot holds it back, and the outbox's own phase, generation and entry fences
// still end a stale one.
//
// A start that waits for a slot and one that waits for none take each other out nowhere, and
// need not: the phase, generation and entry fences end a stale row. If a binding ends without a
// phase change, ClearSlotBinding removes the mark from every queued start of the issue in
// accepting, retro and merging.
// What keeping the two waits apart keeps is the waiting line, whose place belongs to the row
// that waits and is not an unmarked row's to hand over, and the lane's own order behind a row
// that waits, a close's suspend among it (admit's promotion of a re-admitted tree queues its start
// behind that suspend, so the
// worker comes back after the stop rather than before it).
//
// A start with no task or no phase is refused here, before the mark. The two guards that would
// otherwise catch it both read the mark or the phase: record.validateOutboxPayload asks a task
// and a phase of a marked row alone, and the outbox's phase fence holds a row that names a phase
// alone (daemon's outbox, "serves a phase the issue has left"). While every start was marked,
// validation refused such a row; an unmarked one would now reach a worker with no work and no
// phase to fence it on. Every start the daemon writes here is built by Engine.started, which
// writes the phase the issue stands in and a task its caller composed, so the refusal rejects no
// start the daemon writes today. The task and the phase are also what tells a phase worker's
// start from the issue's other supervise starts, which is how Store.EnqueueStart finds the one
// row an issue holds for a wait (record's pendingPhaseStart), so a start written without them
// would stand beside that row rather than in its place.
//
// The row is written through Store.EnqueueStart, the one statement that takes out the start the
// issue already owes the same task and writes this one in its place: a start of a run with plan
// rows names the plan task whose step it starts (startRequest), and one of a run with none names
// none, so the row is matched by its plan task and not by its claim, and by its role only at a
// join. The starts of two tasks' steps stand side by side, whatever agents work them, and so do a
// tester's and a reviewer's start of one plan task at one phase, the starts of tester+reviewer,
// the one join this release runs: Store.EnqueueStart leaves a pending start of the same plan task
// and the same phase alone only where the two starts' roles differ and both are roles that run
// together (plan.RolesThatRunTogether). Every other start of a task's later step takes the place
// of its earlier step's, of another role and agent as well. The row's creation time is the issue's
// place in the waiting line: an issue that already owes a start of that task and has not had its
// slot keeps that place — what is written is a row of its own carrying that creation time — and
// carries the later transition's task instead, so two transitions of one task before the slot
// start its worker once. The superseded step never starts, which is right — the task has
// left it, so its role never had work to do, while the role the later transition names has it. A
// row that names no plan task, of a run with no plan rows or one the release before wrote, is
// taken out by any start. Where there is no such row — the first start, or one the lane has
// already leased because the slot came — the same statement writes the caller's own row, which
// is what the daemon has always done for back-to-back transitions.
//
// No other start of the daemon's comes through here, and none may: the tree architect's start
// (admit's promotion, awaiting_reconcile.go), which waits for no slot of its own, since the row
// the cap counts is its root's, the production check's look (check.go), the pod wake (wake.go),
// the resume of a cancelled idle release (the daemon's outbox), the roles admission brings back
// beside a member's phase worker (admit's startMidPhaseMembers) and the phase's resume task a
// ready worker level with the entry its run names is given (catch_up.go's
// readyWorkerTask) are enqueued directly and stay claimable at once. None of the first five puts
// a worker to work on a phase, so none of them is the cap's to hold, and a slot they waited for
// might never be offered. The last is sent to a worker already at work on the phase it is in —
// its agent has just reported ready — so in a phase that keeps a slot the issue holds the row the
// cap counts already or gave it back to wait on another issue, a wait that stops none of its
// work, and where the rule keeps no slot the issue needs none (record.KeepsSlot), so this one has
// nothing to wait for in any case. The work of an entry that same ready worker stands below is
// sent through SendOwedEntry, and that start comes through here with the rest.
func StartOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time) error {
	recorded, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	if recorded == nil {
		return fmt.Errorf("start a phase worker on %s: issue is not recorded", issue)
	}
	return startOrOwe(ctx, tx, store, record.MainRule, *recorded, payload, at, newsOfTheIssue, nil)
}

// endSlotBinding clears the stored approval and the copy a later start in this fact would read.
func (e *Engine) endSlotBinding(ctx context.Context, tx pgx.Tx, issue *record.Issue) error {
	if issue.SlotBinding == nil {
		return nil
	}
	if err := e.store.ClearSlotBinding(ctx, tx, issue.Key); err != nil {
		return err
	}
	issue.SlotBinding = nil
	return nil
}

// startOrOwe is StartOrOwe under rule, told whether the start is news of its issue (movement).
// The starts that are not are written through here all the same, so they take the slot mark, the
// one statement that writes a start and the refusal of a start with no task or no phase from the
// one implementation rather than from a second start path that would have to keep in step with
// this one. rule is the slot rule whose reading of the issue and phase marks the start
// (record.SlotRule.KeepsSlotAt): the engine's own for every start it writes (Engine.started,
// Config.SlotRule), so an engine under a rule that keeps a slot in another phase writes the start
// of that phase waiting for one, and the daemon's own for the exported StartOrOwe its tests call.
func startOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, rule record.SlotRule, issue record.Issue, payload record.SuperviseRequest,
	at time.Time, move movement, stored *record.StoredPlan,
) error {
	if payload.Task == "" || payload.Phase == "" {
		return fmt.Errorf("the start of a phase worker on %s requires a task and a phase", issue.Key)
	}
	payload.NeedsSlot = rule.KeepsSlotAt(issue, payload.Phase)
	row, err := startRowOnPlan(ctx, tx, store, issue.Key, payload, at, stored)
	if err != nil {
		return err
	}
	// Putting a worker to work is a movement of the issue (the rule in workflow's dispatchIssue),
	// and it is marked here rather than at each caller because this is where every start of a
	// phase worker is written: every one of them is built by Engine.started, which a transition's
	// start, the held phase's retry, admission's start of a mid-phase member, the sends of an
	// owed entry and the three resumes of a claim level with its entry (the boot's, the cutover
	// repair's and the silence repair's) all go through. The moment
	// is the one the caller was handed, the fact's own, not a clock read again here.
	//
	// It is marked whether or not the row written takes out one the issue already owes: an issue
	// that has waited for its slot since its first start and takes a later transition's task has
	// moved, and the row it keeps is only its place in the waiting line.
	//
	// A reassertion is not marked. It is the daemon sending a phase worker work the record
	// already owes it: every send of an owed entry (sendOwedEntry, whose callers are admission's
	// sweep on every pass and each minute, its slot repair, readyWorkerTask, the boot's resume by
	// rule, the cutover's one-time repair (cutoverMergerRepair) and the silence repair), and the
	// phase's resume task the boot's resume, the cutover's repair and the silence repair send a
	// claim level with its entry. A movement is a fact new to the record, and the
	// daemon's own re-assertions are none (dispatch://INFRA-2560, R3): nothing outside the daemon
	// happened, and the work is not new to the record. The fact that made it so is the one that
	// raised the entry, and that fact marked the issue where it raised it: a transition's phase
	// write (Engine.transition) and its start, which comes through here as news, and a
	// promotion's (admit's promoteHolds and readmit) with its start of a mid-phase member. It is
	// the case of the pod wake (wake.go's wakeRow), whose start brings a woken role back to work
	// it already holds and is enqueued directly, so it marks nothing either. The reason is what
	// the mark is for: the quiet time measures a tree that has stopped, and these sends are the
	// daemon reacting to that stop or closing a difference it already knew of, so marking them
	// would make the measure read its own repair as recovery — a stopped tree's clock set back by
	// the minute sweep sixty times an hour, and the stalled-tree notice put off for as long as
	// the daemon kept sending. When a send works, the worker's own claim steps move the tree
	// through the quiet measure (record.QuietTrees), which is where a recovery is read.
	if move == newsOfTheIssue {
		if err := store.MarkIssueMoved(ctx, tx, issue.Key, at); err != nil {
			return err
		}
	}
	if err := endWaitForStart(ctx, tx, store, issue, payload, at); err != nil {
		return err
	}
	return store.EnqueueStart(ctx, tx, row)
}

// enter raises the phase entry this start hands role on issue, writes the task of that entry and
// the moment it raised it, and answers the number for the start's payload and the task the start
// sends. All of it is the transition's own transaction, so the row names the new entry before the
// outbox can run that start, which is what makes the comparison safe: while a role's turn
// outlives its phase its claim still serves the earlier entry (the machine refuses a second
// delivery while one is pending), and the row already names this one.
//
// Three starts raise one, each handing its role work it was not already on: a transition's start
// of the phase the issue has moved into (start), the promotion's start of a mid-phase worker a
// re-admitted tree brings back (StartPromotedWorker), and a root architect's start of work it was
// not on (EnterArchitect: StartArchitect and ResumeAwaitedRoot). Every other start carries the
// entry already recorded for its role — on its run for a phase worker, on its phases row for a
// root architect — the send of an owed entry (SendOwedEntry), the sweep's start of a root architect
// behind its entry (SendArchitectStart), the held phase's retry (restart) — or is a start of no
// entry (record.SuperviseRequest.Entry). None raises an entry, so an in-flight completion is never
// refused for an entry the worker was never given.
//
// The number counts the entries this role has been handed on this issue, which is why it is raised
// here: this is the one place a role is handed work it was not on. It needs to be unique among
// those entries and no more, since it is only ever compared with a value the daemon itself wrote,
// never read from a request — a completion carries no identity at all
// (api.HandoffCompleteRequest). Nothing else at hand counts them: the issue's generation is one
// run's whole life, and the round counts only returns to implementing.
//
// It writes two texts of the task. The first, for a phase worker, is work, the task as it was
// composed, which the run it starts keeps as the task the role was given for this entry
// (record.RunEntry.Given), in place of the task given for the entry before, a retry's among them
// (restart): the admission pass holds it for a parent it stops on this entry (entryWork), and the
// return decorates what it holds once. The architect's row is written none: that hold never reads
// it, since the stop holds accepting, the architect's phase, with a task of its own
// (StopForChildren). The second is the text the worker is sent, word for word, so the
// record holds exactly what the worker is told and a claim left behind the entry can be sent that
// work again from the record alone (SendOwedEntry): work with the daemon's decorations of a send.
// A phase worker's task ends with the base-merge sentence where issue is a parent in testing
// (withBaseMergeRun), and the reviewer's, entering a review round, then with the sentences of its
// round, the commit its row holds and then the entry just raised, as the queue writes them into
// every other task of the reviewer (namingTheReviewRound, queuedRow). A root architect's task
// takes no sentence of the tester's in whatever phase its root stands (EnterArchitect). That is
// why enter answers the text and its two phase-worker callers send what it answers, marked as
// holding the sentences (startMarks.roundNamed) so the queue writes them no second time, never
// their own task: the number is known only once it is raised, here.
//
// movedBack is written with them: whether the move that raised this entry went back to an earlier
// phase, which the caller reads of the move it made — a transition's move (phase.MovesBack), the
// return out of awaiting_children (ReturnFromChildren), which asks for the phase's work to be done
// again now that the children's work is in, so a completion from before the wait is refused at
// the same head, and the restart of a stopped task at its first step (startAtFirstStep). The
// workflow core reads it when it takes a completion: it takes a completion of an earlier entry at
// the head the record holds and refuses it whatever head it names when the entry standing now
// was raised by a move back, since such an entry asks for the phase's work to be done again
// (record.RunEntry.MovedBack). It is written here rather than counted anywhere: Pass rises on
// every move back and a phase is never re-entered without one, so no count tells it.
//
// from is written with them too: the phase the move that raises this entry left, "" where no
// move raises it (StartPromotedWorker, EnterArchitect), which is no move back, and held for the
// release of a hold that raises one (startAtFirstStep, StartHeldRetro). The admission pass reads it
// to leave a parent whose entry a role's move back raised out of retro or merging where it stands
// (record.RunEntry.From, StopForChildren).
//
// awaiting is the wait a person answered, where the resume of that answer raises a root
// architect's entry, and nil for every other raise (record.PhaseRow.EntryAwaiting): it is what
// the sweep's send of such an entry again renders the resume from at its send. Every raise of the
// architect's entry writes it, so a raise that names no wait clears the one an earlier entry's
// resume left.
//
// It also writes the record of what the step's agent knows of the approved design, by the fresh
// agent's rule (baselineTold, record.Store.BaselineAgentTold): each agent of the issue owns its own
// record (record.DesignTold.Agent). An agent with a record of the session its claim runs keeps it,
// so an agent that comes back to its task is owed what it never took (record.OwedNews). An agent
// with none, with one of another session, or whose claim records its session as another agent's
// than the step's, which the step's start leaves behind (baselineTold), is fresh: its record is
// written from what the agent of its task's step that ran last before it took, so a fresh agent
// inherits what the agent before it took and is owed what was approved since; where the task ran
// no step of another agent, from the issue's own record; and where there is none either — the
// first working phase of the issue's generation, since the records go with the generation
// (record.Store.ClearGeneration) — at the versions its tree's gate stands approved at now. Its
// work starts from those versions, so nothing of them is news to it, and a member released after
// an approval is owed nothing of it.
//
// A root architect's entry (EnterArchitect) takes no such baseline. It is no working phase of its
// root: the root's holder is the worker of its first phase past admitted, which the news holds to
// that phase's role (record.OwedNews owes a member at admitted nothing), and the architect's own
// row of the design is taken at the tree's first opening (workflow's putGateTold). The
// architect's entry comes at the root's admission, before any version is approved, so a holder
// row written there would hold no version, and the root's first phase worker, whose start would
// then leave that row as it stands, would be owed as news every version approved before its work
// began.
//
// A phase worker's entry is its run's: the raise starts a run of the step s's task stands at
// (startStep), which keeps the entry facts (record.RunEntry: the number, the text sent, the task
// composed, the phase moved from and whether the move went back), and every reader of the entry
// reads that run. The number is one above the highest entry the role holds: the highest its runs
// raised (record.RoleEntryRun, whatever their step, mark and generation, since the entry is never
// reset), and where they raised none above it,
// the highest its phases rows hold, which a release before this one raised there
// (record.PhaseRowsEntry). So the numbering stays one count for each issue and role, which deployed
// clients compare (a claim's given and served entries, a submitted review's record, a start's payload). A
// raise whose task stands at no step a start runs — its task held, its step waiting for its agent,
// a phase no step runs, a record key that is no issue key — would leave the entry on no run, so it
// is refused, naming why, and writes nothing.
//
// The raise also stands the role's row on the step the entry is a run of (record.PhaseRow.StepTask,
// StepPlace): role's row where s's task stands, by the one rule every read and write of a role's
// row on a walk takes (roleRowIn, record.RoleRowAt), the role's step there from 1, or 0 for the
// retro on the implementer's row and the merge on the merger's, so the row's handoff and decision
// are the facts of that step's runs. The run of each step a role runs keeps a row of its own
// (stepRunRow): a step that ran before keeps the row its earlier runs wrote, and a step's first run
// writes a row of its own from the role's row now on its task (record.TaskRowNow, the row of the step of its
// run of the highest entry), so the report of every other step of the role, the implementer's step
// beside its retro among them, stands for the task text that names it (reportsBefore). The row
// keeps no entry: the store writes a worker's row none (record.Store.PutPhase).
//
// The architect's entry is no step of the issue's task, and stays on its own phases row
// (record.ArchitectRow): its raise writes the number one above the row's, its task, the wait and
// the moment there. s is the scope of the step's task as the caller read it, after any move of its
// task (moveTask), which only a phase worker's raise reads; EnterArchitect gives the root's no-plan
// scope, whose walk its raise does not read. pull is the pull request of s's task as the caller
// read it (taskPull), which supplies both the run's pull request and its start commit (startStep).
// A raise whose caller made no decision leaves that choice to startStep; the architect's raise
// reads none.
func (e *Engine) enter(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting, pull taskPull,
) (int64, string, error) {
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return 0, "", err
	}
	if role == claim.RoleArchitect {
		row := record.ArchitectRow(rows)
		row.Issue, row.Role = issue.Key, role
		row.Entry++
		row.EntryTask, row.EntryAwaiting, row.EntryRaisedAt = work, awaiting, e.now()
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return 0, "", err
		}
		return row.Entry, row.EntryTask, nil
	}
	step, ok := standingStep(*s)
	if !ok {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at no step a start runs (the task is held, its step waits for its agent, or no step runs where it stands), so no run would keep the entry",
			role, issue.Key, s.walk.Task)
	}
	// The run keeps the entry, so the step the start opens must be the role's: a role whose step is
	// not where the task stands (another role's step, or none the task gives it) raises nothing,
	// where the start would put its number on a run another role works.
	if place, placed := s.walk.runPlace(role); placed && place != step.place || s.walk.Stored && !placed {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at %s %d, a step the %s does not work, so no run of the %s's would keep the entry",
			role, issue.Key, s.walk.Task, step.place.Kind, step.place.Place, role, role)
	}
	entries, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return 0, "", err
	}
	held, _ := record.RoleEntryRun(entries, issue.Key, role)
	entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)) + 1
	token, err := placeClaim(*s, s.workPhase())
	if err != nil {
		return 0, "", err
	}
	row, err := e.stepRunRow(ctx, tx, *s, rows, entries, record.TaskRowNow(rows, entries, issue.Key, s.walk.Task, role), role, token)
	if err != nil {
		return 0, "", err
	}
	row.Issue, row.Role = issue.Key, role
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return 0, "", err
	}
	works := s.workPhase()
	sent, err := e.withBaseMergeRun(ctx, tx, issue, works, work)
	if err != nil {
		return 0, "", err
	}
	raised := row
	raised.Entry, raised.EntryTask, raised.Claim = entry, sent, token
	if recordsSteps(issue) && !e.keepsOneCommit(w, role) {
		raised.ReviewedHead = raised.Reviews[token].Head
	}
	other, err := otherReviewForRound(ctx, tx, e.store, issue, works, s.plan, rows, raised)
	if err != nil {
		return 0, "", err
	}
	sent = namingTheReviewRound(sent, role, works, s.plan, raised, other)
	agent := claim.RoleAgentName(role)
	if place, placed := w.placeIn(works); placed {
		agent = agentOf(w, place)
	}
	// The new run can change the worker of role on this task without changing a claim's own role.
	// An issue whose key names no claim (recordsSteps) has no worker.
	var before claim.Token
	if recordsSteps(issue) {
		if before, err = e.taskWorkerOf(ctx, tx, *s, role); err != nil {
			return 0, "", err
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, stepAgent(*s), token); err != nil {
		return 0, "", err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker). The run keeps the
	// entry this start raised (record.RunEntry), the one record of it.
	if err := e.startStep(ctx, tx, s, step, token, record.RunEntry{Entry: entry, Task: sent, Given: work, GivenPull: pull.snapshot(), From: from, MovedBack: movedBack}, pull); err != nil {
		return 0, "", err
	}
	if token != before && e.cfg.PublishRoleHolders != nil {
		if err := e.cfg.PublishRoleHolders(ctx, tx, issue.Key, e.now()); err != nil {
			return 0, "", err
		}
	}
	return entry, sent, nil
}

// stepRunRow is the row an entry of role raises on issue, among rows, w being the walk of issue's
// run and now the role's row now on w's task (record.TaskRowNow): the row every read of role where
// w's task stands reads (roleRowIn), as it was found: the row the role's step there wrote in its
// earlier runs (record.RowOfTheStep) as it stands. The role's row of no step
// (record.RowOfNoStep), which stands for the step's row until the step's own row stands, is moved
// to the step (record.Store.MovePhaseToStep), so the role keeps one row. For a step's first run
// (record.NoRowOfTheStep) it is now with no handoff (phaseHandoff), stamped with the step, so the
// new row carries the counts of the role's rounds, and the row of the role's other step keeps its
// report. A reviewer's previous head belongs to its task alone.
func (e *Engine) stepRunRow(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, entries []record.Run,
	now record.PhaseRow, role claim.Role, token claim.Token,
) (record.PhaseRow, error) {
	issue, w := s.issue, s.walk
	perAgent := recordsSteps(issue) && !e.keepsOneCommit(w, role)
	var project string
	if perAgent {
		var err error
		if project, err = claim.ProjectToken(issue.Project); err != nil {
			return record.PhaseRow{}, err
		}
		if err := reviewHistoryRows(ctx, tx, e.store, issue, w.Task, role, rows, entries); err != nil {
			return record.PhaseRow{}, err
		}
	}
	row, place, found := roleRowIn(rows, w, role)
	switch found {
	case record.RowOfNoStep:
		row.StepTask, row.StepPlace = w.Task, place
		if err := e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place); err != nil {
			return record.PhaseRow{}, err
		}
	case record.NoRowOfTheStep:
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = w.Task, place
		row.Reviews = nil
		row.ReviewedHead = ""
	case record.RowNow:
		return row, nil
	}
	if perAgent && token != "" && w.Stored {
		row.Issue, row.Role = issue.Key, role
		own, err := record.LatestReview(project, rows, row, token)
		if err != nil {
			return record.PhaseRow{}, err
		}
		if own.Head != "" && row.Reviews[token] != own {
			if row.Reviews, err = record.ReviewHistory(project, row); err != nil {
				return record.PhaseRow{}, err
			}
			if row.Reviews == nil {
				row.Reviews = make(map[claim.Token]record.ReviewRead, 1)
			}
			row.Reviews[token] = own
		}
		// The scalar may be the only surviving legacy data; entry text uses explicit history. A
		// legacy head no history credits (reviewHistoryRow: no review body names whose it was)
		// is kept, except where the latest ended run of the step that left it is another
		// agent's: that agent's head is never inherited.
		if own.Head != "" || len(row.Reviews) != 0 {
			row.ReviewedHead = own.Head
		} else if row.ReviewedHead != "" && leftByAnother(entries, issue.Key, w.Task, row, token) {
			row.ReviewedHead = ""
		}
	}
	return row, nil
}

// leftByAnother says whether the latest ended run of row's role at row's step of task on issue,
// among runs, ended at the head row holds and is the run of another claim than token: the run of
// another agent that left row's legacy head.
func leftByAnother(runs []record.Run, issue, task string, row record.PhaseRow, token claim.Token) bool {
	var latest record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Ref.Task().String() != task || run.Ref.Kind() != record.PlaceStep ||
			run.Role != row.Role || run.Mark != record.RunEnded || row.StepPlace > 0 && run.Ref.Position() != row.StepPlace {
			continue
		}
		if !found || run.Ref.Starts() > latest.Ref.Starts() {
			latest, found = run, true
		}
	}
	return found && latest.Claim != token && latest.EndCommit == row.ReviewedHead
}

// EnterArchitect raises the phase entry a root's architect is handed on root, writes task as the
// work of that entry, the wait a person answered where a resume raises it (awaiting, enter) and
// the moment it was raised, and answers the number for the start that hands it
// (record.SuperviseRequest.Entry). A root's architect holds a row of the phases record exactly as
// every phase worker does, so what it was handed, what that work is and how long it has stood are
// read from the record rather than from the outbox row that carried it.
//
// It is the one way a root architect's entry is raised, and two starts that hand the architect
// work it was not on make it. StartArchitect does, for admission's promotion of a queued root
// (admit's LineQueuedRoot branch) and for the sweep's raise for an architect whose row names no
// entry, with the derivation's task and no wait, and the sweep derives that task again.
// ResumeAwaitedRoot does, for the resume of a root a person answered, with the task that names
// the answer and the wait it answers, from which the sweep renders that task again at its send.
// Each composes the architect's task itself and enqueues its start itself, because an
// architect's start waits for no admission slot, so neither writes through start or started, both
// of which are a phase worker's. The rule it is held to is enter's own, which is why it is one
// call and not a second implementation: it is made in the transaction that writes that start. The
// entry is raised by no move back (record.RunEntry.MovedBack is a worker's): that mark's one reader
// is the entry fence (intake.EntryFence), and the architect completes nothing there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting, taskPull{})
	return entry, err
}

// The labels of a started worker's task that a prompt or a skill names to the worker, each the
// text before the colon of one of the task's lines. Every line of the task is built from its
// label here, and TestEachTaskLabelIsALineTheTaskWrites holds each label's text, so a label renamed
// here alone fails there.
// testerVerdictLabel, above, and reviewround's CommitLabel and EntryLabel are three more, tied by
// tests of their own.
const (
	phaseLabel       = "Phase"
	workingCopyLabel = "Working copy"
	planTaskLabel    = "Task"
	stepsLabel       = "Steps"
	taskTextLabel    = "Task text"
	reportedLabel    = "reported"
	handoffLabel     = "Handoff"
	pullRequestLabel = "Pull request"
	reasonLabel      = "Reason"
)

// task is what a started worker is told. It names the phase the worker starts, which the issue
// record already holds: one role runs several phases (the implementer runs implementing and
// retro), and a resumed session cannot otherwise tell a new phase from its last. at is where the
// worker's work stands (standingPart): its working copy line opens the task, on a line of its own
// before the continue line and the Dispatch title it holds, so no words a person wrote stand
// before it (workingCopyLine); its lines are placed right after the continue line, the pull
// request of its task after the report of the step before (Standing.own, with what a start of the
// retro or the merge reads of it, pullRequestNotes, then the pull requests the issue links that
// the task works, Standing.links), and the text of its task's block, which the owner of the issue
// wrote, last of all (Standing.owners).
// The handoff a phase ended with is the Dispatch handoff record the daemon wrote of the report its
// completion carried. The line names it by its phase word, the version Dispatch gave it (the
// attempt) with the command that reads that version, and its author, the role and the session the
// record was written for, and then carries the report itself, verbatim, so the next worker reads
// it in its task. A commit is named, as `Handoff commit:`, whenever the completion reported one:
// the head the planner's, the implementer's, the tester's or the reviewer's report names, and the
// commit retro and the merger stand on.
// A verdict of one of Legion's roles is always the tester's, since the daemon accepts one from no
// other of them on a phase completion (api/handoff.go, VERDICT_ROLE_FORBIDDEN; the implementer's
// check report is no phase completion and starts nobody), so the line names the tester: the
// reviewer it starts on a pass reads it as the tester's report, never as a field of its own
// completion. A role the deployment defines reports a verdict and writes no handoff record, so its
// report is named by its own step and role, ` Step <i> (<role>) reported: <verdict>.`, with its
// summary after it: <i> is the place of the step the row's entry was raised for (StepPlace).
//
// The task names its own pull request from the standing its caller read (standingPart), or a
// fresh read when the caller held none, including a start told after a wait. pullRequestNotes
// tells the merger how a merge-forward head merges (record.MergedHeadApproval). An open issue's
// retro reports unmet requirements with report_defect; a retro whose pull request merged into
// another issue's branch sends its findings to the root architect. A topic that cannot be built
// is a composition error, propagated by standingPart before the task is sent.
//
// The task is the work as it was composed, with none of the daemon's decorations of a send: the
// start that sends it ends a testing task of a parent with the base-merge sentence
// (withBaseMergeRun), and a reviewer's with the sentences of its round (namingTheReviewRound).
// So the task a start of a phase keeps as the task its role was given (enter, restart) and the
// task a held start keeps, this task built for the held phase (holdForChildren, retryPhase), carry
// none of them.
func task(issue record.Issue, at Standing, handoff record.PhaseRow, reason string) string {
	return taskReported(issue, at, startReport(issue, handoff, at.reports), reason)
}

// taskReported is task with the report of the step before composed already (startReport): the one
// place a task is put together from its parts, so a start told after a wait for the join of its
// task's needs or for its agent, from the report its start kept (record.WaitedStart.StartReport,
// startTaskOf), is told what the start that waited would have been, with the pull requests of its
// task as its own standing names them then. The report is followed by the line of the task's own
// pull request (Standing.own), what a start is told of it (Standing.pullNotes) and the pull
// requests the issue links that the task works (Standing.links, linkedPart), then the reason.
func taskReported(issue record.Issue, at Standing, report, reason string) string {
	text := taskOpening(issue, at) + at.lines + report + at.own + at.pullNotes + at.links
	if reason != "" {
		text += " " + reasonLabel + ": " + sentence(reason)
	}
	return text + at.owners
}

// deploymentReportInStanding says whether a start's standing, which names the earlier reports of
// the step to (Standing.reports, priorReportsOf), already names handoff's report: handoff is the
// row of an earlier step of to's task, so reportsBefore names it. A return to an earlier step or to
// the same one, a step of another task, a standing that names no report (a walk with no plan rows,
// a retro, a merge) and a row of no step answer false, and startReport names the report itself.
func deploymentReportInStanding(to priorReports, handoff record.PhaseRow) bool {
	return handoff.StepTask != "" && handoff.StepTask == to.task && handoff.StepPlace > 0 && handoff.StepPlace < to.place
}

// startReport is what a start of a step of issue tells between where the work stands and its
// reason (task): the report of the step before it that handoff is the row of (Handoff:, Handoff
// commit:, the tester's verdict or a deployment step's report where the start's standing, which
// names the earlier reports of the step to, does not already name it: deploymentReportInStanding),
// each sentence after a space. It reads issue's key and no standing, so the start of a step that
// waits for the join of its task's needs or for its agent keeps it as written (Engine.start), and
// the start after the wait tells it in its place; the standing of that start names the task's pull
// request (Standing.own, Standing.pullNotes). A report told as no start's, such as a reason, passes
// the zero priorReports and names the report whole. The start after a join tells the report of
// each step of it (joinedStartReport, moveReport).
func startReport(issue record.Issue, handoff record.PhaseRow, to priorReports) string {
	var text string
	if handoff.HandoffRecord != "" {
		word := handoffWord(handoff.Role)
		text += fmt.Sprintf(" %[4]s: %[1]s version %[2]d (dispatch handoff-read --issue %[3]s --phase %[1]s --version %[2]d), written for the %[5]s's session %[6]s. Its report: %[7]s",
			word, handoff.HandoffVersion, issue.Key, handoffLabel, handoff.Role, handoff.HandoffSession, handoff.HandoffReport)
	}
	if handoff.HandoffCommit != "" {
		text += " Handoff commit: " + handoff.HandoffCommit + "."
	}
	switch {
	case handoff.Verdict == "":
	case claim.IsDeploymentRole(handoff.Role):
		if !deploymentReportInStanding(to, handoff) {
			text += deploymentStepReport(handoff.StepPlace, string(handoff.Role), handoff.Verdict, handoff.Summary)
		}
	default:
		text += " " + testerVerdictLabel + ": " + handoff.Verdict + "."
	}
	return text
}

// pullRequestNotes is what a start of issue's task at phase at is told of its own pull request
// after the line that names it (Standing.pullNotes). A resume names the line alone (resumeText).
// A stacked retro sends findings to the root architect; a topic that cannot be built is returned
// to standingPart rather than silently omitting those findings.
func pullRequestNotes(issue record.Issue, at phase.Phase, pr *record.PullRequest) (string, error) {
	if pr == nil {
		return "", nil
	}
	var text string
	if at == phase.Retro && record.IssueMerged(pr) {
		text += openMergedFindingsClause
	}
	if at == phase.Retro && record.MergedIntoIssueBranch(pr) {
		topic, err := rootArchitectTopic(issue)
		if err != nil {
			return "", err
		}
		text += findingsClause(topic)
	}
	if at == phase.Merging && mergedForwardHead(*pr) {
		text += fmt.Sprintf(" Head %s is a merge of %s forward, and it restarts no phase.", pr.HeadSHA, pr.MergeForward.Base) +
			record.MergedHeadApproval("head "+pr.HeadSHA)
	}
	return text, nil
}

// sentence is s ended as a sentence: s itself where it already ends with a full stop, a question
// mark or an exclamation mark, as a review's body or a person's reason often does, and s with a
// full stop otherwise, so a reason that ends its own sentence is not given a second stop.
func sentence(s string) string {
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "!") {
		return s
	}
	return s + "."
}

// deploymentStepReport is the report of a step of a role the deployment defines, which writes no
// handoff record: ` Step <place> (<step>) reported: <verdict>.`, then its summary as a sentence where
// it has one. The standing (reportsBefore) and a start's report (startReport) both write it.
func deploymentStepReport(place int, step, verdict, summary string) string {
	text := fmt.Sprintf(" Step %d (%s) %s: %s.", place, step, reportedLabel, verdict)
	if summary = strings.TrimSpace(summary); summary != "" {
		text += " " + sentence(summary)
	}
	return text
}

// taskOpening is how every task of a phase worker opens (task, resumeText): the working copy line
// of at, where the work stands (Standing.workingCopy), then workingCopyEnd, which ends the line,
// and the continue line, which names the phase at works (Standing.phase). Every standing holds that
// line (WorkingCopy writes the branch alone where it names no directory). The working copy line
// comes first, so the Dispatch title, the one part of the opening a person wrote, stands after it
// and can neither move it nor be read in its place when a send writes it again (workingCopyLine).
func taskOpening(issue record.Issue, at Standing) string {
	return at.workingCopy + workingCopyEnd + continueLine(issue, at.phase)
}

// continueOpening is how the continue line begins (continueLine), and so how a task an earlier
// release composed begins, which opened with that line (earlierWorkingCopy).
const continueOpening = "Continue "

// continueLine is the line of a phase worker's task that follows its working copy line
// (taskOpening): the issue's Dispatch title, then its key and the phase the worker starts in, at
// (continueEnding), and, for an issue whose spec is a view on an ancestor's requirements, the
// sentence that says so (viewSentence).
func continueLine(issue record.Issue, at phase.Phase) string {
	text := continueOpening + issue.Title + continueEnding(issue.Key) + string(at) + "."
	if view := viewSentence(issue); view != "" {
		text += " " + view
	}
	return text
}

// continueEnding is what the continue line of the issue key holds between its title and its
// phase. The title is the one part of that line a person wrote, so the first place these words
// stand in a task is where its title ends, unless the title holds them too. This release's tasks
// put the working copy line before the continue line, so no search for these words finds it; a
// task an earlier release composed, which held that line after them, is read from their first
// place (earlierWorkingCopy), and a title that holds them hides the line in such a task alone.
func continueEnding(key string) string {
	return ". Issue: " + key + ". " + phaseLabel + ": "
}

// viewSentence is the one sentence each task of a phase worker of issue carries when its spec is
// a view on an ancestor's requirements (record.Issue.ViewOf, dispatch://INFRA-3320, R4), and ""
// for any other issue: the issue's requirements are the parts of the ancestor's requirements that
// the Delivers: line of the issue's spec names. It says what Dispatch's Coverage line for the issue
// reads, and why that is no gap. A view holds no requirement block (api's viewOf refuses one,
// VIEW_HOLDS_REQUIREMENT), and Dispatch's coverage of a spec that marks none is the single gap
// line "the spec marks no requirements" (envoy's dispatch/api/coverage.go, noRequirementsGap).
// Every check of a view serves a requirement block of the ancestor's primary document
// (VIEW_SERVES_OUTSIDE_BASIS, VIEW_CHECK_SERVES_NOTHING), the ancestor stands on the issue's
// child_of chain, and the ancestor's coverage counts the check blocks of every issue under it
// that serve its requirements (coverage.go, refs.IssueDescendants and servingBlockCounts), so the
// view's checks count there. The task is built from the record alone, inside the transition, so
// the view fact the last registration of the spec step recorded is what it reads, whether a basis
// or a person's approval opened that step, and no document is read.
func viewSentence(issue record.Issue) string {
	if issue.ViewOf == "" {
		return ""
	}
	return fmt.Sprintf("%[1]s is a view on %[2]s: the requirements of %[1]s are the parts of the requirements of %[2]s that the Delivers: line in the spec of %[1]s names,"+
		" so Dispatch's Coverage line for %[1]s reads \"the spec marks no requirements\", which is no gap in its work: %[1]s's checks count in %[2]s's Coverage.",
		issue.Key, issue.ViewOf)
}

// handoffWord is the word of the Dispatch handoff record role writes (phase.Handoff's writer), ""
// for a role that writes none.
func handoffWord(role claim.Role) string {
	for _, p := range phase.All {
		if word, writer, ok := phase.Handoff(p); ok && writer == role {
			return word
		}
	}
	return ""
}

// resumeText is what a worker started for a phase already under way is told, at the standing at.
// For an owner's plan, resumeTaskOn adds the preceding step's full report when one precedes this
// step, so a fresh session can read the same handoff version and commit as the initial start.
// It opens as a start's task does (taskOpening), with the standing's working copy line and then,
// after a line break, the continue line; the standing's lines stand right after the continue line,
// the line that names the pull requests of its task right after them (Standing.pull: its own and,
// for the task that works the issue's links, each it links), and the text of its task's block
// last, as a start's task places them (task): a worker resumed in a fresh session has no earlier
// task to read them from, its own task's pull request among them, which a merger of a task that
// does not hold the issue's own branch would otherwise look for on legion/<KEY>, another task's. It
// tells that line alone of the pull requests, and nothing a start of the retro or the merge reads
// of them (Standing.pullNotes).
func resumeText(issue record.Issue, at Standing) string {
	return taskOpening(issue, at) + at.lines + at.pull + " Resume the existing phase work." + at.owners
}

// ResumeTask is the resume task of the worker of the step of s's task, standing where the record
// holds its work (standingPart): the working copy the runtime gives it (Config.WorkspaceDir) and,
// for a run with plan rows, its task and its step. It is the one place every resume the engine sends
// is composed: the promotion's start of a mid-phase worker (StartPromotedWorker, through
// resumeTaskOn), an owed entry sent with no task (sendOwedEntry), the boot's resume by rule, the
// cutover's repair of a merger, the catch-up's resume and the silence repair.
//
// It answers the task as a start sends it, with the base-merge sentence where issue is a parent in
// testing (withBaseMergeRun): every testing task of a parent asks for the round on the head merged
// with its base's tip, and the resume task is no exception, since each of those starts hands it to
// a session that may have read none of the task that first asked. It reads the phase s's task's
// worker works (TaskScope.workPhase) and not the role that works it: the architect's phases,
// admitted and accepting, are not testing, so their resume task takes no sentence. A re-admitted
// tree's promotion (StartPromotedWorker) composes the resume task alone (resumeTaskOn) and its
// start decorates it (enter), and the admission pass's hold of a phase whose row holds no task it
// can keep (entryWork) composes it alone too (resumeTaskOn), which the return decorates once.
//
// It is exported for the tests of other packages that hold a start's task to the resume task
// (internal/admit's re-admission cases, internal/daemon's resume, silence and upgrade cases), as
// StartOrOwe is for the rows they queue, so that what those cases expect is the text production
// composes. Production code outside this package adds no caller. It reads the issue's phases rows
// itself where a step's reports need them (standingPart); a caller that has read them in this fact
// hands them over instead (resumeTaskFrom).
func (e *Engine) ResumeTask(ctx context.Context, tx pgx.Tx, s TaskScope) (string, error) {
	return e.resumeTaskFrom(ctx, tx, s, nil)
}

// resumeTaskFrom is ResumeTask over rows, the issue's phases rows where the caller read them in
// this fact (a ready's, claimReady), nil for none, which the step's reports are written from
// (standingPart), so a ready that composes the resume task reads the rows once.
func (e *Engine) resumeTaskFrom(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow) (string, error) {
	work, err := e.resumeTaskOn(ctx, tx, s, rows, taskPull{})
	if err != nil {
		return "", err
	}
	return e.withBaseMergeRun(ctx, tx, s.issue, s.workPhase(), work)
}

// resumeTaskOn is the resume task of the step of s's task, as it is composed: ResumeTask with none
// of a send's decorations. Default steps keep the generic phase resume: their stored rows
// identify the worker, but no owner supplied a task block, so it names no task, step or report.
// It still names the task's pull requests, as a start does (pullRequestText): its own and, for the
// task that works the issue's links, each it links. rows is the issue's phases rows where the
// caller read them, nil for none. The same read supplies the report summaries and the preceding
// step's full handoff metadata; a resume never takes another task's report of the same role.
func (e *Engine) resumeTaskOn(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, read taskPull) (string, error) {
	if s.walk.Version.Source == record.PlanSourceDefault {
		at, err := taskWorkingCopy(s.issue, s.workPhase(), s.walk.Branch, e.cfg.WorkspaceDir)
		if err != nil {
			return "", err
		}
		read, err := e.readTaskPull(ctx, tx, s, read)
		if err != nil {
			return "", err
		}
		pull, links, err := e.pullRequestText(ctx, tx, s, read.row)
		if err != nil {
			return "", err
		}
		at.pull = pull
		at.links = links
		return resumeText(s.issue, at), nil
	}
	place, found := s.walk.placeIn(s.workPhase())
	hasPrevious := s.walk.Stored && found && place.Kind == record.PlaceStep && place.Position > 1
	if hasPrevious && rows == nil {
		var err error
		if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
			return "", err
		}
	}
	at, err := e.standingPart(ctx, tx, s, rows, read)
	if err != nil {
		return "", err
	}
	if hasPrevious {
		step := s.walk.Steps[place.Position-2]
		report, _ := record.StepRowOf(rows, record.PlaceRole(record.PlaceStep, step), s.Task(), place.Position-1)
		at.lines += startReport(s.issue, report, at.reports)
	}
	return resumeText(s.issue, at), nil
}

// baseMergeRun is the tester's rule for every round of a parent (dispatch://INFRA-3320 R12 and
// R14): the head is tested merged with the tip of the pull request's base branch once that tip
// carries each needed child's merge, in a checkout of the tester's own that it never pushes, and
// each result is recorded at the head with the base commit it ran on, which the architect accepts
// the parent on.
const baseMergeRun = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// withBaseMergeRun is work, the task composed for a start of a phase worker on issue that works at,
// as the start sends it: with the base-merge sentence (baseMergeRun) added at its end where issue
// is a parent and at is testing, and as it stands otherwise. A parent is an issue with a Dispatch
// child of any status in the daemon's copy of Dispatch (Store.HasDispatchChildren, one exists
// query), whether or not it ever waited on one: every testing task of a parent asks for the round
// on the head merged with the tip of the pull request's base branch. The copy is read only where
// at is testing, so a start of another phase, the admission pass's send of each owed entry among
// them, reads nothing more.
//
// work carries no copy of the sentence: the sentence is a decoration of a send, the one of the
// daemon's two made here, once, by the raise of a phase worker's entry (enter), the retry of one
// (restart) and the send of the phase's resume task (ResumeTask); the reviewer's round
// sentences are the other, written after it (namingTheReviewRound). It is never part of the task
// the record keeps as the one a role was given (record.RunEntry.Given) or the task a held start
// keeps (record.ChildrenWait.Task), so a release that changes the sentence finds no copy of an
// earlier one in either. An architect's task takes no sentence: enter calls this for a phase
// worker alone, restart starts no architect, and the phases an architect works, admitted and
// accepting, are not testing.
func (e *Engine) withBaseMergeRun(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, work string) (string, error) {
	if at != phase.Testing {
		return work, nil
	}
	parent, err := e.store.HasDispatchChildren(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	if !parent {
		return work, nil
	}
	return work + " " + baseMergeRun, nil
}

// HeldNotice is the notice of issue's hold as its architect answers one, with a retry or an
// escalation, read on the task that stands where the one function puts issue (standingScopeOn,
// over the plan read in tx on s): heldNoticeOf of that task. Admission tells a carried root's own
// architect with it, since the hold's first notice was routed in the tree the root was handed over
// from, where it reached an architect above the root unless the root's own architect held its
// role then.
func HeldNotice(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (record.Notice, error) {
	stored, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Notice{}, err
	}
	held, err := standingScopeOn(issue, stored)
	if err != nil {
		return record.Notice{}, err
	}
	return heldNoticeOf(ctx, s, tx, held)
}

// heldNoticeOf is the notice of the hold of s's task: the phase it stands at (TaskScope.standsAt),
// the role that works it, and why it is held (its hold's reason). The role is the one the hold
// keeps at that phase (heldStepRole, read in tx on store: the task's running step held there;
// where its hold is its stop, the step the stop ended, read from the plan rows, since a stopped
// task's step is no running step; and where no step stands there, the role of that phase on the
// task's walk).
func heldNoticeOf(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope) (record.Notice, error) {
	role, err := heldStepRole(ctx, store, tx, s)
	var reason record.HoldReason
	if hold := s.hold(); hold != nil {
		reason = hold.Reason
	}
	return record.Notice{Kind: "held", Role: role, Phase: s.standsAt(), Reason: string(reason)}, err
}

// ChildReenteredNotice is the notice the architect above a re-entered child is told, whichever path
// re-enters it: reenterChild for a live tree's reopened child, or admission's
// reenterStrandedChildren for one a reopen declined to re-enter for want of the label until its
// tree's first run made the tree live: its root's promotion, or the admission pass that finds a
// re-admitted tree running first.
func ChildReenteredNotice(child, root string) record.Notice {
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: fmt.Sprintf("%s is todo; it runs again under %s", child, root)}
}

// ChildStartedNotice is the notice the architect above a child is told whenever the child starts
// its first phase (Engine.StartFirstPhase), its reason naming that phase, first, the first step of
// the child's plan (planning on today's default steps), saying why it starts now and that the
// child's own architect starts with it. waited is every issue the child's mirror row still names,
// in Dispatch's own order, all of them done by now: the last of them closed, which is what freed
// the child.
//
// Empty, the child's own links say nothing about why it starts, and the reason says what is true
// of every child the line starts instead: it reached the front of the waiting line and took a
// slot. That covers both an issue that never named a blocker — which is most of them now that a
// child waits for a slot like any other issue — and one whose blocked-by links a person or the
// architect took off while it waited, which the record cannot tell apart from the first. Naming
// links that were taken off would be a guess, and a reason the architect reads and cannot check
// is worse than a plain one.
//
// The reason then says what the reader keeps of the child: from this start the child's own
// architect owns it — its decomposition, its children and its acceptance — while that architect
// holds its role. So the reader hears the child's child-status and child-closed and that
// architect's worker-died and worker-stalled, and, while that architect does not hold its role,
// every other notice of the child too (record.OwningArchitect).
//
// A start nobody hears of is the silent state the hold's report exists to remove, so no child
// starts without one. It is the same child-status kind a child's leave and a re-entry are told
// with — the daemon's notice routing starts the walk for one at the child's parent, so it reaches
// the architect above the child — and not phase-finished: no phase of the child ended, it is
// beginning its first.
func ChildStartedNotice(child, root string, first phase.Phase, waited []string) record.Notice {
	why := fmt.Sprintf("every issue it waited on (%s) is done", strings.Join(waited, ", "))
	if len(waited) == 0 {
		why = "it reached the front of the waiting line and took an admission slot"
	}
	reason := fmt.Sprintf("%s starts %s under %s: %s. Its own architect starts with it and owns it while that architect "+
		"holds its role: its decomposition, its children and its acceptance. You hear its child-status and child-closed "+
		"notices, a worker-died or worker-stalled of its architect, and its other notices while its architect does not "+
		"hold its role, which the daemon's holdsRole decides", child, first, root, why)
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: reason}
}

func (e *Engine) lingerAt() time.Time { return e.now().Add(e.cfg.Linger) }
