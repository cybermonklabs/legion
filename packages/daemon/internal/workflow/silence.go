package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// workerSilent applies one intake.WorkerSilent, deciding on the record read inside the fact's own
// transaction (the sweep only filters: daemon's tellSilentPhaseWorkers).
//
// Every store error is returned and never written over with a notice. intake.ApplyFact commits
// the notice, the start row and the fact's applied mark together, so a returned error commits
// none of them and the next sweep applies the identical fact again, which is the retry. A notice
// written in place of the error would end this silence for good, since its id does not move.
//
// A claim unpromptedPhaseWorker holds but whose own session's report explains its quiet
// (ReportExplainsQuiet: background work running, or a reminder due later than now) leaves the
// fact unspent (intake.Result.Unspent): the report can move between the sweep's read and this
// transaction, and can clear — the reminder comes due and starts no turn — while the last step
// and the launch the id is keyed on stand still. Spent, that id would be skipped at every later
// sweep and the worker never repaired.
//
// A claim unpromptedPhaseWorker holds whose issue the daemon records as waiting on another issue
// (record.Issue.ReleasedForWaitAt) leaves the repair fact unspent too, at any length of quiet,
// and writes nothing. The repair's start cannot be delivered before the issue holds a slot
// again (startOrOwe marks it NeedsSlot), and while it waits it holds the pod from its idle
// release (IdleHoldDelivery). The mark clears when admission gives the issue a slot again
// (ClearReleasedForWait), and the first sweep after that applies this same fact under the same id,
// which then writes the start row and the notice, since SilenceBound reads the configured bound
// again. Such a worker's architect is told of the silence by the wait notice instead
// (workerSilentWaiting), once it is past WaitSilenceBound. Every other refusal spends the fact.
//
// A silence of an architect's claim is an owner's (ownerSilent): no worker is started for it, and
// what it can owe is the acceptance of the owner's its issue stands in.
func (e *Engine) workerSilent(ctx context.Context, tx pgx.Tx, fact intake.WorkerSilent) (intake.Result, error) {
	if fact.Role == claim.RoleArchitect {
		return e.ownerSilent(ctx, tx, fact)
	}
	read, err := e.phaseWorkerRecord(ctx, tx, fact.Issue, fact.Generation, fact.Role, fact.Claim)
	if err != nil || read == nil {
		return intake.Result{}, err
	}
	issue, now := read.scope.issue, e.now()
	if unpromptedPhaseWorker(issue, read.root, read.gate, fact.Role, read.run) {
		if ReportExplainsQuiet(read.run.Claim.ActivityBackground, read.run.Claim.ActivityNextReminderAt, now) {
			return intake.Result{Unspent: true}, nil
		}
		if issue.ReleasedForWaitAt != nil && !fact.Waiting {
			return intake.Result{Unspent: true}, nil
		}
	}
	if !SilentPhaseWorker(issue, read.root, read.gate, fact.Role, read.run, fact.Bound, now) {
		return intake.Result{}, nil
	}
	// A step after the fact's is a turn taken since the sweep read; that silence is over, and a
	// later one is a later fact's.
	if read.run.Claim.Step.LastStep().After(fact.LastStep) {
		return intake.Result{}, nil
	}
	if fact.Waiting {
		return intake.Result{}, e.workerSilentWaiting(ctx, tx, issue, fact, now)
	}
	return intake.Result{}, e.repairSilence(ctx, tx, read.scope, read.root, read.run, read.row, fact, now)
}

