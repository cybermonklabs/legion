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
