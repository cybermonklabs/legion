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

// statusRefused is Dispatch's refusal, with PARENT_STATUS_CONFLICT, of a status write the daemon
// queued that is no close (intake.StatusRefused; decision 12 of dispatch://INFRA-4730). The record
// counted the write before its echo (R16 of dispatch://INFRA-3320), so the write is undone
// (undoRefusedStatus), and whoever asked for the write is told the code and the issues Dispatch
// named: the issue's architect, or the project's controller for its set_status. A refusal of a
// write of an earlier run or phase entry changes and tells nothing of its issue, since the issue
// no longer stands where the write was asked for.
//
// The outbox read the issues the write's option moves before it applied the refusal, and names
// each Dispatch shows unmoved (intake.StatusRefused.Undo); each is undone after the row's issue,
// in the same transaction (undoMoved), at an earlier run or phase entry too, since each is undone
// only where it still stands where the count put it. So the refusal is the settle of the row's
// end (movedSettled), and the outbox settles nothing more for it. The notice names none of them.
func (e *Engine) statusRefused(ctx context.Context, tx pgx.Tx, fact intake.StatusRefused) (intake.Result, error) {
	fence, err := record.ReadFence(ctx, tx, e.store, fact.Issue, false)
	if err != nil {
		return intake.Result{}, err
	}
	if fence.Outlives(record.Fence{Generation: fact.Generation, Entry: fact.Entry}) {
		undone, err := e.undoMoved(ctx, tx, fact.Undo)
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
		back, err := e.undoRefusedStatus(ctx, tx, *issue, fact.Status)
		if err != nil {
			return intake.Result{}, err
		}
		if back {
			holds = fmt.Sprintf("the daemon takes %s again, the status Dispatch shows of it", issue.DispatchStatus)
		}
	}
	undone, err := e.undoMoved(ctx, tx, fact.Undo)
	if err != nil {
		return intake.Result{}, err
	}
	named := "an issue it did not name"
	if len(fact.Issues) > 0 {
		named = strings.Join(fact.Issues, ", ")
	}
	reason := fmt.Sprintf("Dispatch refused the daemon's write of %s on %s with PARENT_STATUS_CONFLICT, since it would leave a parent's status out of line with its children's: %s. The write is not made again, and %s. Move those issues, or ask for the write again with the option that moves or unlinks them.",
		fact.Status, fact.Issue, named, holds)
	e.logOnCommit(ctx, "workflow: a refused status write is undone and its caller told", "issue", fact.Issue, "status", fact.Status,
		"issues", fact.Issues, "controller", fact.Controller, "undone", undone)
	if fact.Controller {
		return intake.Result{}, e.enqueue(ctx, tx, fact.Issue, record.ControllerNotice{Kind: "message-refused", Reason: reason})
	}
	return intake.Result{}, e.notice(ctx, tx, fact.Issue, record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: reason})
}

// undoRefusedStatus undoes on issue's record the daemon's write of refused, which Dispatch refused
// after the record counted it (statusRefused), and says whether it did: the record takes again the
// status Dispatch shows of it (record.Issue.DispatchStatus), where it still stands where the write
// put it.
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
func (e *Engine) undoRefusedStatus(ctx context.Context, tx pgx.Tx, issue record.Issue, refused string) (bool, error) {
	shown := issue.DispatchStatus
	if shown == "" || shown == refused {
		return false, nil
	}
	stop := record.OutOfWorkflow(refused)
	if stop == record.OutOfWorkflow(shown) {
		if issue.Status != refused {
			return false, nil
		}
		issue.Status = shown
		return true, e.store.PutIssue(ctx, tx, issue)
	}
	if stop && issue.Status != refused || !stop && !record.InLegionsWork(issue) {
		return false, nil
	}
	return true, e.applyStatus(ctx, tx, issue, RecordedFact(issue, shown))
}

// movedSettled is the end of a status write whose option moves other issues (intake.MovedSettled,
// record.StatusWrite.Moved): the outbox read each moved issue from Dispatch once the row's run
// ended it — landed, superseded, late, or refused for good — and names each that Dispatch shows on
// the other side of the edge of the workflow from the status the record counted for it
// (countCallWrite). A moved issue's count stands only where Dispatch moved it, so each of them is
// undone (undoMoved). An undo of an issue Dispatch did move after all, in a step the read did not
// see yet, is put right by that issue's own event, which dispatchIssue takes as any other: the
// write queued no row of that issue's own (record.Store.CountedStatusWriteQueued). It tells
// nobody: a write that ends late or superseded tells nobody of its own issue either. Dispatch's
// refusal under its parent rule settles the moved issues in its own fact instead (statusRefused).
func (e *Engine) movedSettled(ctx context.Context, tx pgx.Tx, fact intake.MovedSettled) (intake.Result, error) {
	undone, err := e.undoMoved(ctx, tx, fact.Undo)
	if err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: each issue a status write's option did not move takes back the status Dispatch shows",
		"issue", fact.Issue, "row", fact.Row, "undone", undone)
	return intake.Result{}, nil
}

// undoMoved undoes the count of each issue of moved, issues a status write's option moves that
// the record counted when the write was queued (countCallWrite) and that Dispatch did not move
// (movedSettled, statusRefused), each as undoRefusedStatus undoes a refused write's own issue: in
// the reverse of the order they were counted in, so an issue include_children counted out of work
// comes back into work after the issue above it, and an ancestor include_parent counted into work
// leaves after the issue under it. A moved issue has no row of its own whose fence could be read,
// so it is undone only where it still stands where the count put it, which undoRefusedStatus asks
// of each; one the daemon no longer records is passed over. It answers each issue it undid, as
// "KEY (status)" with the status Dispatch shows of it, which its record takes again.
func (e *Engine) undoMoved(ctx context.Context, tx pgx.Tx, moved []record.MovedStatus) ([]string, error) {
	var undone []string
	for _, write := range slices.Backward(moved) {
		issue, err := e.store.Issue(ctx, tx, write.Issue)
		if err != nil {
			return nil, err
		}
		if issue == nil {
			continue
		}
		back, err := e.undoRefusedStatus(ctx, tx, *issue, write.Status)
		if err != nil {
			return nil, err
		}
		if back {
			undone = append(undone, fmt.Sprintf("%s (%s)", issue.Key, issue.DispatchStatus))
		}
	}
	return undone, nil
}
