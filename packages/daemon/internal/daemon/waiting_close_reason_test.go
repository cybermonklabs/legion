package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestAWaitingCloseRootReasonSurvivesTheLastStep(t *testing.T) {
	t.Parallel()
	const (
		key    = "LEGION-208"
		reason = "Closed at its architect's request: the human decided no change is needed"
	)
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
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenAt: time.Now().UTC()}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{
					{Issue: key, Generation: 1, PlanVersion: 1, Task: "test", BlockText: "Check the finished work.", DoesNotMerge: true,
						State: record.TaskWaiting},
				}, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "test", Position: 1, Role: "tester", Type: "testing"},
				}); err != nil {
					return err
				}
				_, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Rank: "U",
					Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
					Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 4, HandedOver: true}, phase.Testing)
				return err
			}); err != nil {
				t.Fatalf("seed the root at its last testing step: %v", err)
			}

			board := newLiveDispatch(t, "LEGION")
			board.show(key, "in_progress")
			board.trackStatusWrites(key, 4)
			client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
			now := time.Now().UTC()
			runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, requestClose: client.RequestClose,
				closeState: client.ReadCloseState, log: quietLogger(), now: func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			drain := func(kinds ...record.OutboxKind) {
				t.Helper()
				if drained, _ := runner.drain(ctx, key, kinds); !drained {
					t.Fatalf("drain %s's %v rows", key, kinds)
				}
			}
			comments := func() []string {
				t.Helper()
				var bodies []string
				for _, write := range board.writes() {
					if write.Issue == key && write.Status == "" {
						bodies = append(bodies, write.Body)
					}
				}
				return bodies
			}

			var original int64
			var retryAt time.Time
			if tc.waiting {
				result, err := intake.ApplyFact(ctx, pool, "api", "close-root-before-the-last-step",
					intake.CloseRoot{Issue: key, Reason: "the human decided no change is needed"}, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("queue close_root before the last step: refusal %+v, error %v", result.Refusal, err)
				}
				queued := queuedReasonRows(t, ctx, pool, key)
				if len(queued) != 1 || queued[0].statusKind != record.CloseStatusRow || queued[0].body != reason {
					t.Fatalf("close_root queued %+v, want one close carrying the exact reason %q", queued, reason)
				}
				original = queued[0].id
				board.refuseNextCloseRequest(key, http.StatusServiceUnavailable, "UNAVAILABLE", "try again later")
				now = time.Now().UTC()
				drain(record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
				var attempts int
				if err := pool.QueryRow(ctx, "select attempts, next_at from outbox where id = $1", original).Scan(&attempts, &retryAt); err != nil {
					t.Fatalf("read the waiting close after its retryable failure: %v", err)
				}
				if attempts != 1 || !retryAt.After(now) || len(board.closeRequestsOf(key)) != 1 || board.statusOf(key) != "in_progress" || len(comments()) != 0 {
					t.Fatalf("after the outage: attempts %d, retry %s, requests %+v, status %q, comments %q; want one deferred request and no close or comment",
						attempts, retryAt, board.closeRequestsOf(key), board.statusOf(key), comments())
				}
			}

			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			tester, err := claim.NewToken(project, key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			applyCompletion(t, pool, "the-last-step-passed", intake.HandoffComplete{Issue: key, Task: "test", Generation: 1,
				Role: claim.RoleTester, Claim: tester, Verdict: "pass", Summary: "the last check passed",
				HandoffRecord: "last-test", HandoffVersion: 1}, engine)
			if issue := recordOf(t, pool, records, key); issue.Phase != phase.Done || issue.Status == record.DoneStatus || issue.DispatchStatus == record.DoneStatus {
				t.Fatalf("the last step left the root at %+v, want phase Done with Dispatch's close still pending", issue)
			}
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
			if len(comments()) != 0 || board.statusOf(key) != "in_progress" {
				t.Fatalf("before Dispatch closes: status %q, comments %q; want in_progress and no close reason", board.statusOf(key), comments())
			}
			if tc.waiting {
				now = retryAt
			} else {
				now = time.Now().UTC()
			}
			if tc.refused {
				board.refuseNextCloseRequest(key, http.StatusConflict, "CLOSE_CHECK_PENDING", "the current check has not passed")
			}
			drain(record.OutboxKindDispatchStatus)
			if tc.refused {
				if board.statusOf(key) != "in_progress" || len(comments()) != 0 || len(queuedReasonRows(t, ctx, pool, key)) != 0 {
					t.Fatalf("the refused close left status %q, comments %q and rows %+v, want the issue open with no close reason posted or queued",
						board.statusOf(key), comments(), queuedReasonRows(t, ctx, pool, key))
				}
				var notices int
				var told string
				if err := pool.QueryRow(ctx, `select count(*), coalesce(max(payload->>'reason'), '') from outbox
					where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused' and payload->>'role' = 'architect'`,
					key, record.OutboxKindNotice).Scan(&notices, &told); err != nil || notices != 1 || !strings.Contains(told, "CLOSE_CHECK_PENDING") || !strings.Contains(told, reason) {
					t.Fatalf("the architect's close-refused notices = %d with %q (%v), want one naming the refusal and the unposted reason", notices, told, err)
				}
				drain(record.OutboxKindDispatchStatus)
				if len(board.closeRequestsOf(key)) != 2 {
					t.Fatalf("a permanent refusal was retried without new delivery: %+v", board.closeRequestsOf(key))
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return engine.CloseDelivered(ctx, tx, key, "in_progress")
				}); err != nil {
					t.Fatalf("ask again once Dispatch reports delivery and passed checks: %v", err)
				}
				if again := queuedReasonRows(t, ctx, pool, key); len(again) != 1 || again[0].statusKind != record.CloseStatusRow || again[0].id == original || again[0].body != "" {
					t.Fatalf("CloseDelivered queued %+v, want a new reasonless close after the architect's refusal notice", again)
				}
				drain(record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
				if board.statusOf(key) != record.DoneStatus || len(board.closeRequestsOf(key)) != 3 || len(comments()) != 0 {
					t.Fatalf("the delivery close left status %q, requests %+v, comments %q; want closed on a new request and no refused reason posted",
						board.statusOf(key), board.closeRequestsOf(key), comments())
				}
				return
			}

			if board.statusOf(key) != record.DoneStatus || len(board.statusWritesOf(key)) != 0 || len(comments()) != 0 {
				t.Fatalf("after the verified close: status %q, status writes %q, comments %q; want Dispatch closed with the reason still deferred",
					board.statusOf(key), board.statusWritesOf(key), comments())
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
			now = now.Add(time.Second)
			drain(record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
			drain(record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage)
			if got := comments(); !slices.Equal(got, want) {
				t.Fatalf("Dispatch recorded comments %q, want exactly %q", got, want)
			}
			if remaining := queuedReasonRows(t, ctx, pool, key); len(remaining) != 0 {
				t.Fatalf("the delivered close left status or comment rows %+v", remaining)
			}
		})
	}
}
