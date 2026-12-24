package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type fullIssueRead struct {
	key     string
	openAsk string
}

func buildFullIssueRead(t *testing.T, handler http.Handler) fullIssueRead {
	t.Helper()
	createReferenceAPIProject(t, handler, "BATCH")
	createReferenceAPIProject(t, handler, "CITE")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BATCH", "title": "Batched issue read", "spec": "# Spec\n\nThe issue's own document.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the read's issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)

	blocker := createReferenceAPIIssue(t, handler, "BATCH")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"blocked_by":     []string{blocker.Key},
		"external_links": []map[string]string{{"url": "https://example.com/batched-issue-read"}},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block and link the issue: status=%d body=%s", patched.Code, patched.Body.String())
	}
	blocked := createOutcomeIssue(t, handler, "BATCH", "Waits on the batched issue read")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{
		"blocked_by": []string{issue.Key},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block another issue on the issue: status=%d body=%s", patched.Code, patched.Body.String())
	}

	approved := uploadIssueDocument(t, handler, issue.Key, "Design notes.md", "# Design\n\nFirst.\n")
	uploadIssueDocument(t, handler, issue.Key, "Design notes.md", "# Design\n\nSecond.\n")
	awaiting := uploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nFirst.\n")
	uploadIssueDocument(t, handler, issue.Key, "Rollout plan.md", "# Rollout\n\nSecond.\n")
	if response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("a file, not a document\n"), "alice",
	); response.Code != http.StatusCreated {
		t.Fatalf("upload the issue's file: status=%d body=%s", response.Code, response.Body.String())
	}
	if review := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+approved.ID+"/reviews", map[string]any{
		"state": "approved",
	}, "alice"); review.Code != http.StatusCreated && review.Code != http.StatusOK {
		t.Fatalf("approve the design notes: status=%d body=%s", review.Code, review.Body.String())
	}
	if requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+awaiting.ID+"/approval-requests", map[string]any{
		"actor": sessionActor(), "summary": "The rollout plan is ready to read.",
	}); requested.Code != http.StatusCreated && requested.Code != http.StatusOK {
		t.Fatalf("request approval of the rollout plan: status=%d body=%s", requested.Code, requested.Body.String())
	}

	replied := createIssueAsk(t, handler, issue.Key, "Which release should ship first?")
	if reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The one with the migration.", "ask_id": replied,
	}, "alice"); reply.Code != http.StatusCreated {
		t.Fatalf("reply to the open ask: status=%d body=%s", reply.Code, reply.Body.String())
	}
	createIssueAsk(t, handler, issue.Key, "Who owns the rollout?")
	answered := createIssueAsk(t, handler, issue.Key, "Is the migration reversible?")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer the answered ask: status=%d body=%s", response.Code, response.Body.String())
	}

	child := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BATCH", "title": "Child of the read", "parent": issue.Key,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create the child: status=%d body=%s", child.Code, child.Body.String())
	}
	childKey := decodeBody[model.Issue](t, child).Key
	if linked := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+childKey, map[string]any{
		"external_links": []map[string]string{{"url": "https://example.com/child"}},
	}, "alice"); linked.Code != http.StatusOK {
		t.Fatalf("link the child: status=%d body=%s", linked.Code, linked.Body.String())
	}
	if grandchild := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BATCH", "title": "Grandchild of the read", "parent": childKey,
	}, "alice"); grandchild.Code != http.StatusCreated {
		t.Fatalf("create the grandchild: status=%d body=%s", grandchild.Code, grandchild.Body.String())
	}

	citer := createReferenceAPIIssue(t, handler, "CITE")
	if message := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citer.Key+"/messages", map[string]any{
		"actor": sessionActor(),
		"body":  "Blocked on dispatch://" + issue.Key + " and dispatch://" + issue.Key + "/ask/" + replied + ".",
	}); message.Code != http.StatusCreated {
		t.Fatalf("cite the issue and its ask: status=%d body=%s", message.Code, message.Body.String())
	}
	return fullIssueRead{key: issue.Key, openAsk: replied}
}

func createIssueAsk(t *testing.T, handler http.Handler, key, question string) string {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    sessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response).ID
}

