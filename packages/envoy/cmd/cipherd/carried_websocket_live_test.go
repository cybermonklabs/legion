// cmd/cipherd/carried_websocket_live_test.go
// A row against the REAL compiled broker: a real RFC 6455 WebSocket that the broker's airlock
// decrypted, swapped and joined to a stand-in service ends within ten seconds of the grant's
// revocation through the broker's own route, sent just after the grant's first watch read, and
// the process's own metrics port counts the call and its grant while the socket runs, and neither
// once it has ended.
package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

// carriedWatchInterval is the required watch interval. carriedFirstRead observes the compiled
// broker's first read on its own database; a broker with a different interval cannot pass merely
// because this test phases on four seconds.
const carriedWatchInterval = 4 * time.Second

// carriedCloseBound is how long an open call may run after its grant's revocation: the next
// watch read, at most carriedWatchInterval after the commit, three seconds for that read and its hold
// check, one for the close, and two of reserve.
const carriedCloseBound = 10 * time.Second

// carriedPhase is how long after the grant's first watch read the row sends the revocation. The
// socket's upgrade made the grant's watch entry, so the entry's grid starts between the upgrade
// request and the 101, and its first read is due one watch interval after that, one interval
// after the 101 at the latest. Sent carriedPhase after that read was seen, the revocation commits
// just after the read: the next read is then nearly a whole interval away.
const carriedPhase = 300 * time.Millisecond

// carriedLateness is how late a loaded machine may make the first read and the revocation's send,
// both together. It ends where the first read of a broker that waits one second longer may begin.
const carriedLateness = time.Second - carriedUpgradeWindow

// carriedUpgradeWindow bounds uncertainty in the watch's grid; carriedUpgradeTries bounds how
// many may be slower before the test gives up, and carriedReadTries how many within it may miss the
// grant's first watch read, which a machine that stands still for a moment delays.
const (
	carriedUpgradeWindow = 100 * time.Millisecond
	carriedUpgradeTries  = 10
	carriedReadTries     = 3
)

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

