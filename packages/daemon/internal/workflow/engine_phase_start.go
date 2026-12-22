package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// followsSignOff takes what the task's move into to finds of the owner's sign-off
// (record.Store.TakeSignOff): only the first move into merging at the generation of the latest
// sign-off takes it, and the take is undone with the move's transaction. The sign-off it takes is
// the one of the last acceptance at or before the place the move leaves (signedOffPlace).
func (e *Engine) followsSignOff(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) (record.SignOffTaken, error) {
	if to != phase.Merging {
		return record.SignOffTaken{}, nil
	}
	place, ok := signedOffPlace(s.walk)
	if !ok {
		return record.SignOffTaken{}, nil
	}
	return e.store.TakeSignOff(ctx, tx, s.taskID, place)
}

// signedOffPlace is the place of the last owner's acceptance of w's task at or before the step
// it stands at, or before the merge where it stands at no step: the acceptance whose sign-off
// releases the merge. A walk with no plan rows has one acceptance, at its first place of accepting.
func signedOffPlace(w Walk) (record.TaskPlace, bool) {
	if !w.Stored {
		return w.PlaceOf(phase.Accepting)
	}
	last := len(w.Steps)
	if w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 && w.Place.Position <= len(w.Steps) {
		last = w.Place.Position
	}
	for at := last; at >= 1; at-- {
		if w.Steps[at-1].Role == "acceptance" {
			return record.TaskPlace{Kind: record.PlaceStep, Position: at}, true
		}
	}
	return record.TaskPlace{}, false
}

// UnprovedStartLine is the line of a merger's start that carries no sign-off mark because the
// backfill could prove neither that an earlier release's sign-off was owed nor that it was used.
// The line does not say which queue the launch waits in: a waiting message or a charged death
// still puts it first (supervise's WakeQueue).
const UnprovedStartLine = "workflow: the merger's start has no proved sign-off priority: the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"

// logUnprovedStart names, once its move has committed, the merger's start of s that carries no
// sign-off mark for an unproved sign-off (record.SignOffTaken.Unproved): the issue, its generation,
// the merger's claim, the reason and the count of such starts since this engine was built. The
// take cleared the sign-off with the move, so no later move names it again.
func (e *Engine) logUnprovedStart(ctx context.Context, s TaskScope, reason string) error {
	merger, err := stepClaim(s.issue, s.issue.Key, claim.RoleMerger)
	if err != nil {
		return err
	}
	issue, generation := s.issue.Key, s.issue.Generation
	pg.OnCommit(ctx, func() {
		e.log.Warn(UnprovedStartLine, "issue", issue, "generation", generation, "claim", string(merger), "reason", reason,
			"sinceBoot", e.unprovedStarts.Add(1))
	})
	return nil
}

// moveStart is what a caller of startMove says of its move: into, the phase the move entered;
// role, the role whose handoff startMove clears and whose worker start starts there with start,
// what the start tells and raises (record.WaitedStart: the report of the step that ended as
// startReport writes it, with the pull request, the move's reason, the phase the move left and
// whether it went back, Walk.MovesBack), which a step that waits for its agent keeps whole for the
// start after the wait; notices, the notice of the move, and for the move of a join the end of each
// of its steps (endNotices), which Engine.notice sends after the news and of which a zero Notice is
// left unsent; and skipsMergeForward, a move that leaves the record's merge forward as it stands,
// where every other move applies the merge policy of the phase it entered (mergeForwardOnEntry).
type moveStart struct {
	into              phase.Phase
	role              claim.Role
	start             record.WaitedStart
	notices           []record.Notice
	skipsMergeForward bool
	// pull is the start's decision where its caller read an open run or the new run's own row.
	// The historical pr argument remains the move's judgement until a new start decides its own.
	pull taskPull
	// owedEffect is the workflow core's id of the owe_task effect the start carries out
	// (startMarks.owedEffect), 0 for a move the core did not owe.
	owedEffect int64
	// obligation is the exact original episode this move's start carries.
	obligation           *record.ObligationRef
	obligationGeneration uint64
	// take is the workflow core's take of the merge GitHub already made of the task's selected pull
	// request, takeRow, at this move into merging (its take_merge, carried by Engine.TakeMerge), nil
	// for a move that takes nothing. core says the workflow core chose the move (its carriers:
	// EnterStep, the release it carries, TakeMerge), so the move hands no entry back to it.
	take    *record.MergeTake
	takeRow *record.PullRequest
	core    bool
}

