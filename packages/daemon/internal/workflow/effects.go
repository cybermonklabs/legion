package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PhaseFinished says whether issue's phase is over by its own terminating fact rather than by the
// completion of the agent of its place, so no worker of it is started or resumed for it. Merging's
// fact is the pull request being merged, which it reads by the one statement of that rule
// (record.MergedInMerging, where a pull request the record does not hold is not merged): the merger
// merges, the daemon merges nothing, and a merged root then stands in merging until the rest of its
// tree leaves the workflow (closeMerged), which can be days. Accepting's is its acceptance — the
// owner's sign-off, or the verdict of the fresh agent of acceptance — which moves the issue on in
// the transaction that records it, so an issue standing in accepting is always still waiting for
// it; every other phase ends with the completion of the agent of its place, the owner's report of a
// step of its own among them, which moves the issue too. A recorded completion answers nothing
// here: the merger's is recorded and moves no issue. The pull request's state is all it reads, so
// it reads the row alone (record.Store.PullRequestRow).
func PhaseFinished(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.Phase != phase.Merging {
		return false, nil
	}
	pr, err := store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	return finishedBy(issue, pr), nil
}

// finishedBy is PhaseFinished's rule over the issue's pull request as its caller read it, nil for
// none, so a caller that read the pull requests of many issues in one query
// (record.Store.PullRequestsOf, the merge holds' mergeHoldsChanged) judges each by the same rule
// with no read of its own. The rule is merging's one statement (record.MergedInMerging).
func finishedBy(issue record.Issue, pr *record.PullRequest) bool {
	return record.MergedInMerging(pr, issue.Phase)
}

// RoleFor is phase.RoleFor, which decides the role of each phase of today's line (the role that
// works a task's place is the issue's, record.Issue.PlaceRole, which record.Issue.RoleAt reads;
// dispatch://INFRA-2800 moved phase.RoleFor there, because the state projection reads it and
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
// Until then this name has callers of its own: in this package one test (checks_red_test.go),
// since every reader of the engine reads the role with the issue (record.Issue.RoleAt) or with
// the walk (Walk.RoleAt); and outside it test code. Each reads the same table as a caller of
// phase.RoleFor, since that is the one definition and this forwards to it.
func RoleFor(p phase.Phase) claim.Role {
	return phase.RoleFor(p)
}

func (e *Engine) phaseFinished(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	return PhaseFinished(ctx, e.store, tx, issue)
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
// of the worker of issue's open phase (OpenRoleOf), on an issue at work in a tree that does
// not linger, up and between turns, in no update round, holding no task it still works, with no
// acting stop and no queued start and recorded in root's tree. Ready and idle are both a process
// waiting to be prompted; the role, not the state, tells a fault from health. The last three
// terms are StartFor's, read the other way, so no claim a start of the daemon's is already on
// its way to is named. Admission's repair of a role behind its entry (admit's owedEntryRoles)
// can name the same claim when it is behind the entry its phases row names, and both then send
// that entry's work (repairSilence, SendOwedEntry); whichever writes first leaves a queued start
// the other's rule reads and passes over. BackgroundStalledWorker stands on it too, so the two
// rules agree on which claim they are about.
func unpromptedPhaseWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, run record.RoleRun) bool {
	if run.Claim == nil {
		return false
	}
	if working := OpenRoleOf(issue); working == "" || working != role {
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

// PhaseWorkerOwedTurn is whether role's worker of issue's phase is still owed a turn, the half of
// a silence only the store can answer: false for a phase its terminating fact has met
// (PhaseFinished) and for a role whose completion of this phase entry the workflow accepted (the
// phase row's CompletedAt, which the next phase's start clears in clearHandoff). The row is the
// role's row now (record.PhaseRowOf), the row of the step with the highest entry, since a
// role that stands at two steps has a row for each and its worker is owed the turn of the one it
// works. It answers that row too, an empty row naming the issue and role where the record holds
// none, so the silence repair reads it once.
func PhaseWorkerOwedTurn(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (record.PhaseRow, bool, error) {
	finished, err := PhaseFinished(ctx, store, tx, issue)
	if err != nil || finished {
		return record.PhaseRow{}, false, err
	}
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	row := record.PhaseRowOf(rows, role)
	row.Issue, row.Role = issue.Key, role
	return row, row.CompletedAt.IsZero(), nil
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

// queuedRow is the one place this package builds an outbox row (record.NewOutboxRow), so it is the
// one place every task the daemon queues for a worker passes, whichever path composed it: the rows
// enqueue and enqueueAt write (a wake's start among them, wakeRow, and a ready worker's catch-up,
// readyWorkerTask), the start of a phase worker (startOrOwe, which every start Engine.started
// builds comes through) and a root architect's start that claims the decisions it names
// (EnqueueNaming). It is where a task takes what every task of its worker must name: the
// daemon's two sentences of the reviewer's review round (namingTheReviewRound), always the last
// two of each task of the reviewer, in each phase, and for a review step of a role of the
// deployment its sentence of the commit, so a kind of task added later cannot be queued without
// them.
//
// Only a start of the reviewer or of a role of the deployment (NamesTheRound) that carries a task
// and does not hold the sentences already is named, so no other row reads the record for them. It
// is named through RoundTask, which says what it reads, and then carries the typed fact that its
// task ends with the daemon's sentences (record.SuperviseRequest.RoundNamed), which the claim's
// send reads, so it adds none.
// A start whose task is the stored task of its entry - the start of the transition that raised
// the entry, whose task enter stored through namingTheReviewRound in the same transaction, the
// promoted worker's and the owed entry's - comes with that fact already, and is queued as it is
// before any read: it holds the sentences already. That is a fact the start carries and never a
// reading of the task's text, which can quote either sentence, a retry's reason among it.
func queuedRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload, at time.Time) (record.OutboxRow, error) {
	start, ok := payload.(record.SuperviseRequest)
	if !ok || start.Op != "start" || start.Task == "" || !NamesTheRound(start.Role) || start.RoundNamed {
		return record.NewOutboxRow(issue, payload, at)
	}
	named, err := RoundTask(ctx, tx, store, issue, start.Role, start.Claim, start.Task)
	if err != nil {
		return record.OutboxRow{}, err
	}
	start.Task, start.RoundNamed = named, true
	return record.NewOutboxRow(issue, start, at)
}

// RoundTask is task as role, the reviewer or a role of the deployment (NamesTheRound), is given
// it now on issue by agent, the claim its start reaches: task followed by the daemon's sentences
// of its review round (namingTheReviewRound), read from the phase the issue stands in and, as tx
// holds them, the issue's phases rows and among them the row of role that agent ran last
// (record.AgentsRowOf), its commit and entry at the moment the task is named. The queue names each
// such start it queues through it (queuedRow), and the daemon's start executor names such a start
// queued for news alone through it, which carries no task for the queue to name and is composed
// only when it runs (the daemon's newsForStart).
func RoundTask(ctx context.Context, tx pgx.Tx, store record.Store, issue string, role claim.Role, agent claim.Token, task string) (string, error) {
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	// An issue the record does not hold stands in no phase and holds no row, so the task names
	// neither a commit nor an entry.
	var standsIn phase.Phase
	var row record.PhaseRow
	var rows []record.PhaseRow
	if standing != nil {
		if rows, err = store.Phases(ctx, tx, issue); err != nil {
			return "", err
		}
		standsIn, row = standing.Phase, record.AgentsRowOf(rows, role, agent)
	}
	return namingTheReviewRound(task, role, standsIn, row, rows), nil
}

// status queues the Dispatch write for a status the workflow has just given issue. reason is the
// text the write posts on the issue before the status lands (record.StatusWrite.Reason), which
// transition gives only for a move nothing else on Dispatch explains (moveReason), and is empty
// for every other write. A move that writes no status, since its target phase shares the status
// the issue already shows (implementing back to planning, both in_progress; accepting back to
// reviewing; merging back to retro) or has none, still posts its reason, as a message of its own:
// carried only on a status row, the reason would reach no issue, which would then show nothing of
// the move at all. A status that reads as out of the workflow is the daemon's own close — the
// done a merge writes, or the end of the retro of an issue with no pull request — and it goes as a
// close row, fenced on the run it ends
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
// requester to: at step the role the deployment or the issue's plan defines) and that role's own words, or that it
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
// (moveReason), and Dispatch refuses a body past the bounds it publishes, or one that holds a
// decision block, on every attempt: refused at the post, the reason would reach no issue and the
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
		return "BACKWARD_REASON_DECISION_BLOCK", fmt.Sprintf("the reason holds a decision block, and the move posts the reason on the issue as a message, where nobody can answer one: %s; the move was not applied, so ask again with a reason that states what is wrong rather than asking a question", over)
	}
	return "BACKWARD_REASON_TOO_LONG", fmt.Sprintf("the reason makes a message Dispatch refuses: %s; the move was not applied, so ask again with a shorter reason", over)
}

// notice tells the architect that owns the issue, and an owner-step the issue's own architect alone
// (the outbox routes each: internal/daemon's noticeArchitect); a notice of no kind (noticeFor's,
// for a move that tells it nothing) enqueues nothing.
func (e *Engine) notice(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice) error {
	if notice.Kind == "" {
		return nil
	}
	return e.enqueue(ctx, tx, issue, notice)
}

// noticeWithController tells the architect that owns the issue and, in an outbox row of its own,
// the project's controller: the two publishes retry apart, so a controller's role topic that keeps failing never sends
// the architect the same notice again. Two notices are told this way, each one the controller acts
// on: the architect's escalation of a hold, which hands the held issue to the controller, and the
// tree architect's own failed claim while its root is not done, since every notice of the tree
// that no child's own architect takes reaches that architect (retryOrEscalate, claimFailed).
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
// Dispatch handoff record it named, its verdict and summary, and the review round's decision,
// which ends with the round — keeping its claim, the record it last named (LastHandoff) and the
// review rounds, when a transition starts it on a new phase. A role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect's own row holds no handoff, so it has none to
// clear: a step of its own that it reports with complete_step is recorded on the row of that step's
// role (api's complete_step), and its own row holds only the entry it was handed work on
// (EnterArchitect), which no move between phases clears. w is the walk of issue's run as the
// caller holds it (phaseRowOn).
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return nil
	}
	return e.store.PutPhase(ctx, tx, phaseHandoff{}.onto(row))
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

