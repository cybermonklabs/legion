package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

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
// the issue's, record.LateAt's rule), does not undo a newer decision. A still-queued
// caller's row tells its caller even if the fence advanced; a dropped row was
// already told why it would not send another attempt.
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
	late := record.LateAt(fence, record.StatusWrite{Generation: fact.Generation, Entry: fact.Entry, Returns: fact.Returns})
	tell := true
	if late {
		write, queued, err := e.store.QueuedStatusWrite(ctx, tx, fact.Row, fact.Issue, nil)
		if err != nil {
			return intake.Result{}, err
		}
		tell = queued && write.CallFenced()
	}
	// Reserve the refusal notice before an undo can drop this row. If the
	// caller was already told by a drop, still settle the row's counts.
	if tell && fact.Call != "" {
		tell, err = markStatusCallNotice(ctx, tx, e.store, fact.Row)
		if err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.store.SettleGateMarks(ctx, tx, fact.Row, nil); err != nil {
		return intake.Result{}, err
	}
	owner, err := e.statusAnswerOwner(ctx, tx, fact.Issue, fact.Row)
	if err != nil {
		return intake.Result{}, err
	}
	undone, err := e.settleStatusAnswers(ctx, tx, owner, fact.Shown, false)
	if err != nil {
		return intake.Result{}, err
	}
	if late && !tell {
		legacy, err := e.undoMoved(ctx, tx, fact.Undo, owner)
		if err != nil {
			return intake.Result{}, err
		}
		undone = append(undone, legacy...)
		e.logOnCommit(ctx, "workflow: a refused status write of an earlier run or phase entry changes nothing of its issue", "issue", fact.Issue,
			"status", fact.Status, "generation", fact.Generation, "entry", fact.Entry, "undone", undone)
		return intake.Result{}, e.statusDecisionEnded(ctx, tx, fact.Issue, fact.Row, false)
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	holds := "the daemon records nothing of it"
	if issue != nil {
		holds = fmt.Sprintf("the daemon's record of it reads %s", issue.Status)
		if !late && len(fact.Shown) == 0 {
			namedOwner, err := e.dependentStatusOwner(ctx, tx, *issue, owner)
			if err != nil {
				return intake.Result{}, err
			}
			back, err := e.undoRefusedStatus(ctx, tx, *issue, fact.Status, namedOwner)
			if err != nil {
				return intake.Result{}, err
			}
			if back {
				holds = fmt.Sprintf("the daemon takes %s again, the status Dispatch shows of it", issue.DispatchStatus)
			}
		}
	}
	legacy, err := e.undoMoved(ctx, tx, fact.Undo, owner)
	if err != nil {
		return intake.Result{}, err
	}
	undone = append(undone, legacy...)
	if err := e.statusDecisionEnded(ctx, tx, fact.Issue, fact.Row, false); err != nil {
		return intake.Result{}, err
	}
	if !tell {
		return intake.Result{}, nil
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
	if fact.Call != "" && fact.Code != "ISSUE_CHANGED" {
		reason += fmt.Sprintf(" The call was %s.", fact.Call)
	}
	e.logOnCommit(ctx, "workflow: a refused status write is undone and its caller told", "issue", fact.Issue, "status", fact.Status,
		"code", fact.Code, "call", fact.Call, "issues", fact.Issues, "controller", fact.Controller, "undone", undone)
	if fact.Controller {
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.ControllerNotice{Kind: "message-refused", Reason: reason})
	}
	return intake.Result{}, e.notice(ctx, tx, fact.Issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason})
}

// EnqueueStatusRefusalNotice tells the caller or architect of a permanent refusal
// while the row still holds its lease. A daemon-owned row must also stand at
// its fence. Call it under the fact lock before settling the row's counts.
func EnqueueStatusRefusalNotice(ctx context.Context, tx pgx.Tx, records record.Store, row record.OutboxRow, write record.StatusWrite, notice record.Notice, now func() time.Time) (bool, error) {
	leased, err := records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
	if err != nil || !leased {
		return false, err
	}
	fence, err := record.ReadFence(ctx, tx, records, row.Issue, false)
	if err != nil || record.LateAt(fence, write) && !write.CallFenced() {
		return false, err
	}
	if write.CallFenced() {
		fresh, err := markStatusCallNotice(ctx, tx, records, row.ID)
		if err != nil || !fresh {
			return false, err
		}
		notice.Reason += fmt.Sprintf(" The call was %s.", write.Call)
	}
	var effect record.OutboxPayload = notice
	if write.CallFenced() && write.Controller {
		effect = record.ControllerNotice{Kind: notice.Kind, Reason: notice.Reason}
	}
	if err := record.EnqueueFenced(ctx, tx, records, row.Issue, effect, now().UTC()); err != nil {
		return false, err
	}
	return true, nil
}

