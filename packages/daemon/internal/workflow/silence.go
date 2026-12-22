package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// workerSilentNotice is the notice of a worker that stopped between turns, which the daemon
// repairs; `worker-stalled` is the one of a worker that stopped stepping inside a turn.
const workerSilentNotice record.NoticeKind = "worker-silent"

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
// again (startOrOwe marks it NeedsSlot). The mark clears when admission gives the issue a slot again
// (ClearReleasedForWait), and the first sweep after that applies this same fact under the same id,
// which then writes the start row and the notice, since SilenceBound reads the configured bound
// again. Such a worker's architect is told of the silence by the wait notice instead
// (workerSilentWaiting), once it is past WaitSilenceBound. A worker whose stored run holds a
// declared wait that still stands (phaseWorkerReading.waits) leaves the fact unspent too and writes
// nothing, so the same fact repairs it once the wait ends. Every other refusal spends the fact.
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
	if read.waits {
		return intake.Result{Unspent: true}, nil
	}
	issue, now := read.scope.issue, e.now()
	current := read.scope.workPhase()
	if unpromptedPhaseWorker(issue, read.root, read.gate, fact.Role, current, read.run) {
		if ReportExplainsQuiet(read.run.Claim.ActivityBackground, read.run.Claim.ActivityNextReminderAt, now) {
			return intake.Result{Unspent: true}, nil
		}
		if issue.ReleasedForWaitAt != nil && !fact.Waiting {
			return intake.Result{Unspent: true}, nil
		}
	}
	if !SilentPhaseWorker(issue, read.root, read.gate, fact.Role, current, read.run, fact.Bound, now) {
		return intake.Result{}, nil
	}
	// A step after the fact's is a turn taken since the sweep read; that silence is over, and a
	// later one is a later fact's.
	if read.run.Claim.Step.LastStep().After(fact.LastStep) {
		return intake.Result{}, nil
	}
	if fact.Waiting {
		return intake.Result{}, e.workerSilentWaiting(ctx, tx, read.scope, fact, now)
	}
	return intake.Result{}, e.repairSilence(ctx, tx, read.scope, read.root, read.run, read.entry, fact, now)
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
func (e *Engine) workerSilentWaiting(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.WorkerSilent, now time.Time) error {
	issue, current := s.issue, s.workPhase()
	if issue.ReleasedForWaitAt == nil {
		return nil
	}
	found := workerSilentRecord(issue, fact.Role, current, fact.LastStep, now.Sub(fact.LastStep), waitSilence, workerSilentWaitDid)
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: workerSilentNotice, Role: fact.Role, Phase: current, Reason: found}); err != nil {
		return err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker of an issue waiting on another issue was found silent past the day; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", current, "record", found)
	return nil
}

// workerSilentWaitDid is what the wait notice says the daemon did: nothing, and when it does.
const workerSilentWaitDid = "the daemon wrote no start row: the issue gave its admission slot back to wait on another issue, and a start would wait for that slot and hold the pod meanwhile. " +
	"The first sweep after the issue holds a slot again sends the worker its phase's task if it is still quiet; to reach it before then, message it"

