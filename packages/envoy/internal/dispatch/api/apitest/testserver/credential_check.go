//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type checkProcess struct {
	Database  *store.Store
	Counter   *apitest.StatementCounter
	sessions  *peoplestore.PgSessionStore
	people    *peoplestore.PgPeopleStore
	Cache     *identity.Cache
	Clock     *clocktest.Fake
	Reads     *apitest.VerifierClock
	Documents *docs.Service
	Handler   http.Handler
	server    *httptest.Server
	sockets   *apitest.ServedSockets
	Served    *api.ServerForTest
}

func NewCheckProcess(t *testing.T, database *store.Store, check time.Duration) *checkProcess {
	t.Helper()
	return NewCheckProcessOn(t, database, check, http.NewServeMux())
}

type checkMux interface {
	api.RouteMux
	http.Handler
}

func NewCheckProcessOn(t *testing.T, database *store.Store, check time.Duration, mux checkMux, queryTracers ...pgx.QueryTracer) *checkProcess {
	t.Helper()
	counter := &apitest.StatementCounter{}
	var tracer pgx.QueryTracer = counter
	if len(queryTracers) > 0 {
		tracer = multitracer.New(append([]pgx.QueryTracer{counter}, queryTracers...)...)
	}
	traced := storetest.TracedStore(t, database, tracer)
	process := buildCheckProcess(t, t.Context(), traced, check, mux, apitest.CleanupsOf(t))
	process.Counter = counter
	return process
}

func buildCheckProcess(t *testing.T, lifetime context.Context, database *store.Store, check time.Duration, mux checkMux, atEnd func(func())) *checkProcess {
	t.Helper()
	fake := clocktest.New(time.Now())
	reads := &apitest.VerifierClock{Fake: fake}
	cache := identity.NewCache(apitest.CacheClock{Fake: fake, Reads: reads})
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	people := peoplestore.NewPgPeopleStore(database.Pool, apitest.TestSigningKey, nil)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Cache: cache, Membership: &identity.Membership{
		People: people, SignIn: apitest.EndedIssuer{}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: cache,
	}}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	atEnd(func() { _ = documents.Shutdown(context.Background()) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: person, IdentityCache: cache, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	served := api.RegisterForTest(mux, lifetime, deps)
	atEnd(func() { WaitBackgroundOf(t, served) })
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(mux.ServeHTTP))
	atEnd(server.Close)
	return &checkProcess{
		Database: database, sessions: sessions, people: people, Cache: cache, Clock: fake, Reads: reads,
		Documents: documents, Handler: mux, server: server, sockets: sockets, Served: served,
	}
}

func (p *checkProcess) Serve(t *testing.T, method, target string, body any, credential http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range credential {
		request.Header[name] = values
	}
	response := httptest.NewRecorder()
	p.Handler.ServeHTTP(response, request)
	return response
}

func (p *checkProcess) WsURL(path string) string {
	return "ws" + strings.TrimPrefix(p.server.URL, "http") + path
}

func (p *checkProcess) OpenLive(t *testing.T, credential http.Header) *SocketClient {
	t.Helper()
	return OpenLiveSocketAt(t, gws.DefaultDialer, p.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), credential).Read()
}

func (p *checkProcess) OpenDocument(t *testing.T, artifactID string, credential http.Header) *apitest.SyncedPeer {
	t.Helper()
	peer := &apitest.SyncedPeer{WsURL: p.WsURL("/ws/doc/" + artifactID), Sockets: p.sockets, Headers: credential, ArtifactID: artifactID, Doc: crdt.New()}
	peer.Connect(t)
	testcleanup.Add(t, peer.Close)
	return peer
}

func (p *checkProcess) SignOut(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := p.sessions.RevokeSessions(ctx, apitest.CheckPerson); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	if err := p.people.End(ctx, apitest.CheckPerson); err != nil {
		t.Fatalf("forget the sign-in: %v", err)
	}
	p.Cache.ForgetLogin(apitest.CheckPerson)
}

