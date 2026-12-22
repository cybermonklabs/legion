package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) dispatchIssue(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	// A status change anyone but the daemon made retires each set-back of the issue it supersedes
	// (retireSupersededSetBacks) before anything below reads them: the pending-basis cue, which
	// takes no status the daemon sets back as acceptance, and the record's fences, at which an event
	// a listing has already recorded stops.
	if err := e.retireSupersededSetBacks(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	// The issue may be an ancestor that steps of other roots wait on, closed, whatever tree it is
	// in or none, so this, which ends the wait of each step its event is a cue for where the event
	// is a person's and the copy of Dispatch shows the ancestor in retro, and queues the
	// pending-basis seed of each other one (endPendingOnLeave, readBasisLater), runs before the
	// record's own fences and before an unrecorded issue's return. The event of a sign_off's own
	// retro write is no cue (signOffWriteAhead).
	if !signOffWriteAhead(issue, fact) {
		if err := e.readBasisOnCue(ctx, tx, fact); err != nil {
			return intake.Result{}, err
		}
	}
	if fact, err = SettleRetainedRepository(fact, issue); err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		// An unrecorded issue's event at or below the newest issue fact of it the daemon applied
		// records no child (intake.DispatchIssue.OutdatedBy): it would record the issue as that older
		// event showed it. Its cue above ran, as a recorded issue's older event's does before the
		// record's own fence below.
		if fact.OutdatedBy != 0 {
			return intake.Result{}, nil
		}
		return e.recordChildUnderLiveTree(ctx, tx, fact)
	}
	// The record's repository is Dispatch's fact, so an event resolving the issue to another moves
	// the record onto it, written from what the event's preparation read from GitHub for that
	// repository (ApplyRepositoryChange). This runs before any fence below: an edit of the
	// repository alone changes no status. So does the telling of a root a person has made a child
	// of a live tree (tellReparented), which is a parent change and often no status change at all.
	//
	// The mark of a parent change, which admission reads after this handler to run this fact's
	// pass in its own transaction (DispatchParentChangedInFact), is kept here too, before anything
	// below records the observation: the event of a next change's own todo write
	// (ownNextChangeWrite) and a stale hand-over's todo (rejectStaleHandover) are consumed after
	// they write the observed parent and sequence (keepStatus), as keepStatus or another workflow
	// write past the sequence fence does, and admission then finds the record level with the
	// observation. The first recording of a child above counts too (recordChild): its new parent
	// can make a queued root adoptable even when the Dispatch ancestry has not changed.
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		previousParent := ""
		if issue.Parent != nil {
			previousParent = *issue.Parent
		}
		if fact.Parent != previousParent {
			runs, err := factRunsOf(ctx)
			if err != nil {
				return intake.Result{}, err
			}
			runs.parentChanged = true
		}
		if err := e.ApplyRepositoryChange(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		if err := e.tellReparented(ctx, tx, issue, fact); err != nil {
			return intake.Result{}, err
		}
	}
	// An event of a next change's own todo write is matched by the write's UUID (ownNextChangeWrite).
	// Its status moves nothing, however far the record has moved on. Its known links still apply.
	// This runs before the hand-over and sequence fences. Of the
	// events the record has already applied, only a redelivery of the matched event and one whose
	// identity the sweep retired are consumed there, so they delete no fence and queue no
	// re-assert; where the identity is not matched yet and the record has already passed the
	// write's own event, that event takes row 5: not matched, it takes dispatchIssue's path, as a
	// fact with no write id does.
	if consumed, err := e.ownNextChangeWrite(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	if consumed, err := e.rejectStaleHandover(ctx, tx, *issue, fact); err != nil || consumed {
		return intake.Result{}, err
	}
	// Admission, which runs after this handler, records every newer observation of a recorded
	// issue (its title, rank, parent, and status) and owns a todo's re-admission. The engine reacts
	// only to a newer status, and records the observation itself when it keeps its own status over it.
	//
	// This is the sequence fence, which the engine and admission both keep: an event the record
	// has already applied — a redelivery, or one older than the newest the record took — teaches
	// the record nothing (record.Issue.Outdates), so nothing below here runs for it. The engine's
	// own reaction waits behind a second fence, the status one, and that fence stands below the
	// mark: an event the record has not applied is news of the issue whether or not it moves its
	// status.
	if issue.Outdates(record.EventSeq, fact.Seq) {
		return intake.Result{}, nil
	}
	if fact.ParentReopened && fact.Status == "in_progress" && issue.Phase == phase.Done {
		return intake.Result{}, e.reopenParentClose(ctx, tx, *issue, fact)
	}
	// The daemon has seen the issue move (record.Issue.MovedAt). This is the first of the eleven
	// points that write that mark, and the rule every one of them follows is written here.
	//
	// The mark is written where the record changes, never from a list of fact kinds. A list would
	// silently miss a kind a later change adds — the mark would stop being written for it, with
	// nothing failing to say so — and three of the six movements are no fact of their own anyway:
	// a phase change, a start and a recorded handoff are consequences several different facts
	// reach. So each site sits at the write it is about. Eight are in this package: this one, the
	// Dispatch event of the issue; the pull request's row (Engine.putPullRequest); the phase
	// write (Engine.transition and Engine.retryPhase); the hold a failed claim writes
	// (Engine.claimFailed); the wait on a person a root enters (enterAwaiting); the resume of a root
	// a person answered, which starts its architect again (ResumeAwaitedRoot, for the promotion
	// that answers the wait and for the root told in place alike); and the start (StartOrOwe). The
	// handoff's phase row and the completion that records it are the workflow core's
	// (internal/corerun/workflowcore's Save).
	//
	// The other two are the admission pass's own writes of a phase and of a start, which no
	// fact of the issue carries and which this package therefore never sees: the re-admission
	// that opens a new generation of a tree (admit's readmit), and the promotion of a root the
	// line has been holding, which opens its tree and queues its architect's start (admit's
	// promoteHolds). Unmarked, a root the pass had just started would carry the stamp of the
	// moment a person labelled it, and the next pass would read a tree the daemon opened a
	// second ago as a tree that had stopped (admit's tellStalledTrees).
	//
	// Here the mark goes past the sequence fence above and before the status fence below, because
	// a movement is every Dispatch event of the issue that is new to the record, and not only one
	// that moves its status (dispatch://INFRA-2560, R3: a Dispatch event of the issue). An event
	// the record has already applied stopped at that sequence fence and moves nothing; every event
	// past it changes the record, whatever this handler then does with it. Where its status is new
	// to the record the handler's own write is that change: an observation kept over the daemon's
	// own status (keepStatus), a status the daemon sets back after a session wrote it
	// (sessionStatusWrite), a leave, a child's re-entry. Where it is not — the steady state of a
	// running issue, the record and the event carrying one status between them — the change is the
	// observation admission writes below this handler (admit's recordObservation, or a
	// re-admission): a rename, a re-rank, a re-parent or a label change, each of them news of the
	// issue, and the event's own sequence with it. Marking below the status fence instead would
	// leave every edit of a running issue unmarked, which is the whole steady state of a tree at
	// work, and the tree would read as quieter than it is.
	//
	// What it leaves out, by fact.DaemonActor, is the daemon talking to itself: the status the
	// daemon writes to Dispatch comes back as an event its own session authored
	// (intake.OwnStatusWrite, and the decode's daemonActor), both for the write a route makes and
	// for the re-assertion sessionStatusWrite queues when somebody else wrote a status. Counting
	// those would make a stopped tree move for ever: nothing outside the daemon happened, and the
	// daemon's own re-assertion would keep refreshing the mark of an issue nobody is working.
	//
	// Four other paths are deliberately left unmarked. The boot's read of the Dispatch listing
	// records an observation of its own (admit.Admission.Reconcile and applySummary), which is
	// the daemon catching up with what it already knew rather than news of the issue; it is the
	// observation that is left unmarked, so a re-admission the same listing brings is marked
	// all the same, at the write site in admit's readmit, since the generation it opens is news
	// of the issue whatever read brought it. The status repair (statusRepairTick) queues the
	// status of the phase the issue already stands in, so it writes no movement of its own. A
	// claim's activity report or state change writes the claims table and never the issue: a
	// session that is up is no proof that the issue it holds has moved, which is the whole of
	// what this mark is for. And the daemon's own sends of work the record already owes a phase
	// worker are starts that mark nothing (startOrOwe's reassertion): every send of an owed
	// entry — admission's sweep on every pass and each minute, its slot repair, readyWorkerTask,
	// the boot's resume by rule, the cutover's one-time repair (cutoverMergerRepair) and the
	// silence repair (sendOwedEntry) — and the phase's resume task the boot's resume, the
	// cutover's repair and the silence repair send a claim level with its entry. The
	// movement is the fact that raised the entry, which the transition's phase write and its
	// start mark below (Engine.transition, StartOrOwe), and not each delivery of it.
	// An event that changed nothing of the issue but the priority Dispatch resolves it to — an
	// ancestor's priority or parent moved (intake.DispatchIssue.ResolvedOnly) — is no work of the
	// issue's own, so it marks no movement either, while the record still takes its priority.
	if !fact.DaemonActor && !fact.ResolvedOnly {
		if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.askAncestorsReadOnShownChange(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	// A request that waits for its merge read hears each newer event of its issue, an edit among
	// them (D17): any of them asks one read of the links, and a person's later request takes over a
	// pending request of the controller or an architect, or is kept beside a pending request of a
	// person (pendingRequestEvent).
	if err := e.pendingRequestEvent(ctx, tx, *issue, fact); err != nil {
		return intake.Result{}, err
	}
	// The issue's links to pull requests are Dispatch's, and an event newer than the record's names
	// them whole wherever it names them at all (intake.DispatchIssue.LinksKnown), whatever its
	// status does, so they are taken here, past the sequence fence and before the status fence: an
	// edit of the links alone is the common case, and it moves no status (takeLinks). An event that
	// names no links changes none of them, since links unknown are never links none. Where the
	// change of links moved the issue's merge on (judgeMergeWait), the event's status moves nothing
	// more of it from the record read before that move. Where it moved nothing, the judge may still
	// have written the issue's row, the stored wait of an issue in verifying and its merge snapshot
	// among it (judgeVerifyingSet), so the rest of the event reads the issue again.
	if fact.LinksKnown {
		moved, err := e.takeLinks(ctx, tx, *issue, fact.Links, true)
		if err != nil || moved {
			return intake.Result{}, err
		}
		if issue, err = e.store.Issue(ctx, tx, fact.Key); err != nil || issue == nil {
			return intake.Result{}, err
		}
	}
	// The engine reacts to a newer status alone: an event carrying the status the record holds is
	// an edit, which it leaves to the observation admission records (admit's recordObservation).
	// One such event is still a move: a done in Dispatch, not the daemon's own write, on an issue at
	// done that the record holds closed while Dispatch showed another status, as closedHistoryMove
	// keeps a closed issue over a move that confirms nothing. That done goes on below, on the one
	// path every done takes: a session's write the workflow does not act on is set back
	// (sessionStatusWrite), and any other done ends what a done may end (doneOnClosed).
	closedAgain := fact.Status == issue.Status && fact.Status == record.DoneStatus && issue.Phase == phase.Done &&
		fact.Status != issue.DispatchStatus && !fact.DaemonActor
	if fact.Status == issue.Status && !closedAgain {
		return intake.Result{}, nil
	}
	// An event carries the whole issue, so it writes a status only when its status differs from the
	// one Dispatch showed at the event before it. One that does not is an edit — a rank, title or
	// label change — made while a status the daemon queued has not reached Dispatch, whoever made it.
	// A status move (statusMoved) is no edit, though: a route's confirmed own write, applied ahead
	// of undelivered events, or a listing's bounded history proof of a person's actual status
	// change, each carrying the sequence of the change that proves it
	// (intake.DispatchIssue.StatusMoveSeq). Either can follow intervening moves back to the status
	// the record last saw Dispatch show, so equality alone does not make it an edit. A listing's
	// ordinary edit or historical daemon echo carries no such proof, and a proof the record has
	// already applied, which a listing prepared from an older record can carry, is spent however
	// new the listing: replayed, it would land over what the record committed since.
	if fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	// The event of a close_root's own done write, which reaches Dispatch before the close's fact,
	// leaves nothing while the record holds the issue in the workflow (closeRootWriteAhead): the
	// observation is recorded with the status kept (keepStatus), which stops admission at its
	// sequence fence, and the fact decides the close, taken or with the route writing the status
	// back.
	if closeRootWriteAhead(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	// The echo of a phase status the daemon wrote before a close it has recorded since, applied
	// after that close (echoUnderClose), is no move of the issue's own: the observation is recorded
	// with the committed done kept, so the record reads the close until Dispatch echoes it.
	if echoUnderClose(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if echoOfCloseUndo(issue, fact) {
		return intake.Result{}, e.keepStatus(ctx, tx, *issue, fact)
	}
	if setBack, err := e.closeWaitDoor(ctx, tx, *issue, fact); err != nil || setBack {
		return intake.Result{}, err
	}
	if reasserted, err := e.sessionStatusWrite(ctx, tx, *issue, fact); err != nil || reasserted {
		return intake.Result{}, err
	}
	if taken, err := e.verificationPark(ctx, tx, *issue, fact); err != nil || taken {
		return intake.Result{}, err
	}
	if record.OutOfWorkflow(fact.Status) {
		// A closed issue's move out of todo ends the request that waits for its merge read, keeping a
		// person's request as its row, and only a person's backlog moves one with no proof of its
		// merge as today (closedHistoryMove).
		if issue.Phase == phase.Done {
			if kept, err := e.closedHistoryMove(ctx, tx, *issue, fact); err != nil || kept {
				return intake.Result{}, err
			}
		}
		// The move is the issue's status now, so no status write the daemon queued before it lands
		// over it: a set-back queued over an outside backlog would otherwise find a person's later
		// backlog on Dispatch and write over that.
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return intake.Result{}, err
		}
		// A done ends each open reason it may end, and a request of a person only on that person's
		// own done (DispatchUser). On an issue that waits for its checks, or whose next change is
		// open, it is the close of D16's door 6, which names what waited (personClosedPast). On an
		// issue at done no wait of the close stands (doneOnClosed). A done on an issue whose record
		// already holds done, which the status fence above lets through, leaves no second time: the
		// close that wrote that status ran the leave.
		if fact.Status == record.DoneStatus {
			switch {
			case issue.Phase == phase.Verifying || record.OnNextChange(*issue):
				if err := e.personClosedPast(ctx, tx, issue, fact); err != nil {
					return intake.Result{}, err
				}
			case issue.Phase == phase.Done:
				if err := e.doneOnClosed(ctx, tx, *issue, fact.DispatchUser()); err != nil {
					return intake.Result{}, err
				}
			}
			if closedAgain {
				return intake.Result{}, nil
			}
		}
		return intake.Result{}, e.leave(ctx, tx, *issue, fact.Status, movedBy(fact))
	}
	// A todo on an issue in verifying or at done is a request for new work (D17). Where its change
	// starts in place (RequestInPlace: a root in verifying whose tree does not linger, or a child of
	// a live tree), the engine's door decides and places it (requestDoor), and today's path below
	// takes what it leaves. A root at done, a lingering root and a child of a tree that is not live
	// or has no root record are admission's, which runs after this handler.
	if fact.Status == "todo" && (issue.Phase == phase.Verifying || issue.Phase == phase.Done) {
		if placed, err := e.requestDoor(ctx, tx, *issue, fact); err != nil || placed {
			return intake.Result{}, err
		}
	}
	// A todo written on a held root whose tree does not linger releases the hold
	// (releaseHeldRoot). Its test is the complement of admission's own, by construction and not
	// by a reader's care: both ask record.Issue.Readmittable, so the two can never both fire. A
	// root that lingers or stands done is re-admitted there at a new generation, and a root held
	// from a phase stands at neither, which keeps the park and un-park of a lingering root on
	// its new generation. A held child is untouched, and comes back through ReenterChild below.
	if fact.Status == "todo" && claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Held && issue.Hold != nil && !issue.Readmittable() {
		return intake.Result{}, e.releaseHeldRoot(ctx, tx, *issue, fact)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return intake.Result{}, e.ReenterChild(ctx, tx, *issue, fact)
	}
	return intake.Result{}, nil
}

// runsNextChange says whether issue's next change is open (record.OnNextChange) and works in the
// workflow: in it (record.InWorkflow), not held, whose todo releases it (ReenterChild), not waiting
// in verifying on its close, where a todo is a request for new work (requestDoor), and not at done,
// whose stranded todo admission re-enters (admit's reenterStrandedChildren).
func runsNextChange(issue record.Issue) bool {
	return record.OnNextChange(issue) && record.InWorkflow(issue) && issue.Phase != phase.Held && issue.Phase != phase.Verifying
}

// keepNextChange takes a todo on a child whose next change runs in its live tree (runsNextChange,
// ReenterChild): the change keeps its generation, its markers, its tasks, its gates and the
// requests it carries. The observation is kept with the change's status (keepStatus), which stops
// admission at its sequence fence, and the daemon writes that status back over the todo
// (record.ReassertStatusWrite), as it sets back a session's status (sessionStatusWrite).
func (e *Engine) keepNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	e.logOnCommit(ctx, "workflow: a todo on a child whose next change runs keeps that change; the daemon re-asserts its status", "issue", issue.Key,
		"generation", issue.Generation, "phase", issue.Phase, "status", issue.Status, "sequence", fact.Seq)
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq))
}

// retireSupersededSetBacks drops, in fact's own transaction, each set-back of fact's issue that
// fact supersedes (record.SupersededSetBacks, through Store.DropOutboxRows): fact changed the
// issue's status (intake.DispatchIssue.StatusChanged), the daemon did not make it, and each such
// set-back undoes a write before it. That is the rule the outbox asks of the events after a
// set-back before it writes one (the daemon's setBackOwed), applied as the change's event arrives,
// so the status the set-back was over is no longer one the daemon sets back
// (record.ReassertedStatuses) when this event's pending-basis cue reads it, nor when a seed's read
// does later. A row the outbox has leased already finishes without writing on its own read of the
// same events, and a row it has not leased reads its lease and finds it gone. An edit, the daemon's
// own write, an event at the set-back's own sequence and a set-back with no sequence retire
// nothing. A session's later status retires the set-back of its earlier one, and the set-back of
// its own that this event queues (sessionStatusWrite) observes this event's sequence, so it stays.
func (e *Engine) retireSupersededSetBacks(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	if !fact.StatusChanged || fact.DaemonActor {
		return nil
	}
	superseded, err := record.SupersededSetBacks(ctx, e.store, tx, fact.Key, fact.Seq)
	if err != nil || len(superseded) == 0 {
		return err
	}
	if err := e.store.DropOutboxRows(ctx, tx, superseded); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a status change retired the set-backs of writes before it, which it supersedes",
		"issue", fact.Key, "seq", fact.Seq, "status", fact.Status, "rows", superseded)
	return nil
}