func TestBatchedIssueReadAnswersTheSequentialLoadersBytes(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	fixture := buildFullIssueRead(t, handler)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+fixture.key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, part := range []string{
		`"external_links":[{"url":"https://example.com/batched-issue-read","kind":"url"}]`,
		`"state":"approved"`, `"state":"awaiting"`, `"kind":"file"`,
		`"last_reply"`, `"open_asks":[`, `"children":[`,
	} {
		if !strings.Contains(response.Body.String(), part) {
			t.Fatalf("the read answered no %s: %s", part, response.Body.String())
		}
	}
	read := decodeBody[struct {
		Blocks    []string `json:"blocks"`
		Artifacts []struct {
			Kind     string `json:"kind"`
			Versions []struct {
				Number int `json:"number"`
			} `json:"versions"`
		} `json:"artifacts"`
		OpenAsks []struct {
			ID                string `json:"id"`
			OpenedEventID     *int64 `json:"opened_event_id"`
			ReferencedByCount *int   `json:"referenced_by_count"`
		} `json:"open_asks"`
		Children          []struct{} `json:"children"`
		ReferencedByCount int        `json:"referenced_by_count"`
	}](t, response)
	if read.ReferencedByCount == 0 {
		t.Fatal("the issue's referenced_by_count is zero though another issue cites it")
	}
	if len(read.Children) != 1 {
		t.Fatalf("children = %d, want the one child", len(read.Children))
	}
	if len(read.Blocks) != 1 {
		t.Fatalf("blocks = %v, want the one issue blocked by it", read.Blocks)
	}
	if len(read.Artifacts) != 4 {
		t.Fatalf("artifacts = %d, want the spec, two documents and the file", len(read.Artifacts))
	}
	for _, artifact := range read.Artifacts {
		if artifact.Kind == "doc" && len(artifact.Versions) == 0 {
			t.Fatal("a document carries no version")
		}
	}
	cited := false
	for _, ask := range read.OpenAsks {
		if ask.OpenedEventID == nil || ask.ReferencedByCount == nil {
			t.Fatalf("open ask %q carries no opened_event_id or referenced_by_count", ask.ID)
		}
		if ask.ID == fixture.openAsk && *ask.ReferencedByCount > 0 {
			cited = true
		}
	}
	if !cited {
		t.Fatal("the cited ask's referenced_by_count is zero though another issue's message cites it")
	}
	if len(read.OpenAsks) != 3 {
		t.Fatalf("open asks = %d, want the two questions and the approval request, never the answered ask", len(read.OpenAsks))
	}
}

func TestAnIssueReadSaysHowManyCommentsItHolds(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "TALK")
	commented := createReferenceAPIIssue(t, handler, "TALK")
	quiet := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TALK", "title": "An issue nobody commented on",
	}, "alice")
	if quiet.Code != http.StatusCreated {
		t.Fatalf("create the quiet issue: status=%d body=%s", quiet.Code, quiet.Body.String())
	}
	quietKey := decodeBody[model.Issue](t, quiet).Key
	asked := createIssueAsk(t, handler, commented.Key, "Should the epic split in two?")
	for _, comment := range []map[string]any{
		{"body": "I want to split this epic in two: CSV export and PDF export."},
		{"body": "Agreed."},
		{"body": "Yes, split it.", "ask_id": asked},
	} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+commented.Key+"/comments", comment, "chen"); response.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", commented.Key, response.Code, response.Body.String())
		}
	}
	read := func(key string) map[string]any {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		return decodeBody[map[string]any](t, response)
	}
	if count, held := read(commented.Key)["comment_count"]; count != float64(3) {
		t.Errorf("the read of %s, which holds 3 comments, carries comment_count %v (held %t), want 3", commented.Key, count, held)
	}
	if count, held := read(quietKey)["comment_count"]; held {
		t.Errorf("the read of %s, which holds no comment, carries comment_count %v, want none", quietKey, count)
	}
}

