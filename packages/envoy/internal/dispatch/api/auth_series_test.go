package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const whoamiTarget = "/api/v1/whoami"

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

func requireAuthMoved(t *testing.T, what string, before, after, want map[authCredential]int64) {
	t.Helper()
	if moved := authMoved(before, after); !maps.Equal(moved, want) {
		t.Errorf("%s moved the series' counts by %v, want %v", what, moved, want)
	}
}

func authMoved(before, after map[authCredential]int64) map[authCredential]int64 {
	moved := map[authCredential]int64{}
	for label, count := range after {
		if by := count - before[label]; by != 0 {
			moved[label] = by
		}
	}
	return moved
}

type authRow struct {
	name   string
	want   authCredential
	status int
	send   func() *httptest.ResponseRecorder
}

func (row authRow) requireTimedOnce(t *testing.T, registry *metrics.Registry) {
	t.Helper()
	before := authCounts(t, registry)
	if response := row.send(); response.Code != row.status {
		t.Errorf("%s: status %d, want %d: %s", row.name, response.Code, row.status, response.Body.String())
	}
	requireAuthMoved(t, row.name, before, authCounts(t, registry), map[authCredential]int64{row.want: 1})
}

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
		looked := logins.looked.Load()
		authRow{"an issue create", authCookie, http.StatusCreated, func() *httptest.ResponseRecorder {
			return signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Timed once"})
		}}.requireTimedOnce(t, registry)
		if resolved := logins.looked.Load() - looked; resolved != 1 {
			t.Errorf("the issue create resolved its caller %d times, want once: the caller gate decides it for the request", resolved)
		}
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

// sign-in (refuseDocumentSocketCredential). The API's Identity is the cookie identity counting its
func newAuthSocketRig(t *testing.T, check time.Duration, fake *clocktest.Fake, registry *metrics.Registry, tracer pgx.QueryTracer, verifier ...func(*ciphertoken.Options)) *documentSocketTokenRig {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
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

func TestASocketUpgradeIsTimedOnceAndItsChecksAreNot(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	for _, socket := range []struct {
		name    string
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
			rig := newAuthSocketRig(t, check, fake, registry, nil)
			socket.prepare(t, rig)

			before := authCounts(t, registry)
			socket.open(t, rig)
			upgraded := authCounts(t, registry)
			upgradedSum := authSum(t, registry, authCookie)
			requireAuthMoved(t, socket.name+"'s upgrade", before, upgraded, map[authCredential]int64{authCookie: 1})

			resolvedThrough(t, fake, opened.Add(check), 20, check, rig.logins)
			requireAuthMoved(t, fmt.Sprintf("20 checks of %s", socket.name), upgraded, authCounts(t, registry), map[authCredential]int64{})
			if afterSum := authSum(t, registry, authCookie); afterSum != upgradedSum {
				t.Errorf("20 checks of %s changed observed sum from %.6fs to %.6fs, want unchanged", socket.name, upgradedSum, afterSum)
			}
		})
	}
}

// A broker token's socket upgrade whose kept answer ended while it spent its proof waits for the
// broker's fresh answer (ciphertoken.Verifier.VerifyHeld), and its one observation holds that
// wait: the live socket's and the document socket's upgrade spends its proof while the server's
// clock moves half a check past the end of the answer its verification read (heldProofStore),
// then asks the broker again, and the broker holds that ask for half a second of the real clock,
// which authTime reads (slowIntrospectTransport). The upgrade is answered 101 and observed once,
// under broker_token, with at least that half second.
//
// Control: decideBrokerToken ending its span before the verification (brokerTokenActor) runs
// leaves the held ask out of both upgrades' observations, and both subtests fail at the observed
// time.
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
			rig := newAuthSocketRig(t, check, fake, registry, nil, func(o *ciphertoken.Options) {
				o.Replay = spends
				o.HTTP = &http.Client{Transport: transport}
			})
			rig.served.socketCheckBound = time.Hour
			caller := newBrokerCaller(t)
			const token = "a-token-whose-upgrade-asks-the-broker-afresh"
			answer, path := liveNamedTokenAt(caller.jkt, opened), liveSocketPattern
			if socket.document {
				rig.createSpec(t)
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
				path = "/ws/doc/" + rig.artifactID
			}
			rig.broker.Says(token, answer)
			before, spent := authCounts(t, registry), authSum(t, registry, authBrokerToken)
			releaseSpend := spends.holdNext(t)
			upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+path,
				presentedHeaders(caller.presenting(t, http.MethodGet, path, token, nil)))
			testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
			fake.Set(opened.Add(brokerAnswerHolds() + check/2))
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

func authSpent(timed *authTime) (time.Duration, int, authCredential) {
	timed.mu.Lock()
	defer timed.mu.Unlock()
	return timed.spent, timed.open, timed.credential
}

