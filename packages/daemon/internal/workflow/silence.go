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

const workerSilentNotice record.NoticeKind = "worker-silent"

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
	if read.run.Claim.Step.LastStep().After(fact.LastStep) {
		return intake.Result{}, nil
	}
	if fact.Waiting {
		return intake.Result{}, e.workerSilentWaiting(ctx, tx, read.scope, fact, now)
	}
	return intake.Result{}, e.repairSilence(ctx, tx, read.scope, read.root, read.run, read.entry, fact, now)
}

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

const workerSilentWaitDid = "the daemon wrote no start row: the issue gave its admission slot back to wait on another issue, and a start would wait for that slot and hold the pod meanwhile. " +
	"The first sweep after the issue holds a slot again sends the worker its phase's task if it is still quiet; to reach it before then, message it"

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
	if entry.Wait != nil && entry.Wait.EndedAt == nil {
		cause, err := record.WaitEndCause(ctx, e.store, tx, *issue, entry)
		if err != nil {
			return nil, err
		}
		if cause == "" {
			return &phaseWorkerReading{waits: true}, nil
		}
	}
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

type phaseWorkerReading struct {
	scope TaskScope
	root  record.Issue
	gate  record.TreeGate
	run   record.RoleRun
	entry record.Run
	waits bool
}

func (e *Engine) repairSilence(ctx context.Context, tx pgx.Tx, s TaskScope, root record.Issue, run record.RoleRun, entry record.Run,
	fact intake.WorkerSilent, now time.Time,
) error {
	issue, current := s.issue, s.workPhase()
	given := GivenEntry(run, fact.Role)
	behind := OwedEntry(run, root, fact.Role, entry.Entry.Entry)
	if behind {
		if err := e.sendOwedEntry(ctx, tx, s, fact.Role, entry, nil, startMarks{}); err != nil {
			return err
		}
	} else {
		resume, err := e.ResumeTask(ctx, tx, s.of(fact.Role))
		if err != nil {
			return err
		}
		if err := e.started(ctx, tx, s, fact.Role, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, reasserts: true}); err != nil {
			return err
		}
	}
	if err := e.holdSentWorker(ctx, tx, s, fact.Role, entry.Claim, nil); err != nil {
		return err
	}
	found := workerSilentRecord(issue, fact.Role, current, fact.LastStep, now.Sub(fact.LastStep), configuredSilence, workerSilentDid(behind, entry.Entry.Entry, given))
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: workerSilentNotice, Role: fact.Role, Phase: current, Reason: found}); err != nil {
		return err
	}
	e.warnOnCommit(ctx, "workflow: a phase worker nothing will prompt was found silent; its architect is told",
		"issue", issue.Key, "role", fact.Role, "phase", current, "entry", entry.Entry.Entry, "given", given, "behind", behind, "record", found)
	return nil
}

func workerSilentDid(behind bool, entry, given int64) string {
	var did string
	switch {
	case behind:
		did = fmt.Sprintf("the daemon wrote the start row that sends the work of phase entry %d its run names, which its claim, last given entry %d, never had", entry, given)
	case entry > 0:
		did = fmt.Sprintf("the daemon wrote the start row that sends the phase's task again, on phase entry %d its run names and its claim was already given", entry)
	default:
		did = "the daemon wrote the start row that sends the phase's task again"
	}
	return did + ". A suspension the operator or the controller holds over the agent refuses that start when the outbox runs it"
}

const configuredSilence = "this deployment gives a phase worker (worker_silence_minutes)"

var waitSilence = fmt.Sprintf("the daemon gives a phase worker of an issue it records as waiting on another issue (WaitSilenceBound, %d hours)",
	int(WaitSilenceBound.Hours()))

func workerSilentRecord(issue record.Issue, role claim.Role, current phase.Phase, lastStep time.Time, silent time.Duration, bound, did string) string {
	return fmt.Sprintf("%s's %s is a phase worker nothing will prompt: its process is up and between turns, it holds no task of %s, and its agent last stepped at %s, %s ago, past the bound %s, so %s.",
		issue.Key, role, current, lastStep.UTC().Format(time.RFC3339), silent.Round(time.Minute), bound, did)
}

func (e *Engine) workerBackgroundStalled(ctx context.Context, tx pgx.Tx, fact intake.WorkerBackgroundStalled) (intake.Result, error) {
	read, err := e.phaseWorkerRecord(ctx, tx, fact.Issue, fact.Generation, fact.Role, fact.Claim)
	if err != nil || read == nil {
		return intake.Result{}, err
	}
	if read.waits {
		return intake.Result{Unspent: true}, nil
	}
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

const workerBackgroundDid = "The daemon sent that worker nothing and will send it nothing for this: nothing can tell a background job that hung from a long one, so read what its session says it is waiting on and decide whether that work needs a decision of its own"

func workerBackgroundRecord(issue record.Issue, role claim.Role, current phase.Phase, kinds []string, since time.Time, stood time.Duration) string {
	return fmt.Sprintf("%s's %s, the worker of %s, is waiting on background work of its own: its session has reported background work running since %s, %s ago, and no report since has said that nothing runs, which is past the bound this deployment sets for it (worker_background_hours). %s %s.",
		issue.Key, role, current, since.UTC().Format(time.RFC3339), stood.Round(time.Minute), workerBackgroundKinds(kinds), workerBackgroundDid)
}

func workerBackgroundKinds(kinds []string) string {
	if len(kinds) == 0 {
		return "Its newest report names no kind of work."
	}
	return "Its newest report names " + strings.Join(kinds, ", ") + "."
}
