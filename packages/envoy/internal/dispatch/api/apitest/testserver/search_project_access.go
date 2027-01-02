//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/app"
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
	Embedder *apitest.FakeEmbedder
	answerer *ScriptedAnswerer
	Cut      asof.Cut
	Items    map[string][]string
	token    string
	bobToken string
	agents   map[string]*BrokerCaller
}

type projectAccessAgent struct {
	projects        []string
	person, session string
}

// An agent that names no person is alice's, and those that name no session share one, so each of them owns what another
// of them searched.
var projectAccessAgents = map[string]projectAccessAgent{
	"agent":       {projects: []string{"OPEN"}},
	"agent-wide":  {projects: []string{"OPEN", "VAULT"}},
	"agent-apart": {projects: []string{"OPEN"}, session: "ses_b2b2b2b2b2b2"},
	"bob-session": {projects: []string{"OPEN"}, person: "bob", session: "ses_c3c3c3c3c3c3"},
}

func projectAccessAgentToken(login string) string { return "the-broker-token-of-" + login }

func SeedProjectAccess(t *testing.T, vault bool) ProjectAccessFixture {
	return SeedProjectAccessWithAnswerer(t, vault, nil)
}

// SeedProjectAccessOn seeds the fixture on a server with the keyword settings of searching.
func SeedProjectAccessOn(t *testing.T, vault bool, searching apitest.SearchTestOptions) ProjectAccessFixture {
	return seedProjectAccess(t, vault, nil, searching, nil)
}

// SeedProjectAccessBesideRequests is SeedProjectAccess on a server with a request pool beside its store, under the row policies.
// Its meaning arms read the vector copies once a test has filled them (apitest.FillMeaningVectors).
func SeedProjectAccessBesideRequests(t *testing.T, vault bool) ProjectAccessFixture {
	var roles storetest.RequestRoles
	return seedProjectAccess(t, vault, nil, apitest.SearchTestOptions{MeaningVectorArms: core.MeaningVectorArmsAll},
		BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, app.MountForTest))
}

// SeedProjectAccessBesideRolesOf is SeedProjectAccess with the keyword settings of searching, on a server with a request
// pool beside its store whose role each request takes from roles.
func SeedProjectAccessBesideRolesOf(t *testing.T, vault bool, searching apitest.SearchTestOptions, roles func() *storetest.RequestRoles) ProjectAccessFixture {
	return seedProjectAccess(t, vault, nil, searching, BesideRequests(t, roles, storetest.RequestAsReleased, api.RegisterForTest))
}

func SeedProjectAccessWithAnswerer(t *testing.T, vault bool, custom core.Answerer) ProjectAccessFixture {
	return seedProjectAccess(t, vault, custom, apitest.SearchTestOptions{}, nil)
}

func seedProjectAccess(t *testing.T, vault bool, custom core.Answerer, searching apitest.SearchTestOptions, register RegisterServer) ProjectAccessFixture {
	t.Helper()
	ctx := context.Background()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{apitest.ProjectAccessWord: apitest.QueryVector()}}
	answerer := &ScriptedAnswerer{Searches: map[string][]string{apitest.ProjectAccessQuestion: {apitest.ProjectAccessWord}}}
	var answering core.Answerer = answerer
	if custom != nil {
		answering = custom
	}
	searching.Embedder, searching.SlotWait, searching.RelatedBound = embedder, apitest.PastTheRun, apitest.MeaningVerdictBound(t)
	rig := NewBrokerTokenRigOn(t, TestServerOptions{Answerer: answering, SearchTestOptions: searching, Register: register})
	handler, database, deps, served := rig.Handler, rig.Database, rig.Deps, rig.Served
	(*api.ServerSearchBoundForTest(served)) = apitest.PastTheRun
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	fixture := ProjectAccessFixture{Handler: handler, Database: database, Served: served, Embedder: embedder, answerer: answerer,
		Items: map[string][]string{}, agents: map[string]*BrokerCaller{}}
	for login, agent := range projectAccessAgents {
		caller := NewBrokerCaller(t)
		token := apitest.PersonScopedTokenAnswer(caller.Jkt)
		token.Projects = agent.projects
		token.Person, token.Session = cmp.Or(agent.person, token.Person), cmp.Or(agent.session, token.Session)
		rig.Broker.Says(projectAccessAgentToken(login), token)
		fixture.agents[login] = caller
	}
	projects := []string{"OPEN"}
	if vault {
		projects = append(projects, "VAULT")
	}
	near := func(place int) []float32 {
		return apitest.AngledVector(0.95-0.002*float64(place), place+3)
	}
	type window struct{ kind, owner string }
	var windows [][]window
	title, spec := "The "+apitest.ProjectAccessWord+" survey", "Notes on the "+apitest.ProjectAccessWord+" survey."
	embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = near(0)
	for _, project := range projects {
		issue := apitest.CreateInteractionIssue(t, handler, project, title, spec)
		ask := apitest.CreateSearchAsk(t, handler, issue.Key, "Where is the "+apitest.ProjectAccessWord+" kept?", "North shed", "South shed")
		apitest.AnswerSearchAsk(t, handler, ask, map[string]any{"text": "In the " + apitest.ProjectAccessWord + " shed."})
		message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "The " + apitest.ProjectAccessWord + " arrived at the north quay."}, "alice")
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
			"issue " + issue.Key, "document " + issue.PrimaryArtifactID, "ask " + ask, "comment " + message.ID,
			"comment " + comment.ID, "document " + document.ID, "comment " + documentCommentID, "ask " + documentAskID,
		}
		windows = append(windows, []window{{"ask_part", "ask/" + ask}, {"comment_block", "comment/" + message.ID},
			{"comment_block", "comment/" + comment.ID}, {"comment_block", "comment/" + documentCommentID},
			{"ask_part", "ask/" + documentAskID}, {"document_block", issue.PrimaryArtifactID},
			{"document_block", document.ID}})
	}
	WindowOwedOwners(t, deps)
	for _, project := range windows {
		for place, window := range project {
			apitest.EmbedWindowsAs(t, database, embedder, window.kind, window.owner, near(place+1))
		}
	}
	apitest.ProcessAllPending(t, database, embedder)
	SeedMember(t, database, deps, "bob", "full", "")
	if vault {
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, database, "make the project private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
				return err
			}
			if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
				return err
			}
			return nil
		})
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
// OPEN and VAULT; "agent-apart" and "bob-session" send one as "agent" does, of alice's and of bob's agent, each in a
// session of its own; any other login signs in as that person.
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

func (f ProjectAccessFixture) Search(t *testing.T, target, login string) apitest.ProjectAccessAnswer {
	t.Helper()
	response := f.serve(t, http.MethodGet, target, login, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("%s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return SearchAnswerOf(t, target, response)
}

// SearchAnswerOf reads the hits, counts and mark of a search's answer to target, a v1 page or a v2 one.
func SearchAnswerOf(t *testing.T, target string, response *httptest.ResponseRecorder) apitest.ProjectAccessAnswer {
	t.Helper()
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
		owner := cmp.Or(result.Owner.Key, result.Owner.Project)
		answer.Ranks = append(answer.Ranks, fmt.Sprintf("%s %s %.9f", result.Kind, owner, result.Rank))
		answer.Placed = append(answer.Placed, fmt.Sprintf("%.9f %s %s %q", result.Rank, result.Kind, owner, result.Snippet))
	}
	slices.Sort(answer.Ranks)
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
	case "POST v2, one project":
		return f.serve(t, http.MethodPost, "/api/v2/projects/"+project+"/related-searches", login, map[string]any{"title": apitest.ProjectAccessWord})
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
