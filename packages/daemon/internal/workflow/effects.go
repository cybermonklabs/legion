package workflow

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/texts"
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
// issue. The pull request's state is what it reads, so it reads the row alone
// (record.Store.MergePullRequestRow), and of a merge in hand the links of the issue's set, under
// the configured renames.
func PhaseFinished(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue) (bool, error) {
	pr, err := phaseFinishedBy(ctx, store, renames, tx, issue)
	return pr != nil, err
}

// phaseFinishedBy is the pull request whose merge finished issue's phase by PhaseFinished's rule,
// read once, nil where its phase is not finished: for a reader that needs the row as well as the
// answer, as a carried root's start reads where that merge went (ArchitectStartOf).
func phaseFinishedBy(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue) (*record.PullRequest, error) {
	if issue.Phase != phase.Merging {
		return nil, nil
	}
	pr, err := store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil || !record.MergedInMerging(pr, issue.Phase) {
		return nil, err
	}
	holds, err := setHolds(ctx, store, renames, tx, issue.Key)
	if err != nil || len(holds) > 0 {
		return nil, err
	}
	return pr, nil
}

// RoleFor is phase.RoleFor, which is where the role that works a phase is decided
// (dispatch://INFRA-2800 moved it there, because the state projection reads it and
// internal/workflow's own tests import internal/projection). This forwarder is kept under the
// name this package carried it under for one reader that no build of this module reaches:
// packages/pi-legion/scripts/skill-scenarios/daemon-pane.go, which `go run -overlay` builds as a
// main inside the packages/daemon of each checkout a comparison run names, this head's and the
// one it is compared with. That program must therefore compile against both, so it calls the
// name both carry, and this forwards to the one definition rather than restating the table —
// a second table is what would drift.
//
// It goes once no checkout a comparison run can name predates dispatch://INFRA-2800: then
// daemon-pane.go calls phase.RoleFor against every checkout it is built inside, and this module
// holds one exported name for the rule again rather than two a new caller could pick between.
// Until then this name has callers of its own inside this module and its tests, each of which
// reads the same table as a caller of phase.RoleFor, since that is the one definition and this
// forwards to it. A reader that holds the issue reads the role that works it at a phase with the
// issue instead (record.Issue.WorkerAt).
func RoleFor(p phase.Phase) claim.Role {
	return phase.RoleFor(p)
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

// SilentPhaseWorker is whether role's claim in run is a phase worker nothing will prompt: a claim
// unpromptedPhaseWorker holds, whose session's report does not explain its quiet
// (ReportExplainsQuiet), and whose agent's last recorded step is past the bound issue's worker is
// judged against (PastBound, SilenceBound): bound, the deployment's `worker_silence_minutes`, or
// WaitSilenceBound while the daemon records issue as waiting on another issue. A live claim
// holding no task is owed nothing by the daemon, and the timer that carries a worker through its
// phase runs in its own process (packages/pi-shared/src/phase-reminder.ts), so it dies with that
// process.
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
func SilentPhaseWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, run record.RoleRun,
	bound time.Duration, now time.Time,
) bool {
	if !unpromptedPhaseWorker(issue, root, gate, role, run) {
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
// owedEntryRoles) can name the same claim when it is behind the entry its phases row names, and
// both then send that entry's work (repairSilence, SendOwedEntry); whichever writes first leaves a
// queued start the other's rule reads and passes over. BackgroundStalledWorker stands on it too,
// so the two rules agree on which claim they are about.
func unpromptedPhaseWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, run record.RoleRun) bool {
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
	if c.Pending != nil && c.Pending.StillWorked(issue.Generation, issue.Phase, c.State) {
		return false
	}
	stop := actingStop(run, root)
	return stop == 0 && c.Tree == root.Key && !queuedStartActs(run, stop, issue.Phase)
}

// PhaseWorkerOwedTurn is whether the worker of a step of issue, whose row is row (the step's row,
// OpenStepWorkers), is still owed a turn, the half of a silence only the store can answer: false
// for a phase its terminating fact has met (PhaseFinished, under renames) and for a role whose
// completion of this phase entry the workflow accepted (row's CompletedAt, which the next phase's
// start clears in clearHandoff).
func PhaseWorkerOwedTurn(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue, row record.PhaseRow) (bool, error) {
	finished, err := PhaseFinished(ctx, store, renames, tx, issue)
	if err != nil || finished {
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
// Only a start of the reviewer or of a role of the deployment or of the plan (NamesTheRound) that
// carries a task and does not hold the sentences already is named, so no other row reads the
// record for them. Such a start reads the phase its issue stands
// in and the starting role's row as tx holds them (RoundTask), which is the row's commit and entry
// at the moment the task is queued, and it then carries the typed fact that its task ends with the
// daemon's sentences (record.SuperviseRequest.RoundNamed), which the claim's send reads, so it
// adds none. A start whose task holds the sentences already comes with that fact, and is queued as
// it is before any read. Two kinds do: the stored task of its entry - the start of the transition
// that raised the entry, whose task enter stored through namingTheReviewRound in the same
// transaction, the promoted worker's and the owed entry's - and the resume task of such a role
// that a ready worker's catch-up and the send of an owed entry whose row stores no task name from
// the role's row their caller read (readyWorkerTask, sendOwedEntry). That is a fact the start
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
		named, err := RoundTask(ctx, tx, store, issue, start.Role, start.Task, stored)
		if err != nil {
			return record.OutboxRow{}, err
		}
		start.Task, start.RoundNamed = named, true
	}
	return record.NewOutboxRow(issue, start, at)
}

// RoundTask is task as role, the reviewer or a role of the deployment or of the plan
// (NamesTheRound), is given it now on issue: task followed by the daemon's sentences of its review
// round (namingTheReviewRound), read from the phase the issue stands in, role's own phases row and
// stored, the plan in force of the issue's run, as tx holds them, with the issue's other rows,
// which the commit of another agent's review on the task is read from. A caller that holds no plan
// passes nil, and the plan is read here, only where the step's type decides a sentence
// (stepTypeNamesTheRound). The queue names each such start it queues through it (queuedRow, with
// the plan of the start's scope where its caller read one), and the daemon's start executor names
// such a start queued for news alone through it, which carries no task for the queue to name and
// is composed only when it runs (the daemon's newsForStart).
func RoundTask(ctx context.Context, tx pgx.Tx, store record.Store, issue string, role claim.Role, task string, stored *record.StoredPlan) (string, error) {
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	// An issue the record does not hold stands in no phase and holds no row, so the task names
	// neither a commit nor an entry.
	var standsIn phase.Phase
	var row record.PhaseRow
	var rows []record.PhaseRow
	var other string
	if standing != nil {
		if rows, err = store.Phases(ctx, tx, issue); err != nil {
			return "", err
		}
		standsIn, row = standing.Phase, record.PhaseRowOf(rows, role)
		if stored == nil && stepTypeNamesTheRound(role, standsIn) {
			if stored, err = store.Plan(ctx, tx, issue, standing.Generation); err != nil {
				return "", err
			}
		}
		if other, err = otherReviewForRound(*standing, standsIn, stored, rows, row); err != nil {
			return "", err
		}
	}
	return namingTheReviewRound(task, role, standsIn, stored, row, other), nil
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
	asked := backwardMoveAsked(from, to, by)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return asked + ", which gave no reason."
	}
	if endsWithStop(reason) {
		return asked + ": " + reason
	}
	return asked + ": " + reason + "."
}

// endsWithStop says whether words end with a stop of a sentence: a full stop, an exclamation mark
// or a question mark. backwardMoveReason adds a full stop of its own to words that end with none.
func endsWithStop(words string) bool {
	return strings.HasSuffix(words, ".") || strings.HasSuffix(words, "!") || strings.HasSuffix(words, "?")
}

// backwardMoveAsked is the daemon's own sentence that a backward move's reason opens with
// (backwardMoveReason): the move, and the role that asked for it.
func backwardMoveAsked(from, to phase.Phase, by claim.Role) string {
	return fmt.Sprintf("Legion moved this issue from %s back to %s at the %s's request", from, to, by)
}

// AskedMove is a worker's backward move as the daemon's sentence that opens its reason states it
// (backwardMoveReason): the phase it left, the phase it went to, the role that asked (the role
// running the phase left), and that role's own words after the sentence as BackwardMoveOf reads
// them, "" where it gave none.
type AskedMove struct {
	From  phase.Phase
	To    phase.Phase
	Asker claim.Role
	Words string
}

// BackwardMoveOf is the backward move that text states, for a text that opens with the daemon's
// sentence of a move back the daemon counts (backwardMoveAsked), such as the whole reason a
// refused post quotes; false for a text that opens with no such sentence. A move back is one by
// the order of the issue's task (Walk.MovesBack), which need not be today's, so the sentence can
// name any pair of two different workflow phases (phase.MovePairs). It reads the move's prefix
// and the role named in the sentence, since a custom step's phase does not identify its role.
// The words follow the sentence's ": " to the end of text; a move that gave none has none.
//
// The words hold only characters the asker wrote. backwardMoveReason adds a full stop to words
// that end with none, so a final "." after words that end with no other stop is the daemon's or
// the asker's, and the reader cannot tell the two apart: it drops that one final "." either way.
// The words then lose at most the asker's own final stop, and never hold the daemon's. A final
// "." alone or after another stop (".", "..", "!.") is the asker's, since the writer adds none
// there, and stays.
func BackwardMoveOf(text string) (AskedMove, bool) {
	for _, pair := range phase.MovePairs() {
		from, to, _ := phase.ParsePair(pair)
		prefix := fmt.Sprintf("Legion moved this issue from %s back to %s at the ", from, to)
		rest, asked := strings.CutPrefix(text, prefix)
		if !asked {
			continue
		}
		name, rest, asked := strings.Cut(rest, "'s request")
		by := claim.Role(name)
		if !asked || !claim.IsRole(by) || by == claim.RoleController {
			continue
		}
		words, said := strings.CutPrefix(rest, ": ")
		if !said {
			words = ""
		}
		if stopless, stopped := strings.CutSuffix(words, "."); stopped && stopless != "" && !endsWithStop(stopless) {
			words = stopless
		}
		return AskedMove{From: from, To: to, Asker: by, Words: words}, true
	}
	return AskedMove{}, false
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

// notice tells the architect that owns the issue rec, the record of a notice kind on the list
// (texts.PhaseFinishedRecord and the others), as the notice that carries it (record.NoticeOf); a
// nil record (NoticeFor's, for a move that tells it nothing) enqueues nothing.
func (e *Engine) notice(ctx context.Context, tx pgx.Tx, issue string, rec any) error {
	if rec == nil {
		return nil
	}
	notice, err := record.NoticeOf(rec)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, notice)
}

