//go:build envoy_observation_test

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/gorilla/websocket"
)

func selectObservationLifecycle(t *testing.T) time.Time {
	t.Helper()
	oldBuild, oldToken, oldWatch := relayLifecycleBuild, observationTokenClock, observationSocketClock
	t.Cleanup(func() {
		relayLifecycleBuild, observationTokenClock, observationSocketClock = oldBuild, oldToken, oldWatch
	})
	relayLifecycleBuild = "controlled"
	at := time.Now().UTC().Truncate(time.Second)
	settings := map[string]string{
		observationAddrSetting:       "127.0.0.1:0",
		observationClockStartSetting: at.Format(time.RFC3339),
	}
	if err := initializeObservationClocks(func(name string) (string, bool) {
		value, ok := settings[name]
		return value, ok
	}); err != nil {
		t.Fatal(err)
	}
	return at
}

func observationControlFor(t *testing.T) *listenertest.Control {
	t.Helper()
	server := httptest.NewServer(observationRoutes(listenerObservation))
	t.Cleanup(server.Close)
	return listenertest.NewControl(t, strings.TrimPrefix(server.URL, "http://"))
}

func TestObservationNamedClocksMoveOnlyTheirConsumers(t *testing.T) {
	at := selectObservationLifecycle(t)
	control := observationControlFor(t)
	presenceBefore := control.Clock(t).Now
	presence := observationClock.NewTimer(time.Hour)
	defer presence.Stop()
	lifecycle := observationTokenClock.NewTimer(2 * time.Second)
	defer lifecycle.Stop()
	watch := observationSocketClock.NewTimer(time.Second)
	defer watch.Stop()
	if got := control.AdvanceNamed(t, "socket-check", time.Second); !got.Now.Equal(at.Add(time.Second)) {
		t.Fatalf("watch now = %s", got.Now)
	}
	testwait.Receive(t, "the watch timer", watch.C())
	select {
	case <-lifecycle.C():
		t.Fatal("moving the watch clock fired a lifecycle timer")
	default:
	}
	if got := control.NamedClock(t, "token-lifecycle"); !got.Now.Equal(at) {
		t.Fatalf("moving the watch clock moved lifecycle time to %s", got.Now)
	}
	if got := control.SetNamedClock(t, "token-lifecycle", at.Add(2*time.Second)); !got.Now.Equal(at.Add(2 * time.Second)) {
		t.Fatalf("lifecycle now = %s", got.Now)
	}
	testwait.Receive(t, "the lifecycle timer", lifecycle.C())
	if got := control.NamedClock(t, "presence"); !got.Now.Equal(presenceBefore) {
		t.Fatalf("named socket clocks moved presence time to %s", got.Now)
	}
	if got := control.Advance(t, time.Hour); !got.Now.Equal(presenceBefore.Add(time.Hour)) {
		t.Fatalf("legacy advance now = %s", got.Now)
	}
	testwait.Receive(t, "the legacy presence timer", presence.C())
	if got := control.SetClock(t, presenceBefore); !got.Now.Equal(presenceBefore) {
		t.Fatalf("legacy set no longer restores presence time: %s", got.Now)
	}
}

func TestObservationNamedClocksRejectInvalidAndBackwardMoves(t *testing.T) {
	at := selectObservationLifecycle(t)
	server := httptest.NewServer(observationRoutes(newObservation()))
	defer server.Close()
	for _, body := range []string{
		`{"name":"token-lifecycle","set":"` + at.Add(-time.Second).Format(time.RFC3339) + `"}`,
		`{"name":"socket-check","advance":"-1s"}`,
		`{"name":"missing","advance":"1s"}`,
		`{"name":"token-lifecycle","advance":"1s","set":"` + at.Format(time.RFC3339) + `"}`,
	} {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL+"/test/clock", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("move %s answered %d", body, response.StatusCode)
		}
	}
	if !observationTokenClock.Now().Equal(at) || !observationSocketClock.Now().Equal(at) {
		t.Fatal("a refused move changed a named clock")
	}
	observationTokenClock, observationSocketClock = nil, nil
	control := listenertest.NewControl(t, strings.TrimPrefix(server.URL, "http://"))
	_ = control.Clock(t)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/test/clock?name=token-lifecycle", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unselected lifecycle clock answered %d", response.StatusCode)
	}
}

