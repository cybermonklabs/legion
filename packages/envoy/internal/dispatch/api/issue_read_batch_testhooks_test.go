//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countedIssueRead reads the issue through the handler on a request a roundTrips counts.
func countedIssueRead(t *testing.T, handler http.Handler, key string) *httptest.ResponseRecorder {
	t.Helper()
	return countedGet(t, handler, "/api/v1/issues/"+key)
}

// bareIssue files an issue in buildFullIssueRead's project and takes its artifacts out, so it
// holds nothing the issue read's second batch is for, and returns its key. Every issue is created
// with its empty spec, and the route that removes a document is not one the API serves, so the
// artifacts are taken out from under it - once the document service has closed its rooms, so
// nothing settles what is no longer there. The delete runs on database, outside any count.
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