// workerSilentWaiting writes the wait notice of a silent worker whose issue the daemon records as
// waiting on another issue: one `worker-silent` notice to its architect that names
// WaitSilenceBound, and no start row. workerSilent has already judged the worker silent against
// that bound (SilentPhaseWorker, SilenceBound). The fact is spent once the notice is written, so
// the next minute's sweep, which skips an applied id (internal/daemon's applySweepFacts), writes
// no second notice of the same silence. One fact cannot both wait for the day and tell, because
// a fact left unspent is applied again at every sweep and Engine.notice writes a notice at every
// application.
//
// It writes nothing once the mark has cleared: the issue holds a slot again, and the repair fact
// of the same silence writes the start row and the notice at the next sweep.
func (e *Engine) workerSilentWaiting(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.WorkerSilent, now time.Time) error {
	if issue.ReleasedForWaitAt == nil {
		return nil
	}
	silent := WorkerSilentWaitNotice(issue, fact.Role, fact.LastStep, now.Sub(fact.LastStep))
	if err := e.notice(ctx, tx, issue.Key, silent); err != nil {
		return err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker of an issue waiting on another issue was found silent past the day; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", issue.Phase, "last_step", fact.LastStep, "silent_for", silent.SilentFor, "sent", silent.Sent)
	return nil
}

// WorkerSilentWaitNotice is the worker-silent notice of role, the phase worker of issue, which the
// daemon records as waiting on another issue (record.Issue.ReleasedForWaitAt): when its agent last
// stepped, for how long it has been silent (to the minute), the bound it passed (WaitSilenceBound),
// that the issue gave its admission slot back to wait on another issue (ReleasedForWait), and
// that the daemon wrote no start row (texts.SentNone), since a start would wait for that slot and
// hold the pod meanwhile. The first sweep after the issue holds a slot again sends the worker its
// phase's task if it is still quiet (repairSilence).
func WorkerSilentWaitNotice(issue record.Issue, role claim.Role, lastStep time.Time, silent time.Duration) texts.WorkerSilentRecord {
	return texts.WorkerSilentRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkerSilent, Issue: issue.Key}, Role: role, Phase: issue.Phase,
		LastStep: lastStep.UTC(), SilentFor: silent.Round(time.Minute).String(), Bound: WaitSilenceBound.String(), Sent: texts.SentNone,
		ReleasedForWait: true}
}

// phaseWorkerRecord reads what both silence facts are decided from: the issue, its tree root, the
// tree's design gate, the worker's run and its step's row. It answers nil where there is nothing to
// do: no such issue, another run of it, a role that works none of its steps that take work
// (OpenStepsOf), a key that names no claim (recordsSteps), no step of the role whose worker is the
// claim the fact names, or a worker owed no turn (PhaseWorkerOwedTurn). The two cheap refusals
// come before the other reads because the sweep cannot make them: a supervise.Claim carries no
// phase. swept is the claim the sweep read the fact off (intake.WorkerSilent.Claim), "" for a fact
// that names none. The worker's step is the role's open step whose worker swept is, the role's
// first open step for a fact that names no claim, with its scope, its claim and its row
// (OpenStepWorkers): two claims of one issue can hold one role (record.WorkerClaim), and a fact of
// a claim that works none of the role's steps says nothing of any worker's quiet. The issue it
// answers is that scope's, standing at the phase the worker's step runs as (IssueAtStep), which for
// an issue of one task is the issue's own.
func (e *Engine) phaseWorkerRecord(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, swept claim.Token) (*phaseWorkerReading, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	if issue.Generation != generation {
		return nil, nil
	}
	if _, ok := openStepIn(OpenStepsOf(*issue), role); !ok || !recordsSteps(*issue) {
		return nil, nil
	}
	workers, err := e.openStepWorkers(ctx, tx, *issue)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(workers, func(worker StepWorker) bool {
		return worker.Step.Role == role && (swept == "" || worker.Token == swept)
	})
	if at < 0 {
		return nil, nil
	}
	worker := workers[at]
	// The root is the issue as recorded where the issue is its own root.
	root := issue
	issue = &worker.Scope.issue
	owed, err := PhaseWorkerOwedTurn(ctx, e.store, e.cfg.RepositoryRenames, tx, *issue, worker.Row)
	if err != nil || !owed {
		return nil, err
	}
	if issue.Tree != issue.Key {
		if root, err = e.store.Issue(ctx, tx, issue.Tree); err != nil || root == nil {
			return nil, err
		}
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Tree)
	if err != nil {
		return nil, err
	}
	run, err := e.store.RoleRun(ctx, tx, worker.Token, *issue, role)
	if err != nil {
		return nil, err
	}
	return &phaseWorkerReading{scope: worker.Scope, root: *root, gate: record.TreeGate{Steps: e.cfg.Steps, Rows: gates}, run: run, row: worker.Row}, nil
}