func TestIssueReadNamesTheIssuesItBlocks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "WAIT")
	blocker := createOutcomeIssue(t, handler, "WAIT", "API: rate limit headers")
	waiting := createOutcomeIssue(t, handler, "WAIT", "API: client retries on 429")
	blockWaiting := func(keys []string) {
		t.Helper()
		if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+waiting, map[string]any{
			"blocked_by": keys,
		}, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("set %s's blocked_by to %v: status=%d body=%s", waiting, keys, patched.Code, patched.Body.String())
		}
	}
	read := func() (string, []any, bool) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+blocker, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", blocker, response.Code, response.Body.String())
		}
		blocks, held := decodeBody[map[string]any](t, response)["blocks"].([]any)
		return response.Body.String(), blocks, held
	}

	if _, blocks, held := read(); !held || len(blocks) != 0 {
		t.Fatalf("the read of %s, which blocks nothing, carries blocks %v (held %t), want []", blocker, blocks, held)
	}

	blockWaiting([]string{blocker})
	body, blocks, held := read()
	if !held || !slices.Equal(blocks, []any{waiting}) {
		t.Fatalf("after %s was blocked by %s, the read of %s carries blocks %v (held %t), want [%s]",
			waiting, blocker, blocker, blocks, held, waiting)
	}
	if at, lists := strings.Index(body, `"blocks":`), strings.Index(body, `"artifacts":`); at < 0 || lists < 0 || at > lists {
		t.Errorf("the read of %s writes blocks at byte %d and artifacts at byte %d, want blocks before the lists: %s", blocker, at, lists, body)
	}
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=WAIT", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list WAIT: status=%d body=%s", listed.Code, listed.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, listed)
	at := slices.IndexFunc(rows, func(row map[string]any) bool { return row["key"] == blocker })
	if at < 0 {
		t.Fatalf("the listing of WAIT holds no row for %s: %s", blocker, listed.Body.String())
	}
	if blocks, held := rows[at]["blocks"]; held {
		t.Errorf("the listing row of %s carries blocks %v, want none: only the issue's own read names them", blocker, blocks)
	}

	blockWaiting([]string{})
	if _, blocks, held := read(); !held || len(blocks) != 0 {
		t.Fatalf("after %s's link to %s was removed, the read of %s carries blocks %v (held %t), want []",
			waiting, blocker, blocker, blocks, held)
	}
}

type countedRead struct{}

func countedGet(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type roundTrips struct {
	mu            sync.Mutex
	statements    []string
	batched       []string
	localSettings int
	setTags       int
}

func (r *roundTrips) take() []string {
	trips, _ := r.takeBatched()
	return trips
}

func (r *roundTrips) takeBatched() (trips, batched []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	trips, batched = r.statements, r.batched
	r.statements, r.batched = nil, nil
	return trips, batched
}

func (r *roundTrips) record(ctx context.Context, statement string) {
	if ctx.Value(countedRead{}) == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, statement)
}

func (r *roundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(ctx, data.SQL)
	return ctx
}

func (r *roundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.record(ctx, "batch of "+strconv.Itoa(data.Batch.Len())+" statements")
	return ctx
}

func (r *roundTrips) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(countedRead{}) == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.batched = append(r.batched, data.SQL)
	switch {
	case data.Err != nil:
	case data.SQL == localSettingSQL:
		r.localSettings++
	case data.CommandTag.String() == "SET":
		r.setTags++
	}
}

func (r *roundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func tracedIssueReadOptions(t *testing.T, counter *roundTrips) (testServerOptions, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	return testServerOptions{
		store:    &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)},
		identity: headerIdentity(database),
		settle:   time.Hour,
	}, database
}