// suspend stops role's worker on issue, for reason, which the suspended claim logs.
func (e *Engine) suspend(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, reason string) error {
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "suspend", Tree: issue.Tree, Role: role, Generation: issue.Generation, Reason: reason})
}

// testerVerdictLabel labels the tester's verdict a started worker's task carries. The reviewer's
// prompt names it as the tester's result rather than its own (prompts/go/reviewer.md).
const testerVerdictLabel = "Tester's verdict"

// start starts what a move of issue into the phase it now stands in starts, from being the phase
// the move left. Its callers are the transition, the return out of awaiting_children
// (ReturnFromChildren), a task started again (restartTask), and a held retro (StartHeldRetro), so a
// move into a phase starts the same things whichever makes it: a held accepting whose pull request
// merged during the wait goes back on today's path into accepting (dispatch://INFRA-3320 R12).
//
// A phase worker, role, is started on work, the task composed for it, in a start stamped with that
// phase and with the entry it raises for that role (enter), which keeps work as the task the role
// was given for that entry and answers the text the worker is sent: work with the daemon's
// decorations of a send, the base-merge sentence of a testing task of a parent and the reviewer's
// round sentences. Its start carries one mark, that what it sends is the task enter stored
// (startMarks.stored), and no other, a fresh session among them: the operator's `legion claims
// retry --fresh-session` reaches a retry of a held phase (restart) and never a transition's start.
// from is the phase the move into that phase left, which enter writes on the row beside the entry,
// and movedBack whether that move was a move back to an earlier phase, which is written beside it
// and is the caller's to read: the issue record already names the phase it moved into by the time
// a start is made. A phase with no worker starts nobody.
//
// Who the agent is, start reads from the walk at the issue's place, whatever role its caller
// passes. Where that agent is the owner of the task (Walk.OwnerAt: a step of the key owner, or a
// retro the owner does), no worker starts: the owner's step starts (startOwnersStep), and the owner
// is told. For a run with no plan rows, accepting is the architect's own step: its run's start is
// recorded under the architect that runs it (startStandingStep), and the reviewer's phase-finished
// tells it, as it always has. Admitted is the architect's too, and starts nobody: admission starts
// a root's architect with its tree, and a child's own starts with the child's first phase
// (StartFirstPhase).
//
// Every phase start of a child, the move into accepting among them, first starts the child's own
// architect again when its claim has failed (reviveArchitect). In the workflow one other place
// starts it again: its failure, where the child stands at a place only that architect ends
// (restartFailedOwner); no phase start comes there until that architect reports its step. The
// transitions and the return out of awaiting_children (ReturnFromChildren) are the phase starts.
// Outside the workflow, a re-admission brings a mid-phase child's failed architect back with the
// member's other roles (admit's startMidPhaseMembers), and so does an operator's retry. A restart
// of a held phase (restart), a promoted start (StartPromotedWorker), an owed entry (SendOwedEntry)
// and a resume task each hand a role the work of a phase the issue already stands in, and the
// owed-entry sweep runs every minute, so none of them revives the architect.
//
// told composes the start's task from where the work stands (standingPart), which start reads only
// for an agent it starts or tells: a phase that starts nobody is told no task, and done, which
// holds no place in the line of an issue's plan, has no standing to name. w is the walk of issue's
// run as its caller read it, after any move of its task (moveTask), which the standing and the
// entry read in place of a read of their own: a transition reads its walk once.
func (e *Engine) start(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role, told func(Standing) string,
	from phase.Phase, movedBack bool,
) error {
	if role == "" {
		return nil
	}
	if err := e.reviveArchitect(ctx, tx, issue); err != nil {
		return err
	}
	if w.OwnerAt(w.Place) {
		return e.startOwnersStep(ctx, tx, issue, w, told, from, movedBack)
	}
	if role == claim.RoleArchitect {
		return e.startStandingStep(ctx, tx, issue, w)
	}
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	in, err := e.enter(ctx, tx, issue, &w, role, told(at), from, movedBack, nil)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, issue, role, in.to, in.task, in.entry, startMarks{stored: true, walk: &w})
}

// startOwnersStep starts the step or the retro at w.Place, whose agent is the owner of the task: it
// raises the entry on the phases row of the place's role, under the owner's claim, with the task a
// worker of that place would be sent, the round's sentences of a review step among it, and writes
// the run's one start record, which tells the owner that task (enter, whose step token is the
// owner's, Engine.ownerAgent, and startStep, the one place an owner's run is told). No claim
// starts. The place's role is its worker's (record.PlaceWorker): the step's own role at a step, the
// owner's acceptance among them, so its row and its record name the step the owner does; at the
// retro the role of the retro, the implementer for the owner's. Its two callers are every start of
// a run of the owner's: start, for a transition, a task started again, a held retro and a return
// out of awaiting_children, and StartStepRecord, for a re-admission's promotion, with the phase's
// resume task.
func (e *Engine) startOwnersStep(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, told func(Standing) string,
	from phase.Phase, movedBack bool,
) error {
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	worker, _ := w.workerAt(w.Place)
	role := worker.Role
	_, err = e.enter(ctx, tx, issue, &w, role, told(at), from, movedBack, nil)
	return err
}

// tellOwner queues the one notice owner-step of step, a step or a retro the owner of issue's task
// does (standing.owner), to the owner (record.OwnerStepNotice): the step's role ("" for the retro,
// which is no step of the plan), the phase the issue stands in, task, the text the owner is told
// to work, and the run it tells — the step's place and starts, the count of starts that began its
// run, as its caller read it (record.Notice.OwnerStep) — which the daemon's executor holds the
// notice to, so a notice of a run that ended is never delivered. It is the one writer of the
// notice. The start of every run of the owner's tells through it (startStep), and so do the retry
// of the owner's step, which starts no run (restart), and the telling again of a step no turn
// heard (tellOwedStep).
func (e *Engine) tellOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, starts int64, task string) error {
	role := claim.Role(step.role)
	if step.place.Kind == record.PlaceRetro {
		role = ""
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.OwnerStepNotice, Role: role, Phase: issue.Phase, Reason: task,
		OwnerStep: new(stepRun(step.place, starts))})
}

