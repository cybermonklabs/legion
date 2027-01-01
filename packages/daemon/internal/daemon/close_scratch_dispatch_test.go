package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type closeAsks struct {
	ask     func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	answers []string
}

func (c *closeAsks) request(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	answer, err := c.ask(ctx, issue, request)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		c.answers = append(c.answers, refusal.Code)
	case err != nil:
		c.answers = append(c.answers, err.Error())
	default:
		c.answers = append(c.answers, answer.Outcome)
	}
	return answer, err
}

func scratchCloses(t *testing.T, baseURL string) *closeAsks {
	t.Helper()
	cfg := config.Config{Project: "LEGION", DispatchURL: baseURL, DispatchTokenBroker: true}
	environ := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	return &closeAsks{ask: daemonDispatchClient(cfg, transport, "").RequestClose}
}

func TestTheDaemonsCloseRequestIsAskedAgainOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown string
		close func(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string)
	}{
		{name: "an architect's close_root", shown: "in_progress", close: architectClosesTheRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, token := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, baseURL)
			setDispatchStatus(t, baseURL, issue, "in_progress")
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			tc.close(t, pool, records, engine, issue, baseURL)

			direct := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
			client := &interleaving{Client: direct, act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			closes := scratchCloses(t, baseURL)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_architect")
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: direct.ReadCloseState, supervisor: sup,
				handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the close request: %v", err)
			}

			if !client.done {
				t.Fatal("the comment was never made, so nothing overtook the row's read")
			}
			if want := []string{dispatch.CloseRevisionStale, "CLOSE_DELIVERY_MISSING"}; !slices.Equal(closes.answers, want) {
				t.Fatalf("Dispatch answered the close requests %q, want %q: the stale revision asked again at the new one, then Dispatch's own basis judged", closes.answers, want)
			}
			if got := dispatchStatusOf(t, baseURL, token, issue); got != tc.shown {
				t.Fatalf("Dispatch shows %s at %q, want %s: the daemon writes no status, and Dispatch refused the close", issue, got, tc.shown)
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Fatalf("status rows after the refused close = %d, want the close finished", rows)
			}
			var told int
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused'`,
				issue, string(record.OutboxKindNotice)).Scan(&told); err != nil || told != 1 {
				t.Fatalf("close-refused notices queued after the refused close = %d, %v; want the architect's one", told, err)
			}
		})
	}
}

// A close the architect's close_root queued in generation 1 is stale once a person has reopened the
// issue into generation 2: the retry asks Dispatch nothing, the person's in_progress stands, and no
// status row is left. A close the current generation asks still reaches Dispatch, and the daemon
// takes Dispatch's close of it from the issue's event.
func TestAReopenedIssueKeepsTheStatusThePersonGaveItAndTheCloseAsksNothing(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	baseURL, token := board.base, board.token
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	closes := scratchCloses(t, baseURL)
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client,
		requestClose: closes.request, closeState: client.ReadCloseState, handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the reopened issue: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the close of the run before the reopen asked Dispatch %d times (%q), want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the reopen = %d, want the stale close finished having asked nothing", rows)
	}

	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	applied := recordOf(t, pool, records, issue).LastDispatchSeq
	architectClosesTheCurrentRoot(t, pool, engine, issue)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the current generation: %v", err)
	}
	if want := []string{closedOutcome}; !slices.Equal(closes.answers, want) {
		t.Fatalf("Dispatch answered the current generation's close %q, want %q", closes.answers, want)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != record.DoneStatus {
		t.Fatalf("Dispatch shows %s at %q after the current close, want done", issue, got)
	}
	for _, event := range loggedEventsAfter(t, client, issue, applied) {
		if event.fact == nil {
			continue
		}
		id := fmt.Sprintf("%s-%d", issue, event.seq)
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, event.fact, engine); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s (%T): refusal %v, error %v", id, event.fact, result.Refusal, err)
		}
	}
	if closed := recordOf(t, pool, records, issue); closed.Status != record.DoneStatus || closed.Generation != 2 {
		t.Fatalf("after Dispatch's close event %s stands at status %s in generation %d, want done in generation 2", issue, closed.Status, closed.Generation)
	}
}