// noticeWithController tells the architect that owns the issue rec and, in an outbox row of its
// own, the project's controller: the two publishes retry apart, so a controller's role topic that
// keeps failing never sends the architect the same notice again. Two notices are told this way,
// each one the controller acts on: the architect's escalation of a hold, which hands the held issue
// to the controller, and a claim write the store refused, which the controller files as a defect of
// the daemon (retryOrEscalate, claimWriteRefused). The tree architect's own failed claim reaches
// both too while its root is not done, since every notice of the tree that no child's own
// architect takes reaches that architect, but in two rows that differ, which claimFailed writes
// itself.
func (e *Engine) noticeWithController(ctx context.Context, tx pgx.Tx, issue string, rec any) error {
	notice, err := record.NoticeOf(rec)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue, notice); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, record.ControllerNotice(notice))
}

// roleMessage tells the holder of token rec, the record of a role-message kind on the list, at
// urgency, the urgency the kind's rule gives that reader (texts.UrgencyOf), in a row of issue.
func (e *Engine) roleMessage(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, rec any, urgency texts.Urgency) error {
	message, err := record.NewRoleMessage(string(token), rec, urgency)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, message)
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
// Dispatch handoff record it named, its verdict and summary, and the review round's decision,
// which ends with the round — keeping its claim, the record it last named (LastHandoff) and the
// review rounds, when a transition starts it on a new phase. A role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect reports no handoff, so it has none to clear:
// its phases row holds only the entry it was handed work on (EnterArchitect), which no move
// between phases clears. The row cleared is role's row where w's task stands (phaseRowOn), so a
// step that runs again clears its own row and leaves the report of every other step of the role.
// It answers the row it leaves: that row as the store holds it after the clear, the row it read
// where there was nothing to clear, and the zero row for no role and for the architect, whose row
// it reads not.
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, error) {
	if role == "" || role == claim.RoleArchitect {
		return record.PhaseRow{}, nil
	}
	if role == claim.RoleReviewer {
		if err := e.clearLinkedDecisions(ctx, tx, issue.Key); err != nil {
			return record.PhaseRow{}, err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return record.PhaseRow{}, err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return row, nil
	}
	row = phaseHandoff{}.onto(row)
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return record.PhaseRow{}, err
	}
	return row, nil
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
	verdict        string
	summary        string
	decision       *record.ReviewDecision
	completedAt    time.Time
}

// handoffOf is the handoff row carries.
func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		verdict: row.Verdict, summary: row.Summary, decision: row.Decision, completedAt: row.CompletedAt,
	}
}

// onto is row carrying h, with every other field of the row — its claim, the record it last
// named, its rounds and their counts — left as it stands.
func (h phaseHandoff) onto(row record.PhaseRow) record.PhaseRow {
	row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = h.commit, h.dispatchRecord, h.version
	row.Verdict, row.Summary, row.Decision = h.verdict, h.summary, h.decision
	row.CompletedAt = h.completedAt
	return row
}

// suspend stops every claim role holds on issue, for reason, which each suspended claim logs: a
// role can hold two claims (record.WorkerClaim) — and each gets a suspend row naming it (claimTargets,
// record.SuperviseRequest.Claim), which the executor reads to suspend that claim
// (record.SuperviseRequest.ClaimOf). A role with no claim enqueues the role's own suspend, which
// the executor finds no claim for and finishes.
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

// start is startWith with no mark of its caller's.
func (e *Engine) start(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart) error {
	return e.startWith(ctx, tx, s, role, begun, startMarks{})
}

// startWith starts what a move of issue into the phase it now stands in starts, from being the
// phase the move left, with marks, its caller's beside the round's sentences every start of a step
// carries (startMarks.roundNamed). Its callers are startMove, for the transition and the release of
// a retro held for children (StartHeldRetro), and, through start with no mark, the return out of
// awaiting_children (ReturnFromChildren), the start of each ready task at its first step
// (startReady), the start again of a stopped task there (startAtFirstStep) and the hand-on of a
// freed agent (handOn), so a move into a phase starts the same things whichever makes it: a held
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
// The architect's two phases (phase.RoleFor), admitted and accepting, start no worker: the
// architect is already started — admission starts a root's with its tree and a child's own starts
// with the child's first phase (StartFirstPhase). They start the step the issue stands in, which
// no worker's start begins (startStandingStep): accepting's step, and nothing for admitted, which
// runs none (stepAt). The start of the owner's acceptance tells its owner, the issue's own
// architect, the step as one owner-step with the task told composes (tellOwnersAcceptance), so
// accepting is told the whole task a worker's start is given.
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
// begun composes the start's task from where the work stands (standingPart), which start reads
// only for a worker it starts or an owner it tells: a phase that starts nobody is told no task, and
// done, which holds no place in the line of an issue's plan, has no standing to name. s is the
// scope of the started task as its caller read it, after any move of its task (moveTask), which the
// standing and the entry read in place of a read of their own: a transition reads its walk once.
//
// It is the one place a phase worker's step starts, and an agent does one step at a time: where
// the step's agent does a step of another task, or a step of another task has waited for it since
// earlier, the step waits for its agent instead (waitForAgent), and nothing of it starts: no entry
// is raised, no start is counted, no start is queued and no record of the step is written. The task
// stands at the step, and its row keeps begun whole (record.Store.KeepWaitedStart), so the start
// after the wait, which the settle makes once the agent is free (handOnAgents), raises the entry
// and tells the task this start would have, through this function again. A plan of one task never
// waits: no other task holds its agent. A run with no plan rows names no agent, and passes no
// agent's check. The start after the wait carries no mark of its caller's; the merge never waits
// for its agent (Walk.stepAt holds no step of it), so the sign-off's mark is never lost there.
//
// The start names the person's re-admission that produced it (startMarks.readmission), which
// resets each claim it reaches once: the one begun keeps
// (record.WaitedStart.Readmission) — a start that waited for its agent, the return out of
// awaiting_children of a start a re-admission's held (ReturnFromChildren), the first step of a
// task a held root's release left waiting at no act (startReady) — else the one a held root's
// release names on ctx (withReadmission), which begun then keeps through a wait for its agent, else,
// for the first step's start of a generation a re-admission opened — the move out of admitted,
// whose phase the wait keeps (record.WaitedStart.StepWaitFrom) — that re-admission
// (record.Issue.Readmitted), read when the start is made. Every other start names none.
func (e *Engine) startWith(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks) error {
	if role == "" {
		return nil
	}
	if err := e.reviveArchitect(ctx, tx, s.issue); err != nil {
		return err
	}
	if role == claim.RoleArchitect {
		if err := e.startStandingStep(ctx, tx, s); err != nil {
			return err
		}
		return e.tellOwnersAcceptance(ctx, tx, s, func(at Standing) string { return e.startTask(ctx, s, begun, at) })
	}
	if begun.Readmission == nil {
		begun.Readmission = readmissionIn(ctx, s.issue.Key)
	}
	waits, err := e.waitForAgent(ctx, tx, &s, role)
	if err != nil {
		return err
	}
	if waits {
		return e.store.KeepWaitedStart(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, begun)
	}
	at, err := e.standingPart(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, e.startTask(ctx, s, begun, at), begun.StepWaitFrom, begun.StartMovedBack, nil)
	if err != nil {
		return err
	}
	marks.roundNamed, marks.readmission = true, begun.Readmission
	if marks.readmission == nil && begun.StepWaitFrom == phase.Admitted {
		marks.readmission = s.issue.Readmitted()
	}
	if err := e.started(ctx, tx, s, role, sent, entry, marks); err != nil {
		return err
	}
	if started, _ := ctx.Value(completionStartKey{}).(*completionStart); started != nil &&
		started.issue == s.issue.Key && started.task == s.walk.Task && started.role == "" {
		started.role = role
	}
	return nil
}

// completionStart records only the next worker of the task a handoff completes. A start reaches
// it after queuing the worker's task, never on a wait or on the architect's separate revival.
type completionStart struct {
	issue string
	task  string
	role  claim.Role
}

type completionStartKey struct{}

// unreadStartReportLine is the line the engine writes, once its fact commits, at a start of a step
// that tells the task of s and finds a report begun kept in neither form it reads (startTaskOf).
const unreadStartReportLine = "workflow: a start's kept report is of no form this release reads, so its task names where the work stands alone"

// startTask is startTaskOf for the start of s's step, which tells s's task at the standing at, and
// it logs once, on commit, with the issue, the task and the report's length in bytes, a report begun
// kept in neither form startTaskOf reads (unreadStartReportLine), whose start is told as a start
// that kept nothing is.
func (e *Engine) startTask(ctx context.Context, s TaskScope, begun record.WaitedStart, at Standing) string {
	text, read := startTaskOf(begun, s.issue, at)
	if !read {
		e.logOnCommit(ctx, unreadStartReportLine, "issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task,
			"report_bytes", len(begun.StartReport))
	}
	return text
}

// startTaskOf is what a start of a step (Engine.start) begun tells the worker of issue, s's copy,
// at the standing at, which the start reads itself (standingPart), and whether begun's report is of
// a form it reads: the task begun holds as written (record.WaitedStart.StartTask), the task the
// return out of awaiting_children hands its start; else the phase-assignment record composed from
// where the work stands (at) and the report and move fields begun kept as this release keeps them
// (startReport, record.WaitedStart.StartReport); else, for a start an earlier release kept
// (earlierStart), the record that gives that release's report and reason in this release's form
// (EarlierReleaseStart); and else the record of where the work stands alone, as a start that kept
// nothing is told, for a report of neither form among them, which answers false. A start whose step
// waits for its agent keeps begun whole on its task's row, and the start after the wait is that
// start again, so a move back keeps its report, its reason and its mark through the wait, a move
// forward the report of the step before, and a return from children its task.
func startTaskOf(begun record.WaitedStart, issue record.Issue, at Standing) (string, bool) {
	if begun.StartTask != "" {
		return begun.StartTask, true
	}
	var rec texts.PhaseAssignmentRecord
	read := true
	if begun.StartReport != "" && json.Unmarshal([]byte(begun.StartReport), &rec) == nil && rec.Kind == texts.PhaseAssignment {
		rec.TaskHead = texts.TaskHead{Kind: texts.PhaseAssignment, Issue: issue.Key}
		rec.Title, rec.Phase, rec.ViewOf = issue.Title, issue.Phase, issue.ViewOf
		rec.Standing, rec.TaskText = at.facts, at.text
	} else if earlierStart(begun) {
		rec = EarlierReleaseStart(issue, at, begun.StartReport, begun.StartReason)
	} else {
		rec = EarlierReleaseStart(issue, at, "", "")
		read = begun.StartReport == ""
	}
	if begun.Readmission != nil {
		rec.Readmission = &texts.Readmission{Root: begun.Readmission.Issue, Seq: begun.Readmission.Seq}
	}
	return taskText(rec), read
}