func sessionCookie(t testing.TB, person string) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, 1, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return cookie
}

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
// check resolves carries a nil one (whileCallerResolves), and the reads it shares with a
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
// still labelled shared_token. (c) A request carrying a nil *authTime is answered. (d) TimeSignIn,
// which the mounts outside the route table call, spends the two seconds too.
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

		mounted := &authTime{}
		if login, err := TimeSignIn(signIn, signedIn(mounted)); err != nil || login != person {
			t.Fatalf("TimeSignIn of a request with a fresh authTime = %q, %v; want %q", login, err, person)
		}
		if spent, open, credential := authSpent(mounted); spent != 2*time.Second || open != 0 || credential != authCookie {
			t.Fatalf("(d) a mount's sign-in read spent %s with %d spans open, labelled %q, want 2s, none open, labelled %q", spent, open, credential, authCookie)
		}
	})
}

// A request's one observation holds the access work it started, whole, however its handler
// returned: timeAuth ends the request's context once the handler returns, waits for the spans still
// open, and only then observes. The handler works for 4 s with no span open, then returns 2 s into
// a read that ends a second after its context does, so the request is answered at 7 s with 3 s
// spent. A span on work detached from the request (detachedFrom) stays open past the answer and is
// in neither, and a span opened after the observation adds nothing.
//
// Controls: timeAuth observing before it waits (authTime.join) spends 2 s; detachedFrom keeping the
// request's timer never answers, since the wait is then for the detached span too.
func TestARequestsObservationWaitsForItsAccessWorkAndNoDetachedWork(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	served := directServer(Deps{})
	served.authSeconds = registerAuthSeconds(registry)
	testwait.Bubble(t, func(t testing.TB) {
		var timed *authTime
		var workers sync.WaitGroup
		endDetached := make(chan struct{})
		began := time.Now()
		served.timeAuth(func(_ http.ResponseWriter, r *http.Request) {
			timed = authTimeOf(r.Context())
			timed.name(credentialSharedToken, nil, r)
			passTime(t, 4*time.Second)
			endRead, endOther := timed.span(), authTimeOf(detachedFrom(r.Context())).span()
			workers.Go(func() {
				<-r.Context().Done()
				passTime(t, time.Second)
				endRead()
			})
			workers.Go(func() {
				<-endDetached
				endOther()
			})
			passTime(t, 2*time.Second)
		})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, whoamiTarget, nil))
		if answered := time.Since(began); answered != 7*time.Second {
			t.Errorf("the request was answered after %s, want 7s: its handler's 6s and the second its read took to end", answered)
		}
		close(endDetached)
		workers.Wait()
		endLate := timed.span()
		passTime(t, 8*time.Second)
		endLate()
		if spent, open, _ := authSpent(timed); spent != 3*time.Second || open != 0 {
			t.Errorf("a span after the observation left the timer at %s with %d open, want the observed 3s and none", spent, open)
		}
	})
	requireAuthMoved(t, "the request", nil, authCounts(t, registry), map[authCredential]int64{authSharedToken: 1})
	if spent := authSum(t, registry, authSharedToken); spent != 3 {
		t.Errorf("the request was observed with %v s, want 3", spent)
	}
}

type refusingGrants struct {
	store.Queryer
	t testing.TB
}

type refusedGrants struct{ t testing.TB }

var errGrantsRefused = errors.New("the store refused the grants' read")

func (q refusingGrants) QueryRow(context.Context, string, ...any) pgx.Row { return refusedGrants{q.t} }

func (q refusingGrants) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

func (r refusedGrants) Scan(...any) error {
	passTime(r.t, 2*time.Second)
	return errGrantsRefused
}

// A read of a caller's grants (access.Resolve) is timed by the context it is given, and a read that
// fails is timed as one that answers. Two reads of 2 s each run in one request whose timer is open:
// one under a context that dropped the timer, as a socket's checks and an agent's run do
// (withoutAuthTime), and one under the request's own. The request spends 2 s.
//
// Controls: a hook that holds the timer it was installed with spends 4 s; Resolve that calls no hook
// spends none.
func TestAReadOfACallersGrantsIsTimedByTheContextItIsGiven(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	served := directServer(Deps{})
	served.authSeconds = registerAuthSeconds(registry)
	testwait.Bubble(t, func(t testing.TB) {
		served.timeAuth(func(_ http.ResponseWriter, r *http.Request) {
			authTimeOf(r.Context()).name(credentialSharedToken, nil, r)
			for _, ctx := range []context.Context{withoutAuthTime(r.Context()), r.Context()} {
				if _, err := access.Resolve(ctx, refusingGrants{t: t}, model.Actor{Kind: "user", ID: "alice", Credential: personCredential}); !errors.Is(err, errGrantsRefused) {
					t.Fatalf("the grants' read answered %v, want the store's refusal of it", err)
				}
			}
		})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, whoamiTarget, nil))
	})
	if spent := authSum(t, registry, authSharedToken); spent != 2 {
		t.Errorf("the request was observed with %v s, want 2, its own read's", spent)
	}
}

