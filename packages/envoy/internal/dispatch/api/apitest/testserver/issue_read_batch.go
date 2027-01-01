//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func BuildFullIssueRead(t *testing.T, handler http.Handler) apitest.FullIssueRead {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "BATCH")
	apitest.CreateReferenceAPIProject(t, handler, "CITE")

	issue := apitest.CreateIssue(t, handler, map[string]any{
		"project": "BATCH", "title": "Batched issue read", "spec": "# Spec\n\nThe issue's own document.\n",
	}, "alice")

	blocker := apitest.CreateReferenceAPIIssue(t, handler, "BATCH")
	apitest.ChangeIssue(t, handler, issue.Key, map[string]any{
		"blocked_by":     []string{blocker.Key},
		"external_links": []map[string]string{{"url": "https://example.com/batched-issue-read"}},
	}, "alice")
	blocked := apitest.CreateOutcomeIssue(t, handler, "BATCH", "Waits on the batched issue read")
	apitest.ChangeIssue(t, handler, blocked, map[string]any{
		"blocked_by": []string{issue.Key},
	}, "alice")

	approved := UploadIssueDocument(t, handler, issue.Key, "Design notes.md", "# Design\n\nFirst.\n")
	UploadIssueDocument(t, handler, issue.Key, "Design notes.md", "# Design\n\nSecond.\n")
	awaiting := UploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nFirst.\n")
	UploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nSecond.\n")
	if response := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("a file, not a document\n"), "alice",
	); response.Code != http.StatusCreated {
		t.Fatalf("upload the issue's file: status=%d body=%s", response.Code, response.Body.String())
	}
	if review := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+approved.ID+"/reviews", map[string]any{
		"state": "approved",
	}, "alice"); review.Code != http.StatusCreated && review.Code != http.StatusOK {
		t.Fatalf("approve the design notes: status=%d body=%s", review.Code, review.Body.String())
	}
	if requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+awaiting.ID+"/approval-requests", map[string]any{
		"actor": apitest.SessionActor(), "summary": "The rollout plan is ready to read.",
	}); requested.Code != http.StatusCreated && requested.Code != http.StatusOK {
		t.Fatalf("request approval of the rollout plan: status=%d body=%s", requested.Code, requested.Body.String())
	}

	replied := apitest.CreateIssueAsk(t, handler, issue.Key, "Which release should ship first?")
	if reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The one with the migration.", "ask_id": replied,
	}, "alice"); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the open ask: status=%d body=%s", reply.Code, reply.Body.String())
	}
	apitest.CreateIssueAsk(t, handler, issue.Key, "Who owns the rollout?")
	answered := apitest.CreateIssueAsk(t, handler, issue.Key, "Is the migration reversible?")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer the answered ask: status=%d body=%s", response.Code, response.Body.String())
	}

	childKey := apitest.CreateIssue(t, handler, map[string]any{
		"project": "BATCH", "title": "Child of the read", "parent": issue.Key,
	}, "alice").Key
	apitest.ChangeIssue(t, handler, childKey, map[string]any{
		"external_links": []map[string]string{{"url": "https://example.com/child"}},
	}, "alice")
	apitest.CreateIssue(t, handler, map[string]any{
		"project": "BATCH", "title": "Grandchild of the read", "parent": childKey,
	}, "alice")

	citer := apitest.CreateReferenceAPIIssue(t, handler, "CITE")
	if message := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citer.Key+"/messages", map[string]any{
		"actor": apitest.SessionActor(),
		"body":  "Blocked on dispatch://" + issue.Key + " and dispatch://" + issue.Key + "/ask/" + replied + ".",
	}); message.Code != http.StatusCreated {
		t.Fatalf("cite the issue and its ask: status=%d body=%s", message.Code, message.Body.String())
	}
	return apitest.FullIssueRead{Key: issue.Key, OpenAsk: replied}
}

func TracedIssueReadOptions(t *testing.T, counter *RoundTrips) (TestServerOptions, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	return TestServerOptions{
		Store:    &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)},
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	}, database
}

type RoundTrips struct {
	Mu            sync.Mutex
	statements    []string
	batched       []string
	localSettings int
	setTags       int
}

func (r *RoundTrips) Take() []string {
	trips, _ := r.TakeBatched()
	return trips
}

func (r *RoundTrips) TakeBatched() (trips, batched []string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	trips, batched = r.statements, r.batched
	r.statements, r.batched = nil, nil
	return trips, batched
}

func (r *RoundTrips) Record(ctx context.Context, statement string) {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.statements = append(r.statements, statement)
}

func (r *RoundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.Record(ctx, data.SQL)
	return ctx
}

func (r *RoundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *RoundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.Record(ctx, "batch of "+strconv.Itoa(data.Batch.Len())+" statements")
	return ctx
}

func (r *RoundTrips) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.batched = append(r.batched, data.SQL)
	switch {
	case data.Err != nil:
	case data.SQL == store.LocalSettingSQL:
		r.localSettings++
	case data.CommandTag.String() == "SET":
		r.setTags++
	}
}

func (r *RoundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