<<<<<<< ours
||||||| base
func bareIssue(t *testing.T, handler http.Handler, database *store.Store, deps Deps) string {
	t.Helper()
	bare := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BATCH", "title": "Nothing to read",
	}, "alice")
	if bare.Code != http.StatusCreated {
		t.Fatalf("create the bare issue: status=%d body=%s", bare.Code, bare.Body.String())
	}
	bareKey := decodeBody[model.Issue](t, bare).Key
	if err := deps.Docs.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the documents: %v", err)
	}
	for _, statement := range []string{
		`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from doc_updates where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from artifacts where issue_key = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, bareKey); err != nil {
			t.Fatalf("take the bare issue's artifacts out (%s): %v", statement, err)
		}
	}
	return bareKey
}

// The issue read costs two round trips, and one for an issue with nothing the second batch is
// for, where the sequential loaders spent a statement on each part of the answer. Neither counts
// the sight gate's resolve of the caller's viewer (withoutViewerResolve).
func TestIssueReadCostsTwoRoundTrips(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, deps := newTestServer(t, options)
	fixture := buildFullIssueRead(t, handler)

	response := countedIssueRead(t, handler, fixture.key)
	trips, batched := counter.takeBatched()
	trips = withoutViewerResolve(t, trips)
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if len(trips) != 2 {
		t.Fatalf("the read made %d round trips, want 2: %v", len(trips), trips)
	}
	steps, versions := slices.Index(batched, issueGatedStepsStatement), slices.Index(batched, artifactVersionsStatement)
	if steps < 0 || versions < 0 || steps >= versions {
		t.Errorf("the project steps must be batched before the artifact details: %v", issueReadStatementNames(batched))
	}

	bareKey := bareIssue(t, handler, database, deps)
	bareRead := countedIssueRead(t, handler, bareKey)
	bareTrips := withoutViewerResolve(t, counter.take())
	if bareRead.Code != http.StatusOK {
		t.Fatalf("read the bare issue: status=%d body=%s", bareRead.Code, bareRead.Body.String())
	}
	if len(bareTrips) != 1 {
		t.Fatalf("the bare issue's read made %d round trips, want 1: %v", len(bareTrips), bareTrips)
	}
}

=======
func bareIssue(t *testing.T, handler http.Handler, database *store.Store, deps Deps) string {
	t.Helper()
	bare := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "BATCH", "title": "Nothing to read",
	}, "alice")
	if bare.Code != http.StatusCreated {
		t.Fatalf("create the bare issue: status=%d body=%s", bare.Code, bare.Body.String())
	}
	bareKey := decodeBody[model.Issue](t, bare).Key
	if err := deps.Docs.Quiesce(context.Background()); err != nil {
		t.Fatalf("quiesce the documents: %v", err)
	}
	for _, statement := range []string{
		`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from doc_updates where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from artifacts where issue_key = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, bareKey); err != nil {
			t.Fatalf("take the bare issue's artifacts out (%s): %v", statement, err)
		}
	}
	return bareKey
}

// If this test fails because it is brittle, delete it.
func TestIssueReadCostsTwoRoundTrips(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, deps := newTestServer(t, options)
	fixture := buildFullIssueRead(t, handler)

	response := countedIssueRead(t, handler, fixture.key)
	trips, batched := counter.takeBatched()
	trips = withoutViewerResolve(t, trips)
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if len(trips) != 2 {
		t.Fatalf("the read made %d round trips, want 2: %v", len(trips), trips)
	}
	steps, versions := slices.Index(batched, issueGatedStepsStatement), slices.Index(batched, artifactVersionsStatement)
	if steps < 0 || versions < 0 || steps >= versions {
		t.Errorf("the project steps must be batched before the artifact details: %v", issueReadStatementNames(batched))
	}

	bareKey := bareIssue(t, handler, database, deps)
	bareRead := countedIssueRead(t, handler, bareKey)
	bareTrips := withoutViewerResolve(t, counter.take())
	if bareRead.Code != http.StatusOK {
		t.Fatalf("read the bare issue: status=%d body=%s", bareRead.Code, bareRead.Body.String())
	}
	if len(bareTrips) != 1 {
		t.Fatalf("the bare issue's read made %d round trips, want 1: %v", len(bareTrips), bareTrips)
	}
}

>>>>>>> theirs
func issueRowReadPath(key string) string {
	return "/api/v2/issues/" + key + "?exclude=artifacts"
}

func issueReadStatementNames(statements []string) []string {
	known := map[string]string{
		issueRowStatement:           "issueRowStatement",
		issueExternalLinksStatement: "issueExternalLinksStatement",
		issueArtifactsStatement:     "issueArtifactsStatement",
		issueBlocksStatement:        "issueBlocksStatement",
		issueGatedStepsStatement:    "issueGatedStepsStatement",
		issueChildrenStatement:      "issueChildrenStatement",
		artifactVersionsStatement:   "artifactVersionsStatement",
		issueCommentCountStatement:  "issueCommentCountStatement",
	}
	names := make([]string, len(statements))
	for index, statement := range statements {
		name, held := known[statement]
		if !held {
			name = strings.Join(strings.Fields(statement), " ")
			if len(name) > 80 {
				name = name[:80] + "..."
			}
		}
		names[index] = name
	}
	return names
}

