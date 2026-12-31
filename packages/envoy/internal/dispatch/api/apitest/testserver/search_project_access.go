//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ProjectAccessFixture struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Embedder *apitest.FakeEmbedder
	answerer *ScriptedAnswerer
	Cut      asof.Cut
	Items    map[string][]string
	token    string
	bobToken string
	agents   map[string]*BrokerCaller
}

var projectAccessAgentProjects = map[string][]string{"agent": {"OPEN"}, "agent-wide": {"OPEN", "VAULT"}, "narrowed": {"OPEN"}}

func projectAccessAgentToken(login string) string { return "the-broker-token-of-alice-as-" + login }

func SeedProjectAccess(t *testing.T, vault bool) ProjectAccessFixture {
	return SeedProjectAccessWithAnswerer(t, vault, nil)
}

func SeedProjectAccessWithAnswerer(t *testing.T, vault bool, custom core.Answerer) ProjectAccessFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}}
	answerer := &ScriptedAnswerer{Searches: map[string][]string{apitest.ProjectAccessQuestion: {apitest.ProjectAccessWord}}}
	var answering core.Answerer = answerer
	if custom != nil {
		answering = custom
	}
	broker := ciphertokentest.NewStubBroker(t)
	handler, database, deps, served := NewRegisteredTestServer(t, TestServerOptions{
		Embedder: embedder, Answerer: answering, SlotWait: apitest.PastTheRun, RelatedBound: apitest.MeaningVerdictBound(t),
		BrokerTokens: apitest.StubBrokerTokens(t, broker),
	})
	(*api.ServerSearchBoundForTest(served)) = apitest.PastTheRun
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	fixture := ProjectAccessFixture{Handler: handler, Database: database, Served: served, Embedder: embedder, answerer: answerer,
		Items: map[string][]string{}, agents: map[string]*BrokerCaller{}}
	for login, names := range projectAccessAgentProjects {
		caller := NewBrokerCaller(t)
		token := apitest.LiveNamedToken(caller.Jkt)
		token.ProjectScope, token.Projects = ciphertoken.ProjectScopePerson, names
		if login == "agent" {
			token.Session = "ses-of-the-agent-that-lists-open"
		}
		broker.Says(projectAccessAgentToken(login), token)
		fixture.agents[login] = caller
	}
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
	fixture.bobToken = apitest.MintPersonalToken(t, handler, "bob", "bob's agent", nil).Token
	AwaitBackgroundWrites(t, served)
	SafeHorizon(t, served)
	fixture.Cut = apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, fixture.Cut)
	if vault {
		apitest.SeedVaultWalkCrowd(t, database, embedder)
	}
	return fixture
}

// Request builds a request of login's to the fixture's handler: "token" sends alice's personal token,
// whose list names no project; "bob-agent" sends bob's personal token, whose list names no project;
// "agent" sends a broker token of alice's agent whose list names OPEN alone
// (ciphertoken.ProjectScopePerson), so it reads no VAULT item; "agent-wide" sends one whose list names
// OPEN and VAULT; any other login signs in as that person.
func (f ProjectAccessFixture) Request(t *testing.T, method, target, login string, body any) *http.Request {
	t.Helper()
	if login == "token" {
		return apitest.NewAgentRequest(t, method, target, body, f.token)
	}
	if login == "bob-agent" {
		return apitest.NewAgentRequest(t, method, target, body, f.bobToken)
	}
	if caller, ok := f.agents[login]; ok {
		return caller.Presenting(t, method, target, projectAccessAgentToken(login), body)
	}
	return apitest.NewDispatchRequest(t, method, target, body, login)
}

func (f ProjectAccessFixture) serve(t *testing.T, method, target, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	f.Handler.ServeHTTP(response, f.Request(t, method, target, login, body))
	return response
}

type ProjectAccessCall struct {
	Method, Target, Login string
	Body                  any
}

