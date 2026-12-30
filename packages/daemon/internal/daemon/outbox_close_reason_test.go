package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	closeReason      = "Closed at its architect's request: the human decided no change is needed"
	closeAgainReason = "Closed at its architect's request: the fix is on main"
)

type dispatchCloses struct {
	board    *outboxDispatch
	sent     []dispatch.CloseRequest
	records  []dispatch.CloseRecord
	lose     bool
	other    bool
	answered func()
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
	if c.answered != nil {
		c.answered()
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
	if !errors.Is(err, want) {
		t.Fatalf("the second run of the close row %d answered %v, want %v", l.row, err, want)
	}
	return func() { l.second.settle(t.Context(), held, err) }
}

func (l lapsedClose) runReopened(t *testing.T, answer *dispatch.Error) (settle func()) {
	t.Helper()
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
	if result, err := intake.ApplyFact(t.Context(), l.second.pool, source, "after the first request", fact, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply %+v: %+v, %v", fact, result.Refusal, err)
	}
}

func (l lapsedClose) closeAgain(t *testing.T) {
	t.Helper()
	l.apply(t, "api", intake.CloseRoot{Issue: closeRequestIssue, Reason: "the fix is on main"})
}

func (l lapsedClose) shownDone(t *testing.T, person string) {
	t.Helper()
	source := "dispatch"
	if person == "" {
		source = taskStatusReadSource
	}
	before := readIssue(t, l.second.pool, closeRequestIssue)
	l.apply(t, source, intake.DispatchIssue{Key: closeRequestIssue, ResolvedRepo: "acme/widgets", Seq: before.LastDispatchSeq + 1, Type: "issue.closed",
		Status: record.DoneStatus, Title: closeRequestIssue, HandedOver: before.HandedOver, PersonActor: person, Listed: person == "", StatusChanged: person != ""})
	if got := readIssue(t, l.second.pool, closeRequestIssue); before.Status == record.DoneStatus || got.Status != record.DoneStatus {
		t.Fatalf("the close that names person %q took the record from %s to %s, want it to end at done", person, before.Status, got.Status)
	}
}

func waitingCloseRow(t *testing.T, runner *outbox) (id int64, created time.Time) {
	t.Helper()
	if err := runner.pool.QueryRow(t.Context(), `select id, created_at from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		closeRequestIssue, record.OutboxKindDispatchStatus, record.CloseStatusRow).Scan(&id, &created); err != nil {
		t.Fatalf("read the waiting close request of %s: %v", closeRequestIssue, err)
	}
	return id, created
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
		queued, comment            string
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
			name: "the second run finishes the close row it held: the issue has a new generation",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				tag, err := l.second.pool.Exec(t.Context(), `update issues set generation = generation + 1 where key = $1`, closeRequestIssue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("take %s back in a new generation: %d rows, %v; want one", closeRequestIssue, tag.RowsAffected(), err)
				}
				return l.runHeld(t, nil)
			},
			closeRows: 1,
		},
		{
			name: "the second run finishes the close row it held: the newest close of the issue is another one",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				reopened := l.closes.board.issue.LastSeq + 1
				l.closes.board.issue.LastSeq = reopened + 1
				l.closes.records = append(l.closes.records, dispatch.CloseRecord{Issue: closeRequestIssue, RequestID: "another close",
					ExpectedRevision: reopened, Outcome: closedOutcome, Revision: reopened + 1})
				return l.runHeld(t, nil)
			},
			closeRows: 1,
		},
		{
			name: "the second run retries the close row it held: the issue is open again and Dispatch is out",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				return l.runReopened(t, &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "try later"})
			},
			closeRows: 1,
		},
		{
			name: "the second run drops the close row it held: the issue is open again and Dispatch refuses the next close",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				return l.runReopened(t, &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING", Message: "Check c-tests has not passed at 3f2a."})
			},
			closeRows: 1,
		},
		{
			name: "the close row is dropped while the first run works",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				if err := store.Transact(t.Context(), l.second.pool, func(ctx context.Context, tx pgx.Tx) error {
					return l.second.records.DropStatusWrites(ctx, tx, closeRequestIssue)
				}); err != nil {
					t.Fatalf("drop the close row: %v", err)
				}
				return nil
			},
		},
		{
			name: "close_root is called again while the first run works, and the first run ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closeAgain(t)
				return nil
			},
			closeRows: 1,
		},
		{
			name: "close_root is called again while the first run works, and the newer request ends first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closeAgain(t)
				runOutboxAt(t, l.second, l.at)
				return nil
			},
			reasons: 1, queued: closeAgainReason, comment: closeAgainReason,
		},
		{
			name: "close_root is called again while the first run works, and the newer reason is posted first",
			meanwhile: func(t *testing.T, l lapsedClose) func() {
				l.closeAgain(t)
				runOutboxAt(t, l.second, l.at)
				runOutboxAt(t, l.second, l.at.Add(time.Second))
				return nil
			},
			posted: 1, comment: closeAgainReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queued, comment := cmp.Or(tc.queued, closeReason), cmp.Or(tc.comment, closeReason)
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
			want := []reasonRow{{id: row, kind: string(record.OutboxKindDispatchMessage), body: queued, next: firstEnds}}
			if tc.reasons == 1 {
				want[0].next = lapsed
			}
			if got := outboxRowsAt(t, first, start); !slices.Equal(got, want) {
				t.Errorf("outbox after the first run ended = %+v, want only the reason %+v", got, want)
			}
			if settleSecond != nil {
				settleSecond()
				if got := outboxRowsAt(t, first, start); !slices.Equal(got, want) {
					t.Fatalf("outbox after the second run ended too = %+v, want only the reason, unchanged %+v", got, want)
				}
			}
			for _, after := range []time.Duration{2 * time.Minute, 3 * time.Minute, 4 * time.Minute} {
				runOutboxAt(t, second, start.Add(after))
			}

			if len(closes.sent) != 1 {
				t.Fatalf("Dispatch was asked to close the issue %d times, want once: %+v", len(closes.sent), closes.sent)
			}
			key, body := fmt.Sprintf("legion-LEGION-outbox-%d", row), fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", comment, row)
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
		other    bool
		dropped  bool
		followed func(t *testing.T, l lapsedClose)
		comment  string
	}{
		{
			name:     "the answer of the close is lost, and close_root is called again",
			followed: func(t *testing.T, l lapsedClose) { l.closeAgain(t) },
			comment:  closeAgainReason,
		},
		{
			name: "the answer of the close is lost, and close_root is called again with the issue shown done",
			followed: func(t *testing.T, l lapsedClose) {
				tag, err := l.second.pool.Exec(t.Context(), `update issues set dispatch_status = 'done' where key = $1`, closeRequestIssue)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("record %s as done in Dispatch: %d rows, %v; want one", closeRequestIssue, tag.RowsAffected(), err)
				}
				l.closeAgain(t)
			},
			comment: closeReason,
		},
		{
			name:     "the answer of the close is lost, and a listing that names no actor shows the issue done",
			followed: func(t *testing.T, l lapsedClose) { l.shownDone(t, "") },
			comment:  closeReason,
		},
		{
			name:     "another session closed the issue, and a listing that names no actor shows it done",
			other:    true,
			followed: func(t *testing.T, l lapsedClose) { l.shownDone(t, "") },
		},
		{
			name:  "a person closed the issue, and the event that names the person drops the request",
			other: true, dropped: true,
			followed: func(t *testing.T, l lapsedClose) {
				l.shownDone(t, "operator")
				if left := closeRowsLeft(t, l.second); left != 0 {
					t.Fatalf("close rows after a named person's close = %d, want none", left)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closes := &dispatchCloses{}
			runner := closeOutbox(t, closes)
			ask := runner.requestClose
			runner.requestClose = func(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
				if tc.other {
					request.RequestID = "another close"
				}
				if _, err := ask(ctx, issue, request); err != nil {
					return dispatch.CloseRecord{}, err
				}
				return dispatch.CloseRecord{}, errors.New("read the answer of the close of " + issue + ": unexpected EOF")
			}
			start := runner.now()
			board := &reasonBoard{outboxDispatch: closes.board, now: func() time.Time { return runner.now() }}
			runner.dispatch = board
			runOutboxAt(t, runner, start)
			row, created := waitingCloseRow(t, runner)
			if len(closes.records) != 1 || closes.records[0].Outcome != closedOutcome {
				t.Fatalf("after the lost answer Dispatch's records are %+v, want the issue closed", closes.records)
			}
			tc.followed(t, lapsedClose{second: runner, at: start.Add(time.Second)})
			if !tc.dropped {
				if again, at := waitingCloseRow(t, runner); again != row || !at.Equal(created) {
					t.Fatalf("the waiting request is row %d created at %s, want row %d created at %s: its close or its post is not found again", again, at, row, created)
				}
			}
			for _, after := range []time.Duration{2 * time.Minute, 3 * time.Minute, time.Hour} {
				runOutboxAt(t, runner, start.Add(after))
			}

			if len(closes.sent) != 1 {
				t.Fatalf("Dispatch was asked to close the issue %d times, want once: %+v", len(closes.sent), closes.sent)
			}
			var got, want []string
			for _, post := range board.posts {
				got = append(got, post.key+": "+post.body)
			}
			if tc.comment != "" {
				want = []string{fmt.Sprintf("legion-LEGION-outbox-%d: %s\n\n<!-- legion-outbox:%d -->", row, tc.comment, row)}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("comments = %q, want %q", got, want)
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