// startMove starts what the move of s's task into move.into starts once the move is written, on s,
// the scope of that task as the move left it (the stored issue and the task's walk), with pr, the
// pull request of s's task as the caller read it, nil for none. It is the one body of that part of
// a move, which every move of the table that enters the phase its row names (transition) and the
// release of a parent held before its retro (StartHeldRetro) both run, so each change to it reaches
// both; what one caller does otherwise its call says, beside it. In its order:
//
//   - The end of the waits on issue, where the move leaves it accepted (record.Accepted): an issue
//     the daemon moves into retro or merging leaves R1's first condition, and every step of another
//     root that waits on it as an ancestor ends its wait (endPendingOn, movedAccepted;
//     dispatch://INFRA-3320). A step that stands open on it stays open (R3). The release hands in
//     its parent standing in its retro or its merge with no hold, so accepted as the pass of its
//     last step makes it.
//   - The clear of the handoff move.role reported for its previous phase (clearHandoff), so that
//     role's recorded handoff is always its current phase's.
//   - The start of the step of the phase entered. A merge the workflow core takes at this move
//     (move.take, its take_merge) leaves no merger to start: nobody runs that merge, so no run of its
//     step starts and its record is written whole, start and end (recordMergeMade), on the pull
//     request the core's take names. A pull request merged into another issue's branch leaves no
//     merger either (startStandingStep). The engine's own move into merging (a table's move or a
//     held parent's release the core did not carry) onto an own pull request already merged to main
//     hands that entry to the core (handMergeEntry, the merge_entry cause), which takes the merge or
//     not; a task with no own pull request hands the merge of the linked pull request it waits on
//     instead (linkedMergeOfTask). Where the core took, the take carried the whole merge step and the
//     retro, and the move ends with its news and notices. Every other move starts what a move into
//     its phase starts (start): the phase's worker, the merger among them where the core took no
//     merge GitHub already made (its close held by a link or the boot), and for accepting, whose
//     role is the architect, a child's failed architect started again and the accepting step. The
//     merger's start that the first move into merging after the owner's latest sign-off owes carries
//     that sign-off's mark (followsSignOff). One whose earlier-release sign-off the backfill could
//     not prove carries none, and the log names it (logUnprovedStart).
//   - On the line of the retro beside the merge, a move into merging gives the implementer the
//     retro of the run as a task of no phase beside the merger it started, or beside a merge the
//     core takes, before the take, so the retro goes on whether the take is early or the issue's
//     last (giveRetroBesideMerge, with taken: retroMergedTask says nothing of where the issue goes).
//   - The reconcile of the tree's news (queueMovedNews), then the move's notice.
//   - The merge forward (mergeForwardOnEntry): a move into the task's implementation step drops
//     it, a move while another role's merge forward of the head is open holds the worker it
//     starts, and a move at a head held in a confirmed conflict asks for it where the merge comes
//     next or where an ask made at the implementation step no longer covers the step the task
//     stands at. It comes after the start, so the worker of the phase entered is started before
//     the hold that tells it to wait for the merge.
//   - The take the workflow core chose, where it chose one (move.take, takeCarried): the task done
//     at its merge, the issue where its other tasks put it for an early take, and for the issue's
//     last the issue in verifying, whose judge (judgeClose) alone closes it. The engine judges no
//     take here: a merge into another issue's branch takes nothing, and the issue stays in merging
//     until a person for a root, or a person or its architect for a child, writes done and ends the
//     standing step. The issues beneath the issue are a term of what its close waits for
//     (record.CloseFacts.Beneath), so the issue waits for them in verifying, and the document of its
//     close wait names them (verifyingEntered).
func (e *Engine) startMove(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, move moveStart) error {
	issue, w := s.issue, s.walk
	if record.Accepted(issue) {
		if err := e.endPendingOn(ctx, tx, issue.Key, movedAccepted(issue.Key, move.into)); err != nil {
			return err
		}
	}
	if err := e.clearHandoff(ctx, tx, issue, w, move.role); err != nil {
		return err
	}
	// Taken before the branch, so a merge the core takes consumes the sign-off too and leaves it to
	// no later merger start.
	taken, err := e.followsSignOff(ctx, tx, s, move.into)
	if err != nil {
		return err
	}
	pull := move.pull
	ownAbsenceKnown := false
	switch {
	case move.take != nil:
		// The merger and the retro beside it work the core's decision, the pull request its take
		// names, never a row ranked again here.
		pull, pr = decidedPull(move.takeRow), move.takeRow
	case move.into == phase.Merging:
		// The merger and the retro beside it work this new decision, not an ended run's row. A
		// carried decision can name no pull request even when an own row now exists, so only a
		// decision this start made knows the task has none (linkedMergeOfTask).
		wasDecided := pull.decided
		if pull, err = e.startPull(ctx, tx, s, pull); err != nil {
			return err
		}
		pr = pull.row
		ownAbsenceKnown = pr == nil && !wasDecided && pull.decided
	}
	if move.into == phase.Merging && move.take == nil && !move.core {
		entry := pr
		if entry == nil {
			if entry, err = e.linkedMergeOfTask(ctx, tx, s, ownAbsenceKnown); err != nil {
				return err
			}
		}
		if record.IssueMerged(entry) {
			took, err := e.handMergeEntry(ctx, tx, s, entry)
			if err != nil || took {
				if err == nil {
					err = e.movedNews(ctx, tx, issue, move.notices)
				}
				return err
			}
		}
	}
	switch {
	case move.take != nil:
		if err := e.recordTakenStep(ctx, tx, s, pull); err != nil {
			return err
		}
	case record.MergedInMerging(pr, move.into) && pr.MergedIntoIssueBase:
		if err := e.startStandingStep(ctx, tx, s, pull); err != nil {
			return err
		}
	default:
		if err := e.startWith(ctx, tx, s, move.role, move.start, startMarks{afterSignOff: taken.Owed, owedEffect: move.owedEffect, obligation: move.obligation, obligationGeneration: move.obligationGeneration}, pull); err != nil {
			return err
		}
		if taken.Unproved != "" && move.role == claim.RoleMerger {
			if err := e.logUnprovedStart(ctx, s, taken.Unproved); err != nil {
				return err
			}
		}
	}
	if w.RetroBesideMerge && move.into == phase.Merging {
		if err := e.giveRetroBesideMerge(ctx, tx, s, pr, move.take != nil); err != nil {
			return err
		}
	}
	if err := e.movedNews(ctx, tx, issue, move.notices); err != nil {
		return err
	}
	if !move.skipsMergeForward {
		if err := e.mergeForwardOnEntry(ctx, tx, s); err != nil {
			return err
		}
	}
	if move.take == nil {
		return nil
	}
	return e.takeCarried(ctx, tx, s, pr, appliedMergeOf(ctx, issue.Key), move.take.Final)
}