const accessHeld = 500 * time.Millisecond

func inARequest(ctx context.Context, _ *pgx.Conn) bool {
	_, taken := ctx.Value(authTimeKey{}).(*authTime)
	return taken
}

const whyAccessIsHeld = "authTime reads the real clock, which no fake clock moves, so the test holds the read that long on it for the observation to show whether it holds the read"

// The one observation of a request, and of each socket's upgrade, holds the reads that decide what
// its caller may see, and none of the work behind them. Each row holds one statement as its own
// request sends it, found by the timer the request's context carries, which none of the server's
// own refreshes of the same tables does. An access read's row is observed with at least the time the
// test held it. Another read's row is observed with no more than the time it took less that hold,
// since no access read runs while the read that the test holds waits.
//
// Controls, each a planted edit: access.Resolve without its hook fails the three viewer rows;
// callerReadsRoom without its span fails the room row; the live socket observing before its viewer
// read (liveSocketViewer), or the document socket before its gate, fails that socket's access rows;
// timeAuth holding a span open over its handler fails the route's other row; a socket observed only
// as it ends, with no observeAndClearAuthTime before it is served, fails its other row's count.
func TestAnObservedAuthTimeHoldsTheAccessReadsAndNoOther(t *testing.T) {
	t.Parallel()
	const entry = "/assets/index-live.js"
	comments := func(t *testing.T, rig *documentSocketTokenRig) func() string {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/comments", nil)
		request.AddCookie(rig.cookie)
		answered := startResultRequest(rig.api, request)
		return func() string {
			if response := testwait.Receive(t, "the route's answer", answered); response.Code != http.StatusOK {
				return fmt.Sprintf("%d %s, want 200", response.Code, response.Body.String())
			}
			return ""
		}
	}
	upgrade := func(t *testing.T, rig *documentSocketTokenRig, path string) func() string {
		held := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+path,
			http.Header{"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value}})
		return func() string {
			testwait.Receive(t, "the upgrade's answer", held.answered)
			if held.err != nil {
				return fmt.Sprintf("%s (%v), want 101", held.answer(), held.err)
			}
			return ""
		}
	}
	live := func(t *testing.T, rig *documentSocketTokenRig) func() string {
		return upgrade(t, rig, liveSocketPattern+"?"+contracts.LiveSocketWebBuildParam+"="+entry)
	}
	document := func(t *testing.T, rig *documentSocketTokenRig) func() string {
		return upgrade(t, rig, "/ws/doc/"+rig.artifactID+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()))
	}
	for _, row := range []struct {
		name, statement string
		access          bool
		send            func(*testing.T, *documentSocketTokenRig) func() string
	}{
		{"a route's viewer read", access.VisibleProjectsSQL, true, comments},
		{"a route's read of what it answers", "pg_postmaster_start_time()", false, comments},
		{"the live socket's viewer read", access.VisibleProjectsSQL, true, live},
		{"the live socket's read of its page's build", "from dashboard_builds", false, live},
		{"the document socket's viewer read", access.VisibleProjectsSQL, true, document},
		{"the document socket's room read", "coalesce(a.project_key, '')", true, document},
		{"the document service's read of the room it opens", "artifact_retirements", false, document},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			held := newHeldStatement(t, row.statement)
			held.when = inARequest
			rig := newAuthSocketRig(t, time.Hour, clocktest.New(time.Now()), registry, held)
			rig.createSpec(t)
			publishBuild(t, rig.served.deps.Store, "build-live", entry)
			registerProcess(t, rig.served.deps.Store, "build-live", 0)
			before, spent := authCounts(t, registry), authSum(t, registry, authCookie)

			held.armed.Store(true)
			began := time.Now()
			refused := row.send(t, rig)
			testwait.Receive(t, "the request to send "+row.statement, held.reached)
			testwait.Span(t, accessHeld, whyAccessIsHeld)
			held.let()
			if answer := refused(); answer != "" {
				t.Fatalf("it was answered %s", answer)
			}
			took := time.Since(began)

			requireAuthMoved(t, row.name, before, authCounts(t, registry), map[authCredential]int64{authCookie: 1})
			observed := authSum(t, registry, authCookie) - spent
			if row.access && observed < accessHeld.Seconds() {
				t.Errorf("observed %.3f s, want at least the %s the test held its access read", observed, accessHeld)
			}
			if !row.access && observed > (took-accessHeld).Seconds() {
				t.Errorf("observed %.3f s, want no more than the %s it took without the read the test held", observed, took-accessHeld)
			}
		})
	}
}

