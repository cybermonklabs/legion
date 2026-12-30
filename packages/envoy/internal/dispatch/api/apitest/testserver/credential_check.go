//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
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
)

type CheckProcess struct {
	Database  *store.Store
	Counter   *apitest.StatementCounter
	sessions  *peoplestore.PgSessionStore
	people    *peoplestore.PgPeopleStore
	Cache     *identity.Cache
	Clock     *clocktest.Fake
	Reads     *apitest.VerifierClock
	Documents *docs.Service
	handler   http.Handler
	server    *httptest.Server
	sockets   *apitest.ServedSockets
	Served    *api.ServerForTest
}

type checkMux interface {
	api.RouteMux
	http.Handler
}

func NewCheckProcessOn(t *testing.T, database *store.Store, check time.Duration, mux checkMux) *CheckProcess {
	t.Helper()
	counter := &apitest.StatementCounter{}
	traced := storetest.TracedStore(t, database, counter)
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
	return &CheckProcess{
		Database: traced, Counter: counter, sessions: sessions, people: people, Cache: cache, Clock: fake, Reads: reads,
		Documents: documents, handler: mux, server: server, sockets: sockets, Served: served,
	}
}

func (p *CheckProcess) Serve(t *testing.T, method, target string, body any, credential http.Header) *httptest.ResponseRecorder {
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
	p.handler.ServeHTTP(response, request)
	return response
}

func (p *CheckProcess) WsURL(path string) string {
	return "ws" + strings.TrimPrefix(p.server.URL, "http") + path
}

func (p *CheckProcess) OpenLive(t *testing.T, credential http.Header) *SocketClient {
	t.Helper()
	return OpenLiveSocketAt(t, gws.DefaultDialer, p.WsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), credential).Read()
}

func (p *CheckProcess) OpenDocument(t *testing.T, artifactID string, credential http.Header) *apitest.SyncedPeer {
	t.Helper()
	peer := &apitest.SyncedPeer{WsURL: p.WsURL("/ws/doc/" + artifactID), Sockets: p.sockets, Headers: credential, ArtifactID: artifactID, Doc: crdt.New()}
	peer.Connect(t)
	testcleanup.Add(t, peer.Close)
	return peer
}

func (p *CheckProcess) SignOut(t *testing.T) {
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

func LiveSocketOpen(client *SocketClient) func() (bool, string) {
	return func() (bool, string) {
		if client.Open() {
			return true, ""
		}
		return false, fmt.Sprint(client.Err)
	}
}
