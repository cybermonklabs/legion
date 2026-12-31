package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const closeRequestIssue = "LEGION-208"

type closeAnswer struct {
	answer dispatch.CloseRecord
	err    error
	moves  int64
}

type closeRequests struct {
	board   *outboxDispatch
	answers []closeAnswer
	sent    []dispatch.CloseRequest
}

func (c *closeRequests) request(_ context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	c.sent = append(c.sent, request)
	if issue != closeRequestIssue || len(c.answers) == 0 {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusInternalServerError, Code: "UNEXPECTED", Message: "no answer scripted"}
	}
	next := c.answers[0]
	c.answers = c.answers[1:]
	c.board.issue.LastSeq += next.moves
	return next.answer, next.err
}

func neverAskedToClose(_ context.Context, issue string) (dispatch.CloseState, error) {
	return dispatch.CloseState{Issue: issue, State: "open"}, nil
}

func queuedCloseRequest(t *testing.T, reason string, answers ...closeAnswer) (*outbox, *outboxDispatch, *closeRequests) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	putOutboxIssue(t, pool, records, record.Issue{Key: closeRequestIssue, Project: "LEGION", Tree: closeRequestIssue,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Title: closeRequestIssue, Phase: phase.Done, Generation: 1, Status: "retro", DispatchStatus: "in_progress"})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, closeRequestIssue, record.CloseRequest("in_progress", reason, 1), now))
	board := &outboxDispatch{issue: dispatch.Issue{Key: closeRequestIssue, Status: "in_progress", LastSeq: 4}}
	closes := &closeRequests{board: board, answers: answers}
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: board, requestClose: closes.request, closeState: neverAskedToClose,
		log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	return runner, board, closes
}

func TestEachCloseAnswerLogsTheLineTheRigReadsForACommittedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, outcome, says string
	}{
		{name: "the close this request made", outcome: closedOutcome, says: "Dispatch closed the issue at this request"},
		{name: "a close another request made", outcome: "already_closed", says: "another close had closed the issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, _, _ := queuedCloseRequest(t, "Closed at its architect's request: moot",
				closeAnswer{answer: dispatch.CloseRecord{Outcome: tc.outcome, Revision: 5}})
			logs := &syncBuffer{}
			runner.log = slog.New(slog.NewJSONHandler(logs, nil))
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the close request: %v", err)
			}
			answered := loggedMessages(t, logs.String(), closeAnsweredLine)
			if len(answered) != 1 {
				t.Fatalf("the lines of %q the rig reads = %v, want the one %s's answer logs", closeAnsweredLine, answered, closeRequestIssue)
			}
			said, _ := answered[0]["msg"].(string)
			if answered[0]["issue"] != closeRequestIssue || !strings.Contains(said, tc.says) {
				t.Fatalf("the line the rig reads = %v, want it on %s and saying %q", answered[0], closeRequestIssue, tc.says)
			}
		})
	}
}

func TestACloseRowAsksDispatchsVerifiedCloseAndWritesNoStatus(t *testing.T) {
	t.Parallel()
	const reason = "Closed at its architect's request: moot"
	runner, board, closes := queuedCloseRequest(t, reason,
		closeAnswer{answer: dispatch.CloseRecord{Outcome: "closed", Revision: 5}})
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close request: %v", err)
	}
	if len(board.statuses) != 0 {
		t.Fatalf("Dispatch status writes = %q, want none: Dispatch alone commits done", board.statuses)
	}
	if len(closes.sent) != 1 || closes.sent[0].ExpectedRevision != 4 || closes.sent[0].RequestID == "" {
		t.Fatalf("close requests = %+v, want one at the revision read (4) with a request ID", closes.sent)
	}
	if len(board.messages) != 0 {
		t.Fatalf("comments = %q after the close, want none yet: the reason goes out on its own row", board.messages)
	}
	var body string
	if err := runner.pool.QueryRow(t.Context(), `select payload->>'body' from outbox where issue = $1 and kind = $2`,
		closeRequestIssue, string(record.OutboxKindDispatchMessage)).Scan(&body); err != nil || body != reason {
		t.Fatalf("the queued message of %s = %q, %v; want the reason %q", closeRequestIssue, body, err, reason)
	}
	if got := outboxRows(t, runner.pool); got != 1 {
		t.Fatalf("outbox holds %d rows after Dispatch closed the issue, want the reason's message row alone", got)
	}
	later := runner.now().Add(time.Second)
	runner.now, runner.coreNow = func() time.Time { return later }, func() time.Time { return later }
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the reason's message: %v", err)
	}
	if len(board.messages) != 1 || !strings.HasPrefix(board.messages[0], reason+"\n") {
		t.Fatalf("comments = %q, want the reason posted once Dispatch closed the issue", board.messages)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("outbox holds %d rows after the reason was posted, want none", got)
	}
}