// movedNews reconciles the tree's news after a move of issue (queueMovedNews), then tells each of
// notices, the move's.
func (e *Engine) movedNews(ctx context.Context, tx pgx.Tx, issue record.Issue, notices []record.Notice) error {
	if err := e.queueMovedNews(ctx, tx, issue); err != nil {
		return err
	}
	for _, told := range notices {
		if err := e.notice(ctx, tx, issue.Key, told); err != nil {
			return err
		}
	}
	return nil
}

// handMergeEntry hands the workflow core the engine's own entry of s's task into its merge, where pr,
// the pull request the move selected, or for a task with no own pull request the linked pull request
// whose merge it waits on (linkedMergeOfTask), already merged to main (S5, INFRA-3570: the
// merge_entry cause, Events.Merge), and answers whether the core took that merge. The core decides on
// pr as the entry's selection; a take it makes is carried before this answer (Engine.TakeMerge), with
// the whole merge step and the retro beside it (recordHandedEntry), and the move starts nothing more.
// Where the core takes nothing (a hold of the issue's close keeps the issue-final take) the move
// starts its merger as any move into merging does. A core that holds the issue for its plan's
// unrecorded needs takes nothing either, as it answers every other merge cause (pastTheSinksHold),
// and the move starts its merger, whose start that hold defers (giveStarts). The cause spends no key
// (Core.Spent), so a later entry on the same pull request is decided again.
func (e *Engine) handMergeEntry(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (bool, error) {
	key := fmt.Sprintf("merge_entry:%s:%d:%s:%s#%d", s.issue.Key, s.issue.Generation, s.walk.Task, pr.Repo, pr.Number)
	decided, err := e.coreEvents.Merge(context.WithValue(ctx, handedEntryKey{}, handedEntry{issue: s.issue.Key, task: s.walk.Task}), tx,
		s.issue.Key, key, s.taskID.String(), pr, coreworkflow.CauseMergeEntry, e.now())
	if err = pastTheSinksHold(err); err != nil {
		return false, err
	}
	return decided.Taken, nil
}

// markRunStarted records that issue's run started now, at its own first phase: the run of issue
// and the run each issue above it in its tree stands in (record.Above), since a run is started by
// its own first phase or by the first phase of an issue beneath it. A tree's root has none above
// it, so its tree's members are not read. A run the record already holds as started keeps its
// first moment (record.Store.MarkRunStarted), so a parent started by its child keeps that start at
// its own first phase. A run with no start takes one at which each merge of its set that the
// record holds counts, each of which it counted while it had none (runStart), so that merge stays
// the run's (decision dispatch://INFRA-5910/comment/0d33da28-d342-4987-8e3d-3796f2b7b54a). A run
// its first phase starts walks the retro beside the merge (record.RunRetro.RetroBesideMerge). It is
// what the close reads to decide that the run owes its retro (retroAtClose), and what places a
// change GitHub made to a pull request of the set in or out of the run (changedInRun).
func (e *Engine) markRunStarted(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	now := e.now()
	mark := func(started record.Issue) error {
		run, err := e.store.RunRetro(ctx, tx, started.Key, started.Generation)
		if err != nil {
			return err
		}
		at := now
		if run == nil {
			if at, err = e.runStart(ctx, tx, started, now); err != nil {
				return err
			}
		}
		return e.store.MarkRunStarted(ctx, tx, started.Key, started.Generation, started.Tree, at, true)
	}
	if err := mark(issue); err != nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, above := range record.Above(issue, members) {
		if err := mark(above); err != nil {
			return err
		}
	}
	return nil
}

// markRunStartedAtRetro writes the start of issue's run where its retro step starts, at now, and
// the record holds no row of the run (record.Store.RunRetro): the record a release before this
// one wrote of a run that runs at the release, which no first phase of this release started. The
// start is the one a first phase writes (runStart, record.Store.MarkRunStarted), so a merge of the
// set the run counted while it had no start, a linked one recorded past its first phase among
// them, stays a merge of the run (decision
// dispatch://INFRA-5910/comment/0d33da28-d342-4987-8e3d-3796f2b7b54a), and the leave opens the
// check of each of them (mergesOfRun). A run the record holds a row of keeps that row,
// its tree and its start as they stand. A run with no row walks the line of the release before
// (record.StoredPlan.RetroBesideMerge) and stands in its retro now, so the row it writes keeps that
// line (record.RunRetro.RetroBesideMerge false). The retro's own start is the caller's to write
// after it (startStep, record.Store.MarkRetroStarted).
func (e *Engine) markRunStartedAtRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, now time.Time) error {
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil || run != nil {
		return err
	}
	at, err := e.runStart(ctx, tx, issue, now)
	if err != nil {
		return err
	}
	return e.store.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, false)
}

