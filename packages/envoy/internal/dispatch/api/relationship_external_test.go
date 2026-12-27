package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const relationshipExternalInstallation = 9876
const relationshipExternalToken = "ghs_relationship_repository_contents"
const relationshipExternalBase = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const relationshipExternalConflict = "cccccccccccccccccccccccccccccccccccccccc"

type relationshipExternalFixture struct {
	mu      sync.Mutex
	workers []conflicts.ForwardMergeRequest
	ci      *countedCIStamps
}

type relationshipExternalProof struct {
	route       string
	target      string
	person      string
	observation *relationshipSQLObservation
}

func relationshipExternalRoute(route apiRoute) bool {
	if route.Method != http.MethodGet {
		return false
	}
	switch route.Pattern {
	case "/api/v1/github/app-installation/{owner}/{repo}",
		"/api/v2/repositories/{owner}/{repo}/app-installation",
		"/api/v2/repositories/{owner}/{repo}/forward-merge":
		return true
	}
	return false
}

func init() {
	sightWalkSeeds = append(sightWalkSeeds, func(t *testing.T, tour *routeTour, f *sightFixture) {
		for _, values := range []map[string]string{f.walkValues, f.seenValues} {
			values["GET /api/v2/repositories/{owner}/{repo}/forward-merge ?"] = url.Values{
				"base": {"main"}, "from": {strings.Repeat("1", 40)}, "to": {strings.Repeat("2", 40)},
			}.Encode()
		}
	})
}

func relationshipExternalSetup(t *testing.T, tour *routeTour) *relationshipExternalFixture {
	t.Helper()
	if tour.external != nil {
		return tour.external
	}
	fixture := &relationshipExternalFixture{}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" {
			t.Errorf("unexpected relationship worker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var request conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fixture.mu.Lock()
		fixture.workers = append(fixture.workers, request)
		fixture.mu.Unlock()
		if len(request.Pairs) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		WriteJSON(w, http.StatusOK, conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: request.Pairs[0], ForwardMergeOnly: true, BaseMergesOnly: false,
			ConflictMerges: []string{relationshipExternalConflict},
		}}})
	}))
	t.Cleanup(worker.Close)
	tour.served.deps.ConflictWorker = conflicts.NewClient(worker.URL, nil)
	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	client := bustest.HeldClient(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	bucket := bustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.MemoryStorage, History: 1})
	reader, err := cistore.OpenReader(client.Connection(), client.JS())
	if err != nil {
		t.Fatal(err)
	}
	head := ciVerificationHead()
	head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
	head.VerifiedRev, head.VerifiedStream = 7, 11
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.PutWithin(testwait.Context(t), cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded); err != nil {
		t.Fatal(err)
	}
	fixture.ci = &countedCIStamps{reader: reader}
	tour.served.deps.CIStamps = fixture.ci
	tour.external = fixture
	return fixture
}

