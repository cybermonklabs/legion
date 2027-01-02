package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	closeReason      = "Closed at its architect's request: the human decided no change is needed"
	closeAgainReason = "Closed at its architect's request: the fix is on main"
)

type dispatchCloses struct {
	board    *outboxDispatch
	sent     []dispatch.CloseRequest
	records  []dispatch.CloseRecord
	refusals int
	lose     bool
	other    bool
	answered func()
}

var checkPending = dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING", Message: "Check c-tests has not passed at 3f2a."}

func (c *dispatchCloses) request(_ context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	c.sent = append(c.sent, request)
	answer := dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID, ExpectedRevision: request.ExpectedRevision, Revision: c.board.issue.LastSeq}
	repeated := slices.IndexFunc(c.records, func(kept dispatch.CloseRecord) bool { return kept.RequestID == request.RequestID })
	switch {
	case repeated >= 0:
		answer = c.records[repeated]
	case c.refusals > 0:
		c.refusals--
		answer.Outcome, answer.Code, answer.Reason = "refused", checkPending.Code, checkPending.Message
	case c.board.issue.Status == record.DoneStatus || c.other:
		c.board.issue.Status = record.DoneStatus
		answer.Outcome = "already_closed"
	default:
		c.board.issue.Status, c.board.issue.LastSeq = record.DoneStatus, c.board.issue.LastSeq+1
		answer.Outcome, answer.Revision = closedOutcome, c.board.issue.LastSeq
	}
	if repeated < 0 {
		c.records = append(c.records, answer)
	}
	if c.answered != nil {
		c.answered()
	}
	if answer.Outcome == "refused" {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: checkPending.Status, Code: answer.Code, Message: answer.Reason}
	}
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

type reasonPost struct {
	at        time.Time
	key, body string
}

type reasonBoard struct {
	*outboxDispatch
	now   func() time.Time
	posts []reasonPost
}

func (d *reasonBoard) PostNoticeComment(ctx context.Context, issue, body, key string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, issue, body, key, refusal)
}

func (d *reasonBoard) PostComment(_ context.Context, _, body, key string) error {
	d.posts = append(d.posts, reasonPost{at: d.now(), key: key, body: body})
	return nil
}

func (d *reasonBoard) NoticeBodiesSince(_ context.Context, _ string, since time.Time) ([]dispatch.NoticeBody, error) {
	var found []dispatch.NoticeBody
	for _, post := range d.posts {
		if !post.at.Before(since) {
			found = append(found, dispatch.NoticeBody{Event: "comment.created", Body: post.body, ByWriter: true})
		}
	}
	return found, nil
}

type lapsedClose struct {
	closes *dispatchCloses
	second *outbox
	row    int64
	at     time.Time
}

func (l lapsedClose) claim(t *testing.T) record.OutboxRow {
	t.Helper()
	var held record.OutboxRow
	var claimed bool
	if err := store.Transact(t.Context(), l.second.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, claimed, err = l.second.records.ClaimRow(ctx, tx, l.row, l.at, outboxLease)
		return err
	}); err != nil || !claimed {
		t.Fatalf("claim the close row %d at %s = %t, %v; want the lapsed lease taken", l.row, l.at, claimed, err)
	}
	return held
}

func (l lapsedClose) runHeld(t *testing.T, want error) (settle func()) {
	t.Helper()
	held := l.claim(t)
	l.second.now = func() time.Time { return l.at }
	err := l.second.execute(t.Context(), held)
	matches := errors.Is(err, want)
	if _, reason := want.(*finishedWith); reason {
		matches = errors.As(err, new(*finishedWith))
	}
	if !matches {
		t.Fatalf("the second run of the close row %d answered %v, want %v", l.row, err, want)
	}
	return func() { l.second.settle(t.Context(), held, err) }
}

func architectRuns(t *testing.T, runner *outbox, issue string) {
	t.Helper()
	runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, runner.supervisor, issue, supervise.StateWorking, "ses_architect")
}

func (l lapsedClose) closedByAnother() {
	reopened := l.closes.board.issue.LastSeq + 1
	l.closes.board.issue.LastSeq = reopened + 1
	l.closes.records = append(l.closes.records, dispatch.CloseRecord{Issue: closeRequestIssue, RequestID: "another close",
		ExpectedRevision: reopened, Outcome: closedOutcome, Revision: reopened + 1})
}