// queueMovedNews queues the reconcile of issue's tree's news of its approved design
// (record.QueueDesignNews) when the move just written leaves the holder of issue's phase owed news
// (record.OwedNews over the record as the move leaves it). A phase worker's start carries what its
// holder is owed (the daemon's start executor), but no start carries news into accepting, since
// the engine starts no architect (start): the reconcile is what sends an owed member in accepting
// its news, as a task to the architect that owns it, beside the phase-finished notice. A move into
// any other phase queues it too, so news whose change set no start could carry yet is sent once
// the reconcile has recorded it.
//
// Each release out of held calls it after the start of the phase it releases into, as a move does
// (startAtFirstStep, retryPhase, StartHeldRetro): a hold owes the issue nothing (record.OwedNews names a
// held issue UntoldHeld), so a version approved while it was held can reach the holder of the
// phase entered with no change set recorded, which that start cannot carry and the reconcile
// records and sends.
//
// The check reads the record as the move's start leaves it. A start the fact hands the workflow core
// (handOff) is made, or held on the core's wait for its agent, only at the fact's settle
// (giveStarts), so where the fact holds a hand-off of issue the check waits for it (afterStarts):
// read before the start, it would find the holder owed news its start carries.
func (e *Engine) queueMovedNews(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if afterStarts(ctx, issue.Key, func(ctx context.Context, tx pgx.Tx) error { return e.queueMovedNews(ctx, tx, issue) }) {
		return nil
	}
	facts, err := record.TreeNewsFacts(ctx, e.store, tx, e.cfg.Steps, issue.Tree)
	if err != nil {
		return err
	}
	if _, owes := record.OwedNews(facts).Member(issue.Key); owes {
		return record.QueueDesignNews(ctx, e.store, tx, issue.Tree, e.now())
	}
	return nil
}