type CheckPair struct {
	A, B     *checkProcess
	Database *store.Store
	Cookie   http.Header
}

func NewCheckPair(t *testing.T, check time.Duration) *CheckPair {
	t.Helper()
	database := storetest.Open(t)
	return NewCheckPairOn(t, database, database, check)
}

func NewCheckPairOn(t *testing.T, database, b *store.Store, check time.Duration, queryTracers ...pgx.QueryTracer) *CheckPair {
	t.Helper()
	pair := checkPairOn(t, database, b, check, queryTracers...)
	pair.Cookie = apitest.SeedCheckCookie(t, database)
	return pair
}

// NewCheckPairFromSeed opens two fresh processes on a private copy of a signed-in spec fixture.
func NewCheckPairFromSeed(t *testing.T, database *store.Store, cookie http.Header) *CheckPair {
	t.Helper()
	pair := checkPairOn(t, database, database, 0)
	pair.Cookie = cookie.Clone()
	return pair
}

func checkPairOn(t *testing.T, database, b *store.Store, check time.Duration, queryTracers ...pgx.QueryTracer) *CheckPair {
	t.Helper()
	return &CheckPair{
		A: NewCheckProcess(t, database, check), B: NewCheckProcessOn(t, b, check, http.NewServeMux(), queryTracers...), Database: database,
	}
}

func (p *CheckPair) Mint(t *testing.T, body map[string]any) (id, secret string) {
	t.Helper()
	response := p.A.Serve(t, http.MethodPost, "/api/v1/me/agent-tokens", body, p.Cookie)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint a token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	minted := apitest.DecodeBody[apitest.AgentTokenResponse](t, response)
	return minted.ID, minted.Token
}

func (p *CheckPair) CreateSpec(t *testing.T) string {
	t.Helper()
	if response := p.A.Serve(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}, p.Cookie); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := p.A.Serve(t, http.MethodPost, "/api/v2/issues", map[string]string{"project": "TEST", "title": "A document", "spec": "The spec."}, p.Cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

// SeedCheckSpec serves the same sign-in, project and spec setup as a check pair.
// The caller stops the seed process before copying, with the spec's pending settlements still owed.
func SeedCheckSpec(t *testing.T, database *store.Store) (string, http.Header, func()) {
	t.Helper()
	lifetime, cancel := context.WithCancel(t.Context())
	var cleanups []func()
	stop := sync.OnceFunc(func() {
		cancel()
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	})
	built := false
	defer func() {
		if !built {
			stop()
		}
	}()
	process := buildCheckProcess(t, lifetime, database, 0, http.NewServeMux(), func(cleanup func()) {
		cleanups = append(cleanups, cleanup)
	})
	process.Documents.LeaveOwedSettlementsAtStopForTest()
	cookie := apitest.SeedCheckCookie(t, database)
	pair := &CheckPair{A: process, Database: database, Cookie: cookie}
	document := pair.CreateSpec(t)
	if mark := api.ServerBootMarkForTest(process.Served); mark != nil {
		testwait.Receive(t, "the sign-in fixture server's boot mark", mark)
	}
	built = true
	return document, cookie, stop
}

func (p *CheckPair) EndSignInAsMembershipDoes(t *testing.T) {
	t.Helper()
	if _, err := p.Database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CheckPerson); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	p.A.Clock.Advance(identity.IdentityCacheTTL)
	if response := p.A.Serve(t, http.MethodGet, "/api/v2/me", nil, p.Cookie); response.Code != http.StatusUnauthorized {
		t.Fatalf("the request on A that finds the confirmation lapsed: status=%d body=%s, want 401 once the issuer refused the refresh", response.Code, response.Body.String())
	}
}

func (rig *DocumentSocketTokenRig) LeaveAnswerKept(t *testing.T, caller *BrokerCaller, token string) {
	t.Helper()
	response := httptest.NewRecorder()
	rig.Api.ServeHTTP(response, caller.Presenting(t, http.MethodGet, apitest.WhoamiTarget, token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("the request that leaves the verifier's answer kept: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}
