//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type DocumentSocketTokenRig struct {
	Broker          *ciphertokentest.StubBroker
	Verifier        *ciphertoken.Verifier
	Database        *store.Store
	Statements      *apitest.PoolStatements
	Tokens          *BrokerTokenRig
	ServiceTokens   *apitest.ServiceTokenIssuer
	ServiceVerifies *countedServiceVerifier
	Sessions        *peoplestore.PgSessionStore
	Logins          *apitest.CountedLogins
	VerifierClock   *apitest.VerifierClock
	Served          *api.ServerForTest
	Documents       *docs.Service
	Cookie          *http.Cookie
	Api             http.Handler
	Server          *httptest.Server
	Sockets         *apitest.ServedSockets
	ArtifactID      string
}

func NewDocumentSocketTokenRig(t *testing.T, check time.Duration, fake *clocktest.Fake, options ...func(*apitest.DocumentSocketRigConfig)) *DocumentSocketTokenRig {
	t.Helper()
	ctx := context.Background()
	var config apitest.DocumentSocketRigConfig
	for _, option := range options {
		option(&config)
	}
	rig := &DocumentSocketTokenRig{VerifierClock: &apitest.VerifierClock{Fake: fake}, Statements: &apitest.PoolStatements{}}
	var beats clock.Clock
	var verifierOptions []func(*ciphertoken.Options)
	if fake != nil {
		beats = fake
		if config.Ahead != 0 {
			beats = clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(config.Ahead) })
		}
		verifierOptions = append(verifierOptions, func(options *ciphertoken.Options) { options.Now = rig.VerifierClock.Now })
	}
	verifierOptions = append(verifierOptions, config.Verifier...)
	tracer := rig.Statements
	var identityCache *identity.Cache
	if config.BrokerTokenServer {
		rig.Tokens = NewBrokerTokenRigOn(t, TestServerOptions{Tracer: tracer}, verifierOptions...)
		rig.Database, rig.Broker, rig.Verifier = rig.Tokens.Database, rig.Tokens.Broker, rig.Tokens.Deps.BrokerTokens
		identityCache = rig.Tokens.Deps.IdentityCache
	} else {
		rig.Broker = ciphertokentest.NewStubBroker(t)
		rig.Database = storetest.TracedStore(t, storetest.Open(t), tracer)
		rig.Verifier = apitest.StubBrokerTokens(t, rig.Broker, verifierOptions...)(rig.Database)
	}
	var serviceVerifier core.ServiceTokenVerifier
	if config.ServiceAccounts {
		rig.ServiceTokens = apitest.NewServiceTokenIssuer(t)
		rig.ServiceVerifies = &countedServiceVerifier{ServiceTokenVerifier: rig.ServiceTokens.Verifier(t)}
		serviceVerifier = rig.ServiceVerifies
	}
	rig.Sessions = peoplestore.NewPgSessionStore(rig.Database.Pool)
	person := identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: rig.Sessions}
	rig.Logins = &apitest.CountedLogins{Identity: person}
	broker := events.NewBroker()
	rig.Documents = docs.New(docs.Deps{Store: rig.Database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), apitest.DocumentSocketTestWait)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- rig.Documents.Shutdown(shutdown) }()
		if err, returned := testwait.Within(done, apitest.DocumentSocketTestWait+time.Second); !returned {
			t.Errorf("the document service's shutdown did not return within %s", apitest.DocumentSocketTestWait+time.Second)
		} else if err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: rig.Database, Identity: rig.Logins, AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: apitest.TestServerURL, Docs: rig.Documents, Events: broker, OIDC: serviceVerifier,
		BrokerTokens: rig.Verifier, CredentialCheck: check, Clock: beats, IdentityCache: identityCache,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	rig.Served = app.MountForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, rig.Served) })
	rig.Api = mux
	rig.Sockets = &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	rig.Server = httptest.NewServer(rig.Sockets.Serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.Server.Close)

	apitest.SeedPeople(t, rig.Database, apitest.DocumentSocketPerson)
	generation, err := rig.Sessions.EnsureSession(ctx, apitest.DocumentSocketPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.Cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(apitest.DocumentSocketPerson, generation, apitest.TestSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return rig
}

func (rig *DocumentSocketTokenRig) CreateSpec(t *testing.T) {
	t.Helper()
	signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		request.AddCookie(rig.Cookie)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		rig.Api.ServeHTTP(response, request)
		return response
	}
	if response := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := signedIn(http.MethodPost, "/api/v2/issues", map[string]string{"project": "TEST", "title": "Live document", "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.ArtifactID = apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

func (rig *DocumentSocketTokenRig) OpenDocument(t *testing.T, room string, withCookie bool, beside http.Header) *apitest.SyncedPeer {
	t.Helper()
	headers := beside.Clone()
	if headers == nil {
		headers = http.Header{}
	}
	if withCookie {
		headers.Set("Cookie", rig.Cookie.Name+"="+rig.Cookie.Value)
	}
	peer := &apitest.SyncedPeer{
		WsURL: "ws" + strings.TrimPrefix(rig.Server.URL, "http") + "/ws/doc/" + room, Sockets: rig.Sockets,
		Headers: headers, ArtifactID: room, Doc: crdt.New(),
	}
	peer.Connect(t)
	testcleanup.Add(t, peer.Close)
	return peer
}

func (rig *DocumentSocketTokenRig) OpenLiveSocket(t *testing.T, caller *BrokerCaller, token string) *SocketClient {
	t.Helper()
	return OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+core.LiveSocketPatternForTest,
		apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil))).Read()
}
