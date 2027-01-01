//go:build natslive

package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestASessionOnTheMoveIsNotServed(t *testing.T) {
	t.Parallel()
	const moves, stays, unknown, machine = "ses_live_moves", "ses_live_stays", "ses_live_unknown", "moves-a"
	uri := testnats.URL(t)
	records := openMoveRecords(t, uri)
	binary := listenertest.Binary(t, listenertest.Build{})
	serves, other := startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=pod-first"), startListenerProcess(t, binary, uri, "moves-b")
	publisher := connectPublisher(t, uri)
	standIns := map[string]*listenertest.StandIn{}
	for _, listener := range []*listenerProcess{serves, other} {
		listener.waitHealthy(t)
	}
	for _, session := range []string{moves, stays, unknown} {
		standIns[session] = listenertest.StartStandIn(t, testnats.Connect(t, uri), session, listenertest.Done)
		registerAsTheClientDoes(t, serves.port, consumerRegistration(session, "epoch-1"))
		requireFrameOf(t, standIns[session], publisher, session, "before the move of "+moves)
	}
	refused := func(listener *listenerProcess, when string) {
		t.Helper()
		status, body := postRegistration(t, "http://127.0.0.1:"+strconv.Itoa(listener.port), http.MethodPost, consumerRegistration(moves, "epoch-1"), func(request *http.Request) {
			request.Header.Set("Authorization", "Bearer "+listenerTestToken)
		})
		if status != http.StatusServiceUnavailable || !strings.Contains(body, `"path_elsewhere"`) {
			t.Fatalf("%s: a registration at the listener on port %d answered %d %s, want 503 path_elsewhere", when, listener.port, status, body)
		}
	}

	records.put(t, moves, moveOpen)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "the delivery that runs to stop within a minute of the move's start", func() bool {
		return len(linesIn(serves.Output.String(), stopped, map[string]any{"session_id": moves, "reason": relayCancelPathElsewhere.String()})) > 0
	})
	heard := standIns[moves].Frames()
	publish(t, publisher, newEnvelope("agent", "notifications.agent."+moves, "while it moves"))
	requireFrameOf(t, standIns[stays], publisher, stays, "while "+moves+" moves")
	refused(serves, "while the move is open")
	refused(other, "while the move is open")

	records.put(t, moves, moveEnded(native.SideNative, false))
	records.sayUnknown(t, unknown)
	next := startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=pod-next")
	next.waitStandby(t, "pod-first")
	registerAsTheClientDoes(t, next.port, consumerRegistration(unknown, "epoch-1"))
	refused(next, "after the move, at a replica that serves no session yet")
	serves.Terminate(t)
	serves.WaitExit(t, "SIGTERM")
	next.waitHealthy(t)
	for _, session := range []string{stays, unknown} {
		requireFrameOf(t, standIns[session], publisher, session, "by the listener that started anew")
	}
	refused(next, "after the move")
	if frames := standIns[moves].Frames(); frames != heard {
		t.Fatalf("%d frames reached the session since its move began, want none", frames-heard)
	}

	records.put(t, moves, moveEnded(native.SideLegacy, true))
	registerAsTheClientDoes(t, next.port, consumerRegistration(moves, "epoch-2"))
	for !strings.Contains(string(standIns[moves].Next(t).Msg.Data), "while it moves") {
	}
}