// earlierStart says whether begun, whose report does not decode as this release's record, is a
// start that an earlier release kept for after its step's wait for its agent (legion-v26.99.0 or a
// later tag before this release, record.WaitedStart): that release kept its report as prose, each
// sentence after a space, so the report opens with one, and its reason apart (StartReason), and a
// start of it that kept a reason and no report kept no prose. This release writes no reason
// (record.Store.KeepWaitedStart), and its report is a JSON object, which opens with no space.
func earlierStart(begun record.WaitedStart) bool {
	if begun.StartReport == "" {
		return begun.StartReason != ""
	}
	return strings.HasPrefix(begun.StartReport, " ")
}

// EarlierReleaseStart is the phase assignment of issue at the standing at that a start an earlier
// release kept for after its step's wait for its agent tells (startTaskOf, earlierStart): report is
// that release's prose report of the step before and the pull request, which names no field, so
// the record gives it whole in its own field (texts.PhaseAssignmentRecord.EarlierReleaseReport),
// trimmed of the space its first sentence opened with; and reason is the reason that release kept
// beside it, the move back's or the restart's as that release kept it: the daemon's own sentence or
// another author's words, which that release did not tell apart, so it goes in the reason block
// with no author and no time, since that release kept neither. A reason that legion-v26.106.0 or
// v26.107.0 kept holds the text of each defect and change reason it carried, which can be a
// person's request, so the block carries its first texts.OneAct UTF-16 units and counts the rest
// (texts.Carry). It is the builder of the samples the daemon's golden file holds of the field.
func EarlierReleaseStart(issue record.Issue, at Standing, report, reason string) texts.PhaseAssignmentRecord {
	rec := texts.PhaseAssignmentRecord{TaskHead: texts.TaskHead{Kind: texts.PhaseAssignment, Issue: issue.Key},
		Title: issue.Title, Phase: issue.Phase, ViewOf: issue.ViewOf, Standing: at.facts, TaskText: at.text,
		PullRequest: at.pullRequest}
	rec.PullRequestState = at.pullRequestState
	rec.EarlierReleaseReport = strings.TrimSpace(report)
	if reason != "" {
		words := texts.Carry(reason, texts.OneAct, false)
		rec.Reason = &words
	}
	return rec
}

// startReport encodes the report and move fields of a phase-assignment task for a start that may
// wait for its agent (record.WaitedStart.StartReport, startTaskOf): everything PhaseAssignment
// writes from handoff, pr and move, leaving the standing and task text to be read when the step
// actually starts.
func startReport(issue record.Issue, handoff record.PhaseRow, pr *record.PullRequest, move PhaseMove) (string, error) {
	rec, err := PhaseAssignment(issue, Standing{}, handoff, pr, move)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		panic(fmt.Sprintf("workflow: encode waited start for %s: %v", issue.Key, err))
	}
	return string(raw), nil
}

// waitForAgent says whether the step at the place of s's task waits for its agent rather than
// starts, and writes what it waits for (record.Store.SetStepWait). The step's agent is the agent of
// the step that works that place (Walk.stepAt, record.PlanStep.AgentName): none for a run with no
// plan rows, for the merge and for a step of the key owner, whose start waits for nothing. The agent
// is busy where the issue's running steps, read from the store in this transaction, since each
// start before this one in it can have changed them, give it a step of another task whose own start
// is not held by a wait on open children (agentBusyIn, on the stored issue read fresh in tx only
// when issue.ChildrenWait != nil — s.issue keeps ChildrenWait, and record.StartHeldByChildren is
// false when it is nil; an issue the record does not hold is an error — and s.plan, which every
// caller of Engine.start read fresh in tx), or where a step of another task has waited for it since
// earlier, so a freed agent goes to the step that waited longest among those that can start, by
// scanning record.Store.AgentWaiters and skipping any
// waiting step whose own start the children wait holds (record.StartHeldByChildren). The step
// a move just put at s's task's place is a running step until this start (moveTask), and it is of
// s's task, so it is no busy step. A step
// that waits keeps the moment its wait began, so its place in the line holds, and the log names the
// task and the step the agent runs, or the task whose step waits before it. A step whose agent is
// free waits for nothing: a wait it had, which the settle's hand-on of its freed agent reaches,
// ends on its task's row and on s's walk, and s's copy reads the issue's running steps again, which
// now hold it.
func (e *Engine) waitForAgent(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role) (bool, error) {
	issue, w := s.issue, &s.walk
	step, ok := w.stepAt(w.Place)
	agent := step.AgentName()
	if !ok || agent == "" {
		return false, nil
	}
	on := issue
	if issue.ChildrenWait != nil {
		stored, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return false, err
		}
		if stored == nil {
			return false, fmt.Errorf("read whether agent %s of %s is busy for task %s: the record holds no such issue", agent, issue.Key, w.Task)
		}
		on = *stored
	}
	running, err := e.store.RunningSteps(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	holder, busy := agentBusyIn(running, on, s.plan, agent, w.Task)
	behind := ""
	if !busy {
		waiters, err := e.store.AgentWaiters(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return false, err
		}
		for _, waiter := range waiters {
			if waiter.Agent != agent || record.StartHeldByChildren(on, s.plan, waiter.Task, waiter.Phase) {
				continue
			}
			if waiter.Task != w.Task {
				behind = waiter.Task
			}
			break
		}
	}
	if !busy && behind == "" {
		if w.Wait == record.StepWaitNone {
			return false, nil
		}
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitNone, nil); err != nil {
			return false, err
		}
		w.Wait, w.WaitSince = record.StepWaitNone, nil
		s.issue.Running, err = e.store.RunningSteps(ctx, tx, issue)
		return false, err
	}
	if w.Wait != record.StepWaitAgent || w.WaitSince == nil {
		since := e.now()
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitAgent, &since); err != nil {
			return false, err
		}
		w.Wait, w.WaitSince = record.StepWaitAgent, &since
	}
	args := []any{"issue", issue.Key, "tree", issue.Tree, "task", w.Task, "place", placeWords(w.Place), "role", role, "agent", agent}
	if busy {
		args = append(args, "runs", fmt.Sprintf("%s %d", holder.Task, holder.Place.Position))
	} else {
		args = append(args, "behind", behind)
	}
	e.logOnCommit(ctx, "workflow: a step waits for its agent", args...)
	return true, nil
}

// agentBusyIn is the step of running, the issue's running steps, that holds agent busy for a step
// of task, and whether there is one: a step agent works for another task, whose own start issue's
// wait on its open children does not hold (record.StartHeldByChildren, on issue and plan). A step
// whose start that wait holds has no start under way, so it holds its agent for no other step. It
// is the one busy rule of a step's agent: the hand-on of a freed agent (handOn) and the start of a
// step (waitForAgent) each ask it.
func agentBusyIn(running []record.RunningStep, issue record.Issue, plan *record.StoredPlan, agent claim.Agent, task string) (record.RunningStep, bool) {
	at := slices.IndexFunc(running, func(step record.RunningStep) bool {
		return step.Agent == agent && step.Task != task && !record.StartHeldByChildren(issue, plan, step.Task, step.Phase)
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

// startStandingStep starts the step s's copy stands in on s's walk (standingStep), under the agent
// that step names (startNamedStep), and nothing where it stands in no step: the start of a step no
// phase worker's start begins, accepting's (start) and a merge GitHub has already made
// (startMove).
func (e *Engine) startStandingStep(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	step, ok := standingStep(s.walk, s.issue)
	if !ok {
		return nil
	}
	return e.startNamedStep(ctx, tx, s, step)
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
// (record.Store.RoleRuns), each admission pass of the issue among them. So the start is the plain
// one (childArchitectStart), with no phase, task, entry, slot mark or kept decisions. The read is
// stable: a failed claim stays failed until something starts it, and a start already queued with
// no phase or with the phase issue now stands in is that start (architectStartQueued) — the one
// the child's first phase start queues whatever the claim's state (gateOpened), or an earlier
// phase start's the outbox has not run yet — so no second start is queued beside it. An issue
// whose key makes no claim token has no claim to revive (ownArchitectRun).
func (e *Engine) reviveArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child {
		return err
	}
	if run.Claim == nil || run.Claim.State != supervise.StateFailed {
		return nil
	}
	if architectStartQueued(run, issue.Phase) {
		return nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a child's phase start starts its failed architect again", "issue", issue.Key, "tree", issue.Tree, "phase", issue.Phase)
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

// childArchitectStart is the plain start of issue's own architect, with no phase, task, entry, slot
// mark or kept decisions: its catch-up at its launch's ready is its first instruction
// (claimReady). A child's first phase start queues it (gateOpened), and so does its next phase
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
func childArchitectStart(issue record.Issue) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.GenerationOf("start", claim.RoleArchitect),
		Readmission: issue.Readmitted()}
}

// restart starts the phase worker of a phase entry the issue never left: the architect's or the
// operator's retry of a held phase, which puts the issue back in the phase its worker's claim
// failed in, with a task of its own that names the retry's reason. It hands the role the entry
// that row already names, raising none, because the entry is the one the worker is still on: a
// claim whose task went unconfirmed keeps it (the outbox delivers no second copy of a task its
// claim still works), and a completion of it would otherwise be refused for an entry nothing
// ever delivered, for good.
// Carrying the row's own number rather than nothing keeps the fence live for a worker the retry
// does start afresh: its start names that entry, so a later entry of the same phase still refuses
// this one's completion. A retry told not to resume the claim's recorded session passes that on,
// freshSession, and only the operator's `legion claims retry --fresh-session` does
// (record.SuperviseRequest's FreshSession).
//
// The start is marked a resend (record.SuperviseRequest.ResendEntry), because it hands the role
// the work of the entry its row already names: a claim that confirmed that entry's last task and
// whose turn then ended holds that entry as its given one and no pending delivery, so the entry
// test alone would decline the retry's task and relaunch the worker with no prompt
// (supervise.Machine.queue). Its task is told as start's is, from the standing it reads only for
// a worker it starts.
//
// The retry's task is written on that row first, as the task the role was given for that entry in
// the issue's generation, as it was composed (record.PhaseRow.Given, record.GivenTask), beside the
// text the entry was raised with, which it leaves as the transition wrote it, or empty where a
// generation's clear emptied it (record.PhaseRow.EntryTask): that text is what a claim behind the
// entry is sent again (sendOwedEntry), and the reviewer's round reads it (namingTheReviewRound,
// reviewedCommitStays). The given task keeps the retry's task on the record once the outbox row
// and the claim's pending delivery that carried it are gone, so the admission pass's stop of a
// parent whose start has not reached its worker, or whose worker is in the middle of its phase,
// holds it, after the turn that took it has ended too (entryWork, StopForChildren). The start
// sends it decorated: with the base-merge sentence where the issue is a parent in testing
// (withBaseMergeRun) and, for the reviewer, the round's sentences the queue adds (queuedRow). So a
// held start keeps neither, and the return decorates it once.
//
// Where the start begins its worker's working copy is started's one rule, as for every start of a
// phase worker: the branch of a next change until the start there has run in the generation.
//
// s is the scope of the held task the retry releases. The phases rows are read once, for the
// standing's text (standingText, which a step's text reads them for) and the role's row, since
// nothing between the two writes.
func (e *Engine) restart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, told func(Standing) string, freshSession bool) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows)
	if err != nil {
		return err
	}
	if at, err = e.withPullRequests(ctx, tx, s, pr, at); err != nil {
		return err
	}
	row := phaseRowIn(rows, issue, w, role)
	work := told(at)
	row.Given = record.GivenTask{Task: work, Entry: row.Entry, Generation: issue.Generation}
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return err
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, role, sent, row.Entry, startMarks{resend: true, freshSession: freshSession})
}

