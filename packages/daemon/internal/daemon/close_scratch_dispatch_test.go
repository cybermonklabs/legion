package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	return &closeAsks{ask: daemonDispatchClient(cfg, transport, "", quietLogger()).RequestClose}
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

			client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			closes := scratchCloses(t, baseURL)
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request,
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

type failingStatus struct {
	dispatch.Client
	failed bool
}

func (d *failingStatus) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	d.failed = true
	return dispatch.Issue{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
}

func (d *failingStatus) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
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
