package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func PhaseFinished(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue) (bool, error) {
	pr, err := phaseFinishedByRun(ctx, store, renames, tx, issue.Key, issue.Phase)
	return pr != nil, err
}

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

func PastBound(at time.Time, bound time.Duration, now time.Time) bool {
	if at.IsZero() || bound <= 0 {
		return false
	}
	return at.Add(bound).Before(now)
}

// read is the running process's. A reminder already due does not explain a worker's quiet.
func ReportExplainsQuiet(background bool, nextReminder time.Time, now time.Time) bool {
	return background || nextReminder.After(now)
}

// It is 24 hours, the longest wait a worker can declare. After that bound a waiting issue's
// quiet worker may appear in the controller's tick, and an idle-release backstop may wake its pod.
const WaitSilenceBound = 24 * time.Hour

func SilenceBound(issue record.Issue, configured time.Duration) time.Duration {
	if issue.ReleasedForWaitAt != nil {
		return WaitSilenceBound
	}
	return configured
}

// issue. Admission's tick list (silentWorkers) and stalled-tree measure (workingTrees) use
// this rule. Neither sends the worker its phase task.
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

// BackgroundStalledWorker is whether an unprompted phase worker's session has reported
// background work continuously for longer than bound. The age is measured from the first
// report in that stretch (record.RoleClaim.ActivityBackgroundSince), not the newest report.
// Admission uses this rule in the controller's tick list (silentWorkers).
func BackgroundStalledWorker(issue, root record.Issue, gate record.TreeGate, role claim.Role, current phase.Phase, run record.RoleRun,
	bound time.Duration, now time.Time,
) bool {
	if !unpromptedPhaseWorker(issue, root, gate, role, current, run) {
		return false
	}
	c := run.Claim
	return c.ActivityBackground && PastBound(c.ActivityBackgroundSince, bound, now)
}

// last three terms are StartFor's, read the other way, so no claim already covered by a start
// is named. Both SilentPhaseWorker and BackgroundStalledWorker use this test. current is the
// phase of the selected task's step, not issue.Phase, which can describe another task's work.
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

func PhaseWorkerOwedTurn(ctx context.Context, store record.Store, renames ghrepo.Renames, tx pgx.Tx, issue record.Issue, current phase.Phase,
	row record.PhaseRow,
) (bool, error) {
	finished, err := phaseFinishedByRun(ctx, store, renames, tx, issue.Key, current)
	if err != nil || finished != nil {
		return false, err
	}
	return row.CompletedAt.IsZero(), nil
}

// phaseWorkerReading holds the worker's task scope, tree and gate, the claim's run view
// and the open step run that names its entry. A standing declared wait returns only waits.
type phaseWorkerReading struct {
	scope TaskScope
	root  record.Issue
	gate  record.TreeGate
	run   record.RoleRun
	entry record.Run
	waits bool
}

// phaseWorkerRecord reads the step and claim the plugin's task answer and the older-plugin
// boot recovery use to decide which task the worker owes. It finds the requested claim's
// own step, not another claim of the same role, and excludes completed work.
func (e *Engine) phaseWorkerRecord(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, requested claim.Token) (*phaseWorkerReading, error) {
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
	// A worker's entry comes from the run of its step, not from another step of the same role.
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
		if requested == "" || worker == requested {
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
	// The root is the issue as recorded where the issue is its own root; the worker's step is
	// read on its task's scope, using the run snapshot already read above.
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

func (e *Engine) enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueueAt(ctx, tx, issue, payload, e.now())
}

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

func (e *Engine) logOnCommit(ctx context.Context, msg string, args ...any) {
	pg.OnCommit(ctx, func() { e.log.Info(msg, args...) })
}

func (e *Engine) warnOnCommit(ctx context.Context, msg string, args ...any) {
	pg.OnCommit(ctx, func() { e.log.Warn(msg, args...) })
}

func refused(code, message string) intake.Result {
	return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: code, Message: message}}
}

func refusedLingering(issue record.Issue, request string) intake.Result {
	return refused("TREE_LINGERING", fmt.Sprintf("the tree %s is lingering after it left the workflow, so %s of %s changed nothing", issue.Tree, request, issue.Key))
}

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

func (e *Engine) lingerAt() time.Time { return e.now().Add(e.cfg.Linger) }
