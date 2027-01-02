package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const waitingCloseIssue = "LEGION-208"

type waitingClose struct {
	pool    *store.Pool
	records record.Store
	engine  *workflow.Engine
	board   *liveDispatch
	runner  *outbox
	now     time.Time
	parent  string
}

func newWaitingClose(t *testing.T, shown, parent string, steps ...record.PlanStep) *waitingClose {
	t.Helper()
	const key = waitingCloseIssue
	w := &waitingClose{pool: isolatedOutboxPool(t), records: record.NewStore(), now: time.Now().UTC(), parent: parent}
	w.engine = workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenAt: time.Now().UTC()}
		if err := w.records.PutPlan(ctx, tx, version, []record.PlanTask{
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "test", BlockText: "Check the finished work.", DoesNotMerge: true,
				State: record.TaskWaiting},
		}, append([]record.PlanStep{
			{Issue: key, Generation: 1, Task: "test", Position: 1, Role: "tester", Type: "testing"},
		}, steps...)); err != nil {
			return err
		}
		issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Rank: "U",
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
			Status: "in_progress", DispatchStatus: shown, LastDispatchSeq: 4, HandedOver: true}
		if parent != "" {
			above := issue
			above.Key, above.Tree, above.Title = parent, parent, parent
			if _, err := seedIssueAt(ctx, tx, w.records, above, phase.Testing); err != nil {
				return err
			}
			issue.Tree, issue.Parent = parent, &parent
		}
		_, err := seedIssueAt(ctx, tx, w.records, issue, phase.Testing)
		return err
	}); err != nil {
		t.Fatalf("seed the issue at its first testing step: %v", err)
	}
	w.board = newLiveDispatch(t, "LEGION")
	if parent != "" {
		w.board.show(parent, "in_progress")
	}
	w.board.place(key, shown, parent, true)
	w.board.trackStatusWrites(key, 4)
	client := dispatch.New(w.board.url, api.DaemonAPIVersion(), nil)
	w.runner = &outbox{pool: w.pool, records: w.records, dispatchProject: "LEGION", dispatch: client, requestClose: client.RequestClose,
		closeState: client.ReadCloseState, log: quietLogger(), now: func() time.Time { return w.now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return w.now }}
	return w
}

func (w *waitingClose) drain(t *testing.T, kinds ...record.OutboxKind) {
	t.Helper()
	if drained, _ := w.runner.drain(t.Context(), waitingCloseIssue, kinds); !drained {
		t.Fatalf("drain %s's %v rows", waitingCloseIssue, kinds)
	}
}

func (w *waitingClose) comments() []string {
	var bodies []string
	for _, write := range w.board.writes() {
		if write.Issue == waitingCloseIssue && write.Status == "" {
			bodies = append(bodies, write.Body)
		}
	}
	return bodies
}

func (w *waitingClose) closeRoot(t *testing.T) (row int64) {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), w.pool, "api", "close-root-before-the-last-step",
		intake.CloseRoot{Issue: waitingCloseIssue, Reason: "the human decided no change is needed"}, w.engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("queue close_root before the last step: refusal %+v, error %v", result.Refusal, err)
	}
	queued := queuedReasonRows(t, t.Context(), w.pool, waitingCloseIssue)
	if len(queued) != 1 || queued[0].statusKind != record.CloseStatusRow || queued[0].body != closeReason {
		t.Fatalf("close_root queued %+v, want one close carrying the exact reason %q", queued, closeReason)
	}
	return queued[0].id
}

func (w *waitingClose) passes(t *testing.T, role claim.Role, to phase.Phase) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, waitingCloseIssue, role)
	if err != nil {
		t.Fatal(err)
	}
	fact := intake.HandoffComplete{Issue: waitingCloseIssue, Task: "test", Generation: 1, Role: role, Claim: token, Verdict: "pass", Summary: "its check passed"}
	if role == claim.RoleTester {
		fact.HandoffRecord, fact.HandoffVersion = "last-test", 1
	}
	applyCompletion(t, w.pool, string(role)+" passed", fact, w.engine)
	if issue := recordOf(t, w.pool, w.records, waitingCloseIssue); issue.Phase != to || issue.Status == record.DoneStatus || issue.DispatchStatus == record.DoneStatus {
		t.Fatalf("the %s's pass left the root at %+v, want phase %s with Dispatch's close still pending", role, issue, to)
	}
}