func (e *Engine) closeWaitDoor(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.DaemonActor || !record.OutOfWorkflow(fact.Status) {
		return false, nil
	}
	waits := issue.Phase == phase.Verifying || record.OnNextChange(issue)
	requester := ""
	if fact.Status == record.DoneStatus {
		if fact.ActorSession == "" && (fact.DispatchUser() == "" || !record.OnNextChange(issue)) {
			return false, nil
		}
		var err error
		if waits, requester, err = e.CloseWaits(ctx, tx, issue); err != nil {
			return false, err
		}
		if person := fact.DispatchUser(); person != "" && (requester == "" || sameCloseRequester(requester, person)) {
			return false, nil
		}
	} else if fact.ActorSession == "" {
		return false, nil
	}
	if !waits {
		return false, nil
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	return true, e.setBackAndJudge(ctx, tx, issue.Key, fact, requester)
}

// sameCloseRequester matches Dispatch's fold.Login: trim space and fold only ASCII letters.
func sameCloseRequester(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if len(a) != len(b) {
		return false
	}
	lower := func(c byte) byte {
		if 'A' <= c && c <= 'Z' {
			return c + ('a' - 'A')
		}
		return c
	}
	for i := range len(a) {
		if lower(a[i]) != lower(b[i]) {
			return false
		}
	}
	return true
}

func controllerStatusWrite(fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Requester == claim.RoleController
}

// A verification park changes status without completing the run or discarding its wait.
func (e *Engine) verificationPark(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if issue.Phase != phase.Verifying {
		return false, nil
	}
	switch {
	case controllerStatusWrite(fact) && (fact.Status == "backlog" || fact.Status == "icebox"):
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return false, err
		}
		issue.Status = fact.Status
		return true, e.keepStatus(ctx, tx, issue, fact)
	case record.VerificationParked(issue) && fact.Status == "todo" && fact.ActorSession == "":
		if _, err := e.observeVerifyingStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
		return true, e.askCloseRead(ctx, tx, issue)
	}
	return false, nil
}

