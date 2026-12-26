package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type contentCutoverCase struct {
	Name     string            `json:"name"`
	Route    string            `json:"route"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Body     string            `json:"body"`
	Headers  http.Header       `json:"headers"`
	Status   int               `json:"status"`
	Volatile []string          `json:"volatile,omitempty"`
	Keyword  bool              `json:"keyword"`
	Capture  map[string]string `json:"capture,omitempty"`
	Setup    bool              `json:"setup,omitempty"`
}

type contentCutoverExport struct {
	Env    map[string]string    `json:"env"`
	Cases  []contentCutoverCase `json:"cases"`
	Routes []string             `json:"routes"`
	Values map[string]string    `json:"values"`
}

type contentCutoverSigner struct {
	method, path, token string
	caller              *brokerCaller
}

type contentCutoverService struct {
	mu      sync.Mutex
	signers map[string]contentCutoverSigner
}

func TestContentCutoverFixtureService(t *testing.T) {
	output := os.Getenv("DISPATCH_CONTENT_CUTOVER_FIXTURE_ENV_FILE")
	if output == "" {
		t.Skip("DISPATCH_CONTENT_CUTOVER_FIXTURE_ENV_FILE selects the opt-in fixture service")
	}
	if !filepath.IsAbs(output) {
		t.Fatal("DISPATCH_CONTENT_CUTOVER_FIXTURE_ENV_FILE must be an absolute scratch path")
	}
	service := &contentCutoverService{signers: map[string]contentCutoverSigner{}}
	stopped := make(chan struct{})
	var stopOnce sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]bool{"ready": true})
	})
	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		stopOnce.Do(func() { close(stopped) })
	})
	mux.HandleFunc("POST /headers", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Name   string `json:"name"`
			Method string `json:"method"`
			URL    string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "invalid header request", http.StatusBadRequest)
			return
		}
		service.mu.Lock()
		signer, found := service.signers[input.Name]
		service.mu.Unlock()
		target, err := url.Parse(input.URL)
		if !found || err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.User != nil || target.Fragment != "" || input.Method != signer.method || target.RequestURI() != signer.path {
			http.Error(w, "header request does not name an exported loopback case", http.StatusBadRequest)
			return
		}
		headers := http.Header{}
		if signer.caller != nil {
			signed := signer.caller.caller.Signed(t, input.Method, input.URL, signer.token)
			headers.Set("Authorization", signed.Header.Get("Authorization"))
			headers.Set("DPoP", signed.Header.Get("DPoP"))
		}
		WriteJSON(w, http.StatusOK, headers)
	})
	mux.HandleFunc("POST /seed", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			DatabaseURL string `json:"database_url"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil || strings.TrimSpace(input.DatabaseURL) == "" {
			http.Error(w, "database_url is required", http.StatusBadRequest)
			return
		}
		service.mu.Lock()
		defer service.mu.Unlock()
		var exported contentCutoverExport
		if !t.Run("seed-"+strconv.Itoa(len(service.signers)), func(seed *testing.T) {
			exported = contentCutoverSeed(seed, t, input.DatabaseURL, service)
		}) {
			http.Error(w, "fixture materialization failed; see fixture test output", http.StatusInternalServerError)
			return
		}
		WriteJSON(w, http.StatusOK, exported)
	})
	listener := httptest.NewServer(mux)
	defer listener.Close()
	if err := os.WriteFile(output, []byte("DISPATCH_CONTENT_CUTOVER_FIXTURE_URL="+listener.URL+"\n"), 0o600); err != nil {
		t.Fatalf("publish fixture URL: %v", err)
	}
	t.Logf("content cutover fixture ready: %s; env file: %s", listener.URL, output)
	select {
	case <-stopped:
	case <-testwait.Context(t).Done():
		t.Fatal("fixture service ended before POST /shutdown")
	}
}

