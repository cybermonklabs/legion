//go:build basebuild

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
	ossignal "os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	Past     bool              `json:"past,omitempty"`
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
	// storetest judges the statements of this process at its end, and learns from a database of its own which functions they call.
	storetest.Open(t)
	service := &contentCutoverService{signers: map[string]contentCutoverSigner{}}
	stopped := make(chan os.Signal, 1)
	ossignal.Notify(stopped, syscall.SIGTERM)
	defer ossignal.Stop(stopped)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]bool{"ready": true})
	})
	mux.HandleFunc("POST /headers", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Name   string `json:"name"`
			Method string `json:"method"`
			Path   string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "invalid header request", http.StatusBadRequest)
			return
		}
		service.mu.Lock()
		signer, found := service.signers[input.Name]
		service.mu.Unlock()
		if !found || input.Method != signer.method || input.Path != signer.path {
			http.Error(w, "header request does not name an exported case", http.StatusBadRequest)
			return
		}
		headers := http.Header{}
		if signer.caller != nil {
			signed := signer.caller.caller.Signed(t, input.Method, testServerURL+input.Path, signer.token)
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
		t.Fatal("fixture service ended before SIGTERM")
	}
}

func contentCutoverSeed(t, lifetime *testing.T, databaseURL string, service *contentCutoverService) contentCutoverExport {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open the supplied isolated fixture database: %v", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the supplied isolated fixture database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatalf("build the search indexes of the supplied isolated fixture database: %v", err)
	}
	world, tour, environment, stop := contentCutoverWorld(t, lifetime, database)
	defer stop()
	world.seed(t)
	cut := contentCutoverPast(t, world)
	run := contentCutoverRunWithoutItsSource(t, world)
	awaitSettledDocuments(t, database)
	world.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, database)
	drainSearchItems(t, t.Context(), database)
	exported := contentCutoverExport{Env: environment, Values: maps.Clone(world.values)}
	exported.Values["document"] = world.values["spec"]
	routes := map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		if contentSecurityRoute(route) {
			routes[route.Method+" "+route.Pattern] = route
		} else if declaredClass(route).AsOf == asOfAnswers {
			t.Fatalf("%s %s answers as_of and no case reads it", route.Method, route.Pattern)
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
			// The drive's stream belongs to its broker's caller, whom a named person cannot stand in for.
			if !driven && route.Pattern != "/api/v2/going-requests/{id}/stream" {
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
		if strings.Contains(route.Pattern, "/deliveries/{attempt}/") {
			// A session takes an attempt of the last minute alone, and the second server is asked later than that.
			seedExec(t, database, "date the attempt ahead", `
				update message_deliveries set created_at = now() + interval '1 hour' where message_id = $1::uuid`, request.Path["id"])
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
		}
		cases := []contentCutoverCase{item}
		if name == "GET /api/v1/asks/open" {
			// A question whose document is younger than the asked moment has no project there, so only this list can hold it.
			item.Name += " by the session that asked"
			item.Path = "/api/v1/asks/open?author_session=" + driveSession
			cases = append(cases, item)
		}
		if declaredClass(route).AsOf == asOfAnswers {
			for _, item := range slices.Clone(cases) {
				item.Name += " at a past moment"
				item.Past = true
				item.Path = withAsOf(t, item.Path, cut)
				if !item.Keyword {
					item.Volatile = nil
				}
				cases = append(cases, item)
			}
		}
		for _, item := range cases {
			service.signers[item.Name] = contentCutoverSigner{method: item.Method, path: item.Path, token: request.As.Token, caller: request.As.Broker}
		}
		exported.Cases = append(exported.Cases, cases...)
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
	// The census leaves the reads of references to another owner, and a person's run gives its saved answer there too.
	for _, version := range []string{"/api/v1", "/api/v2"} {
		read := http.MethodGet + " " + version + "/references"
		item := contentCutoverCase{
			Name: read + " of a run whose source is gone", Route: read, Method: http.MethodGet,
			Path:    version + "/references?from=" + url.QueryEscape(run),
			Headers: http.Header{"X-Dispatch-User": {drivePerson}}, Status: http.StatusOK,
		}
		service.signers[item.Name] = contentCutoverSigner{method: item.Method, path: item.Path}
		exported.Cases = append(exported.Cases, item)
		exported.Routes = append(exported.Routes, read)
	}
	awaitSettledDocuments(t, database)
	awaitBackgroundWrites(t, tour.served)
	stop()
	database.TextVersionsReachMargin = asOfReachMargin
	fillOfflineTextVersionsPast(t, database, cut)
	database.Pool.Close()
	return exported
}

// contentCutoverRunWithoutItsSource is the address of a person's run whose answer was made from a document that is gone.
func contentCutoverRunWithoutItsSource(t *testing.T, world *driveWorld) string {
	t.Helper()
	served := directServer(world.rig.deps)
	document := emptyDocument(t, world.rig.handler, world.values["issue"], "What the answer found").ID
	awaitSettled(t, world.raw, document)
	run, err := served.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: drivePerson}, world.values["project"], "Which words did the answer use?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if err := served.recordGoingSources(t.Context(), run.ID, []going.Hit{{Kind: "document", ID: document}}, nil, nil); err != nil {
		t.Fatalf("record the document that run %s found: %v", run.ID, err)
	}
	if _, err := appendGoingEvent(t.Context(), world.raw.Pool, run.ID, going.Text("The words that the answer used.")); err != nil {
		t.Fatalf("store the answer of run %s: %v", run.ID, err)
	}
	if removed := removeDocument(t, world.rig.handler, document); removed.Code >= http.StatusMultipleChoices {
		t.Fatalf("remove the document that run %s found: %d %s", run.ID, removed.Code, removed.Body)
	}
	return "dispatch://" + graphstore.KindInteraction + "/" + run.ID
}