func TestACloseRequestAtAStaleRevisionIsAskedAgainAtTheNewRevisionUnderANewRequestID(t *testing.T) {
	t.Parallel()
	runner, _, closes := queuedCloseRequest(t, "",
		closeAnswer{err: &dispatch.Error{Status: http.StatusConflict, Code: dispatch.CloseRevisionStale, Message: "the issue is at revision 6"}, moves: 2},
		closeAnswer{answer: dispatch.CloseRecord{Outcome: "closed", Revision: 7}})
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close request: %v", err)
	}
	if len(closes.sent) != 2 || closes.sent[0].RequestID == closes.sent[1].RequestID ||
		closes.sent[0].ExpectedRevision != 4 || closes.sent[1].ExpectedRevision != 6 {
		t.Fatalf("close requests = %+v, want a new request ID at the revision read after the stale refusal", closes.sent)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("outbox holds %d rows, want none", got)
	}
}

func TestADispatchRefusedCloseTellsTheArchitectAndIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	const reason = "Check c-tests has not passed at 3f2a."
	runner, board, closes := queuedCloseRequest(t, "Closed at its architect's request: moot",
		closeAnswer{err: &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING", Message: reason}})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, closeRequestIssue, supervise.StateWorking, "ses_architect")
	runner.supervisor = sup
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close request: %v", err)
	}
	if len(closes.sent) != 1 || len(board.statuses) != 0 || len(board.messages) != 0 {
		t.Fatalf("close requests %d, status writes %q, comments %q; want one request, no write and no reason posted", len(closes.sent), board.statuses, board.messages)
	}
	if got := outboxRows(t, runner.pool); got != 1 {
		t.Fatalf("outbox holds %d rows, want only the architect's notice", got)
	}
	var kind, role, told string
	if err := runner.pool.QueryRow(t.Context(), `select payload->>'kind', payload->>'role', payload->>'reason'
		from outbox where issue = $1 and kind = $2`, closeRequestIssue, record.OutboxKindNotice).Scan(&kind, &role, &told); err != nil {
		t.Fatalf("read the architect's notice after the refused close: %v", err)
	}
	if kind != "close-refused" || role != string(claim.RoleArchitect) || !strings.Contains(told, reason) || !strings.Contains(told, "CLOSE_CHECK_PENDING") {
		t.Fatalf("notice = kind %q role %q reason %q, want an architect's close-refused notice naming Dispatch's code and reason", kind, role, told)
	}
}

