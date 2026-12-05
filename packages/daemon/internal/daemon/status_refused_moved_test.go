package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The settle of the issues a status write's option moves (record.StatusWrite.Moved), at the end of
// the row's run in the outbox (outbox.settleMoved): each is read from Dispatch, and each Dispatch
// shows on the other side of the edge of the workflow from the status the record counted takes
// back the status Dispatch shows (intake.MovedSettled, workflow's movedSettled). A refusal under
// Dispatch's parent rule reads them before it applies anything, and its one fact takes them back
// with the row's own issue (parentRuleRefused, intake.StatusRefused.Undo); any other refusal for
// good takes back the row's own issue with them in the settle's fact (intake.MovedSettled.Kept),
// and every other end leaves the row's own issue's count as it stands. These tests drive the real
// outbox over the key-rule Dispatch of an option row (queueStatusRow), whose reads of a moved
// issue answer the status movedDispatch names for it.

// movedDispatch is an option row's key-rule Dispatch whose read of each issue of shown answers
// the status shown names for it, after the first fails reads of such an issue have failed with a
// 503; every other read and write is the key-rule Dispatch's.
type movedDispatch struct {
	*keyRuleDispatch
	shown map[string]string
	fails int
}

func (d *movedDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	status, moved := d.shown[key]
	if !moved {
		return d.keyRuleDispatch.IssueRow(ctx, key)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fails > 0 {
		d.fails--
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is restarting"}
	}
	return dispatch.Issue{Key: key, Project: "LEGION", Status: status, LastSeq: 100}, nil
}

// movedRow records each of seeds and then queues, on a database of the test's own, the controller's
// move of issue from in_progress to backlog with include_children (queueStatusRow), over a key-rule
// Dispatch giving script, with a workflow engine to apply the facts its run makes. The row names
// moved as the one issue its option moves, counted at backlog, and Dispatch's read of moved
// answers shown.
func movedRow(t *testing.T, issue, moved, shown string, seeds []record.Issue, script ...keyAnswer) (*optionRow, record.Store) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, seed := range seeds {
		seedRecord(t, pool, seed)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
	write.IncludeChildren, write.Controller = true, true
	write.Moved = &[]record.MovedStatus{{Issue: moved, Status: "backlog"}}
	row := queueStatusRow(t, pool, issue, write, []intake.Handler{engine}, script...)
	row.runner.dispatch = &movedDispatch{keyRuleDispatch: row.client, shown: map[string]string{moved: shown}}
	return row, records
}

// settledID is the id the outbox applies the settle of row's moved issues under
// (movedSettledFactID), and refusedID the one it applies Dispatch's parent-rule refusal of the
// row's write under (parentRuleFactID).
func settledID(row *optionRow) string {
	return movedSettledFactID(record.OutboxRow{ID: row.id, Issue: row.issue})
}
func refusedID(row *optionRow) string {
	return parentRuleFactID(record.OutboxRow{ID: row.id, Issue: row.issue})
}

// Ruling dispatch://INFRA-4730/comment/6ec85067-a4c2-4dbb-9f33-abfa048cce93, item 1: "A refusal
// undoes the status on all of them." The record counted the controller's backlog with
// include_children on LEGION-33 and on LEGION-36, an issue its option moves: each reads backlog
// while Dispatch shows in_progress. Dispatch refuses the write with PARENT_STATUS_CONFLICT; the
// outbox reads LEGION-36 at in_progress and applies one fact, which takes LEGION-33 and LEGION-36
// back into Legion's work and tells the controller (parentRuleRefused, workflow's statusRefused).
// The row's end then settles nothing more (settleMoved finds the refusal applied).
// Negative control, run when this was written and then reverted: with the refusal taking back the
// named issue alone, LEGION-36 stayed at backlog.
func TestARefusedOptionWriteUndoesEachIssueItsOptionMoved(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, keyAnswer{file: "status_change_no_option.http"})
	row.run()
	row.wantKeys(1, 1)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for its parent rule")
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, row.pool, records, key); !record.InLegionsWork(got) || got.Status != "in_progress" {
			t.Errorf("the record of %s after the refusal reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", key, got.Status, got.Phase)
		}
	}
	if !factApplied(t, row.pool, refusedID(row)) || factApplied(t, row.pool, settledID(row)) {
		t.Errorf("the outbox applied the refusal %t and a settle %t, want the refusal alone: it took back the moved issue too",
			factApplied(t, row.pool, refusedID(row)), factApplied(t, row.pool, settledID(row)))
	}
	if told := controllerNoticesOfKind(t, row.pool, "LEGION-33", "message-refused"); len(told) != 1 {
		t.Fatalf("the controller's message-refused notices = %+v, want one", told)
	}
}

