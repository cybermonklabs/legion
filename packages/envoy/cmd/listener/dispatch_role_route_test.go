package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type roleRouteRig struct {
	*dispatchRig
	sends *sendWatch
}

type sendWatch struct {
	mu      sync.Mutex
	before  func()
	answers []watchedSend
}

type watchedSend struct {
	status int
	body   string
}

func (s *sendWatch) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sendRoute && r.URL.Path != "/v1/messages/send/search-v1" {
			next.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		before := s.before
		s.before = nil
		s.mu.Unlock()
		if before != nil {
			before()
		}
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		s.mu.Lock()
		s.answers = append(s.answers, watchedSend{status: recorder.Code, body: recorder.Body.String()})
		s.mu.Unlock()
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

func (s *sendWatch) beforeNextSend(step func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = step
}

func (s *sendWatch) answered() []watchedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]watchedSend(nil), s.answers...)
}

func roleRouteDispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, configure func(*dispatchapi.DepsInput),
) http.Handler {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := dispatchapi.DepsInput{
		Store: database, Identity: caller, AgentTokens: tokens, ServerURL: "https://dispatch.example",
		EnvoyURL: envoyURL, Docs: documents, Events: broker, AgentPublisher: publisher,
	}
	configure(&input)
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := dispatchapi.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	relayIntentsBeside(t, database, broker, background)
	return mux
}

func (rig *roleRouteRig) heard(t *testing.T, s *rigSession, texts []string, watched ...string) map[string][]relayedFrame {
	t.Helper()
	all := slices.Concat(texts, watched)
	frames := map[string][]relayedFrame{}
	take := func(frame relayedFrame) {
		for _, text := range all {
			if strings.Contains(string(frame.msg.Data), text) {
				frames[text] = append(frames[text], frame)
			}
		}
	}
	for {
		var missing []string
		for _, text := range texts {
			if len(frames[text]) == 0 {
				missing = append(missing, text)
			}
		}
		if len(missing) == 0 {
			break
		}
		take(testwait.Receive(t, fmt.Sprintf("a copy of each of %q at %s", missing, s.id), s.standIn.frames))
	}
	for _, frame := range rig.relayedBeforeMarker(t, s, "role-route-marker-") {
		take(frame)
	}
	return frames
}