func contentCutoverPast(t *testing.T, world *driveWorld) asof.Cut {
	t.Helper()
	askedOwners := func(asked string) (issue, document string) {
		t.Helper()
		title := "Dated after the past moment, asked " + asked + " it"
		issue = decodeBody[model.Issue](t, world.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": world.values["project"], "title": title, "force": true,
		}, http.StatusCreated)).Key
		document = createProjectDocument(t, world.rig.handler, world.values["project"], "asked-"+asked+".md", "# "+title+"\n").ID
		for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/artifacts/" + document} {
			world.asSession(t, driveSession, http.MethodPost, owner+"/asks", map[string]any{
				"question": "Is this asked " + asked + " the past moment?", "asked_of": drivePerson,
			}, http.StatusCreated)
		}
		return issue, document
	}
	issue, document := askedOwners("before")
	guide := "/api/v1/artifacts/" + world.values["guide"]
	world.as(t, "alice", http.MethodPost, guide+"/comments", map[string]any{"body": "The guide as it stood at the past moment."}, http.StatusCreated)
	world.asSession(t, driveSession, http.MethodPost, guide+"/asks", map[string]any{
		"question": "Does the guide stand at the past moment?", "asked_of": drivePerson,
	}, http.StatusCreated)
	cut := databaseCut(t, world.raw)
	awaitDatabasePast(t, world.raw, cut.Time())
	seedExec(t, world.raw, "date the issue's states after the cut", `
		update events set created_at = clock_timestamp() where issue_key = $1 and type = any($2)`, issue, asof.IssueStateTypes())
	seedExec(t, world.raw, "date the document after the cut", `update artifacts set created_at = clock_timestamp() where id = $1`, document)
	askedOwners("after")
	return cut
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
		case r.Method == http.MethodPost && r.URL.Path == "/v1/interests/unsubscribe":
			var input struct {
				Topics []string `json:"topics"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				http.Error(w, "topics are required", http.StatusBadRequest)
				return
			}
			// Each compared server is asked to end the same subscription, so the first request leaves it to the second.
			WriteJSON(w, http.StatusOK, map[string][]string{"removed": input.Topics})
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
		store: database, testHooks: true, identityCache: identity.NewCache(entries),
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
		brokerTokens: broker, serviceTokens: issuer, rewriteModel: stand, exported: true,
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
		"DISPATCH_SERVER_URL": testServerURL, "DISPATCH_AGENT_TOKEN": "agent-token",
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": "20ms",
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
	for _, member := range readRowDrives[route.Method+" "+route.Pattern].volatile {
		paths = append(paths, member.path)
	}
	return paths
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