// ServeAtOnce serves calls side by side, projectAccessServedAtOnce at a time, and answers their
// responses in their order. It builds each call's request as a place frees, so an agent's proof is
// signed just before the handler reads it.
func (f ProjectAccessFixture) ServeAtOnce(t *testing.T, calls []ProjectAccessCall) []*httptest.ResponseRecorder {
	t.Helper()
	responses := make([]*httptest.ResponseRecorder, len(calls))
	free := make(chan struct{}, projectAccessServedAtOnce)
	for range projectAccessServedAtOnce {
		free <- struct{}{}
	}
	done := make(chan struct{}, len(calls))
	for at, call := range calls {
		testwait.Receive(t, "a place to serve one more of the calls side by side", free)
		request, response := f.Request(t, call.Method, call.Target, call.Login, call.Body), httptest.NewRecorder()
		responses[at] = response
		go func() {
			f.Handler.ServeHTTP(response, request)
			done <- struct{}{}
			free <- struct{}{}
		}()
	}
	for range calls {
		testwait.Receive(t, "the answer to one of the calls served side by side", done)
	}
	return responses
}

const projectAccessServedAtOnce = 8

// SearchAnswerOwnFields are the fields of a search's answer that differ between two searches by their
// nature: the id of the search's own record and the time the search took.
var SearchAnswerOwnFields = []string{"search_id", "took_ms"}

// SearchReading is a search's answer as its route wrote it: the status, the headers, the body without
// SearchAnswerOwnFields, and each hit as its kind, id and project (an issue's project read from its key).
type SearchReading struct {
	Status int
	Header http.Header
	Body   map[string]any
	Hits   []SearchReadingHit
}

type SearchReadingHit struct{ Kind, ID, Project string }

func ReadSearchAnswer(t *testing.T, target string, response *httptest.ResponseRecorder) SearchReading {
	t.Helper()
	reading := SearchReading{Status: response.Code, Header: response.Header().Clone()}
	if err := json.Unmarshal(response.Body.Bytes(), &reading.Body); err != nil {
		t.Fatalf("decode the answer to %s: %v\n%s", target, err, response.Body.String())
	}
	for _, field := range SearchAnswerOwnFields {
		delete(reading.Body, field)
	}
	var page struct {
		Results []displaymodel.SearchResult `json:"results"`
		Items   []displaymodel.SearchResult `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the hits of %s: %v\n%s", target, err, response.Body.String())
	}
	for _, result := range append(page.Results, page.Items...) {
		project, _, _ := strings.Cut(result.Owner.Key, "-")
		reading.Hits = append(reading.Hits, SearchReadingHit{Kind: result.Kind, ID: result.ID, Project: cmp.Or(result.Owner.Project, project)})
	}
	return reading
}

func (f ProjectAccessFixture) Search(t *testing.T, target, login string) apitest.ProjectAccessAnswer {
	t.Helper()
	response := f.serve(t, http.MethodGet, target, login, nil)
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
		rank := fmt.Sprintf("%s %s %.9f", result.Kind, cmp.Or(result.Owner.Key, result.Owner.Project), result.Rank)
		answer.Ranks = append(answer.Ranks, rank)
		answer.Placed = append(answer.Placed, fmt.Sprintf("%s %q", rank, result.Snippet))
	}
	slices.Sort(answer.Ranks)
	slices.Sort(answer.Placed)
	return answer
}

func (f ProjectAccessFixture) Asked(t *testing.T, login string) []going.Hit {
	t.Helper()
	body := map[string]any{"words": apitest.ProjectAccessQuestion}
	response := f.serve(t, http.MethodPost, "/api/v2/going-requests", login, body)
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
		return f.serve(t, http.MethodGet, "/api/v1/projects/"+project+"/related?"+url.Values{"title": {apitest.ProjectAccessWord}}.Encode(), login, nil)
	case "POST v1":
		return f.serve(t, http.MethodPost, "/api/v1/projects/"+project+"/related", login, map[string]any{"title": apitest.ProjectAccessWord})
	}
	return f.serve(t, http.MethodPost, "/api/v2/projects/"+project+"/related-searches?include=other_projects", login,
		map[string]any{"title": apitest.ProjectAccessWord})
}

func SetVaultVisibility(t *testing.T, f ProjectAccessFixture, visibility string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "change VAULT's visibility", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, api.ServerDepsForTest(f.Served).Events, "VAULT", visibility, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}
