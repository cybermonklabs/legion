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
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
	fake := clocktest.New(time.Now())
	reads := &apitest.VerifierClock{Fake: fake}
	cache := identity.NewCache(apitest.CacheClock{Fake: fake, Reads: reads})
	sessions := peoplestore.NewPgSessionStore(traced.Pool)
	people := peoplestore.NewPgPeopleStore(traced.Pool, apitest.TestSigningKey, nil)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions, Cache: cache, Membership: &identity.Membership{
		People: people, SignIn: apitest.EndedIssuer{}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: cache,
	}}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: traced, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: traced, Identity: person, IdentityCache: cache, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return &checkProcess{
		Database: traced, Counter: counter, sessions: sessions, people: people, Cache: cache, Clock: fake, Reads: reads,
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
	return &CheckPair{
		A: NewCheckProcess(t, database, check), B: NewCheckProcessOn(t, b, check, http.NewServeMux(), queryTracers...), Database: database,
		Cookie: apitest.SeedCheckCookie(t, database),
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
	created := p.A.Serve(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "A document", "spec": "The spec."}, p.Cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

func (p *CheckPair) EndSignInAsMembershipDoes(t *testing.T) {
	t.Helper()
	if _, err := p.Database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CheckPerson); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	p.A.Clock.Advance(identity.IdentityCacheTTL)
	if response := p.A.Serve(t, http.MethodGet, "/api/v1/whoami", nil, p.Cookie); response.Code != http.StatusUnauthorized {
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
