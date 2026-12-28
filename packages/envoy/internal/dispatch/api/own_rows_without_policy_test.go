package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachCallersOwnRowsStayItsOwnWithoutAPolicy: as released the policies judge no request, and while a later release
// rolls out a server of this build can work as the tables' owner. So the server's code must keep what is one caller's or
// one project's alone.
func TestEachCallersOwnRowsStayItsOwnWithoutAPolicy(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{true, false} {
		t.Run(fmt.Sprintf("as released=%t", released), func(t *testing.T) {
			t.Parallel()
			broker := ciphertokentest.NewStubBroker(t)
			options := testServerOptions{pushPublicKey: pushTestPublicKey, brokerTokens: stubBrokerTokens(t, broker)}
			var mounted *rlsServer
			if released {
				handler, database, _, served := newRegisteredTestServer(t, options)
				mounted = &rlsServer{handler: handler, served: served, database: database}
			} else {
				mounted = newRLSServer(t, storetest.Open(t), false, options)
			}
			requireNoPolicyJudges(t, mounted, released)
			issue := createInteractionIssue(t, mounted.handler, brokerTestProject, "Kept work", "# Spec\n\nA passage.\n").Key

			t.Run("nodes for their author alone", func(t *testing.T) { requireNodesStayTheirAuthors(t, mounted, issue) })
			t.Run("an opened hit", func(t *testing.T) { requireOpenedHitsStayTheSearchers(t, mounted) })
			t.Run("a run of the command bar", func(t *testing.T) { requireRunsStayTheirAskers(t, mounted) })
			t.Run("a short answer", func(t *testing.T) { requireShortAnswersStayTheirAskers(t, mounted) })
			t.Run("a notification device", func(t *testing.T) { requireDevicesStayTheirOwners(t, mounted) })
			t.Run("a stored answer", func(t *testing.T) { requireStoredAnswersStayTheirCallers(t, mounted, issue) })
			t.Run("unread messages to agents", func(t *testing.T) {
				seedStoredSessions(t, mounted.database, "s1")
				seedConversations(t, mounted.database, 1, nil, "alice", "kept")
				assertAgentUnreadCount(t, mounted.handler, "alice", 1)
				assertAgentUnreadCount(t, mounted.handler, "bob", 0)
			})
			t.Run("a token held to a project", func(t *testing.T) { requireTokensStayInTheirProject(t, mounted, broker, issue) })
		})
	}
}