// stepRun is the run of place begun by its count of starts, as an owner-step notice names it
// (record.Notice.OwnerStep): what the executor holds the notice to, and what an owner-step still
// queued is read against (record.Store.OwnerStepPending).
func stepRun(place record.StepPlace, starts int64) record.NoticeStep {
	return record.NoticeStep{Task: place.Task, Kind: place.Kind, Place: place.Place, Starts: starts}
}

// startStandingStep starts the step issue stands in on w, the walk of its run (standingStep),
// under the agent that step names (startNamedStep), and nothing where it stands in no step: the
// start of a step no phase worker's start begins, accepting's (start) and a merge GitHub has
// already made (transition).
func (e *Engine) startStandingStep(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) error {
	step, ok := standingStep(w, issue)
	if !ok {
		return nil
	}
	return e.startNamedStep(ctx, tx, issue, step)
}

// reviveArchitect queues the start of the architect of issue, a child, when the store records its
// claim failed and holds no start of it queued that the outbox will act on: a failed sub-architect
// starts again at its child's next phase start (dispatch://INFRA-3915 R2). One that failed while
// its child stands at a place only it ends, which no phase start follows, is started again at its
// failure, at most OwnerRestarts times in the step's run (restartFailedOwner). After that the
// operator's retry or the controller's fresh_session starts it, and the stranded list names it.
// Until it runs again its child's notices go to the architect above it (record.OwningArchitect),
// all but an owner-step, which goes to that architect alone (record.OwnerClaim). It is told that
// step again when it runs again, where no owner-step of the step's open run is still queued and
// its session has not had one (claimReady's owedOwnersStep and toldThisSession). The
// outbox's start retries a failed claim with fresh budgets (supervise.RequestRetry), in the
// session it recorded, or a new one once supervise's Machine.forgetSession has dropped it. This
// start asks for no new session itself. A tree root's architect is admission's, started with its
// tree, so a root revives nothing here.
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
// no claim token. reviveArchitect and ownArchitectStarting read it.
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
	run, err := e.store.RoleRun(ctx, tx, token, issue.Key, claim.RoleArchitect, issue.Generation)
	return run, err == nil, err
}

// architectStartQueued is whether run, a child's own architect's, holds a queued start the outbox
// will act on for the child standing in current: one of no phase, as a phase start queues
// (childArchitectStart), or of current, as a re-admission brings a mid-phase child's architect
// back (admit's startMidPhaseMembers). The outbox finishes, without acting, a start of a phase the
// issue has left, so a start of another phase does not count. It is queuedStartActs with no stop
// weighed against it (a stop of 0, which every row's id is above): every such start counts,
// whatever stop is queued beside it.
func architectStartQueued(run record.RoleRun, current phase.Phase) bool {
	return queuedStartActs(run, 0, "") || queuedStartActs(run, 0, current)
}

// childArchitectStart is the plain start of a child's own architect, issue's, with no phase, task,
// entry, slot mark or kept decisions: its catch-up at its launch's ready is its first instruction
// (claimReady). A root architect's start carries the task its record derives and the entry it
// raises (StartArchitect); a child's architect is handed no entry, and the rule that closes the
// difference between an architect's owed and held work reaches a tree's root alone
// (ArchitectAtWork). The child's first phase start queues it (gateOpened), and so do its next
// phase start while the claim has failed (reviveArchitect) and the failure of the claim while the
// child stands at a place only that architect ends (restartFailedOwner).
func childArchitectStart(issue record.Issue) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation}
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
// (record.SuperviseRequest's FreshSession). The start reaches the claim and the agent of the step
// the issue stands at (stepReach), as the entry that raised the number named them, so a claim whose
// session is another agent's starts that step's agent in a session of its own here too.
//
// The start is marked a resend (record.SuperviseRequest.ResendEntry), because it hands the role
// the work of the entry its row already names: a claim that confirmed that entry's last task and
// whose turn then ended holds that entry as its given one and no pending delivery, so the entry
// test alone would decline the retry's task and relaunch the worker with no prompt
// (supervise.Machine.queue). Its task is told as start's is, from the standing it reads only for
// a worker it starts.
//
// The architect's phase starts nobody, except where the issue stands at a step or a retro the
// owner does (the role the caller reads there, record.Issue.RoleAt, is the architect): there the
// retry tells the owner its step again, with the retry's task, as a worker is sent its task again,
// and starts no run (tellOwner). It tells nothing while an owner-step of the step's open run still
// waits in the outbox (record.Store.OwnerStepPending, the check owedOwnersStep reads): a retry
// starts no run, so a second would tell the owner its step twice; one of another run holds back
// nothing, since the executor finishes it undelivered. The operator's
// retry of the owner's claim (`legion claims retry`) reaches it through restartPhase, after the
// route relaunched the claim through its machine (api's retryStart), and it gives the owner every
// restart of the step's run again (record.Store.ResetOwnerRestarts), whether or not it tells the
// step: a retry is a person's move, and the daemon starts the owner again after a later failure as
// it did after the first (restartFailedOwner).
//
// It is marked decided as well (record.SuperviseRequest.Decided), the one phase worker's start
// that is: every road into it is a person's or the issue's architect's own request — the
// architect's retry_or_escalate, the operator's `legion claims retry` of a phase worker
// (intake.RestartPhase or the held phase's retry), a person's todo on a held root
// (releaseHeldRoot). So it is the one start of a phase worker that launches again the agent of a
// claim held for OpenAI's cyber-policy refusal, which it starts in a new session whether or not
// freshSession asks for one (supervise's freshSession), since the recorded session would send the
// refused content to OpenAI again. The other start so marked is a promoted root's architect's
// (StartPromotedArchitect).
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
func (e *Engine) restart(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, told func(Standing) string, freshSession bool) error {
	if role == "" {
		return nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	if role == claim.RoleArchitect {
		step, ok := standingStep(w, issue)
		if !ok || !step.owner {
			return nil
		}
		if err := e.store.ResetOwnerRestarts(ctx, tx, issue.Key, step.place); err != nil {
			return err
		}
		at, err := e.standingPart(ctx, tx, issue, w)
		if err != nil {
			return err
		}
		run, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
		if err != nil {
			return err
		}
		if pending, err := e.store.OwnerStepPending(ctx, tx, issue.Key, stepRun(step.place, run.Starts)); err != nil || pending {
			return err
		}
		return e.tellOwner(ctx, tx, issue, step, run.Starts, told(at))
	}
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	work := told(at)
	row.Given = record.GivenTask{Task: work, Entry: row.Entry, Generation: issue.Generation}
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return err
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, work)
	if err != nil {
		return err
	}
	to, err := e.stepReach(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, issue, role, to, sent, row.Entry, startMarks{resend: true, decided: true, freshSession: freshSession, walk: &w})
}