// SendOwedEntry sends role the work the entry of its phases row names, at that entry, for a claim
// that is behind it. row is that row, read by the caller: the admission pass weighs the claim
// against the entry it names and hands it here, so the row the rule was weighed against is the
// row whose work is sent and the rows are read once (admit's owedEntryRoles).
//
// The row's EntryTask is that work: the text the transition composed and wrote in the same
// transaction as the number it raised (enter), so it is sent as it stands, but for its working
// copy line, which every send of a worker's task writes again for the repository the process it
// goes to works (WorkingCopyAtSend).
//
// A row carrying no task is sent the phase's resume task instead (ResumeTask), which says to
// carry the work on rather than beginning it. Two rows are in that state: one the upgrade to the
// entry left with no task, since the release before it recorded none, and one a re-admission
// reset (Engine.ClearGeneration). The reviewer's resume task names its round from row
// (namingTheReviewRound), so the queue reads the phases rows no second time.
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry.
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, row record.PhaseRow) error {
	if err := e.sendOwedEntry(ctx, tx, s, role, row, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s.issue, s.plan, role, nil)
}

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's resume by rule and of
// the cutover's repair of a merger the `awaiting_merge` cutover left released (resume.go's
// startSuspendedOwner) and the silence repair (silence.go's repairSilence) share, with the marks
// of the door the start comes through (startMarks). A mark names that door and not the task's
// text, so what a claim behind its entry is sent is composed in one place however the start is
// made, and the boot's resume of a claim the daemon suspended goes on telling the outbox whose
// launch budget is at risk. workers is the issue's phases rows where the caller read them in this
// fact (the ready's), nil for none, which the resume task of a row that stores no task is composed
// from (resumeTaskFrom), so the ready reads the rows once.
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
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, row record.PhaseRow,
	workers *stepWorkers, marks startMarks) error {
	marks.roundNamed = row.EntryTask != ""
	marks.reasserts = true
	work := row.EntryTask
	if work == "" {
		var err error
		if place, _ := s.walk.placeIn(s.issue.Phase); workers == nil && s.walk.Stored && place.Kind == record.PlaceStep {
			read, err := e.workersOf(ctx, tx, s.issue)
			if err != nil {
				return err
			}
			workers = &read
		}
		if work, err = e.resumeTaskFrom(ctx, tx, s, workers); err != nil {
			return err
		}
		// The resume task of the reviewer, and of a review step of a role of the deployment or of
		// the plan, names its round from row, as the queue would name it from a read of its own
		// (queuedRow, RoundTask): the role's row and the phase the issue stands in as the record
		// holds it, the type the plan of s, the plan in force, gives row's step, and the issue's
		// phases rows, read once, for another agent's commit (roundRows). Each caller hands s's
		// issue at the phase its step runs as (IssueAtStep), so the standing phase is read here.
		if NamesTheRound(role) {
			standing, err := e.store.Issue(ctx, tx, s.issue.Key)
			if err != nil {
				return err
			}
			var at phase.Phase
			if standing != nil {
				at = standing.Phase
			}
			var rows []record.PhaseRow
			if role == claim.RoleReviewer || stepTypeOf(s.plan, row) == plan.TypeReview {
				rows, err = e.roundRows(ctx, tx, s.issue.Key, role, at, workers)
			}
			if err != nil {
				return err
			}
			other, err := otherReviewForRound(s.issue, at, s.plan, rows, row)
			if err != nil {
				return err
			}
			work, marks.roundNamed = namingTheReviewRound(work, role, at, s.plan, row, other), true
		}
	}
	marks.workers = workers
	return e.started(ctx, tx, s, role, work, row.Entry, marks)
}

// roundRows is the issue's phases rows sendOwedEntry names role's round from
// (namingTheReviewRound), for another agent's commit: workers' rows where the caller read them in
// this fact, none for the reviewer, whose round names no other agent's commit, and issue's rows
// read in tx for a role of the deployment or of the plan.
func (e *Engine) roundRows(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, at phase.Phase, workers *stepWorkers) ([]record.PhaseRow, error) {
	switch {
	case workers != nil:
		return workers.rows, nil
	case role == claim.RoleReviewer, !stepTypeNamesTheRound(role, at):
		return nil, nil
	}
	return e.store.Phases(ctx, tx, issue)
}

// entryWork is the task the worker of row's entry was given for it, as it was composed, before the
// daemon decorated its send: the given task where it was given for that entry in the issue's
// generation (record.PhaseRow.GivenFor; record.PhaseRow.Given, which the raise of the entry and
// each retry of it write, enter and restart), whatever the row's EntryTask holds, so a retry after
// a generation's clear emptied that task is held too. It is what the admission pass holds for a
// start that has not reached its worker and for a phase it stops in the middle (StopForChildren),
// read from the row alone, so it holds the same task whether or not the turn that took it has
// ended, and the return decorates it once.
//
// A row whose given task is of another entry or another generation of the issue, or that holds
// none, was given no task for its entry in this generation by this release, as on the rows the
// upgrade finds, on an entry the release before raised after a rollback, and on a row whose
// generation that release cleared on an issue it gave a new generation, which leaves the given
// task beside the entry it keeps (record.GivenTask.Generation). For such a row the hold is the
// work the entry was raised with (EntryTask), which the release before stored as it was composed
// for every role but the reviewer, since it adds no base-merge sentence; and not the task of a
// retry that release made of the entry, which it kept on its queued start row and the claim's
// pending delivery, neither of which the hold reads. It stored the reviewer's with the two
// sentences of its round, which the return names again for an entry of its own, so the reviewer's
// hold is the phase's resume task at the standing at (PhaseResume), as is the hold of a row a
// generation's clear left with no task, which a claim behind its entry is sent too
// (sendOwedEntry). The resume task is composed with no base-merge sentence.
func entryWork(issue record.Issue, row record.PhaseRow, at Standing) string {
	if given, ok := row.GivenFor(issue.Generation); ok {
		return given
	}
	if row.EntryTask != "" && row.Role != claim.RoleReviewer {
		return row.EntryTask
	}
	return taskText(PhaseResume(issue, at))
}

// StartPromotedWorker starts the phase worker of a mid-phase member a re-admitted tree's first run
// brings back — its promotion, or the admission pass that finds the tree running when its design
// gate opened first (admit's startMidPhaseMembers, returnMembersOfRunningTrees) — on the resume
// task of the phase it stands in (resumeTaskOn), on s, the scope of the task of the role's step
// (PromotedScope), and the entry it raises, which the start ends, for the tester of a parent, with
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
// carriedSlot is k12's exemption whole (holdPromotedStart): a root that came to the promotion in
// implementing, holding a slot and the hand-over mark record.QueuedRoot reads.
func (e *Engine) StartPromotedWorker(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, carriedSlot bool,
	readmission *record.Readmission) (held bool, err error) {
	task, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return false, err
	}
	if held, err := e.holdPromotedStart(ctx, tx, s, role, task, carriedSlot, readmission); err != nil || held {
		return held, err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, task, "", false, nil)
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
	// resend marks work of the entry the role's row already names: a held phase's retry or
	// a level-entry resume. The latter uses that entry to fence its start row and queues its
	// delivery at entry zero. An owed-entry send needs no mark: its claim is behind the entry.
	resend bool
	// resumeTask says the task is the phase's resume task (ResumeTask), so a claim that
	// already holds a task of this generation and phase is given it once it is ready and the
	// start delivers none (record.SuperviseRequest.ResumeTask). The promotion's start of a
	// mid-phase worker sets it (StartPromotedWorker), and so do the boot's resume, the cutover's
	// repair and the silence repair of a claim level with the entry its phases row names
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence).
	resumeTask bool
	// roundNamed says the task ends with the daemon's sentences of the round already
	// (record.SuperviseRequest.RoundNamed), so the queue adds none (queuedRow). The three starts
	// that send the stored task of the entry they carry (record.PhaseRow.EntryTask), as enter
	// stored it with the sentences, word for word as the record holds it, set it: a transition's
	// start and the promotion's start of a mid-phase worker, each sending what enter answers
	// (start, StartPromotedWorker), and the send of an owed entry whose row stores a task
	// (sendOwedEntry). The send of an owed entry whose row stores none sets it too, on the
	// resume task it names from that row itself. A task composed for the start is given the
	// sentences whatever its text holds. Only the tasks of the reviewer and of a role of the
	// deployment or of the plan hold them (NamesTheRound), so only their starts carry the fact the
	// mark makes (started): the stored task of any other role names no review round.
	roundNamed bool
	// ruleResume says the start is the boot's start of a claim the daemon itself suspended, so the
	// outbox finishes the row rather than retrying the claim it resumed when that claim spends its
	// launch budget (record.SuperviseRequest.RuleResume). The boot sets it on the two starts it
	// makes of such a claim, and no other start carries it: its resume by rule (booted) and the
	// cutover's one-time repair of a merger the idle release suspended (cutoverMergerRepair), whose
	// starts one builder makes (startSuspendedOwner). The mark names the door the start comes
	// through — the boot's resume of a claim the daemon suspended, where the outbox finishes the
	// row rather than retrying a claim that is spending its launch budget — and not the task's
	// text. So each of the two carries it on the work of the entry its role's phases row names as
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
	// afterSignOff marks the first move into merging after an owner sign-off (followsSignOff,
	// record.SuperviseRequest.AfterSignOff). It belongs to that move, not to every start while
	// the task stays in merging.
	afterSignOff bool
	// workers is the issue's phases rows where the caller read them in this fact (the ready of a
	// claim, sendOwedEntry), from which the start reads the claim of the worker it names
	// (scopeWorkerNamed), nil for a start that reads them itself.
	workers *stepWorkers
}

