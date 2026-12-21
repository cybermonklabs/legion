package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// correctStatuses queues the Dispatch status write for every issue of the project whose recorded
// Dispatch status is not the status of the phase it stands in (PhaseStatus). A status write the
// daemon lost — a row dropped, a crash between the phase change and the write, a write Dispatch
// refused for good — leaves the board showing one thing while the issue works another, and nothing
// else puts it back: the next write comes with the next phase change, which can be days away. The
// boot runs this, and so does the controller tick (statusRepairTick), so a lost write is put back
// without a restart. issues are the project's own: the tick's LiveIssues names the project, and
// the boot's read is the daemon's store, which holds no record of another project
// (internal/daemon's projectRecords).
//
// It skips an issue by these rules, in this order:
//
//  1. the daemon no longer works it (InWorkflow): its status is one the workflow does not run in,
//     or its phase is done. This clause alone keeps the repair off an issue parked at done, since
//     PhaseStatus(phase.Done) is "done" and the phase rule below would pass an issue standing
//     there with any other status. It is the whole protection for an issue a person reopened
//     under a record the daemon closed, which stands at phase done with a live status, so nothing
//     else may be relied on to hold it;
//  2. its phase has no status of its own (an empty PhaseStatus): the issue keeps what it shows;
//  3. its recorded Dispatch status is empty or out of the workflow (record.OutOfWorkflow). An
//     empty status would otherwise pass this walk, and the row it queued could never be written:
//     the outbox writes a status only where Dispatch shows the row's observed or target status
//     (daemon's (*outbox).status), which an empty observed status never matches;
//  4. the status recorded and the phase's status agree, so there is nothing to correct;
//  5. a sign_off or a close_root of the issue is under way in the daemon's API
//     (issuelock.Locks.Accepting): the route holds the issue's lock from its read of Dispatch
//     until its fact commits, and between its own write in Dispatch and that commit the record
//     still stands where the act found it, while the status Dispatch shows, once its event is
//     applied, is the act's. A correction queued then would write that phase's status over the
//     act's own write, and stand once the fact records the acceptance. The question never waits:
//     this runs under the fact lock the act's fact waits for. Its key goes in the run line's
//     accepting list;
//  6. its tree's root is missing from the records this run reads, or that tree is not running by
//     the one rule every reader of the question asks (record.TreeRuns, read here through
//     record.RunningRoots): its lifecycle is not open under the workflow, the root lingers after
//     its close, or the root is itself still waiting in the line for the tree to be opened. Its
//     key goes in the run line's passed-over list;
//  7. it already has an unfinished dispatch_status row of any kind (PendingStatusWrites), so a
//     write is on its way. Its key goes in the run line's pending list;
//  8. its recorded Dispatch status is an accepted one (record.AcceptedStatus), a step of another
//     root still waits on its request (PendingOn, a step the deployment gates, as
//     eachWaitingRoot asks), and that step's pending-basis seed is queued in this project's outbox
//     (record.Store.QueuedSeedSteps): the seed judges the acceptance Dispatch shows before any
//     repair writes over it (waitingSeedQueued). Its key goes in the run line's seeding list.
//
// Rules 5 to 8 come last, and in that order, because the run line names them as the issues the
// run would otherwise have repaired, which holds only once every other rule has been applied.
//
// Rule 8's read of the queued seeds comes right after rule 7's read of the pending status writes,
// in that order. A fact's transaction reads at read committed, and the outbox finishes a set-back
// that writes nothing and queues the seeds it owes in one commit (the daemon's finishUnwritten): a
// commit before both reads is caught by the seed read, and one between them by rule 7, whose read
// still holds the set-back. Read the other way round, a commit between them would leave neither
// read holding either row. Rule 8 skips one issue at a time, so no other issue's repair waits on
// it, and a root of another project never matches this project's own seeds, so the repair waits
// on no other daemon's lanes. A seed whose read keeps failing keeps the repair off that one
// ancestor while its step waits, as rule 7 does for a status row that keeps retrying, and the run
// line's seeding list names the issue each run. The rule holds on every attempt of the seed, not
// only its first, so a Dispatch that fails once cannot let the repair write first.
//
// Each repair writes its own log line, and every run writes one run line, including a run that
// queued nothing. Those two lines are all a reader has: the daemon's state carries
// record.Issue.Status, not record.Issue.DispatchStatus, and this repair adds no field to it. So an
// issue whose board status still differs after a run is one of six things, and the log says which:
// it is in the run line's accepting list, its passed-over list, its pending list or its seeding
// list, it has a repair line of its own, or it has none of the five — which by the rules above
// means its record holds a Dispatch status equal to its phase's, so what Dispatch shows and what
// the record says have come apart and the record is what to look at.
//
// The run first retires the identities of next changes' todo writes (record.StatusWriteID) whose
// outbox row is gone and whose write the issue's record has passed (record.Store.SweepStatusWrites):
// the event of such a write, if it landed, arrives already applied, and the consumer takes it with
// no identity (ownNextChangeWrite). The count it retired is logged at Debug.
//
// The repair tells nobody. The record cannot tell a person's move on the board from a write the
// daemon lost, so any notice would name both, and most of them would be the person's own move
// arriving a moment before its event.
func (e *Engine) correctStatuses(ctx context.Context, tx pgx.Tx, issues []record.Issue,
	running map[string]struct{}, trigger string) error {
	swept, err := e.store.SweepStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		e.log.Debug("workflow: the status repair retired the identities of next changes' todo writes the record passed", "trigger", trigger,
			"swept", swept)
	})
	pendingWrites, err := e.store.PendingStatusWrites(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	hasPendingWrite := make(map[string]bool, len(pendingWrites))
	for _, row := range pendingWrites {
		hasPendingWrite[row.Issue] = true
	}
	// After the read of the pending status writes, never before it (rule 8 above).
	queuedSeeds, err := e.store.QueuedSeedSteps(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	passedOver, pending, accepting, seeding := []string{}, []string{}, []string{}, []string{}
	queued := 0
	for _, issue := range issues {
		if !record.InWorkflow(issue) {
			continue
		}
		want := PhaseStatus(issue.Phase)
		if issue.Phase == phase.Verifying {
			want, err = e.storedVerifyingStatus(ctx, tx, issue)
			if err != nil {
				return err
			}
			if want == "" && issue.DispatchStatus != "" && issue.Status != issue.DispatchStatus {
				issue.Status = issue.DispatchStatus
				if err := e.WriteIssue(ctx, tx, issue); err != nil {
					return err
				}
			}
		}
		if want == "" || issue.DispatchStatus == "" || record.OutOfWorkflow(issue.DispatchStatus) || issue.DispatchStatus == want {
			continue
		}
		if e.cfg.IssueLocks.Accepting(issue.Key) {
			accepting = append(accepting, issue.Key)
			continue
		}
		if _, runs := running[issue.Tree]; !runs {
			passedOver = append(passedOver, issue.Key)
			continue
		}
		if hasPendingWrite[issue.Key] {
			pending = append(pending, issue.Key)
			continue
		}
		seeded, err := e.waitingSeedQueued(ctx, tx, issue, queuedSeeds)
		if err != nil {
			return err
		}
		if seeded {
			seeding = append(seeding, issue.Key)
			continue
		}
		// The row is enqueued here rather than through Engine.status, which returns without
		// enqueueing anything when the record's own Status already holds the status asked for. An
		// issue whose record says one thing while Dispatch shows another is exactly what this
		// repair is for, so that guard would drop the write it exists to make.
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(want, issue.DispatchStatus, "")); err != nil {
			return err
		}
		recorded := issue.DispatchStatus
		// Only Status moves. DispatchStatus keeps what Dispatch last showed, because its writers
		// stay the Dispatch event (Engine.keepStatus and the create) and
		// admit.(*Admission).recordObservation, which is what puts the record level again once the
		// daemon's own write echoes back from Dispatch. Writing it here would say the board shows
		// the new status before anything wrote it there, and the next run would then find nothing
		// to repair for a write that never left the outbox.
		if issue.Status != want {
			issue.Status = want
			if err := e.WriteIssue(ctx, tx, issue); err != nil {
				return err
			}
		}
		queued++
		e.logOnCommit(ctx, "workflow: the status repair queues the status of the issue's phase", "issue", issue.Key,
			"phase", issue.Phase, "recorded", recorded, "wrote", want)
	}
	// The lists are sorted so that the same state writes the same line, whatever order the store
	// returned the issues in.
	slices.Sort(passedOver)
	slices.Sort(pending)
	slices.Sort(accepting)
	slices.Sort(seeding)
	e.logOnCommit(ctx, "workflow: the status repair ran", "trigger", trigger, "queued", queued,
		"passedOver", passedOver, "pending", pending, "accepting", accepting, "seeding", seeding)
	return nil
}