func isViewerResolve(statement string) bool {
	return statement == access.VisibleProjectsSQL
}

func withoutViewerResolve(t *testing.T, statements []string) []string {
	t.Helper()
	resolves := 0
	for _, statement := range statements {
		if isViewerResolve(statement) {
			resolves++
		}
	}
	if resolves != 1 {
		t.Fatalf("the request resolved its caller's viewer %d times, want the sight gate's once:\n%s",
			resolves, strings.Join(roundTripLines(statements), "\n"))
	}
	return slices.DeleteFunc(slices.Clone(statements), isViewerResolve)
}

func TestTheIssueRowReadAnswersTheRowAndRunsNoOtherStatement(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, _ := tracedIssueReadOptions(t, counter)
	rig := newBrokerTokenRigOn(t, options)
	fixture := buildFullIssueRead(t, rig.handler)
	target := issueRowReadPath(fixture.key)

	response := countedGet(t, rig.handler, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}

	row := decodeBody[map[string]json.RawMessage](t, response)
	issue, err := directServer(rig.deps).loadIssue(context.Background(), rig.deps.Store.Pool, fixture.key)
	if err != nil {
		t.Fatalf("load %s as PATCH's answer reads it: %v", fixture.key, err)
	}
	loaded := httptest.NewRecorder()
	WriteJSON(loaded, http.StatusOK, issue)
	want := decodeBody[map[string]json.RawMessage](t, loaded)
	for _, member := range slices.Sorted(maps.Keys(want)) {
		if got, held := row[member]; !held || !bytes.Equal(got, want[member]) {
			t.Errorf("the row read's %s is %s (held %t), the issue loadIssue reads holds %s", member, got, held, want[member])
		}
	}
	for _, member := range slices.Sorted(maps.Keys(row)) {
		if _, held := want[member]; !held {
			t.Errorf("the row read carries %s, which the issue loadIssue reads does not: %s", member, row[member])
		}
	}
	for _, member := range []string{
		"artifacts", "open_asks", "children", "comment_count", "blocks", "progress", "design_gates",
		"referenced_by_count", "reach", "legion", "pull_request", "approval_gate",
	} {
		if value, held := row[member]; held {
			t.Errorf("the row read carries %s, a member of the issue's detail: %s", member, value)
		}
	}
	detailRead := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+fixture.key, nil, "alice")
	if detailRead.Code != http.StatusOK {
		t.Fatalf("read the detail of %s: status=%d body=%s", fixture.key, detailRead.Code, detailRead.Body.String())
	}
	detail := decodeBody[map[string]json.RawMessage](t, detailRead)
	for _, member := range slices.Sorted(maps.Keys(row)) {
		if got, held := detail[member]; !held || !bytes.Equal(got, row[member]) {
			t.Errorf("the row read's %s is %s, the detail's is %s (held %t)", member, row[member], got, held)
		}
	}

	if bearer := sessionRequest(t, rig.handler, http.MethodGet, target, nil); bearer.Code != http.StatusOK || bearer.Body.String() != response.Body.String() {
		t.Errorf("an agent's bearer reads %s: status=%d body=%s; want 200 and what alice read, %s",
			target, bearer.Code, bearer.Body.String(), response.Body.String())
	}
	caller := newBrokerCaller(t)
	const daemonToken = "the-legion-daemons-token"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	if brokered := rig.serve(caller.presenting(t, http.MethodGet, target, daemonToken, nil)); brokered.Code != http.StatusOK || brokered.Body.String() != response.Body.String() {
		t.Errorf("the Legion daemon's broker-issued token reads %s: status=%d body=%s; want 200 and what alice read, %s",
			target, brokered.Code, brokered.Body.String(), response.Body.String())
	}

	missing := dispatchRequest(t, rig.handler, http.MethodGet, issueRowReadPath("NOPE-1"), nil, "alice")
	if code, _ := refusalOf(t, missing); missing.Code != http.StatusNotFound || code != apicode.IssueNotFound.Name() {
		t.Errorf("read %s: status=%d body=%s, want 404 %s", issueRowReadPath("NOPE-1"), missing.Code, missing.Body.String(), apicode.IssueNotFound.Name())
	}
}

