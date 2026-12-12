package rankwindowgithub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func send(t *testing.T, g *GitHub, method, path, body string) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	g.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
	if response.Code < 200 || response.Code >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestExternalFactsIncludeTheStackAndCompleteReviewHistory(t *testing.T) {
	t.Parallel()
	g := New("acme/widgets", "base-sha", t.Errorf)
	approved := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	pull := Pull{Number: 2, Head: "upper-sha", HeadRef: "legion/BRAVO-1", BaseRef: "legion/ALPHA-1",
		Title: "BRAVO-1: upper layer", Stack: &Stack{Number: 7, Trunk: "main"}, ApprovedAt: approved}
	g.Put(pull)
	answer := send(t, g, http.MethodPost, "/graphql", `{"query":"pullRequests(states:OPEN)","variables":{"owner":"acme","name":"widgets"}}`)
	repository := answer["data"].(map[string]any)["repository"].(map[string]any)
	nodes := repository["pullRequests"].(map[string]any)["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("pull nodes = %v", nodes)
	}
	node := nodes[0].(map[string]any)
	if node["headRefOid"] != pull.Head || node["baseRefName"] != pull.BaseRef ||
		!reflect.DeepEqual(node["stack"], map[string]any{"number": float64(7), "baseRefName": "main"}) {
		t.Fatalf("stack facts = %+v", node)
	}
	reviews := node["reviews"].(map[string]any)["nodes"].([]any)
	if len(reviews) != 1 || reviews[0].(map[string]any)["authorCanPushToRepository"] != true {
		t.Fatalf("approval history = %+v", reviews)
	}
	pull.ChangesRequestedAt = approved.Add(time.Minute)
	g.Put(pull)
	answer = send(t, g, http.MethodPost, "/graphql", `{"query":"direct","variables":{"owner":"acme","name":"widgets","n0":2}}`)
	node = answer["data"].(map[string]any)["repository"].(map[string]any)["p0"].(map[string]any)
	if history := node["reviews"].(map[string]any)["nodes"].([]any); len(history) != 2 {
		t.Fatalf("changed review history = %+v", history)
	}
	opinion := node["latestOpinionatedReviews"].(map[string]any)["nodes"].([]any)[0].(map[string]any)
	if opinion["state"] != "CHANGES_REQUESTED" || opinion["submittedAt"] != pull.ChangesRequestedAt.Format(time.RFC3339Nano) {
		t.Fatalf("latest review = %+v", opinion)
	}
	rest := send(t, g, http.MethodGet, "/repos/acme/widgets/pulls/2", "")
	if rest["title"] != pull.Title || rest["head"].(map[string]any)["ref"] != pull.HeadRef {
		t.Fatalf("attribution facts = %+v", rest)
	}
}