// sessionStatusWrite takes a lifecycle status change written by a session whose write the workflow
// does not act on. A session holding a claim in the issue's tree is an agent, never a human move,
// since a phase ends only by its completion (the `legion` tool's `handoff_complete`) and a tree
// only by the architect's sign-off. Any other session on the root of a running tree — one holding
// its admission slot, or one waiting on a person, whose tree stays live and which keeps its slot
// — another tree's agent, or one outside Legion that took the issue for its own, has no part
// in the tree it would end or park, so the tree's architect is told who wrote what when the status
// is set back. Either way the workflow does not react: the observation is recorded with the
// status kept (keepStatus), and the daemon re-asserts its own status through the outbox. In
// verifying it uses testing if the parent decision allows it, and otherwise restores the
// status the workflow kept (verifyingSetBack). A person's move and the daemon's own write
// carry no session (intake.DispatchIssue.ActorSession): they are the workflow's to act on. A move
// out of the workflow of an issue whose merged work's close waits never reaches here: closeWaitDoor
// judges each one a session writes.
//
// One write of a session of the tree is not set back: the owning architect's done, backlog,
// icebox or triage on a child of its tree whose close does not wait (owningArchitectsMove). The
// architect decides that the work of a child is done, folded into another issue or no longer
// needed, and the child's status in Dispatch is the one field that records that decision
// (dispatch://INFRA-3178). For that write the function answers that it did not handle it, so
// dispatchIssue takes the move as it takes a person's: it drops the status writes it queued for the
// child, and the child leaves the workflow (leave). Every other write of a session of the tree is
// subject to set-back. That is a status that moves the workflow or todo, any status of a phase
// worker, a child's own architect's status on its own issue, an architect's status on an issue it
// does not own, and any status on the tree root.
func (e *Engine) sessionStatusWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.ActorSession == "" {
		return false, nil
	}
	agent, err := e.store.SessionClaimsTree(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil {
		return false, err
	}
	if agent {
		if stands, err := e.owningArchitectsMove(ctx, tx, issue, fact); err != nil || stands {
			return false, err
		}
	} else {
		// A write on a running root is not a person's move. A child still takes the ordinary
		// path, unless its verification wait already fenced the write.
		//
		// It is deliberately not record.TreeLive, which also calls a root waiting in the line for
		// its tree to be opened live, so that a todo child of such a root records into the tree
		// that will adopt it. The question here is whether a session's lifecycle status write lands
		// on a tree already running, and a root waiting for its slot runs nothing — a root reopened
		// inside its own linger among them, whose readmit cleared the linger while the ended run's
		// lifecycle still stands open: where no tree runs, an outside session's write is a person's
		// move, which is the whole of the question.
		waiting := claim.IsTreeRoot(issue.Key, issue.Tree) && issue.AwaitingPerson() && !issue.Lingers()
		if admitted, err := record.TreeRunning(ctx, e.store, tx, issue, e.cfg.Steps); err != nil || !admitted && !waiting {
			return false, err
		}
	}
	if issue.Phase == phase.Verifying {
		issue.Status, err = e.verifyingSetBack(ctx, tx, issue)
		if err != nil {
			return true, err
		}
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	if issue.Phase == phase.Verifying && issue.Status == fact.Status {
		return true, nil
	}
	e.logOnCommit(ctx, "workflow: a session wrote a lifecycle status; the daemon re-asserts its own", "issue", issue.Key,
		"session", fact.ActorSession, "claims_tree", agent, "wrote", fact.Status, "status", issue.Status)
	if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
		return false, err
	}
	if agent {
		return true, nil
	}
	return true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "status-reasserted", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("session %s set %s to %s, and the daemon set it back to %s", fact.ActorSession, issue.Key, fact.Status, issue.Status)})
}

