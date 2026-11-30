package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
// with the row's own issue (parentRuleRefused, intake.StatusRefused.Undo). These tests drive the
// real outbox over the key-rule Dispatch of an option row (queueOptionRow), whose reads of a moved
// issue answer the status movedDispatch names for it.

// movedDispatch is an option row's key-rule Dispatch whose read of each issue of shown answers
// the status shown names for it, after the first fails reads of such an issue have failed with a
// 503; every other read and write is the key-rule Dispatch's.
type movedDispatch struct {
	*keyRuleDispatch
	shown map[string]string
	fails int
}

func (d *movedDispatch) GetIssue(ctx context.Context, key string) (dispatch.Issue, error) {
	status, moved := d.shown[key]
	if !moved {
		return d.keyRuleDispatch.GetIssue(ctx, key)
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
// move of issue from in_progress to backlog with include_children (queueOptionRow), over a key-rule
// Dispatch giving script, with a workflow engine to apply the facts its run makes. The row names
// moved as the one issue its option moves, counted at backlog, and Dispatch's read of moved
// answers shown.
func movedRow(t *testing.T, issue, moved, shown string, seeds []record.Issue, script ...keyAnswer) (*optionRow, *store.Pool, record.Store) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, seed := range seeds {
		seedRecord(t, pool, seed)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	row := queueOptionRow(t, pool, issue, []intake.Handler{engine}, true, script...)
	names, err := json.Marshal([]record.MovedStatus{{Issue: moved, Status: "backlog"}})
	if err != nil {
		t.Fatalf("encode the moved issues: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update outbox set payload = payload || jsonb_build_object('moved', $2::jsonb) where id = $1`,
		row.id, string(names)); err != nil {
		t.Fatalf("name %s as moved by the option row of %s: %v", moved, issue, err)
	}
	row.runner.dispatch = &movedDispatch{keyRuleDispatch: row.client, shown: map[string]string{moved: shown}}
	return row, pool, records
}

// settledID is the id the outbox applies the settle of row's moved issues under, and refusedID
// the one it applies Dispatch's parent-rule refusal of the row's write under (parentRuleFactID).
func settledID(row *optionRow) string { return fmt.Sprintf("status-moved:%s:%d", row.issue, row.id) }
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
	row, pool, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, keyAnswer{file: "status_change_no_option.http"})
	row.run()
	row.wantKeys(1, 1)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it for its parent rule")
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, pool, records, key); !record.InLegionsWork(got) || got.Status != "in_progress" {
			t.Errorf("the record of %s after the refusal reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", key, got.Status, got.Phase)
		}
	}
	if !factApplied(t, pool, refusedID(row)) || factApplied(t, pool, settledID(row)) {
		t.Errorf("the outbox applied the refusal %t and a settle %t, want the refusal alone: it took back the moved issue too",
			factApplied(t, pool, refusedID(row)), factApplied(t, pool, settledID(row)))
	}
	if told := controllerNoticesOfKind(t, pool, "LEGION-33", "message-refused"); len(told) != 1 {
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
	row, pool, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	}, keyAnswer{file: "status_change_no_option.http"}, keyAnswer{file: "status_change_no_option.http"})
	row.runner.dispatch.(*movedDispatch).fails = 1
	row.run()
	if !row.queued() {
		t.Fatal("the row finished on a refusal whose moved issue it could not read, want it kept to run again")
	}
	if factApplied(t, pool, refusedID(row)) {
		t.Fatalf("the outbox applied the refusal under %s though it could not read the moved issue", refusedID(row))
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, pool, records, key); record.InLegionsWork(got) || got.Status != "backlog" {
			t.Errorf("the record of %s after the failed read reads %s in %s, want the backlog the write counted", key, got.Status, got.Phase)
		}
	}
	row.run()
	row.wantKeys(2, 1, 2)
	if row.queued() {
		t.Fatal("the row is still queued after Dispatch refused it again and the read answered")
	}
	if !factApplied(t, pool, refusedID(row)) {
		t.Fatalf("the outbox applied no refusal under %s after the read answered", refusedID(row))
	}
	for _, key := range []string{"LEGION-33", "LEGION-36"} {
		if got := recordOf(t, pool, records, key); !record.InLegionsWork(got) || got.Status != "in_progress" {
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
	row, pool, records := movedRow(t, "LEGION-33", "LEGION-36", "in_progress", []record.Issue{
		{Key: "LEGION-33", Status: "in_progress", DispatchStatus: "in_progress", SeenSeq: 100},
		{Key: "LEGION-36", Status: "backlog", DispatchStatus: "in_progress", SeenSeq: 100},
	})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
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
	if got := recordOf(t, pool, records, "LEGION-36"); !record.InLegionsWork(got) || got.Status != "in_progress" {
		t.Fatalf("the record of LEGION-36 after the late row reads %s in %s, want it back in Legion's work at the in_progress Dispatch shows", got.Status, got.Phase)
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
	row, pool, records := movedRow(t, "LEGION-41", "LEGION-42", "backlog", []record.Issue{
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
	if got := recordOf(t, pool, records, "LEGION-42"); record.InLegionsWork(got) || got.Status != "backlog" {
		t.Fatalf("the record of LEGION-42 after the landed write reads %s in %s, want the backlog it counted", got.Status, got.Phase)
	}
	if factApplied(t, pool, settledID(row)) {
		t.Fatalf("the outbox applied a settle under %s, want none: Dispatch moved every issue the write counted", settledID(row))
	}
}