// phaseWorkerReading is what phaseWorkerRecord answers: scope is the scope of the worker's step's
// task, whose copy of the issue is the issue every reader of the worker reads.
type phaseWorkerReading struct {
	scope TaskScope
	root  record.Issue
	gate  record.TreeGate
	run   record.RoleRun
	row   record.PhaseRow
}

// repairSilence writes the start row that sends the silent worker its work again and the
// architect's notice, choosing that start by the entry the role's phases row names, as every
// start path of a phase worker does (catch_up.go's readyWorkerTask, resume.go's booted). row is
// that row, read once with the record the decision stands on (phaseWorkerRecord), below every
// skip workerSilent makes, so the row the rule is weighed against is the row whose work is sent.
//
// A claim behind that entry — the entry it was given is under the row's, and no queued start
// carries it (OwedEntry) — is sent the work of that entry at that entry (sendOwedEntry), the
// task the transition wrote when it raised the number. It carries no mark (startMarks{}), as
// admission's send of the same work does (SendOwedEntry): not resend, because the claim is
// behind the entry and the machine's entry test passes the task on its own; not resumeTask,
// because the task is that entry's own work rather than the phase's resume; and not ruleResume,
// because the claim is live, so no launch budget of a claim the daemon suspended by rule is at
// risk. The phase's resume task would be the wrong prompt there: it says to carry the existing
// phase work on, and the completion it answered with would be refused as behind that entry.
//
// A claim level with that entry is sent the phase's resume task (ResumeTask), with the row's entry
// as its fence and resend mark. The outbox sends its delivery at entry zero. The resume mark keeps
// the outbox from delivering a second prompt to a claim that holds its phase's task by the time the
// start runs (record.SuperviseRequest.ResumeTask). It waits for the issue's admission slot as the
// boot's level start does.
//
// Neither start marks a movement of the issue (startMarks.reasserts). Both are the daemon
// re-asserting work the record already owes the worker: nothing outside the daemon happened, and
// the repair is the daemon reacting to a tree that has stopped, so marking it would make the
// tree's quiet time read the repair of a stop as the tree moving again and put the stalled-tree
// notice off for as long as the daemon kept repairing (startOrOwe says why). The send of an owed
// entry is unmarked where every such send is (sendOwedEntry); the resume task is marked so here.
// When the repair works, the worker's own steps move the tree through the quiet measure
// (record.QuietTrees), which is where a recovery is read.
//
// The log line goes through warnOnCommit, so a fact that rolls back logs no repair.
func (e *Engine) repairSilence(ctx context.Context, tx pgx.Tx, s TaskScope, root record.Issue, run record.RoleRun, row record.PhaseRow,
	fact intake.WorkerSilent, now time.Time,
) error {
	issue := s.issue
	given := run.Claim.GivenEntry
	behind := OwedEntry(run, root, row.Entry)
	if behind {
		if err := e.sendOwedEntry(ctx, tx, s, fact.Role, row, nil, startMarks{}); err != nil {
			return err
		}
	} else {
		resume, err := e.ResumeTask(ctx, tx, s)
		if err != nil {
			return err
		}
		if err := e.started(ctx, tx, s, fact.Role, resume, row.Entry, startMarks{resumeTask: true, resend: true, reasserts: true}); err != nil {
			return err
		}
	}
	// A held worker that stopped as its hold says is up between turns with no task, so the work
	// goes with the hold, by the rule of every start (holdSentWorker).
	if err := e.holdSentWorker(ctx, tx, issue, s.plan, fact.Role, nil); err != nil {
		return err
	}
	silent := WorkerSilentNotice(issue, fact.Role, fact.LastStep, now.Sub(fact.LastStep), fact.Bound, behind, row.Entry, given)
	if err := e.notice(ctx, tx, issue.Key, silent); err != nil {
		return err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker nothing will prompt was found silent; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", issue.Phase, "entry", row.Entry, "given", given, "behind", behind,
		"last_step", fact.LastStep, "silent_for", silent.SilentFor, "sent", silent.Sent)
	return nil
}