// observeVerifyingStatus takes an authorized resume, not a write the workflow needs to undo.
func (e *Engine) observeVerifyingStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (string, error) {
	status, err := e.storedVerifyingStatus(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	// Only the newer status event, not the cached DispatchStatus, can replace the workflow status.
	issue.Status = fact.Status
	if status != "" {
		issue.Status = status
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return "", err
	}
	if status == "" || status == fact.Status {
		return "", nil
	}
	return status, e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(status, fact.Status, fact.Seq))
}

// owningArchitectsMove says whether fact, the write of a session that holds a claim in issue's
// tree, is the owning architect's move of issue out of the workflow, which sessionStatusWrite does
// not set back. Three conditions make it one, beside the one closeWaitDoor answered first, that the
// close of the issue's merged work does not wait:
//   - The status is done, backlog, icebox or triage (record.OutOfWorkflow).
//   - The issue is not the tree root, which leaves the workflow only by the architect's sign-off
//     or close_root.
//   - The session holds the architect claim of an issue of the tree, in any state
//     (record.Store.ArchitectIssueOfSession), whose architect owns the issue (architectOwns).
//
// A move that stands writes its own log line, which names the architect's issue.
func (e *Engine) owningArchitectsMove(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !record.OutOfWorkflow(fact.Status) || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	architect, held, err := e.store.ArchitectIssueOfSession(ctx, tx, issue.Tree, fact.ActorSession)
	if err != nil || !held {
		return false, err
	}
	owns, err := e.architectOwns(ctx, tx, issue, architect)
	if err != nil || !owns {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: the owning architect's status on its child stands", "issue", issue.Key,
		"session", fact.ActorSession, "architect", architect, "status", fact.Status)
	return true, nil
}