// phaseWorkerRecord reads what both silence facts are decided from: the issue, its tree root, the
// tree's design gate, and the stored run of the named worker. The sweep cannot authorize a
// different claim of the same role or a worker whose completion already stands.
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
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return nil, err
	}
	// The run is the run of the agent that works the role's step, the claim of the step's open run
	// (StepWorker), and the role's own claim where its run is not open. A key that yields no claim
	// token has no run, and is passed over as admission's resumeSlottedWorkers passes over one. The
	// entry is the one that open run's start raised (record.RunOfStep, record.Run.Entry): a phase
	// worker's entry is its run's.
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	var step record.RunningStep
	var entry record.Run
	var token claim.Token
	found := false
	for _, open := range OpenStepsOf(*issue) {
		if open.Role != role {
			continue
		}
		selected, openRun := record.RunOfStep(runs, issue.Key, open)
		worker, err := record.RunWorker(project, issue.Key, open.Role, selected, openRun)
		if err != nil {
			return nil, nil
		}
		if swept == "" || worker == swept {
			step, entry, token, found = open, selected, worker, true
			break
		}
	}
	if !found {
		return nil, nil
	}
	// A declared wait the worker's run still holds (record.WaitEndCause answers no cause) explains
	// its quiet. Its end comes with no step of the worker's to move the fact's id (the session's
	// news, its time, new work queued), so the fact is left unspent, and the same fact applies once
	// the wait has ended.
	if entry.Wait != nil && entry.Wait.EndedAt == nil {
		cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, entry)
		if err != nil {
			return nil, err
		}
		if cause == "" {
			return &phaseWorkerReading{waits: true}, nil
		}
	}
	// The root is the issue as recorded where the issue is its own root; the worker's step is read
	// on the scope of its step's task, using the run snapshot already read above.
	root := issue
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	scope, err := scopeOfStepOn(*issue, stored, step)
	if err != nil {
		return nil, err
	}
	scope.attachRun(runs)
	issue = &scope.issue
	row, err := e.phaseRowOn(ctx, tx, scope.issue, scope.walk, role)
	if err != nil {
		return nil, err
	}
	owed, err := PhaseWorkerOwedTurn(ctx, e.store, e.cfg.RepositoryRenames, tx, *issue, scope.workPhase(), row)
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
	run, err := e.store.RoleRun(ctx, tx, token, *issue, role)
	if err != nil {
		return nil, err
	}
	return &phaseWorkerReading{scope: scope, root: *root, gate: record.TreeGate{Steps: e.cfg.Steps, Rows: gates}, run: run, entry: entry}, nil
}

// phaseWorkerReading is what phaseWorkerRecord answers: scope is the scope of the worker's step's
// task, whose copy of the issue is the issue every reader of the worker reads, and entry the open
// run of that step, whose entry the repair weighs the claim against. waits says the open run holds
// a declared wait that still stands, and then nothing else is read.
type phaseWorkerReading struct {
	scope TaskScope
	root  record.Issue
	gate  record.TreeGate
	run   record.RoleRun
	entry record.Run
	waits bool
}

// repairSilence writes the start row that sends the silent worker its work again and the
// architect's notice, choosing that start by the entry the open run of the role's step stands on,
// as every start path of a phase worker does (catch_up.go's readyWorkerTask, resume.go's booted).
// entry is that run, read once with the record the decision stands on (phaseWorkerRecord), below
// every skip workerSilent makes, so the run the rule is weighed against is the run whose work is
// sent.
//
// A claim behind that entry — the entry it was given is under the run's, and no queued start
// carries it (OwedEntry) — is sent the work of that entry at that entry (sendOwedEntry), the
// task the transition wrote on the run when it raised the number. It carries no mark (startMarks{}), as
// admission's send of the same work does (SendOwedEntry): not resend, because the claim is
// behind the entry and the machine's entry test passes the task on its own; not resumeTask,
// because the task is that entry's own work rather than the phase's resume; and not ruleResume,
// because the claim is live, so no launch budget of a claim whose session the daemon ended by rule is at
// risk. The phase's resume task would be the wrong prompt there: it says to carry the existing
// phase work on, and the completion it answered with would be refused as behind that entry.
//
// A claim level with that entry is sent the phase's resume task (ResumeTask), with the run's entry
// as its start row's fence and resend mark. The outbox sends its delivery at entry zero. The resume
// mark keeps the outbox from delivering a second prompt to a claim that holds its phase's task by
// the time the start runs (record.SuperviseRequest.ResumeTask). It waits for the issue's admission
// slot as the boot's level start does.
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
// A worker of a step whose role or model the deployment no longer defines is sent nothing: the
// step's start is handed to the workflow core, which refuses it (handLostStart), so the start stays
// owed and the controller is told once; the architect is still told of the silence, and its notice
// says that.
//
// The log line goes through warnOnCommit, so a fact that rolls back logs no repair.
func (e *Engine) repairSilence(ctx context.Context, tx pgx.Tx, s TaskScope, root record.Issue, run record.RoleRun, entry record.Run,
	fact intake.WorkerSilent, now time.Time,
) error {
	issue, current := s.issue, s.workPhase()
	given := GivenEntry(run, fact.Role)
	behind := OwedEntry(run, root, fact.Role, entry.Entry.Entry)
	lost, err := e.handLostStart(ctx, tx, s.of(fact.Role), fact.Role, current, taskPull{})
	if err != nil {
		return err
	}
	switch {
	case lost:
	case behind:
		if err := e.sendOwedEntry(ctx, tx, s, fact.Role, entry, nil, startMarks{}); err != nil {
			return err
		}
	default:
		resume, err := e.ResumeTask(ctx, tx, s.of(fact.Role))
		if err != nil {
			return err
		}
		if err := e.started(ctx, tx, s, fact.Role, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, reasserts: true}); err != nil {
			return err
		}
	}
	// A held worker that stopped as its hold says is up between turns with no task, so the work
	// goes with the hold, by the rule of every start (holdSentWorker), to the worker of the step of
	// s's task. A worker sent nothing is held with nothing.
	if !lost {
		if err := e.holdSentWorker(ctx, tx, s, fact.Role, entry.Claim, nil); err != nil {
			return err
		}
	}
	found := workerSilentRecord(issue, fact.Role, current, fact.LastStep, now.Sub(fact.LastStep), configuredSilence,
		workerSilentDid(lost, behind, entry.Entry.Entry, given))
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: workerSilentNotice, Role: fact.Role, Phase: current, Reason: found}); err != nil {
		return err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker nothing will prompt was found silent; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", current, "entry", entry.Entry.Entry, "given", given, "behind", behind, "lost", lost, "record", found)
	return nil
}