// WorkerSilentNotice is the worker-silent notice of role, issue's phase worker that nothing will
// prompt: when its agent last stepped, for how long it has been silent (to the minute), the bound
// this deployment gives a phase worker (worker_silence_minutes), and the start row the daemon
// wrote, read from the entry the phases row names (entry) and the one the claim was last given
// (given): the work of that entry where the claim is behind it (texts.SentOwedEntry), the phase's
// task again otherwise (texts.SentPhaseTask). It names the start row and not a prompt: a
// suspension the operator or the controller holds over the agent refuses the start when the
// outbox runs it (supervise's RuleHolds), which no record this handler reads shows.
func WorkerSilentNotice(issue record.Issue, role claim.Role, lastStep time.Time, silent, bound time.Duration, behind bool, entry, given int64) texts.WorkerSilentRecord {
	sent := texts.SentPhaseTask
	if behind {
		sent = texts.SentOwedEntry
	}
	return texts.WorkerSilentRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkerSilent, Issue: issue.Key}, Role: role, Phase: issue.Phase,
		LastStep: lastStep.UTC(), SilentFor: silent.Round(time.Minute).String(), Bound: bound.String(), Sent: sent, Entry: entry, Given: given}
}

// workerBackgroundStalled applies one intake.WorkerBackgroundStalled, deciding on the record read
// inside the fact's own transaction as workerSilent does, and returning store errors as it does.
// It writes one notice and no start row: nothing in the daemon tells a long job from a hung one,
// so the architect decides.
func (e *Engine) workerBackgroundStalled(ctx context.Context, tx pgx.Tx, fact intake.WorkerBackgroundStalled) (intake.Result, error) {
	read, err := e.phaseWorkerRecord(ctx, tx, fact.Issue, fact.Generation, fact.Role, fact.Claim)
	if err != nil || read == nil {
		return intake.Result{}, err
	}
	issue, now := read.scope.issue, e.now()
	if !BackgroundStalledWorker(issue, read.root, read.gate, fact.Role, read.run, fact.Bound, now) {
		return intake.Result{}, nil
	}
	// A report of another moment than the fact's is another reading than the one the sweep
	// judged — a session sends one at its turns' ends, and an Oh My Pi session on each change of
	// what it reads too (packages/pi-legion/extensions/legion.ts,
	// packages/claude-envoy/src/legion-phase-hook.ts) — and its standing is a later fact's.
	if !read.run.Claim.ActivityAt.Equal(fact.ReportedAt) {
		return intake.Result{}, nil
	}
	stalled := WorkerBackgroundNotice(issue, fact.Role, fact.Kinds, fact.ReportedAt, now.Sub(fact.ReportedAt), fact.Bound)
	if err := e.notice(ctx, tx, issue.Key, stalled); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker is waiting on background work that has stood past the bound; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", issue.Phase, "work", fact.Kinds, "reported_at", fact.ReportedAt, "stood_for", stalled.StoodFor)
	return intake.Result{}, nil
}

// BackgroundStalledWorker is whether the record shows a claim unpromptedPhaseWorker holds whose
// session reports background work of its own running, with that report past bound. It is the
// claim SilentPhaseWorker refuses for that report. The `worker-background-stalled` handler reads
// it, and so does admission's tick list (admit's silentWorkers), which names such a worker too.
func BackgroundStalledWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, run record.RoleRun,
	bound time.Duration, now time.Time,
) bool {
	if !unpromptedPhaseWorker(issue, root, gate, role, run) {
		return false
	}
	c := run.Claim
	return c.ActivityBackground && PastBound(c.ActivityAt, bound, now)
}

// WorkerBackgroundNotice is the worker-background-stalled notice of role, issue's phase worker
// that waits on background work of its own: each kind of work its session reported, in its order
// (none where the report named no kind), when it reported it, how long the report has stood (to
// the minute), and the bound this deployment sets for it (worker_background_hours). The daemon
// sends that worker nothing for it, since nothing can tell a background job that hung from a long
// one.
func WorkerBackgroundNotice(issue record.Issue, role claim.Role, kinds []string, reported time.Time, stood, bound time.Duration) texts.WorkerBackgroundStalledRecord {
	work := kinds
	if work == nil {
		work = []string{}
	}
	return texts.WorkerBackgroundStalledRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkerBackgroundStalled, Issue: issue.Key}, Role: role,
		Phase: issue.Phase, Work: work, ReportedAt: reported.UTC(), StoodFor: stood.Round(time.Minute).String(), Bound: bound.String()}
}
