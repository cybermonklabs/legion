package api

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// whoamiTarget is the route the rows below send each credential to: it resolves its caller once
// and answers 200 for every credential that resolves, and 401 for a request that presents none.
const whoamiTarget = "/api/v1/whoami"

// authCounts is how many observations the series holds under each credential label, read from
// registry's /metrics body as a scrape reads it (scrape). A label with none is absent.
func authCounts(t *testing.T, registry *metrics.Registry) map[authCredential]int64 {
	t.Helper()
	counts := map[authCredential]int64{}
	prefix := authSecondsMetric + `_count{credential="`
	for line := range strings.Lines(scrape(t, registry)) {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		label, count, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		if !ok {
			t.Fatalf("read the series' count line %q: it is not %s<label>\"} <count>", line, prefix)
		}
		value, err := strconv.ParseInt(count, 10, 64)
		if err != nil {
			t.Fatalf("read the series' count line %q: %v", line, err)
		}
		counts[authCredential(label)] = value
	}
	return counts
}

// requireAuthMoved fails unless the series' counts moved from before to after by want under each
// label, and by nothing under any other: what names the requests that moved them.
func requireAuthMoved(t *testing.T, what string, before, after, want map[authCredential]int64) {
	t.Helper()
	moved := map[authCredential]int64{}
	for label, count := range after {
		if by := count - before[label]; by != 0 {
			moved[label] = by
		}
	}
	if !maps.Equal(moved, want) {
		t.Errorf("%s moved the series' counts by %v, want %v", what, moved, want)
	}
}

// authRow is one request whose time on authentication a row reads: what it is, the credential it
// presents, the status it is answered with, and the call that sends it.
type authRow struct {
	name   string
	want   authCredential
	status int
	send   func() *httptest.ResponseRecorder
}

// requireTimedOnce sends the row's request to a server whose metrics registry is registry, and
// fails unless it was answered the row's status and the series moved by one observation, under the
// row's credential, and by nothing else.
func (row authRow) requireTimedOnce(t *testing.T, registry *metrics.Registry) {
	t.Helper()
	before := authCounts(t, registry)
	if response := row.send(); response.Code != row.status {
		t.Errorf("%s: status %d, want %d: %s", row.name, response.Code, row.status, response.Body.String())
	}
	requireAuthMoved(t, row.name, before, authCounts(t, registry), map[authCredential]int64{row.want: 1})
}

// declaredCredentialKinds is every credentialKind constant server.go declares, by name, with its
// value. The block declares them with iota, so each one's value is its place in the block; a
// block written any other way fails the test, which reads no other shape, rather than read a
// value wrong.
func declaredCredentialKinds(t *testing.T) map[string]credentialKind {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "server.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse server.go: %v", err)
	}
	kinds := map[string]credentialKind{}
	for _, declaration := range file.Decls {
		block, ok := declaration.(*ast.GenDecl)
		if !ok || block.Tok != token.CONST {
			continue
		}
		// typed and counted are what a spec with neither type nor value repeats of the spec
		// before it: whether it is a credentialKind, and whether its value is iota.
		var typed, counted bool
		for place, spec := range block.Specs {
			value := spec.(*ast.ValueSpec)
			if value.Type != nil || len(value.Values) > 0 {
				named, _ := value.Type.(*ast.Ident)
				typed = named != nil && named.Name == "credentialKind"
				counted = false
				if len(value.Values) == 1 {
					ident, ok := value.Values[0].(*ast.Ident)
					counted = ok && ident.Name == "iota"
				}
			}
			if !typed {
				continue
			}
			if !counted {
				t.Fatalf("server.go declares the credentialKind %s with a value other than iota: this test reads each kind's value as its place in an iota block, so read its value another way", value.Names[0].Name)
			}
			for _, name := range value.Names {
				kinds[name.Name] = credentialKind(place)
			}
		}
	}
	if len(kinds) == 0 {
		t.Fatal("server.go declares no credentialKind constant this test can read")
	}
	return kinds
}

// identityImplementations is the name of every type package identity gives a Login method, which
// is every Identity a deployment's sign-in can be (cmd/dispatch's requestIdentityFor).
func identityImplementations(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "identity", "*.go"))
	if err != nil {
		t.Fatalf("list package identity's files: %v", err)
	}
	var names []string
	files := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, declaration := range file.Decls {
			method, ok := declaration.(*ast.FuncDecl)
			if !ok || method.Recv == nil || method.Name.Name != "Login" {
				continue
			}
			receiver := method.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if named, ok := receiver.(*ast.Ident); ok {
				names = append(names, named.Name)
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("package identity declares no Login method this test can read")
	}
	slices.Sort(names)
	return names
}

