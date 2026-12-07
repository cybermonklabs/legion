// issue_create_self_reference_test.go holds what a new issue's spec stores and counts when it
// cites the issue being created. With the create's index deferral off, the create plans the
// spec's references in its read phase, while the issues row and the spec's artifacts row are
// queued for its write phase (INFRA-636), so what the plan reads of those two rows it reads from
// what the transaction has queued. With it on, the spec's settlement after the commit stores and
// reports those references, and issue.created names none of them.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdIssueReferences is the targets the issue.created event of key names as moved
// (model.ReferencesChangedKey).
func createdIssueReferences(t *testing.T, database *store.Store, key string) []model.ChangedReference {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where issue_key = $1 and type = 'issue.created'
	`, key).Scan(&payload); err != nil {
		t.Fatalf("read the issue.created event of %s: %v", key, err)
	}
	var named struct {
		References []model.ChangedReference `json:"references_changed"`
	}
	if err := json.Unmarshal(payload, &named); err != nil {
		t.Fatalf("decode the issue.created payload of %s: %v", key, err)
	}
	return named.References
}

// namesReference reports whether the event named the target of kind kind with id id.
func namesReference(references []model.ChangedReference, kind, id string) bool {
	for _, reference := range references {
		if reference.Kind == kind && reference.ID == id {
			return true
		}
	}
	return false
}

// A spec written at issue creation can cite the issue it opens: its key bare, and its own
// document's address. Both name rows this very transaction writes, so the edge the bare key
// stores and the targets the issue.created event names are read from what it has queued.
func TestIssueCreateSpecCitingTheIssueItOpensStoresAndCountsIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "An issue citing itself",
		"spec": "Tracked by TEST-1, specified in dispatch://TEST-1/spec.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	if issue.Key != "TEST-1" {
		t.Fatalf("created issue key = %q, want TEST-1", issue.Key)
	}

	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, issue.PrimaryArtifactID, issue.Key).Scan(&edges); err != nil {
		t.Fatalf("count the spec's edges to its own issue: %v", err)
	}
	if edges != 1 {
		t.Errorf("the spec's edges to its own issue %s = %d, want 1", issue.Key, edges)
	}
	references := createdIssueReferences(t, database, issue.Key)
	if !namesReference(references, "issue", issue.Key) {
		t.Errorf("the issue.created event names %v, want the issue %s among them", references, issue.Key)
	}
	if !namesReference(references, "artifact", issue.PrimaryArtifactID) {
		t.Errorf("the issue.created event names %v, want the spec %s among them", references, issue.PrimaryArtifactID)
	}
}

// With the create's index deferral on, a spec can cite its own issue by key and its own document
// by address: its settlement stores both edges and names both targets, and issue.created none.
func TestADeferredCreatesSpecCitingTheIssueItOpensIsStoredAndCountedByItsSettlement(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{createIndexDeferral: true})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "An issue citing itself",
		"spec": "Tracked by TEST-1, specified in dispatch://TEST-1/spec.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	if issue.Key != "TEST-1" {
		t.Fatalf("created issue key = %q, want TEST-1", issue.Key)
	}
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))

	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, issue.PrimaryArtifactID, issue.Key).Scan(&edges); err != nil {
		t.Fatalf("count the spec's edges to its own issue: %v", err)
	}
	if edges != 1 {
		t.Errorf("the spec's edges to its own issue %s = %d, want 1", issue.Key, edges)
	}
	if got := createdIssueReferences(t, database, issue.Key); len(got) != 0 {
		t.Errorf("issue.created named spec references: %v", got)
	}
	references := createdSpecEventTargets(t, database, model.Issue{Key: issue.Key, PrimaryArtifactID: issue.PrimaryArtifactID})
	if len(references) != 2 || !namesReference(references, "issue", issue.Key) || !namesReference(references, "artifact", issue.PrimaryArtifactID) {
		t.Errorf("settlement references = %v; want issue %s and artifact %s", references, issue.Key, issue.PrimaryArtifactID)
	}
}

// With the create's index deferral on, the citing create starts before the predecessor commits.
// Its settlement must see both targets.
func TestIssueCreateSpecCitesTheIssueThatCommitsAheadOfIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{createIndexDeferral: true})
	const project = "CITING"
	createAdviceProject(t, handler, project)
	ctx := testwait.Context(t)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := rankorder.Lock(ctx, gate, rankorder.Board(project)); err != nil {
		t.Fatal(err)
	}
	start := func(title, spec string) <-chan *httptest.ResponseRecorder {
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			result <- sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": title, "spec": spec, "force": true, "actor": sessionActor(),
			})
		}()
		return result
	}
	first := start("Name the renderer", "This is the renderer.\n")
	storetest.WaitForLockWaiters(t, gate, 1)
	second := start("Render the invoice", "See CITING-1 and dispatch://CITING-1/spec.\n")
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireCreated := func(response *httptest.ResponseRecorder) model.Issue {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	target := requireCreated(testwait.Receive(t, "the predecessor create", first))
	citing := requireCreated(testwait.Receive(t, "the citing create", second))
	if target.Key != "CITING-1" || citing.Key != "CITING-2" {
		t.Fatalf("issue keys = %s, %s; want CITING-1, CITING-2", target.Key, citing.Key)
	}
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	var bare bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from refs
			where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2)
	`, citing.PrimaryArtifactID, target.Key).Scan(&bare); err != nil || !bare {
		t.Fatalf("the citing spec's bare edge to %s = %t, err = %v", target.Key, bare, err)
	}
	if got := createdIssueReferences(t, database, citing.Key); len(got) != 0 {
		t.Errorf("issue.created named spec references: %v", got)
	}
	references := createdSpecEventTargets(t, database, citing)
	if len(references) != 2 || !namesReference(references, "issue", target.Key) || !namesReference(references, "artifact", target.PrimaryArtifactID) {
		t.Fatalf("settlement references = %v; want issue %s and artifact %s", references, target.Key, target.PrimaryArtifactID)
	}
}