// started enqueues the start each of its six callers makes, each of which has held role to one
// that works a phase and composed the task itself. A level resume carries the existing entry as
// its row's fence; its delivery carries entry zero. Each caller names its own marks. This is the
// one place a start of a phase worker is built, so a reader
// asking what such a row carries reads this request and no other, and a field added here
// reaches every one of those starts. The agent of the step the start is a run of
// (record.SuperviseRequest.Agent, plan.AgentID) is worked out by its builder (startRequest) from
// s's walk, the walk of the task's run, at the place the issue stands in (stepAgent), so a start
// of a phase worker is never built without it. It is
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
// role's row of that task names (scopeWorkerNamed, ScopeWorker), which the executor reaches where
// it is not the role's own token.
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
//
// One of the six is called from outside the engine's own transitions: sendOwedEntry, which
// admission calls through SendOwedEntry for the claims it sweeps and for the slot it repairs
// (admit's owedEntryRoles and resumeSlottedWorkers), which readyWorkerTask calls for a worker
// whose agent has just reported ready while its claim stands below the entry its phases row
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
	worker, err := e.scopeWorkerNamed(ctx, tx, s, role, marks.workers)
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
// Store.EnqueueStart matches a pending start by, and the generation its start serves
// (record.Issue.GenerationOf), as every writer of a start reads it. It names worker, the claim of
// the worker on role's step as a supervise row names it (claimNamed: none for the role's own
// token), which each caller reads, and the agent of the step the start is a run of
// (record.SuperviseRequest.Agent, stepAgent of s's walk at the place s's issue stands in), so a
// start of a phase worker is never built without either.
func startRequest(s TaskScope, role claim.Role, worker claim.Token, task string, entry int64, marks startMarks) record.SuperviseRequest {
	issue := s.issue
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: worker, Task: task, PlanTask: s.pullRequestTask(),
		Generation: issue.GenerationOf("start", role), Phase: issue.Phase, Entry: entry, ResendEntry: marks.resend,
		ResumeTask: marks.resumeTask, RoundNamed: marks.roundNamed && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, AfterSignOff: marks.afterSignOff && role == claim.RoleMerger, Agent: stepAgent(s.walk, issue),
		Readmission: marks.readmission}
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
// none, so the row is matched by its plan task and not by its role or its claim. The starts of two
// tasks' steps stand side by side, whatever agents work them, and the start of a task's later step
// takes the place of its earlier step's, of another role and agent as well. The row's creation time
// is the issue's place in the waiting line: an issue that already owes a start of that task and has
// not had its slot keeps that place — what is written is a row of its own carrying that creation
// time — and carries the later transition's task instead, so two transitions of one task before
// the slot start its worker once. The superseded step never starts, which is right — the task has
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
// ready worker level with the entry its phases row names is given (catch_up.go's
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
// entry its role's phases row already names — the send of an owed entry (SendOwedEntry), the
// sweep's start of a root architect behind its entry (SendArchitectStart), the held phase's retry
// (restart) — or is a start of no entry (record.SuperviseRequest.Entry), so none of them moves
// the row's entry and a worker's in-flight completion is never refused for an entry it was never
// given.
//
// The number counts the entries this role has been handed on this issue, which is why it is raised
// here: this is the one place a role is handed work it was not on. It needs to be unique among
// those entries and no more, since it is only ever compared with a value the daemon itself wrote,
// never read from a request — a completion carries no identity at all
// (api.HandoffCompleteRequest). Nothing else at hand counts them: the issue's generation is one
// run's whole life, and the round counts only returns to implementing.
//
// It writes two texts of the task. The first, for a phase worker, is work, the task as it was
// composed, which it keeps as the task the role was given for this entry in the issue's generation
// (record.PhaseRow.Given, record.GivenTask), in place of the task given for the entry before, a
// retry's among them (restart): the admission pass holds it for a parent it stops on this entry
// (entryWork), and the return decorates what it holds once. The architect's row is written none:
// that hold never reads it, since the stop holds accepting, the architect's phase, with a task of
// its own (StopForChildren). The second is the text the worker is sent, word for word, so the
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
// the same head, and the restart of a stopped task at its first step (startAtFirstStep). Its one
// reader is the entry fence (intake.EntryFence), which the completion route judges and the
// workflow's handoff judges again under the fact's lock: it takes a completion of an earlier entry
// at the head the record holds and refuses it whatever head it names when the entry standing now
// was raised by a move back, since such an entry asks for the phase's work to be done again
// (record.PhaseRow.EntryMovedBack). It is written here rather than counted anywhere
// (record.PhaseRow.EntryMovedBack says why no count answers it).
//
// from is written with them too: the phase the move that raises this entry left, "" where no
// move raises it (StartPromotedWorker, EnterArchitect), which is no move back, and held for the
// release of a hold that raises one (startAtFirstStep, StartHeldRetro). The admission pass reads it
// to leave a parent whose entry a role's move back raised out of retro or merging where it stands
// (record.PhaseRow.EntryFrom, StopForChildren).
//
// awaiting is the wait a person answered, where the resume of that answer raises a root
// architect's entry, and nil for every other raise (record.PhaseRow.EntryAwaiting): it is what
// the sweep's send of such an entry again renders the resume from at its send. Every raise writes
// it, so a raise that names no wait clears the one an earlier entry's resume left.
//
// It also writes the record of what the step's agent knows of the approved design, by the fresh
// agent's rule (baselineTold, record.Store.BaselineAgentTold): each agent of the issue owns its own
// record (record.DesignTold.Agent). An agent with a record of the session its claim runs keeps it,
// so an agent that comes back to its task is owed what it never took (record.OwedNews). An agent
// with none, or with one of another session, is fresh: its record is written from what the agent
// of its task's step that ran last before it took, so a fresh agent inherits what the agent before
// it took and is owed what was approved since; where the task ran no step of another agent, from
// the issue's own record; and where there is none either — the first working phase of the issue's
// generation, since the records go with the generation (record.Store.ClearGeneration) — at the
// versions its tree's gate stands approved at now. Its work starts from those versions, so nothing
// of them is news to it, and a member released after an approval is owed nothing of it.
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
// For an issue with plan rows, a phase worker's raise is on the row of the step the entry is a run
// of (record.PhaseRow.StepTask, StepPlace): role's row where s's task stands, by the one rule
// every read and write of a role's row on a walk takes (roleRowIn, record.RoleRowAt), the role's
// step there from 1, or 0 for the retro on the implementer's row and the merge on the merger's, so
// the row's facts are the facts of that step's run and a read of the role where the task stands
// reads the row the entry raised. The run of each step a role runs keeps a row of its own
// (stepRunRow): a step that ran before raises the row its earlier runs wrote, and a step's first
// run raises a row of its own, so the report of every other step of the role, the implementer's
// step beside its retro among them, stands for the task text that names it (reportsBefore). The
// entry is one above the role's row now (record.PhaseRowOf), the highest entry of every row of the
// role, so the row it raises is the role's row now and every other run of the role is behind it,
// which a reader with no walk, the fold of a new generation and the key's way back read; that row
// is the one where the task stands while the role works there. A role the task gives no place, and
// every role of an issue with no plan rows, raises its row now on the step that row names
// (record.RowNow): no task and place 0, one row for each role, for an issue with no plan rows. The
// architect's entry is no step of the issue's task. s is the scope of the step's task as the
// caller read it, after any move of its task (moveTask), which only a phase worker's raise reads;
// EnterArchitect gives the root's no-plan scope, whose walk its raise does not read.
func (e *Engine) enter(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting,
) (int64, string, error) {
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return 0, "", err
	}
	now := record.PhaseRowOf(rows, role)
	row := now
	worker := role != claim.RoleArchitect
	var token claim.Token
	agent := claim.RoleAgentName(role)
	if worker && recordsSteps(issue) {
		if token, agent, err = entryClaim(issue, w, role); err != nil {
			return 0, "", err
		}
	}
	if worker {
		if row, err = e.stepRunRow(ctx, tx, issue, w, rows, now, role, token); err != nil {
			return 0, "", err
		}
	}
	row.Issue, row.Role = issue.Key, role
	row.Entry = now.Entry + 1
	row.EntryAwaiting, row.EntryRaisedAt, row.EntryMovedBack, row.EntryFrom = awaiting, e.now(), movedBack, from
	sent := work
	if worker {
		if sent, err = e.withBaseMergeRun(ctx, tx, issue, work); err != nil {
			return 0, "", err
		}
		row.Given = record.GivenTask{Task: work, Entry: row.Entry, Generation: issue.Generation}
	}
	// The claim of the step's agent and its name, worked out before the row is written so the row
	// names that claim from the step's entry on: every read of the worker on the role's step reaches
	// it (record.WorkerClaim), and a completion from another claim of the role is refused as the
	// step's worker's from the start (intake.StepWorkerFence), not only once the first handoff has
	// written the claim. The claim a step runs on is the one rule PlanStep.RunsAsAgent states
	// (entryClaim, which reads the entered step): a second agent of a role runs its step on its own
	// numbered claim, which the row names (claimNamed), and a keyed agent that works a step of
	// another role runs it on that role's own claim, which the row names none of, as every other
	// step's run on the role's own does (claimNamed yields ""). The row's claim is set only
	// where the walk is stored (w.Stored, below): an unstored walk reads no plan step (Walk.stepAt
	// answers none), so the entry leaves the claim the row already holds rather than name one from a
	// plan it cannot read, and a claim an earlier step or version left never stays on a row whose
	// step the role's own claim works.
	if worker && recordsSteps(issue) && w.Stored {
		if row.Claim, err = claimNamed(issue, role, token); err != nil {
			return 0, "", err
		}
	}
	// The entry's sentence is named only while the row holds the task of that entry, as the row
	// written here does: raised is that row, read for the sentences alone, and the row is given its
	// task once, the text the worker is sent. The step's type is read from the plan of s, the plan in
	// force as the entry is raised.
	raised := row
	raised.EntryTask = sent
	other, err := otherReviewForRound(issue, issue.Phase, s.plan, rows, raised)
	if err != nil {
		return 0, "", err
	}
	row.EntryTask = namingTheReviewRound(sent, role, issue.Phase, s.plan, raised, other)
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return 0, "", err
	}
	if !worker {
		return row.Entry, row.EntryTask, nil
	}
	// A phase worker's entry that moves the step's worker to a different claim republishes the
	// issue's role holders, so Dispatch's fold, which picks the holder by works_step, reaches the
	// claim that now works the step: the publication putClaim queues on a role holder's change
	// (store's roleHolder) does not see a works_step that this phases write alone moved
	// (record.WorkerClaim). An issue whose key names no claim has no worker to read or move
	// (recordsSteps, as entryClaim is
	// guarded above), so the reads and the queueing run only where it records steps.
	if recordsSteps(issue) {
		before, err := rowWorker(issue, role, now)
		if err != nil {
			return 0, "", err
		}
		after, err := rowWorker(issue, role, row)
		if err != nil {
			return 0, "", err
		}
		if before != after && e.cfg.PublishRoleHolders != nil {
			if err := e.cfg.PublishRoleHolders(ctx, tx, issue.Key, e.now()); err != nil {
				return 0, "", err
			}
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, token); err != nil {
		return 0, "", err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker). The architect's own
	// entry, which answered above, is no step of the issue's task.
	if step, ok := standingStep(w, issue); ok {
		if err := e.startStep(ctx, tx, issue, step, token); err != nil {
			return 0, "", err
		}
	}
	return row.Entry, row.EntryTask, nil
}