func contentCutoverSeed(t, lifetime *testing.T, databaseURL string, service *contentCutoverService) contentCutoverExport {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL, store.WithPoolBudget(store.MinBudget()))
	if err != nil {
		t.Fatalf("open the supplied isolated fixture database: %v", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the supplied isolated fixture database: %v", err)
	}
	world, tour, environment, stop := contentCutoverWorld(t, lifetime, database)
	defer stop()
	world.seed(t)
	awaitSettledDocuments(t, database)
	world.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, database)
	fillCoverageCounts(t, database)
	drainSearchItems(t, t.Context(), database)
	exported := contentCutoverExport{Env: environment, Values: maps.Clone(world.values)}
	exported.Values["document"] = world.values["spec"]
	routes := map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		if contentSecurityRoute(route) {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		route := routes[name]
		var request tourRequest
		var status int
		var found bool
		if route.Method == http.MethodGet {
			drive, driven := readRowDrives[name]
			if !driven {
				drive, driven = getWriteDrives[name]
			}
			if driven && (drive.status == 0 || drive.status >= 200 && drive.status < 300) {
				target := world.fill(t, drive.target)
				parsed, err := url.Parse(target)
				if err != nil {
					t.Fatal(err)
				}
				request = tourRequest{Query: parsed.Query(), As: tourPerson(drivePerson)}
				request.Path = contentCutoverPathValues(t, route, parsed.EscapedPath())
				status, found = http.StatusOK, true
			}
		}
		if !found {
			request, status, found = contentRouteFixture(t, tour, route)
		}
		if !found {
			missing = append(missing, name)
			continue
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			if route.Method != http.MethodPost || !strings.HasSuffix(route.Pattern, "/artifacts/{id}/restores") || status != http.StatusConflict {
				t.Fatalf("%s has no successful authorized fixture: expected status %d", name, status)
			}
		}
		sending := tour.request(t, route, request, "")
		body, err := io.ReadAll(sending.Body)
		if err != nil {
			t.Fatalf("materialize %s body: %v", name, err)
		}
		_ = sending.Body.Close()
		item := contentCutoverCase{Name: name, Route: name, Method: route.Method, Path: sending.URL.RequestURI(), Body: string(body), Headers: sending.Header.Clone(), Status: status}
		if request.As.Broker != nil {
			item.Headers.Del("Authorization")
			item.Headers.Del("DPoP")
		}
		if item.Headers.Get("X-Dispatch-User") == "" && item.Headers.Get("Authorization") == "" && request.As.Broker == nil {
			item.Headers.Set("X-Dispatch-User", "alice")
		}
		service.signers[item.Name] = contentCutoverSigner{method: item.Method, path: item.Path, token: request.As.Token, caller: request.As.Broker}
		if status != http.StatusConflict {
			item.Volatile = contentCutoverVolatile(route)
			item.Capture = contentCutoverCaptures(route, len(exported.Cases))
		}
		item.Keyword = route.Method == http.MethodGet && (strings.Contains(route.Pattern, "/search-results") || strings.HasSuffix(route.Pattern, "/search") || strings.HasSuffix(route.Pattern, "/search/results"))
		if item.Keyword {
			separator := "?"
			if strings.Contains(item.Path, "?") {
				separator = "&"
			}
			item.Path += separator + "keywords_only=true"
			signer := service.signers[item.Name]
			signer.path = item.Path
			service.signers[item.Name] = signer
		}
		exported.Cases = append(exported.Cases, item)
	}
	if len(missing) != 0 {
		t.Fatalf("owned mounted content routes have no real fixture:\n%s", strings.Join(missing, "\n"))
	}
	seen := map[string]bool{}
	for _, item := range exported.Cases {
		route, mounted := routes[item.Route]
		if !mounted || !contentSecurityRoute(route) || item.Setup {
			t.Fatalf("case %q is not an owned mounted comparison route", item.Name)
		}
		seen[item.Route] = true
	}
	exported.Routes = slices.Sorted(maps.Keys(seen))
	if !slices.Equal(exported.Routes, slices.Sorted(maps.Keys(routes))) {
		t.Fatal("materialized case routes differ from the owned mounted content census")
	}
	awaitSettledDocuments(t, database)
	awaitBackgroundWrites(t, tour.served)
	stop()
	database.Pool.Close()
	return exported
}