func TestARefusedCloseIsToldToAReaderThatStillRuns(t *testing.T) {
	t.Parallel()
	closing := record.CloseRequest("in_progress", "", 1)
	for _, tc := range []struct {
		name, closed, reader string
		write                record.StatusWrite
		retired, retiring    bool
		kind                 record.NoticeKind
		ends                 string
	}{
		{name: "a child whose architect is being retired", closed: "LEGION-2", write: closing, retiring: true,
			reader: "LEGION-1", kind: "close-refused", ends: "on LEGION-2 yourself, or ask a person with `dispatch ask`."},
		{name: "a status write of a child whose architect is being retired", closed: "LEGION-2",
			write: record.OrdinaryStatusWrite("done", "in_progress", ""), retiring: true,
			reader: "LEGION-1", kind: "message-refused", ends: "on LEGION-2 yourself, or ask a person with `dispatch ask`."},
		{name: "a child whose architect runs", closed: "LEGION-2", write: closing,
			reader: "LEGION-2", kind: "close-refused", ends: "close_root asks Dispatch again."},
		{name: "a root whose architect is retired", closed: "LEGION-1", write: closing, retired: true,
			reader: "LEGION-1", kind: "close-refused", ends: "close_root asks Dispatch again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			noticeTree(t, pool, records, tc.retired)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if tc.retired {
				architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
			} else {
				architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_root")
				architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_child")
			}
			if tc.retiring {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, tc.closed, record.SuperviseRequest{Op: "issue_close",
					Tree: "LEGION-1", Role: claim.RoleArchitect, Generation: 1, Reason: "closed as done"}, now.Add(time.Hour)))
			}
			runner, publisher := refusingCloseRunner(t, pool, records, sup, tc.closed, now)
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.closed, tc.write, now))

			refused := runner.execute(ctx, row)
			if err := runner.finishRefused(ctx, row, refused); err != nil {
				t.Fatalf("finish the refused close: %v", err)
			}
			if err := runner.finishRefused(ctx, row, refused); !errors.Is(err, record.ErrOutboxLeaseLost) {
				t.Fatalf("finish the replayed row = %v, want ErrOutboxLeaseLost", err)
			}
			if tc.retired {
				var queued []string
				rows, err := pool.Query(ctx, `select issue, kind, payload->>'kind', coalesce(payload->>'role', ''), coalesce(payload->>'reason', '') from outbox order by id`)
				if err != nil {
					t.Fatalf("read the queued rows: %v", err)
				}
				for rows.Next() {
					var issue, kind, notice, role, reason string
					if err := rows.Scan(&issue, &kind, &notice, &role, &reason); err != nil {
						t.Fatalf("read a queued row: %v", err)
					}
					queued = append(queued, issue+" "+kind+" "+notice)
					if kind == string(record.OutboxKindNotice) && (issue != tc.reader || notice != string(tc.kind) ||
						role != string(claim.RoleArchitect) || !strings.HasSuffix(reason, tc.ends)) {
						t.Errorf("queued %s %s for %s ending %q, want a %s notice for %s's architect ending %q", notice, role, issue, reason, tc.kind, tc.reader, tc.ends)
					}
				}
				rows.Close()
				if len(queued) != 1 || !strings.HasPrefix(queued[0], tc.reader+" "+string(record.OutboxKindNotice)+" ") {
					t.Fatalf("queued %q, want the one notice for %s's own architect and none for the controller", queued, tc.reader)
				}
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("publish the notice: %v", err)
			}

			_, delivered := publisher.snapshot()
			if tc.retired {
				for _, published := range delivered {
					if published.topic == controllerRoleTopic {
						t.Fatalf("published %+v on the controller's topic, want nothing for the controller", published)
					}
				}
				return
			}
			topic := architectTopic(t, tc.reader)
			if len(delivered) != 1 || delivered[0].topic != topic {
				t.Fatalf("published %+v, want one notice on %s", delivered, topic)
			}
			told := delivered[0].payload.(record.Notice)
			if told.Kind != tc.kind || !strings.Contains(told.Reason, "CLOSE_CHECK_PENDING") || !strings.HasSuffix(told.Reason, tc.ends) {
				t.Fatalf("told %+v, want a %s notice naming Dispatch's code and ending %q", told, tc.kind, tc.ends)
			}
		})
	}
}