func roleRouteListener(t *testing.T, rig *listenerRig) (http.Handler, clusterIssuer, *ciphertokentest.StubBroker, *ciphertokentest.Caller) {
	t.Helper()
	useDispatchPrincipal(rig.cold, rigDispatchPrincipal)
	broker := ciphertokentest.NewStubBroker(t)
	accountFile := filepath.Join(t.TempDir(), "listener-account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), rig.cold.client.Conn, 1); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	issuer := newClusterIssuer(t)
	listener := apiAuth(listenerAPIAuth{
		token:    rigSharedToken,
		verifier: issuer.verifier,
		accounts: []string{rigDispatchPrincipal, listenerListedSubject},
		brokers:  tokens,
		logger:   listenerRigLogger(t, "cold listener auth"),
	}, v1Routes(t, rig.cold))
	return listener, issuer, broker, ciphertokentest.NewCaller(t)
}
func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()

	t.Run("(2) no takeover, the holder continues: it receives each once", func(t *testing.T) {
		t.Parallel()
		relayClock := clocktest.New(time.Now())
		rig := newListenerRig(t, nil, func(relays *sessionRelays) {
			relays.clock = relayClock
		})
		const role = "route-continues"
		holder := rig.register(t, "ses_route_continues", "Holder")
		rig.claim(t, holder.id, role)
		rig.crash(t, holder)
		looked := rig.dispatchRequest(t, "the lookup of a role", "", role)
		var lapsed listenerwire.RoleRefusal
		if looked.Code != http.StatusNotFound || json.Unmarshal(looked.Body.Bytes(), &lapsed) != nil ||
			lapsed.Holder != holder.id || lapsed.HolderState != session.Unresponsive {
			t.Fatalf("the cold listener answered Dispatch's lookup of %s, whose holder crashed, with %d %s, want 404 naming %s unresponsive",
				role, looked.Code, looked.Body.String(), holder.id)
		}
		requireFoundIn(t, holder, rig.dispatchRequest(t, "the read of a session by its id", holder.id, ""), session.Unresponsive)
		texts := []string{"Continues message", "Continues mention"}
		for _, text := range texts {
			sent := httptest.NewRecorder()
			rig.listener.ServeHTTP(sent, dispatchsRequest(t, "a send for a role", holder.id, role, text, "Bearer "+rig.token))
			if sent.Code != http.StatusOK {
				t.Fatalf("Dispatch's send of %q for %s to its holder %s: status %d %s, want 200", text, role, holder.id, sent.Code, sent.Body.String())
			}
		}

		expireReceiptWait(t, relayClock)
		testwait.Until(t, "the offline relay to pause on the held clock", func() (int, bool) {
			pauses := len(edgeSessionLogLines(rig.deliveryLog.String(), "INFO", relayPausedPrefix, holder.id))
			return pauses, pauses > 0
		})
		relayClock.AwaitArmedAt(t, "the held relay pause", relayClock.Now().Add(relayPauseFirst))
		awaitSessionConsumerStored(t, rig.warm.client.Conn, holder.id)

		resumed := rig.register(t, holder.id, "Holder")
		receivedOnce(t, resumed, "", rig.heard(t, resumed, texts), texts...)
	})

	t.Run("(5) only Dispatch's own principal may mark a send with a role, and its refreshed token is taken", func(t *testing.T) {
		t.Parallel()
		rig := newListenerRig(t, nil)
		listener, issuer, broker, caller := roleRouteListener(t, rig)
		const role = "route-principal"
		holder := rig.register(t, "ses_route_principal", "Holder")
		rig.claim(t, holder.id, role)
		looked := httptest.NewRecorder()
		listener.ServeHTTP(looked, dispatchsRequest(t, "the lookup of a role", "", role, "", "Bearer "+issuer.token(t, rigDispatchPrincipal)))
		var held listenerwire.RoleHolder
		if looked.Code != http.StatusOK || json.Unmarshal(looked.Body.Bytes(), &held) != nil ||
			held.Holder != holder.id || held.HolderState != session.Live || !slices.Equal(held.Capabilities, dispatchModes) {
			t.Fatalf("the cold listener answered Dispatch's lookup of %s with %d %s, want 200 naming %s live, with the modes %v",
				role, looked.Code, looked.Body.String(), holder.id, dispatchModes)
		}

		const session = "ses_route_principal_caller"
		broker.Says("session-broker-token", sessionAnswer(session, "ada@example.com", caller.JKT()))
		dpop := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/send", "session-broker-token",
			fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"from a session","payload":"{}","idempotency_key":"principal-broker","role":%q}`, holder.id, role))
		fromSession := httptest.NewRecorder()
		listener.ServeHTTP(fromSession, dpop)
		refusedForRole(t, "a send with role from a session's broker token", fromSession)
		refusedForRole(t, "a send with role on the shared token", listenerSend(listener, holder.id, role, "principal-shared", "Bearer "+rigSharedToken, false))
		refusedForRole(t, "a send with role from another service's principal",
			listenerSend(listener, holder.id, role, "principal-other", "Bearer "+issuer.token(t, listenerListedSubject), false))
		open := apiAuth(listenerAPIAuth{logger: listenerRigLogger(t, "open listener")}, v1Routes(t, rig.cold))
		refusedForRole(t, "a send with role and no credential to an open listener", listenerSend(open, holder.id, role, "principal-none", "", false))
		unconfigured := *rig.cold
		useDispatchPrincipal(&unconfigured, "")
		refusedForRole(t, "a send with role from Dispatch's principal to a listener that names no Dispatch principal",
			listenerSend(apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "unconfigured listener auth")}, v1Routes(t, &unconfigured)),
				holder.id, role, "principal-unconfigured", "Bearer "+issuer.token(t, rigDispatchPrincipal), false))
		if accepted := listenerSend(listener, holder.id, role, "principal-dispatch", "Bearer "+issuer.token(t, rigDispatchPrincipal), false); accepted.Code != http.StatusOK {
			t.Fatalf("a send with role from Dispatch's principal: status %d body %s, want 200", accepted.Code, accepted.Body.String())
		}

		verifierClock := clocktest.New(time.Now())
		keys, err := oidc.NewKeys(testwait.Context(t), issuer.issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
		if err != nil {
			t.Fatalf("read the issuer's discovery document: %v", err)
		}
		expiring := apiAuth(listenerAPIAuth{
			token:    rigSharedToken,
			verifier: oidc.DiscoveredVerifier(oidc.NewWithKeysOn(issuer.issuer.URL(), listenerTestAudience, keys, verifierClock), oidc.WithWaitArm(testwait.BoundArm(t))),
			accounts: []string{rigDispatchPrincipal},
			logger:   listenerRigLogger(t, "listener auth on the row's clock"),
		}, v1Routes(t, rig.cold))
		claims := issuer.issuer.Claims(rigDispatchPrincipal, listenerTestAudience)
		expiry := time.Unix(claims["exp"].(int64), 0)
		firstToken := issuer.issuer.Mint(t, issuer.key, claims)
		const before, after = "Principal message before the rotation", "Principal message after the rotation"
		first := httptest.NewRecorder()
		expiring.ServeHTTP(first, dispatchsRequest(t, "a send for a role", holder.id, role, before, "Bearer "+firstToken))
		if first.Code != http.StatusOK {
			t.Fatalf("Dispatch's send on the first token: status %d %s, want 200", first.Code, first.Body.String())
		}
		requireSent(t, holder, first)
		rotated := issuer.issuer.Claims(rigDispatchPrincipal, listenerTestAudience)
		rotated["exp"] = expiry.Add(time.Hour).Unix()
		rotatedToken := issuer.issuer.Mint(t, issuer.key, rotated)
		verifierClock.Set(expiry.Add(time.Second))
		if expired := listenerSend(expiring, holder.id, role, "principal-expired", "Bearer "+firstToken, false); expired.Code != http.StatusUnauthorized {
			t.Fatalf("premise: the first token, once the listener's clock passed its exp: status %d body %s, want 401", expired.Code, expired.Body.String())
		}
		second := httptest.NewRecorder()
		expiring.ServeHTTP(second, dispatchsRequest(t, "a send for a role", holder.id, role, after, "Bearer "+rotatedToken))
		if second.Code != http.StatusOK {
			t.Fatalf("Dispatch's send on the rotated token after the first expired: status %d %s, want 200", second.Code, second.Body.String())
		}
		requireSent(t, holder, second)
		texts := []string{before, after}
		receivedOnce(t, holder, role, rig.heard(t, holder, texts), texts...)
	})

	t.Run("(8) R's claim is gone before Dispatch's send for R arrives: the send is refused 404 with code role_not_kept and nothing kept, and R's wake is reported", func(t *testing.T) {
		t.Parallel()
		rig := newListenerRig(t, nil)
		const role = "route-released"
		holder := rig.register(t, "ses_route_released_a", "Holder A")
		rig.claim(t, holder.id, role)
		rig.cold.wakes = newTestWakeReporter(t, rig.cold.client)
		wakes, err := rig.cold.client.Conn.SubscribeSync(bus.LegionWakeTopic)
		if err != nil {
			t.Fatalf("subscribe to the wake reports: %v", err)
		}
		t.Cleanup(func() { _ = wakes.Unsubscribe() })

		claims, err := rig.warm.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		if err := claims.Delete(role); err != nil {
			t.Fatalf("delete role %s's claim: %v", role, err)
		}
		sent := rig.dispatchRequest(t, "a send for a role", holder.id, role)
		requireNotKept(t, sent, role)
		if got := len(storedEnvelopes(t, rig.warm.client, bus.KeptRoleSubject(role))); got != 0 {
			t.Fatalf("role %s's kept lane holds %d copies after the refused send; want none", role, got)
		}
		awaitWake(t, wakes, wakeKindRole, role)
	})

	t.Run("(9) a send for R that asks connected_only, whose claim names another session, is refused 409 and keeps nothing", func(t *testing.T) {
		t.Parallel()
		rig := newListenerRig(t, nil)
		listener, issuer, _, _ := roleRouteListener(t, rig)
		const role = "route-connected-only"
		holder := rig.register(t, "ses_route_connected_only_a", "Holder A")
		rig.claim(t, holder.id, role)
		next := rig.register(t, "ses_route_connected_only_b", "Holder B")
		rig.claim(t, next.id, role)
		kept := func() int {
			t.Helper()
			return len(storedEnvelopes(t, rig.warm.client, bus.KeptRoleSubject(role)))
		}
		send := func(key string, connectedOnly bool) *httptest.ResponseRecorder {
			return listenerSend(listener, holder.id, role, key, "Bearer "+issuer.token(t, rigDispatchPrincipal), connectedOnly)
		}

		refused := send("connected-only-moved", true)
		if refused.Code != http.StatusConflict {
			t.Fatalf("a connected_only send to %s for %s, whose claim names %s: status %d body %s, want 409", holder.id, role, next.id, refused.Code, refused.Body.String())
		}
		if got := kept(); got != 0 {
			t.Fatalf("role %s's kept lane holds %d copies after the refused connected_only send; want none", role, got)
		}
		if accepted := send("connected-only-control", false); accepted.Code != http.StatusAccepted {
			t.Fatalf("control: the same send without connected_only: status %d body %s, want 202 kept", accepted.Code, accepted.Body.String())
		}
		if got := kept(); got != 1 {
			t.Fatalf("control: role %s's kept lane holds %d copies after the send without connected_only; want 1", role, got)
		}
	})
}