func (l lapsedClose) runReopened(t *testing.T, answer *dispatch.Error) (settle func()) {
	t.Helper()
	architectRuns(t, l.second, closeRequestIssue)
	l.closedByAnother()
	l.closes.board.issue.Status, l.closes.board.issue.LastSeq = "in_progress", l.closes.board.issue.LastSeq+1
	l.second.requestClose = func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		return dispatch.CloseRecord{}, answer
	}
	return l.runHeld(t, answer)
}

func (l lapsedClose) apply(t *testing.T, source string, fact intake.Fact) {
	t.Helper()
	engine := workflow.New(l.second.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return l.at }},
		quietLogger(), workflowtest.Core)
	if result, err := intake.ApplyFact(t.Context(), l.second.pool, source, uuid.NewString(), fact, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply %+v: %+v, %v", fact, result.Refusal, err)
	}
}

func (l lapsedClose) closeAgain(t *testing.T) {
	t.Helper()
	l.apply(t, "api", intake.CloseRoot{Issue: closeRequestIssue, Reason: "the fix is on main"})
}

func (l lapsedClose) drop(t *testing.T) {
	t.Helper()
	if err := store.Transact(t.Context(), l.second.pool, func(ctx context.Context, tx pgx.Tx) error {
		return l.second.records.DropStatusWrites(ctx, tx, closeRequestIssue)
	}); err != nil {
		t.Fatalf("drop the close row: %v", err)
	}
}

func (l lapsedClose) listedDone(t *testing.T) {
	t.Helper()
	before := readIssue(t, l.second.pool, closeRequestIssue)
	l.apply(t, taskStatusReadSource, intake.DispatchIssue{Key: closeRequestIssue, ResolvedRepo: "acme/widgets", Seq: before.LastDispatchSeq + 1, Type: "issue.closed",
		Status: record.DoneStatus, Title: closeRequestIssue, HandedOver: before.HandedOver, Listed: true})
	if got := readIssue(t, l.second.pool, closeRequestIssue); before.Status == record.DoneStatus || got.Status != record.DoneStatus {
		t.Fatalf("the listed close took the record from %s to %s, want it to end at done", before.Status, got.Status)
	}
}

type closeRow struct {
	ID       int64
	Payload  record.StatusWrite
	Attempts int
	Leased   bool
	Created  time.Time
	Next     time.Time
}