// The single reads one GET /api/v2/reference-reads answers run beside each other on that request's
// timer, so its observation is the time they took together and never their sum. Four reads wait at
// once on the table their sight gates read, for as long as the test holds it, and a request cannot
// have spent longer on access than it took. A private project of another person's is there so that
// the caller's gates read the store at all (access.SeesEveryRow).
//
// Control: a stop that adds each span's own time observes four times the hold, longer than the
// request took.
func TestReadsBesideEachOtherAreObservedForTheTimeTheyTookTogether(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	createReferenceAPIProject(t, handler, "HIDE")
	seedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	createReferenceAPIProject(t, handler, "CORE")
	query := url.Values{}
	for _, title := range []string{"Lamp oil stock", "Harbour pilot rota", "Fog signal repair", "Chart room keys"} {
		issue := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": "CORE", "title": title, "spec": "Spec."}))
		query.Add("read", "/api/v1/issues/"+issue.Key+"/summary")
	}
	reads := len(query["read"])
	request := newDispatchRequest(t, http.MethodGet, "/api/v2/reference-reads?"+query.Encode(), nil, "alice")
	before, spent := authCounts(t, registry), authSum(t, registry, authHeader)

	release := holdLock(t, database, "lock table issues in access exclusive mode")
	began := time.Now()
	answered := startResultRequest(handler, request)
	awaitLockWaiters(t, database, reads)
	testwait.Span(t, accessHeld, whyAccessIsHeld)
	release()
	response := testwait.Receive(t, "the read of several records' answer", answered)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of several records: %d %s, want 200", response.Code, response.Body.String())
	}
	requireAuthMoved(t, "the read of several records", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
	if observed := authSum(t, registry, authHeader) - spent; observed < accessHeld.Seconds() || observed > took.Seconds() {
		t.Errorf("observed %.3f s, want at least the %s its %d reads waited together and at most the %s it took", observed, accessHeld, reads, took)
	}
}

// The roster's visibility read is in the observation of the request that asks for it, and the same
// read by an agent inside its open run is sent on no timer: the run's synthetic request
// (AgentListener.serveRead) carries none, and gets none. The row reads the timer each send of the
// statement carries.
//
// Controls: projectVisibleSessions without its span leaves the request's observation under the
// hold; serveRead keeping the run's context as it is gives the agent's read a timer of its own.
func TestARostersVisibilityReadIsObservedForItsRequestAndNotForAnAgentsRun(t *testing.T) {
	t.Parallel()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-first","title":"First fixture","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	timers := make(chan *authTime, 8)
	held := newHeldStatement(t, access.RosterSessionsSQL)
	held.when = func(ctx context.Context, _ *pgx.Conn) bool {
		timers <- authTimeOf(ctx)
		return true
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL, metrics: registry, tracer: held})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	createReferenceAPIProject(t, handler, "ROST")
	createReferenceAPIProject(t, handler, "HIDE")
	seedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	seedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, database, "the session's project", `insert into session_projects (session_id, project_key) values ('ses-first', 'ROST')`)
	run := startCommandBarRun(t, handler, "alice")
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "roster"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim the run %s: %+v %v", run, claim, err)
	}
	before, spent := authCounts(t, registry), authSum(t, registry, authHeader)
	held.armed.Store(true)
	answered := startResultRequest(handler, newDispatchRequest(t, http.MethodGet, "/api/v1/agents", nil, "alice"))
	testwait.Receive(t, "the roster to read which sessions its caller sees", held.reached)
	testwait.Span(t, accessHeld, whyAccessIsHeld)
	held.let()
	response := testwait.Receive(t, "the roster's answer", answered)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "First fixture") {
		t.Fatalf("the roster: %d %s, want 200 with the session", response.Code, response.Body.String())
	}
	if testwait.Receive(t, "the timer of the request's read", timers) == nil {
		t.Fatal("the request's read was sent on no timer, so the row shows nothing of the agent's")
	}
	requireAuthMoved(t, "the roster's request", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
	if observed := authSum(t, registry, authHeader) - spent; observed < accessHeld.Seconds() {
		t.Errorf("the roster's request was observed with %.3f s, want at least the %s the test held its visibility read", observed, accessHeld)
	}

	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "First fixture") {
		t.Fatalf("the agent's roster read = %+v, %v; want 200 with the session", answer, err)
	}
	if timer := testwait.Receive(t, "the timer of the agent's read", timers); timer != nil {
		t.Error("the agent's read of which sessions its person sees was sent on a timer, want none inside its run")
	}
}

type slowPodReader struct {
	*fakePodReader
	wait func()
}