// Every credential a request can present is timed under one of the series' labels: each
// credentialKind server.go declares, read from its source so a kind added there cannot be missed,
// under each sign-in a deployment can run, read from package identity's source the same way, and
// a request that presents no credential at all, which is none. Each sign-in's own browser
// credential is its own label, and a sign-in that reads nothing (NoBrowserIdentity) times every
// request under none.
func TestEveryCredentialKindHasAnAuthLabel(t *testing.T) {
	t.Parallel()
	signIns := map[string]struct {
		signIn identity.Identity
		label  authCredential
	}{
		"CookieIdentity":    {identity.CookieIdentity{}, authCookie},
		"HeaderIdentity":    {identity.HeaderIdentity{}, authHeader},
		"IAPIdentity":       {identity.IAPIdentity{}, authIAP},
		"NoBrowserIdentity": {identity.NoBrowserIdentity{}, authNone},
	}
	for _, name := range identityImplementations(t) {
		if _, ok := signIns[name]; !ok {
			t.Errorf("identity.%s is an Identity with no row here: give it one, with the label signInCredential gives the browser credential it reads", name)
		}
	}

	// carrying carries every browser credential a sign-in reads, and bare carries none.
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", 1, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	carrying := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)
	carrying.AddCookie(cookie)
	carrying.Header.Set(identity.IAPAssertionHeader, "an-assertion")
	carrying.Header.Set(identity.UserHeader, "alice@d.example")
	bare := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)

	for name, row := range signIns {
		if got := signInCredential(row.signIn, carrying); got != row.label {
			t.Errorf("%T (identity.%s) times a request carrying its credential under %q, want %q", row.signIn, name, got, row.label)
		}
		if got := signInCredential(row.signIn, bare); got != authNone {
			t.Errorf("%T (identity.%s) times a request that presents no credential under %q, want %q", row.signIn, name, got, authNone)
		}
	}
	for kindName, kind := range declaredCredentialKinds(t) {
		for name, row := range signIns {
			for _, request := range []*http.Request{carrying, bare} {
				if got := authCredentialOf(kind, row.signIn, request); !slices.Contains(authCredentials[:], got) {
					t.Errorf("%s under identity.%s maps to %q, which is no label of the series (%v): name it in authCredentialOf", kindName, name, got, authCredentials)
				}
			}
		}
	}
}

// authCredentials is every label the authentication-time series takes.
var authCredentials = [...]authCredential{
	authCookie, authIAP, authHeader, authPersonalToken, authBrokerToken, authSharedToken, authServiceToken, authNone,
}