// StartFirstPhase starts the first phase of one issue the waiting line has just given a slot to.
// For a child it also starts the child's own architect, which owns the child while it holds its
// role, and tells the architect above the child that it started (ChildStartedNotice). It is the
// half of the old gate-opening behaviour that needs a slot, and it is deliberately the only half
// here.
//
// It is the one place a child's first phase starts the child's architect (a later phase start
// starts a failed one again, reviveArchitect), because every door into a child's run — an
// architect's release_children or rerun_child, a person's todo under a live tree, the close of the
// last issue a child waited on — reaches the child's first phase only here. A start in each door
// would start an architect for a child that then waits at admitted for a slot, and build a pod
// for it. The start is the plain one (gateOpened's), with no task: the architect's catch-up at
// its launch's ready tells it the child and every issue under it (claimReady). Starting a claim
// that already exists resumes its session, so a child that comes back — a rerun, a person's move
// back to todo — gets the architect that worked it before (in a new session once supervise's
// Machine.forgetSession has dropped the old one). A root's architect is admission's, started
// when its tree was admitted, so a root's first phase starts no architect.
//
// It replaces the two doors that used to start a first phase themselves, the gate's opening
// (advanceAdmittedTree) and a child's release (enterChild), which are gone. Neither could stay:
// an issue that started at its gate's opening would be in a worker phase with no slot, and would
// then join the line's first part by the moment its gate opened rather than by its tree root's
// Dispatch rank, so a tree that keeps filing children would take the slots a higher-ranked root
// is waiting for. An issue that has not started waits at admitted in the line's second part,
// which is ordered by that rank, and this is where it starts.
//
// Choosing the issues — a member of a live tree, standing where enterChild left it
// (phase.Admitted) with its tree's design gate open and no unfinished Dispatch issue of its own
// — happens outside the cap loop, once per admission pass, over the facts that pass already read
// (record.Waiting and the mirror rows admission loads beside it). That selection needs no slot
// and costs nothing, so a pass that stops at a held candidate still makes it, and the state's
// `blocked` still reports exactly what the deciders decided.
//
// The start itself, the child's architect's start, its log line and the notice all say that the
// issue starts its first step, so all of them wait for the slot and travel together: told for an
// issue that got no slot, the notice would tell the architect above the child that a child began
// work it has not begun, and the architect would run for a child that does none. A pass that stops
// at a held candidate therefore withholds the starts and the notice of them alike, which is the
// honest set. The notice names the phase the move reached (phaseNow), the first step of the child's
// plan, which is planning only on today's default steps.
//
// waited is every issue the mirror row still names, in Dispatch's own order, all of them done by
// now — or empty, when the issue named none or someone took its blocked-by links off while it
// waited, which the notice's reason says instead. A child's move out of admitted tells nobody
// (noticeFor), so this child-status is the one notice of its start. A tree's own root gets no
// notice here: the architect this would tell is the root's own, which the phase-finished of the
// move out of admitted already tells (noticeFor).
//
// A first step no role may start (Walk.lostAt) starts nothing: the move into
// it (startReady) stops the task where it stands, at admitted, and holds the issue where no other
// task of it runs (stopLostRole), whose owner the task-stopped notice tells. So a held issue is
// told no start and logs none here, a root as well as a child. The start of a child's own
// architect, which the gate's opening queues before the move (gateOpened), stays: that architect
// owns the stopped child, and its next version of the plan starts the task again.
func (e *Engine) StartFirstPhase(ctx context.Context, tx pgx.Tx, issue record.Issue, waited []string) error {
	if err := e.gateOpened(ctx, tx, issue); err != nil {
		return err
	}
	first, err := e.phaseNow(ctx, tx, issue)
	if err != nil {
		return err
	}
	if first == phase.Held {
		return nil
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		e.logOnCommit(ctx, "workflow: the root of this tree takes its slot and starts its own first phase", "issue", issue.Key)
		return nil
	}
	if len(waited) == 0 {
		e.logOnCommit(ctx, "workflow: this child names no issue it waits on any longer, so it starts",
			"issue", issue.Key, "tree", issue.Tree)
	} else {
		e.logOnCommit(ctx, "workflow: every issue this child waited on is done, so it starts",
			"issue", issue.Key, "tree", issue.Tree, "blockers", waited)
	}
	return e.notice(ctx, tx, issue.Key, ChildStartedNotice(issue.Key, issue.Tree, first, waited))
}

