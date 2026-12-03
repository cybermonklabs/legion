package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statusRefused is Dispatch's refusal of a status write the daemon queued that is no close
// (intake.StatusRefused; decision 12 of dispatch://INFRA-4730): PARENT_STATUS_CONFLICT, or
// ISSUE_CHANGED of a status call's write fenced on its caller's reading, which a status move by
// someone other than the daemon overtook (the daemon's callFence: the write lands after the route
// answered, when a write made inside the route had already landed, so only a move it would write
// over refuses it; daemon API contract entry 20261129202346). The
// record counted the write before its echo (R16 of dispatch://INFRA-3320), so the write is undone
// (undoRefusedStatus), and whoever asked for the write is told the code and the issues Dispatch
// named, or for ISSUE_CHANGED the reading it was decided on (issueChangedReason): the issue's
// architect, or the project's controller for its set_status. A refusal of a write of an earlier
// run or phase entry, or of one queued before a return of its issue (its count of returns below
// the issue's, record.LateAt's rule), changes and tells nothing of its issue, since the issue no
// longer stands where the write was asked for.
//
// The outbox read the issues the write's option moves before it applied the refusal, and names
// each Dispatch shows unmoved (intake.StatusRefused.Undo); each is undone after the row's issue,
// in the same transaction (undoMoved), at an earlier run or phase entry too, since each is undone
// only where it still stands where the count put it. So the refusal is the settle of the row's
// end (movedSettled), and the outbox settles nothing more for it. The notice names none of them.
// Any other permanent refusal of a counting row undoes the row's issue and any issues its
// option moves in that settle (undoRefusedRow).
func (e *Engine) statusRefused(ctx context.Context, tx pgx.Tx, fact intake.StatusRefused) (intake.Result, error) {
	fence, err := record.ReadFence(ctx, tx, e.store, fact.Issue, false)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.store.SettleGateMarks(ctx, tx, fact.Row, false); err != nil {
		return intake.Result{}, err
	}
	owner, err := e.statusAnswerOwner(ctx, tx, fact.Issue, fact.Row)
	if err != nil {
		return intake.Result{}, err
	}
	if record.LateAt(fence, record.StatusWrite{Generation: fact.Generation, Entry: fact.Entry, Returns: fact.Returns}) {
		undone, err := e.undoMoved(ctx, tx, fact.Undo, owner)
		if err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "workflow: a refused status write of an earlier run or phase entry changes nothing of its issue", "issue", fact.Issue,
			"status", fact.Status, "generation", fact.Generation, "entry", fact.Entry, "undone", undone)
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	holds := "the daemon records nothing of it"
	if issue != nil {
		holds = fmt.Sprintf("the daemon's record of it reads %s", issue.Status)
		back, err := e.undoRefusedStatus(ctx, tx, *issue, fact.Status, owner)
		if err != nil {
			return intake.Result{}, err
		}
		if back {
			holds = fmt.Sprintf("the daemon takes %s again, the status Dispatch shows of it", issue.DispatchStatus)
		}
	}
	undone, err := e.undoMoved(ctx, tx, fact.Undo, owner)
	if err != nil {
		return intake.Result{}, err
	}
	var reason string
	if fact.Code == "ISSUE_CHANGED" {
		reason = issueChangedReason(fact, holds)
	} else {
		named := "an issue it did not name"
		if len(fact.Issues) > 0 {
			named = strings.Join(fact.Issues, ", ")
		}
		reason = fmt.Sprintf("Dispatch refused the daemon's write of %s on %s with PARENT_STATUS_CONFLICT, since it would leave a parent's status out of line with its children's: %s. The write is not made again, and %s. Move those issues, or ask for the write again with the option that moves or unlinks them.",
			fact.Status, fact.Issue, named, holds)
	}
	e.logOnCommit(ctx, "workflow: a refused status write is undone and its caller told", "issue", fact.Issue, "status", fact.Status,
		"code", fact.Code, "call", fact.Call, "issues", fact.Issues, "controller", fact.Controller, "undone", undone)
	if fact.Controller {
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.ControllerNotice{Kind: "message-refused", Reason: reason})
	}
	return intake.Result{}, e.notice(ctx, tx, fact.Issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason})
}

// issueChangedReason is the notice of Dispatch's ISSUE_CHANGED of a status call's write (fact),
// fenced on the reading its caller decided it on: what Dispatch refused, that the write is not
// made, what the record holds of the issue now (holds), and what the caller does next.
func issueChangedReason(fact intake.StatusRefused, holds string) string {
	again := fmt.Sprintf("call %s again", fact.Call)
	if fact.Call == string(intake.SetStatusCall) {
		again = "call set_status again with its last_seq"
	}
	return fmt.Sprintf("Dispatch refused the daemon's write of %[1]s on %[2]s at sequence %[3]d, the reading %[4]s was decided on, with ISSUE_CHANGED: "+
		"someone other than the daemon moved the status of %[2]s in Dispatch after that reading, so the write is not made, and %[5]s. "+
		"Read %[2]s again (dispatch read --issue %[2]s), decide again, and %[6]s.",
		fact.Status, fact.Issue, fact.Seq, fact.Call, holds, again)
}