func contentCutoverWorld(t, lifetime *testing.T, database *store.Store) (*driveWorld, *routeTour, map[string]string, func()) {
	t.Helper()
	github := &driveGitHub{}
	githubBase := github.serve(lifetime)
	upstream, err := url.Parse(githubBase)
	if err != nil {
		t.Fatal(err)
	}
	fallback := httputil.NewSingleHostReverseProxy(upstream)
	tourGit := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tourGit.mu.Lock()
		handler := tourGit.answers[r.Method+" "+r.URL.Path]
		tourGit.mu.Unlock()
		if handler != nil {
			handler(w, r)
			return
		}
		fallback.ServeHTTP(w, r)
	}))
	testcleanup.Add(lifetime, githubServer.Close)
	fakeURL, listener := newFakeListener(lifetime, nil, []map[string]any{
		{"session_id": driveSession, "title": "The drive's session", "roles": []string{"implementer"}, "capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli()},
		{"session_id": tourRecipient, "title": "tour recipient", "roles": []string{}, "capabilities": []string{"aside", "btw", "steer"}, "state": "live", "last_seen": time.Now().UnixMilli()},
	})
	listenerTarget, err := url.Parse(fakeURL)
	if err != nil {
		t.Fatal(err)
	}
	listenerProxy := httputil.NewSingleHostReverseProxy(listenerTarget)
	listenerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.mu.Lock()
			encoded, err := json.Marshal(listener.sessions)
			listener.mu.Unlock()
			if err != nil {
				lifetime.Error(err)
				http.Error(w, "invalid session fixture", http.StatusInternalServerError)
				return
			}
			writeSessionRecord(lifetime, w, string(encoded), strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input struct {
				Target string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Target == "" {
				http.Error(w, "target_session is required", http.StatusBadRequest)
				return
			}
			WriteJSON(w, http.StatusOK, map[string]string{"event_id": "content-cutover-envelope", "recipient": input.Target, "state": "connected"})
		default:
			listenerProxy.ServeHTTP(w, r)
		}
	}))
	testcleanup.Add(lifetime, listenerServer.Close)
	broker := ciphertokentest.NewStubBroker(lifetime)
	issuer := newServiceTokenIssuer(lifetime)
	verifier := issuer.discoveredVerifier(t)
	stand := modeltest.New(lifetime,
		modeltest.Rule{Contains: tourContentWriteInstructions, Reply: modeltest.Reply{Text: `{"body":"Which store keeps these records?","options":[{"label":"Postgres","description":"The store Dispatch runs on."},{"label":"Files","description":"A directory beside it."}],"multiple":false,"kept":[]}`}},
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	pemText := fixtureAppPEM(lifetime)
	entries := clocktest.New(time.Now())
	handler, deps, served, stop := newStoppableTestServer(t, testServerOptions{
		store: database, testHooks: true, searchItemsWorkerRuns: true, identityCache: identity.NewCache(entries),
		app: &auth.AppConfig{ClientID: driveAppClientID, PEM: pemText}, githubAPIBase: githubServer.URL,
		githubOAuth:  githuboauth.New(driveAppClientID, driveAppClientSecret, githubServer.URL, githubServer.URL),
		brokerTokens: stubBrokerTokens(t, broker), envoyURL: listenerServer.URL, oidc: verifier,
		accessAccounts: []ServiceSubject{{Subject: tourAccessAccount}}, privacyStores: privacyTestStores(),
		exclusionRosterReaders: map[string]string{tourExclusionProject: tourExclusionService, "NOROSTER": tourExclusionService},
		rewriteDefine:          NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		ciStamps:               stampedCIStamps{}, podView: &fakePodReader{},
	})
	testcleanup.Add(t, stop)
	rig := &brokerTokenRig{handler: handler, deps: deps, database: database, broker: broker, served: served}
	world := &driveWorld{rig: rig, raw: database, github: github, caller: newBrokerCaller(t), values: map[string]string{}, entries: entries}
	seedPeople(t, database, drivePerson)
	world.mintTokens(t)
	tour := &routeTour{handler: handler, database: database, served: served, listener: listener, github: tourGit,
		brokerTokens: broker, serviceTokens: issuer, rewriteModel: stand,
		personToken:    personalTokenOwnedBy(t, database, "alice", model.ScopePerson),
		scopelessToken: personalTokenOwnedBy(t, database, "alice"), routes: map[string]apiRoute{}, statements: &statementCounter{},
	}
	for _, route := range served.routes() {
		if route.v2Bound() {
			tour.routes[route.Method+" "+route.Pattern] = route
		}
	}
	tokenPath := filepath.Join(lifetime.TempDir(), "listener-broker-account-token")
	if err := os.WriteFile(tokenPath, []byte(credentialTestAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		"DISPATCH_AGENT_TOKEN": "agent-token", "DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": "20ms",
		"DISPATCH_TEST_EMBEDDER_OFF": "1", "DISPATCH_APP_CLIENT_ID": driveAppClientID,
		"DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": githubServer.URL,
		"DISPATCH_GITHUB_WEB_ORIGIN": githubServer.URL, "ENVOY_URL": listenerServer.URL, "ENVOY_ACCOUNT_TOKEN_FILE": tokenPath,
		"DISPATCH_AGENT_SECRETS_URL": broker.Server.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenPath,
		"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": serviceTokenAudience,
		"DISPATCH_ACCESS_ACCOUNTS": tourAccessAccount, "DISPATCH_PRIVACY_STORES": "archive/" + privacyTestStoreSubject,
		"DISPATCH_EXCLUSION_ROSTER_READERS": tourExclusionProject + "=" + tourExclusionService + " NOROSTER=" + tourExclusionService,
		"DISPATCH_TEST_MODEL_URL":           stand.URL, "DISPATCH_REWRITE_DEFINE_MODEL_KIND": "anthropic",
		"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT": "stand-in", "DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": "10000000",
	}
	return world, tour, environment, stop
}

func contentCutoverPathValues(t *testing.T, route apiRoute, target string) map[string]string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
	request := httptest.NewRequest(route.Method, target, nil)
	mux.ServeHTTP(httptest.NewRecorder(), request)
	if request.Pattern == "" {
		t.Fatalf("read drive %s does not match %s", target, route.Pattern)
	}
	values := map[string]string{}
	for _, name := range patternWildcards(route.Pattern) {
		values[name] = request.PathValue(name)
	}
	return values
}