// gateOpened moves an admitted member of a tree whose gate is open into the first step of its
// plan, behind a row creating its branch (record.IssueBranch): its first worker's start waits for
// that row, so no worker's push is the one that creates the branch. A member whose earlier row a
// linger dropped, or one admitted before the daemon queued such rows, gets its row here. The plan
// is settled first (planFirstStep). issue stands at admitted: it is a member the waiting line
// offers its first step (record.LineFirstPhase). Whatever the plan's count of tasks, each task
// whose needs are done starts at its first step (startReady), which writes the plan node after the
// first task's status and tells the architect the gate's opening once, after that task's start
// (noticeFor). The gate's opening is the move out of admitted (Table's one row of
// TriggerGateOpened): an issue that has left admitted starts nothing and tells nothing at a second
// opening, and a tree that lingers starts nothing, as no move runs in it. A run with no plan rows,
// which the first step settles for no issue Legion records, moves out of admitted on today's line
// (transition on noPlanScope). A plan the first step settled whose two or more tasks record no
// needs, its generation's own or one carried from an earlier
// generation (CarryPlan), starts no task: it holds the issue (HoldForSinks), and the version its
// architect registers ends the hold.
//
// A child's own architect starts between the branch row and the first worker's start
// (StartFirstPhase says why here): the start childArchitectStart writes, with no phase, entry or
// slot mark and a task only while the open next change carries a request (requestedTask), so it
// waits for the branch row as every start of the issue does and for no slot. It is queued before
// the first worker's start because the outbox runs an issue's starts one at a time, oldest first,
// so the architect's claim exists by that worker's launch. That is the order the outbox tries, not
// one it holds to: a start that fails and backs off holds back none of the rows behind it.
func (e *Engine) gateOpened(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.planFirstStep(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue)); err != nil {
		return err
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		start, err := e.childArchitectStart(ctx, tx, issue)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return err
		}
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if stored == nil {
		return e.transition(ctx, tx, noPlanScope(issue), TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{}, nil, "")
	}
	if _, held, err := e.HoldForSinks(ctx, tx, issue); err != nil || held {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers || issue.Phase != phase.Admitted {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, TriggerGateOpened, "the design gate opened")
}

// stopLostRole stops s's task, whose step at lost no role may start (Walk.lostAt): its role is one
// the plan in force defines on a model the deployment does not list, since the settings the engine
// was given dropped the model while the task still has a step of it to run. The task stops where
// it stands as stop_task stops it (stopTask), its step ending as end says, with the reason that
// names the step, the role and the model, and the task's owner is told once, in a task-stopped
// notice that names the role. The owner's next version of the plan, or a person who lists the
// model again and sets the root back to todo, starts the task again. s's copy stands where a hold
// can stand (stopRefusal answers nothing for it), so a refusal of the stop is an error, as
// stopUnreturned's is.
func (e *Engine) stopLostRole(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, end StepEnd) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	refusal, err := e.stopTask(ctx, tx, s, why, told.Reason, end, false)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s at its lost role: %s", s.walk.Task, s.issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