// A refusal and the drop that ends the row may both try to tell its caller.
// They use the same mark in the transaction that queues the notice.
func markStatusCallNotice(ctx context.Context, tx pgx.Tx, records record.Store, row int64) (bool, error) {
	if row == 0 {
		return true, nil
	}
	return records.MarkProcessed(ctx, tx, "status-call-notice", fmt.Sprint(row))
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
		"Dispatch no longer matched that reading, so the write is not made, and %[5]s. "+
		"Read %[2]s again (dispatch read --issue %[2]s), decide again, and %[6]s.",
		fact.Status, fact.Issue, fact.Seq, fact.Call, holds, again)
}

// undoRefusedStatus undoes on issue's record the daemon's write of refused, which Dispatch refused
// after the record counted it (statusRefused, undoRefusedRow), and says whether it did. The
// record restores the status Dispatch shows (record.Issue.DispatchStatus) where it still
// stands where the write put it.
// Row is the count's owner, or zero for a legacy comparison (ownsStatusCount).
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
	if issue.DispatchStatus == "" || issue.DispatchStatus == issue.Status {
		return false, e.store.SetStatusOwner(ctx, tx, issue.Key, 0, false)
	}
	shown := issue.DispatchStatus
	if record.OutOfWorkflow(refused) == record.OutOfWorkflow(shown) {
		issue.Status = shown
		return true, e.store.PutIssue(ctx, tx, issue)
	}
	if err := e.store.SetStatusOwner(ctx, tx, issue.Key, 0, false); err != nil {
		return false, err
	}
	return true, e.applyStatus(ctx, tx, issue, RecordedFact(issue, shown))
}

// ownsStatusCount matches an explicit row owner. With owner zero, only an
// unowned count can match, using the status comparison for rows without ownership.
func ownsStatusCount(issue record.Issue, counted string, owner int64) bool {
	return issue.StatusOwner == owner && (owner != 0 || shouldUndoStatusCount(issue, counted))
}