func contentCutoverVolatile(route apiRoute) []string {
	var paths []string
	if drive, found := readRowDrives[route.Method+" "+route.Pattern]; found {
		for _, member := range drive.volatile {
			paths = append(paths, member.path)
		}
	}
	if route.Method == http.MethodGet {
		slices.Sort(paths)
		return slices.Compact(paths)
	}
	var visit func(reflect.Type, string, int)
	visit = func(typ reflect.Type, path string, depth int) {
		if typ == nil || depth > 12 {
			return
		}
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ == reflect.TypeFor[time.Time]() {
			if path != "" {
				paths = append(paths, path)
			}
			return
		}
		switch typ.Kind() {
		case reflect.Slice, reflect.Array:
			visit(typ.Elem(), contentCutoverJoin(path, "*"), depth+1)
		case reflect.Struct:
			for index := range typ.NumField() {
				field := typ.Field(index)
				if field.PkgPath != "" {
					continue
				}
				name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
				if name == "-" {
					continue
				}
				if field.Anonymous && name == "" {
					visit(field.Type, path, depth+1)
					continue
				}
				if name == "" {
					name = field.Name
				}
				visit(field.Type, contentCutoverJoin(path, name), depth+1)
			}
		}
	}
	visit(reflect.TypeOf(route.shape().Response), "", 0)
	slices.Sort(paths)
	return slices.Compact(paths)
}

func contentCutoverJoin(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "." + name
}

func contentCutoverCaptures(route apiRoute, index int) map[string]string {
	if route.Method != http.MethodPost {
		return nil
	}
	paths := map[string]string{}
	typ := reflect.TypeOf(route.shape().Response)
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == nil || typ.Kind() != reflect.Struct {
		return nil
	}
	for fieldIndex := range typ.NumField() {
		field := typ.Field(fieldIndex)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if (name == "id" || name == "search_id") && field.Type.Kind() == reflect.String {
			paths[fmt.Sprintf("created_%d_%s", index, name)] = name
		}
	}
	return paths
}

func contentRouteFixture(t *testing.T, tour *routeTour, route apiRoute) (tourRequest, int, bool) {
	t.Helper()
	if request, status, found := contentLegacyFixture(t, tour, route); found {
		return request, status, true
	}
	pattern := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	method := route.Method
	if route.Version == apiV1 && !route.columns && route.Successor.Pattern != "" {
		pattern, method = route.Successor.Pattern, route.Successor.Method
	}
	steps := tourSteps()
	for _, step := range steps {
		if step.Method != method || step.Pattern != pattern || step.Status < 200 || step.Status >= 300 {
			continue
		}
		if pattern == "/comments/{id}/state" || pattern == "/asks/{id}/state" || pattern == "/me/marks/{kind}/{id}" {
			continue
		}
		request := step.Setup(t, tour)
		if route.Version == apiV1 {
			request = contentLegacyAdapt(t, tour, route, request)
		}
		for _, wildcard := range patternWildcards(route.Pattern) {
			if request.Path[wildcard] == "" {
				return tourRequest{}, 0, false
			}
		}
		return request, step.Status, true
	}
	return tourRequest{}, 0, false
}