func TestAnEdgeClosesTheOpenSocketOfASessionOnTheMove(t *testing.T) {
	t.Parallel()
	const moves, stays = "ses_edge_moves", "ses_edge_stays"
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	records := openMoveRecords(t, uri)
	started := listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, listenertest.Build{}), NATSURL: uri, MachineID: "edge-moves", PublicURL: true,
		Env: []string{config.EdgeProjectsEnvVar + "=" + relayLiveProject, EnvBrokerURL + "=" + broker.Server.URL, EnvBrokerAccountTokenFile + "=" + account},
	})
	edge := &listenerProcess{Process: started.Process, port: started.Port}
	edge.waitHealthy(t)
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	dial := func(session string) (*websocket.Conn, *http.Response, error) {
		token := "access-token-of-" + session
		broker.Says(token, relaySocketAnswer(session, caller.JKT(), time.Hour, relayLiveProject))
		signed := caller.Signed(t, http.MethodGet, "http://"+origin+relaySocketPath(session), token)
		header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
		return dialer.DialContext(testwait.Context(t), "ws://"+origin+relaySocketPath(session), header)
	}
	open := map[string]*relaySocketClient{}
	for _, session := range []string{moves, stays} {
		conn, response, err := dial(session)
		if err != nil {
			t.Fatalf("open the socket of %s: %v (%s)\n%s", session, err, describeUpgrade(response), edge.Output.String())
		}
		open[session] = startRelaySocketClient(t, conn)
		open[session].subscribeOwn(session)
	}

	records.put(t, moves, moveOpen)
	if code, reason := open[moves].closeCode(listenerWaitBound(t)); code != websocket.CloseTryAgainLater || reason != "path_elsewhere" {
		t.Fatalf("the open socket closed %d %q, want %d path_elsewhere", code, reason, websocket.CloseTryAgainLater)
	}
	if _, response, err := dial(moves); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a new socket of a session that moves = %v (%s), want 503", err, describeUpgrade(response))
	}
	open[stays].stillOpen(time.Second, "a session that stays")
}

func listenerWithout(t *testing.T, machine string, subjects ...string) (adminURL, listenerURL string) {
	t.Helper()
	grant := natsgrant.Listener(machine, storeWords)
	held := len(grant.Publish) + len(grant.Subscribe)
	taken := func(subject string) bool { return slices.Contains(subjects, subject) }
	grant.Publish, grant.Subscribe = slices.DeleteFunc(grant.Publish, taken), slices.DeleteFunc(grant.Subscribe, taken)
	if left := len(grant.Publish) + len(grant.Subscribe); held-left != len(subjects) {
		t.Fatalf("precondition: %d of the subjects %v were in the listener's grant, want each of them", held-left, subjects)
	}
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: admin, password: admin },\n    { user: listener, password: listener, permissions: %s }\n  ]\n}\n", grantPermissions(grant))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	adminURL, listenerURL = asUser(t, uri, "admin"), asUser(t, uri, "listener")
	listenertest.Provision(t, adminURL, nil)
	return adminURL, listenerURL
}

func TestAListenerWithoutTheRightToTheRecordsOfMovesServesAsToday(t *testing.T) {
	t.Parallel()
	const session, machine = "ses_live_no_right", "moves-a"
	admin, uri := listenerWithout(t, machine, append(natsgrant.TransferReads(), bus.TransferReplyPrefix+">")...)
	records := openMoveRecords(t, admin)
	binary := listenertest.Binary(t, listenertest.Build{})
	publisher, standIn := connectPublisher(t, admin), listenertest.StartStandIn(t, testnats.Connect(t, admin), session, listenertest.Done)
	listener := startListenerProcessAsIs(t, binary, uri, machine)
	listener.waitHealthy(t)
	for _, when := range []string{"after the first registration", "after a heartbeat"} {
		registerAsTheClientDoes(t, listener.port, consumerRegistration(session, "epoch-1"))
		requireFrameOf(t, standIn, publisher, session, when)
	}
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")

	listener = startListenerProcessAsIs(t, binary, uri, machine)
	listener.waitHealthy(t)
	requireFrameOf(t, standIn, publisher, session, "by the listener that started anew")
	registerAsTheClientDoes(t, listener.port, consumerRegistration(session, "epoch-1"))
	requireFrameOf(t, standIn, publisher, session, "after a heartbeat at the listener that started anew")

	consumer, _ := bus.SessionConsumerName(session)
	if err := records.js.DeleteConsumer(testwait.Context(t), bus.Stream, consumer); err != nil {
		t.Fatal(err)
	}
	registerAsTheClientDoes(t, listener.port, consumerRegistration(session, "epoch-2"))
	requireFrameOf(t, standIn, publisher, session, "after a registration that found no consumer")

	waitFor(t, "a scan of the records to fail", func() bool {
		return len(linesIn(listener.Output.String(), "the records of sessions' moves cannot be read", nil)) > 0
	})
	status, series := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("/metrics answered %d", status)
	}
	for name, counts := range map[string]func(float64) bool{
		"envoy_session_moves_last_complete_scan_timestamp_seconds": func(at float64) bool { return at == 0 },
		"envoy_session_moves_bucket_missing":                       func(missing float64) bool { return missing == 0 },
		"envoy_session_moves_listener_start_timestamp_seconds":     func(at float64) bool { return at > 0 },
	} {
		if value, found := bodySeriesValue(series, name); !found || !counts(value) {
			t.Errorf("%s = %v, served %t; the alert on a scan that stopped does not count this listener", name, value, found)
		}
	}
}