func (r slowPodReader) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	r.wait()
	return r.fakePodReader.Bindings(ctx)
}

// The wait for the pods' bindings is in a request's observation where the request asks for them only
// to decide whose a hidden session is. It is not where the caller sees a named session already, on the
// pods' list, whose answer holds the bindings whoever asks.
//
// Controls: agentRosterVisibility with no span around the wait fails the first two rows, and with one
// on every route the last.
func TestTheWaitForThePodsBindingsIsObservedWhereItOnlyDecidesWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	const bindingsHeld = time.Second
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"ses-of-a-pod","title":"Hidden","last_seen":100},{"session_id":"ses-seen","title":"Seen","last_seen":100}]`))
	}))
	testcleanup.Add(t, envoy.Close)
	registry := metrics.New()
	pods := slowPodReader{
		fakePodReader: &fakePodReader{bindings: map[string]podview.Binding{"ses-of-a-pod": {Owner: "alice"}, "ses-seen": {Owner: "bob"}}},
		wait:          func() { testwait.Span(t, bindingsHeld, whyAccessIsHeld) },
	}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL, metrics: registry, podView: pods})
	createReferenceAPIProject(t, handler, "ROST")
	createReferenceAPIProject(t, handler, "HIDE")
	seedExec(t, database, "a project of another person's made private", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDE'`)
	seedExec(t, database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, database, "the seen session's project", `insert into session_projects (session_id, project_key) values ('ses-seen', 'ROST')`)
	for _, row := range []struct {
		name, target string
		access       bool
		answers      []string
	}{
		{"the roster, with a session hidden from its caller", "/api/v2/agents", true, []string{"ses-of-a-pod", "ses-seen"}},
		{"the pods of a session hidden from their caller", "/api/v2/agents/pods?id=ses-of-a-pod", true, []string{"ses-of-a-pod"}},
		{"the pods of a session their caller sees and a hidden one", "/api/v2/agents/pods?id=ses-of-a-pod&id=ses-seen", false, []string{"ses-of-a-pod", "ses-seen"}},
	} {
		before, spent, began := authCounts(t, registry), authSum(t, registry, authHeader), time.Now()
		response := dispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
		took := time.Since(began)
		for _, session := range row.answers {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), session) {
				t.Errorf("%s: %d %s, want 200 with %s", row.name, response.Code, response.Body.String(), session)
			}
		}
		if took < bindingsHeld {
			t.Errorf("%s took %s, so it read no bindings", row.name, took)
		}
		requireAuthMoved(t, row.name, before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
		observed := authSum(t, registry, authHeader) - spent
		if row.access && observed < bindingsHeld.Seconds() {
			t.Errorf("%s was observed with %.3f s, want at least the %s it waited for the bindings", row.name, observed, bindingsHeld)
		}
		if !row.access && observed > (took-bindingsHeld).Seconds() {
			t.Errorf("%s was observed with %.3f s of the %s it took, want none of the %s it waited for the bindings", row.name, observed, took, bindingsHeld)
		}
	}
}