func TestOnlyActualCheckRunWritesBecomeObservedVerdicts(t *testing.T) {
	t.Parallel()
	g := New("acme/widgets", "base-sha", t.Errorf)
	if run, posted := g.Latest("lower-sha"); posted || run != (CheckRun{}) {
		t.Fatalf("a fixture with no evaluator write returned a verdict: %+v, %t", run, posted)
	}
	created := send(t, g, http.MethodPost, "/repos/acme/widgets/check-runs", `{"name":"merge-window","head_sha":"lower-sha","status":"completed","conclusion":"failure","completed_at":"2026-12-08T12:00:00Z","output":{"title":"Held by #2","summary":"first"}}`)
	id := int64(created["id"].(float64))
	if run, posted := g.Latest("lower-sha"); !posted || run.ID != id || run.Title != "Held by #2" || run.Conclusion != "failure" {
		t.Fatalf("observed evaluator write = %+v, %t", run, posted)
	}
	send(t, g, http.MethodPatch, "/repos/acme/widgets/check-runs/1001", `{"output":{"title":"patched title","summary":"patched summary"}}`)
	if run, _ := g.Latest("lower-sha"); run.Title != "patched title" || run.Summary != "patched summary" {
		t.Fatalf("patch readback = %+v", run)
	}
	mark := g.Count()
	// Created later but completed earlier: GitHub's filter=latest is by completion, not create id.
	send(t, g, http.MethodPost, "/repos/acme/widgets/check-runs", `{"name":"merge-window","head_sha":"lower-sha","status":"completed","conclusion":"success","completed_at":"2026-12-08T11:00:00Z","output":{"title":"older completion"}}`)
	latest := send(t, g, http.MethodGet, "/repos/acme/widgets/commits/lower-sha/check-runs?filter=latest", "")
	if runs := latest["check_runs"].([]any); len(runs) != 1 || int64(runs[0].(map[string]any)["id"].(float64)) != id {
		t.Fatalf("GitHub latest completion = %+v", latest)
	}
	if len(g.Created("lower-sha")) != 2 || len(g.Since(mark)) != 1 {
		t.Fatalf("created = %+v, since %d = %+v", g.Created("lower-sha"), mark, g.Since(mark))
	}
	wantCompletion := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if got := g.CompletedAt("not-this-head", "lower-sha"); !got.Equal(wantCompletion) {
		t.Fatalf("latest matching completion = %s, want %s", got, wantCompletion)
	}
	if got := g.CompletedAt("not-this-head"); !got.IsZero() {
		t.Fatalf("an unposted head has completion %s", got)
	}
	copy := g.Since(0)
	copy[0].Title = "not the stored title"
	if run := g.Created("lower-sha")[0]; run.Title != "patched title" {
		t.Fatalf("a caller mutated stored runs: %+v", run)
	}
}

func TestEachRepositoryKeepsItsOwnFactsAndCheckRuns(t *testing.T) {
	t.Parallel()
	g := New("acme/widgets", "widgets-main", t.Errorf)
	other := New("acme/gadgets", "gadgets-main", t.Errorf)
	g.Add(other)
	other.Put(Pull{Number: 2, Head: "gadgets-upper", HeadRef: "legion/BRAVO-1", BaseRef: "main", ApprovedAt: time.Now().UTC()})
	if !reflect.DeepEqual(g.Repositories(), []string{"acme/widgets", "acme/gadgets"}) {
		t.Fatalf("repositories = %v", g.Repositories())
	}
	rest := send(t, g, http.MethodGet, "/repos/acme/gadgets/pulls/2", "")
	if rest["head"].(map[string]any)["sha"] != "gadgets-upper" {
		t.Fatalf("second repo REST = %+v", rest)
	}
	answer := send(t, g, http.MethodPost, "/graphql", `{"query":"mergeQueue","variables":{"owner":"acme","name":"gadgets"}}`)
	repo := answer["data"].(map[string]any)["repository"].(map[string]any)
	if repo["nameWithOwner"] != "acme/gadgets" || repo["defaultBranchRef"].(map[string]any)["target"].(map[string]any)["oid"] != "gadgets-main" {
		t.Fatalf("second repo GraphQL = %+v", repo)
	}
	send(t, g, http.MethodPost, "/repos/acme/gadgets/check-runs", `{"name":"merge-window","head_sha":"gadgets-upper","conclusion":"success"}`)
	if g.Count() != 0 || other.Count() != 1 {
		t.Fatalf("run counts = %d and %d", g.Count(), other.Count())
	}
	grant := send(t, g, http.MethodPost, "/app/installations/1/access_tokens", `{"repository_ids":[1,2],"permissions":{"checks":"write"}}`)
	if len(grant["repositories"].([]any)) != 2 || grant["token"] != "ghs_delivery_rank_window_checks" {
		t.Fatalf("installation scope = %+v", grant)
	}
	response := httptest.NewRecorder()
	g.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/unserved", nil))
	if response.Code != http.StatusNotFound || !reflect.DeepEqual(g.Unserved(), []string{"GET /unserved"}) {
		t.Fatalf("unserved = %d, %v", response.Code, g.Unserved())
	}
}
