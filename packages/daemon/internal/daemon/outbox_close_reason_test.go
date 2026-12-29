package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const closeReason = "Closed at its architect's request: the human decided no change is needed"

type dispatchCloses struct {
	board   *outboxDispatch
	sent    []dispatch.CloseRequest
	records []dispatch.CloseRecord
	lose    bool
	other   bool
}

func (c *dispatchCloses) request(_ context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	c.sent = append(c.sent, request)
	answer := dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID, ExpectedRevision: request.ExpectedRevision, Revision: c.board.issue.LastSeq}
	switch {
	case c.board.issue.Status == record.DoneStatus || c.other:
		c.board.issue.Status = record.DoneStatus
		answer.Outcome = "already_closed"
	default:
		c.board.issue.Status, c.board.issue.LastSeq = record.DoneStatus, c.board.issue.LastSeq+1
		answer.Outcome, answer.Revision = closedOutcome, c.board.issue.LastSeq
	}
	c.records = append(c.records, answer)
	if c.lose && answer.Outcome == closedOutcome {
		return dispatch.CloseRecord{}, errors.New("read the answer of POST /api/v2/issues/" + issue + "/close: unexpected EOF")
	}
	return answer, nil
}

func (c *dispatchCloses) state(_ context.Context, issue string) (dispatch.CloseState, error) {
	state := dispatch.CloseState{Issue: issue, Revision: c.board.issue.LastSeq, State: "open"}
	if c.board.issue.Status == record.DoneStatus {
		state.State, state.Disposition = "closed", "verified"
	}
	if n := len(c.records); n > 0 {
		state.Request = &c.records[n-1]
	}
	return state, nil
}

func closeOutbox(t *testing.T, closes *dispatchCloses) *outbox {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	putOutboxIssue(t, pool, records, record.Issue{Key: closeRequestIssue, Project: "LEGION", Tree: closeRequestIssue,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Title: closeRequestIssue, Phase: phase.Done, Generation: 1, Status: "retro", DispatchStatus: "in_progress"})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, closeRequestIssue, record.CloseRequest("in_progress", closeReason, 1), now))
	closes.board = &outboxDispatch{issue: dispatch.Issue{Key: closeRequestIssue, Status: "in_progress", LastSeq: 4}}
	return &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: closes.board, requestClose: closes.request, closeState: closes.state,
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
}

func runOutboxAt(t *testing.T, r *outbox, at time.Time) {
	t.Helper()
	r.now = func() time.Time { return at }
	if err := r.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox at %s: %v", at, err)
	}
}

func noticeKinds(t *testing.T, runner *outbox) map[string]int {
	t.Helper()
	rows, err := runner.pool.Query(t.Context(), `select payload->>'kind' from outbox where issue = $1 and kind = $2`, closeRequestIssue, record.OutboxKindNotice)
	if err != nil {
		t.Fatalf("read the notices of %s: %v", closeRequestIssue, err)
	}
	defer rows.Close()
	kinds := map[string]int{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("read a notice of %s: %v", closeRequestIssue, err)
		}
		kinds[kind]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notices of %s: %v", closeRequestIssue, err)
	}
	return kinds
}