// The refusal reads the moved issues before it applies anything: Dispatch refuses the write with
// PARENT_STATUS_CONFLICT, and the read of LEGION-36 then fails with a 503. The run applies nothing
// and fails, so the row stays queued, no refusal is applied, and LEGION-33 and LEGION-36 both hold
// the backlog the record counted, as the write is still counted (parentRuleRefused). The next run
// sends the write again under a new attempt, Dispatch refuses it again, the read answers, and the
// one fact takes both back into Legion's work.
// Negative control, run when this was written and then reverted: with the refusal applied before
// the reads, the first run took LEGION-33 back while the row stayed queued to send the write again.
func TestAParentRuleRefusalWhoseMovedReadFailsAppliesNothingUntilTheReadAnswers(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, keyAnswer{file: "status_change_no_option.http"}, keyAnswer{file: "status_change_no_option.http"})
	row.runner.dispatch.(*movedDispatch).fails = 1
	row.run()
	if !row.queued() {
		t.Fatal("the row finished on a refusal whose moved issue it could not read, want it kept to run again")
	}
	if factApplied(t, row.pool, refusedID(row)) {
		t.Fatalf("the outbox applied the refusal under %s though it could not read the moved issue", refusedID(row))
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, row.pool, records, key); record.InLegionsWork(got) || got.Status != "backlog" {
			t.Errorf("the record of %s after the failed read reads %s in %s, want the backlog the write counted", key, got.Status, got.Phase)
		}
	}
	row.run()
	row.wantKeys(2, 1, 2)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it again and the read answered")
	}
	if !factApplied(t, row.pool, refusedID(row)) {
		t.Fatalf("the outbox applied no refusal under %s after the read answered", refusedID(row))
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, row.pool, records, key); !record.InLegionsWork(got) || got.Status != "in_progress" {
			t.Errorf("the record of %s after the refusal reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", key, got.Status, got.Phase)
		}
	}
}

// The restart's late end: the controller writes backlog with include_children on LEGION-33 and
// then todo on it in one turn. The record counted LEGION-36, which the option moves, at backlog
// while Dispatch shows it in_progress, and the todo's return raised LEGION-33's phase entry, so
// the backlog row is of an earlier entry and finishes at its fence without a write (outlived).
// Dispatch never moved LEGION-36, so the row's end reads it at in_progress and takes it back into
// Legion's work (settleMoved), where nothing else would: the status repair passes over an issue
// out of Legion's work.
// Negative control, run when this was written and then reverted: with the settle disabled,
// LEGION-36 stayed out of Legion's work at backlog.
func TestALateOptionWriteTakesBackEachIssueItsOptionMovedThatDispatchDidNotMove(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "in_progress", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	})
	if err := store.Transact(t.Context(), row.pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-33", Role: claim.RolePlanner, Claim: "planner-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("raise the phase entry of LEGION-33: %v", err)
	}
	row.run()
	if row.queued() {
		t.Fatal("the late row is still queued after its run")
	}
	if keys := row.client.keys(); len(keys) != 0 {
		t.Fatalf("the late row sent the status changes %v to Dispatch, want none", keys)
	}
	if got := recordOf(t, row.pool, records, "LEGION-36"); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Fatalf("the record of LEGION-36 after the late row reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", got.Status, got.Phase)
	}
	if got := recordOf(t, row.pool, records, "LEGION-33"); got.Status != "in_progress" {
		t.Fatalf("the record of LEGION-33 after its late row reads %s, want the in_progress it stands at: a late end leaves the row's own issue where the record moved it", got.Status)
	}
}