func (w *waitingClose) shows(t *testing.T, status, person string) {
	t.Helper()
	w.board.place(waitingCloseIssue, status, w.parent, true)
	before := recordOf(t, w.pool, w.records, waitingCloseIssue).LastDispatchSeq
	source, fact := "dispatch", intake.DispatchIssue{Key: waitingCloseIssue, ResolvedRepo: "acme/widgets", Seq: before + 1, Type: "issue.updated",
		Status: status, Parent: w.parent, Title: waitingCloseIssue, Rank: "U", PersonActor: person, HandedOver: true,
		StatusChanged: true, StatusMoveSeq: before + 1}
	if person == "" {
		source, fact.Type, fact.Listed, fact.StatusChanged, fact.StatusMoveSeq = taskStatusReadSource, "issue.closed", true, false, 0
	}
	if w.parent == "" {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: before, Through: before + 1}
	}
	result, err := intake.ApplyFact(t.Context(), w.pool, source, fmt.Sprintf("%s at %d", status, fact.Seq), fact,
		w.engine, admit.New(w.records, w.engine, 1, "LEGION", quietLogger()))
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the move to %s by %q: %+v, %v", status, person, result, err)
	}
	if issue := recordOf(t, w.pool, w.records, waitingCloseIssue); issue.DispatchStatus != status || issue.Generation != 1 {
		t.Fatalf("after the move to %s by %q the record is %+v, want Dispatch at that status in the same generation", status, person, issue)
	}
}