// stepRunRow is the row an entry of role raises on issue, among rows, w being the walk of issue's
// run and now the role's row now (record.PhaseRowOf): the row every read of role where w's task
// stands reads (roleRowIn), as it was found. The row the role's step there wrote in its earlier
// runs (record.RowOfTheStep) takes the record the role named last from now, since a return to an
// earlier step of the role comes after the role named a record at a later one, and the next
// completion must name one written anew (HANDOFF_NOT_NEW). The role's row of no step
// (record.RowOfNoStep), which stands for the step's row until the step's own row stands, is moved
// to the step (record.Store.MovePhaseToStep), so the role keeps one row. For a step's first run
// (record.NoRowOfTheStep) it is now with no handoff (phaseHandoff), stamped with the step, so the
// new row carries the record the role named last and the counts of its rounds, and the row of the
// role's other step keeps its report. The role's row now (record.RowNow) is raised as it stands,
// on the step it names. Before an entry replaces the claim or number, a reused row folds its
// legacy head under its stored worker. Every entering worker takes its newest review on this
// task and role, even on a reused row; every other worker's history stays. A new place inherits
// no map from now. Empty and explicit own claims compare as one (record.WorkerClaimOfRow). A role
// the deployment defines keeps the one commit its row holds (keepsOneCommit): its row folds no
// history and is raised with its commit as it stands.
func (e *Engine) stepRunRow(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, rows []record.PhaseRow, now record.PhaseRow,
	role claim.Role, token claim.Token,
) (record.PhaseRow, error) {
	row, place, found := roleRowIn(rows, issue, w, role)
	perAgent := recordsSteps(issue) && !e.keepsOneCommit(w, role)
	var project string
	if perAgent {
		var err error
		if project, err = claim.ProjectToken(issue.Project); err != nil {
			return record.PhaseRow{}, err
		}
		if found != record.NoRowOfTheStep {
			if row.Reviews, err = record.ReviewHistory(project, row); err != nil {
				return record.PhaseRow{}, err
			}
		}
	}
	switch found {
	case record.RowOfTheStep:
		row.LastHandoff = now.LastHandoff
	case record.RowOfNoStep:
		row.StepTask, row.StepPlace = w.Task, place.Position
		if err := e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place.Position); err != nil {
			return record.PhaseRow{}, err
		}
	case record.NoRowOfTheStep:
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = w.Task, place.Position
		row.Reviews = nil
	}
	if perAgent && token != "" && w.Stored {
		row.Issue, row.Role = issue.Key, role
		own, err := record.LatestReview(project, rows, row, token)
		if err != nil {
			return record.PhaseRow{}, err
		}
		row.ReviewedHead = own.Head
		if own.Head != "" {
			if row.Reviews == nil {
				row.Reviews = make(map[claim.Token]record.ReviewRead, 1)
			}
			row.Reviews[token] = own
		}
	}
	return row, nil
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
// entry is raised by no move back (record.PhaseRow.EntryMovedBack): that mark's one reader is the
// entry fence (intake.EntryFence), and the architect completes nothing there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting)
	return entry, err
}

// The words a phase-assignment task names who retried its phase by (texts.PhaseAssignmentRecord
// Retried): the architect's retry_or_escalate with retry, the operator's `legion claims retry`,
// and a todo written on a held root (releaseHeldRoot), which a person in the Dispatch dashboard,
// the controller's set_status and an operator's `legion status` all write.
const (
	RetriedByArchitect = "architect"
	RetriedByOperator  = "operator"
	RetriedByTodo      = "todo"
)

// The words a phase-assignment task names what started a stopped task again at its first step by
// (texts.PhaseAssignmentRecord Restarted, restartTask): a todo written on the root held for its
// stopped task (releaseHeldRoot), and a later version of the owner's plan that changed the stopped
// task (afterVersion).
const (
	RestartedByTodo = "todo"
	RestartedByPlan = "plan"
)

// PhaseMove is what a phase-assignment task says of how its phase was reached, beyond the handoff
// the phase before it ended with and the pull request (PhaseAssignment). The zero value says
// nothing more: the phase a worker's completion, an approval or the gate's opening started.
type PhaseMove struct {
	// BackFrom is the phase a worker's backward move left (TriggerBackward). The role that works
	// that phase asked for the move, and its words are Reason, given at At.
	BackFrom phase.Phase
	// BackBy is the role that asked for the move, read with the issue before the move
	// (record.Issue.WorkerAt): the role of the running step at step, and phase.RoleFor(BackFrom) at
	// every other phase. Where it is zero, PhaseAssignment reads phase.RoleFor(BackFrom).
	BackBy claim.Role
	// Review is the decision of the review round a request for changes ended
	// (TriggerReviewRejected): the head it reviewed, and its body by its author. ReviewOn is the
	// pull request that review is on where it is one the issue links rather than the task's own
	// (round.other), nil for the task's own: GitHub's id of a review is read on its pull request.
	Review   *record.ReviewDecision
	ReviewOn *record.PullRequest
	// Retried names who retried the phase (RetriedByArchitect and the others). The architect's own
	// words, where it gave any, are Reason, given at At.
	Retried string
	// Stuck is the review round a retry of reviewing found stuck, nil for none.
	Stuck *StuckRound
	// Restarted names what started a stopped task again at its first step (RestartedByTodo,
	// RestartedByPlan): for a plan, the version the owner gave (PlanVersion) and the stopped tasks
	// that version changed (StoppedTasks).
	Restarted    string
	PlanVersion  int
	StoppedTasks []string
	// HeldStart is the start a wait for open children held, where the task is the return from it
	// built over the implementer's handoff (returnTask), and HeldReason is why that start was
	// held and which children held it (record.ChildrenWait.Reason), in the daemon's own sentence.
	// HeldWords is the words behind that cause, where it has any (record.ChildrenWait.Words).
	HeldStart    phase.Phase
	HeldRole     claim.Role
	HeldPosition int
	HeldReason   string
	HeldWords    *texts.Words
	Reason       string
	At           time.Time
	// Carried is each open defect of this generation a return out of the retro or the merge carried
	// (carryReturn), and Changing each reason the next change carries, which the gate's opening of
	// that change names in its first start task (carriedByChange). Either can come with any move
	// above, and each is nil for none.
	Carried  []record.Defect
	Changing []record.Defect
}

// StuckRound is a review round that nothing on its way ends, as the task of its restarted reviewer
// names it: its cause (a texts.Cause word), the head it is stuck at, the head the reviewer approved
// where its approval is of other code, and whether an APPROVE of the head or a REQUEST_CHANGES ends
// it, which they do for every cause but a merge state GitHub will not merge from. For a round no
// review decided, it names why the daemon set aside a review that would otherwise have decided it
// (record.ReviewDecision.Refused), the only thing that says why the round has no decision; for a
// round GitHub will not merge from, the merge state GitHub reported for the head.
type StuckRound struct {
	Cause      string
	Head       string
	Approved   string
	EndsRound  bool
	SetAside   string
	MergeState string
}