func TestObservationLifecycleRequiresAnExplicitWholeSecondOrigin(t *testing.T) {
	old := relayLifecycleBuild
	t.Cleanup(func() { relayLifecycleBuild = old })
	for _, row := range []struct {
		build, origin string
		address       bool
	}{
		{build: "unknown", origin: "2030-01-01T00:00:00Z", address: true},
		{origin: "2030-01-01T00:00:00Z", address: true},
		{build: "controlled", address: true},
		{build: "controlled", origin: "2030-01-01T00:00:00.5Z", address: true},
		{build: "controlled", origin: "not-a-time", address: true},
		{build: "controlled", origin: "2030-01-01T00:00:00Z"},
	} {
		relayLifecycleBuild = row.build
		err := initializeObservationClocks(func(name string) (string, bool) {
			switch name {
			case observationClockStartSetting:
				return row.origin, row.origin != ""
			case observationAddrSetting:
				return "127.0.0.1:0", row.address
			}
			return "", false
		})
		if err == nil {
			t.Fatalf("accepted build %q, origin %q, address %t", row.build, row.origin, row.address)
		}
	}
}

type observedSocketRig struct {
	control *listenertest.Control
	sockets *relaySockets
	broker  *ciphertokentest.StubBroker
	caller  *ciphertokentest.Caller
	server  *httptest.Server
	at      time.Time
}

func newObservedSocketRig(t *testing.T) *observedSocketRig {
	t.Helper()
	at := selectObservationLifecycle(t)
	broker := ciphertokentest.NewStubBroker(t)
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
		options.Now = relayTokenNow()
		options.HTTP = listenerFixtureHTTP(t)
	})
	sockets := newRelaySockets(nil, tokens, logging.NewWithWriter("observed-socket", io.Discard))
	checkContext := testwait.Context(t)
	sockets.relaySocketCheckEvery = time.Second
	sockets.checkContext = func() (context.Context, context.CancelFunc) { return context.WithCancel(checkContext) }
	giveUp := untilGiveUp(t)
	sockets.upgrader.HandshakeTimeout = giveUp
	sockets.pongFloor = giveUp
	sockets.writeWait = giveUp
	sockets.closeGrace = giveUp
	sockets.flushWait = giveUp
	mux := http.NewServeMux()
	mux.Handle(relaySocketPattern, relaySocketRoute(sockets))
	server := httptest.NewServer(apiAuth(listenerAPIAuth{brokers: tokens, logger: sockets.logger}, mux))
	t.Cleanup(server.Close)
	return &observedSocketRig{control: observationControlFor(t), sockets: sockets, broker: broker, caller: ciphertokentest.NewCaller(t), server: server, at: at}
}

func (rig *observedSocketRig) open(t *testing.T, session string) (*websocket.Conn, listenertest.Event) {
	t.Helper()
	token := "observed-token-" + session
	answer := sessionAnswer(session, "reader@example.com", rig.caller.JKT())
	answer.ExpiresAt = rig.at.Add(20 * time.Second).Unix()
	rig.broker.Says(token, answer)
	signed := rig.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), token)
	header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	after := rig.control.Seq(t)
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: untilGiveUp(t)}
	conn, response, err := dialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), header)
	if err != nil {
		t.Fatalf("open observed socket: %v (%v)", err, response)
	}
	arm := rig.control.Await(t, after, "the socket's initial timers", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventSocketCheckArmed && event.SessionID == session
	})
	t.Cleanup(func() {
		_ = conn.Close()
		rig.control.Await(t, arm.Seq, "the socket watcher to return", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventSocketWatchExited && event.SocketID == arm.SocketID
		})
	})
	return conn, arm
}

