package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file is the listener's half of the check c-dispatch-role-route: Dispatch's sends for a
// route to a role, as Dispatch's envoy client makes them (dispatchFramesFile), to the real
// listener behind its real API auth. Dispatch's half, its API's sends through the listener's own
// binary (listenerservertest), is the test of the same name in internal/dispatch/outbox. Here the
// listener behind its API auth takes the role mark from Dispatch's principal alone; the rows that
// need the listener's own clocks, its auth's other credentials or its wake reports are here, and
// the reply routes' rows are TestAReplyToARoleRouteAttemptComesFromTheRolesHolder in
// internal/dispatch/api.

// roleRouteListener is the cold listener of rig behind apiAuth, as Dispatch reaches it: the shared
// token, a projected-token verifier over a local issuer admitting Dispatch's account and one other
// service's, and broker tokens over a stub broker. It returns that listener, its issuer, the stub
// broker and a caller of the broker.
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

// Dispatch sends for a route to role R whose holder is past the live window go to the holder's own
// session, marked with R. The rows of c-dispatch-role-route that need the listener's own hand are
// here, each with the sends Dispatch's envoy client makes: (2) the holder that comes back is handed
// what it missed by its new registration, (5) only Dispatch's own principal marks a send, and the
// listener takes its refreshed token, (8) a send for R after R's claim is gone keeps nothing and
// reports R's wake, and (9) a send asking connected_only, whose claim names another session, keeps
// nothing.
func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()

	t.Run("(2) no takeover, the holder continues: it receives each once", func(t *testing.T) {
		// A rig of this row's own keeps other rows' unanswered frames from satisfying its
		// receipt-deadline witness and leaves their relay retries on the real clock.
		relayClock := clocktest.New(time.Now())
		rig := newListenerRig(t, nil, func(relays *sessionRelays) {
			relays.clock = relayClock
		})
		const role = "route-continues"
		holder := rig.register(t, "ses_route_continues", "Holder")
		rig.claim(t, holder.id, role)
		rig.crash(t, holder)
		texts := []string{"Continues message", "Continues mention"}
		for _, text := range texts {
			sent := httptest.NewRecorder()
			rig.listener.ServeHTTP(sent, dispatchsRequest(t, "a send for a role", holder.id, role, text, "Bearer "+rig.token))
			if sent.Code != http.StatusOK {
				t.Fatalf("Dispatch's send of %q for %s to its holder %s: status %d %s, want 200", text, role, holder.id, sent.Code, sent.Body.String())
			}
		}

		// End the unanswered frame's receipt wait, then hold the relay's pause timer. Opening
		// the replacement subscription cannot let the old epoch send again: only the new
		// epoch's registration can end this pause, by cancelling the old run (sessionRelays.apply).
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

		// A listener of the row's own whose verifier judges a token's exp on a clock the row moves
		// (oidc.NewWithKeysOn). Dispatch's send presents the token its file holds; the file is then
		// rewritten with a new token, as the kubelet rewrites a projected token before it expires,
		// which Dispatch reads for its next send (its half of this row), and the verifier's clock is
		// moved past the first token's exp, so the listener refuses that token and takes the rotated
		// one. Each of the two sends is Dispatch's for the role, and the holder receives each once,
		// marked.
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
		texts := []string{before, after}
		receivedOnce(t, holder, role, rig.heard(t, holder, texts), texts...)
	})

	t.Run("(8) R's claim is gone before Dispatch's send for R arrives: the send is refused 404 with code role_not_kept and nothing kept, and R's wake is reported", func(t *testing.T) {
		t.Parallel()
		rig := newListenerRig(t, nil)
		const role = "route-released"
		holder := rig.register(t, "ses_route_released_a", "Holder A")
		rig.claim(t, holder.id, role)
		wakesCtx, stopWakes := context.WithCancel(context.Background())
		t.Cleanup(stopWakes)
		rig.cold.wakes = newWakeReporter(wakesCtx, rig.cold.client)
		wakes, err := rig.cold.client.Conn.SubscribeSync(bus.LegionWakeTopic)
		if err != nil {
			t.Fatalf("subscribe to the wake reports: %v", err)
		}
		t.Cleanup(func() { _ = wakes.Unsubscribe() })

		// The role's claim is deleted, as the reaper deletes a released pod's, between Dispatch's
		// lookup of the role and its send.
		claims, err := rig.warm.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		if err := claims.Delete(role); err != nil {
			t.Fatalf("delete role %s's claim: %v", role, err)
		}
		sent := rig.dispatchRequest(t, "a send for a role", holder.id, role)
		requireNotKept(t, []watchedSend{{status: sent.Code, body: sent.Body.String()}}, role)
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