// A close whose first attempt failed is retried later; once a person has reopened the issue in
// between, the retry finds the close stale and asks Dispatch nothing over the reopen.
func TestACloseWhoseAttemptFailedAsksNothingOverAReopen(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	failing := &closeAsks{ask: func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
	}}
	first := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: failing.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if len(failing.answers) != 1 {
		t.Fatalf("the first attempt asked Dispatch's close %d times, want once", len(failing.answers))
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows after the failed attempt = %d, want the close still waiting for a fresh attempt", rows)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q after the failed attempt, want in_progress: nothing was closed", issue, got)
	}

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	if _, err := pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1", issue); err != nil {
		t.Fatalf("let the row's backoff go: %v", err)
	}

	closes := scratchCloses(t, baseURL)
	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close after the restart: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the fresh attempt of the close asked Dispatch %d times (%q) over the reopen, want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the fresh attempt = %d, want the close finished having asked nothing", rows)
	}
}

// architectClosesTheCurrentRoot applies the architect's close_root to the issue as it stands, so
// the close request it queues carries the issue's current generation.
func architectClosesTheCurrentRoot(t *testing.T, pool *store.Pool, engine *workflow.Engine, issue string) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, "api", "close-current",
		intake.CloseRoot{Issue: issue, Reason: "the reopened work is done"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close of the current generation = %+v, %v", result.Refusal, err)
	}
}

type scratchProtectedMerge struct {
	issue   string
	taskKey string
}

// recordScratchProtectedMerges records attributed delivery and the owning task for native pulls.
func recordScratchProtectedMerges(t *testing.T, database string, merges ...scratchProtectedMerge) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	const repositoryID, firstPullID = 1, 1000
	branchHead := fmt.Sprintf("%040x", firstPullID+len(merges)-1)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', $1, '{}', now())`, branchHead); err != nil {
			return fmt.Errorf("record the default branch of acme/widgets: %w", err)
		}
		for i, work := range merges {
			number, pullID := 42+i, firstPullID+i
			head, merge := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", pullID)
			branch := claim.IssueBranch(work.issue)
			if _, err := tx.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
				attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
				pull_repository_id, pull_request_id)
				values ('acme/widgets', $1, $2, $3, 'main', 'merged', $4, now(), now(), $5, now(), true,
				        'acme/widgets', $2, now(), $6, $7)`,
				number, head, branch, work.issue, merge, repositoryID, pullID); err != nil {
				return fmt.Errorf("record the merge of %s: %w", work.issue, err)
			}
			if work.taskKey == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
				values ('acme/widgets', $1, $2, $3, $4, $5, $6)`,
				number, work.issue, work.taskKey, branch, repositoryID, pullID); err != nil {
				return fmt.Errorf("bind the merge of %s to task %s: %w", work.issue, work.taskKey, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the protected merges on scratch Dispatch: %v", err)
	}
}

func reopenTheIssue(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	reopened := recordOf(t, pool, records, issue)
	reopened.Generation, reopened.Phase, reopened.Status = reopened.Generation+1, phase.Implementing, "in_progress"
	reopened.LingerUntil = nil
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, reopened, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
}

func finishRowsOf(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where issue = $1", issue); err != nil {
		t.Fatalf("finish the rows of %s: %v", issue, err)
	}
}

func architectClosesTheRoot(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, _ string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: issue, Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"})

	}); err != nil {
		t.Fatalf("seed the admitted root: %v", err)
	}
	result, err := intake.ApplyFact(ctx, pool, "api", "close",
		intake.CloseRoot{Issue: issue, Reason: "the human decided no change is needed"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close = %+v, %v", result.Refusal, err)
	}
	wantsOneCloseRow(t, pool, issue, "in_progress")
}

func wantsOneCloseRow(t *testing.T, pool *store.Pool, issue, observed string) {
	t.Helper()
	var kind, status, over string
	var generation int64
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'status', payload->>'observedStatus',
		coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status' and issue = $1`,
		issue).Scan(&kind, &status, &over, &generation); err != nil {
		t.Fatalf("read the close row of %s: %v", issue, err)
	}
	if kind != string(record.CloseStatusRow) || status != "done" || over != observed || generation != 1 {
		t.Errorf("the close row is kind %q writing %q over %q at generation %d, want a close row writing done over %s at generation 1",
			kind, status, over, generation, observed)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows the close queued = %d, want one", rows)
	}
}