func socketInstanceEvent(kind string, id uint64, ordinal uint64) func(listenertest.Event) bool {
	return func(event listenertest.Event) bool {
		return event.Kind == kind && event.SocketID == id && event.Socket != nil && event.Socket.Ordinal == ordinal
	}
}

func TestObservationSocketChecksCompleteRearmAndExitByInstance(t *testing.T) {
	rig := newObservedSocketRig(t)
	conn, arm := rig.open(t, "ses_observed_reopen")
	if arm.SocketID == 0 || arm.Socket.Ordinal != 1 || !arm.Socket.NextWatch.Equal(rig.at.Add(time.Second)) || !arm.Socket.NextExpiry.Equal(rig.at.Add(20*time.Second)) {
		t.Fatalf("initial socket arm = %+v, payload %+v", arm, arm.Socket)
	}
	if got := rig.control.NamedClock(t, "socket-check"); !slices.Contains(got.Armed, arm.Socket.NextWatch) {
		t.Fatalf("the initial arm preceded its watch timer: %+v", got)
	}
	if got := rig.control.NamedClock(t, "token-lifecycle"); !slices.Contains(got.Armed, arm.Socket.NextExpiry) {
		t.Fatalf("the initial arm preceded its expiry timer: %+v", got)
	}
	rig.control.AdvanceNamed(t, "token-lifecycle", time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	completed := rig.control.Await(t, arm.Seq, "check one to finish", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "completed" || completed.Socket.Code != 0 || !completed.Socket.At.Equal(rig.at.Add(time.Second)) {
		t.Fatalf("normal check result = %+v", completed.Socket)
	}
	rearmed := rig.control.Await(t, completed.Seq, "check two to arm", socketInstanceEvent(listenertest.EventSocketCheckArmed, arm.SocketID, 2))
	if !rearmed.Socket.NextWatch.Equal(rig.at.Add(2 * time.Second)) {
		t.Fatalf("rearmed watch = %+v", rearmed.Socket)
	}
	_ = conn.Close()
	exit := rig.control.Await(t, rearmed.Seq, "the first instance to exit", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 2))
	if got := rig.control.NamedClock(t, "socket-check"); len(got.Armed) != 0 {
		t.Fatalf("watch exit preceded timer cleanup: %+v", got)
	}
	if got := rig.control.NamedClock(t, "token-lifecycle"); len(got.Armed) != 0 {
		t.Fatalf("watch exit preceded expiry cleanup: %+v", got)
	}
	_, reopened := rig.open(t, "ses_observed_reopen")
	if reopened.SocketID == arm.SocketID || reopened.Socket.Ordinal != 1 || reopened.Seq <= exit.Seq {
		t.Fatalf("reopened socket reused the first instance: old %+v, new %+v", arm, reopened)
	}
}

func holdObservedSocketVerdict(t *testing.T, rig *observedSocketRig, session string) (<-chan struct{}, func()) {
	t.Helper()
	reached, release := make(chan struct{}), make(chan struct{})
	ctx := testwait.Context(t)
	var once sync.Once
	answer := sessionAnswer(session, "reader@example.com", rig.caller.JKT())
	answer.ExpiresAt = rig.at.Add(20 * time.Second).Unix()
	rig.broker.Answers("observed-token-"+session, func(w http.ResponseWriter) {
		once.Do(func() { close(reached) })
		select {
		case <-release:
		case <-ctx.Done():
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	var released sync.Once
	unhold := func() { released.Do(func() { close(release) }) }
	t.Cleanup(unhold)
	return reached, unhold
}

func TestObservationSocketCompletionWaitsForVerdictSettlement(t *testing.T) {
	rig := newObservedSocketRig(t)
	_, arm := rig.open(t, "ses_observed_held")
	reached, release := holdObservedSocketVerdict(t, rig, arm.SessionID)
	rig.control.AdvanceNamed(t, "token-lifecycle", 8*time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	testwait.Receive(t, "the real verifier's held broker response", reached)
	for _, event := range rig.control.Events(t, arm.Seq) {
		if event.SocketID == arm.SocketID && event.Kind != listenertest.EventSocketCheckArmed {
			t.Fatalf("the held verdict advertised settlement: %+v", event)
		}
	}
	release()
	completed := rig.control.Await(t, arm.Seq, "the released verdict", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "completed" {
		t.Fatalf("a normal verdict's own cancellation became terminal: %+v", completed.Socket)
	}
	rig.control.Await(t, completed.Seq, "the next check", socketInstanceEvent(listenertest.EventSocketCheckArmed, arm.SocketID, 2))
}

func TestObservationSocketContextEndIsTerminalBeforeVerdictCleanup(t *testing.T) {
	rig := newObservedSocketRig(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	rig.sockets.checkContext = func() (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }
	_, arm := rig.open(t, "ses_observed_context")
	reached, release := holdObservedSocketVerdict(t, rig, arm.SessionID)
	rig.control.AdvanceNamed(t, "token-lifecycle", 8*time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	testwait.Receive(t, "the broker response before cancellation", reached)
	cancel()
	completed := rig.control.Await(t, arm.Seq, "the canceled check", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "context-ended" || completed.Socket.Code != websocket.CloseTryAgainLater || completed.Socket.Reason != relaySocketReasonBrokerUnavailable {
		t.Fatalf("context-ending result = %+v", completed.Socket)
	}
	exit := rig.control.Await(t, completed.Seq, "the canceled watch to exit", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 1))
	if exit.Socket.Outcome != "context-ended" {
		t.Fatalf("watch exit lost its terminal result: %+v", exit.Socket)
	}
	release()
}

func TestObservationSocketBrokerFailureCompletesBeforeWatchExit(t *testing.T) {
	rig := newObservedSocketRig(t)
	_, arm := rig.open(t, "ses_observed_unavailable")
	rig.broker.Answers("observed-token-"+arm.SessionID, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
	rig.control.AdvanceNamed(t, "token-lifecycle", 8*time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	completed := rig.control.Await(t, arm.Seq, "the unreachable broker result", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "broker-unavailable" || completed.Socket.Code != websocket.CloseTryAgainLater {
		t.Fatalf("unreachable broker result = %+v", completed.Socket)
	}
	rig.control.Await(t, completed.Seq, "watch exit after failure", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 1))
	for _, event := range rig.control.Events(t, completed.Seq) {
		if event.SocketID == arm.SocketID && event.Kind == listenertest.EventSocketCheckArmed {
			t.Fatalf("a terminal check rearmed: %+v", event)
		}
	}
}

func TestObservationSocketExpirySettlesBeforeTheParkedWatchMoves(t *testing.T) {
	rig := newObservedSocketRig(t)
	conn, arm := rig.open(t, "ses_observed_expiry")
	client := startRelaySocketClient(t, conn)
	rig.broker.Says("observed-token-"+arm.SessionID, ciphertoken.Introspection{})
	rig.control.AdvanceNamed(t, "token-lifecycle", 20*time.Second)
	completed := rig.control.Await(t, arm.Seq, "the expiry-triggered check", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "completed" || completed.Socket.Code != relaySocketCloseExpired ||
		completed.Socket.Reason != relaySocketReasonExpired || !completed.Socket.At.Equal(rig.at.Add(20*time.Second)) {
		t.Fatalf("expiry result = %+v", completed.Socket)
	}
	rig.control.Await(t, completed.Seq, "the expired watch to exit", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 1))
	if got := rig.control.NamedClock(t, "socket-check"); !got.Now.Equal(rig.at) || len(got.Armed) != 0 {
		t.Fatalf("expiry moved or failed to clean the watch clock: %+v", got)
	}
	if code, reason := client.closeCode(untilGiveUp(t)); code != relaySocketCloseExpired || reason != relaySocketReasonExpired {
		t.Fatalf("socket close = %d %q", code, reason)
	}
}

func TestObservationSocketCompletionIncludesTheSubscriptionVerdict(t *testing.T) {
	rig := newObservedSocketRig(t)
	natsClient, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(natsClient.Close)
	rig.sockets.client = natsClient
	conn, arm := rig.open(t, "ses_observed_subscription")
	client := startRelaySocketClient(t, conn)
	client.sub(1, bus.DeliverSubject(arm.SessionID))
	rig.sockets.mu.Lock()
	var socket *relaySocket
	for open := range rig.sockets.open[arm.SessionID] {
		socket = open
	}
	rig.sockets.mu.Unlock()
	if socket == nil {
		t.Fatal("the admitted socket is absent")
	}
	testwait.Until(t, "the socket to finish its real subscription", func() (bool, bool) {
		socket.subsMu.Lock()
		defer socket.subsMu.Unlock()
		sub := socket.subs[1]
		valid := sub != nil && sub.IsValid()
		return valid, valid
	})
	natsClient.Close()
	rig.control.AdvanceNamed(t, "token-lifecycle", time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	completed := rig.control.Await(t, arm.Seq, "the invalid subscription result", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Outcome != "completed" || completed.Socket.Code != websocket.CloseTryAgainLater || completed.Socket.Reason != relaySocketReasonNATSUnavailable {
		t.Fatalf("subscription result = %+v", completed.Socket)
	}
	rig.control.Await(t, completed.Seq, "the subscription's watch to exit", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 1))
	if code, reason := client.closeCode(untilGiveUp(t)); code != websocket.CloseTryAgainLater || reason != relaySocketReasonNATSUnavailable {
		t.Fatalf("socket close = %d %q", code, reason)
	}
}

func TestObservationBrokerOpenExpiresCachedAnswersOnTheLifecycleClock(t *testing.T) {
	selectObservationLifecycle(t)
	old := brokerTokenGiveUpBuild
	brokerTokenGiveUpBuild = "none"
	t.Cleanup(func() { brokerTokenGiveUpBuild = old })
	client := setupPublishTestClient(t)
	broker := ciphertokentest.NewStubBroker(t)
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.Server.URL,
		AccountTokenFile: accountTokenFile(t, "listener-account-token"),
		Origin:           listenerBrokerOrigin,
	})
	if err := tokens.open(testwait.Context(t), client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t)), withBrokerTokenHTTP(listenerFixtureHTTP(t))); err != nil {
		t.Fatal(err)
	}
	caller := ciphertokentest.NewCaller(t)
	const session, token = "ses_observed_cache", "access-token-observed-cache"
	broker.Says(token, sessionAnswer(session, "reader@example.com", caller.JKT()))
	request := brokerTokenRequest(t, caller, http.MethodGet, relaySocketPath(session), token, "")
	if _, _, err := tokens.verifier.Load().LiveUntil(testwait.Context(t), request); err != nil {
		t.Fatal(err)
	}
	broker.Says(token, ciphertoken.Introspection{})
	control := observationControlFor(t)
	control.AdvanceNamed(t, "socket-check", 8*time.Second)
	if _, _, err := tokens.verifier.Load().LiveUntil(testwait.Context(t), request); err != nil {
		t.Fatalf("watch time expired the verifier's cached answer: %v", err)
	}
	control.AdvanceNamed(t, "token-lifecycle", 8*time.Second)
	if _, _, err := tokens.verifier.Load().LiveUntil(testwait.Context(t), request); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("the lifecycle boundary did not fetch the broker's revoked answer: %v", err)
	}
}

func TestObservationSocketClientCloseWaitsForTheHeldVerdictBeforeExit(t *testing.T) {
	rig := newObservedSocketRig(t)
	conn, arm := rig.open(t, "ses_observed_close_held")
	rig.sockets.mu.Lock()
	var socket *relaySocket
	for open := range rig.sockets.open[arm.SessionID] {
		socket = open
	}
	rig.sockets.mu.Unlock()
	if socket == nil {
		t.Fatal("the admitted socket is absent")
	}
	reached, release := holdObservedSocketVerdict(t, rig, arm.SessionID)
	rig.control.AdvanceNamed(t, "token-lifecycle", 8*time.Second)
	rig.control.AdvanceNamed(t, "socket-check", time.Second)
	testwait.Receive(t, "the held verdict to reach the broker", reached)
	_ = conn.Close()
	testwait.Receive(t, "the socket reader to close done", socket.done)
	for _, event := range rig.control.Events(t, arm.Seq) {
		if event.SocketID == arm.SocketID && (event.Kind == listenertest.EventSocketCheckCompleted || event.Kind == listenertest.EventSocketWatchExited) {
			t.Fatalf("client close reported settlement while the verdict was held: %+v", event)
		}
	}
	release()
	completed := rig.control.Await(t, arm.Seq, "the closed socket's verdict to settle", socketInstanceEvent(listenertest.EventSocketCheckCompleted, arm.SocketID, 1))
	if completed.Socket.Code != 0 || completed.Socket.Outcome != "completed" {
		t.Fatalf("client-closed verdict result = %+v", completed.Socket)
	}
	rig.control.Await(t, completed.Seq, "the held watch to return", socketInstanceEvent(listenertest.EventSocketWatchExited, arm.SocketID, 1))
}

func TestObservationUnselectedSocketsKeepTheRealWatchAndNoInstanceState(t *testing.T) {
	oldBuild, oldToken, oldWatch := relayLifecycleBuild, observationTokenClock, observationSocketClock
	t.Cleanup(func() {
		relayLifecycleBuild, observationTokenClock, observationSocketClock = oldBuild, oldToken, oldWatch
	})
	relayLifecycleBuild, observationTokenClock, observationSocketClock = "", nil, nil
	if err := initializeObservationClocks(func(string) (string, bool) { return "", false }); err != nil {
		t.Fatal(err)
	}
	broker := ciphertokentest.NewStubBroker(t)
	verifierNow := time.Now()
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
		options.HTTP = listenerFixtureHTTP(t)
		options.Now = func() time.Time { return verifierNow }
	})
	sockets := newRelaySockets(nil, tokens, logging.NewWithWriter("unselected-socket", io.Discard))
	sockets.upgrader.HandshakeTimeout = untilGiveUp(t)
	sockets.relaySocketCheckEvery = time.Hour
	mux := http.NewServeMux()
	mux.Handle(relaySocketPattern, relaySocketRoute(sockets))
	server := httptest.NewServer(apiAuth(listenerAPIAuth{brokers: tokens, logger: sockets.logger}, mux))
	defer server.Close()
	caller := ciphertokentest.NewCaller(t)
	const session, token = "ses_observed_unselected", "access-token-unselected"
	broker.Says(token, sessionAnswer(session, "reader@example.com", caller.JKT()))
	signed := caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), token)
	header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	control := observationControlFor(t)
	after := control.Seq(t)
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: untilGiveUp(t)}
	conn, _, err := dialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(server.URL, "http")+relaySocketPath(session), header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sockets.mu.Lock()
	var socket *relaySocket
	for held := range sockets.open[session] {
		socket = held
	}
	sockets.mu.Unlock()
	if socket == nil || socket.observation != nil || sockets.clock != nil || relayTokenNow() != nil {
		t.Fatal("an unselected observation binary added controlled socket state")
	}
	conn.Close()
	testwait.Receive(t, "the unselected socket reader to stop", socket.done)
	for _, event := range control.Events(t, after) {
		if event.SessionID == session && event.SocketID != 0 {
			t.Fatalf("an unselected socket recorded an instance event: %+v", event)
		}
	}
}