// SendOwedEntry sends role the work the entry of its phases row names, at that entry, for token,
// a claim that is behind it. row is that row, read by the caller: the admission pass weighs the
// claim against the entry it names and hands both here, so the row the rule was weighed against is
// the row whose work is sent, to the claim it was weighed for, and the rows are read once (admit's
// owedEntryRoles).
//
// The row's EntryTask is that work: the text the transition composed and wrote in the same
// transaction as the number it raised (enter), so it is sent as it stands, but for its working
// copy line, which every send of a worker's task writes again for the repository the process it
// goes to works (WorkingCopyAtSend).
//
// A row carrying no task is sent the phase's resume task instead (ResumeTask), which says to
// carry the work on rather than beginning it. Two rows are in that state: one the upgrade to the
// entry left with no task, since the release before it recorded none, and one a re-admission
// reset (Engine.ClearGeneration).
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry.
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token, row record.PhaseRow) error {
	if err := e.sendOwedEntry(ctx, tx, issue, role, token, row, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, issue, role)
}

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's resume by rule and of
// the cutover's repair of a merger the `awaiting_merge` cutover left released (resume.go's
// startSuspendedOwner) and the silence repair (silence.go's repairSilence) share, with the marks
// of the door the start comes through (startMarks). A mark names that door and not the task's
// text, so what a claim behind its entry is sent is composed in one place however the start is
// made, and the boot's resume of a claim the daemon suspended goes on telling the outbox whose
// launch budget is at risk.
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
// token is the claim the rule weighed against row, and the start acts on it (record.SuperviseRequest.Claim).
// The start names the agent of the step the issue stands at on the walk it reads where token is that
// step's claim (claimReach), as the entry that raised the number named it (enter): the entry's own
// start can have finished without acting, and the claim it sends the work to may still hold another
// agent's session.
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token, row record.PhaseRow,
	marks startMarks) error {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	marks.stored = row.EntryTask != ""
	marks.reasserts = true
	marks.walk = &w
	work := row.EntryTask
	if work == "" {
		if work, err = e.sentResumeTaskOn(ctx, tx, issue, w); err != nil {
			return err
		}
	}
	to, err := e.claimReach(ctx, tx, issue, w, role, token)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, issue, role, to, work, row.Entry, marks)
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
// hold is the phase's resume task at the standing at (resumeText), as is the hold of a row a
// generation's clear left with no task, which a claim behind its entry is sent too
// (sendOwedEntry). The resume task is composed with no base-merge sentence.
func entryWork(issue record.Issue, row record.PhaseRow, at Standing) string {
	if given, ok := row.GivenFor(issue.Generation); ok {
		return given
	}
	if row.EntryTask != "" && row.Role != claim.RoleReviewer {
		return row.EntryTask
	}
	return resumeText(issue, at)
}

// StartPromotedWorker starts the phase worker of a mid-phase member a re-admitted tree's first run
// brings back — its promotion, or the admission pass that finds the tree running when its design
// gate opened first (admit's startMidPhaseMembers, returnMembersOfRunningTrees) — on the resume
// task of the phase it stands in (resumeTaskOn), on the one walk of its run it reads for that task
// and the entry it raises, which the start ends, for the tester of a parent, with the sentence that
// asks it to test the head merged with its base's tip (enter). Both are the promotion's start
// here: the pass's return is the one the promotion would have made.
//
// It raises the entry, where the promotion's other role starts raise none: the promotion is
// handing that role its work again, and the re-admission cleared the task its entry named with
// the rest of the generation (Engine.ClearTreeGeneration), so the entry the record now
// holds names work nothing would send. The start is marked a resume task, so the outbox still
// hands no second prompt to a claim that holds its phase's task
// (record.SuperviseRequest.ResumeTask), and it sends the task enter stored (startMarks.stored).
// The entry it raises is of no move back: the promotion hands the role the phase it already
// stands in, and moves the issue nowhere.
//
// R9 holds this start as it holds other starts of planning through accepting. It returns held
// when the issue moved to awaiting_children without launching a worker or raising an entry.
// carriedSlot is k12's exemption whole (holdPromotedStart): a root that came to the promotion in
// implementing, holding a slot and the hand-over mark record.QueuedRoot reads.
func (e *Engine) StartPromotedWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, carriedSlot bool) (held bool, err error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	task, err := e.resumeTaskOn(ctx, tx, issue, w)
	if err != nil {
		return false, err
	}
	if held, err := e.holdPromotedStart(ctx, tx, issue, w, role, task, carriedSlot); err != nil || held {
		return held, err
	}
	in, err := e.enter(ctx, tx, issue, &w, role, task, "", false, nil)
	if err != nil {
		return false, err
	}
	return false, e.started(ctx, tx, issue, role, in.to, in.task, in.entry, startMarks{resumeTask: true, stored: true, walk: &w})
}

// startMarks are the marks a start's request carries beside its entry, which tell the outbox and
// the claim's machine how to read that entry and that task, and how to start the claim
// (record.SuperviseRequest), and the one mark the record reads instead, whether the start is news
// of its issue. The zero value marks none of them, which is a start of the work of an entry the
// claim is behind, resuming the session the claim records, and news of the issue.
type startMarks struct {
	// resend says the start hands the role the work of the entry its phases row already names
	// rather than a new entry, so the claim's given entry does not decline the task
	// (record.SuperviseRequest.ResendEntry). The held phase's retry sets it (restart), because
	// the claim it reaches may hold that very entry as its given one; sendOwedEntry sends the
	// entry its row names too and sets it not, because the claim it reaches is behind that entry
	// and the entry test passes the task on its own. It is the entry fence's mark alone, and says
	// nothing of who asked for the start (decided).
	resend bool
	// decided says a person or the issue's architect asked for the start
	// (record.SuperviseRequest.Decided), which makes it a start that launches again the agent of a
	// claim held for OpenAI's cyber-policy refusal (supervise.RequestRetry.Decided). Of the phase
	// workers' starts, restart alone sets it, the held phase's retry, which every such request
	// comes through; no start the daemon makes by itself may, or it would send the refused content
	// to OpenAI again.
	decided bool
	// resumeTask says the task is the phase's resume task (ResumeTask), so a claim that
	// already holds a task of this generation and phase is given it once it is ready and the
	// start delivers none (record.SuperviseRequest.ResumeTask). The promotion's start of a
	// mid-phase worker sets it (StartPromotedWorker), and so do the boot's resume, the cutover's
	// repair and the silence repair of a claim level with the entry its phases row names
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence).
	resumeTask bool
	// stored says the task is the stored task of the entry the start carries
	// (record.PhaseRow.EntryTask), sent as enter stored it, so the queue adds no sentence of the
	// reviewer's round to it (record.SuperviseRequest.RoundNamed, queuedRow): it holds them
	// already, word for word as the record does. The three starts that send that text set it: a
	// transition's start and the promotion's start of a mid-phase worker, each sending what enter
	// answers (start, StartPromotedWorker), and the send of an owed entry whose row stores a task
	// (sendOwedEntry). A task composed for the start is given the sentences whatever its text holds.
	// Only the tasks of the reviewer and of a role of the deployment hold them (NamesTheRound), so
	// only their starts carry the fact the mark makes (started): the stored task of any other role
	// names no review round.
	stored bool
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
	// refusedPod is the uid of the issue pod whose refusal of the claim's launch queued the start
	// (record.SuperviseRequest.RefusedPod), which the send of an owed entry queueRefusedStart makes
	// sets. Every other door leaves it empty.
	refusedPod string
	// walk is the walk of the issue's run the caller read for this start, which leaveSession reads
	// the step from rather than reading the plan again; nil where the caller read none.
	walk *Walk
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
}

// started enqueues the start each of its six callers makes, each of which has held role to one
// that works a phase and composed the task itself, at the entry that task is of — 0 for a
// resume that hands the role no new work, which is the boot's resume, the cutover's repair and
// the silence repair of a claim level with the entry its phases row names (startSuspendedOwner,
// which booted and cutoverMergerRepair share, and repairSilence) — and each of which names its
// own marks. It is the one place a start of a phase worker is built, so a reader
// asking what such a row carries reads this request and no other, and a field added here
// reaches every one of those starts. It goes through startOrOwe, so the worker comes back on
// the one row that carries its new task, and that row waits for the issue's admission slot where
// the phase it starts holds one: a transition's start into a phase that keeps one (every phase but
// accepting, retro and merging, record.PhaseKeepsSlot) puts a worker to work on the change, which
// is exactly what the cap counts. The issue carries the phase the transition wrote on it, so the
// rule reads the phase the start is for. Whether the
// start is news of its issue is marks.reasserts, handed on as the movement startOrOwe marks or
// leaves unmarked.
//
// One of the six is called from outside the engine's own transitions: sendOwedEntry, which
// admission calls through SendOwedEntry for the claims it sweeps and for the slot it repairs
// (admit's owedEntryRoles and resumeSlottedWorkers), which readyWorkerTask calls for a worker
// whose agent has just reported ready while its claim stands below the entry its phases row
// names (catch_up.go), which the boot's resume by rule and the cutover's repair call for a
// suspended claim standing below it (startSuspendedOwner, for booted's claims and for the
// released mergers of cutoverMergerRepair), and which the silence repair calls for a silent claim
// standing below it (repairSilence). A ready worker level with that row is given the phase's
// resume task instead, and that one start is enqueued directly rather than built here, for the
// reason StartOrOwe's own comment gives.
//
// to is whom the start reaches (reach), which each caller holds: the claim the start is queued for
// (record.SuperviseRequest.Claim) and the agent it runs on that claim (record.SuperviseRequest.Agent).
// The claim is the claim of the step's agent its entry writes on the role's phases row
// (stepReach), or the claim a rule weighed against that row (claimReach, and the resume task's
// starts). The outbox acts on that claim and fences the start on its entry (record.StartLeft), so a start
// the task has left since finishes, or reaches the claim it was queued for, and never the claim
// the role's row names by then. The claim is empty only for an issue whose key names no claims
// (recordsSteps), whose start the outbox gives its role's worker.
func (e *Engine) started(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, to reach, task string, entry int64,
	marks startMarks) error {
	move := newsOfTheIssue
	if marks.reasserts {
		move = reassertion
	}
	leave, err := e.leaveSession(ctx, tx, issue, role, marks.walk)
	if err != nil {
		return err
	}
	return startOrOwe(ctx, tx, e.store, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: to.claim, Task: task,
		Generation: issue.Generation, Phase: issue.Phase, Entry: entry, ResendEntry: marks.resend, Decided: marks.decided,
		ResumeTask: marks.resumeTask, RoundNamed: marks.stored && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, Agent: to.agent, RefusedPod: marks.refusedPod, LeaveSession: leave}, e.now(), move)
}