// The landed end: Dispatch takes the backlog with include_children on LEGION-41 and moves
// LEGION-42 with it, so the row's end reads LEGION-42 at the backlog the record counted, and the
// settle takes back nothing (settleMoved): the count stands, and no settle is applied. This holds
// the settle to the issues Dispatch did not move, not every moved issue at every end.
func TestALandedOptionWriteKeepsTheCountOfEachIssueItsOptionMoved(t *testing.T) {
	t.Parallel()
	// Each record stands past every event of the captured answer, so the answer's entries teach it
	// nothing (applyEntries) and the count is the settle's alone to keep or take back.
	row, records := movedRow(t, "LEGION-41", "LEGION-42", "backlog", []record.Issue{
		{Key: "LEGION-41", Status: "backlog", DispatchStatus: "in_progress", LastDispatchSeq: 100, SeenSeq: 100},
		{Key: "LEGION-42", Status: "backlog", DispatchStatus: "in_progress", LastDispatchSeq: 100, SeenSeq: 100},
	}, keyAnswer{file: "status_change_include_children.http"})
	row.run()
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch took it")
	}
	if keys := row.client.keys(); len(keys) != 1 {
		t.Fatalf("the row sent the status changes %v to Dispatch, want one", keys)
	}
	if got := recordOf(t, row.pool, records, "LEGION-42"); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Fatalf("the record of LEGION-42 after the landed write reads %s in %s, want the backlog it counted", got.Status, got.Phase)
	}
	if got := recordOf(t, row.pool, records, "LEGION-41"); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Fatalf("the record of LEGION-41 after its landed write reads %s in %s, want the backlog it counted", got.Status, got.Phase)
	}
	if factApplied(t, row.pool, settledID(row)) {
		t.Fatalf("the outbox applied a settle under %s, want none: Dispatch moved every issue the write counted", settledID(row))
	}
}

// A landed write whose moved issue Dispatch shows unmoved: Dispatch takes the backlog with
// include_children on LEGION-41, but LEGION-42 left the subtree since the call, so the row's end
// reads it at in_progress and the settle takes it back into Legion's work, while LEGION-41 keeps
// the backlog Dispatch moved it to (intake.MovedSettled.Kept): only a refusal for good takes the
// row's own issue back.
// Negative control, run when this was written and then reverted: with the settle taking the row's
// own issue back at every end, LEGION-41 came back into Legion's work at the in_progress its copy
// still showed.
func TestALandedOptionWriteWithAnUnmovedIssueKeepsItsOwnIssuesCount(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-41", "LEGION-42", "in_progress", []record.Issue{
		{Key: "LEGION-41", Status: "backlog", DispatchStatus: "in_progress", LastDispatchSeq: 100, SeenSeq: 100},
		{Key: "LEGION-42", Status: "backlog", DispatchStatus: "in_progress", LastDispatchSeq: 100, SeenSeq: 100},
	}, keyAnswer{file: "status_change_include_children.http"})
	row.run()
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch took it")
	}
	if !factApplied(t, row.pool, settledID(row)) {
		t.Fatalf("the outbox applied no settle under %s, want one: Dispatch shows LEGION-42 unmoved", settledID(row))
	}
	if got := recordOf(t, row.pool, records, "LEGION-42"); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Errorf("the record of LEGION-42 after the landed write reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", got.Status, got.Phase)
	}
	if got := recordOf(t, row.pool, records, "LEGION-41"); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Errorf("the record of LEGION-41 after its landed write reads %s in %s, want the backlog Dispatch moved it to", got.Status, got.Phase)
	}
}

