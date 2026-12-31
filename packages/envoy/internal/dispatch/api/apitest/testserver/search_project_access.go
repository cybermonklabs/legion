//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ProjectAccessFixture struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	answerer *ScriptedAnswerer
	Cut      asof.Cut
	Items    map[string][]string
	token    string
}

func SeedProjectAccess(t *testing.T, vault bool) ProjectAccessFixture {
	return SeedProjectAccessWithAnswerer(t, vault, nil)
}

func SeedProjectAccessWithAnswerer(t *testing.T, vault bool, custom core.Answerer) ProjectAccessFixture {
	t.Helper()
	return seedProjectAccess(t, vault, custom, nil)
}

func SeedTracedProjectAccess(t *testing.T, vault bool, tracer pgx.QueryTracer) ProjectAccessFixture {
	t.Helper()
	return seedProjectAccess(t, vault, nil, tracer)
}

func seedProjectAccess(t *testing.T, vault bool, custom core.Answerer, tracer pgx.QueryTracer) ProjectAccessFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}}
	answerer := &ScriptedAnswerer{Searches: map[string][]string{apitest.ProjectAccessQuestion: {apitest.ProjectAccessWord}}}
	var answering core.Answerer = answerer
	if custom != nil {
		answering = custom
	}
	options := TestServerOptions{
		Embedder: embedder, Answerer: answering, SlotWait: apitest.PastTheRun, RelatedBound: apitest.MeaningVerdictBound(t),
	}
	if tracer != nil {
		options.Store = storetest.OpenTraced(t, tracer)
		options.LeavesOwedSettlements = true
	}
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	(*api.ServerSearchBoundForTest(served)) = apitest.PastTheRun
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	fixture := ProjectAccessFixture{Handler: handler, Database: database, Served: served, answerer: answerer,
		Items: map[string][]string{}}
	projects := []string{"OPEN"}
	if vault {
		projects = append(projects, "VAULT")
	}
	axis := 2
	near := func() []float32 {
		axis++
		return apitest.AngledVector(0.9, axis)
	}
	type window struct{ kind, owner string }
	var windows []window
	for _, project := range projects {
		title, spec := "The "+apitest.ProjectAccessWord+" survey", "Notes on the "+apitest.ProjectAccessWord+" survey."
		issue := apitest.CreateInteractionIssue(t, handler, project, title, spec)
		embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = near()
		ask := apitest.CreateSearchAsk(t, handler, issue.Key, "Where is the "+apitest.ProjectAccessWord+" kept?", "North shed", "South shed")
		apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": "In the " + apitest.ProjectAccessWord + " shed."})
		message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The " + apitest.ProjectAccessWord + " arrived."}, "alice")
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "A note on the " + apitest.ProjectAccessWord + "."}, "alice")
		document := CreateProjectDocument(t, handler, project, "Handbook", "# Handbook\n\nThe "+apitest.ProjectAccessWord+" handbook.\n")
		documentComment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
			map[string]any{"body": "On the " + apitest.ProjectAccessWord + " handbook."}, "alice")
		if documentComment.Code != http.StatusCreated {
			t.Fatalf("comment on %s's handbook: status=%d body=%s", project, documentComment.Code, documentComment.Body.String())
		}
		documentAsk := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
			map[string]any{"question": "Is the " + apitest.ProjectAccessWord + " handbook current?"}, "alice")
		if documentAsk.Code != http.StatusCreated {
			t.Fatalf("ask on %s's handbook: status=%d body=%s", project, documentAsk.Code, documentAsk.Body.String())
		}
		documentCommentID := apitest.DecodeBody[model.Comment](t, documentComment).ID
		documentAskID := apitest.DecodeBody[model.Ask](t, documentAsk).ID
		fixture.Items[project] = []string{
			"issue " + issue.Key, "document " + issue.PrimaryArtifactID, "ask " + ask, "message " + message.ID,
			"comment " + comment.ID, "document " + document.ID, "comment " + documentCommentID, "ask " + documentAskID,
		}
		windows = append(windows, window{"ask_part", "ask/" + ask}, window{"message_block", "message/" + message.ID},
			window{"comment_block", "comment/" + comment.ID}, window{"comment_block", "comment/" + documentCommentID},
			window{"ask_part", "ask/" + documentAskID}, window{"document_block", issue.PrimaryArtifactID},
			window{"document_block", document.ID})
	}
	WindowOwedOwners(t, deps)
	for _, window := range windows {
		apitest.EmbedWindowsAs(t, database, embedder, window.kind, window.owner, near())
	}
	apitest.ProcessAllPending(t, database, embedder)
	SeedMember(t, database, deps, "bob", "full", "")
	if vault {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the access writes: %v", err)
		}
		defer tx.Rollback(ctx)
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
			t.Fatalf("give VAULT to alice: %v", err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
			t.Fatalf("make VAULT private: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the access writes: %v", err)
		}
	}
	fixture.token = apitest.MintPersonalToken(t, handler, "alice", "reader", nil).Token
	AwaitBackgroundWrites(t, served)
	SafeHorizon(t, served)
	fixture.Cut = apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, fixture.Cut)
	if vault {
		apitest.SeedVaultWalkCrowd(t, database, embedder)
	}
	return fixture
}

