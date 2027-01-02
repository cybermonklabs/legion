package relay

import (
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestRelayBuffersAFullListenerDeliveryWindow(t *testing.T) {
	t.Parallel()
	var connections atomic.Int32
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		connections.Add(1)
		req := expectRequest(t, conn, "sub", testDeliver)
		for i := range 16 {
			sendJSON(t, conn, map[string]any{
				"op": "msg", "sid": req.SID, "subject": testDeliver, "headers": map[string][]string{},
				"data": []byte(strconv.Itoa(i)),
			})
		}
		serveControls(conn)
	})
	r := newRelay(t, server)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	flushRelay(t, r)
	for i := range 16 {
		if want, got := strconv.Itoa(i), string(receive(t, r.Frames()).Data); want != got {
			t.Fatalf("message %d carried %q, want %q", i, got, want)
		}
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("one listener delivery window opened %d connections, want one", got)
	}
}

func TestRefusesPlainHTTPToARemoteListener(t *testing.T) {
	t.Parallel()
	if _, err := New(relaySettings(t, "http://listener.example"), testSession, brokerFor(t)); err == nil {
		t.Fatal("a session credential could cross the network over plain HTTP")
	}
}

func TestServerPingGetsMatchingPong(t *testing.T) {
	t.Parallel()
	pong := make(chan string, 1)
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		conn.SetPongHandler(func(data string) error {
			pong <- data
			return nil
		})
		if err := conn.WriteControl(websocket.PingMessage, []byte("listener-ping"), time.Now().Add(time.Second)); err != nil {
			t.Errorf("listener could not send ping: %v", err)
			return
		}
		serveControls(conn)
	})
	r := newRelay(t, server)
	runRelay(t, r)
	if got := receive(t, pong); got != "listener-ping" {
		t.Fatalf("listener got pong %q, want listener-ping", got)
	}
}

func TestUnsubscribeRemovesDeliveryOnReconnect(t *testing.T) {
	t.Parallel()
	var opened atomic.Int32
	secondPing := make(chan struct{}, 1)
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		if opened.Add(1) == 1 {
			sub := expectRequest(t, conn, "sub", testDeliver)
			var unsub wireRequest
			if err := conn.ReadJSON(&unsub); err != nil || unsub.Op != "unsub" || sub.SID == nil || unsub.SID == nil || *sub.SID != *unsub.SID {
				t.Errorf("unsubscribe does not remove the subscription ID: %v, %v", unsub, err)
			}
			return
		}
		pong := conn.PingHandler()
		conn.SetPingHandler(func(data string) error {
			select {
			case secondPing <- struct{}{}:
			default:
			}
			return pong(data)
		})
		if _, data, err := conn.ReadMessage(); err == nil {
			t.Errorf("relay restored the unsubscribed delivery: %s", data)
		}
	})
	r := newRelay(t, server)
	if err := r.Subscribe(testDeliver); err != nil {
		t.Fatal(err)
	}
	runRelay(t, r)
	flushRelay(t, r)
	if err := r.Unsubscribe(testDeliver); err != nil {
		var closed *CloseError
		if !errors.As(err, &closed) || closed.Code != websocket.CloseAbnormalClosure {
			t.Fatal(err)
		}
	}
	flushRelay(t, r)
	if opened.Load() != 2 {
		t.Fatal("relay did not reconnect after unsubscribe")
	}
	receive(t, secondPing)
}

func TestReconnectDelayCapsAndResets(t *testing.T) {
	t.Parallel()
	var retry reconnect
	for _, tc := range []struct {
		err  error
		want time.Duration
	}{
		{&CloseError{Code: 1006}, 0},
		{&CloseError{Code: 1006}, time.Second},
		{&CloseError{Code: 4403}, time.Second},
		{&UpgradeError{Status: 401}, 2 * time.Second},
		{&CloseError{Code: 4401}, 0},
		{&CloseError{Code: 1012}, 0},
		{&CloseError{Code: 1013, Reason: "broker_unavailable"}, 5 * time.Second},
		{&UpgradeError{Status: 503}, 10 * time.Second},
		{&UpgradeError{Status: 503}, 20 * time.Second},
		{&UpgradeError{Status: 503}, 40 * time.Second},
		{&UpgradeError{Status: 503}, time.Minute},
		{&UpgradeError{Status: 503}, time.Minute},
	} {
		if got := retry.delay(tc.err); got != tc.want {
			t.Fatalf("delay after %v = %v, want %v", tc.err, got, tc.want)
		}
	}
	retry.opened()
	retry.reset()
	if got := retry.delay(&CloseError{Code: 1013, Reason: "broker_unavailable"}); got != 5*time.Second {
		t.Fatalf("delay after a stable connection = %v, want 5s", got)
	}
}

func TestPublishesFirstHandlingProof(t *testing.T) {
	t.Parallel()
	const subject = "notifications.envoy.relayreply.edge.nonce.ses_relay.first.ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const proof = "first:v1:09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	received := make(chan string, 1)
	server := relayServer(t, false, func(conn *websocket.Conn, _ *http.Request) {
		received <- string(expectRequest(t, conn, "pub", subject).Data)
		serveControls(conn)
	})
	r := newRelay(t, server)
	runRelay(t, r)
	flushRelay(t, r)
	if err := r.Publish(subject, []byte(proof)); err != nil {
		t.Fatal(err)
	}
	if body := receive(t, received); body != proof {
		t.Fatalf("first-handling proof altered in transit: %q", body)
	}
}
