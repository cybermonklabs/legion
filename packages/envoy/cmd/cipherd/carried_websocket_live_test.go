// cmd/cipherd/carried_websocket_live_test.go
// A row against the REAL compiled broker: a real RFC 6455 WebSocket that the broker's airlock
// decrypted, swapped and joined to a stand-in service ends within fifteen seconds of the grant's
// revocation through the broker's own route, and the process's own metrics port counts the call
// and its grant while the socket runs, and neither once it has ended.
package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// carriedWatchInterval is the airlock proxy's watch interval (proxy's watchInterval): the longest a
// call the proxy carries may run once its grant has ended, which the spec bounds at fifteen
// seconds.
const carriedWatchInterval = 15 * time.Second

// carriedPhase is how long the row's WebSocket runs before the revocation is sent. The proxy's
// watch of the socket's grant reads it first one watch interval after the socket's call joined
// the watch, so that read comes at least this long before fifteen seconds have passed since the
// revocation was sent: the bound the row holds the end to then measures the watch, and not which
// of the watch's read and the revocation's commit came first.
const carriedPhase = time.Second

// carriedSocketPath is the path the stand-in service answers the WebSocket at.
const carriedSocketPath = "/v1/socket"

// joinedConnectionLine is the line the proxy logs as its watch closes a joined connection whose
// grant no longer carries it (proxy's joinMessage).
const joinedConnectionLine = "airlock proxy: a joined connection its grant no longer carries"

// liveSocket is the stand-in service's WebSocket: gorilla/websocket's Upgrader at
// carriedSocketPath, a real RFC 6455 server, which refuses a frame from the command that is not
// masked, reads each message the command sends and answers it with one of its own. It keeps the
// upgrade's headers as the service received them and each message it read; ended receives the
// error its last read ended with.
type liveSocket struct {
	mu       sync.Mutex
	header   http.Header
	messages []string
	ended    chan error
}

// Answer is proxyrulestest.Answer.
func (s *liveSocket) Answer(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
	if seen.Path != carriedSocketPath {
		return false
	}
	s.mu.Lock()
	s.header = seen.Header.Clone()
	s.mu.Unlock()
	conn, err := (&websocket.Upgrader{}).Upgrade(w, request, nil)
	if err != nil {
		s.ended <- err
		return true
	}
	defer conn.Close()
	for {
		kind, message, err := conn.ReadMessage()
		if err != nil {
			s.ended <- err
			return true
		}
		s.mu.Lock()
		s.messages = append(s.messages, string(message))
		s.mu.Unlock()
		if err := conn.WriteMessage(kind, append([]byte("the service read "), message...)); err != nil {
			s.ended <- err
			return true
		}
	}
}

// read is the upgrade's headers and every message the service has read, as copies of their own.
func (s *liveSocket) read() (http.Header, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.header.Clone(), slices.Clone(s.messages)
}

// liveExchange sends message on conn and reads the service's answer to it.
func liveExchange(t *testing.T, conn *websocket.Conn, message string) {
	t.Helper()
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set the read deadline: %v", err)
		}
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		t.Fatalf("send %q on the WebSocket: %v", message, err)
	}
	_, got, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read the service's answer to %q: %v", message, err)
	}
	if want := "the service read " + message; string(got) != want {
		t.Fatalf("the service answered %q; want %q", got, want)
	}
}