// Each request is observed once, under the credential it presented: a sign-in cookie on a cookie
// server, a personal token, a broker-issued token, the shared token, a service-account token,
// header identity on a header server, an IAP assertion on an IAP server, and a request that
// presents nothing on a route that resolves its caller, which is none. An issue create, whose
// caller the sight gate resolves once for every layer behind it, is one observation, and so is a
// request that resolves its caller twice, and a write whose first attempt conflicts, which
// resolves its caller once, before its two attempts. Each row reads the series before and after
// its one request, so the requests a server's setup sends are counted apart.
func TestEachRequestIsTimedOnceUnderItsCredential(t *testing.T) {
	t.Parallel()
	t.Run("on a header server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		issuer := newServiceTokenIssuer(t)
		handler, _, _ := newTestServer(t, testServerOptions{metrics: registry, oidc: issuer.verifier(t)})
		personal := mintAgentToken(t, handler).Token
		serviceAccount := issuer.mint(t, serviceTokenAudience)
		for _, row := range []authRow{
			{"header identity", authHeader, http.StatusOK, func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, whoamiTarget, nil, "alice")
			}},
			{"a personal token", authPersonalToken, http.StatusOK, func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, whoamiTarget, nil, personal)
			}},
			{"the shared token", authSharedToken, http.StatusOK, func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, whoamiTarget, nil, "agent-token")
			}},
			{"a service-account token", authServiceToken, http.StatusOK, func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, whoamiTarget, nil, serviceAccount)
			}},
			{"no credential", authNone, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, whoamiTarget, nil, "")
			}},
		} {
			row.requireTimedOnce(t, registry)
		}
	})
	t.Run("on a cookie server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		database := storetest.Open(t)
		sessions := peoplestore.NewPgSessionStore(database.Pool)
		// The cookie identity, counting its lookups, so a row can show how many times its request
		// resolved its caller.
		logins := &countedLogins{Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}}
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, metrics: registry, identity: logins, testHooks: true})
		const person = "alice@d.example"
		seedPeople(t, database, person)
		generation, err := sessions.EnsureSession(context.Background(), person)
		if err != nil {
			t.Fatalf("establish the session: %v", err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
		if err != nil {
			t.Fatalf("parse the session cookie: %v", err)
		}
		send := func(to http.Handler, method, target string, body any) *httptest.ResponseRecorder {
			request := newDispatchRequest(t, method, target, body, "")
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			to.ServeHTTP(response, request)
			return response
		}
		signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
			return send(handler, method, target, body)
		}

		authRow{"a sign-in cookie", authCookie, http.StatusOK, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodGet, whoamiTarget, nil)
		}}.requireTimedOnce(t, registry)

		if created := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); created.Code != http.StatusCreated {
			t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
		}
		// The sight gate decides the caller once for every layer behind it and the handler
		// (resolvedCallerKey), so a route of the table resolves its caller once.
		looked := logins.looked.Load()
		authRow{"an issue create", authCookie, http.StatusCreated, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Timed once"})
		}}.requireTimedOnce(t, registry)
		if resolved := logins.looked.Load() - looked; resolved != 1 {
			t.Errorf("the issue create resolved its caller %d times, want once: the sight gate decides it for the request", resolved)
		}
		// A request that resolves its caller twice, through timeAuth as a row of the table mounts
		// it, with nothing deciding the caller between the two: the row shows one observation of
		// several resolutions.
		twice := served.timeAuth(func(w http.ResponseWriter, r *http.Request) {
			for range 2 {
				if _, _, err := served.optionalActor(r); err != nil {
					t.Errorf("resolve the signed-in caller: %v", err)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		})
		looked = logins.looked.Load()
		authRow{"a request that resolves its caller twice", authCookie, http.StatusNoContent, func() *httptest.ResponseRecorder {
			return send(twice, http.MethodGet, whoamiTarget, nil)
		}}.requireTimedOnce(t, registry)
		if resolved := logins.looked.Load() - looked; resolved != 2 {
			t.Errorf("the request resolved its caller %d times, want 2: the row shows one observation of several resolutions", resolved)
		}
		// A write whose cookie caller no gate in front of it resolves (a sightDeployment row that
		// states no scope), whose first attempt meets an armed serialization failure: the caller
		// is resolved once, before the attempts (resolveCallerBeforeWriteAttempts), and both
		// attempts read that one caller.
		const agePath, agedRepository = "/api/v1/github/_test/age", "example/aged"
		seedExec(t, database, "record a repository's visibility for the age hook to age", `
			insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
			values ($1, 4242, 'PUBLIC', 0, now())`, agedRepository)
		armed := signedIn(http.MethodPost, "/api/v1/writes/_test/conflicts", map[string]any{
			"method": http.MethodPost, "path": agePath, "sqlstate": "40001", "attempts": 1,
			"place": store.BeforeFirstWrite, "transaction": 1,
		})
		if armed.Code != http.StatusCreated {
			t.Fatalf("arm the age hook's conflict: status=%d body=%s", armed.Code, armed.Body.String())
		}
		fault := decodeBody[writeConflictArmed](t, armed).ID
		looked = logins.looked.Load()
		authRow{"a write whose first attempt conflicts", authCookie, http.StatusNoContent, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodPost, agePath, map[string]any{"kind": "visibility", "repository": agedRepository, "age_ms": 0})
		}}.requireTimedOnce(t, registry)
		if resolved := logins.looked.Load() - looked; resolved != 1 {
			t.Errorf("the write resolved its caller %d times over its attempts, want once, before them", resolved)
		}
		read := signedIn(http.MethodGet, "/api/v1/writes/_test/attempts?"+url.Values{"method": {http.MethodPost}, "path": {agePath}}.Encode(), nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the write's attempts: status=%d body=%s", read.Code, read.Body.String())
		}
		attempts := decodeBody[writeAttemptsAnswer](t, read).Attempts
		if len(attempts) != 2 || attempts[0].Attempt != 1 || attempts[1].Attempt != 2 ||
			attempts[0].RequestID != attempts[1].RequestID ||
			attempts[0].CaseID != fault || attempts[0].SQLState != "40001" ||
			attempts[1].CaseID != "" || attempts[1].Status != http.StatusNoContent {
			t.Errorf("the write's attempts are %+v, want two of one request: the first refused by the armed conflict %s, the second answering 204", attempts, fault)
		}
	})
	t.Run("on a server whose agents present the broker's tokens", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		rig := newBrokerTokenRigOn(t, testServerOptions{metrics: registry})
		caller := newBrokerCaller(t)
		const presented = "a-token-the-broker-holds-live"
		rig.broker.Says(presented, liveNamedToken(caller.jkt))
		authRow{"a broker-issued token", authBrokerToken, http.StatusOK, func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodGet, whoamiTarget, presented, nil))
		}}.requireTimedOnce(t, registry)
	})
	t.Run("on an IAP server", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		database := storetest.Open(t)
		keys := newIAPSocketKeys(t, database, clock.Real())
		handler, _, _ := newTestServer(t, testServerOptions{store: database, metrics: registry, identity: keys.identity})
		assertion := keys.assertion(t, time.Now().Add(9*time.Minute))
		authRow{"an IAP assertion", authIAP, http.StatusOK, func() *httptest.ResponseRecorder {
			request := newDispatchRequest(t, http.MethodGet, whoamiTarget, nil, "")
			maps.Copy(request.Header, assertion)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}}.requireTimedOnce(t, registry)
	})
}

