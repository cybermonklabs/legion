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
// read is the running process's. A reminder already due does not explain a worker's quiet.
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
// It is 24 hours, the longest wait a worker can declare. After that bound a waiting issue's
// quiet worker may appear in the controller's tick, and an idle-release backstop may wake its pod.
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
// issue. Admission's tick list (silentWorkers) and stalled-tree measure (workingTrees) use
// this rule. Neither sends the worker its phase task.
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

// unpromptedPhaseWorker is the half of SilentPhaseWorker that is not about a moment: a live claim
// of the worker of one of issue's steps that take work (OpenStepsOf), on an issue at work in a
// tree that does not linger, up and between turns, in no update round, holding no task it still
// works, with no acting stop and no queued start and recorded in root's tree. Ready and idle are
// both a process waiting to be prompted; the role, not the state, tells a fault from health. The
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

// logOnCommit writes one Info line once the fact's transaction commits (pg.OnCommit), so a
// fact rolled back writes nothing and one retried after a failed commit writes it once.
func (e *Engine) logOnCommit(ctx context.Context, msg string, args ...any) {
	pg.OnCommit(ctx, func() { e.log.Info(msg, args...) })
}

// warnOnCommit is logOnCommit at Warn, for a committed fact that stalls a round and tells nobody
// else: a log monitor keys on it where an Info line would drown.
func (e *Engine) warnOnCommit(ctx context.Context, msg string, args ...any) {
	pg.OnCommit(ctx, func() { e.log.Warn(msg, args...) })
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

func (e *Engine) lingerAt() time.Time { return e.now().Add(e.cfg.Linger) }