func TestAListenerThatMayListNoRecordButNotReadOneShowsNoCompleteScan(t *testing.T) {
	t.Parallel()
	const machine = "moves-a"
	admin, uri := listenerWithout(t, machine, "$JS.API.STREAM.MSG.GET.KV_"+native.TransfersBucket)
	openMoveRecords(t, admin)
	listener := startListenerProcessAsIs(t, listenertest.Binary(t, listenertest.Build{}), uri, machine)
	listener.waitHealthy(t)
	waitFor(t, "a scan of the records to fail", func() bool {
		return len(linesIn(listener.Output.String(), "the records of sessions' moves cannot be read", nil)) > 0
	})
	_, series := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	if at, found := bodySeriesValue(series, "envoy_session_moves_last_complete_scan_timestamp_seconds"); !found || at != 0 {
		t.Errorf("the last complete scan is %v, served %t, and the listener could read no record", at, found)
	}
}

func TestAnAnswerThatTheListenerMayNotHearIsNotTheAnswerNoRecord(t *testing.T) {
	t.Parallel()
	const session, machine = "ses_live_unheard", "moves-a"
	admin, uri := listenerWithout(t, machine, bus.TransferReplyPrefix+">")
	openMoveRecords(t, admin)
	listener := startListenerProcessAsIs(t, listenertest.Binary(t, listenertest.Build{}), uri, machine)
	listener.waitHealthy(t)
	status, body := postRegistration(t, "http://127.0.0.1:"+strconv.Itoa(listener.port), http.MethodPost, consumerRegistration(session, "epoch-1"), func(request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	})
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"path_unknown"`) {
		t.Fatalf("the first registration answered %d %s, want 503 path_unknown", status, body)
	}
}

func TestAListenerThatStartedWithoutTheRecordsServesNewSessionsOnceTheyAreBack(t *testing.T) {
	t.Parallel()
	const session, machine = "ses_live_comes_back", "moves-a"
	uri := testnats.URL(t)
	openMoveRecords(t, uri)
	listenertest.Provision(t, uri, nil)
	way := uri
	var relays []*testnats.UnansweredRelay
	for _, subject := range natsgrant.TransferReads() {
		relay := testnats.StartUnansweredRelayOn(t, way, subject)
		relay.Arm(1 << 30)
		relays, way = append(relays, relay), relay.URL()
	}
	listener := startListenerProcessAsIs(t, listenertest.Binary(t, listenertest.Build{}), way, machine)
	listener.waitHealthy(t)
	register := func() (int, string) {
		return postRegistration(t, "http://127.0.0.1:"+strconv.Itoa(listener.port), http.MethodPost, consumerRegistration(session, "epoch-1"), func(request *http.Request) {
			request.Header.Set("Authorization", "Bearer "+listenerTestToken)
		})
	}
	if status, body := register(); status != http.StatusServiceUnavailable || !strings.Contains(body, `"path_unknown"`) {
		t.Fatalf("while the records are away the registration answered %d %s, want 503 path_unknown", status, body)
	}
	for _, relay := range relays {
		relay.Arm(0)
	}
	testwait.WithinPolling(t, sessionpath.LookEvery+10*time.Second, 100*time.Millisecond, "the listener to serve the session within a scan of the records' return", func() bool {
		status, _ := register()
		return status == http.StatusOK
	})
	publisher := connectPublisher(t, uri)
	requireFrameOf(t, listenertest.StartStandIn(t, testnats.Connect(t, uri), session, listenertest.Done), publisher, session, "after the records are back")
}