// refusedForGood is Dispatch's 400 on a status change it refuses the same way on every attempt
// (dispatch.PermanentRefusal), no PARENT_STATUS_CONFLICT.
var refusedForGood = keyAnswer{err: &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_STATUS", Message: "no such status"}}

// Ruling dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024, item (m): Dispatch
// refuses the controller's backlog with include_children on LEGION-33 for good. The outbox reads
// LEGION-36, which the option moves, at the in_progress Dispatch shows, and the settle's one fact
// takes LEGION-33 back into Legion's work with LEGION-36 (settleMoved, workflow's movedSettled and
// undoRefusedRow), applying no parent-rule refusal. The row finishes refused, and its architect is
// told that the counts went back.
// Negative control, run when this was written and then reverted: with the settle keeping the row's
// own issue's count at every end, LEGION-33 stayed at backlog while LEGION-36 came back into work.
func TestAnOptionWriteRefusedForGoodUndoesItsOwnIssueWithEachIssueItsOptionMoved(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, refusedForGood)
	row.run()
	row.wantKeys(1, 1)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for good")
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, row.pool, records, key); !record.InLegionsWork(got) || got.Status != "in_progress" {
			t.Errorf("the record of %s after the refusal for good reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", key, got.Status, got.Phase)
		}
	}
	if !factApplied(t, row.pool, settledID(row)) || factApplied(t, row.pool, refusedID(row)) {
		t.Errorf("the outbox applied a settle %t and the parent rule's refusal %t, want the settle alone",
			factApplied(t, row.pool, settledID(row)), factApplied(t, row.pool, refusedID(row)))
	}
	told := noticesOfKind(t, row.pool, "LEGION-33", "message-refused")
	if len(told) != 1 || !strings.Contains(told[0].Reason, "The status backlog is not set. The daemon had counted it on the issue") {
		t.Fatalf("the architect's message-refused notices = %+v, want one saying the daemon takes back what it counted", told)
	}
}

// raisingDispatch is movedDispatch whose status change first runs raise: a move the record takes
// while Dispatch decides the write.
type raisingDispatch struct {
	*movedDispatch
	raise func()
}

func (d *raisingDispatch) ChangeStatus(ctx context.Context, issue string, change dispatch.StatusChange) (dispatch.StatusChangeResult, error) {
	d.raise()
	return d.movedDispatch.ChangeStatus(ctx, issue, change)
}

// A refusal for good of a write whose issue's phase entry was raised while Dispatch decided it:
// the row passed its fence before it was sent, and the record has moved on since, so the settle
// changes nothing of LEGION-33, which no longer stands where the write was asked for, as a
// parent-rule refusal of an earlier entry changes nothing of its issue (statusRefused,
// undoRefusedRow), and still takes LEGION-36 back into Legion's work, whose count stands where the
// write put it.
// Negative control, run when this was written and then reverted: with the settle reading no fence
// off the row, LEGION-33 came back into Legion's work at the in_progress its copy showed.
func TestAnOptionWriteRefusedForGoodAtAnEarlierPhaseEntryChangesNothingOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	row, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, refusedForGood)
	row.runner.dispatch = &raisingDispatch{movedDispatch: row.runner.dispatch.(*movedDispatch), raise: func() {
		if err := store.Transact(t.Context(), row.pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-33", Role: claim.RolePlanner, Claim: "planner-claim", Entry: 1})
		}); err != nil {
			t.Errorf("raise the phase entry of LEGION-33: %v", err)
		}
	}}
	row.run()
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for good")
	}
	if !factApplied(t, row.pool, settledID(row)) {
		t.Fatalf("the outbox applied no settle under %s after the refusal for good", settledID(row))
	}
	if got := recordOf(t, row.pool, records, "LEGION-33"); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Errorf("the record of LEGION-33 after the refusal of a write of its earlier phase entry reads %s in %s, want the backlog it holds", got.Status, got.Phase)
	}
	if got := recordOf(t, row.pool, records, "LEGION-36"); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Errorf("the record of LEGION-36 after the refusal for good reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", got.Status, got.Phase)
	}
}