// leaveSession is the session a start of role's worker leaves (record.PlanStep.LeaveSession): the
// one the stored step the issue stands at names, where that step is role's, and "" for every
// other start. It reads the step from w, the walk its caller read, and reads the walk itself only
// where the caller read none.
func (e *Engine) leaveSession(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, w *Walk) (string, error) {
	if !recordsSteps(issue) {
		return "", nil
	}
	if w == nil {
		read, err := e.walk(ctx, tx, issue)
		if err != nil {
			return "", err
		}
		w = &read
	}
	place, ok := w.placeIn(record.StandsAt(issue))
	if !ok {
		return "", nil
	}
	if step, ok := w.stepAt(place); ok && step.Role == string(role) {
		return step.LeaveSession, nil
	}
	return "", nil
}

// reach is whom a start of a phase worker reaches, the one rule that decides both the claim a start
// acts on and the session it runs in. claim is the claim the start was queued for
// (record.SuperviseRequest.Claim): the outbox acts on it, and judges whether the start still stands
// on it alone (record.StartLeft), before it runs and again under the claim's lock. agent is the
// agent the start runs on that claim (record.SuperviseRequest.Agent, plan.AgentID), always an
// agent whose claim is claim, or "": it decides only which session a start that stands runs in, a
// new one where the claim records another agent's session (supervise.Claim.SessionAgent), and the
// one the claim holds where agent is "" or the claim records none (supervise.Machine.TakeSessionFor).
// Both are read from one step (stepReach), so a start never names one step's claim and another
// step's agent.
type reach struct {
	claim claim.Token
	agent plan.AgentID
}