// shouldUndoStatusCount compares a legacy row's counted status to the record and Dispatch.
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
// An unsent row gives back every count it still owns without reading Dispatch or restoring
// its former run or phase entry. It drops its provisional gate marks and tells its caller.
//
// An unlink's answer keeps the row's provisional marks only where Dispatch shows a detach.
// The outbox names the moved issues Dispatch still shows across the workflow boundary from
// the counted status. undoMoved takes back the counts on those issues in reverse write order.
// A step that commits after the read confirms its status through its own Dispatch event.
//
// When Dispatch permanently refuses the status, the named issue gives up its count first
// (undoRefusedRow), then the moved issues do. The outbox can notify the caller or architect
// while the lease and fence are current. A parent-rule refusal or a drop settles the affected
// counts in its own transaction. A later settle cannot take back a count the row no longer owns.
func (e *Engine) movedSettled(ctx context.Context, tx pgx.Tx, fact intake.MovedSettled) (intake.Result, error) {
	if fact.Unsent {
		return intake.Result{}, e.undoUnsentRow(ctx, tx, fact.Issue, fact.Row)
	}
	if err := e.store.SettleGateMarks(ctx, tx, fact.Row, fact.Detached); err != nil {
		return intake.Result{}, err
	}
	owner, err := e.statusAnswerOwner(ctx, tx, fact.Issue, fact.Row)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Unwritten {
		shown := []record.StatusObservation{{MovedStatus: record.MovedStatus{Issue: fact.Issue}}}
		for _, moved := range fact.Undo {
			shown = append(shown, record.StatusObservation{MovedStatus: record.MovedStatus{Issue: moved.Issue}})
		}
		_, err := e.settleStatusAnswers(ctx, tx, owner, shown, true)
		if err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.statusDecisionEnded(ctx, tx, fact.Issue, fact.Row, true)
	}
	if len(fact.Shown) > 0 {
		if _, err := e.settleStatusAnswers(ctx, tx, owner, fact.Shown, fact.Kept); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.statusDecisionEnded(ctx, tx, fact.Issue, fact.Row, fact.Kept)
	}
	if fact.Kept && owner > 0 {
		if err := e.store.ClearStatusOwnersFromDrop(ctx, tx, fact.Issue, []int64{owner}); err != nil {
			return intake.Result{}, err
		}
	}
	var undone []string
	if !fact.Kept {
		back, err := e.undoRefusedRow(ctx, tx, fact.Issue, fact.Row, owner)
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
	return intake.Result{}, e.statusDecisionEnded(ctx, tx, fact.Issue, fact.Row, fact.Kept)
}

// settleStatusAnswers restores the named issue first, then the option's counts in reverse
// write order. A newer event or a different owner wins, except a refused
// return takes back the phase count that its own return queued.
func (e *Engine) settleStatusAnswers(ctx context.Context, tx pgx.Tx, row int64, shown []record.StatusObservation, kept bool) ([]string, error) {
	if len(shown) == 0 {
		return nil, nil
	}
	var changed []string
	settle := func(answer record.StatusObservation, named bool) error {
		issue, err := e.store.Issue(ctx, tx, answer.Issue)
		if err != nil || issue == nil {
			return err
		}
		owner := row
		status := issue.DispatchStatus
		if answer.Status != "" && answer.Seq >= issue.LastDispatchSeq {
			status = answer.Status
		}
		if named && !kept || !named && record.OutOfWorkflow(status) {
			owner, err = e.dependentStatusOwner(ctx, tx, *issue, row)
			if err != nil {
				return err
			}
		}
		if issue.StatusOwner != owner {
			return nil
		}
		previous := issue.Status
		if answer.Status != "" && answer.Seq >= issue.LastDispatchSeq {
			issue.DispatchStatus = answer.Status
		}
		back, err := e.undoRefusedStatus(ctx, tx, *issue, previous, owner)
		if err != nil {
			return err
		}
		if back {
			changed = append(changed, fmt.Sprintf("%s (%s)", issue.Key, issue.DispatchStatus))
		} else if answer.Status != "" && answer.Seq >= issue.LastDispatchSeq {
			// Even if the count was already exact, keep the Dispatch status on record.
			return e.store.PutIssue(ctx, tx, *issue)
		}
		return nil
	}
	if err := settle(shown[0], true); err != nil {
		return nil, err
	}
	for _, answer := range slices.Backward(shown[1:]) {
		if err := settle(answer, false); err != nil {
			return nil, err
		}
	}
	return changed, nil
}

// dependentStatusOwner identifies a phase count queued by this return. A
// child release elsewhere in a wave and an independent phase write are
// never successors for this purpose.
func (e *Engine) dependentStatusOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, row int64) (int64, error) {
	if row == 0 || issue.StatusOwner <= row {
		return row, nil
	}
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, issue.StatusOwner, issue.Key, nil)
	if queued && write.After == row && write.TracksCount && write.Kind == record.OrdinaryStatusRow && write.Call == "" {
		return issue.StatusOwner, err
	}
	return row, err
}

// undoUnsentRow takes back the counts a late row still owns, in reverse order,
// without restoring the generation or entry at which the row was queued.
// It releases provisional marks and tells the caller that the write was not sent.
func (e *Engine) undoUnsentRow(ctx context.Context, tx pgx.Tx, key string, id int64) error {
	var attempt record.OutboxAttempt
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key, &attempt)
	if err != nil || !queued || !write.TracksCount {
		return err
	}
	if write.UnlinkChildren {
		if err := e.store.SettleGateMarks(ctx, tx, id, nil); err != nil {
			return err
		}
	}
	named, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	sent, pending, err := lateStatusAttempt(named, write.Status, attempt)
	if err != nil {
		return err
	}
	namedOwner := id
	if named != nil {
		namedOwner, err = e.dependentStatusOwner(ctx, tx, *named, id)
		if err != nil {
			return err
		}
	}
	droppedWithLeave := false
	if named != nil && named.StatusOwner == namedOwner {
		droppedWithLeave = !record.OutOfWorkflow(named.Status) && named.DispatchStatus != "" &&
			record.OutOfWorkflow(named.DispatchStatus)
		if _, err := e.undoRefusedStatus(ctx, tx, *named, write.Status, namedOwner); err != nil {
			return err
		}
	}
	if write.Moved != nil && !droppedWithLeave {
		if _, err := e.undoMoved(ctx, tx, *write.Moved, id); err != nil {
			return err
		}
	}
	replay, err := e.store.StatusReplay(ctx, tx, key)
	if err != nil {
		return err
	}
	if pending {
		if replay == nil {
			replay = &record.StatusReplay{}
		}
		if replay.Pending == nil {
			replay.Pending = make(map[int64]record.StatusObservation)
		}
		replay.Pending[id] = sent
	}
	if err := e.endStatusDecision(ctx, tx, key, id, false, replay, pending); err != nil {
		return err
	}
	if droppedWithLeave {
		// The leave already dropped this row, undid the moved counts, and told the caller.
		return nil
	}
	return e.tellDroppedStatusCall(ctx, tx, key, record.DroppedStatusWrite{
		Row: id, Status: write.Status, Call: write.Call, Controller: write.Controller,
	}, "The issue's run or phase entry changed before the write.")
}