// PhaseAssignment is what a started worker is told, as the record of its kind: the issue, its
// title and the phase the worker starts, which the issue record already holds — one role runs
// several phases (the implementer runs implementing and retro), and a resumed session cannot
// otherwise tell a new phase from its last. at is where the worker's work stands (standingPart):
// its facts are fields after the phase, the working copy first of them, and the text of its
// task's block, which the owner of the issue wrote, is the last block of all
// (texts.PhaseAssignmentRecord.TaskText). Each field key of the task is its record's json name
// (texts.PhaseAssignmentRecord, texts.Standing), the one name a prompt or a skill reads it by. An
// issue whose spec is a view on an ancestor's requirements (record.Issue.ViewOf,
// dispatch://INFRA-3320, R4) names that ancestor: the task is built from the record alone, inside
// the transition, so the view fact the last registration of the spec step recorded is what it
// reads, whether a basis or a person's approval opened that step, and no document is read.
//
// The handoff a phase ended with is a Dispatch handoff record on the issue, which the task names
// by its phase word and the version the daemon accepted (decision 9 of dispatch://INFRA-3686's
// plan), whatever was written to the phase since: the commit and the verdict are that version's,
// and the reader's prompt reads it with `dispatch handoff-read`, and the phase's newest version
// too, since a writer may record a correction after the daemon accepted its record
// (dispatch://INFRA-2980). A commit is named whenever the completion reported one: the head the
// planner's, the implementer's, the tester's or the reviewer's record names, and the commit retro
// and the merger stand on. A verdict of one of Legion's roles is always the tester's, since the
// daemon accepts one from no other of them on a phase completion (api/handoff.go,
// VERDICT_ROLE_FORBIDDEN; the implementer's check report is no phase completion and starts
// nobody), so the field names the tester: the reviewer it starts on a pass reads it as the
// tester's report, never as a field of its own completion. A role the deployment defines reports
// a verdict and writes no handoff record, so its report is named by its own fields, the step's
// place (report_step), its role (report_role) and its verdict (report_verdict), with its summary
// in the report_summary block, by that role: the place is that of the step the row's entry was
// raised for (StepPlace). The pull request is named owner/name#n.
//
// move says how the phase was reached (PhaseMove). A worker's backward move names the phase it
// left, and its role's words go in the reason block by that role, whole: Dispatch's own bound
// already holds them, since the move posts them on the issue (backwardReasonRefusal). A review's
// request for changes names the head it reviewed and GitHub's id of the review, and its whole
// body goes in the body block by its author, cut to texts.OneAct where that author is a person and
// whole where it is the reviewer, as the reviewer's own review always went: the id is where a cut
// body is read whole (dispatch://INFRA-3686's R1, "the item's reference"), on the pull request the
// task names, which for a review on a pull request the issue links is that one (PhaseMove.ReviewOn)
// in place of pr. A retry names who retried, with the architect's words in the reason block, and a
// retry of a stuck review round names the round's cause, its head and the review that ends it; for
// a round GitHub will not merge from, the merge state and the head's checks and commit statuses, as
// the review-stuck notice names them. A stopped task started again at its first step names what
// started it (Restarted: RestartedByTodo or RestartedByPlan), and for a later version of the
// owner's plan that version (PlanVersion) and the stopped tasks it changed (StoppedTasks).
//
// A merger started in merging at the head a merge forward left (mergedForwardHead) is told
// the base (merged_forward) and head (landed); its prompt gives its steps. The merger's task
// is built at the move into merging (retro's completion or the last step's pass beside the
// retro), at the release of a parent held before its merge and retro (StartHeldRetro), and
// at the retry of held merging (retryPhase). Each reads pr in its transaction.
//
// The retro of an open issue whose own pull request merged reports an unmet requirement as a defect
// with report_defect, which starts the issue's next change (openMergedFindingsClause). A merge into
// another issue's branch (record.PullRequest.MergedIntoIssueBase) is no merge of the issue, which
// stays in merging and never reaches a next change, so its retro sends an unmet requirement and
// each other defect to the tree's root architect, as a retro after the close does (findingsClause).
// A root architect's topic that cannot be built (rootArchitectTopic) is the task's error.
//
// The task is the work as it was composed, with none of the daemon's decorations of a send: the
// start that sends it ends a testing task of a parent with the base-merge sentence
// (withBaseMergeRun), and a reviewer's with the sentences of its round (namingTheReviewRound).
// So the task a start of a phase keeps as the task its role was given (enter, restart) and the
// task a held start keeps, this task built for the held phase (holdForChildren, retryPhase), carry
// none of them.
func PhaseAssignment(issue record.Issue, at Standing, handoff record.PhaseRow, pr *record.PullRequest, move PhaseMove) (texts.PhaseAssignmentRecord, error) {
	task := texts.PhaseAssignmentRecord{TaskHead: texts.TaskHead{Kind: texts.PhaseAssignment, Issue: issue.Key}, Title: issue.Title,
		Phase: issue.Phase, ViewOf: issue.ViewOf, Standing: at.facts, HandoffCommit: handoff.HandoffCommit, TaskText: at.text}
	if handoff.HandoffRecord != "" {
		task.HandoffPhase, task.HandoffVersion = handoffWord(handoff.Role), handoff.HandoffVersion
	}
	switch {
	case handoff.Verdict == "":
	case claim.IsDeploymentRole(handoff.Role):
		task.ReportStep, task.ReportRole, task.ReportVerdict = handoff.StepPlace, string(handoff.Role), handoff.Verdict
		task.ReportSummary = reportWords(handoff)
	default:
		task.TesterVerdict = handoff.Verdict
	}
	if pr != nil && pr.Number != 0 {
		task.PullRequest = pullRequestRef(*pr)
		task.PullRequestState = string(pr.State)
	}
	if issue.Phase == phase.Retro && record.MergedIntoIssueBranch(pr) {
		topic, err := rootArchitectTopic(issue)
		if err != nil {
			return texts.PhaseAssignmentRecord{}, err
		}
		task.FindingsTo = topic
	}
	if issue.Phase == phase.Merging && pr != nil && mergedForwardHead(*pr) {
		task.MergedForward, task.Landed = pr.MergeForward.Base, pr.HeadSHA
	}
	switch {
	case move.BackFrom != "":
		task.MovedBackFrom = move.BackFrom
		by := move.BackBy
		if by == "" {
			by = phase.RoleFor(move.BackFrom)
		}
		task.Reason = wordsOf(move.Reason, string(by), move.At)
	case move.Review != nil:
		if on := move.ReviewOn; on != nil {
			task.PullRequest, task.PullRequestState = pullRequestRef(*on), string(on.State)
		}
		task.ReviewedHead, task.ReviewID = move.Review.Head, move.Review.ID
		task.Body = rejectionBody(*move.Review)
	case move.Retried != "":
		task.Retried = move.Retried
		task.Reason = wordsOf(move.Reason, "", move.At)
		if stuck := move.Stuck; stuck != nil {
			task.StuckRound, task.Head, task.ReviewedHead, task.SetAside = stuck.Cause, stuck.Head, stuck.Approved, stuck.SetAside
			if stuck.EndsRound {
				task.EndsRound = texts.EndsRound(stuck.Head)
			}
			if stuck.Cause == texts.CauseMergeState && pr != nil {
				tally := tallyChecks(headRuns(*pr), headStatuses(*pr))
				task.MergeState, task.NotPassed, task.Skipped = stuck.MergeState, tally.notPassed, tally.skipped
				task.EachSkippedCheck, task.Neutral = texts.EachSkippedCheck(tally.skipped), tally.neutral
				task.NotPassedStatuses, task.Passed, task.PassedStatuses = tally.notPassedStatuses, &tally.passed, tally.passedStatuses
				task.ListPassed = texts.ListPassed(pr.Repo, pr.Number)
			}
		}
	case move.HeldStart != "":
		task.HeldStart, task.HeldReason, task.HeldWords = move.HeldStart, move.HeldReason, move.HeldWords
		task.HeldRole, task.HeldPosition = move.HeldRole, move.HeldPosition
	case move.Restarted != "":
		task.Restarted, task.PlanVersion, task.StoppedTasks = move.Restarted, move.PlanVersion, move.StoppedTasks
	}
	bound := reasonsBound(reasonsWithText(move.Carried) + reasonsWithText(move.Changing))
	task.CarriedDefects, task.ChangeReasons = changeReasonsOf(move.Carried, bound), changeReasonsOf(move.Changing, bound)
	return task, nil
}

// changeReasonsOf is each of reasons as a phase assignment names it (texts.ChangeReason), its text
// by its author at the time it was reported (reasonAuthor), cut at bound (reasonsBound) with the
// count of the rest; nil for none.
func changeReasonsOf(reasons []record.Defect, bound int) []texts.ChangeReason {
	if len(reasons) == 0 {
		return nil
	}
	named := make([]texts.ChangeReason, 0, len(reasons))
	for _, reason := range reasons {
		item := texts.ChangeReason{ID: reason.ID, Kind: string(reason.Kind), Check: reason.Check}
		if reason.Text != "" {
			words := texts.Carry(reason.Text, bound, false)
			words.By, words.At = reasonAuthor(reason), reason.ReportedAt
			if !words.At.IsZero() {
				words.At = words.At.UTC()
			}
			item.Text = &words
		}
		named = append(named, item)
	}
	return named
}

// reasonAuthor is who wrote what a reason of a next change says: the role that reported a defect,
// who asked for a request (record.RequesterPerson, the controller or an architect), and the daemon
// for a check's or a production check's fail, which no role reports.
func reasonAuthor(reason record.Defect) string {
	if reason.Role == "" {
		return texts.ByDaemon
	}
	return string(reason.Role)
}

// reasonsBound is the bound, in UTF-16 units, of the text of each reason that a text carries,
// where withText of its reasons have a text: texts.OneAct for one, and texts.EachOfSeveral each
// for several. A cut text is whole in the issue's close-wait.md (record.CloseWaitDocumentName),
// under the reason's kind and id.
func reasonsBound(withText int) int {
	if withText > 1 {
		return texts.EachOfSeveral
	}
	return texts.OneAct
}

// reasonsWithText counts the reasons that have a text.
func reasonsWithText(reasons []record.Defect) int {
	n := 0
	for _, reason := range reasons {
		if reason.Text != "" {
			n++
		}
	}
	return n
}

// wordsOf is text as a block carries another author's words whole, by by at at, where the task's
// fields name neither; nil where there are no words.
func wordsOf(text, by string, at time.Time) *texts.Words {
	if text == "" {
		return nil
	}
	if !at.IsZero() {
		at = at.UTC()
	}
	return &texts.Words{Text: text, By: by, At: at}
}

