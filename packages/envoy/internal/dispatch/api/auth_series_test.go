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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// authSum is the seconds the series holds under label, read from registry's /metrics body as
// authCounts reads the counts, and zero for a label with none.
func authSum(t *testing.T, registry *metrics.Registry, label authCredential) float64 {
	t.Helper()
	prefix := authSecondsMetric + `_sum{credential="` + string(label) + `"} `
	for line := range strings.Lines(scrape(t, registry)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("read the series' sum line %q: %v", line, err)
			}
			return sum
		}
	}
	return 0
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
// presents nothing on a route that resolves its caller, which is none. An issue create, which
// resolves its caller more than once (requireAuthenticated, then requireActor), is one
// observation too. Each row reads the series before and after its one request, so the requests a
// server's setup sends are counted apart.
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
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, metrics: registry, identity: logins})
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
// the checks run on fake, the server's clock, every check. Its broker-token verifier asks a stub
// broker (rig.broker) and reads fake, with verifier applied to its options after the rig's own.
func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry, verifier ...func(*ciphertoken.Options)) *documentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &documentSocketTokenRig{sessions: peoplestore.NewPgSessionStore(database.Pool), broker: ciphertokentest.NewStubBroker(t)}
	rig.verifier = stubBrokerTokens(t, rig.broker, append([]func(*ciphertoken.Options){func(o *ciphertoken.Options) { o.Now = fake.Now }}, verifier...)...)(database)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions}
	rig.logins = &countedLogins{Identity: person}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: rig.logins, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker, BrokerTokens: rig.verifier, CredentialCheck: check, Clock: fake,
		Metrics: registry,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	rig.served = register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, rig.served) })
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

// A broker token's socket upgrade whose kept answer ended before it resolved its caller waits for
// the broker's fresh answer (brokerTokenLiveAtUpgrade), and its one observation holds that wait:
// the live socket's and the document socket's upgrade spends its proof while the server's clock
// moves half a check past the end of the answer its verification read (heldProofStore), then asks
// the broker afresh, and the broker holds that ask for half a second of the real clock, which
// authTime reads (slowIntrospectTransport). The upgrade is answered 101 and observed once, under
// broker_token, with at least that half second.
//
// Control: brokerTokenLiveAtUpgrade asking with no span of authTime leaves the held ask out of
// both upgrades' observations, and both subtests fail at the observed time.
func TestABrokerUpgradesFreshAskIsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	const check, hold = time.Second, 500 * time.Millisecond
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			spends, transport := newHeldProofStore(), &slowIntrospectTransport{}
			rig := newAuthSocketRig(t, check, fake, registry, func(o *ciphertoken.Options) {
				o.Replay = spends
				o.HTTP = &http.Client{Transport: transport}
			})
			rig.served.socketCheckBound = time.Hour
			caller := newBrokerCaller(t)
			const token = "a-token-whose-upgrade-asks-the-broker-afresh"
			answer, path := liveNamedTokenAt(caller.jkt, opened), liveSocketPattern
			if socket.document {
				rig.createSpec(t)
				// The spec is in project TEST, which a token naming BRK alone does not read.
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
				path = "/ws/doc/" + rig.artifactID
			}
			rig.broker.Says(token, answer)
			before, spent := authCounts(t, registry), authSum(t, registry, authBrokerToken)
			releaseSpend := spends.holdNext(t)
			upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+path,
				presentedHeaders(caller.presenting(t, http.MethodGet, path, token, nil)))
			testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
			fake.Set(opened.Add(ciphertoken.AffirmativeCacheTTL + check/2))
			started, release := transport.hold(t)
			releaseSpend()
			testwait.Receive(t, "the upgrade's fresh ask of the broker", started)
			testwait.Span(t, hold, "authTime reads the real clock, which no fake clock moves, so the broker holds its fresh ask that long on it for the upgrade's observation to show the ask")
			release()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", upgrade.answered)
			if upgrade.err != nil {
				t.Fatalf("%s's upgrade that asked the broker afresh was answered %s (%v), want 101", socket.name, upgrade.answer(), upgrade.err)
			}
			requireAuthMoved(t, socket.name+"'s upgrade", before, authCounts(t, registry), map[authCredential]int64{authBrokerToken: 1})
			if observed := authSum(t, registry, authBrokerToken) - spent; observed < hold.Seconds() {
				t.Errorf("%s's upgrade was observed with %.3f s on authentication, want at least the %s the broker held its fresh ask", socket.name, observed, hold)
			}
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

	for _, row := range []authRow{
		{"cookie through TimeSignIn", authCookie, http.StatusOK, func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			req.AddCookie(cookie)
			return serve(cookieIdentity, req)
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

// authSpent is what timed has spent so far, how many of its spans are open and the credential it
// is labelled with.
func authSpent(timed *authTime) (time.Duration, int, authCredential) {
	timed.mu.Lock()
	defer timed.mu.Unlock()
	return timed.spent, timed.open, timed.credential
}

// sessionCookie is a session cookie naming person, as a sign-in issues one, for a row that reads
// only whether a request presents one (auth.HasSessionCookie).
func sessionCookie(t testing.TB, person string) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, 1, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return cookie
}

// passTime lets d pass on a testwait.Bubble's clock, which authTime's spans read (time.Now). The
// spans arm no timer, so nothing else of the bubble runs while it passes.
func passTime(t testing.TB, d time.Duration) {
	t.Helper()
	testwait.Idle(t, d, "authTime's spans read time.Now and arm no timer of their own, so this span is the only time that passes")
}

// A span of authentication work that starts while another is open adds nothing of its own: the
// outer span's time holds it, counted once when the outer span stops, and a span after them adds
// its own. The spans read the real clock, which only a testwait.Bubble's own clock moves here.
//
// Control: a stop that adds its span's time whether or not another is still open fails at the
// inner span's stop.
func TestAnAuthSpanInsideAnotherAddsNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		timed := &authTime{}
		timed.start()
		passTime(t, time.Second)
		timed.start()
		passTime(t, 2*time.Second)
		timed.stop()
		if spent, open, _ := authSpent(timed); spent != 0 || open != 1 {
			t.Fatalf("after the inner span's stop the request had spent %s with %d spans open, want nothing until the outer span stops, and that one open", spent, open)
		}
		passTime(t, 4*time.Second)
		timed.stop()
		if spent, open, _ := authSpent(timed); spent != 7*time.Second || open != 0 {
			t.Fatalf("after the outer span's stop the request had spent %s with %d spans open, want 7s, the outer span's whole time, and none open", spent, open)
		}
		timed.start()
		passTime(t, time.Second)
		timed.stop()
		if spent, _, _ := authSpent(timed); spent != 8*time.Second {
			t.Fatalf("after a later span of 1s the request had spent %s, want 8s", spent)
		}
	})
}