func waitingCloseRows(t *testing.T, runner *outbox) []closeRow {
	t.Helper()
	rows, err := runner.pool.Query(t.Context(), `select id, payload, attempts, lease_token <> '' or lease_until is not null, created_at, next_at
		from outbox where issue = $1 and kind = $2 order by id`, closeRequestIssue, record.OutboxKindDispatchStatus)
	if err != nil {
		t.Fatalf("read the close rows of %s: %v", closeRequestIssue, err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[closeRow])
	if err != nil {
		t.Fatalf("read the close rows of %s: %v", closeRequestIssue, err)
	}
	return waiting
}

type reasonRow struct {
	id            int64
	kind, body    string
	attempts      int
	lastError     string
	leased        bool
	created, next time.Duration
}

func outboxRowsAt(t *testing.T, runner *outbox, start time.Time) []reasonRow {
	t.Helper()
	rows, err := runner.pool.Query(t.Context(), `select id, kind, coalesce(payload->>'body', ''), attempts, last_error,
		lease_token <> '' or lease_until is not null, created_at, next_at from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reasonRow, error) {
		var r reasonRow
		var created, next time.Time
		err := row.Scan(&r.id, &r.kind, &r.body, &r.attempts, &r.lastError, &r.leased, &created, &next)
		r.created, r.next = created.Sub(start), next.Sub(start)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return found
}

func TestALostLeasePostsTheCloseReasonOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                       string
		meanwhile                  func(t *testing.T, l lapsedClose) (settleSecond func())
		closeRows, reasons, posted int
		newer                      int
	}{
		{
			name: "the first run ends before the reason is posted",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				runOutboxAt(t, l.second, l.at)
				return nil
			},
			reasons: 1,
		},
		{
			name: "the first run ends after the reason is posted and its row is gone",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				runOutboxAt(t, l.second, l.at)
				runOutboxAt(t, l.second, l.at.Add(time.Second))
				return nil
			},
			posted: 1,
		},
		{
			name: "the first run ends while the second run holds the close row and never settles it",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.claim(t)
				return nil
			},
			closeRows: 1,
		},
		{
			name: "the last check passes while the second run holds the close row, and the first run ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.claim(t)
				tag, err := l.second.pool.Exec(t.Context(), `update outbox set lease_until = now() + interval '5 minutes' where id = $1`, l.row)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("keep the second run's lease live: %d rows, %v; want one", tag.RowsAffected(), err)
				}
				l.lastCheckPasses(t)
				return nil
			},
			closeRows: 2,
		},
		{
			name: "the second run finds the close of the row it held: the issue has a new generation",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				tag, err := l.second.pool.Exec(t.Context(), `update issues set generation = generation + 1 where key = $1`, closeRequestIssue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("take %s back in a new generation: %d rows, %v; want one", closeRequestIssue, tag.RowsAffected(), err)
				}
				return l.runHeld(t, &finishedWith{})
			},
			closeRows: 1,
		},
		{
			name: "the second run finishes the close row it held: the newest close of the issue is another one",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closedByAnother()
				return l.runHeld(t, nil)
			},
			closeRows: 1,
		},
		{
			name: "the second run retries the close row it held: the issue is open again after another close, and Dispatch is out",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				return l.runReopened(t, &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "try later"})
			},
			closeRows: 1,
		},
		{
			name: "the second run drops the close row it held: the issue is open again after another close, and Dispatch refuses the next one",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				return l.runReopened(t, &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING", Message: "Check c-tests has not passed at 3f2a."})
			},
			closeRows: 1,
		},
		{
			name: "the close row is dropped while the first run works, and the first run ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.drop(t)
				return nil
			},
			closeRows: 1,
		},
		{
			name: "the close row is dropped while the first run works, and the dropped row's look ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.drop(t)
				runOutboxAt(t, l.second, l.at)
				return nil
			},
			reasons: 1,
		},
		{
			name: "close_root is called again while the first run works, and the first run ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closeAgain(t)
				return nil
			},
			closeRows: 2, newer: 1,
		},
		{
			name: "close_root is called again while the first run works, and both rows end before it",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closeAgain(t)
				runOutboxAt(t, l.second, l.at)
				runOutboxAt(t, l.second, l.at.Add(time.Second))
				return nil
			},
			posted: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closes := &dispatchCloses{}
			first := closeOutbox(t, closes)
			start := first.now().Add(-time.Hour).Truncate(time.Microsecond)
			var row int64
			if err := first.pool.QueryRow(t.Context(), `update outbox set created_at = $3, next_at = $3, attempts = 2, last_error = 'Dispatch gave no answer'
				where issue = $1 and kind = $2 returning id`, closeRequestIssue, record.OutboxKindDispatchStatus, start).Scan(&row); err != nil {
				t.Fatalf("date the close row an hour back, after two failed attempts: %v", err)
			}
			board := &reasonBoard{outboxDispatch: closes.board}
			first.dispatch, first.clock = board, &heldClock{at: start}
			second := &outbox{pool: first.pool, records: first.records, dispatchProject: first.dispatchProject, dispatch: board,
				requestClose: first.requestClose, closeState: first.closeState, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: first.coreNow}
			board.now = func() time.Time { return second.now() }
			lapsed, firstEnds := outboxLease+time.Second, time.Minute
			var settleSecond func()
			closes.answered = func() {
				settleSecond = tc.meanwhile(t, lapsedClose{closes: closes, second: second, row: row, at: start.Add(lapsed)})
				if left, reasons := closeRowsLeft(t, first), queuedReasons(t, first); left != tc.closeRows || len(reasons) != tc.reasons || len(board.posts) != tc.posted {
					t.Fatalf("before the first run ends: close rows %d, queued reasons %q, comments %+v; want %d, %d and %d",
						left, reasons, board.posts, tc.closeRows, tc.reasons, tc.posted)
				}
				first.now = func() time.Time { return start.Add(firstEnds) }
			}

			runOutboxAt(t, first, start)
			want := reasonRow{id: row, kind: string(record.OutboxKindDispatchMessage), body: closeReason, next: firstEnds}
			if tc.reasons == 1 {
				want.next = lapsed
			}
			if got := outboxRowsAt(t, first, start); len(got) != 1+tc.newer || got[0] != want {
				t.Errorf("outbox after the first run ended = %+v, want the reason %+v and %d newer rows", got, want, tc.newer)
			}
			if settleSecond != nil {
				settleSecond()
				if got := outboxRowsAt(t, first, start); len(got) != 1 || got[0] != want {
					t.Fatalf("outbox after the second run ended too = %+v, want only the reason, unchanged %+v", got, want)
				}
			}
			for _, after := range []time.Duration{2 * time.Minute, 3 * time.Minute, 4 * time.Minute} {
				runOutboxAt(t, second, start.Add(after))
			}

			if len(closes.sent) != 1 {
				t.Fatalf("Dispatch was asked to close the issue %d times, want once: %+v", len(closes.sent), closes.sent)
			}
			key, body := fmt.Sprintf("legion-LEGION-outbox-%d", row), fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", closeReason, row)
			if len(board.posts) != 1 || board.posts[0].key != key || board.posts[0].body != body {
				t.Fatalf("comments = %+v, want one with the key %q and the body %q", board.posts, key, body)
			}
			if left := outboxRows(t, first.pool); left != 0 {
				t.Fatalf("outbox rows left = %d, want none", left)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		closed   bool
		followed func(t *testing.T, l lapsedClose)
		looks    []bool
		attempts int
		sent     int
		final    string
		comment  string
		newer    bool
	}{
		{
			name:     "the request closed the issue and its answer was lost, and close_root is called again",
			closed:   true,
			followed: func(t *testing.T, l lapsedClose) { l.closeAgain(t) },
			looks:    []bool{true, false}, sent: 1, final: record.DoneStatus, comment: closeReason,
		},
		{
			name:   "the request closed the issue and its answer was lost, and close_root is called again with the issue shown done",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.shownDone(t)
				l.closeAgain(t)
			},
			looks: []bool{true}, sent: 1, final: record.DoneStatus, comment: closeReason,
		},
		{
			name:     "the request closed the issue and its answer was lost, and a listing shows the issue done",
			closed:   true,
			followed: func(t *testing.T, l lapsedClose) { l.listedDone(t) },
			looks:    []bool{true}, sent: 1, final: record.DoneStatus, comment: closeReason,
		},
		{
			name:   "the request closed the issue and its answer was lost, and a later close_root does not start the look's retries again",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.closeAgain(t)
				if tag, err := l.second.pool.Exec(t.Context(), "update outbox set attempts = 2 where id = $1", l.row); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("count two failed looks: %d rows, %v; want one", tag.RowsAffected(), err)
				}
				l.closeAgain(t)
			},
			looks: []bool{true, true, false}, attempts: 2, sent: 1, final: record.DoneStatus, comment: closeReason,
		},
		{
			name:   "the request closed the issue and its answer was lost, and Dispatch refuses the read of the look for good",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.listedDone(t)
				l.closes.board.getErr = &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "no such issue"}
			},
			looks: []bool{true}, sent: 1, final: record.DoneStatus,
		},
		{
			name:     "the request closed nothing, and close_root is called again",
			followed: func(t *testing.T, l lapsedClose) { l.closeAgain(t) },
			looks:    []bool{true, false}, sent: 1, final: record.DoneStatus, comment: closeAgainReason, newer: true,
		},
		{
			name: "a person closed the issue, a listing shows it, and the person moved it to backlog before the look",
			followed: func(t *testing.T, l lapsedClose) {
				l.closes.board.issue.Status = record.DoneStatus
				l.listedDone(t)
				l.closes.board.issue.Status = "backlog"
			},
			looks: []bool{true}, final: "backlog",
		},
		{
			name:   "the request closed the issue and its answer was lost, a listing shows it, and a person moved it to in_progress before the look",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.listedDone(t)
				l.movedTo(t, "in_progress", true)
			},
			looks: []bool{true}, sent: 1, final: "in_progress", comment: closeReason,
		},
		{
			name:   "the request closed the issue and its answer was lost, close_root is called again on the closed issue, and a person moved it to todo before the look",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.ownCloseRead(t)
				l.closeAgain(t)
				l.movedTo(t, "todo", true)
			},
			looks: []bool{true}, sent: 1, final: "todo", comment: closeReason,
		},
		{
			name:   "the request closed the issue and its answer was lost, close_root is called again on the closed issue, and a person moved it to backlog before the look",
			closed: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.ownCloseRead(t)
				l.closeAgain(t)
				l.movedTo(t, "backlog", true)
			},
			looks: []bool{true}, sent: 1, final: "backlog", comment: closeReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closes := &dispatchCloses{}
			runner := closeOutbox(t, closes)
			var logs bytes.Buffer
			runner.log = bufferedLogger(&logs)
			ask, first := runner.requestClose, true
			runner.requestClose = func(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
				if !first {
					return ask(ctx, issue, request)
				}
				first = false
				if tc.closed {
					if _, err := ask(ctx, issue, request); err != nil {
						return dispatch.CloseRecord{}, err
					}
				}
				return dispatch.CloseRecord{}, errors.New("read the answer of the close of " + issue + ": unexpected EOF")
			}
			start := runner.now()
			board := &reasonBoard{outboxDispatch: closes.board, now: func() time.Time { return runner.now() }}
			runner.dispatch = board
			runOutboxAt(t, runner, start)
			before := waitingCloseRows(t, runner)
			if len(before) != 1 || before[0].Payload.OnlyLooks() || before[0].Attempts != 1 || (closes.board.issue.Status == record.DoneStatus) != tc.closed {
				t.Fatalf("after the lost answer the close rows are %+v and Dispatch shows %s, want one request to retry and the issue closed %t", before, closes.board.issue.Status, tc.closed)
			}
			row := before[0].ID
			tc.followed(t, lapsedClose{closes: closes, second: runner, row: row, at: start.Add(time.Second)})

			after := waitingCloseRows(t, runner)
			var looks []bool
			for _, waiting := range after {
				looks = append(looks, waiting.Payload.OnlyLooks())
			}
			if !slices.Equal(looks, tc.looks) {
				t.Fatalf("the close rows after the drop only look %v, want %v: %+v", looks, tc.looks, after)
			}
			want := closeRow{ID: row, Payload: record.CloseLook(closeReason, 1), Attempts: tc.attempts, Created: before[0].Created, Next: before[0].Created}
			if after[0] != want {
				t.Fatalf("the dropped request stays as %+v, want %+v: due at once, and its close and its post are found under its id", after[0], want)
			}
			posted := after[0].ID
			if tc.newer {
				posted = after[len(after)-1].ID
			}
			for _, later := range []time.Duration{2 * time.Minute, 3 * time.Minute, time.Hour} {
				runOutboxAt(t, runner, start.Add(later))
			}

			if len(closes.sent) != tc.sent || closes.board.issue.Status != tc.final {
				t.Fatalf("Dispatch took %d close requests and shows %s, want %d and %s: %+v", len(closes.sent), closes.board.issue.Status, tc.sent, tc.final, closes.sent)
			}
			var got, comments []string
			for _, post := range board.posts {
				got = append(got, post.key+": "+post.body)
			}
			if tc.comment != "" {
				comments = []string{fmt.Sprintf("legion-LEGION-outbox-%d: %s\n\n<!-- legion-outbox:%d -->", posted, tc.comment, posted)}
			}
			if !slices.Equal(got, comments) {
				t.Fatalf("comments = %q, want %q", got, comments)
			}
			if left := queuedReasonRows(t, t.Context(), runner.pool, closeRequestIssue); len(left) != 0 {
				t.Fatalf("status or comment rows left: %+v, want none", left)
			}
			if told := noticeKinds(t, runner)["close-refused"]; told != 0 {
				t.Fatalf("close-refused notices = %d, want none: a look asks for no close", told)
			}
			if lost := strings.Contains(logs.String(), closeReason); lost != (closes.board.getErr != nil) {
				t.Fatalf("the log names the reason %t, want it named only where Dispatch refused the read:\n%s", lost, logs.String())
			}
		})
	}
}

func (l lapsedClose) lastCheckPasses(t *testing.T) {
	t.Helper()
	engine := workflow.New(l.second.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: func() time.Time { return l.at }},
		quietLogger(), workflowtest.Core)
	if err := store.Transact(t.Context(), l.second.pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CloseDelivered(ctx, tx, closeRequestIssue, "in_progress")
	}); err != nil {
		t.Fatalf("ask for the close once the last check passed: %v", err)
	}
}

func (l lapsedClose) ownCloseRead(t *testing.T) {
	t.Helper()
	seq := readIssue(t, l.second.pool, closeRequestIssue).LastDispatchSeq + 1
	l.apply(t, "dispatch", intake.DispatchIssue{Key: closeRequestIssue, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.closed",
		Status: record.DoneStatus, Title: closeRequestIssue, DaemonActor: true, StatusChanged: true, StatusMoveSeq: seq})
	if got := readIssue(t, l.second.pool, closeRequestIssue); got.Status != record.DoneStatus {
		t.Fatalf("after the daemon read its own close the record stands at %s, want done", got.Status)
	}
	l.shownDone(t)
}

func (l lapsedClose) shownDone(t *testing.T) {
	t.Helper()
	tag, err := l.second.pool.Exec(t.Context(), `update issues set dispatch_status = 'done' where key = $1`, closeRequestIssue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record %s as done in Dispatch: %d rows, %v; want one", closeRequestIssue, tag.RowsAffected(), err)
	}
}

func (l lapsedClose) movedTo(t *testing.T, status string, read bool) {
	t.Helper()
	l.closes.board.issue.Status, l.closes.board.issue.LastSeq = status, l.closes.board.issue.LastSeq+1
	if !read {
		return
	}
	before := readIssue(t, l.second.pool, closeRequestIssue).LastDispatchSeq
	l.apply(t, "dispatch", intake.DispatchIssue{Key: closeRequestIssue, ResolvedRepo: "acme/widgets", Seq: before + 1, Type: "issue.updated",
		Status: status, Title: closeRequestIssue, PersonActor: "operator", StatusChanged: true, StatusMoveSeq: before + 1,
		TaskRootHistory: &intake.TaskRootHistoryRead{After: before, Through: before + 1}})
}

func TestACloseRefusedWhileTheLastCheckPassesIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		refusals  int
		lose      bool
		other     bool
		moves     bool
		takenBack bool
		closeRead bool
		overtaken bool
		left      int
		reopened  string
		read      bool
		sent      int
		final     string
		postedBy  int
		told      int
	}{
		{name: "the refusal leaves the revision as it was", refusals: 1, left: 1, sent: 2, final: record.DoneStatus, postedBy: 2},
		{name: "the check's pass moves the revision", refusals: 1, moves: true, left: 1, sent: 2, final: record.DoneStatus, postedBy: 2},
		{name: "a run that lost its lease at the issue's lock ends before the refusal is recorded", refusals: 1, overtaken: true, left: 2, sent: 2, final: record.DoneStatus, postedBy: 2},
		{name: "Dispatch refuses the second request too", refusals: 2, left: 1, sent: 2, final: "in_progress", told: 1},
		{name: "the first request closes the issue", sent: 1, final: record.DoneStatus, postedBy: 1},
		{name: "the first request closes the issue and its answer is lost", lose: true, left: 2, sent: 1, final: record.DoneStatus, postedBy: 1},
		{name: "another close closed the issue", other: true, sent: 1, final: record.DoneStatus},
		{name: "a person takes the issue back while both are queued", refusals: 1, takenBack: true, left: 2, sent: 1, final: "backlog"},
		{name: "a person moves the closed issue to in_progress", reopened: "in_progress", read: true, sent: 1, final: "in_progress", postedBy: 1},
		{name: "a person moves the closed issue to todo", reopened: "todo", read: true, sent: 1, final: "todo", postedBy: 1},
		{name: "a person moves the closed issue to in_progress, unread", reopened: "in_progress", sent: 1, final: "in_progress", postedBy: 1},
		{name: "a person moves the closed issue to todo, unread", reopened: "todo", sent: 1, final: "todo", postedBy: 1},
		{name: "a person moves the issue another close closed to in_progress", other: true, reopened: "in_progress", read: true, sent: 1, final: "in_progress"},
		{name: "the answer is lost, and a person moves the closed issue to in_progress", lose: true, closeRead: true, left: 2, reopened: "in_progress", read: true, sent: 1, final: "in_progress", postedBy: 1},
		{name: "the answer is lost, and a person moves the closed issue to todo", lose: true, closeRead: true, left: 2, reopened: "todo", read: true, sent: 1, final: "todo", postedBy: 1},
		{name: "the answer is lost, and a person moves the closed issue to in_progress, unread", lose: true, left: 2, reopened: "in_progress", sent: 1, final: "in_progress", postedBy: 1},
		{name: "the answer is lost, and a person moves the closed issue to todo, unread", lose: true, left: 2, reopened: "todo", sent: 1, final: "todo", postedBy: 1},
		{name: "the answer is lost, and a person moves the closed issue to backlog", lose: true, closeRead: true, left: 2, reopened: "backlog", read: true, sent: 1, final: "backlog", postedBy: 1},
		{name: "the answer is lost, and a person moves the closed issue to backlog, unread", lose: true, left: 2, reopened: "backlog", sent: 1, final: "backlog", postedBy: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closes := &dispatchCloses{refusals: tc.refusals, lose: tc.lose, other: tc.other}
			runner := closeOutbox(t, closes)
			architectRuns(t, runner, closeRequestIssue)
			start := runner.now()
			board := &reasonBoard{outboxDispatch: closes.board, now: func() time.Time { return runner.now() }}
			runner.dispatch = board
			first := waitingCloseRows(t, runner)[0].ID
			l := lapsedClose{closes: closes, second: runner, row: first, at: start}
			var rows []closeRow
			closes.answered = func() {
				closes.answered = nil
				if tc.moves {
					closes.board.issue.LastSeq++
				}
				l.lastCheckPasses(t)
				l.lastCheckPasses(t)
				rows = waitingCloseRows(t, runner)
				if tc.takenBack {
					l.movedTo(t, "backlog", true)
				}
			}
			recordRefusal := func() {}
			if tc.overtaken {
				runner.beforeStatusWrite = func(record.OutboxRow) {
					runner.beforeStatusWrite = nil
					l.at = start.Add(outboxLease + time.Second)
					held := l.claim(t)
					refused := runner.execute(t.Context(), held)
					recordRefusal = func() { runner.settle(t.Context(), held, refused) }
				}
			}
			runOutboxAt(t, runner, start)
			if left := waitingCloseRows(t, runner); len(left) != tc.left {
				t.Errorf("after the first run the close rows are %+v, want %d", left, tc.left)
			}
			recordRefusal()
			if tc.closeRead {
				l.ownCloseRead(t)
			}
			if tc.reopened != "" {
				l.movedTo(t, tc.reopened, tc.read)
			}
			for _, after := range []time.Duration{time.Second, 2 * time.Minute, 3 * time.Minute, time.Hour} {
				runOutboxAt(t, runner, start.Add(after))
			}

			if len(closes.sent) != tc.sent || closes.board.issue.Status != tc.final {
				t.Fatalf("Dispatch took %d close requests and shows %s, want %d and %s: %+v", len(closes.sent), closes.board.issue.Status, tc.sent, tc.final, closes.sent)
			}
			if tc.sent == 2 && closes.sent[0].RequestID == closes.sent[1].RequestID {
				t.Fatalf("both close requests carry the id %s, so Dispatch answers the second with the first refusal", closes.sent[0].RequestID)
			}
			if len(rows) != 2 || rows[0].ID != first || !rows[0].Leased || rows[1].Leased || rows[1].Payload != rows[0].Payload {
				t.Fatalf("once the check passed twice under the first run the close rows are %+v, want the held row %d and one like it beside it", rows, first)
			}
			var want []reasonPost
			if tc.postedBy > 0 {
				posted := rows[tc.postedBy-1].ID
				want = []reasonPost{{key: fmt.Sprintf("legion-LEGION-outbox-%d", posted), body: fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", closeReason, posted)}}
			}
			got := slices.Clone(board.posts)
			for i := range got {
				got[i].at = time.Time{}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("comments = %+v, want %+v", got, want)
			}
			if told := noticeKinds(t, runner)["close-refused"]; told != tc.told {
				t.Fatalf("close-refused notices = %d, want %d", told, tc.told)
			}
			if left := queuedReasonRows(t, t.Context(), runner.pool, closeRequestIssue); len(left) != 0 {
				t.Fatalf("status or comment rows left: %+v, want none", left)
			}
		})
	}
}

func TestTheReasonOfACloseWakesItsLane(t *testing.T) {
	t.Parallel()
	runner := closeOutbox(t, &dispatchCloses{})
	var wakes []string
	runner.records = projectRecords{Store: record.NewStore(), project: "LEGION", log: quietLogger(), wake: func(issue string, kind record.OutboxKind) {
		wakes = append(wakes, issue+":"+string(kind))
	}}

	runOutboxAt(t, runner, runner.now())

	if want := []string{"LEGION-208:dispatch_message"}; !slices.Equal(wakes, want) {
		t.Fatalf("lanes woken after the close = %v, want %v: the reason waits for the outbox's next sweep without a wake", wakes, want)
	}
}