// stepReach is whom a start of role on issue reaches, read on w, issue's walk, from the one step
// issue stands in: the claim of that step's agent (stepToken, read in tx, which names the owner's
// agent at a place the owner works), which the step's entry writes on the role's phases row
// (enter), and that agent (Walk.agentIDAt, none where the owner works the place), both at the place
// w's task holds while issue stands where it does (Walk.placeIn), as walkToken reads it. Where the
// walk holds no place for where issue stands, placeIn gives the zero place, at which the walk holds
// no step, so the claim is role's own token and the agent is none; an issue whose key names no
// claims (recordsSteps) has neither.
func (e *Engine) stepReach(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (reach, error) {
	if !recordsSteps(issue) {
		return reach{}, nil
	}
	at := record.StandsAt(issue)
	place, _ := w.placeIn(at)
	token, err := e.stepToken(ctx, tx, issue, w, place, at, role)
	if err != nil {
		return reach{}, err
	}
	return reach{claim: token, agent: w.agentIDAt(place)}, nil
}

// claimReach is whom a start for token reaches, a claim a rule weighed against role's phases row
// rather than read from the step (sendOwedEntry): token, and the agent of the step issue stands in
// on w where token is that step's claim (stepReach). Where it is not, the plan in force names no
// agent of token at that step, so the start names none and token resumes the session it holds:
// naming that step's agent would start another claim's agent in a new session on token.
func (e *Engine) claimReach(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role, token claim.Token) (reach, error) {
	at, err := e.stepReach(ctx, tx, issue, w, role)
	if err != nil || at.claim != token {
		return reach{claim: token}, err
	}
	return at, nil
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
// A start whose phase holds one of the cap's slots is marked for it, and the outbox holds such
// a row unclaimable while the issue holds no slot (store.go's outboxInOrder). The cap counts
// the issues the daemon has started whose work is still to do, each holding its row while it
// stands in a phase that keeps one — every phase but accepting, retro and merging, so on the
// default steps from its start until its work is past its review, and again at a step after an
// acceptance whose phase keeps one — except while it waits on another issue (record.KeepsSlot,
// blockers.waitsOf); an issue whose first step is an acceptance is started on no row (admit's
// slotFor). So a start claimable at once would put a worker to work on an issue holding no slot —
// where the cap is full that is what
// it would do — and a worker put to work on an issue the cap has not admitted is what a start
// of a phase worker may never be. A transition's start, admission's start of a mid-phase member,
// the boot's resume by rule, the silence repair and the cutover's one-time start of a merger the
// `awaiting_merge` cutover left released (cutoverMergerRepair) all come through here, and all five
// come through Engine.started, so each of them waits where the phase it starts holds a row. The mark
// is this function's and not the caller's: it is the one reading of the phase the start carries
// (record.PhaseKeepsSlot), never a decision of one request. Every caller writes the phase on the
// record before it calls, so the payload's phase is the phase the issue stands in. The row
// carries its task while it waits, so the delivery is made as soon as the slot comes and the
// worker is up.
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
// need not: the mark is read from the phase, so two such rows never name the same phase, the
// issue stands in the newer one's, and the phase fence ends the older. What keeping them apart
// keeps is the waiting line, whose place belongs to the row that waits and is not a row's that
// waits for none to hand over, and the lane's own order behind a row that waits, a close's suspend
// among it (admit's promotion of a re-admitted tree queues its start behind that suspend, so the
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
// issue already owes and writes this one in its place. It matches that row by issue and not by
// role because the row's creation time is the issue's place in the waiting line: an issue that
// already owes a start and has not had its slot keeps that place — what is written is a row of
// its own carrying that creation time — and carries the later transition's task instead, so two
// transitions before the slot start the worker once. The superseded role never starts, which is
// right — the issue has left that phase, so that role never had work to do, while the role the
// later transition names has it. Where there is no such row — the first start, or one the lane
// has already leased because the slot came — the same statement writes the caller's own row,
// which is what the daemon has always done for back-to-back transitions.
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
// work, and in accepting, retro or merging it needs none (record.KeepsSlot), so this one has
// nothing to wait for in any case. The work of an entry that same ready worker stands below is
// sent through
// SendOwedEntry, and that start comes through here with the rest.
func StartOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time) error {
	return startOrOwe(ctx, tx, store, issue, payload, at, newsOfTheIssue)
}

// startOrOwe is StartOrOwe told whether the start is news of its issue (movement). The starts
// that are not are written through here all the same, so they take the slot mark, the one
// statement that writes a start and the refusal of a start with no task or no phase from the one
// implementation rather than from a second start path that would have to keep in step with this
// one.
func startOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time,
	move movement,
) error {
	if payload.Task == "" || payload.Phase == "" {
		return fmt.Errorf("the start of a phase worker on %s requires a task and a phase", issue)
	}
	payload.NeedsSlot = record.PhaseKeepsSlot(payload.Phase)
	row, err := queuedRow(ctx, tx, store, issue, payload, at)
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
		if err := store.MarkIssueMoved(ctx, tx, issue, at); err != nil {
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
// of the phase the issue has moved into (start, and startOwnersStep where the place is the owner's,
// which writes the task the owner's notice carries and starts no claim), the promotion's start of a
// mid-phase worker a re-admitted tree brings back (StartPromotedWorker), and a root architect's
// start of work it was
// not on (EnterArchitect: StartArchitect and ResumeAwaitedRoot). Every other start carries the
// entry its role's phases row already names — the send of an owed entry (SendOwedEntry), the
// sweep's start of a root architect behind its entry (SendArchitectStart), the held phase's retry
// (restart) — or is a start of no entry (record.SuperviseRequest.Entry), so none of them moves
// the row's entry and a worker's in-flight completion is never refused for an entry it was never
// given.
//
// The number is one above every entry of the issue's phases rows (the counter below), which is why
// it is raised here: this is the one place a claim is handed work it was not on. It needs to be
// above every entry its claim was handed before and no more, since it is only ever compared with a
// value the daemon itself wrote,
// never read from a request — a completion carries no identity at all
// (api.HandoffCompleteRequest). Nothing else at hand counts them: the issue's generation is one
// run's whole life, and the review round counts only the reviews that sent the work back, each by
// an agent other than the owner (recordRound), whichever step the work went back to.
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
// why enter answers the text and its two phase-worker callers send what it answers, marked as the
// stored task (startMarks.stored) so the queue writes the sentences no second time, never their
// own task: the number is known only once it is raised, here. It answers whom the start reaches
// too (entered.to), the claim it wrote on the row and that step's agent, which those two callers
// queue the start for.
//
// movedBack is written with them: whether the move that raised this entry went back to an earlier
// phase, which the caller reads of the move it made — a transition's move (phase.MovesBack), the
// return out of awaiting_children (ReturnFromChildren), which asks for the phase's work to be done
// again now that the children's work is in, so a completion from before the wait is refused at
// the same head, and the restart of a stopped task at its first step (restartTask). Its one reader
// is the completion route's entry fence, which takes a completion of an earlier entry at the head
// the record holds and refuses it whatever head it names when the entry standing now was raised by
// a move back, since such an entry asks for the phase's work to be done again
// (record.PhaseRow.EntryMovedBack, api/handoff.go). It is written here rather than counted
// anywhere (record.PhaseRow.EntryMovedBack says why no count answers it).
//
// from is written with them too: the phase the move that raises this entry left, "" where no
// move raises it (StartPromotedWorker, EnterArchitect), which is no move back, and held for the
// release of a hold that raises one (restartTask, StartHeldRetro). The admission pass reads it to
// leave a parent whose entry a role's move back raised out of retro or merging where it stands
// (record.PhaseRow.EntryFrom, StopForChildren).
//
// awaiting is the wait a person answered, where the resume of that answer raises a root
// architect's entry, and nil for every other raise (record.PhaseRow.EntryAwaiting): it is what
// the sweep's send of such an entry again renders the resume from at its send. Every raise writes
// it, so a raise that names no wait clears the one an earlier entry's resume left.
//
// It also takes the baseline of what the issue's holder knows of the approved design: an issue
// with no holder row (record.DesignTold) is starting its first working phase of its generation —
// the row goes with the generation (record.Store.ClearGeneration), and the upgrade's seed aside,
// this is where it is first written — so its row is written at the versions its tree's gate stands
// approved at now (record.Store.BaselineTold). Its work starts from those versions, so nothing of
// them is news to it, and a member released after an approval is owed nothing of it. A row
// already there is left as it stands: a later entry's holder inherits what the issue's earlier
// holders took, and is owed what was approved since (record.OwedNews).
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
// of (record.PhaseRow.StepTask, StepPlace): the walk's task and the place of the step the issue
// stands in (placeOnWalk), from 1 for a step, and 0 for the retro, on the row of the role its agent
// runs as (the role of the task's last step of the type implementation, the implementer for the
// owner's), and for the merge on the merger's, so the row's facts are the facts of that step's run.
// A role can stand at
// two steps of a task, and each step's run keeps its own row: a run of a step that ran before
// raises the row its earlier runs wrote, and a step's first run raises a row of its own, which
// starts as the role's row now (record.PhaseRowOf) with no handoff (phaseHandoff), so it carries
// what the role's one row carried from one phase to the next, the record it last named among it,
// and leaves the earlier step's report standing for the task text that names it (reportsBefore).
// The commit a review read it takes from the step's agent alone (stepRunRow). An issue with no plan
// rows keeps no task and place 0, one row for each role, as it always did, and the architect's
// entry is no step of the issue's task. w is the walk of issue's run as the caller read it, which
// only a phase worker's raise reads; EnterArchitect gives none.
//
// A phase worker's raise writes the claim of the step's agent on the row (record.PhaseRow.Claim,
// Engine.stepToken), which record.WorkerClaim reads back.
//
// Every entry of an issue is one above the highest entry of every phases row of the issue, read in
// this transaction: one counter for the issue, whatever role, claim, step, version or generation a
// row is of. That is what makes each entry a claim is handed above every entry that claim was
// handed before. No write lowers a row's entry, and the one delete of a row, the fold of a role's
// rows into its highest at a new generation (record.Store.ClearGeneration), keeps the highest row
// of each role and so the issue's highest; every entry a claim is handed is the entry of a row of
// its own issue at the moment it was raised, so the highest entry of the issue's rows is at or
// above every entry any claim of the issue holds, a start still queued or in flight included. A
// number counted on the role's row, or across the rows that name the claim now, falls at or below a
// claim's given entry wherever a version moves the row that held the claim's highest entry to
// another claim, and the claim's queue then takes its next task as given already (supervise's
// given) and no sweep owes it. A role's entries need not be consecutive because every role shares
// the issue's counter.
// The counter also puts the row where the task stands above every row of its role. Two agents of
// one role keep a row of it each, as `implementer:a tester:b implementer:b`'s steps 1 and 3 do, and
// an entry level with the other agent's would let the return of a failed review to step 1 raise
// key a's row to the entry key b still serves for step 3, and key b's completion pass the entry
// fence as step 1's (intake.EntryFence). Above every row of the issue, the row where the task stands
// holds the highest entry of its role, and every other run of the role is behind it, which the
// fence, the fold of a new generation and the key's way back read.
// The facts that raise an entry are applied one at a time (intake.SerializeFacts), so two raises
// of one issue never read the same highest entry.
//
// The claim and the agent the entry hands its start (entered.to) are read from the one step it is a
// run of (stepReach): the claim of the step's agent, which the start is queued for
// (record.SuperviseRequest.Claim), and that agent (Walk.agentIDAt, record.SuperviseRequest.Agent).
// A name that no agent of the plan in force holds can be given to a new agent while a claim of it
// stands (record.NameAgents' pass 4), and the claim records whose session it holds
// (supervise.Claim.SessionAgent), so the runner starts the claim in a new session exactly where the
// two differ. The entry judges nothing of the claim's session itself: neither the plan in force nor
// the rows it rewrites say which agent ran on the claim last.
func (e *Engine) enter(ctx context.Context, tx pgx.Tx, issue record.Issue, w *Walk, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting,
) (entered, error) {
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return entered{}, err
	}
	row := record.PhaseRowOf(rows, role)
	worker := role != claim.RoleArchitect
	at := record.StandsAt(issue)
	var to reach
	if worker {
		if to, err = e.stepReach(ctx, tx, issue, *w, role); err != nil {
			return entered{}, err
		}
		if place, _, _, ok := placeOnWalk(*w, standingIn(at)); w.Stored && ok {
			var moves bool
			if row, moves, err = stepRunRow(issue, rows, row, role, w.Task, place.Place, to.claim); err != nil {
				return entered{}, err
			}
			if moves {
				if err := e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place.Place); err != nil {
					return entered{}, err
				}
			}
		}
	}
	row.Issue, row.Role = issue.Key, role
	var entry int64
	for _, other := range rows {
		entry = max(entry, other.Entry)
	}
	entry++
	row.EntryAwaiting, row.EntryRaisedAt, row.EntryMovedBack, row.EntryFrom = awaiting, e.now(), movedBack, from
	sent := work
	if worker {
		if sent, err = e.withBaseMergeRun(ctx, tx, issue, work); err != nil {
			return entered{}, err
		}
		row.Given = record.GivenTask{Task: work, Entry: entry, Generation: issue.Generation}
		if recordsSteps(issue) {
			row.Claim = to.claim
		}
	}
	row.Entry = entry
	// The entry's sentence is named only while the row holds the task of that entry, as the row
	// written here does: raised is that row, read for the sentences alone, and the row is given its
	// task once, the text the worker is sent.
	raised := row
	raised.EntryTask = sent
	row.EntryTask = namingTheReviewRound(sent, role, issue.Phase, raised, rows)
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return entered{}, err
	}

	if !worker {
		return entered{entry: row.Entry, task: row.EntryTask}, nil
	}
	if err := e.store.BaselineTold(ctx, tx, issue.Key, record.AudienceHolder, issue.Tree, e.now()); err != nil {
		return entered{}, err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker), under the claim of the
	// step's agent written on the row above. The architect's own entry, which answered above, is no
	// step of the issue's task.
	if step, ok := standingStep(*w, issue); ok {
		if err := e.startStep(ctx, tx, issue, step, to.claim, row.EntryTask); err != nil {
			return entered{}, err
		}
	}
	return entered{entry: row.Entry, task: row.EntryTask, to: to}, nil
}