// architectOwns says whether the architect of architect, an issue of issue's tree, owns issue by the
// rule of the API's operations on a child (record.OwnsUnder). The tree root's architect owns every
// issue of its tree, so it is answered with no read of the tree. A sub-architect is judged over the
// tree's records.
func (e *Engine) architectOwns(ctx context.Context, tx pgx.Tx, issue record.Issue, architect string) (bool, error) {
	if claim.IsTreeRoot(architect, issue.Tree) {
		return true, nil
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	return record.OwnsUnder(members, issue.Tree, architect, issue), nil
}

// observedIssue is issue with everything an observation of fact records on it: its title, rank,
// priority, parent, label, sequence, the status Dispatch showed and the Dispatch chain its
// preparation read (Ancestry), with the recorded status kept. It writes nothing, so a caller that
// gives the issue a phase of its own puts the two in one row (releaseHeldRoot).
func (e *Engine) observedIssue(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (record.Issue, error) {
	ancestry, err := e.Ancestry(ctx, tx, issue, fact.Ancestry)
	if err != nil {
		return issue, err
	}
	issue.Title, issue.Rank, issue.Priority, issue.Resolved, issue.Parent, issue.LastDispatchSeq = fact.Title, fact.Rank, fact.Priority, fact.Resolved, record.ParentOf(fact.Parent), fact.Seq
	issue.HandedOver, issue.DispatchStatus, issue.Ancestry = fact.HandedOver, fact.Status, ancestry
	return issue, nil
}

// keepStatus writes that observation (observedIssue). Admission, running after this handler,
// then records none of that status: a live event stops at its sequence fence, and a boot listing
// the engine applied this way keeps the recorded status (admit's applySummary), so neither frees
// the slot nor re-admits on it.
func (e *Engine) keepStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	observed, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	return e.WriteIssue(ctx, tx, observed)
}

// statusMoved says whether fact is a status move of recorded, which dispatchIssue takes even where
// fact shows the status the record last saw Dispatch at: fact carries the sequence of the actual
// status change that proves the move (intake.DispatchIssue.StatusMoveSeq), that change is no later
// than the observation itself, and the record, read in this transaction, has not applied it
// (record.Issue.Outdates, as of an event). A route's own write proves itself at its own sequence,
// which the sequence fence has already found newer than the record. A listing's preparation reads
// the event log after the record's sequence as it stood before the read (the daemon's
// listedWrite), and the consumer can apply that change, and the record move on from it, before the
// listed fact applies here: however new the listing, a change the record has applied proves no
// move any more.
func statusMoved(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.StatusMoveSeq > 0 && fact.StatusMoveSeq <= fact.Seq && !recorded.Outdates(record.EventSeq, fact.StatusMoveSeq)
}

// echoUnderClose says whether fact is the echo of a phase status the daemon wrote before a close
// that the record holds committed: the daemon wrote it (intake.DispatchIssue.DaemonActor), it
// carries no proof of a move (intake.DispatchIssue.StatusMoveSeq), which of the daemon's facts only
// a route's confirmed own write carries, its status is one a phase writes (PhaseStatus), and the
// record stands at done with the done status. Every write the daemon queues once an issue is done
// is that done, and an issue the daemon reopens leaves done in the transaction that queues its
// status. So such a status was queued before the close, and Dispatch shows the close's done after
// it.
func echoUnderClose(recorded *record.Issue, fact intake.DispatchIssue) bool {
	if !fact.DaemonActor || fact.StatusMoveSeq != 0 || recorded == nil || recorded.Phase != phase.Done || recorded.Status != record.DoneStatus || fact.Status == record.DoneStatus {
		return false
	}
	for _, status := range phaseStatus {
		if status != "" && status == fact.Status {
			return true
		}
	}
	return false
}

// echoOfCloseUndo records the restored board status without starting or parking work.
// A status request the daemon relays still names who asked for it.
func echoOfCloseUndo(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return recorded.DispatchStatus == record.DoneStatus && fact.Status != record.DoneStatus &&
		recorded.ObservedCloseWaits && (recorded.Phase == phase.Verifying || record.InWorkflow(*recorded)) &&
		fact.DaemonActor && fact.Requester == "" && fact.PersonActor == ""
}

// askAncestorsReadOnShownChange asks each issue above issue in verifying to read its checks
// (askAncestorsRead) where fact changes what Dispatch shows of issue, its status or its parent. A
// change of what Dispatch shows of an issue changes what the close of each issue above it in
// verifying waits for, whoever wrote it: the echo of the daemon's own status write among them,
// since a read made before that write reached Dispatch saw the old status. The read reads the
// children from Dispatch after the change.
func (e *Engine) askAncestorsReadOnShownChange(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	recordedParent := ""
	if issue.Parent != nil {
		recordedParent = *issue.Parent
	}
	if fact.Status != issue.DispatchStatus || fact.Parent != recordedParent {
		return e.askAncestorsRead(ctx, tx, issue, dispatchCloseAncestors(fact))
	}
	return nil
}

func dispatchCloseAncestors(fact intake.DispatchIssue) []string {
	if !intake.CuesAncestorsRead(fact.Type, fact.StatusChanged, fact.ParentChanged) {
		return nil
	}
	if len(fact.CloseAncestors) == 0 && fact.Parent != "" {
		return []string{fact.Parent}
	}
	return fact.CloseAncestors
}

// rejectStaleHandover consumes a daemon-authored todo that was written for a closed tree but
// arrived after its root came back. The durable hand-over fence is checked in intake's serialized
// transaction, not before the outbox PATCH: otherwise the reopen and this event could both act on
// the child. Keep the child in its live tree, reassert its workflow status, and fence admission
// from seeing this todo by recording the event sequence.
//
// It runs before dispatchIssue's sequence fence, so the todo can reach it after a newer event of
// the child was applied: delivered late, or replayed from a message the intake gave up on, however
// late. Such a todo is still consumed, its fence row deleted and the status reasserted, but it
// records nothing on the child: the newer event's title, sequence and Dispatch status stand, and
// the sequence they hold already fences admission from it.
func (e *Engine) rejectStaleHandover(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.DaemonActor || !fact.HandedOver || fact.Status != "todo" {
		return false, nil
	}
	handover, err := e.store.Handover(ctx, tx, issue.Key)
	if err != nil || handover == nil {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, handover.Tree)
	if err != nil {
		return false, err
	}
	if !handover.Cancelled && issue.Tree == handover.Tree && root != nil && root.LingersAt(handover.Generation) {
		return false, nil
	}
	if err := e.store.DeleteHandover(ctx, tx, issue.Key); err != nil {
		return false, err
	}
	if !issue.Outdates(record.EventSeq, fact.Seq) {
		if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
			return false, err
		}
	}
	if issue.Status != fact.Status {
		if err := e.enqueue(ctx, tx, issue.Key, record.ReassertStatusWrite(issue.Status, fact.Status, fact.Seq)); err != nil {
			return false, err
		}
	}
	e.logOnCommit(ctx, "workflow: rejected stale hand-over event", "issue", issue.Key, "tree", handover.Tree, "linger", handover.Generation)
	return true, nil
}