// undoRefusedStatus undoes on issue's record the daemon's write of refused, which Dispatch refused
// after the record counted it (statusRefused, undoRefusedRow), and says whether it did. The
// record restores the status Dispatch shows (record.Issue.DispatchStatus) where it still
// stands where the write put it.
//
// A write across the edge of Legion's work counted the move it makes (countCallWrite): a stop left
// Legion's work (leave), and a todo came back into it (ReturnToWork), opened a new run (NewRun) or
// recorded a child under its parent at work. So the status Dispatch shows is taken as a person's
// move is (applyStatus): a refused stop comes back into work, its claims started again and its
// task running, and a refused todo leaves, its claims and its task stopped. The record stands where
// a stop put it while it holds the stop, and where a todo put it while it is in Legion's work,
// whose return writes the status of the phase it comes back to over the todo (takeBack). A write
// within one side of that edge moved nothing but the status, so the status alone goes back, while
// the record still holds the refused one.
func (e *Engine) undoRefusedStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, refused string, row int64) (bool, error) {
	if !ownsStatusCount(issue, refused, row) {
		return false, nil
	}
	if err := e.store.SetStatusOwner(ctx, tx, issue.Key, 0, false); err != nil {
		return false, err
	}
	if issue.DispatchStatus == "" || issue.DispatchStatus == issue.Status {
		return false, nil
	}
	shown := issue.DispatchStatus
	if record.OutOfWorkflow(refused) == record.OutOfWorkflow(shown) {
		issue.Status = shown
		return true, e.store.PutIssue(ctx, tx, issue)
	}
	return true, e.applyStatus(ctx, tx, issue, RecordedFact(issue, shown))
}

// An old row had no owner recorded. It can take back an unowned count only by
// the status comparison it used before ownership was recorded.
func ownsStatusCount(issue record.Issue, counted string, owner int64) bool {
	return issue.StatusOwner == owner && (owner != 0 || shouldUndoStatusCount(issue, counted))
}

func shouldUndoStatusCount(issue record.Issue, counted string) bool {
	shown := issue.DispatchStatus
	if shown == "" || shown == counted {
		return false
	}
	if record.OutOfWorkflow(counted) || !record.OutOfWorkflow(shown) {
		return issue.Status == counted
	}
	return record.InLegionsWork(issue)
}

// movedSettled handles the counts made by a finished status write (intake.MovedSettled).
// The outbox read each issue the option moved when the row ended — landed, superseded, late,
// or refused for good — and names each that Dispatch shows on the other side of the edge of
// the workflow from the status the record counted for it (countCallWrite). A moved issue's
// count stands only where Dispatch moved it, so each of them is undone (undoMoved). If Dispatch
// did move an issue in a step the read did not see yet, the issue's own event restores its
// status. dispatchIssue takes that event as any other: the write queued no row of that issue's
// own (record.Store.CountedStatusWriteQueued).
//
// The row's own issue keeps its count at every end but one (intake.MovedSettled.Kept): where
// Dispatch moved it, or where the record has moved it since. At a refusal for good of the row's
// status its count stands where Dispatch did not move it, so the fact undoes the row's issue too,
// first, as statusRefused undoes the named issue of a write Dispatch's parent rule refused
// (undoRefusedRow), and then the issues its option moves, none where the write names none: in
// this one transaction, so no pass reads a moved issue back in work under the row's issue still
// counted out of work, nor the reverse for include_parent. The engine tells nobody: the outbox
// tells the caller or architect of a permanent refusal in this same fact while the row is
// still leased and its fence is current (the daemon's settleMoved, statusRefusalTold).
// Dispatch's refusal under its parent rule settles the moved issues in its own fact instead
// (statusRefused), and a drop of the row settles them in the drop's transaction
// (dropStatusWrites). A row the drop deleted while it ran settles again at its end. This
// changes nothing of an issue the drop undid or of the row's own issue, whose row the outbox
// no longer holds.
func (e *Engine) movedSettled(ctx context.Context, tx pgx.Tx, fact intake.MovedSettled) (intake.Result, error) {
	if fact.Unsent {
		return intake.Result{}, e.undoUnsentRow(ctx, tx, fact.Issue, fact.Row)
	}
	if err := e.store.SettleGateMarks(ctx, tx, fact.Row, fact.Kept); err != nil {
		return intake.Result{}, err
	}
	owner, err := e.statusAnswerOwner(ctx, tx, fact.Issue, fact.Row)
	if err != nil {
		return intake.Result{}, err
	}
	var undone []string
	if !fact.Kept {
		back, err := e.undoRefusedRow(ctx, tx, fact.Issue, fact.Row)
		if err != nil {
			return intake.Result{}, err
		}
		undone = append(undone, back...)
	}
	moved, err := e.undoMoved(ctx, tx, fact.Undo, owner)
	if err != nil {
		return intake.Result{}, err
	}
	undone = append(undone, moved...)
	e.logOnCommit(ctx, "workflow: each count a status write put that Dispatch did not write takes back the status Dispatch shows",
		"issue", fact.Issue, "row", fact.Row, "refused", !fact.Kept, "undone", undone)
	return intake.Result{}, nil
}