// entered is what an entry hands its start (enter): the entry, the task it stored, and whom the
// start reaches, read from the step it is a run of (stepReach).
type entered struct {
	entry int64
	task  string
	to    reach
}

// stepRunRow is the row an entry of role's step at place of task raises on issue, among rows, run
// by agent (stepReach; "" for an issue whose key names no claims), and whether the entry moves that
// row to the step. It reads the step's row as every read of one does (record.StepRowOf): the row the
// step's earlier runs wrote (record.RowOfTheStep), which takes the record the role named last from
// now, the role's row now, since a return to an earlier step of the role comes after the role named
// a record at a later one, and the next completion must name one written anew (HANDOFF_NOT_NEW);
// else the role's row of no step (record.RowOfNoStep), which was the role's one row and so is the
// step's, as the one row of a role was raised at each step it ran, and which the entry moves to the
// step (record.Store.MovePhaseToStep); else, for a later step's first run (record.NoRowOfTheStep),
// now, with no handoff (phaseHandoff) and stamped with the step, so the new row carries the record
// the role named last and the counts of its rounds, and the row of the role's earlier step keeps its
// report.
//
// The commit a review read (record.PhaseRow.ReviewedHead) the row holds is agent's own, never
// another agent's: a step's first run takes agent's (record.AgentsReviewedHead), and so does a run
// of a row whose worker (record.RowWorker) is not agent, the role's row of no step among them, since
// a later version of the plan, given after stop_task over the same task, can give a step another
// key's agent. A row agent's own runs wrote keeps its commit.
func stepRunRow(issue record.Issue, rows []record.PhaseRow, now record.PhaseRow, role claim.Role, task string, place int,
	agent claim.Token) (record.PhaseRow, bool, error) {
	row, found := record.StepRowOf(rows, role, task, place)
	if found == record.NoRowOfTheStep {
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = task, place
		row.ReviewedHead = record.AgentsReviewedHead(rows, role, task, place, agent)
		return row, false, nil
	}
	if agent != "" {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return record.PhaseRow{}, false, err
		}
		worker, err := record.RowWorker(project, issue.Key, role, row)
		if err != nil {
			return record.PhaseRow{}, false, err
		}
		if worker != agent {
			row.ReviewedHead = record.AgentsReviewedHead(rows, role, task, place, agent)
		}
	}
	if found == record.RowOfNoStep {
		row.StepTask, row.StepPlace = task, place
		return row, true, nil
	}
	row.LastHandoff = now.LastHandoff
	return row, false, nil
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
// completion route's entry fence, and the architect completes nothing there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	in, err := e.enter(ctx, tx, root, nil, claim.RoleArchitect, task, "", false, awaiting)
	return in.entry, err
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