func relationshipExternalRead(t *testing.T, tour *routeTour, route apiRoute, call sightCall, login string) (*httptest.ResponseRecorder, *relationshipSQLObservation, *relationshipExternalProof) {
	t.Helper()
	external := relationshipExternalRoute(route)
	ci := route.Method == http.MethodGet && strings.HasSuffix(route.Pattern, "/ci-verification")
	var fixture *relationshipExternalFixture
	var beforeCI int64
	var beforeGitHub, beforeWorker int
	var repository, branch string
	var pair conflicts.ForwardMergePair
	if external || ci {
		fixture = tour.external
		if fixture == nil {
			t.Fatal("external-backend fixture must be initialized before route subtests")
		}
		beforeCI = fixture.ci.calls.Load()
		fixture.mu.Lock()
		beforeWorker = len(fixture.workers)
		fixture.mu.Unlock()
		tour.github.mu.Lock()
		beforeGitHub = len(tour.github.requests)
		tour.github.mu.Unlock()
	}
	if external {
		request, err := url.Parse(call.target)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(strings.Trim(request.Path, "/"), "/")
		if len(parts) != 6 {
			t.Fatalf("external route target has no repository pair: %s", call.target)
		}
		repository = parts[3] + "/" + parts[4]
		if strings.HasPrefix(route.Pattern, "/api/v1/github/app-installation/") {
			repository = parts[4] + "/" + parts[5]
		}
		branch = request.Query().Get("base")
		pair = conflicts.ForwardMergePair{From: request.Query().Get("from"), To: request.Query().Get("to")}
		tour.github.answer(http.MethodGet, "/repos/"+repository+"/installation", compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{
			"id": relationshipExternalInstallation, "permissions": map[string]string{"contents": "read", "metadata": "read"},
		}))
		tour.github.answer(http.MethodGet, "/repos/"+repository, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"id": 911, "full_name": repository}))
		tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", relationshipExternalInstallation), func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(input.RepositoryIDs) == 0 {
				WriteJSON(w, http.StatusCreated, map[string]any{"token": "ghs_relationship_installation", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
				return
			}
			if !slices.Equal(input.RepositoryIDs, []int64{911}) || !reflect.DeepEqual(input.Permissions, map[string]string{"contents": "read"}) {
				t.Errorf("scoped contents mint asked for ids=%v permissions=%v", input.RepositoryIDs, input.Permissions)
			}
			WriteJSON(w, http.StatusCreated, map[string]any{
				"token": relationshipExternalToken, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
				"permissions": map[string]string{"contents": "read", "metadata": "read"}, "repository_selection": "selected",
				"repositories": []map[string]any{{"id": 911, "full_name": repository}},
			})
		})
		if branch != "" {
			tour.github.answer(http.MethodGet, "/repos/"+repository+"/git/ref/heads/"+branch, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+relationshipExternalToken {
					t.Errorf("branch read omitted its scoped repository token")
				}
				WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": relationshipExternalBase}})
			})
		}
	}
	observation := &relationshipSQLObservation{}
	request := httptest.NewRequest(route.Method, call.target, nil)
	key := ""
	if route.Method != http.MethodGet {
		key = uuid.NewString()
		request = httptest.NewRequest(route.Method, call.target, strings.NewReader(routeProbeBody(route)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, relationshipObservedRequest(request, observation))
	if echoed := response.Header().Values(contracts.IdempotencyKeyHeader); key != "" && len(echoed) == 1 && echoed[0] == key {
		response.Header().Set(contracts.IdempotencyKeyHeader, "<the request's own key>")
	}
	if ci {
		delta := fixture.ci.calls.Load() - beforeCI
		want := int64(0)
		if response.Code == http.StatusOK {
			want = 1
			requireCIStamp(t, response, "7", "11")
		}
		if delta != want {
			t.Errorf("%s as %s made %d CI reads, want %d", call.target, login, delta, want)
		}
	}
	if !external {
		return response, observation, nil
	}
	tour.github.mu.Lock()
	operations := slices.Clone(tour.github.requests[beforeGitHub:])
	tour.github.mu.Unlock()
	fixture.mu.Lock()
	workers := slices.Clone(fixture.workers[beforeWorker:])
	fixture.mu.Unlock()
	if login == sightRestricted {
		assertRankRouteRefusal(t, response, http.StatusForbidden, "RESTRICTED_MEMBER")
		if len(operations) != 0 || len(workers) != 0 {
			t.Errorf("limited external read called GitHub %v or worker %+v before refusal", operations, workers)
		}
		return response, observation, nil
	}
	if response.Code != http.StatusOK {
		if !strings.HasSuffix(route.Pattern, "/forward-merge") || branch != "" && len(pair.From) == 40 && len(pair.To) == 40 {
			t.Errorf("external read %s as %s answered %d %s", call.target, login, response.Code, response.Body.String())
		}
		return response, observation, nil
	}
	if err := relationshipExternalAnswerError(route, call, repository, branch, pair, response.Body.Bytes(), operations, workers); err != nil {
		t.Error(err)
		return response, observation, nil
	}
	return response, observation, &relationshipExternalProof{route: relationshipRouteName(route), target: call.target, person: login, observation: observation}
}

func relationshipExternalAnswerError(route apiRoute, call sightCall, repository, branch string, pair conflicts.ForwardMergePair, body []byte, operations []string, workers []conflicts.ForwardMergeRequest) error {
	installation := "GET /repos/" + repository + "/installation"
	mint := "POST /app/installations/" + strconv.Itoa(relationshipExternalInstallation) + "/access_tokens"
	if strings.HasSuffix(route.Pattern, "/app-installation") || strings.Contains(route.Pattern, "/github/app-installation/") {
		var answer map[string]any
		if json.Unmarshal(body, &answer) != nil || !reflect.DeepEqual(answer, map[string]any{"installed": true}) || !slices.Equal(operations, []string{installation}) || len(workers) != 0 {
			return fmt.Errorf("%s did not prove exact installed=true from its installation operation: body=%s operations=%v worker=%+v", call.target, body, operations, workers)
		}
		return nil
	}
	var answer forwardMergesResponse
	want := forwardMergesResponse{Read: true, Base: relationshipExternalBase, From: pair.From, To: pair.To, ForwardMergeOnly: true, ConflictMerges: []string{relationshipExternalConflict}}
	if json.Unmarshal(body, &answer) != nil || !reflect.DeepEqual(answer, want) {
		return fmt.Errorf("%s did not retain the worker's complete answer: %s", call.target, body)
	}
	required := []string{"GET /repos/" + repository, mint, "GET /repos/" + repository + "/git/ref/heads/" + branch}
	valid := slices.Equal(operations, required) || slices.Equal(operations, append([]string{installation}, required...)) || slices.Equal(operations, append([]string{installation, mint}, required...)) || slices.Equal(operations, append([]string{mint}, required...))
	wantedWorker := conflicts.ForwardMergeRequest{Repo: repository, FetchToken: relationshipExternalToken, Base: relationshipExternalBase, Pairs: []conflicts.ForwardMergePair{pair}}
	if len(workers) == 1 {
		wantedWorker.Deadline = workers[0].Deadline
	}
	if !valid || len(workers) != 1 || !reflect.DeepEqual(workers[0], wantedWorker) {
		return fmt.Errorf("%s did not prove contents access, resolved branch and exact worker pair: operations=%v worker=%+v", call.target, operations, workers)
	}
	return nil
}

func (o *relationshipSQLObservation) requireDeclaredForCall(t *testing.T, route apiRoute, reads relationshipOwnerReads, person string, hidden bool, proof *relationshipExternalProof) {
	t.Helper()
	if err := o.declaredForCallError(route, reads, person, hidden, proof); err != nil {
		t.Error(err)
	}
}

func (o *relationshipSQLObservation) declaredForCallError(route apiRoute, reads relationshipOwnerReads, person string, hidden bool, proof *relationshipExternalProof) error {
	o.mu.Lock()
	empty := len(o.states) == 0 && len(o.baselines) == 0
	o.mu.Unlock()
	if !empty {
		return o.declaredError(route, reads, person, hidden)
	}
	if !relationshipExternalRoute(route) || proof == nil || proof.route != relationshipRouteName(route) || proof.person != person || proof.target == "" || proof.observation != o {
		return fmt.Errorf("%s observed neither actual request SQL nor independently verified call-scoped backend evidence", relationshipRouteName(route))
	}
	return nil
}

func TestRelationshipExternalReadsRequireTheirActualBackend(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	relationshipExternalSetup(t, tour)
	seedMember(t, tour.database, tour.served.deps, sightControl, "full", "")
	seedMember(t, tour.database, tour.served.deps, sightRestricted, "restricted", "")
	reads := relationshipDeclaredOwnerReads(t, tour.database)
	for _, route := range tour.served.routes() {
		if !relationshipExternalRoute(route) {
			continue
		}
		t.Run(relationshipRouteName(route), func(t *testing.T) {
			target := strings.ReplaceAll(strings.ReplaceAll(route.Pattern, "{owner}", "acme"), "{repo}", "widgets")
			if strings.HasSuffix(target, "/forward-merge") {
				target += "?base=main&from=" + strings.Repeat("1", 40) + "&to=" + strings.Repeat("2", 40)
			}
			call := sightCall{target: target}
			for _, login := range []string{sightControl, sightRestricted} {
				response, observation, proof := relationshipExternalRead(t, tour, route, call, login)
				if login == sightRestricted {
					if response.Code != http.StatusForbidden || proof != nil {
						t.Fatalf("limited external read produced a proof or lost its refusal: %d %s", response.Code, response.Body.String())
					}
					continue
				}
				if proof == nil {
					t.Fatal("the actual successful backend operation produced no proof")
				}
				observation.requireDeclaredForCall(t, route, reads, login, false, proof)
				observation.mu.Lock()
				sentSQL := len(observation.states) != 0
				observation.mu.Unlock()
				if gated := strings.HasSuffix(route.Pattern, "/forward-merge"); sentSQL != gated {
					t.Fatalf("the read sent SQL: %t, want %t: only the forward-merge read asks which projects name the repository", sentSQL, gated)
				}
				if err := observation.declaredForCallError(route, reads, login, false, nil); !sentSQL && err == nil {
					t.Fatal("empty SQL without its backend evidence was accepted")
				}
				if err := (&relationshipSQLObservation{}).declaredForCallError(route, reads, login, false, proof); err == nil {
					t.Fatal("another call reused the external proof")
				}
				pair := conflicts.ForwardMergePair{From: strings.Repeat("1", 40), To: strings.Repeat("2", 40)}
				if err := relationshipExternalAnswerError(route, call, "acme/widgets", "main", pair, response.Body.Bytes(), nil, nil); err == nil {
					t.Fatal("missing backend operations were accepted")
				}
				if err := relationshipExternalAnswerError(route, call, "acme/widgets", "main", pair, []byte(`{"installed":false,"read":false}`), []string{"GET /repos/acme/widgets/installation"}, nil); err == nil {
					t.Fatal("false external answer was accepted as positive")
				}
				ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Open: true, Sees: []string{}})
				ctx = withHeldViewer(ctx, model.Viewer{Person: login, Open: true, Sees: []string{}})
				ctx = store.WithOwnerRules(ctx, relationshipRouteName(route), []store.OwnerRule{store.OwnerMaintainsRequestKeys})
				ctx = context.WithValue(ctx, mountKey{}, &mount{version: route.Version, route: &route, name: relationshipRouteName(route)})
				ctx = store.WithRequestViewerObserverForTest(ctx, observation.observe)
				if err := store.AsOwnerIn(ctx, tour.served.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
					return q.QueryRow(ctx, `select count(*) from issues`).Scan(new(int))
				}); err != nil {
					t.Fatal(err)
				}
				if err := observation.declaredForCallError(route, reads, login, false, proof); err == nil || !strings.Contains(err.Error(), "ran caller SQL") {
					t.Fatalf("external proof accepted ordinary owner SQL: %v", err)
				}
			}
		})
	}
}