// undoUnsentRow restores only the statuses a late, unsent row still owns. Its
// old generation and entry are not restored, and a dropped or legacy row has
// no owned count to undo.
func (e *Engine) undoUnsentRow(ctx context.Context, tx pgx.Tx, key string, id int64) error {
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key)
	if err != nil || !queued || !write.TracksCount {
		return err
	}
	if write.UnlinkChildren {
		if err := e.store.SettleGateMarks(ctx, tx, id, false); err != nil {
			return err
		}
	}
	if err := e.undoUnsentCount(ctx, tx, key, id); err != nil {
		return err
	}
	if write.Moved != nil {
		for _, moved := range *write.Moved {
			if err := e.undoUnsentCount(ctx, tx, moved.Issue, id); err != nil {
				return err
			}
		}
	}
	return e.tellDroppedStatusCall(ctx, tx, key, record.DroppedStatusWrite{
		Status: write.Status, Call: write.Call, Controller: write.Controller,
	}, "The issue's run or phase entry changed before the write.")
}

func (e *Engine) undoUnsentCount(ctx context.Context, tx pgx.Tx, key string, id int64) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.StatusOwner != id {
		return err
	}
	if err := e.store.SetStatusOwner(ctx, tx, key, 0, false); err != nil {
		return err
	}
	if issue.DispatchStatus == "" || issue.Status == issue.DispatchStatus {
		return nil
	}
	issue.Status = issue.DispatchStatus
	return e.store.PutIssue(ctx, tx, *issue)
}

// Rows queued before ownership was recorded can settle unowned counts only while
// the row still exists. A dropped row must not fall back to a status comparison.
func (e *Engine) statusAnswerOwner(ctx context.Context, tx pgx.Tx, key string, id int64) (int64, error) {
	if id == 0 {
		return 0, nil
	}
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key)
	if queued && !write.TracksCount {
		return 0, err
	}
	return id, err
}

// undoRefusedRow undoes on key's record the count of its status row id, which Dispatch refused
// for good (movedSettled). As in statusRefused, the record restores the status Dispatch
// shows (undoRefusedStatus). The fact reads the counted status and fence from the row before
// the outbox finishes it. A row dropped by a move out of the workflow (dropStatusWrites)
// changes nothing of its issue, which stands where that move put it. Neither does a row
// whose fence is late (record.LateAt), since the issue no longer stands where the write was
// asked for. Like undoMoved, it returns "KEY (status)" if the issue took back the status
// Dispatch shows, and nothing otherwise.
func (e *Engine) undoRefusedRow(ctx context.Context, tx pgx.Tx, key string, id int64) ([]string, error) {
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key)
	if err != nil || !queued {
		return nil, err
	}
	fence, err := record.ReadFence(ctx, tx, e.store, key, false)
	if err != nil {
		return nil, err
	}
	if record.LateAt(fence, write) {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	owner := id
	if issue.StatusOwner == 0 && !write.TracksCount {
		owner = 0
	}
	return e.undoMoved(ctx, tx, []record.MovedStatus{{Issue: key, Status: write.Status}}, owner)
}