// task is what a started worker is told, and what an owner-step notice tells the owner of a step
// of its own (tellOwner). It names the phase the worker starts, which the issue record already
// holds: one role runs several phases (the implementer runs implementing and, where its step is
// the task's last of the type implementation, the retro), and a resumed session cannot otherwise
// tell a new phase from its last. at is where the worker's work stands (standingPart): its working
// copy line opens the task, on a line of its own before the continue line and the Dispatch title it
// holds, so no words a person wrote stand before it (workingCopyLine); its lines are placed right
// after the continue line, and the text of its task's block, which the owner of the issue wrote,
// last of all (Standing.owners).
// The handoff a phase ended with is a Dispatch handoff record on the issue. The line names it by
// its phase word and the version the daemon accepted, with the command that reads that version,
// because `Handoff commit:` and the verdict are that version's. It also names the command that
// reads the phase's newest version, because a writer may record a correction after the daemon
// accepted its record, and a reader given only the pinned command would never read it
// (dispatch://INFRA-2980); where a commit is named too, the line says that head stands whatever a
// later version names. A commit is named, as `Handoff commit:`, whenever the completion reported
// one: the head the planner's, the implementer's, the tester's or the reviewer's record names, and
// the commit retro and the merger stand on.
// The tester's verdict is named as the tester's, so the reviewer it starts on a pass reads it as
// the tester's report, never as a field of its own completion. Every other role's verdict is
// named by its own step and role, ` Step <i> (<role>) reported: <verdict>.`, with its summary
// after it: a role the deployment defines, which writes no handoff record, and the steps of the
// type review whose verdict ends them because no review on GitHub decides them (the fresh agent of
// acceptance, the reviewer of an issue with no pull request, a review step the owner does;
// api/handoff.go takes a verdict from those, the tester and a role of the deployment or the plan,
// and refuses one from Legion's other roles, VERDICT_ROLE_FORBIDDEN). <i> is
// the place of the step the row's entry was raised for (StepPlace).
//
// A merger started in merging at the head a merge forward landed on where a reviewer step of the
// task already ran (mergeForwardLanded), while the
// review that landing asked of the reviewer stands for that head (mergeForwardReviewOwed), is told
// to merge that head only once the reviewer's approval of it is on the pull request: the daemon
// records no decision outside reviewing, so the approval is the merger's to read on GitHub. The
// merger's task is built at retro's completion, the one move into merging, and at the retry of a
// held merging (retryPhase); each reads the pull request in its own transaction, so pr says what
// the record holds.
//
// The task is the work as it was composed, with none of the daemon's decorations of a send: the
// start that sends it ends a testing task of a parent with the base-merge sentence
// (withBaseMergeRun), and a reviewer's with the sentences of its round (namingTheReviewRound).
// So the task a start of a phase keeps as the task its role was given (enter, restart) and the
// task a held start keeps, this task built for the held phase (holdForChildren, retryPhase), carry
// none of them.
func task(issue record.Issue, at Standing, handoff record.PhaseRow, pr *record.PullRequest, reason string) string {
	text := taskOpening(issue, at) + at.lines
	if handoff.HandoffRecord != "" {
		word := handoffWord(handoff.Role)
		text += fmt.Sprintf(" %[4]s: %[1]s version %[2]d (dispatch handoff-read --issue %[3]s --phase %[1]s --version %[2]d); the newest version of that record: dispatch handoff-read --issue %[3]s --phase %[1]s. A version above %[2]d is a correction its writer recorded after the daemon accepted version %[2]d, so read it too.", word, handoff.HandoffVersion, issue.Key, handoffLabel)
	}
	if handoff.HandoffCommit != "" {
		text += " Handoff commit: " + handoff.HandoffCommit + "."
		if handoff.HandoffRecord != "" {
			text += " Where a later version names another head, the head this task names is still " + handoff.HandoffCommit + "."
		}
	}
	switch {
	case handoff.Verdict == "":
	case handoff.Role != "" && handoff.Role != claim.RoleTester:
		text += fmt.Sprintf(" Step %d (%s) %s: %s.", handoff.StepPlace, handoff.Role, reportedLabel, handoff.Verdict)
		if summary := strings.TrimSpace(handoff.Summary); summary != "" {
			text += " " + sentence(summary)
		}
	default:
		text += " " + testerVerdictLabel + ": " + handoff.Verdict + "."
	}
	if pr != nil && pr.Number != 0 {
		text += fmt.Sprintf(" %s: #%d.", pullRequestLabel, pr.Number)
	}
	if issue.Phase == phase.Merging && pr != nil && mergeForwardReviewOwed(*pr) {
		text += fmt.Sprintf(" Head %s is the merge of %s forward that landed after the review, and the reviewer is asked to read it: merge head %s only once the reviewer's approval of it is on the pull request.",
			pr.HeadSHA, pr.MergeForward.Base, pr.HeadSHA)
	}
	if reason != "" {
		text += " " + reasonLabel + ": " + sentence(reason)
	}
	return text + at.owners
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

// taskOpening is how every task of a phase worker opens (task, resumeText): the working copy line
// of at, where the work stands (Standing.workingCopy), then workingCopyEnd, which ends the line,
// and the continue line. Every standing holds that line (WorkingCopy writes the branch alone where
// it names no directory). The working copy line comes first, so the Dispatch title, the one part
// of the opening a person wrote, stands after it and can neither move it nor be read in its place
// when a send writes it again (workingCopyLine).
func taskOpening(issue record.Issue, at Standing) string {
	return at.workingCopy + workingCopyEnd + continueLine(issue)
}

// continueOpening is how the continue line begins (continueLine), and so how a task an earlier
// release composed begins, which opened with that line (earlierWorkingCopy).
const continueOpening = "Continue "

// continueLine is the line of a phase worker's task that follows its working copy line
// (taskOpening): the issue's Dispatch title, then its key and the phase the worker starts in
// (continueEnding), and, for an issue whose spec is a view on an ancestor's requirements, the
// sentence that says so (viewSentence).
func continueLine(issue record.Issue) string {
	text := continueOpening + issue.Title + continueEnding(issue.Key) + string(issue.Phase) + "."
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
// No handoff begins that phase — the run that did is over — so the task names the phase and says
// to carry the work on, which is what a resumed session needs to tell this phase from its last.
// It opens as a start's task does (taskOpening), with the standing's working copy line and then,
// after a line break, the continue line; the standing's lines stand right after the continue line
// and the text of its task's block last, as a start's task places them (task): a worker resumed in
// a fresh session has no earlier task to read them from.
func resumeText(issue record.Issue, at Standing) string {
	return taskOpening(issue, at) + at.lines + " Resume the existing phase work." + at.owners
}

// ResumeTask is the resume task of the worker of issue's phase, standing where the record holds
// its work (standingPart): the working copy the runtime gives it (Config.WorkspaceDir) and, for an
// issue with plan rows, its task and its step. It is the one place every resume the engine sends
// is composed: the promotion's start of a mid-phase worker (StartPromotedWorker), through
// resumeTaskOn, and an owed entry sent with no task (sendOwedEntry), through sentResumeTaskOn, each
// on the walk it read, the boot's resume by rule, the cutover's repair of a merger, the catch-up's
// resume and the silence repair.
//
// It answers the task as a start sends it, with the base-merge sentence where issue is a parent in
// testing (withBaseMergeRun): every testing task of a parent asks for the round on the head merged
// with its base's tip, and the resume task is no exception, since each of those starts hands it to
// a session that may have read none of the task that first asked. It reads the phase issue stands
// in and not the role that works it: the architect's phases, admitted and accepting, are not
// testing, so their resume task takes no sentence. A re-admitted tree's promotion
// (StartPromotedWorker) composes the resume task alone (resumeTaskOn) and its start decorates it
// (enter), an owed entry sent with no task composes and decorates it on the walk it read
// (sentResumeTaskOn, sendOwedEntry), and the admission pass's hold of a phase whose row holds no
// task it can keep (entryWork) composes it alone too (resumeText), which the return decorates once.
//
// It is exported for the tests of other packages that hold a start's task to the resume task
// (internal/admit's re-admission cases, internal/daemon's resume, silence and upgrade cases), as
// StartOrOwe is for the rows they queue, so that what those cases expect is the text production
// composes. Production code outside this package adds no caller.
func (e *Engine) ResumeTask(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	return e.sentResumeTaskOn(ctx, tx, issue, w)
}

// sentResumeTaskOn is ResumeTask on w, the walk of issue's run as its caller read it: the resume
// task as it is composed (resumeTaskOn), with the base-merge sentence where issue is a parent in
// testing (withBaseMergeRun). ResumeTask and the send of an owed entry with no task
// (sendOwedEntry) both send it.
func (e *Engine) sentResumeTaskOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, error) {
	work, err := e.resumeTaskOn(ctx, tx, issue, w)
	if err != nil {
		return "", err
	}
	return e.withBaseMergeRun(ctx, tx, issue, work)
}

// resumeTaskOn is the resume task of issue's phase on w, the walk of its run as its caller read
// it, as it is composed: ResumeTask with none of a send's decorations.
func (e *Engine) resumeTaskOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, error) {
	at, err := e.standingPart(ctx, tx, issue, w)
	if err != nil {
		return "", err
	}
	return resumeText(issue, at), nil
}

// baseMergeRun is the tester's rule for every round of a parent (dispatch://INFRA-3320 R12 and
// R14): the head is tested merged with the tip of the pull request's base branch once that tip
// carries each needed child's merge, in a checkout of the tester's own that it never pushes, and
// each result is recorded at the head with the base commit it ran on, which the architect accepts
// the parent on.
const baseMergeRun = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// withBaseMergeRun is work, the task composed for a start of a phase worker on issue, as the start
// sends it: with the base-merge sentence (baseMergeRun) added at its end where issue is a parent in
// testing, and as it stands otherwise. A parent is an issue with a Dispatch child of any status in
// the daemon's copy of Dispatch (Store.HasDispatchChildren, one exists query), whether or not it
// ever waited on one: every testing task of a parent asks for the round on the head merged with
// the tip of the pull request's base branch. The copy is read only where issue stands in testing,
// so a start of another phase, the admission pass's send of each owed entry among them, reads
// nothing more.
//
// work carries no copy of the sentence: the sentence is a decoration of a send, the one of the
// daemon's two made here, once, by the raise of a phase worker's entry (enter), the retry of one
// (restart) and the send of the phase's resume task (sentResumeTaskOn, for ResumeTask and
// sendOwedEntry); the reviewer's round sentences are the other, written after it
// (namingTheReviewRound). It is never part of the task the record keeps as the one a role was given
// (record.PhaseRow.Given) or the task a held start keeps (record.ChildrenWait.Task), so a release
// that changes the sentence finds no copy of an earlier one in either. An architect's task takes no
// sentence: enter calls this for a phase worker alone, restart starts no architect, and the phases
// an architect works, admitted and accepting, are not testing.
func (e *Engine) withBaseMergeRun(ctx context.Context, tx pgx.Tx, issue record.Issue, work string) (string, error) {
	if issue.Phase != phase.Testing {
		return work, nil
	}
	parent, err := e.store.HasDispatchChildren(ctx, tx, e.cfg.Project, issue.Key)
	if err != nil {
		return "", err
	}
	if !parent {
		return work, nil
	}
	return work + " " + baseMergeRun, nil
}

// HeldNotice is the notice of issue's hold as its architect answers one, with a retry or an
// escalation: the phase the hold came from, the role that works it, and why it is held. Admission
// tells a carried root's own architect with it, since the hold's first notice was routed in the
// tree the root was handed over from, where it reached an architect above the root unless the
// root's own architect held its role then.
func HeldNotice(issue record.Issue) record.Notice {
	return record.Notice{Kind: "held", Role: issue.RoleAt(issue.Hold.From), Phase: issue.Hold.From, Reason: string(issue.Hold.Reason)}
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
// every other notice of the child too (record.OwningArchitect) but an owner-step, which goes to the
// child's own architect alone, the owner of the child's task by rule (record.OwnerClaim).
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
		"notices, a worker-died or worker-stalled of its architect, and its other notices but an owner-step while its architect does not "+
		"hold its role, which the daemon's holdsRole decides", child, first, root, why)
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: reason}
}

func (e *Engine) lingerAt() time.Time { return e.now().Add(e.cfg.Linger) }