func contentLegacyAdapt(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	if request.Path == nil {
		request.Path = map[string]string{}
	}
	for successorName, binding := range route.Successor.Path {
		if strings.HasPrefix(binding, "{") && strings.HasSuffix(binding, "}") {
			request.Path[strings.TrimSuffix(strings.TrimPrefix(binding, "{"), "}")] = request.Path[successorName]
		}
	}
	if strings.HasSuffix(route.Pattern, "/reply") && request.As.Token == "" {
		request.As = tourBearer("agent-token")
	}
	if strings.Contains(route.Pattern, "/handoffs/{phase}") {
		if body, ok := request.Body.(map[string]any); ok {
			body = maps.Clone(body)
			request.Path["phase"], _ = body["phase"].(string)
			delete(body, "phase")
			request.Body = body
		}
	}
	if strings.Contains(route.Pattern, "/artifacts/{slug}/") {
		id := request.Path["id"]
		var issue, project, slug string
		if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, ''), coalesce(project_key, ''), slug from artifacts where id = $1::uuid`, id).Scan(&issue, &project, &slug); err != nil {
			t.Fatal(err)
		}
		request.Path["slug"] = slug
		if strings.Contains(route.Pattern, "/projects/") {
			request.Path["key"] = project
		} else {
			request.Path["key"] = issue
		}
	}
	return request
}

func contentLegacyFixture(t *testing.T, tour *routeTour, route apiRoute) (tourRequest, int, bool) {
	t.Helper()
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	alice := tourPerson("alice")
	request := tourRequest{As: alice, Path: map[string]string{}}
	ok := func(status int) (tourRequest, int, bool) { return request, status, true }
	if route.Method == http.MethodPost && path == "/artifacts/{id}/restores" {
		request.Path["id"] = tour.issue(t).Document
		return ok(http.StatusConflict)
	}
	if route.Method == http.MethodPut && path == "/comments/{id}/state" {
		request.Path["id"], request.Body = tour.comment(t, tour.issue(t)), map[string]any{"state": "resolved"}
		return ok(http.StatusOK)
	}
	if route.Method == http.MethodPut && path == "/asks/{id}/state" {
		request.Path["id"], request.Body = tour.ask(t, tour.issue(t)), map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}
		return ok(http.StatusOK)
	}
	if path == "/me/marks/{kind}/{id}" {
		issue := tour.issue(t)
		request.Path["kind"], request.Path["id"] = "issue", issue.Key
		if route.Method == http.MethodPatch {
			request.Body = map[string]any{"pinned": true}
		}
		return ok(http.StatusOK)
	}
	if route.Version != apiV1 {
		return tourRequest{}, 0, false
	}
	switch {
	case route.Method == http.MethodPost && strings.HasPrefix(path, "/comments/{id}/") && slices.Contains([]string{"accept", "reject", "resolve", "reopen"}, strings.TrimPrefix(path, "/comments/{id}/")):
		action := strings.TrimPrefix(path, "/comments/{id}/")
		issue := tour.issue(t)
		switch action {
		case "accept":
			request.Path["id"] = tour.suggestion(t, issue, true)
		case "reject":
			request.Path["id"] = tour.suggestion(t, issue, false)
		case "reopen":
			request.Path["id"] = tour.resolvedComment(t, issue)
		default:
			request.Path["id"] = tour.comment(t, issue)
		}
		request.Body = map[string]any{}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && slices.Contains([]string{"/asks/{id}/answer", "/asks/{id}/decline", "/asks/{id}/resolve"}, path):
		request.Path["id"] = tour.ask(t, tour.issue(t))
		switch path {
		case "/asks/{id}/answer":
			request.Body = map[string]any{"text": "Yes.", "expected_edited_at": nil}
		case "/asks/{id}/decline":
			request.Body = map[string]any{"note": "Decide it yourself."}
		default:
			request.Body = map[string]any{"kind": "resolved", "reason": "Settled on the issue."}
		}
		return ok(http.StatusOK)
	case path == "/me/issues/{key}/state":
		request.Path["key"], request.Body = tour.issue(t).Key, map[string]any{"pinned": true}
		return ok(http.StatusOK)
	case path == "/me/agents/{session_id}/state":
		request.Path["session_id"], request.Body = tourRecipient, map[string]any{"pinned": true}
		return ok(http.StatusOK)
	case path == "/me/documents/{id}/read" && route.Method == http.MethodPut:
		request.Path["id"], request.Body = tour.issue(t).Document, map[string]any{"version": 1}
		return ok(http.StatusOK)
	case path == "/me/threads/{id}/read":
		request.Path["id"], request.Body = tour.comment(t, tour.issue(t)), map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
		return ok(http.StatusNoContent)
	case strings.HasPrefix(path, "/me/asks/{id}/snooze"):
		request.Path["id"] = tour.ask(t, tour.issue(t))
		if route.Method == http.MethodPut {
			request.Body = map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
			return ok(http.StatusOK)
		}
		return ok(http.StatusNoContent)
	case strings.HasPrefix(path, "/me/inbox/"):
		body := map[string]any{}
		if strings.Contains(path, "read") {
			body["read_through"] = time.Now().UTC().Format(time.RFC3339Nano)
		} else {
			body["dismiss_through"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if strings.HasSuffix(path, "-by-type") {
			body["type"] = []string{"comment", "message"}
		}
		request.Body = body
		return ok(http.StatusOK)
	case path == "/asks/{id}/asked-of":
		request.Path["id"], request.Body = tour.ask(t, tour.issue(t)), map[string]any{"asked_of": "bob"}
		return ok(http.StatusOK)
	case path == "/asks/{id}/agreement":
		id := tour.ask(t, tour.issue(t))
		answer := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "Yes.", "expected_edited_at": nil}, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("seed answer agreement: %d %s", answer.Code, answer.Body)
		}
		events := answerEventIDsOf(t, tour.database, id)
		if len(events) == 0 {
			t.Fatal("answered fixture has no answer event")
		}
		request.Path["id"], request.Body = id, map[string]any{"answer_event_id": events[len(events)-1], "agreed": true}
		return ok(http.StatusOK)
	case strings.HasPrefix(path, "/projects/{key}/") && slices.Contains([]string{"default-assignee", "default-repository", "gated-steps", "proven-sessions"}, strings.TrimPrefix(path, "/projects/{key}/")):
		request.Path["key"] = tour.project(t)
		switch strings.TrimPrefix(path, "/projects/{key}/") {
		case "default-assignee":
			request.Body = map[string]any{"assignee": "alice"}
		case "default-repository":
			request.Body = map[string]any{"repo": "acme/widgets"}
		case "gated-steps":
			request.Body = map[string]any{"steps": []string{"spec"}}
		}
		return ok(http.StatusOK)
	case strings.Contains(path, "/spec-sources/{owner}/{repo}"):
		project, repo := tour.architectureSource(t)
		owner, name, _ := strings.Cut(repo, "/")
		request.Path = map[string]string{"key": project, "owner": owner, "repo": name}
		request.Body = map[string]any{"branch": "main"}
		if route.Method == http.MethodDelete {
			saved := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/"+repo, request.Body, "alice")
			if saved.Code != http.StatusOK {
				t.Fatalf("seed spec source: %d %s", saved.Code, saved.Body)
			}
			request.Body = nil
			return ok(http.StatusNoContent)
		}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-source/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/{owner}/{repo}/sync"):
		project, repo := tour.architectureSource(t)
		owner, name, _ := strings.Cut(repo, "/")
		request.Path = map[string]string{"key": project, "owner": owner, "repo": name}
		return ok(http.StatusOK)
	case path == "/results/{id}/retract":
		request.Path["id"], request.Body = tour.result(t, tour.issue(t)), map[string]any{"reason": "Recorded against the wrong commit."}
		return ok(http.StatusCreated)
	case path == "/messages/{id}/deliveries/{attempt}/accept":
		request.Path = map[string]string{"id": tour.directMessage(t), "attempt": "1"}
		request.Body, request.As = map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}}, tourBearer("agent-token")
		return ok(http.StatusOK)
	case path == "/issues/{key}/design-gates":
		issue := tour.issue(t)
		request.Path["key"], request.Body = issue.Key, map[string]any{"gates": []map[string]string{{"step": "spec", "artifact_id": issue.Document}}}
		return ok(http.StatusOK)
	}
	return tourRequest{}, 0, false
}