// dropStatusWrites drops every status write the daemon queued for issue at a move that takes it
// out of Legion's work (record.Store.DropStatusWrites; applyStatus, LeaveUnresumable), so none of
// them lands over the move, runs leave, the issue's own departure, and then takes back each count
// a dropped row's option put on the other issues it moves (record.StatusWrite.Moved,
// countCallWrite). A dropped row is not written, so Dispatch moved none of them, and each is
// undone as Dispatch's refusal of the row undoes it (undoMoved): it takes again the status the
// copy of Dispatch shows of it where it still stands where the count put it, and is left alone
// where a later write or event has moved it since. The rows are undone last queued first, after
// the issue's own departure, as a refusal undoes its named issue before the issues its option
// moves. A row that was mid-attempt may have landed all the same (record.Store.DropStatusWrites):
// the event of each issue it moved then puts that issue's undo right, as after a settle
// (movedSettled), and the row's own end in the outbox settles again, which changes nothing of an
// issue the drop undid, nor of the issue itself where Dispatch refused the row for good, since the
// outbox no longer holds the row (undoRefusedRow). A stop the controller's call makes drops the
// issue's rows itself, before its count, and keeps the counts on the issues it moves again
// (applyCallWrite, undoDropped).
func (e *Engine) dropStatusWrites(ctx context.Context, tx pgx.Tx, issue string, leave func() error) error {
	dropped, err := e.store.DropStatusWrites(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := leave(); err != nil {
		return err
	}
	if len(dropped) > 0 {
		current, err := e.store.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if current != nil && slices.ContainsFunc(dropped, func(row record.DroppedStatusWrite) bool { return row.Row == current.StatusOwner }) {
			if err := e.store.SetStatusOwner(ctx, tx, issue, 0, false); err != nil {
				return err
			}
		}
		for _, row := range dropped {
			if err := e.tellDroppedStatusCall(ctx, tx, issue, row, "The issue moved out of work."); err != nil {
				return err
			}
		}
	}
	return e.undoDropped(ctx, tx, issue, dropped, nil)
}

func (e *Engine) tellDroppedStatusCall(ctx context.Context, tx pgx.Tx, issue string, row record.DroppedStatusWrite, why string) error {
	if row.Call == "" {
		return nil
	}
	reason := fmt.Sprintf("Legion did not send another attempt to write %s on %s for %s. %s", row.Status, issue, row.Call, why)
	if row.Controller {
		return e.enqueue(ctx, tx, issue, record.ControllerNotice{Kind: "message-refused", Reason: reason})
	}
	return e.notice(ctx, tx, issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason})
}

func droppedCountOwner(write record.DroppedStatusWrite) int64 {
	if write.TracksCount {
		return write.Row
	}
	return 0
}

// undoDropped takes back each count that dropped, the status rows of issue a drop deleted, put on
// the other issues their options move (record.DroppedStatusWrite), last queued first, each as
// Dispatch's refusal of the row would take it back (undoMoved), but on each issue of kept: the
// issues that the write whose stop dropped the rows moves itself (applyCallWrite), which that
// write counts and settles. Each row's undo is logged with the row and the issue, as a settle's
// is, and with the issues it kept.
func (e *Engine) undoDropped(ctx context.Context, tx pgx.Tx, issue string, dropped []record.DroppedStatusWrite, kept map[string]bool) error {
	for _, write := range slices.Backward(dropped) {
		if write.Unlink {
			if err := e.store.SettleGateMarks(ctx, tx, write.Row, false); err != nil {
				return err
			}
		}
		undo := write.Moved
		if len(kept) > 0 {
			undo = slices.DeleteFunc(slices.Clone(write.Moved), func(moved record.MovedStatus) bool { return kept[moved.Issue] })
		}
		undone, err := e.undoMoved(ctx, tx, undo, droppedCountOwner(write))
		if err != nil {
			return err
		}
		if len(write.Moved) != 0 || write.Unlink {
			e.logOnCommit(ctx, "workflow: a dropped status write takes back each count its option put on an issue it moves that still stands there",
				"issue", issue, "row", write.Row, "moved", write.Moved, "kept", kept, "undone", undone)
		}
	}
	return nil
}

// undoMoved undoes the count of each issue of moved, issues a status write's option moves that
// the record counted when the write was queued (countCallWrite) and that Dispatch did not move
// (movedSettled, statusRefused, undoDropped), each as undoRefusedStatus undoes a refused
// write's own issue: in the reverse of the order they were counted in, so an issue
// include_children counted out of work comes back into work after the issue above it, and an
// ancestor include_parent counted into work leaves after the issue under it. A moved issue has no
// row of its own whose fence could be read, so it is undone only where it still stands where the
// count put it, which undoRefusedStatus asks of each; one the daemon no longer records is passed
// over. It answers each issue it undid, as "KEY (status)" with the status Dispatch shows of it,
// which its record takes again.
func (e *Engine) undoMoved(ctx context.Context, tx pgx.Tx, moved []record.MovedStatus, row int64) ([]string, error) {
	var undone []string
	for _, write := range slices.Backward(moved) {
		issue, err := e.store.Issue(ctx, tx, write.Issue)
		if err != nil {
			return nil, err
		}
		if issue == nil {
			continue
		}
		back, err := e.undoRefusedStatus(ctx, tx, *issue, write.Status, row)
		if err != nil {
			return nil, err
		}
		if back {
			undone = append(undone, fmt.Sprintf("%s (%s)", issue.Key, issue.DispatchStatus))
		}
	}
	return undone, nil
}