<<<<<<< ours
// A key no issue carries answers what it always has: the issue row's callback records the missing
// row, and the read answers that row's pgx.ErrNoRows once its batch has closed.
||||||| base
// The issue read with no exclude answers what it always has, as every other read of Dispatch
// does: the issue's artifacts, each as GET /api/v2/issues/{key}/artifacts lists it and read by the
// issue's artifact statement, and [] for an issue that holds none, never an absent member.
func TestTheIssueReadWithoutExcludeKeepsItsArtifacts(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, deps := newTestServer(t, options)
	fixture := buildFullIssueRead(t, handler)
	target := "/api/v2/issues/" + fixture.key

	response := countedGet(t, handler, target)
	_, batched := counter.takeBatched()
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if !slices.Contains(batched, issueArtifactsStatement) {
		t.Errorf("read %s ran no artifact statement: %v", target, issueReadStatementNames(batched))
	}
	listed := dispatchRequest(t, handler, http.MethodGet, target+"/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list the artifacts of %s: status=%d body=%s", fixture.key, listed.Code, listed.Body.String())
	}
	read := decodeBody[struct {
		Artifacts []json.RawMessage `json:"artifacts"`
	}](t, response)
	page := decodeBody[struct {
		Items json.RawMessage `json:"items"`
	}](t, listed)
	if len(read.Artifacts) != 4 {
		t.Fatalf("read %s answered %d artifacts, want the spec, two documents and the file: %s", target, len(read.Artifacts), response.Body.String())
	}
	if artifacts, err := json.Marshal(read.Artifacts); err != nil || !jsonEqual(t, artifacts, string(page.Items)) {
		t.Errorf("read %s answered the artifacts %s (%v), want the items its artifact list answers, %s", target, artifacts, err, page.Items)
	}

	bareKey := bareIssue(t, handler, database, deps)
	bare := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+bareKey, nil, "alice")
	if bare.Code != http.StatusOK {
		t.Fatalf("read the bare issue %s: status=%d body=%s", bareKey, bare.Code, bare.Body.String())
	}
	if artifacts, held := decodeBody[map[string]json.RawMessage](t, bare)["artifacts"]; !held || string(artifacts) != "[]" {
		t.Errorf("the read of %s, which holds no artifact, answered artifacts %s (held %t), want []", bareKey, artifacts, held)
	}
}

// A key no issue carries answers what it always has: the issue row's callback records the missing
// row, and the read answers that row's pgx.ErrNoRows once its batch has closed.
=======
func TestIssueReadDocumentsOnlyLeavesFilesAndImagesOut(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	fixture := buildFullIssueRead(t, handler)
	uploadIssueDocument(t, handler, fixture.key, "Design notes.md", "# Design\n\nThird.\n")
	uploadIssueDocument(t, handler, fixture.key, "Design notes.md", "# Design\n\nFourth.\n")
	path := "/api/v1/issues/" + fixture.key
	all := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if all.Code != http.StatusOK || len(decodeBody[issueDetail](t, all).Artifacts) != 4 {
		t.Fatalf("control: default issue read must include the three documents and file: %d %s", all.Code, all.Body)
	}
	narrow := dispatchRequest(t, handler, http.MethodGet, path+"?artifacts=documents&versions=latest", nil, "alice")
	if narrow.Code != http.StatusOK {
		t.Fatalf("read documents and latest versions: %d %s", narrow.Code, narrow.Body)
	}
	got := decodeBody[issueDetail](t, narrow)
	if len(got.Artifacts) != 3 || got.ArtifactCount == nil || *got.ArtifactCount != 4 {
		t.Fatalf("want three documents, count of four artifacts; got %s", narrow.Body)
	}
	for i, artifact := range got.Artifacts {
		wantCount := []int{1, 4, 2}[i]
		wantVersions := [][]int{{1}, {2, 4}, {2}}[i]
		assertIssueVersionRows(t, artifact, wantCount, wantVersions)
		if artifact.Kind != "doc" {
			t.Errorf("artifact %s is a %q, not a document", artifact.Slug, artifact.Kind)
		}
	}
	if approved := got.Artifacts[1].Approval; approved == nil || approved.Version == nil || *approved.Version != 2 {
		t.Errorf("approved version 2 was lost: %+v", approved)
	}
	if narrow.Body.Len() >= all.Body.Len() {
		t.Errorf("narrow answer has %d bytes; default has %d", narrow.Body.Len(), all.Body.Len())
	}
}

func TestArtifactListLatestVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	fixture := buildFullIssueRead(t, handler)
	target := "/api/v1/issues/" + fixture.key + "/artifacts?versions=latest"
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", target, response.Code, response.Body)
	}
	artifacts := decodeBody[[]artifactRead](t, response)
	if len(artifacts) != 4 {
		t.Fatalf("want four artifacts including the file; got %d", len(artifacts))
	}
	for i, artifact := range artifacts {
		want := []int{1, 2, 2, 1}[i]
		assertIssueVersionRows(t, artifact, want, []int{want})
	}
}

func TestIssueReadShapeRefusesUnknownValues(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, query := range []string{"artifacts=", "artifacts=files", "versions=all", "versions=latest&versions=latest"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1?"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", query, response.Code, response.Body)
		}
	}
}

func TestIssueReadLatestSendsNoStatementPerVersion(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, _ := newTestServer(t, options)
	createReferenceAPIProject(t, handler, "HISTORY")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "HISTORY", "title": "Long version history", "spec": "# Spec\n\nOriginal.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", created.Code, created.Body)
	}
	issue := decodeBody[model.Issue](t, created)
	id := issue.PrimaryArtifactID
	path := "/api/v1/issues/" + issue.Key
	var firstTrips, firstBatch []string
	for _, total := range []int{10, 1000} {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into artifact_versions (artifact_id, number, markdown)
			select $1::uuid, n, '# Spec' from generate_series(2, $2) n
			on conflict (artifact_id, number) do nothing
		`, id, total); err != nil {
			t.Fatalf("seed %d versions: %v", total, err)
		}
		control := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if all := decodeBody[issueDetail](t, control).Artifacts; len(all) != 1 || len(all[0].Versions) != total {
			t.Fatalf("control: default read did not find the %d seeded versions", total)
		}
		response := countedGet(t, handler, path+"?versions=latest")
		if response.Code != http.StatusOK {
			t.Fatalf("read %d versions: %d %s", total, response.Code, response.Body)
		}
		artifacts := decodeBody[issueDetail](t, response).Artifacts
		if len(artifacts) != 1 {
			t.Fatalf("want the spec, got %d artifacts", len(artifacts))
		}
		assertIssueVersionRows(t, artifacts[0], total, []int{total})
		trips, batched := counter.takeBatched()
		if !slices.Contains(batched, latestArtifactVersionsStatement) || slices.Contains(batched, artifactVersionsStatement) {
			t.Fatalf("the read sent the wrong statement for %d versions: %v", total, issueReadStatementNames(batched))
		}
		if total == 10 {
			firstTrips, firstBatch = trips, batched
		} else if !slices.Equal(trips, firstTrips) || !slices.Equal(batched, firstBatch) {
			t.Errorf("reading 1000 versions sent different statements from reading 10")
		}
	}
}

func assertIssueVersionRows(t *testing.T, artifact artifactRead, wantCount int, wantVersions []int) {
	t.Helper()
	var numbers []int
	for _, version := range artifact.Versions {
		numbers = append(numbers, version.Number)
	}
	if artifact.VersionCount == nil || *artifact.VersionCount != wantCount || !slices.Equal(numbers, wantVersions) {
		t.Errorf("%s: want version count %d and rows %v; got %v and count %v", artifact.Slug, wantCount, wantVersions, numbers, artifact.VersionCount)
	}
}

func TestTheIssueReadWithoutExcludeKeepsItsArtifacts(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, deps := newTestServer(t, options)
	fixture := buildFullIssueRead(t, handler)
	target := "/api/v2/issues/" + fixture.key

	response := countedGet(t, handler, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	listed := dispatchRequest(t, handler, http.MethodGet, target+"/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list the artifacts of %s: status=%d body=%s", fixture.key, listed.Code, listed.Body.String())
	}
	read := decodeBody[struct {
		Artifacts []json.RawMessage `json:"artifacts"`
	}](t, response)
	page := decodeBody[struct {
		Items json.RawMessage `json:"items"`
	}](t, listed)
	if len(read.Artifacts) != 4 {
		t.Fatalf("read %s answered %d artifacts, want the spec, two documents and the file: %s", target, len(read.Artifacts), response.Body.String())
	}
	if artifacts, err := json.Marshal(read.Artifacts); err != nil || !jsonEqual(t, artifacts, string(page.Items)) {
		t.Errorf("read %s answered the artifacts %s (%v), want the items its artifact list answers, %s", target, artifacts, err, page.Items)
	}

	bareKey := bareIssue(t, handler, database, deps)
	bare := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+bareKey, nil, "alice")
	if bare.Code != http.StatusOK {
		t.Fatalf("read the bare issue %s: status=%d body=%s", bareKey, bare.Code, bare.Body.String())
	}
	if artifacts, held := decodeBody[map[string]json.RawMessage](t, bare)["artifacts"]; !held || string(artifacts) != "[]" {
		t.Errorf("the read of %s, which holds no artifact, answered artifacts %s (held %t), want []", bareKey, artifacts, held)
	}
}

>>>>>>> theirs
func TestBatchedIssueReadStillAnswersAMissingKey(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, "alice")
	if response.Code != http.StatusNotFound {
		t.Fatalf("read a missing issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); body != `{"code":"NOT_FOUND","error":"not found"}`+"\n" {
		t.Fatalf("read a missing issue: body=%s", body)
	}
}

// If this test fails because it is brittle, delete it.
func TestMissingIssueReadKeepsTheConnectionsPreparedStatements(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	fixture := buildFullIssueRead(t, handler)
	deps.Store = storetest.SingleConnection(t, database)
	served := directServer(deps)
	ctx := context.Background()

	if _, err := served.readIssue(ctx, model.Actor{}, fixture.key, false, everyIssueReadPart); err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	prepared := preparedStatementNames(t, deps.Store)
	if len(prepared) == 0 {
		t.Fatal("the read prepared no statement, so a deallocation would not show here")
	}

	if _, err := served.readIssue(ctx, model.Actor{}, "NOPE-1", false, everyIssueReadPart); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read a missing issue: %v, want pgx.ErrNoRows", err)
	}
	after := preparedStatementNames(t, deps.Store)
	for _, name := range prepared {
		if !slices.Contains(after, name) {
			t.Fatalf("the missing key's read left %s deallocated: %v are prepared, %v were", name, after, prepared)
		}
	}
	if _, err := served.readIssue(ctx, model.Actor{}, fixture.key, false, everyIssueReadPart); err != nil {
		t.Fatalf("read the issue after the missing key: %v", err)
	}
	if again := preparedStatementNames(t, deps.Store); len(again) != len(after) {
		t.Fatalf("the read after the missing key prepared statements again: %v, where %v were prepared", again, after)
	}
}

func preparedStatementNames(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select name from pg_prepared_statements order by name`)
	if err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the connection's prepared statements: %v", err)
	}
	return names
}

// If this test fails because it is brittle, delete it.
func TestIssueDetailWritesThePullRequestBeforeTheArtifacts(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(issueDetail{PullRequest: &issuePullRequest{Repo: "acme/widgets", Number: 7}, Artifacts: []artifactRead{}})
	if err != nil {
		t.Fatalf("encode an issue's read: %v", err)
	}
	pull, artifacts := bytes.Index(b, []byte(`"pull_request":`)), bytes.Index(b, []byte(`"artifacts":`))
	if pull < 0 || artifacts < 0 || pull > artifacts {
		t.Fatalf("pull_request at byte %d and artifacts at byte %d of %s; want both, the pull request first", pull, artifacts, b)
	}
}