// workerSilentDid is what the notice says the daemon did: which work the start row sends, read
// from the entry the run names (entry) and the one the claim was last given (given), or that it
// wrote none, where the deployment no longer defines the step's role or model (lost). It names the
// start row and not a prompt: the outbox runs the start later, against the claim as it stands
// then, which no record this handler reads shows.
func workerSilentDid(lost, behind bool, entry, given int64) string {
	var did string
	switch {
	case lost:
		did = workerSilentLostDid
	case behind:
		did = fmt.Sprintf("the daemon wrote the start row that sends the work of phase entry %d its run names, which its claim, last given entry %d, never had", entry, given)
	case entry > 0:
		did = fmt.Sprintf("the daemon wrote the start row that sends the phase's task again, on phase entry %d its run names and its claim was already given", entry)
	default:
		did = "the daemon wrote the start row that sends the phase's task again"
	}
	return did + "."
}

// workerSilentLostDid is what the notice says the daemon did for a worker of a step whose role or
// model the deployment no longer defines (repairSilence).
const workerSilentLostDid = "the daemon wrote no start row: the deployment no longer defines the role or model of its step, " +
	"so its start is refused, and the project's controller is told of that once"

// configuredSilence is the bound the repair's notice says the silence passed: this deployment's
// `worker_silence_minutes`, named by its setting alone.
const configuredSilence = "this deployment gives a phase worker (worker_silence_minutes)"

// waitSilence is the bound the wait notice says the silence passed: WaitSilenceBound, which a
// worker of an issue the daemon records as waiting on another issue is judged by (SilenceBound),
// named with its length in hours.
var waitSilence = fmt.Sprintf("the daemon gives a phase worker of an issue it records as waiting on another issue (WaitSilenceBound, %d hours)",
	int(WaitSilenceBound.Hours()))

// workerSilentRecord is the notice's and the log line's text: what the daemon read, the bound the
// silence passed, then what the daemon did, which workerSilentDid or workerSilentWaitDid composes.
func workerSilentRecord(issue record.Issue, role claim.Role, current phase.Phase, lastStep time.Time, silent time.Duration, bound, did string) string {
	return fmt.Sprintf("%s's %s is a phase worker nothing will prompt: its process is up and between turns, it holds no task of %s, and its agent last stepped at %s, %s ago, past the bound %s, so %s.",
		issue.Key, role, current, lastStep.UTC().Format(time.RFC3339), silent.Round(time.Minute), bound, did)
}