func queuedReasons(t *testing.T, runner *outbox) []string {
	t.Helper()
	rows, err := runner.pool.Query(t.Context(), `select payload->>'body' from outbox where issue = $1 and kind = $2 order by id`,
		closeRequestIssue, record.OutboxKindDispatchMessage)
	if err != nil {
		t.Fatalf("read the queued comments of %s: %v", closeRequestIssue, err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatalf("read a queued comment of %s: %v", closeRequestIssue, err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued comments of %s: %v", closeRequestIssue, err)
	}
	return bodies
}

func closeRowsLeft(t *testing.T, runner *outbox) int {
	t.Helper()
	var left int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`,
		closeRequestIssue, record.OutboxKindDispatchStatus).Scan(&left); err != nil {
		t.Fatalf("count the close rows of %s: %v", closeRequestIssue, err)
	}
	return left
}

func TestACommentDispatchRefusesAfterTheCloseTellsNoCloseRefusal(t *testing.T) {
	t.Parallel()
	closes := &dispatchCloses{}
	runner := closeOutbox(t, closes)
	closes.board.postErr = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: "INVALID_BODY", Message: "the comment is refused"}
	now := runner.now()

	runOutboxAt(t, runner, now)
	if got := queuedReasons(t, runner); len(got) != 1 || got[0] != closeReason || closeRowsLeft(t, runner) != 0 {
		t.Fatalf("after Dispatch closed the issue: queued comments %q, close rows %d; want the reason queued once as its own comment and the close finished",
			got, closeRowsLeft(t, runner))
	}
	runOutboxAt(t, runner, now.Add(time.Second))

	if len(closes.board.messages) != 1 || !strings.HasPrefix(closes.board.messages[0], closeReason) {
		t.Fatalf("comments sent = %q, want the reason sent once, as its own row", closes.board.messages)
	}
	if kinds := noticeKinds(t, runner); kinds["close-refused"] != 0 || kinds["message-refused"] != 1 {
		t.Fatalf("notices = %v, want the comment's refusal told once and no close-refused: Dispatch closed the issue", kinds)
	}
}

func TestACloseWhoseAnswerWasLostQueuesItsReasonOnceOnTheNextRun(t *testing.T) {
	t.Parallel()
	closes := &dispatchCloses{lose: true}
	runner := closeOutbox(t, closes)
	now := runner.now()

	runOutboxAt(t, runner, now)
	if len(closes.records) != 1 || closes.records[0].Outcome != closedOutcome || closeRowsLeft(t, runner) != 1 || len(queuedReasons(t, runner)) != 0 {
		t.Fatalf("after the lost answer: Dispatch's records %+v, close rows %d, queued comments %q; want the close committed, its row kept for a retry, and no reason yet",
			closes.records, closeRowsLeft(t, runner), queuedReasons(t, runner))
	}
	var next time.Time
	if err := runner.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = $2`, closeRequestIssue, record.OutboxKindDispatchStatus).Scan(&next); err != nil {
		t.Fatalf("read the close row's retry: %v", err)
	}
	runOutboxAt(t, runner, next)
	runOutboxAt(t, runner, next.Add(time.Second))
	runOutboxAt(t, runner, next.Add(time.Hour))

	if len(closes.board.messages) != 1 || !strings.HasPrefix(closes.board.messages[0], closeReason) {
		t.Fatalf("comments sent = %q, want the reason of the close this row made sent once", closes.board.messages)
	}
	if len(closes.sent) != 1 || len(closes.records) != 1 || closes.records[0].RequestID != closes.sent[0].RequestID {
		t.Fatalf("close requests %+v and their receipts %+v at the end, want the original request and its committed receipt only", closes.sent, closes.records)
	}
	if closeRowsLeft(t, runner) != 0 || len(queuedReasons(t, runner)) != 0 {
		t.Fatalf("close rows %d and queued comments %q at the end, want none", closeRowsLeft(t, runner), queuedReasons(t, runner))
	}
}

func TestACloseAnotherCloseMadeQueuesNoReason(t *testing.T) {
	t.Parallel()
	closes := &dispatchCloses{other: true}
	runner := closeOutbox(t, closes)
	now := runner.now()

	runOutboxAt(t, runner, now)
	runOutboxAt(t, runner, now.Add(time.Second))

	if len(closes.sent) != 1 || len(closes.board.messages) != 0 || len(queuedReasons(t, runner)) != 0 || closeRowsLeft(t, runner) != 0 {
		t.Fatalf("requests %d, comments sent %q, queued %q, close rows %d; want one request answered already_closed, no reason and the close finished",
			len(closes.sent), closes.board.messages, queuedReasons(t, runner), closeRowsLeft(t, runner))
	}
	if kinds := noticeKinds(t, runner); len(kinds) != 0 {
		t.Fatalf("notices = %v, want none", kinds)
	}
}