func (w *waitingClose) runs(t *testing.T) {
	t.Helper()
	w.now = time.Now().UTC()
	w.drain(t, record.OutboxKindDispatchStatus)
	w.now = w.now.Add(time.Second)
	w.drain(t, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
	if left := queuedReasonRows(t, t.Context(), w.pool, waitingCloseIssue); len(left) != 0 {
		t.Fatalf("status or comment rows left: %+v, want none", left)
	}
}

func TestAWaitingCloseRootReasonSurvivesTheLastStep(t *testing.T) {
	t.Parallel()
	const key, reason = waitingCloseIssue, closeReason
	for _, tc := range []struct {
		name    string
		waiting bool
		refused bool
	}{
		{name: "the waiting request closes with its reason", waiting: true},
		{name: "without a waiting request the last step still asks to close"},
		{name: "a permanent refusal posts no close reason", waiting: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			w := newWaitingClose(t, "in_progress", "")
			pool, board, engine := w.pool, w.board, w.engine

			var original int64
			var retryAt time.Time
			if tc.waiting {
				original = w.closeRoot(t)
				board.refuseNextCloseRequest(key, http.StatusServiceUnavailable, "UNAVAILABLE", "try again later")
				w.now = time.Now().UTC()
				w.drain(t, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
				var attempts int
				if err := pool.QueryRow(ctx, "select attempts, next_at from outbox where id = $1", original).Scan(&attempts, &retryAt); err != nil {
					t.Fatalf("read the waiting close after its retryable failure: %v", err)
				}
				if attempts != 1 || !retryAt.After(w.now) || len(board.closeRequestsOf(key)) != 1 || board.statusOf(key) != "in_progress" || len(w.comments()) != 0 {
					t.Fatalf("after the outage: attempts %d, retry %s, requests %+v, status %q, comments %q; want one deferred request and no close or comment",
						attempts, retryAt, board.closeRequestsOf(key), board.statusOf(key), w.comments())
				}
			}

			w.passes(t, claim.RoleTester, phase.Done)
			wantsOneCloseRow(t, pool, key, "in_progress")
			queued := queuedReasonRows(t, ctx, pool, key)
			if len(queued) != 1 || queued[0].kind != record.OutboxKindDispatchStatus || queued[0].statusKind != record.CloseStatusRow {
				t.Fatalf("the last step queued %+v, want one close and no premature reason comment", queued)
			}
			if tc.waiting && (queued[0].id != original || queued[0].body != reason) {
				t.Fatalf("WAITING_CLOSE_REASON_LOST: the last step replaced close row %d carrying %q with %+v", original, reason, queued)
			}
			if !tc.waiting && queued[0].body != "" {
				t.Fatalf("the last step without a waiting close invented a reason: %+v", queued)
			}
			if len(w.comments()) != 0 || board.statusOf(key) != "in_progress" {
				t.Fatalf("before Dispatch closes: status %q, comments %q; want in_progress and no close reason", board.statusOf(key), w.comments())
			}
			if tc.waiting {
				w.now = retryAt
			} else {
				w.now = time.Now().UTC()
			}
			if tc.refused {
				architectRuns(t, w.runner, key)
				board.refuseNextCloseRequest(key, http.StatusConflict, "CLOSE_CHECK_PENDING", "the current check has not passed")
			}
			w.drain(t, record.OutboxKindDispatchStatus)
			if tc.refused {
				if board.statusOf(key) != "in_progress" || len(w.comments()) != 0 || len(queuedReasonRows(t, ctx, pool, key)) != 0 {
					t.Fatalf("the refused close left status %q, comments %q and rows %+v, want the issue open with no close reason posted or queued",
						board.statusOf(key), w.comments(), queuedReasonRows(t, ctx, pool, key))
				}
				var notices int
				var told string
				if err := pool.QueryRow(ctx, `select count(*), coalesce(max(payload->>'reason'), '') from outbox
					where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused' and payload->>'role' = 'architect'`,
					key, record.OutboxKindNotice).Scan(&notices, &told); err != nil || notices != 1 || !strings.Contains(told, "CLOSE_CHECK_PENDING") || !strings.Contains(told, reason) {
					t.Fatalf("the architect's close-refused notices = %d with %q (%v), want one naming the refusal and the unposted reason", notices, told, err)
				}
				w.drain(t, record.OutboxKindDispatchStatus)
				if len(board.closeRequestsOf(key)) != 2 {
					t.Fatalf("a permanent refusal was retried without new delivery: %+v", board.closeRequestsOf(key))
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return engine.CloseDelivered(ctx, tx, key, "in_progress")
				}); err != nil {
					t.Fatalf("ask again once Dispatch reports delivery and passed checks: %v", err)
				}
				// The engine stamps the new close by the wall clock, and w.now still stands at the retry time of the
				// outage, which a slow run passes before the close is queued. The runner reads the later of the two
				// clocks, as the daemon's outbox does.
				if wall := time.Now().UTC(); wall.After(w.now) {
					w.now = wall
				}
				if again := queuedReasonRows(t, ctx, pool, key); len(again) != 1 || again[0].statusKind != record.CloseStatusRow || again[0].id == original || again[0].body != "" {
					t.Fatalf("CloseDelivered queued %+v, want a new reasonless close after the architect's refusal notice", again)
				}
				w.drain(t, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
				if board.statusOf(key) != record.DoneStatus || len(board.closeRequestsOf(key)) != 3 || len(w.comments()) != 0 {
					t.Fatalf("the delivery close left status %q, requests %+v, comments %q; want closed on a new request and no refused reason posted",
						board.statusOf(key), board.closeRequestsOf(key), w.comments())
				}
				return
			}

			if board.statusOf(key) != record.DoneStatus || len(board.statusWritesOf(key)) != 0 || len(w.comments()) != 0 {
				t.Fatalf("after the verified close: status %q, status writes %q, comments %q; want Dispatch closed with the reason still deferred",
					board.statusOf(key), board.statusWritesOf(key), w.comments())
			}
			var want []string
			if tc.waiting {
				requests := board.closeRequestsOf(key)
				if len(requests) != 2 || requests[0].RequestID != requests[1].RequestID {
					t.Fatalf("the waiting close requests = %+v, want the retry under its original request ID", requests)
				}
				messages := queuedReasonRows(t, ctx, pool, key)
				if len(messages) != 1 || messages[0].kind != record.OutboxKindDispatchMessage || messages[0].body != reason {
					t.Fatalf("the committed close queued %+v, want the exact reason once", messages)
				}
				want = []string{fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", reason, messages[0].id)}
			} else if len(board.closeRequestsOf(key)) != 1 {
				t.Fatalf("without a waiting close the last step sent %+v, want one request", board.closeRequestsOf(key))
			}
			w.now = w.now.Add(time.Second)
			w.drain(t, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
			w.drain(t, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
			if got := w.comments(); !slices.Equal(got, want) {
				t.Fatalf("Dispatch recorded comments %q, want exactly %q", got, want)
			}
			if remaining := queuedReasonRows(t, ctx, pool, key); len(remaining) != 0 {
				t.Fatalf("the delivered close left status or comment rows %+v", remaining)
			}
		})
	}
	prober := record.PlanStep{Issue: key, Generation: 1, Task: "test", Position: 2, Role: "prober", Type: "testing"}
	for _, tc := range []struct {
		name          string
		lost, moved   bool
		daemonsOwn    bool
		last          bool
		asked         int
		writes        []string
		final, posted string
	}{
		{name: "a step moves at todo before the request ran", writes: []string{"in_progress"}, final: "in_progress"},
		{name: "a step moves at todo before the request ran, and the last step closes the issue", last: true, asked: 1, final: record.DoneStatus},
		{name: "the request closed the issue and its answer was lost, and a step moves at todo", lost: true, asked: 1, final: record.DoneStatus, posted: reason},
		{name: "a person moves the issue to in_progress and back to todo, and a step moves", moved: true, writes: []string{"in_progress"}, final: "in_progress"},
		{name: "a step moves at todo over the daemon's own request, which has no reason", daemonsOwn: true, writes: []string{"in_progress"}, final: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingClose(t, "todo", "", prober)
			if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return w.records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{{Issue: key, Generation: 1, Role: "prober", PlanVersion: 1, Type: "testing", Prompt: "Probe."}})
			}); err != nil {
				t.Fatalf("give the plan its second testing role: %v", err)
			}
			var original int64
			if tc.daemonsOwn {
				enqueueOutbox(t, w.pool, w.records, mustOutboxRow(t, key, record.CloseRequest("todo", "", 1), w.now))
			} else {
				original = w.closeRoot(t)
			}
			if tc.lost {
				ask := w.runner.requestClose
				w.runner.requestClose = func(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
					if _, err := ask(ctx, issue, request); err != nil {
						return dispatch.CloseRecord{}, err
					}
					return dispatch.CloseRecord{}, errors.New("read the answer of the close of " + issue + ": unexpected EOF")
				}
				w.now = time.Now().UTC()
				w.drain(t, record.OutboxKindDispatchStatus)
				if w.board.statusOf(key) != record.DoneStatus || len(w.comments()) != 0 {
					t.Fatalf("after the lost answer Dispatch shows %s with the comments %q, want done and none", w.board.statusOf(key), w.comments())
				}
			}
			if tc.moved {
				w.shows(t, "in_progress", "operator")
				w.shows(t, "todo", "operator")
			}
			w.passes(t, claim.RoleTester, phase.Step)
			if tc.last {
				w.passes(t, "prober", phase.Done)
			}
			w.runs(t)

			if got := w.board.statusWritesOf(key); w.board.statusOf(key) != tc.final || !slices.Equal(got, tc.writes) {
				t.Fatalf("Dispatch shows %q after the status writes %q, want %q after %q", w.board.statusOf(key), got, tc.final, tc.writes)
			}
			if asked := len(w.board.closeRequestsOf(key)); asked != tc.asked {
				t.Fatalf("Dispatch was asked to close the issue %d times, want %d", asked, tc.asked)
			}
			var want []string
			if tc.posted != "" {
				want = []string{fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", tc.posted, original)}
			}
			if got := w.comments(); !slices.Equal(got, want) {
				t.Fatalf("Dispatch recorded comments %q, want exactly %q", got, want)
			}
		})
	}
	t.Run("a person moves a delivered issue to backlog, and the same event asks for the delivery close", func(t *testing.T) {
		t.Parallel()
		w := newWaitingClose(t, "in_progress", "")
		original := w.closeRoot(t)
		w.passes(t, claim.RoleTester, phase.Done)
		w.shows(t, "backlog", "operator")
		if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return w.engine.CloseDelivered(ctx, tx, key, "backlog")
		}); err != nil {
			t.Fatalf("ask for the delivery close: %v", err)
		}
		queued := queuedReasonRows(t, t.Context(), w.pool, key)
		if len(queued) != 2 || queued[0].id != original || queued[0].observed != record.DoneStatus || queued[0].body != reason ||
			queued[1].statusKind != record.CloseStatusRow || queued[1].observed != "backlog" || queued[1].body != "" {
			t.Fatalf("after the event the rows are %+v, want the dropped request only looking and the delivery close beside it", queued)
		}
		w.runs(t)
		if w.board.statusOf(key) != record.DoneStatus || len(w.board.closeRequestsOf(key)) != 1 || len(w.comments()) != 0 {
			t.Fatalf("Dispatch shows %s after %d close requests with the comments %q, want the delivery close alone to close the issue with no comment",
				w.board.statusOf(key), len(w.board.closeRequestsOf(key)), w.comments())
		}
	})
	t.Run("a person closes a child whose last step passed, a listing shows it, and the person moves it to backlog", func(t *testing.T) {
		t.Parallel()
		w := newWaitingClose(t, "in_progress", "LEGION-207")
		w.passes(t, claim.RoleTester, phase.Done)
		wantsOneCloseRow(t, w.pool, key, "in_progress")
		w.shows(t, record.DoneStatus, "")
		if left := queuedReasonRows(t, t.Context(), w.pool, key); len(left) != 0 {
			t.Fatalf("after the listed close the rows are %+v, want the request without a reason deleted", left)
		}
		w.shows(t, "backlog", "operator")
		w.runs(t)
		if w.board.statusOf(key) != "backlog" || len(w.board.closeRequestsOf(key)) != 0 {
			t.Fatalf("Dispatch shows %s after %d close requests, want the child left in backlog", w.board.statusOf(key), len(w.board.closeRequestsOf(key)))
		}
	})
}