func requireNoPolicyJudges(t *testing.T, mounted *rlsServer, released bool) {
	t.Helper()
	var role string
	var held []string
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Open: true})
	if err := mounted.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text, array(select relname::text from pg_class
		where relnamespace = 'public'::regnamespace and relrowsecurity and row_security_active(oid) order by relname)`).Scan(&role, &held); err != nil {
		t.Fatalf("read what holds the server: %v", err)
	}
	if (role == store.OpenRole) != released || !released && len(held) != 0 {
		t.Fatalf("the server works as %s, held by the policies of %q, so its answers prove nothing about its code", role, held)
	}
}

func requireRefusedTo(t *testing.T, who, method, path string, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if response.Code != code.Status() {
		t.Errorf("%s %s answers %s %d %s, want %d %s", method, path, who, response.Code, response.Body, code.Status(), code.Name())
		return
	}
	if got, _ := refusalOf(t, response); got != code.Name() {
		t.Errorf("%s %s refuses %s with %s, want %s", method, path, who, got, code.Name())
	}
}

func requireNodesStayTheirAuthors(t *testing.T, mounted *rlsServer, issue string) {
	spec := "dispatch://" + issue + "/spec"
	keep := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["visibility"] = graphstore.VisibilityAuthor
		response := dispatchRequest(t, mounted.handler, http.MethodPost, "/api/v1/issues/"+issue+path, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s as alice: %d %s", path, response.Code, response.Body)
		}
		return response
	}
	lens := decodeBody[lensInvoked](t, keep("/lenses", map[string]any{"on": spec, "kind": graphstore.LensKindPreMortem,
		"verdict": "A lens alice keeps.", "findings": []string{"A finding alice keeps."}}))
	risk := decodeBody[riskWritten](t, keep("/risks", map[string]any{"lens": lens.Address, "heading": "A risk alice keeps.",
		"early_warning": "Writes queue.", "prevention": "Build it beside the table."}))
	constraint := decodeBody[constraintRead](t, keep("/constraints", map[string]any{"standard": "A constraint alice keeps.", "reference": "her notes"}))
	question, err := mounted.served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("alice").Recorded(), "", "A question alice keeps?")
	if err != nil {
		t.Fatal(err)
	}

	hidden := []string{"alice keeps", lens.ID, risk.ID, constraint.ID, question.ID}
	reasoned := []string{"A lens alice keeps.", "A finding alice keeps.", "A risk alice keeps."}
	hers := []string{"A lens alice keeps.", "A question alice keeps?"}
	for path, kept := range map[string][]string{
		"/api/v1/lenses?on=" + url.QueryEscape(spec):                       reasoned,
		"/api/v2/lenses?on=" + url.QueryEscape(spec):                       reasoned,
		"/api/v1/issues/" + issue + "/constraints":                         {"A constraint alice keeps."},
		"/api/v1/people/alice/nodes":                                       hers,
		"/api/v2/nodes?person=alice":                                       hers,
		"/api/v1/references?to=" + url.QueryEscape(spec) + "&kind=part_of": {lens.ID},
	} {
		own := dispatchRequest(t, mounted.handler, http.MethodGet, path, nil, "alice")
		for _, words := range kept {
			if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), words) {
				t.Errorf("GET %s answers alice %d %s, want it to hold %q", path, own.Code, own.Body, words)
			}
		}
		others := dispatchRequest(t, mounted.handler, http.MethodGet, path, nil, "bob")
		if others.Code != http.StatusOK && others.Code != http.StatusNotFound {
			t.Errorf("GET %s answers bob %d %s", path, others.Code, others.Body)
		}
		for _, words := range hidden {
			if strings.Contains(others.Body.String(), words) {
				t.Errorf("GET %s shows bob %q, which is alice's alone: %s", path, words, others.Body)
			}
		}
	}

	for _, node := range []struct{ address, id string }{
		{lens.Address, lens.ID}, {lens.Findings[0].Address, lens.ID}, {risk.Address, risk.ID}, {constraint.Address, constraint.ID},
		{"dispatch://interaction/" + question.ID, question.ID},
	} {
		if own := referencesAt(t, mounted.handler, "from", node.address, "alice"); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), node.id) {
			t.Errorf("GET /api/v1/references?from=%s answers alice %d %s", node.address, own.Code, own.Body)
		}
		nobodys := uuid.NewString()
		held := referencesAt(t, mounted.handler, "from", node.address, "bob")
		missing := referencesAt(t, mounted.handler, "from", strings.ReplaceAll(node.address, node.id, nobodys), "bob")
		if held.Code != missing.Code || strings.ReplaceAll(held.Body.String(), node.id, nobodys) != missing.Body.String() {
			t.Errorf("GET /api/v1/references?from=%s answers bob %d %s, and an address nobody holds %d %s",
				node.address, held.Code, held.Body, missing.Code, missing.Body)
		}
	}
	under := "/api/v1/issues/" + issue + nodePath("lens/"+lens.ID, "findings")
	requireRefusedTo(t, "bob", http.MethodPost, under,
		dispatchRequest(t, mounted.handler, http.MethodPost, under, map[string]any{"text": "Bob's finding."}, "bob"), apicode.NotFound)
}

func requireOpenedHitsStayTheSearchers(t *testing.T, mounted *rlsServer) {
	createSixIssuesNaming(t, mounted.handler, "OPENED", "Lanternwick")
	search, hits := searchPage(t, mounted.handler, "/api/v1/search?q=lanternwick&limit=3", 1)
	mounted.served.detached.Wait()
	path := "/api/v1/search-records/" + search + "/opened-hits"
	requireRefusedTo(t, "bob", http.MethodPost, path,
		openHit(t, mounted.handler, "/api/v1", search, "bob", uuid.NewString(), openedHitOf(hits[0], 1)), apicode.SearchRecordNotYours)
	requireOpenedHits(t, mounted.database, "after bob's hit", search)
	if own := openHit(t, mounted.handler, "/api/v1", search, "alice", uuid.NewString(), openedHitOf(hits[0], 1)); own.Code != http.StatusCreated {
		t.Errorf("POST %s answers alice %d %s, want 201", path, own.Code, own.Body)
	}
}

func requireRunsStayTheirAskers(t *testing.T, mounted *rlsServer) {
	path := commandBarRuns + "/" + startCommandBarRun(t, mounted.handler, "alice")
	stop := map[string]string{"state": "stopped"}
	// A stream that is wrongly open to bob ends here only because the run has ended.
	if stopped := dispatchRequest(t, mounted.handler, http.MethodPut, path+"/state", stop, "alice"); stopped.Code != http.StatusOK {
		t.Fatalf("stop alice's run: %d %s", stopped.Code, stopped.Body)
	}
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, path, nil}, {http.MethodGet, path + "/events", nil}, {http.MethodGet, path + "/plan", nil},
		{http.MethodPut, path + "/state", stop},
	} {
		requireRefusedTo(t, "bob", route.method, route.path,
			dispatchRequest(t, mounted.handler, route.method, route.path, route.body, "bob"), apicode.GoingRunNotFound)
	}
	for _, own := range []string{path, path + "/events"} {
		if answer := dispatchRequest(t, mounted.handler, http.MethodGet, own, nil, "alice"); answer.Code != http.StatusOK {
			t.Errorf("GET %s answers alice %d %s, want 200", own, answer.Code, answer.Body)
		}
	}
	requireRefusedTo(t, "alice", http.MethodGet, path+"/plan",
		dispatchRequest(t, mounted.handler, http.MethodGet, path+"/plan", nil, "alice"), apicode.GoingPlanNotFound)
}

func requireShortAnswersStayTheirAskers(t *testing.T, mounted *rlsServer) {
	question, err := mounted.served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("alice").Recorded(), "", "What did I decide?")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []going.Event{going.Text("An answer alice keeps."), going.End(3, 0)} {
		if _, err := appendGoingEvent(t.Context(), mounted.database.Pool, question.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v2/going-requests/" + question.ID
	requireRefusedTo(t, "bob", http.MethodGet, path+"/stream",
		dispatchRequest(t, mounted.handler, http.MethodGet, path+"/stream", nil, "bob"), apicode.GoingRequestNotFound)
	requireRefusedTo(t, "bob", http.MethodPut, path+"/cancellation",
		dispatchRequest(t, mounted.handler, http.MethodPut, path+"/cancellation", nil, "bob"), apicode.GoingRequestNotFound)
	if own := dispatchRequest(t, mounted.handler, http.MethodGet, path+"/stream", nil, "alice"); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "An answer alice keeps.") {
		t.Errorf("GET %s/stream answers alice %d %s, want her answer", path, own.Code, own.Body)
	}
}

func requireDevicesStayTheirOwners(t *testing.T, mounted *rlsServer) {
	device := pushTestBody(pushTestEndpoint, "Phone")
	requirePushAnswer(t, pushTestRequest(t, mounted.handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, device), http.StatusOK, "")
	path := pushSubscriptionsPath + "/" + pushTestEndpointID
	requireRefusedTo(t, "bob", http.MethodDelete, path,
		pushTestRequest(t, mounted.handler, http.MethodDelete, path, "bob", testServerURL, nil), apicode.PushSubscriptionNotFound)
	if kept := pushEndpoints(t, mounted.database, "alice"); !slices.Equal(kept, []string{pushTestEndpoint}) {
		t.Errorf("DELETE %s as bob leaves alice the devices %v", path, kept)
	}
}

func requireStoredAnswersStayTheirCallers(t *testing.T, mounted *rlsServer, issue string) {
	path := "/api/v1/issues/" + issue + "/comments"
	write := func(login string) *httptest.ResponseRecorder {
		t.Helper()
		return keyedRequest(t, mounted.handler, http.MethodPost, path, map[string]any{"body": "The same words."}, login, "one-key-of-two-callers")
	}
	alices, bobs := write("alice"), write("bob")
	if alices.Code != http.StatusCreated {
		t.Fatalf("POST %s as alice: %d %s", path, alices.Code, alices.Body)
	}
	if bobs.Code != http.StatusCreated || replayed(bobs) || decodeBody[model.Comment](t, bobs).ID == decodeBody[model.Comment](t, alices).ID {
		t.Errorf("POST %s answers bob under alice's key %d %s, want a comment of his own", path, bobs.Code, bobs.Body)
	}
	if again := write("alice"); again.Code != http.StatusCreated || !replayed(again) || decodeBody[model.Comment](t, again).ID != decodeBody[model.Comment](t, alices).ID {
		t.Errorf("POST %s answers alice's repeat %d %s, want her first comment %s", path, again.Code, again.Body, alices.Body)
	}
}

func requireTokensStayInTheirProject(t *testing.T, mounted *rlsServer, broker *ciphertokentest.StubBroker, issue string) {
	createTestProject(t, mounted.handler, "OTH")
	caller := newBrokerCaller(t)
	const held, results = "a-token-held-to-one-project", "a-results-token-of-one-project"
	broker.Says(held, liveNamedToken(caller.jkt))
	broker.Says(results, resultsOnlyToken(caller.jkt, brokerTestProject))
	for _, write := range []struct {
		token, method, path string
		body                map[string]any
		code                apicode.Code
	}{
		{held, http.MethodPost, "/api/v1/projects", map[string]any{"key": "NEW", "name": "New"}, apicode.ProjectScopeDeployment},
		{held, http.MethodPatch, "/api/v1/issues/NONE-1", map[string]any{"title": "A title"}, apicode.ProjectScope},
		{held, http.MethodPost, "/api/v2/projects/OTH/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{}}, apicode.ProjectScope},
		{results, http.MethodPost, "/api/v1/projects/OTH/results", map[string]any{}, apicode.ProjectScope},
	} {
		requireRefusedTo(t, write.token, write.method, write.path,
			mounted.serve(t, caller.presenting(t, write.method, write.path, write.token, write.body)), write.code)
	}
	own := "/api/v1/issues/" + issue + "/comments"
	if written := mounted.serve(t, caller.presenting(t, http.MethodPost, own, held, map[string]any{"body": "Inside the project."})); written.Code != http.StatusCreated {
		t.Errorf("POST %s answers the token of its project %d %s, want 201", own, written.Code, written.Body)
	}
}