// A definition's stream is observed at its admission, while it is still open, with the read that
// decides its reader sees the definition (checkDefinitionAccess). The polls behind it read that
// again and the definition's own run goes on beside it, and neither adds to an observation or makes
// one. The model's reply is held, so the stream cannot end before the test has read the series.
//
// Controls: checkDefinitionAccess without its span is observed under the hold; streamDefinition
// leaving its timer to timeAuth is observed only as the stream ends, once the held call has timed
// out and failed the run, and the row finds the run over.
func TestADefinitionsStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := heldReply(t)
	admission := newHeldStatement(t, "select exists (select 1 from definitions where id")
	rig := newRewriteRigWith(t, nil, rewriteRigOptions{metrics: registry, tracer: admission, rules: []modeltest.Rule{{Contains: defineMarker, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The database.","links":[]}]}`, Hold: hold,
	}}}})
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/definitions",
		map[string]any{"ask_id": rig.ask("The store keeps the deploy record."), "words": []string{"store"}}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("Define POST = %d %s, want 201", created.Code, created.Body)
	}
	definition := decodeBody[definitionRead](t, created)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/definitions/"+definition.ID+"/stream", nil, "alice")
	waitUntil(t, "the definition's run to reach the model, past its own read of the definition", func() bool { return len(rig.stand.Requests()) == 1 })
	before, spent := authCounts(t, registry), authSum(t, registry, authHeader)

	admission.armed.Store(true)
	streamed := startResultRequest(rig.handler, request)
	testwait.Receive(t, "the stream's read of whether its reader sees the definition", admission.reached)
	testwait.Span(t, accessHeld, whyAccessIsHeld)
	admission.let()
	waitUntil(t, "the stream's observation", func() bool { return authCounts(t, registry)[authHeader] > before[authHeader] })
	var running bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select finished_at is null from definitions where id = $1`, definition.ID).Scan(&running); err != nil || !running {
		t.Fatalf("the definition's run is going = %t (%v) once its stream was observed, want it going, and the stream open", running, err)
	}
	admitted := authSum(t, registry, authHeader)
	if admitted-spent < accessHeld.Seconds() {
		t.Errorf("the stream was observed with %.3f s, want at least the %s the test held its access read", admitted-spent, accessHeld)
	}

	reply()
	if own := testwait.Receive(t, "the stream to end once its definition did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	requireAuthMoved(t, "the stream, its polls and the definition's run", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
	if ended := authSum(t, registry, authHeader); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A Rewrite's stream is observed while it is open, as a definition's is, and its end adds nothing.
//
// Control: streamAskRewrite leaving its timer to timeAuth is observed only as the stream ends, and
// the row finds the run over.
func TestARewritesStreamIsObservedWhileItIsOpen(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	hold, reply := heldReply(t)
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{metrics: registry, rules: []modeltest.Rule{
		{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), Hold: hold}},
	}})
	id := rig.ask(rewriteQuestion)
	rig.rewrite(id)
	before := authCounts(t, registry)
	streamed := startResultRequest(rig.handler, newDispatchRequest(t, http.MethodGet, "/api/v1/asks/"+id+"/rewrites/stream", nil, "alice"))
	waitUntil(t, "the stream's observation", func() bool { return authCounts(t, registry)[authHeader] > before[authHeader] })
	if run := rig.runRow(id); run.finishedAt != nil {
		t.Fatalf("the rewrite's run ended at %s before its stream was observed, want it going, and the stream open", run.finishedAt)
	}
	admitted := authSum(t, registry, authHeader)
	reply()
	if own := testwait.Receive(t, "the stream to end once its rewrite did", streamed); own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "event: end") {
		t.Fatalf("the stream = %d %s, want 200 and its end frame", own.Code, own.Body)
	}
	requireAuthMoved(t, "the stream", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
	if ended := authSum(t, registry, authHeader); ended != admitted {
		t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
	}
}

// A stream of an answer or of a command run is observed before its response starts, and once. The
// admission reads its reader's grants, and each poll of an answer that cites an item reads them again
// (canReplayShortCard). The row holds the poll's read, by which time the observation is made and after
// which it is unchanged.
//
// Control: a stream that leaves its timer to timeAuth has no observation at either point.
func TestAGoingStreamIsObservedAtItsAdmissionAlone(t *testing.T) {
	t.Parallel()
	open := func(handler http.Handler, path string) (*goingStreamSink, <-chan struct{}) {
		sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		served := make(chan struct{})
		go func() {
			defer close(served)
			handler.ServeHTTP(sink, request)
		}()
		return sink, served
	}

	t.Run("an answer's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		held := newHeldStatement(t, access.VisibleProjectsSQL)
		handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held(), metrics: registry, tracer: held})
		issue := createInteractionIssue(t, handler, "GSO", "Where the answer reads", "The issue the comment is on.")
		const phrase = "zarquonobservedcomment"
		comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The " + phrase + " drifted."}, "alice")
		run, err := directServer(deps).recordGoingRequest(t.Context(), goingAsker, "GSO", "what drifted?")
		if err != nil {
			t.Fatalf("record the run: %v", err)
		}
		frames := quotingFrames("comment", comment.ID, phrase)
		for _, frame := range frames[:2] {
			if _, err := appendGoingEvent(t.Context(), database.Pool, run.ID, frame); err != nil {
				t.Fatalf("append %s: %v", frame.Name, err)
			}
		}
		if _, err := endGoingRun(t.Context(), database.Pool, run.ID, frames[2]); err != nil {
			t.Fatalf("end the run: %v", err)
		}
		before := authCounts(t, registry)

		var reads atomic.Int32
		held.when = func(context.Context, *pgx.Conn) bool { return held.armed.Load() && reads.Add(1) > 1 }
		held.armed.Store(true)
		sink, served := open(handler, "/api/v2/going-requests/"+run.ID+"/stream")
		testwait.Receive(t, "the stream's poll to read its reader's grants", held.reached)
		requireAuthMoved(t, "the stream, while its poll reads", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
		admitted := authSum(t, registry, authHeader)
		held.let()
		testwait.Receive(t, "the end of the answer's stream", served)
		if got, want := sink.text(), quotingStream("comment", comment.ID, phrase); got != want {
			t.Fatalf("the stream wrote\n%q\nwant\n%q", got, want)
		}
		requireAuthMoved(t, "the stream and its poll", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
		if ended := authSum(t, registry, authHeader); ended != admitted {
			t.Errorf("the series' sum went from %v to %v after the stream's admission, want it unchanged", admitted, ended)
		}
	})

	t.Run("a command run's", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{metrics: registry})
		run := startCommandBarRun(t, handler, "alice")
		before := authCounts(t, registry)

		sink, served := open(handler, commandBarRuns+"/"+run+"/events")
		testwait.Receive(t, "the start of the run's stream", sink.flushed)
		requireAuthMoved(t, "the stream, while it is open", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
		if stopped := dispatchRequest(t, handler, http.MethodPut, commandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice"); stopped.Code != http.StatusOK {
			t.Fatalf("stop the run: %d %s", stopped.Code, stopped.Body)
		}
		testwait.Receive(t, "the end of the run's stream", served)
		requireAuthMoved(t, "the stream and the stop", before, authCounts(t, registry), map[authCredential]int64{authHeader: 2})
	})
}

// A person's Undo writes back through the write routes' own handlers inside the person's request
// (serveGoingWrite), so what those handlers read of the person's grants is in that request's one
// observation, unlike the same write inside an agent's run (callApprovedRow). The row holds the
// first such read, found by the mutation its context carries.
//
// Control: serveGoingWrite dropping the timer for each of its callers is observed under the hold.
func TestAnUndosWriteReadsItsPersonsGrantsInItsObservedAuthTime(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	held := newHeldStatement(t, access.VisibleProjectsSQL)
	held.when = func(ctx context.Context, _ *pgx.Conn) bool { return goingMutation(ctx) != nil }
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{metrics: registry, tracer: held})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	before, spent := authCounts(t, registry), authSum(t, registry, authHeader)

	held.armed.Store(true)
	answered := startResultRequest(w.alice, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	testwait.Receive(t, "the reversal's write to read its person's grants", held.reached)
	testwait.Span(t, accessHeld, whyAccessIsHeld)
	held.let()
	requireCommandStatus(t, "the reversal", testwait.Receive(t, "the reversal's answer", answered), http.StatusOK)
	requireAuthMoved(t, "the reversal", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
	if observed := authSum(t, registry, authHeader) - spent; observed < accessHeld.Seconds() {
		t.Errorf("the reversal was observed with %.3f s, want at least the %s the test held its write's read", observed, accessHeld)
	}
	e4IssueTitle(t, w.alice, issue, "", "Unpublished chart")
}

// A document write that names a block of another document by its qualified address reads its
// writer's grants inside the write's transaction (refs.BlockTargets), in a package that knows no
// timer. That read is in the write's one observation, and the read of the named blocks after it,
// which those grants bound, is not. Each row holds one of the two, as the transaction sends it: the
// route's gates read the same grants before the transaction begins, so no table's lock holds the
// one read alone. The other row's bound is the time the write took less that hold.
//
// Control: Resolve that calls no hook is observed under the hold in the first row, still once.
//
//nolint:paralleltest // it swaps pmdoc's schema manifest (pmdoc.SetBlockSchemaForTest), since this build's introduces no qualified need.
func TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime(t *testing.T) {
	for _, row := range []struct {
		name, matches string
		access        bool
	}{
		{"the writer's grants", access.VisibleProjectsSQL, true},
		{"the blocks the write names", "membership as materialized", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			held := newHeldStatement(t, row.matches)
			held.when = func(_ context.Context, conn *pgx.Conn) bool { return conn.PgConn().TxStatus() == 'T' }
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{metrics: registry, tracer: held, settle: time.Hour})
			createReferenceAPIProject(t, handler, "CORE")
			parent := createSpecIssue(t, handler, "CORE", "# Scope")
			child := createChildIssue(t, handler, "CORE", parent.Key, "# Part")
			for _, issue := range []model.Issue{parent, child} {
				path := "/api/v1/issues/" + issue.Key + "/artifacts"
				if response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
					"name": "plan.md", "precondition": uploadBaseNamed(t, handler, path, "plan.md"),
					"content": ":::plan_task{#build}\nBuild the part.\n:::\n",
				}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("seed %s's plan: %d %s", issue.Key, response.Code, response.Body.String())
				}
			}
			var writer pmdoc.BlockSchema
			if err := json.Unmarshal(manifestAsOf(t, issueTreeNeedsCreatableSince(t)), &writer); err != nil {
				t.Fatal(err)
			}
			restore, err := pmdoc.SetBlockSchemaForTest(writer)
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+parent.Key+"/artifacts/plan-md/edits", map[string]any{
				"summary": "Add a task", "delete_count": 0,
				"ops": []map[string]any{{"op": "insert", "after": "end",
					"markdown": ":::plan_task{#after-build needs=\"dispatch://" + child.Key + "/artifact/plan-md#b-build\"}\nUse the build.\n:::\n"}},
			}, "alice")
			before, spent := authCounts(t, registry), authSum(t, registry, authHeader)

			held.armed.Store(true)
			began := time.Now()
			answered := startResultRequest(handler, request)
			testwait.Receive(t, "the write's transaction to read "+row.name, held.reached)
			testwait.Span(t, accessHeld, whyAccessIsHeld)
			held.let()
			if response := testwait.Receive(t, "the write's answer", answered); response.Code != http.StatusOK {
				t.Fatalf("the write naming %s's block: %d %s, want 200", child.Key, response.Code, response.Body.String())
			}
			took := time.Since(began)
			requireAuthMoved(t, "the write", before, authCounts(t, registry), map[authCredential]int64{authHeader: 1})
			observed := authSum(t, registry, authHeader) - spent
			if row.access && observed < accessHeld.Seconds() {
				t.Errorf("observed %.3f s, want at least the %s the test held the read", observed, accessHeld)
			}
			if !row.access && observed > (took-accessHeld).Seconds() {
				t.Errorf("observed %.3f s, want no more than the %s the write took without the read the test held", observed, took-accessHeld)
			}
		})
	}
}

// Two gates are answered by Envoy and send no statement: whether a session took over a direct
// conversation it asks to read, and whether a session's own credential is bound to the key its live
// registration was made with. Envoy's answer to each is in its request's one observation.
//
// Control: either call without its span is observed under the hold, and still once.
func TestAGateThatEnvoyAnswersIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		label      authCredential
		status     int
		envoy      func(*testing.T) http.Handler
		request    func(*testing.T, testServerOptions) (http.Handler, *http.Request)
	}{
		{"a session's read of a direct conversation it is not in", "/v1/sessions/s1/successors", authSharedToken, http.StatusForbidden,
			func(t *testing.T) http.Handler {
				live, sent := true, []map[string]any{}
				return sessionListenerHandler(t, &live, &sent)
			},
			func(t *testing.T, options testServerOptions) (http.Handler, *http.Request) {
				handler, database, _ := newTestServer(t, options)
				created := postAgentMessage(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
				}
				root := decodeBody[model.Message](t, created).ID
				awaitIntentsSettled(t, database, root)
				request := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root+"?session=s2", nil)
				request.Header.Set("Authorization", "Bearer agent-token")
				return handler, request
			}},
		{"a box's reservation of its session's move", "/v1/registry/" + brokerTestSession, authBrokerToken, http.StatusForbidden,
			func(*testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					WriteJSON(w, http.StatusOK, map[string]string{
						"session_id": brokerTestSession, "registration_principal": "person:" + brokerTestPerson, "key_thumbprint": "another-key",
					})
				})
			},
			func(t *testing.T, options testServerOptions) (http.Handler, *http.Request) {
				options.oidc = newServiceTokenIssuer(t).verifier(t)
				options.sessionMoveConsumers = []ServiceSubject{{Subject: sessionMoveWatch}}
				rig, box := newBrokerTokenRigOn(t, options), newBrokerCaller(t)
				answer := personScopedTokenAnswer(box.jkt)
				answer.Machine = "box@project.iam.gserviceaccount.com"
				rig.broker.Says("a-box-token", answer)
				return rig.handler, box.presenting(t, http.MethodPost, "/api/v2/session-moves", "a-box-token",
					map[string]string{"sandbox_uid": "019a0000-1234-7000-8000-000000000003", "registration_proof": "a-proof"})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := row.envoy(t)
			asked, release := make(chan struct{}, 1), make(chan struct{})
			var holding atomic.Bool
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if holding.Load() && r.URL.Path == row.path {
					asked <- struct{}{}
					<-release
				}
				answers.ServeHTTP(w, r)
			}))
			testcleanup.Add(t, listener.Close)
			registry := metrics.New()
			handler, request := row.request(t, testServerOptions{metrics: registry, envoyURL: listener.URL})
			before, sum := authCounts(t, registry), authSum(t, registry, row.label)
			holding.Store(true)
			answered := startResultRequest(handler, request)
			testwait.Receive(t, "the request's question to Envoy", asked)
			testwait.Span(t, accessHeld, "the series reads the real clock, which no fake clock moves, so the test holds Envoy's answer that long on it for the observation to show the wait")
			close(release)
			if response := testwait.Receive(t, "the answer once Envoy answered", answered); response.Code != row.status {
				t.Fatalf("%s: %d %s, want %d", row.name, response.Code, response.Body.String(), row.status)
			}
			requireAuthMoved(t, row.name, before, authCounts(t, registry), map[authCredential]int64{row.label: 1})
			if observed := authSum(t, registry, row.label) - sum; observed < accessHeld.Seconds() {
				t.Errorf("%s was observed with %.3f s, want at least the %s the test held Envoy's answer", row.name, observed, accessHeld)
			}
		})
	}
}