func refusingCloseRunner(t *testing.T, pool *store.Pool, records record.Store, sup *supervisor, closed string, now time.Time) (*outbox, *holderPublisher) {
	t.Helper()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &holderPublisher{}
	publisher.holds(legionController, "ses_controller")
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING", Message: "c-tests has not passed"}
	return &outbox{project: "legion", dispatchProject: "LEGION", log: quietLogger(), pool: pool, records: records,
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: closed, Status: "in_progress", LastSeq: 4}, statusErr: refusal},
		requestClose: func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
			return dispatch.CloseRecord{}, refusal
		},
		closeState: neverAskedToClose,
		notices:    publisher, supervisor: sup, now: func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}, publisher
}

func TestARefusedCloseStartsARootWhoseSessionEndedAndNoStoppedOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		queued  bool
		toRoot  bool
		starts  int
	}{
		{name: "its session ended", toRoot: true, starts: 1},
		{name: "somebody stopped it", stopped: -1},
		{name: "a start waits that was queued before the stop", stopped: 1 << 40, queued: true, starts: 1},
		{name: "a start waits that was queued after the stop", stopped: -1, queued: true, toRoot: true, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			root := noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, root.Key, claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key,
				Role: claim.RoleArchitect, State: supervise.StateQueued, Session: "ses_root", StoppedStartRow: tc.stopped}); err != nil {
				t.Fatalf("create the root architect's claim: %v", err)
			}
			if tc.queued {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key,
					workflow.SessionWakeRow(root, pods.WakeRoleMessage, string(token)), now.Add(time.Hour)))
			}
			runner, publisher := refusingCloseRunner(t, pool, records, sup, root.Key, now)
			publisher.setAbsent(architectTopic(t, root.Key))
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, record.CloseRequest("in_progress", "", 1), now))

			if err := runner.finishRefused(ctx, row, runner.execute(ctx, row)); err != nil {
				t.Fatalf("finish the refused close: %v", err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("publish the notice: %v", err)
			}

			waiting := queuedNotices(t, pool)
			_, delivered := publisher.snapshot()
			if tc.toRoot {
				if len(delivered) != 0 || len(waiting) != 1 || !strings.HasPrefix(waiting[0], root.Key+" ") || !strings.Contains(waiting[0], "close-refused") {
					t.Fatalf("published %+v, waiting %q; want the close-refused notice waiting for the root's architect", delivered, waiting)
				}
			} else if len(waiting) != 0 || len(delivered) != 1 || delivered[0].topic != controllerRoleTopic {
				t.Fatalf("published %+v, waiting %q; want one notice on %s and none waiting", delivered, waiting, controllerRoleTopic)
			}
			if starts := architectStartsOf(t, pool, root.Key); len(starts) != tc.starts {
				t.Fatalf("starts of the root architect = %+v, want %d", starts, tc.starts)
			}
		})
	}
}

func TestACloseRequestDuringADispatchOutageRetriesUnderTheSameRequestID(t *testing.T) {
	t.Parallel()
	runner, _, closes := queuedCloseRequest(t, "",
		closeAnswer{err: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "try later"}},
		closeAnswer{answer: dispatch.CloseRecord{Outcome: "closed", Revision: 5}})
	now := runner.now()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close request during the outage: %v", err)
	}
	var attempts int
	var next time.Time
	if err := runner.pool.QueryRow(t.Context(), `select attempts, next_at from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		closeRequestIssue, record.OutboxKindDispatchStatus, record.CloseStatusRow).Scan(&attempts, &next); err != nil {
		t.Fatalf("read the pending close after the outage: %v", err)
	}
	if attempts != 1 || !next.After(now) {
		t.Fatalf("close retry = attempt %d at %v, want one attempt and a later retry", attempts, next)
	}
	runner.now = func() time.Time { return next }
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the close request after the outage: %v", err)
	}
	if len(closes.sent) != 2 || closes.sent[0].RequestID != closes.sent[1].RequestID {
		t.Fatalf("close requests = %+v, want the retry under the first request ID", closes.sent)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("outbox holds %d rows after Dispatch closed the issue, want none", got)
	}
}
