package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// Since R47 (spec.md:379) Dispatch alone commits done, and the daemon's close is a request for
// Dispatch's verified close. Dispatch decides the close from its own basis, so the test checks the
// part the daemon owns: the request that an event overtook is asked again at the revision Dispatch
// holds, under a new request ID, and Dispatch judges it there.
func TestTheDaemonsCloseRequestIsJudgedAtScratchDispatchsRevisionAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		close func(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string)
	}{
		{name: "the merge's close", close: mergeClosesTheIssue},
		{name: "an architect's close_root", close: architectClosesTheRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, token := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, baseURL)
			setDispatchStatus(t, baseURL, issue, "in_progress")
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			tc.close(t, pool, records, engine, issue, baseURL)

			scratch := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
			client := &interleaving{Client: scratch, act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			closer := newDaemonCloser(t, baseURL)
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closer.request,
				handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the close: %v", err)
			}

			if !client.done {
				t.Fatal("the comment was never made, so nothing overtook the row's read")
			}
			asked, answers := closer.seen()
			if len(asked) != 2 || !closeRefusedAs(answers[0], dispatch.CloseRevisionStale) || closeRefusedAs(answers[1], dispatch.CloseRevisionStale) ||
				asked[1].ExpectedRevision <= asked[0].ExpectedRevision || asked[1].RequestID == asked[0].RequestID {
				t.Fatalf("close requests %+v answered %v, want the overtaken one refused as stale and one more, under a new request ID at Dispatch's newer revision, that Dispatch judged there",
					asked, answers)
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Fatalf("status rows after the close = %d, want the close's finished", rows)
			}
		})
	}
}

func closeRefusedAs(err error, code string) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Code == code
}

// daemonCloser asks scratch Dispatch's verified close with the project daemon's credential: a
// broker token for the session legion-daemon:LEGION with legion:status, bound to a key whose DPoP
// proof signs each request. The close route takes its actor from the credential alone, and admits
// only a person or a credential that proves the project's daemon session (envoy api
// project_controller.go provesProjectDaemon). It keeps each request and its answer.
type daemonCloser struct {
	client  *dispatch.HTTPClient
	mu      sync.Mutex
	asked   []dispatch.CloseRequest
	answers []error
}

func newDaemonCloser(t *testing.T, baseURL string) *daemonCloser {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the daemon's proof key: %v", err)
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession("LEGION"), "LEGION", true, keyThumbprint(t, key))
	proofs := cipherclient.NewDPoPTransport(key, http.DefaultTransport)
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "DPoP "+token)
		return proofs.RoundTrip(r)
	})
	return &daemonCloser{client: dispatch.New(baseURL, api.DaemonAPIVersion(), transport)}
}

func (c *daemonCloser) request(ctx context.Context, key string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	answer, err := c.client.RequestClose(ctx, key, request)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked, c.answers = append(c.asked, request), append(c.answers, err)
	return answer, err
}

func (c *daemonCloser) seen() ([]dispatch.CloseRequest, []error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked), slices.Clone(c.answers)
}

func TestAReopenedIssueKeepsTheStatusThePersonGaveItAndTheCloseWritesNothing(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	mergeClosesTheIssue(t, pool, records, engine, issue, baseURL)

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")

	scratch := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	client := &interleaving{Client: scratch, act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "reopening this"}, nil)
	}}
	closer := newDaemonCloser(t, baseURL)
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closer.request,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the reopened issue: %v", err)
	}

	if asked, answers := closer.seen(); len(asked) != 0 {
		t.Fatalf("close requests %+v answered %v, want none: the close of the generation before the reopen does not stand", asked, answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left: the close of the run before it writes nothing", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the reopen = %d, want the close's finished having written nothing", rows)
	}
}

type failingClose struct{ failed bool }

func (d *failingClose) request(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	d.failed = true
	return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
}

func TestACloseWhoseAttemptFailedWritesNothingOverAReopen(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	mergeClosesTheIssue(t, pool, records, engine, issue, baseURL)

	scratch := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	failing := &failingClose{}
	first := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: scratch, requestClose: failing.request,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if !failing.failed {
		t.Fatal("the first attempt never reached Dispatch's close request")
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows after the failed attempt = %d, want the close still waiting for a fresh attempt", rows)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q after the failed attempt, want in_progress: nothing was written", issue, got)
	}

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	if _, err := pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1", issue); err != nil {
		t.Fatalf("let the row's backoff go: %v", err)
	}

	closer := newDaemonCloser(t, baseURL)
	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: scratch, requestClose: closer.request,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close after the restart: %v", err)
	}

	if asked, answers := closer.seen(); len(asked) != 0 {
		t.Fatalf("close requests %+v answered %v, want none: a fresh attempt of a close is fenced as its retry is", asked, answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left: a fresh attempt of a close is fenced as its retry is", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the fresh attempt = %d, want the close's finished having written nothing", rows)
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

func mergeClosesTheIssue(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, _ string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: issue, Phase: phase.Merging, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}, phase.Merging); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
			Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(issue), HeadSHA: "head"})
	}); err != nil {
		t.Fatalf("seed the merging root: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "github", "merged",
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge"}, engine); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	finishRowsOf(t, pool, issue)
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "read", intake.CloseChecksRead{Issue: issue, Generation: 1, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue}}}, engine); err != nil {
		t.Fatalf("apply the read of the checks: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind in ('close_read', 'close_wait_publish')", issue); err != nil {
		t.Fatalf("finish the close's other rows: %v", err)
	}
	wantsOneCloseRow(t, pool, issue, "in_progress")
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