// waitingSeedQueued is rule 8 of correctStatuses for issue: its recorded Dispatch status is an
// accepted one (record.AcceptedStatus), and a step of another root that waits, closed, on its
// request (PendingOn), a step the deployment gates (gatesStep), has its pending-basis seed among
// queued, the seeds this project's outbox holds (record.Store.QueuedSeedSteps). The steps are read
// only for an issue whose recorded status passes the first test.
func (e *Engine) waitingSeedQueued(ctx context.Context, tx pgx.Tx, issue record.Issue, queued map[record.SeedStep]struct{}) (bool, error) {
	if !record.AcceptedStatus(issue.DispatchStatus) {
		return false, nil
	}
	waiting, err := PendingOn(ctx, e.store, tx, issue.Key)
	if err != nil {
		return false, err
	}
	for _, gate := range waiting {
		if !e.gatesStep(gate.Step) {
			continue
		}
		if _, seeded := queued[record.SeedStep{Issue: gate.Issue, Kind: record.OutboxKindPendingBasisSeed, Step: gate.Step.OrSpec()}]; seeded {
			return true, nil
		}
	}
	return false, nil
}

// statusRepairTick runs the status repair on the controller's periodic tick, which is what puts a
// lost status write back without a daemon restart. Its period is controller_wake_interval_seconds,
// an hour by default, with the first tick a minute after the runtime starts. The same tick is the
// backstop of every event that judges a merged issue's close (D15): verifying issues and eligible
// open next changes have their checks read again and are judged (judgeEachOnChecks). The read
// also reads their children from Dispatch. The tick's first run of each UTC day tells the owning
// architect of each issue that still waits what holds its close (tellEachStanding), and the controller of each
// request whose merge Legion cannot tell (tellEachMergeUnread). It returns the zero
// intake.Result. The workflow's one other part of the tick, which the engine runs before this,
// records each todo reading whose source proves it a closed member's stale todo (keepStaleTodo).
//
// It reads the project's live records (LiveIssues), not every record the project keeps, because a
// fact's cost must not grow with the done records a project holds for good
// (admit's TestAFactReadsAsManyRowsWhateverNumberOfFinishedRecordsTheProjectKeeps, which the tick
// is one of the facts of). The repair selects the same issues from either list: every issue it can
// act on is short of phase done, which LiveIssues holds, and a root LiveIssues leaves out is one
// whose own record is done and holds no slot, whose tree has closed and lingers — so the issue
// under it is passed over either way, by the missing root rather than by the tree-runs rule. The
// boot reads the whole table once for its resume and hands the repair that list (booted).
func (e *Engine) statusRepairTick(ctx context.Context, tx pgx.Tx) (intake.Result, error) {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	running, err := record.ReadRunningRoots(ctx, tx, e.store, e.cfg.Project, issues, e.cfg.Steps)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.correctStatuses(ctx, tx, issues, running, "tick"); err != nil {
		return intake.Result{}, err
	}
	if err := e.judgeEachOnChecks(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellEachStanding(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellEachMergeUnread(ctx, tx)
}