func (f ProjectAccessFixture) Search(t *testing.T, target, login string) apitest.ProjectAccessAnswer {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "token" {
		response = apitest.AgentRequest(t, f.Handler, http.MethodGet, target, nil, f.token)
	} else {
		response = apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, login)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	var answer apitest.ProjectAccessAnswer
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, "/api/v2/") {
		page := apitest.DecodeBody[search.SearchResultsV2ForTest](t, response)
		results, answer.Total, answer.Reachable, answer.Degraded = page.Items, page.Total, page.Reachable, page.Degraded
	} else {
		found := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		results, answer.Total, answer.Reachable, answer.Degraded = found.Results, found.Total, found.Reachable, found.Degraded
	}
	for _, result := range results {
		answer.Hits = append(answer.Hits, result.Kind+" "+result.ID)
		answer.Named = append(answer.Named, result.Owner.Project, result.Owner.Key, result.Href)
		answer.Ranks = append(answer.Ranks, fmt.Sprintf("%s %.9f", result.Kind, result.Rank))
	}
	slices.Sort(answer.Ranks)
	return answer
}

func (f ProjectAccessFixture) Asked(t *testing.T, login string) []going.Hit {
	t.Helper()
	body := map[string]any{"words": apitest.ProjectAccessQuestion}
	var response *httptest.ResponseRecorder
	if login == "token" {
		response = apitest.AgentRequest(t, f.Handler, http.MethodPost, "/api/v2/going-requests", body, f.token)
	} else {
		response = apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/going-requests", body, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("%s asks the answerer: status=%d body=%s", login, response.Code, response.Body.String())
	}
	api.ServerDetachedForTest(f.Served).Wait()
	f.answerer.mu.Lock()
	defer f.answerer.mu.Unlock()
	hits, found := f.answerer.found[apitest.ProjectAccessWord]
	if !found || hits == nil {
		t.Fatalf("the answerer's search for %s found nothing or failed", login)
	}
	delete(f.answerer.found, apitest.ProjectAccessWord)
	return hits
}

func (f ProjectAccessFixture) Related(t *testing.T, route, project, login string) *httptest.ResponseRecorder {
	t.Helper()
	switch route {
	case "GET v1":
		return apitest.DispatchRequest(t, f.Handler, http.MethodGet,
			"/api/v1/projects/"+project+"/related?"+url.Values{"title": {apitest.ProjectAccessWord}}.Encode(), nil, login)
	case "POST v1":
		return apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects/"+project+"/related",
			map[string]any{"title": apitest.ProjectAccessWord}, login)
	}
	return apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/projects/"+project+"/related-searches?include=other_projects",
		map[string]any{"title": apitest.ProjectAccessWord}, login)
}

func SetVaultVisibility(t *testing.T, f ProjectAccessFixture, visibility string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "change VAULT's visibility", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, api.ServerDepsForTest(f.Served).Events, "VAULT", visibility, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}