// statusAnswerOwner returns the owner for a row's answer. A queued row without
// ownership can settle an unowned count. A dropped row cannot fall back to that comparison.
func (e *Engine) statusAnswerOwner(ctx context.Context, tx pgx.Tx, key string, id int64) (int64, error) {
	if id == 0 {
		return 0, nil
	}
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key, nil)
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
func (e *Engine) undoRefusedRow(ctx context.Context, tx pgx.Tx, key string, id, owner int64) ([]string, error) {
	write, queued, err := e.store.QueuedStatusWrite(ctx, tx, id, key, nil)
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
	if owner != 0 {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return nil, err
		}
		owner, err = e.dependentStatusOwner(ctx, tx, *issue, owner)
		if err != nil {
			return nil, err
		}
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
// outbox no longer holds the row (undoRefusedRow). prepareCallDrops handles a controller
// stop before it counts the new write and keeps the counts that write will own.
// The drop clears a discarded owner and tells callers whose writes will not be retried.
func (e *Engine) dropStatusWrites(ctx context.Context, tx pgx.Tx, issue string, leave func() error) error {
	dropped, err := e.store.DropStatusWrites(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := leave(); err != nil {
		return err
	}
	if len(dropped) > 0 {
		ids := make([]int64, len(dropped))
		for i, row := range dropped {
			ids[i] = row.Row
		}
		if err := e.store.ClearStatusOwnersFromDrop(ctx, tx, issue, ids); err != nil {
			return err
		}
		for _, row := range dropped {
			if err := e.tellDroppedStatusCall(ctx, tx, issue, row, "The issue moved out of work."); err != nil {
				return err
			}
		}
	}
	return e.undoDropped(ctx, tx, issue, dropped, nil)
}

// tellDroppedStatusCall tells a caller why its queued write will not be retried.
func (e *Engine) tellDroppedStatusCall(ctx context.Context, tx pgx.Tx, issue string, row record.DroppedStatusWrite, why string) error {
	if row.Call == "" {
		return nil
	}
	fresh, err := markStatusCallNotice(ctx, tx, e.store, row.Row)
	if err != nil || !fresh {
		return err
	}
	reason := fmt.Sprintf("Legion did not send another attempt to write %s on %s for %s. %s", row.Status, issue, row.Call, why)
	if row.Controller {
		return e.enqueue(ctx, tx, issue, record.ControllerNotice{Kind: "message-refused", Reason: reason})
	}
	return e.notice(ctx, tx, issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason})
}

// droppedCountOwner returns a dropped row's ID, or zero if it did not track ownership.
func droppedCountOwner(write record.DroppedStatusWrite) int64 {
	if write.TracksCount {
		return write.Row
	}
	return 0
}

// undoDropped takes back each count that dropped, the status rows of issue a drop deleted, put on
// the other issues their options move (record.DroppedStatusWrite), last queued first, each as
// Dispatch's refusal of the row would take it back (undoMoved), but on each issue of kept: the
// issues the next stop moves again (prepareCallDrops). It discards provisional
// marks of the dropped row and undoes only counts that row still owns. Each row's
// undo is logged with the row and the issues that kept their counts.
func (e *Engine) undoDropped(ctx context.Context, tx pgx.Tx, issue string, dropped []record.DroppedStatusWrite, kept map[string]bool) error {
	for _, write := range slices.Backward(dropped) {
		if write.Unlink {
			if err := e.store.SettleGateMarks(ctx, tx, write.Row, nil); err != nil {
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
// row of its own whose fence could be read. The current owner must match row
// (ownsStatusCount). Missing issues are skipped. It reports each issue it undid as
// "KEY (status)", with the status that its record took back from Dispatch.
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
		owner := row
		if record.InWorkStatus(write.Status) && record.OutOfWorkflow(issue.DispatchStatus) {
			owner, err = e.dependentStatusOwner(ctx, tx, *issue, row)
			if err != nil {
				return nil, err
			}
		}
		back, err := e.undoRefusedStatus(ctx, tx, *issue, write.Status, owner)
		if err != nil {
			return nil, err
		}
		if back {
			undone = append(undone, fmt.Sprintf("%s (%s)", issue.Key, issue.DispatchStatus))
		}
	}
	return undone, nil
}