// workerBackgroundStalled applies one intake.WorkerBackgroundStalled, deciding on the record read
// inside the fact's own transaction as workerSilent does, and returning store errors as it does.
// It writes one notice and no start row: nothing in the daemon tells a long job from a hung one,
// so the architect decides.
//
// The fact's identity is the stretch's start (internal/daemon's workerBackgroundEventID), which no
// later report of the same work moves, so a fact spent on a refusal is the stretch's last word.
// It is spent where the stretch it names has ended or begun again, which is a later fact's to
// tell, and where phaseWorkerRecord reads no such worker (the issue's generation moved, its role
// has no open step, or the swept claim is not that step's worker). While the same stretch stands,
// a refusal leaves it unspent (the rule of intake.Result's Unspent), and the next sweep applies
// the same fact again: a worker that takes turns while its job runs is often in one, or holds a
// task on its way, or has a start the outbox has not run, and its one notice would otherwise be
// spent on that moment. A claim refused for good while its stretch stands costs one fact
// transaction a sweep, each minute, for as long as the stretch does.
func (e *Engine) workerBackgroundStalled(ctx context.Context, tx pgx.Tx, fact intake.WorkerBackgroundStalled) (intake.Result, error) {
	read, err := e.phaseWorkerRecord(ctx, tx, fact.Issue, fact.Generation, fact.Role, fact.Claim)
	if err != nil || read == nil {
		return intake.Result{}, err
	}
	if read.waits {
		return intake.Result{Unspent: true}, nil
	}
	// A stretch of another start than the fact's is another stretch than the one the sweep
	// judged: the session said nothing runs and then reported work running again — it sends a
	// reading at its turns' ends, and an Oh My Pi session on each change of what it reads too
	// (packages/pi-legion/extensions/legion.ts, packages/claude-envoy/src/legion-phase-hook.ts) —
	// and its standing is a later fact's.
	if c := read.run.Claim; c == nil || !c.ActivityBackground || !c.ActivityBackgroundSince.Equal(fact.Since) {
		return intake.Result{}, nil
	}
	issue, now := read.scope.issue, e.now()
	current := read.scope.workPhase()
	if !BackgroundStalledWorker(issue, read.root, read.gate, fact.Role, current, read.run, fact.Bound, now) {
		return intake.Result{Unspent: true}, nil
	}
	found := workerBackgroundRecord(issue, fact.Role, current, fact.Kinds, fact.Since, now.Sub(fact.Since))
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.WorkerBackgroundStalledNotice, Role: fact.Role, Phase: current, Reason: found}); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker is waiting on background work that has stood past the bound; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", current, "record", found)
	return intake.Result{}, nil
}

// BackgroundStalledWorker is whether the record shows a claim unpromptedPhaseWorker holds whose
// session reports background work of its own running, with the stretch of reports that have each
// said so begun more than bound ago (record.RoleClaim.ActivityBackgroundSince): a session that
// reports at every turn's end and on each change of what it reads moves its newest report every
// few minutes, and the work has run since the stretch began. current is the phase of the selected
// task's step. This is the claim SilentPhaseWorker refuses for that report. The
// `worker-background-stalled` handler and admission's tick list (admit's silentWorkers) read it.
func BackgroundStalledWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, current phase.Phase, run record.RoleRun,
	bound time.Duration, now time.Time,
) bool {
	if !unpromptedPhaseWorker(issue, root, gate, role, current, run) {
		return false
	}
	c := run.Claim
	return c.ActivityBackground && PastBound(c.ActivityBackgroundSince, bound, now)
}

// workerBackgroundDid is what the notice says the daemon did: nothing, and why.
const workerBackgroundDid = "The daemon sent that worker nothing and will send it nothing for this: nothing can tell a background job that hung from a long one, so read what its session says it is waiting on and decide whether that work needs a decision of its own"

// workerBackgroundRecord is the notice's and the log line's text: what the daemon read, then
// workerBackgroundDid. since is when the stretch of reports that each said the work runs began,
// stood how long ago that was, and kinds what the newest of those reports named, which need not
// be what ran at since.
func workerBackgroundRecord(issue record.Issue, role claim.Role, current phase.Phase, kinds []string, since time.Time, stood time.Duration) string {
	return fmt.Sprintf("%s's %s, the worker of %s, is waiting on background work of its own: its session has reported background work running since %s, %s ago, and no report since has said that nothing runs, which is past the bound this deployment sets for it (worker_background_hours). %s %s.",
		issue.Key, role, current, since.UTC().Format(time.RFC3339), stood.Round(time.Minute), workerBackgroundKinds(kinds), workerBackgroundDid)
}

// workerBackgroundKinds is the sentence that names what the session's newest report named: its
// kinds, in its order, or a sentence of its own for a report that named none.
func workerBackgroundKinds(kinds []string) string {
	if len(kinds) == 0 {
		return "Its newest report names no kind of work."
	}
	return "Its newest report names " + strings.Join(kinds, ", ") + "."
}