// The controller's todo with parent include on LEGION-46, counted as a return into Legion's work
// with the in_progress it writes on LEGION-45 above it, while Dispatch shows both at backlog.
// Dispatch refuses the write for good. The settle's one fact takes LEGION-46 out of Legion's work
// at the backlog Dispatch shows, a move out of the workflow that drops its status rows, the
// refused row among them (workflow's applyStatus, dropStatusWrites), and then LEGION-45, and it
// tells the architect of the refusal (settleMoved), so the row's finish finds the row gone and
// still nothing is lost (finishRefused).
// Negative control, run when this was written and then reverted: with the notice queued beside
// the row's finish under its lease, the finish found the row the fact had dropped, and no notice
// was committed.
func TestAnIncludeParentTodoRefusedForGoodTakesItsIssueOutOfWorkAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, keptSeed("LEGION-46", "todo", "backlog"))
	seedRecord(t, pool, keptSeed("LEGION-45", "in_progress", "backlog"))
	row := keptQueueFenced(t, pool, records, "LEGION-46", keptIncludeTodo(record.MovedStatus{Issue: "LEGION-45", Status: "in_progress"}),
		record.FirstFence, []intake.Handler{keptEngine(records)}, refusedForGood)
	row.client.issue.Status = "backlog"
	row.runner.dispatch = &movedDispatch{keyRuleDispatch: row.client, shown: map[string]string{"LEGION-45": "backlog"}}
	row.run()
	row.wantKeys(1, 1)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for good")
	}
	for _, key := range []string{"LEGION-46", "LEGION-45"} {
		if got := recordOf(t, pool, records, key); record.InLegionsWork(got) || got.Status != "backlog" {
			t.Errorf("the record of %s after the refusal for good reads %s in %q, want it out of Legion's work at the backlog Dispatch shows", key, got.Status, got.Phase)
		}
	}
	told := noticesOfKind(t, pool, "LEGION-46", "message-refused")
	if len(told) != 1 || !strings.Contains(told[0].Reason, "The status todo is not set. The daemon had counted it on the issue") {
		t.Fatalf("the architect's message-refused notices = %+v, want one saying the daemon takes back what it counted", told)
	}
}

// The controller's backlog with include_children on LEGION-33, whose copy named no recorded issue
// under it, so the row names none its option moves (record.StatusWrite.Moved nil). Dispatch
// refuses the write for good. The row's end is settled as any include write's
// (record.StatusWrite.Includes, settleMoved): the settle's fact takes LEGION-33 back into Legion's
// work at the in_progress Dispatch shows (workflow's undoRefusedRow), and tells its architect once.
// Negative control, run when this was written and then reverted: with the settle run only for a
// row that names moved issues, LEGION-33 stayed at the backlog the record counted and no notice
// was committed.
func TestAnIncludeRowThatMovesNoRecordedIssueRefusedForGoodUndoesItsOwnIssue(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedRecord(t, pool, record.Issue{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100})
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	row := queueOptionRow(t, pool, "LEGION-33", []intake.Handler{engine}, true, refusedForGood)
	row.run()
	row.wantKeys(1, 1)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for good")
	}
	if got := recordOf(t, pool, records, "LEGION-33"); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Errorf("the record of LEGION-33 after the refusal for good reads %s in %q, want it back in Legion's work at the in_progress Dispatch shows", got.Status, got.Phase)
	}
	if !factApplied(t, pool, settledID(row)) {
		t.Errorf("the outbox applied no settle under %s after the refusal for good", settledID(row))
	}
	told := noticesOfKind(t, pool, "LEGION-33", "message-refused")
	if len(told) != 1 || !strings.Contains(told[0].Reason, "The status backlog is not set. The daemon had counted it on the issue") {
		t.Fatalf("the architect's message-refused notices = %+v, want one saying the daemon takes back what it counted", told)
	}
}