// reportWords is the summary a role the deployment defines gave with its report, as the task's
// report_summary block carries it: by that role, at the time the workflow applied its completion
// (record.PhaseRow.CompletedAt): cut to texts.Summary as a worker's summary is, with the count of
// the rest, where the completion names a handoff record (whose version the task names), and whole
// where it names none; nil where it gave none.
func reportWords(handoff record.PhaseRow) *texts.Words {
	summary := strings.TrimSpace(handoff.Summary)
	if summary == "" {
		return nil
	}
	words := texts.Words{Text: summary}
	if handoff.HandoffRecord != "" {
		words = texts.Carry(summary, texts.Summary, false)
	}
	words.By = string(handoff.Role)
	if !handoff.CompletedAt.IsZero() {
		words.At = handoff.CompletedAt.UTC()
	}
	return &words
}

// rejectionBody is the body of the review that requested changes as the next implementer's task
// carries it: by its author — the reviewer for the review App's, whose review is the reviewer's
// own (DecidesRound), and the login of anyone else, a person with write access — at the time GitHub
// says it was submitted. A person's body is cut to texts.OneAct (texts.Carry), with the count of
// the rest, or the mark that more follows where Envoy's normalizer cut it before the daemon saw it; the
// reviewer's goes whole, as it always did. A decision an older daemon wrote names no author, and
// its body goes whole with none.
func rejectionBody(review record.ReviewDecision) *texts.Words {
	if review.Body == "" && !review.BodyCut {
		return nil
	}
	words := texts.Words{Text: review.Body}
	switch {
	case review.Person:
		words = texts.Carry(review.Body, texts.OneAct, review.BodyCut)
		words.By = review.Author
	case review.Author != "":
		words.By = string(claim.RoleReviewer)
	}
	if !review.SubmittedAt.IsZero() {
		words.At = review.SubmittedAt.UTC()
	}
	return &words
}

// task is PhaseAssignment's record as the started worker reads it, at the standing at.
func task(issue record.Issue, at Standing, handoff record.PhaseRow, pr *record.PullRequest, move PhaseMove) (string, error) {
	rec, err := PhaseAssignment(issue, at, handoff, pr, move)
	if err != nil {
		return "", err
	}
	return taskText(rec), nil
}

// taskText is a task record as its kind renders it (texts.Render). Every record this package
// builds holds what the store and the decoded events gave it, which is valid UTF-8, in the field
// types the renderer takes, so a refusal is a defect of a record type, which this package's tests
// render: it panics naming the type.
func taskText(record any) string {
	text, err := texts.Render(record)
	if err != nil {
		panic(fmt.Sprintf("workflow: the task %T does not render: %v", record, err))
	}
	return text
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

// PhaseResume is what a worker started for a phase already under way is told, at the standing at,
// as the record of its kind: the issue, its title, the phase, the ancestor whose requirements its
// spec is a view on, and where the worker's work stands, as a start's task names them
// (PhaseAssignment), since a worker resumed in a fresh session has no earlier task to read them
// from. No handoff begins that phase — the run that did is over — so the task names the phase,
// which is what a resumed session needs to tell this phase from its last; that the worker carries
// the work on from where it stands is its prompt's (roles/pod.md).
func PhaseResume(issue record.Issue, at Standing) texts.PhaseResumeRecord {
	return texts.PhaseResumeRecord{TaskHead: texts.TaskHead{Kind: texts.PhaseResume, Issue: issue.Key}, Title: issue.Title, Phase: issue.Phase,
		ViewOf: issue.ViewOf, Standing: at.facts, TaskText: at.text, PullRequest: at.pullRequest, PullRequestState: at.pullRequestState}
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
// a session that may have read none of the task that first asked. It reads the phase issue stands
// in and not the role that works it: the architect's phases, admitted and accepting, are not
// testing, so their resume task takes no sentence. A re-admitted tree's promotion
// (StartPromotedWorker) composes the resume task alone (resumeTaskOn) and its start decorates it
// (enter), and the admission pass's hold of a phase whose row holds no task it can keep
// (entryWork) composes it alone too (PhaseResume), which the return decorates once.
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

// resumeTaskFrom is ResumeTask over workers, the issue's phases rows where the caller read them in
// this fact (a ready's, claimReady), nil for none, which the step's reports are written from
// (standingPart), so a ready that composes the resume task reads the rows once.
func (e *Engine) resumeTaskFrom(ctx context.Context, tx pgx.Tx, s TaskScope, workers *stepWorkers) (string, error) {
	work, err := e.resumeTaskOn(ctx, tx, s, workers)
	if err != nil {
		return "", err
	}
	return e.withBaseMergeRun(ctx, tx, s.issue, work)
}

// resumeTaskOn is the resume task of the step of s's task, as it is composed: PhaseResume's record
// as the started worker reads it, with none of a send's decorations (ResumeTask). workers is the
// issue's phases rows where the caller read them, nil for none (standingPart).
func (e *Engine) resumeTaskOn(ctx context.Context, tx pgx.Tx, s TaskScope, workers *stepWorkers) (string, error) {
	at, err := e.standingPart(ctx, tx, s, workers)
	if err != nil {
		return "", err
	}
	return taskText(PhaseResume(s.issue, at)), nil
}

// baseMergeRun is the tester's rule for every round of a parent (dispatch://INFRA-3320 R12 and
// R14): the head is tested merged with the tip of the pull request's base branch once that tip
// carries each needed child's merge, in a checkout of the tester's own that it never pushes, and
// each result is recorded at the head with the base commit it ran on, which the architect accepts
// the parent on.
const baseMergeRun = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// withBaseMergeRun is work, the task composed for a start of a phase worker on issue, as the start
// sends it: with the base-merge sentence (baseMergeRun) on a line of its own after the record,
// where the reviewer's round sentences stand in a reviewer's task (reviewround.Ending), so it joins
// no field and no block of the record, where issue is a parent in testing, and as it stands
// otherwise. A parent is an issue with a Dispatch child of any status in
// the daemon's copy of Dispatch (Store.HasDispatchChildren, one exists query), whether or not it
// ever waited on one: every testing task of a parent asks for the round on the head merged with
// the tip of the pull request's base branch. The copy is read only where issue stands in testing,
// so a start of another phase, the admission pass's send of each owed entry among them, reads
// nothing more.
//
// work carries no copy of the sentence: the sentence is a decoration of a send, the one of the
// daemon's two made here, once, by the raise of a phase worker's entry (enter), the retry of one
// (restart) and the send of the phase's resume task (ResumeTask); the reviewer's round
// sentences are the other, written after it (namingTheReviewRound). It is never part of the task
// the record keeps as the one a role was given (record.PhaseRow.Given) or the task a held start
// keeps (record.ChildrenWait.Task), so a release that changes the sentence finds no copy of an
// earlier one in either. An architect's task takes no sentence: enter calls this for a phase
// worker alone, restart starts no architect, and the phases an architect works, admitted and
// accepting, are not testing.
func (e *Engine) withBaseMergeRun(ctx context.Context, tx pgx.Tx, issue record.Issue, work string) (string, error) {
	if issue.Phase != phase.Testing {
		return work, nil
	}
	parent, err := e.store.HasDispatchChildren(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	if !parent {
		return work, nil
	}
	return work + "\n" + baseMergeRun, nil
}

// HeldNotice is the notice of issue's hold as its architect answers one, with a retry or an
// escalation: the phase it stands at (record.StandsAt), the role that works it, and the hold's reason word. The
// role is the one the hold keeps at that phase (heldStepRole: the issue's running step held there,
// the first in task id order; where its hold is its stopped task's, the step the stop ended, read in
// tx on s from the plan rows, since a stopped task's step is no running step; and where no step
// stands there, the role of that phase). Admission tells a carried root's own architect with it,
// since the hold's first notice was routed in the tree the root was handed over from, where it
// reached an architect above the root unless the root's own architect held its role then; so its
// variant is texts.HoldCarried.
func HeldNotice(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (texts.HeldRecord, error) {
	role, err := heldStepRole(ctx, s, tx, issue)
	return texts.HeldRecord{NoticeHead: texts.NoticeHead{Kind: texts.Held, Issue: issue.Key}, Role: role,
		Phase: record.StandsAt(issue), Hold: texts.HoldCarried, Reason: string(issue.Hold.Reason)}, err
}

// ChildReenteredNotice is the notice the architect above a re-entered child is told, whichever path
// re-enters it: reenterChild for a live tree's reopened child, or admission's
// reenterStrandedChildren for one a reopen declined to re-enter for want of the label until its
// tree's first run made the tree live: its root's promotion, or the admission pass that finds a
// re-admitted tree running first. The child is todo again, and runs again under root.
func ChildReenteredNotice(child, root string) texts.ChildStatusRecord {
	return texts.ChildStatusRecord{NoticeHead: texts.NoticeHead{Kind: texts.ChildStatus, Issue: child}, Change: texts.ChangeTodo, Tree: root}
}

// ChildStartedNotice is the notice the architect above a child is told whenever the child starts
// its first phase (Engine.StartFirstPhase): the child starts first, the first step of its plan
// (planning on today's default steps), under root, and waited is every issue the child's mirror
// row still names, in Dispatch's own order, all of them done by now: the last of them closed,
// which is what freed the child.
//
// Empty, the child's own links say nothing about why it starts, and the notice names none: the
// child reached the front of the waiting line and took a slot. That covers both an issue that
// never named a blocker — which is most of them now that a child waits for a slot like any other
// issue — and one whose blocked-by links a person or the architect took off while it waited,
// which the record cannot tell apart from the first. Naming links that were taken off would be a
// guess, and a fact the architect reads and cannot check is worse than none.
//
// From this start the child's own architect owns it — its decomposition, its children and its
// acceptance — while that architect holds its role (record.OwningArchitect); the architect's
// prompt says what the reader keeps of the child.
//
// A start nobody hears of is the silent state the hold's report exists to remove, so no child
// starts without one. It is the same child-status kind a child's leave and a re-entry are told
// with — the daemon's notice routing starts the walk for one at the child's parent, so it reaches
// the architect above the child — and not phase-finished: no phase of the child ended, it is
// beginning its first.
func ChildStartedNotice(child, root string, first phase.Phase, waited []string) texts.ChildStatusRecord {
	return texts.ChildStatusRecord{NoticeHead: texts.NoticeHead{Kind: texts.ChildStatus, Issue: child}, Change: texts.ChangeStarted,
		Tree: root, Phase: first, WaitedOn: waited}
}

func (e *Engine) lingerAt() time.Time { return e.now().Add(e.cfg.Linger) }