// A request's time is observed under the credential its first resolution named: a later
// resolution that names another, as a sign-in read after a shared token's names a cookie, leaves
// the label as it was.
//
// Control: a name that labels the request whatever named it before counts it under cookie.
func TestTheFirstResolutionNamesTheAuthCredential(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	timed := &authTime{seconds: registerAuthSeconds(registry)}
	signedIn := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)
	signedIn.AddCookie(sessionCookie(t, documentSocketPerson))
	before := authCounts(t, registry)
	timed.name(credentialSharedToken, nil, nil)
	timed.name(credentialSignIn, identity.CookieIdentity{}, signedIn)
	timed.observe()
	requireAuthMoved(t, "a request named a shared token's, then a sign-in's", before, authCounts(t, registry), map[authCredential]int64{authSharedToken: 1})
}

// Every method of a nil *authTime does nothing, which the socket checks rest on: the request a
// check resolves carries none, or a nil one (observeUpgradeAuth), and the reads it shares with a
// request, signInLogin among them, open, name and close their span on whatever it carries.
//
// Control: start without its nil guard panics.
func TestANilAuthTimeDoesNothing(t *testing.T) {
	t.Parallel()
	var carried *authTime
	carried.start()
	carried.name(credentialSharedToken, nil, nil)
	carried.stop()
	carried.observe()
}

// sleepingSignIn is a sign-in whose every read takes two seconds of the bubble t runs in and
// resolves person.
type sleepingSignIn struct {
	person string
	t      testing.TB
}

func (s *sleepingSignIn) Login(*http.Request) (string, error) {
	passTime(s.t, 2*time.Second)
	return s.person, nil
}

// signInLogin times its own read of the sign-in, so each of its callers is timed without a span of
// its own: a request's resolution (optionalActor, inside its span), the document socket's
// credential rule (refuseDocumentSocketCredential), and the socket checks, whose request carries a
// nil *authTime. The sign-in takes two seconds of a testwait.Bubble's clock. (a) A request with a
// session cookie and a fresh authTime spends those two seconds, labelled cookie. (b) Inside an
// outer span already named shared_token, with a second before and one after, it spends four,
// still labelled shared_token. (c) A request carrying a nil *authTime is answered.
//
// Control: signInLogin that names no credential leaves (a) labelled with none, so it is never
// observed.
func TestSignInLoginTimesItsReadOnceWhereverItIsCalled(t *testing.T) {
	t.Parallel()
	const person = "alice@d.example"
	signIn := &sleepingSignIn{person: person}
	served := directServer(Deps{Identity: signIn})
	cookie := sessionCookie(t, person)
	signedIn := func(timed *authTime) *http.Request {
		r := httptest.NewRequest(http.MethodGet, whoamiTarget, nil)
		r.AddCookie(cookie)
		return r.WithContext(context.WithValue(r.Context(), authTimeKey{}, timed))
	}
	testwait.Bubble(t, func(t testing.TB) {
		signIn.t = t
		alone := &authTime{}
		if login, err := served.signInLogin(signedIn(alone)); err != nil || login != person {
			t.Fatalf("signInLogin of a request with a fresh authTime = %q, %v; want %q", login, err, person)
		}
		if spent, open, credential := authSpent(alone); spent != 2*time.Second || open != 0 || credential != authCookie {
			t.Fatalf("(a) a sign-in read alone spent %s with %d spans open, labelled %q, want 2s, none open, labelled %q", spent, open, credential, authCookie)
		}

		nested := &authTime{}
		r := signedIn(nested)
		nested.start()
		nested.name(credentialSharedToken, nil, r)
		passTime(t, time.Second)
		if login, err := served.signInLogin(r); err != nil || login != person {
			t.Fatalf("signInLogin inside an outer span = %q, %v; want %q", login, err, person)
		}
		passTime(t, time.Second)
		nested.stop()
		if spent, open, credential := authSpent(nested); spent != 4*time.Second || open != 0 || credential != authSharedToken {
			t.Fatalf("(b) an outer span around a sign-in read spent %s with %d spans open, labelled %q, want 4s, none open, labelled %q", spent, open, credential, authSharedToken)
		}

		if login, err := served.signInLogin(signedIn(nil)); err != nil || login != person {
			t.Fatalf("(c) signInLogin of a request carrying a nil *authTime = %q, %v; want %q", login, err, person)
		}
	})
}
