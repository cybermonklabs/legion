package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A browser proves its sign-in with the real session cookie, not the test server's trusted
// header. Its missing or explicitly empty build is refused before the WebSocket upgrades;
// nonempty builds, including dev, still serve frames. Authentication failures keep their own
// refusal rather than being mistaken for a signed-in page that omitted its build.
func TestLiveSocketCookieBuildCutover(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
	}, nil)
	oneSettledBuild(t, database)
	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	signedIn := http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
	invalidCookie := http.Header{"Cookie": {cookie.Name + "=not-a-session"}}
	invalidBearer := signedIn.Clone()
	invalidBearer.Set("Authorization", "Bearer not-a-token")

	for _, row := range []struct {
		name       string
		query      string
		header     http.Header
		wantStatus int
		wantCode   string
	}{
		{"cookie without build", "", signedIn, http.StatusBadRequest, "WEB_BUILD_REQUIRED"},
		{"cookie with explicit empty build", "?" + contracts.LiveSocketWebBuildParam + "=", signedIn, http.StatusBadRequest, "WEB_BUILD_REQUIRED"},
		{"cookie with dev build", "?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode(), signedIn, http.StatusSwitchingProtocols, ""},
		{"cookie with current build", "?" + url.Values{contracts.LiveSocketWebBuildParam: {"/assets/index-new.js"}}.Encode(), signedIn, http.StatusSwitchingProtocols, ""},
		{"no credential without build", "", nil, http.StatusUnauthorized, "NO_IDENTITY"},
		{"invalid cookie without build", "", invalidCookie, http.StatusUnauthorized, "NO_IDENTITY"},
		{"invalid bearer with valid cookie without build", "", invalidBearer, http.StatusUnauthorized, "UNAUTHORIZED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := rig.url + row.query
			if row.wantStatus == http.StatusSwitchingProtocols {
				client := openLiveSocketAt(t, gws.DefaultDialer, target, row.header).
					servedBy(database).read()
				client.sendText(t, []byte(`{"type":"unsubscribe"}`))
				client.refusal(t, "", "INVALID_FRAME")
				if !client.open() {
					t.Fatal("the socket ended, want it served")
				}
				return
			}

			conn, response, err := dialLive(t, gws.DefaultDialer, target, row.header)
			if conn != nil {
				_ = conn.Close()
			}
			if err == nil {
				t.Fatalf("the upgrade succeeded, want HTTP %d %s before upgrade", row.wantStatus, row.wantCode)
			}
			if response == nil {
				t.Fatalf("dial: %v, with no HTTP response", err)
			}
			defer response.Body.Close()
			if response.StatusCode != row.wantStatus {
				t.Fatalf("the upgrade answered HTTP %d, want %d %s", response.StatusCode, row.wantStatus, row.wantCode)
			}
			var refusal errorBody
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
				t.Fatalf("decode the upgrade's HTTP refusal: %v", err)
			}
			if refusal.Code != row.wantCode {
				t.Fatalf("the upgrade answered HTTP %d %+v, want code %s", response.StatusCode, refusal, row.wantCode)
			}
			rig.sockets(t, 0)
		})
	}
}

// The deployment bearer, personal token and broker session still work without a build, unlike
// the service-account token. The person-scoped token guards against deciding from Actor.Kind.
func TestLiveSocketCallersWithoutBuildRemainServed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		arrange func(*testing.T) (*liveSocketRig, http.Header)
		refused bool
	}{
		{"shared bearer", func(t *testing.T) (*liveSocketRig, http.Header) {
			return newLiveSocketRig(t, testServerOptions{}, nil), withBearer("agent-token")
		}, false},
		{"personal token", func(t *testing.T) (*liveSocketRig, http.Header) {
			rig := newLiveSocketRig(t, testServerOptions{}, nil)
			return rig, withBearer(personalTokenHolding(t, rig.database, model.ScopePerson))
		}, false},
		{"broker session", func(t *testing.T) (*liveSocketRig, http.Header) {
			broker := ciphertokentest.NewStubBroker(t)
			caller := newBrokerCaller(t)
			const token = "a-live-socket-session-token"
			broker.Says(token, liveNamedToken(caller.jkt))
			rig := newLiveSocketRig(t, testServerOptions{brokerTokens: stubBrokerTokens(t, broker)}, nil)
			return rig, caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		}, false},
		{"service token", func(t *testing.T) (*liveSocketRig, http.Header) {
			issuer := newServiceTokenIssuer(t)
			rig := newLiveSocketRig(t, testServerOptions{oidc: issuer.verifier(t)}, nil)
			return rig, withBearer(issuer.mint(t, serviceTokenAudience))
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, header := row.arrange(t)
			oneSettledBuild(t, rig.database)
			if row.refused {
				conn, response, err := gws.DefaultDialer.Dial(rig.url, header)
				if conn != nil {
					_ = conn.Close()
				}
				if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
					t.Fatalf("service-account WebSocket upgrade: response %v, error %v, want HTTP 401", response, err)
				}
				_ = response.Body.Close()
				return
			}
			client := rig.open(t, gws.DefaultDialer, header).read()
			client.sendText(t, []byte(`{"type":"unsubscribe"}`))
			client.refusal(t, "", "INVALID_FRAME")
			if !client.open() {
				t.Fatal("the socket ended, want the caller served without a build")
			}
		})
	}
}