// keepLostStop answers a person's todo on a root held for its stopped task, s's, when a step of
// the task no role may start (Walk.lostFrom from step 1, since every step of the task runs again
// once it goes on): its role one the plan in force defines on a model the deployment does not list.
// Nothing starts, and the stop stands, now for that step, which the owner's next version of the
// plan, or the model listed again, ends. A task its owner stopped before the model was dropped,
// which the boot leaves as it stands (stopLostRoles), takes the lost step's reason here. The issue
// is written where its tasks put it (putScope), held for the stop, with the observation the todo
// brought, which s's copy carries; the status the record keeps is written back over the todo with
// the stop's reason, as a todo on a root held for its children has its status written back; and
// the owner is told again, in the task-stopped notice that names the role. Nothing moved, so no
// movement is marked and no process is stopped: the stop that held the issue stopped it.
func (e *Engine) keepLostStop(ctx context.Context, tx pgx.Tx, s TaskScope, lost record.TaskPlace, fact intake.DispatchIssue) error {
	why, told := lostStop(s, lost, e.cfg.Deployment)
	if err := e.store.StopTask(ctx, tx, s.taskID, why); err != nil {
		return err
	}
	kept := s.issue.Status
	s.walk.State, s.walk.StoppedReason = record.TaskStopped, why
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a todo starts no task whose step no role may start; the task stays stopped",
		"issue", s.issue.Key, "tree", s.issue.Tree, "task", s.walk.Task, "step", lost.Position, "reason", why)
	if err := e.enqueue(ctx, tx, s.issue.Key, record.OrdinaryStatusWrite(kept, fact.Status, told.Reason)); err != nil {
		return err
	}
	return e.notice(ctx, tx, s.issue.Key, told)
}

// lostStop names the role and the model lost at the task's step, and tells its owner where it
// stopped.
func lostStop(s TaskScope, lost record.TaskPlace, d plan.Deployment) (string, record.Notice) {
	why, role, _ := s.walk.lostWork(lost, d)
	return why, record.Notice{Kind: "task-stopped", Role: claim.Role(role), Phase: s.standsAt(),
		Reason: fmt.Sprintf("task %s of %s was stopped: %s", s.walk.Task, s.issue.Key, why)}
}

// stopLostRoles stops, at the daemon's boot, each task of each issue of the project in the workflow
// that still has a step to run that no role may start (Walk.lostStep), running, held or waiting: a
// step of a role the plan in force defines on a model the deployment does not list. Each task is
// stopped on its own scope (scopes), read again from the record once a stop of another task of its
// issue wrote the issue (scopeAgain): an engine's deployment is set when it is built (New), so a
// boot is where a model leaves `models` while the store still names it. A task whose copy its plan
// already holds (planHold) has nothing to stop: a todo on its root keeps it stopped while one of
// its steps names a role on a dropped model (keepLostStop). A task whose stop cannot stand where its
// copy stands now, since no hold is from that phase, is passed over with one log line: the pass
// reads the stop's refusal first (stopRefusal), as stopTask does, for a root that waits on a
// person before its first step in awaiting_person and for a parent that waits in
// awaiting_children. Each stops later, on the move onto its lost step (transition), which for the
// parent may be its return out of awaiting_children (ReturnFromChildren).
//
// A task of an issue a task of which verifies is passed over too, with its own log line
// (verifyingBlocksStop, the rule the owner's stop reads): a stop then holds the issue where nothing
// moves it, and a task a version added while the issue verifies waits at no act, so the boot's stop
// would reach it. It meets its lost step at its next start instead, where the start of a ready task
// stops it after the same verifying guard (startReady, stopLostRole).
func (e *Engine) stopLostRoles(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done || record.OutOfWorkflow(issue.Status) {
			continue
		}
		scopes, err := e.scopes(ctx, tx, issue)
		if err != nil {
			return err
		}
		stopped := false
		for _, s := range scopes {
			if stopped {
				if s, err = e.scopeAgain(ctx, tx, s); err != nil {
					return err
				}
			}
			if planHold(s) {
				continue
			}
			lost, ok := s.walk.lostStep(e.cfg.Deployment)
			if !ok {
				continue
			}
			if refusal := stopRefusal(s); refusal != nil {
				e.logOnCommit(ctx, "workflow: a task whose step no role may start under the deployment is not stopped where it stands",
					"issue", issue.Key, "task", s.walk.Task, "step", lost.Position, "reason", refusal.Message)
				continue
			}
			blocks, err := e.verifyingBlocksStop(ctx, tx, s.issue)
			if err != nil {
				return err
			}
			if blocks {
				e.logOnCommit(ctx, "workflow: a task whose step no role may start under the deployment is not stopped while a task of its issue verifies",
					"issue", issue.Key, "task", s.walk.Task, "step", lost.Position)
				continue
			}
			if err := e.stopLostRole(ctx, tx, s, lost, stepStopped); err != nil {
				return err
			}
			stopped = true
		}
	}
	return nil
}