// newAuthSocketRig is a documentSocketTokenRig (newDocumentSocketTokenRig) whose server registers
// its metrics on registry, and whose document socket's upgrade is timed where the API reads its
// sign-in (refuseDocumentSocketCredential). The API's Identity is the cookie identity counting its
// lookups (rig.logins), which is every socket check's once the setup's requests have answered;
// the checks run on fake, the server's clock, every check. It has no broker: no row here presents
// a broker-issued token.
func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry) *documentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &documentSocketTokenRig{sessions: peoplestore.NewPgSessionStore(database.Pool)}
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions}
	rig.logins = &countedLogins{Identity: person}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: rig.logins, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
		Metrics: registry,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	rig.api = mux
	rig.sockets = &servedSockets{finished: make(map[string]chan struct{})}
	rig.server = httptest.NewServer(rig.sockets.serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.server.Close)

	seedPeople(t, database, documentSocketPerson)
	generation, err := rig.sessions.EnsureSession(context.Background(), documentSocketPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(documentSocketPerson, generation, testSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return rig
}

// A socket's upgrade is observed once, under the credential that opened it, and the checks of
// its caller the open socket makes are observed never: the live socket and the document socket
// each open with a sign-in cookie, and 20 of the server's checks of the open socket, each of
// which looks the cookie up again (resolvedThrough, which waits for each check's lookup to return
// on a fake the row moves a check at a time), leave the series where the upgrade left it.
func TestASocketUpgradeIsTimedOnceAndItsChecksAreNot(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	for _, socket := range []struct {
		name string
		// prepare is what the socket needs before it opens, sent through the API before the row
		// reads the series.
		prepare func(*testing.T, *documentSocketTokenRig)
		open    func(*testing.T, *documentSocketTokenRig)
	}{
		{
			name:    "the live socket",
			prepare: func(*testing.T, *documentSocketTokenRig) {},
			open: func(t *testing.T, rig *documentSocketTokenRig) {
				openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+liveSocketPattern+"?"+contracts.LiveSocketWebBuildParam+"=dev",
					http.Header{"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value}})
			},
		},
		{
			name:    "the document socket",
			prepare: func(t *testing.T, rig *documentSocketTokenRig) { rig.createSpec(t) },
			open:    func(t *testing.T, rig *documentSocketTokenRig) { rig.openDocument(t, rig.artifactID, true, nil) },
		},
	} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newAuthSocketRig(t, check, fake, registry)
			socket.prepare(t, rig)

			before := authCounts(t, registry)
			socket.open(t, rig)
			upgraded := authCounts(t, registry)
			requireAuthMoved(t, socket.name+"'s upgrade", before, upgraded, map[authCredential]int64{authCookie: 1})

			resolvedThrough(t, fake, opened.Add(check), 20, check, rig.logins)
			requireAuthMoved(t, fmt.Sprintf("20 checks of %s", socket.name), upgraded, authCounts(t, registry), map[authCredential]int64{})
		})
	}
}

// A route that never resolves its caller spends no time on authentication and is not observed,
// whatever its request carries: the API's and the block schema's indexes in both versions, asked
// by a person the header names and by nobody.
func TestARouteThatResolvesNoCallerRecordsNoAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, _, _ := newTestServer(t, testServerOptions{metrics: registry})
	for _, target := range []string{"/api/v1", "/api/v1/schema/blocks", "/api/v2", "/api/v2/block-schema"} {
		for _, login := range []string{"alice", ""} {
			if response := dispatchRequest(t, handler, http.MethodGet, target, nil, login); response.Code != http.StatusOK {
				t.Errorf("GET %s as %q: status %d, want 200: %s", target, login, response.Code, response.Body.String())
			}
		}
	}
	if counts := authCounts(t, registry); len(counts) != 0 {
		t.Errorf("the routes that resolve no caller were observed %v, want never", counts)
	}
}