// carriedFirstRead briefly holds the first watch read on a lock and observes its backend from a
// different connection. It releases the read as soon as it is seen, and answers when that was, and
// whether it was in the read's required window: without that read the phase is not established.
func carriedFirstRead(t *testing.T, r *airlockRereadRig, sent, answered time.Time) (seen time.Time, inWindow bool) {
	t.Helper()
	earliest, window := sent.Add(carriedWatchInterval), answered.Add(carriedWatchInterval+carriedLateness)
	holder := connectToBroker(t, r.databaseURL)
	tx, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var pid int32
	if err := tx.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(earliest.Add(-time.Second)); wait > 0 {
		testwait.Span(t, wait, "positions the lock on the watch's grid, a second before the first read is due: the "+
			"broker's watch reads the grant on its own clock, carriedWatchInterval after the upgrade, and shows nothing "+
			"before the read itself, and a lock taken earlier would hold every reader of the table for most of an interval")
	}
	if _, err := tx.Exec(t.Context(), "lock table airlock_placeholders in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	waited := testwait.Until(t, "the first watch read to wait on the lock, or its required window to pass", func() (bool, bool) {
		if !time.Now().Before(window) {
			return false, true
		}
		var blocked bool
		if err := r.db.QueryRow(t.Context(), `select exists (
			select 1 from pg_stat_activity where datname=current_database()
			and $1=any(pg_blocking_pids(pid)) and query like $2)`,
			pid, "select p.grant_id, g.enrollment_id,%").Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	seen = time.Now()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return seen, waited && !seen.Before(earliest) && !seen.After(window)
}

// TestTheBinaryEndsARevokedGrantsWebSocketWithinTenSeconds: the compiled broker's airlock
// carries a WebSocket of a grant to a stand-in service: gorilla/websocket's Dialer, with the proxy
// as its HTTPS proxy and the grant's proxy password, opens the socket through the proxy's own TLS,
// the service reads the real value in the upgrade's Authorization, and messages cross both ways,
// the command's frames masked, which the service's reader refuses otherwise. The grant has no
// other open call, so the socket's upgrade makes the grant's watch entry: the metrics port counts
// no carried call and no carried grant before it and one of each after it. The row reads the
// upgrade's window on its monotonic clock, from just before the upgrade request is written to the
// 101's first byte, and opens the socket again while that window is longer than
// carriedUpgradeWindow or the grant's first watch read does not come in its own window. The pod
// revokes the grant through the broker's own route carriedPhase after the grant's first watch
// read, and the socket ends at the command, with no close frame, within ten seconds of the moment
// the row sent the revocation, which is before its commit;
// the service's side ends too, the broker logs the close of the joined connection in the grant's
// 407 words, and both gauges fall to 0.
func TestTheBinaryEndsARevokedGrantsWebSocketWithinTenSeconds(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (the socket's end within ten seconds of wall-clock time from the revocation's send).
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
		scrape := metricsScrape(t, metricsAddr)
		return [2]float64{
			metricSamples(t, metricsAddr, scrape, "broker_airlock_carried_calls")[""],
			metricSamples(t, metricsAddr, scrape, "broker_airlock_carried_grants")[""],
		}
	}
	token := r.grant("AIRLOCK_TOKEN")

	transport, ok := token.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the grant's client goes through a %T; want an *http.Transport", token.client.Transport)
	}
	dialer := websocket.Dialer{Proxy: transport.Proxy, TLSClientConfig: transport.TLSClientConfig}
	open := func() (*websocket.Conn, *http.Response, time.Time, time.Time) {
		t.Helper()
		var sent, answered time.Time
		trace := &httptrace.ClientTrace{
			TLSHandshakeDone:     func(tls.ConnectionState, error) { sent = time.Now() },
			GotFirstResponseByte: func() { answered = time.Now() },
		}
		conn, upgraded, err := dialer.DialContext(httptrace.WithClientTrace(testwait.Context(t), trace),
			"wss://"+boundHost+carriedSocketPath, http.Header{"Authorization": {"Bearer " + token.placeholder}})
		if err != nil {
			status := 0
			if upgraded != nil {
				status = upgraded.StatusCode
			}
			t.Fatalf("the WebSocket through the airlock's proxy: %v (answered %d)", err, status)
		}
		if sent.IsZero() || answered.IsZero() {
			_ = conn.Close()
			t.Fatal("the dial's trace read no upgrade request or no 101; want both moments")
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn, upgraded, sent, answered
	}
	var conn *websocket.Conn
	var upgraded *http.Response
	var sent, answered, firstRead time.Time
	slowUpgrades, missedReads := 0, 0
	for {
		if got := carried(); got != [2]float64{0, 0} {
			t.Fatalf("broker_airlock_carried_calls and broker_airlock_carried_grants = %v before the upgrade; want 0 and 0, so that the upgrade makes the grant's watch entry", got)
		}
		conn, upgraded, sent, answered = open()
		if got := carried(); got != [2]float64{1, 1} {
			_ = conn.Close()
			t.Fatalf("broker_airlock_carried_calls and broker_airlock_carried_grants = %v with the WebSocket open; want 1 and 1", got)
		}
		if answered.Sub(sent) <= carriedUpgradeWindow {
			liveExchange(t, conn, "a message while the grant lives")
			var inWindow bool
			if firstRead, inWindow = carriedFirstRead(t, r, sent, answered); inWindow {
				break
			}
			if missedReads++; missedReads == carriedReadTries {
				t.Fatalf("after each of %d upgrades no watch read was observed by %s after the first read's latest required moment; revocation phase is not established",
					missedReads, carriedLateness)
			}
		} else if slowUpgrades++; slowUpgrades == carriedUpgradeTries {
			t.Fatalf("%d upgrades took longer than %s from their request to their 101, the last %s; want one within it, to phase the revocation on",
				slowUpgrades, carriedUpgradeWindow, answered.Sub(sent).Round(time.Millisecond))
		}
		_ = conn.Close()
		testwait.Receive(t, "the service's read to end at the closed socket", service.ended)
		testwait.Until(t, "broker_airlock_carried_calls and broker_airlock_carried_grants to read 0 once the closed socket's call left", func() (string, bool) {
			got := carried()
			return fmt.Sprint(got), got == [2]float64{0, 0}
		})
	}
	if upgraded.StatusCode != http.StatusSwitchingProtocols || upgraded.Header.Get("Cipher-Proxy-Forwarded") != "true" {
		t.Fatalf("the upgrade was answered %d, Cipher-Proxy-Forwarded %q; want the service's 101", upgraded.StatusCode, upgraded.Header.Get("Cipher-Proxy-Forwarded"))
	}
	if header, _ := service.read(); header.Get("Authorization") != "Bearer "+cacheTokenValue {
		t.Fatal("the service's upgrade did not carry the grant's real value in Authorization; want it swapped in")
	}
	due := answered.Add(carriedWatchInterval)
	revokeAt := firstRead.Add(carriedPhase)
	liveExchange(t, conn, "a message as the grant's first watch read is due")
	type ended struct {
		at  time.Time
		err error
	}
	ends := make(chan ended, 1)
	if err := conn.SetReadDeadline(firstRead.Add(carriedCloseBound + carriedWatchInterval)); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _, err := conn.ReadMessage()
		ends <- ended{at: time.Now(), err: err}
	}()
	if wait := time.Until(revokeAt); wait > 0 {
		testwait.Span(t, wait, "positions the revocation's send on the watch's grid, carriedPhase after the first read was "+
			"seen: the broker shows nothing between that read, which carriedFirstRead saw, and the next one, which is what "+
			"the row measures, so only the wall clock marks this moment")
	}
	revokeSent := time.Now()
	if revokeSent.Before(revokeAt) || revokeSent.Sub(due) > carriedPhase+carriedLateness {
		t.Fatalf("the revocation's send is %s after the first watch read was seen and %s after that read was due; want at least %s and at most %s",
			revokeSent.Sub(firstRead).Round(time.Millisecond), revokeSent.Sub(due).Round(time.Millisecond), carriedPhase, carriedPhase+carriedLateness)
	}
	if status, revoked := r.api.signed(r.pod, "/v1/grants/"+token.grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("the pod's revoke of grant %s = %d %s; want 200", token.grantID, status, revoked)
	}
	answeredRevoke := time.Now()
	end := testwait.Receive(t, "the watched WebSocket to end", ends)
	took := end.at.Sub(revokeSent)
	err = end.err
	if !end.at.After(revokeSent) {
		t.Fatalf("the WebSocket ended %s before the revocation's send; want it live at the send", revokeSent.Sub(end.at))
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the WebSocket was not ended in the %s after the revocation was sent: %v", took.Round(time.Millisecond), err)
	}
	var closeFrame *websocket.CloseError
	var transportEnd *net.OpError
	proxyCut := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		(errors.As(err, &closeFrame) && closeFrame.Code == websocket.CloseAbnormalClosure) ||
		errors.As(err, &transportEnd)
	if !proxyCut {
		t.Fatalf("the command's read ended with %v; want the proxy's cut: EOF, an unexpected EOF, the reader's own 1006 or a transport error, with no close frame of any code", err)
	}
	if took > carriedCloseBound {
		t.Fatalf("the WebSocket ended %s after the revocation was sent; want %s at most", took.Round(time.Millisecond), carriedCloseBound)
	}
	t.Logf("the upgrade took %s from its request to its 101; the grant's first watch read was seen %s to %s after it was due; the revocation was sent %s after that and answered %s later; the WebSocket ended %s after it was sent",
		answered.Sub(sent).Round(time.Millisecond), firstRead.Sub(due).Round(time.Millisecond),
		firstRead.Sub(sent.Add(carriedWatchInterval)).Round(time.Millisecond), revokeSent.Sub(firstRead).Round(time.Millisecond), answeredRevoke.Sub(revokeSent).Round(time.Millisecond),
		took.Round(time.Millisecond))

	if ended := testwait.Receive(t, "the service's read to end once the airlock ended the socket", service.ended); websocket.IsCloseError(ended, websocket.CloseNormalClosure) {
		t.Fatalf("the service's read ended with %v; want the socket ended under it, not a close from the command", ended)
	}
	want := append(slices.Repeat([]string{"a message while the grant lives"}, missedReads+1), "a message as the grant's first watch read is due")
	if _, messages := service.read(); !slices.Equal(messages, want) {
		t.Fatalf("the service read %q; want %q, all from before the revocation", messages, want)
	}
	r.broker.AwaitRecord(t, joinedConnectionLine, map[string]any{
		"grant": token.grantID, "status": http.StatusProxyAuthRequired, "reason": requests.ErrGrantNotLive.Error(),
	})
	testwait.Until(t, "broker_airlock_carried_calls and broker_airlock_carried_grants to read 0 once the WebSocket ended", func() (string, bool) {
		got := carried()
		return fmt.Sprint(got), got == [2]float64{0, 0}
	})
}