// TestTheBinaryEndsARevokedGrantsWebSocketWithinFifteenSeconds: the compiled broker's airlock
// carries a WebSocket of a grant to a stand-in service: gorilla/websocket's Dialer, with the proxy
// as its HTTPS proxy and the grant's proxy password, opens the socket through the proxy's own TLS,
// the service reads the real value in the upgrade's Authorization, and messages cross both ways,
// the command's frames masked, which the service's reader refuses otherwise. The metrics port then
// counts one carried call and one carried grant. The pod revokes the grant through the broker's
// own route, and the socket ends at the command, with no close frame, within fifteen seconds of
// the moment the row sent the revocation, which is before its commit; the service's side ends
// too, the broker logs the close of the joined connection in the grant's 407 words, and both
// gauges fall to 0.
//
// It runs serially: it holds the end to fifteen seconds of wall-clock time measured from the
// revocation's send, a bound the parallel tests' load could push past on a correct broker
// (docs/testing, "A test in the broker's requests, api or cmd/cipherd package runs beside the
// others").
func TestTheBinaryEndsARevokedGrantsWebSocketWithinFifteenSeconds(t *testing.T) {
	const boundHost = "socket.airlock.test"
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{boundHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(upstream.Close)
	service := &liveSocket{ended: make(chan error, 1)}
	upstream.AnswerWith(service.Answer)
	r := startAirlockRereadWith(t, airlockRereadExtras{upstream: upstream}, []string{boundHost})
	metricsAddr := r.broker.MetricsAddr(t)
	carried := func() [2]float64 {
		t.Helper()
		return [2]float64{
			scrapeMetric(t, metricsAddr, "broker_airlock_carried_calls")[""],
			scrapeMetric(t, metricsAddr, "broker_airlock_carried_grants")[""],
		}
	}
	token := r.grant("AIRLOCK_TOKEN")

	// The command's own WebSocket client, through the proxy as the grant's HTTP client reaches it:
	// the same proxy URL with the grant's password, and the same trust in the airlock's authority.
	transport, ok := token.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the grant's client goes through a %T; want an *http.Transport", token.client.Transport)
	}
	dialer := websocket.Dialer{Proxy: transport.Proxy, TLSClientConfig: transport.TLSClientConfig}
	conn, upgraded, err := dialer.DialContext(testwait.Context(t), "wss://"+boundHost+carriedSocketPath, http.Header{"Authorization": {"Bearer " + token.placeholder}})
	if err != nil {
		status := 0
		if upgraded != nil {
			status = upgraded.StatusCode
		}
		t.Fatalf("the WebSocket through the airlock's proxy: %v (answered %d)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	opened := time.Now()
	if upgraded.StatusCode != http.StatusSwitchingProtocols || upgraded.Header.Get("Cipher-Proxy-Forwarded") != "true" {
		t.Fatalf("the upgrade was answered %d, Cipher-Proxy-Forwarded %q; want the service's 101", upgraded.StatusCode, upgraded.Header.Get("Cipher-Proxy-Forwarded"))
	}
	liveExchange(t, conn, "a message while the grant lives")
	if header, _ := service.read(); header.Get("Authorization") != "Bearer "+cacheTokenValue {
		t.Fatal("the service's upgrade did not carry the grant's real value in Authorization; want it swapped in")
	}
	if got := carried(); got != [2]float64{1, 1} {
		t.Fatalf("broker_airlock_carried_calls and broker_airlock_carried_grants = %v with the WebSocket open; want 1 and 1", got)
	}
	// The socket runs for carriedPhase before the revocation, and still carries a message then.
	time.Sleep(carriedPhase - time.Since(opened))
	liveExchange(t, conn, "a message just before the revocation")

	revokeSent := time.Now()
	if status, revoked := r.api.signed(r.pod, "/v1/grants/"+token.grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("the pod's revoke of grant %s = %d %s; want 200", token.grantID, status, revoked)
	}
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set the read deadline: %v", err)
		}
	}
	_, _, err = conn.ReadMessage()
	took := time.Since(revokeSent)
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the WebSocket was not ended in the %s after the revocation was sent: %v", took.Round(time.Millisecond), err)
	}
	if err == nil || websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		t.Fatalf("the command's read ended with %v; want the socket ended by the airlock, with no close frame", err)
	}
	if took > carriedWatchInterval {
		t.Fatalf("the WebSocket ended %s after the revocation was sent; want %s at most", took.Round(time.Millisecond), carriedWatchInterval)
	}
	t.Logf("the WebSocket ended %s after the revocation was sent", took.Round(time.Millisecond))

	if ended := testwait.Receive(t, "the service's read to end once the airlock ended the socket", service.ended); websocket.IsCloseError(ended, websocket.CloseNormalClosure) {
		t.Fatalf("the service's read ended with %v; want the socket ended under it, not a close from the command", ended)
	}
	if _, messages := service.read(); !slices.Equal(messages, []string{"a message while the grant lives", "a message just before the revocation"}) {
		t.Fatalf("the service read %q; want the two messages from before the revocation", messages)
	}
	r.broker.AwaitRecord(t, joinedConnectionLine, map[string]any{
		"grant": token.grantID, "status": http.StatusProxyAuthRequired, "reason": requests.ErrGrantNotLive.Error(),
	})
	testwait.Until(t, "broker_airlock_carried_calls and broker_airlock_carried_grants to read 0 once the WebSocket ended", func() (string, bool) {
		got := carried()
		return fmt.Sprint(got), got == [2]float64{0, 0}
	})
}