// The series is a histogram whose buckets hold 2.5, 5, 10 and 25 ms, and the larger ones up to a
// second, each written as /metrics writes it.
func TestTheAuthHistogramCarriesItsBuckets(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	timed := &authTime{seconds: registerAuthSeconds(registry)}
	// No span: an observation of nothing spent, so it falls in every bucket whatever the machine's
	// load.
	timed.name(credentialSharedToken, nil, nil)
	timed.observe()
	scraped := scrape(t, registry)
	wants := []string{"# TYPE " + authSecondsMetric + " histogram"}
	for _, bound := range []string{"0.0025", "0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "+Inf"} {
		wants = append(wants, authSecondsMetric+`_bucket{credential="shared_token",le="`+bound+`"} 1`)
	}
	for _, want := range wants {
		if !strings.Contains(scraped, want+"\n") {
			t.Errorf("/metrics holds no line %q:\n%s", want, scraped)
		}
	}
}

// Background.TimeAuth and TimeSignIn time mounts beside the API route table (the /auth routes and
// the GitHub proxy): each call to TimeSignIn adds its span under the browser credential signIn
// reads, observed once when the wrapped handler returns; a wrapped handler that calls no
// TimeSignIn records nothing; and TimeSignIn on an unwrapped request still runs signIn.Login.
func TestTimeAuthAndTimeSignInTimeNonTableMounts(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	const person = "alice@d.example"
	seedPeople(t, database, person)
	generation, err := sessions.EnsureSession(context.Background(), person)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	cookieIdentity := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	headerIdentity := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)}

	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{Store: database, Docs: documents, Events: broker, Identity: cookieIdentity, Metrics: registry})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)

	serve := func(signIn identity.Identity, r *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		background.TimeAuth(func(w http.ResponseWriter, req *http.Request) {
			if _, err := TimeSignIn(signIn, req); err != nil {
				identity.WriteError(w, err)
				return
			}
			w.WriteHeader(http.StatusOK)
		})(response, r)
		return response
	}
	// A handler that signs in twice under one TimeAuth, as a request that resolves its caller at
	// several places does: the request is still observed once.
	serveTwice := func(signIn identity.Identity, r *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		background.TimeAuth(func(w http.ResponseWriter, req *http.Request) {
			for range 2 {
				if _, err := TimeSignIn(signIn, req); err != nil {
					identity.WriteError(w, err)
					return
				}
			}
			w.WriteHeader(http.StatusOK)
		})(response, r)
		return response
	}

	for _, row := range []authRow{
		{"cookie through TimeSignIn", authCookie, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.AddCookie(cookie)
			return serve(cookieIdentity, req)
		}},
		{"cookie through TimeSignIn twice", authCookie, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.AddCookie(cookie)
			return serveTwice(cookieIdentity, req)
		}},
		{"no cookie through TimeSignIn", authNone, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return serve(cookieIdentity, httptest.NewRequest(http.MethodGet, "/auth/whoami", nil))
		}},
		{"header through TimeSignIn", authHeader, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.Header.Set(identity.UserHeader, person)
			return serve(headerIdentity, req)
		}},
		{"no header through TimeSignIn", authNone, http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return serve(headerIdentity, httptest.NewRequest(http.MethodGet, "/auth/whoami", nil))
		}},
	} {
		row.requireTimedOnce(t, registry)
	}

	before := authCounts(t, registry)
	unlabelled := httptest.NewRecorder()
	background.TimeAuth(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})(unlabelled, httptest.NewRequest(http.MethodGet, "/auth/start", nil))
	if unlabelled.Code != http.StatusNoContent {
		t.Fatalf("unlabelled handler: status %d, want 204", unlabelled.Code)
	}
	requireAuthMoved(t, "a TimeAuth handler that resolves no credential", before, authCounts(t, registry), map[authCredential]int64{})

	unwrapped := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	unwrapped.AddCookie(cookie)
	got, err := TimeSignIn(cookieIdentity, unwrapped)
	if err != nil || got != person {
		t.Fatalf("TimeSignIn on an unwrapped request = %q, %v; want %q, nil", got, err, person)
	}
	requireAuthMoved(t, "TimeSignIn without TimeAuth", before, authCounts(t, registry), map[authCredential]int64{})
}
