package bus

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// downSentReply is what the responder of a downSentRig answers each request on its subject with.
const downSentReply = "answered"

// downSentRig is a client of its own through a handshake hold (testnats.HandshakeHold) in front of a
// relay that counts the sends of one subject and drops, holds or passes them
// (testnats.UnansweredRelay), on the package's shared server, beside a responder straight on that
// server that answers every request on the subject with downSentReply.
//
// The client waits an hour between its rounds of reconnect attempts (WithReconnectWait), so nats.go
// makes no attempt the row does not ask for: a cut leaves the connection down, with no attempt and
// no report, until the row makes one with ForceReconnect, which on a connection that is
// reconnecting dials at once. So every handshake of the row is one the row drives, and each is held,
// cut or let through as the row says. A proxy cut alone would not do: it accepts and closes each
// dial, and each such dial is a failed handshake nats.go reports, which a row that counts the
// reports cannot have come at times of nobody's choosing. The connection's handshakes have the
// test's own timeout (testnats.OwnConnectTimeout), so a held one lasts until the row ends it, and
// the client's stream subjects' refresh and its keeper, where it has one, wait an hour, so no
// periodic call of the client's own runs beside the row's.
//
// Something follows the connection from the start (CurrentLife), so the drain of its lives
// (connLife) takes every report of the row's, and whether a request reads a life the drain has not
// ended yet is the row's choice, never a matter of who followed the connection first.
// reconnecting and connected are status listeners of the row's own, straight on nats.go, from
// which the row reads each report in the order nats.go sent it.
type downSentRig struct {
	client       *Client
	conn         *nats.Conn
	hold         *testnats.HandshakeHold
	relay        *testnats.UnansweredRelay
	subject      string
	reconnecting chan nats.Status
	connected    chan nats.Status
}

// newDownSentRig builds the rig for subject, its client connected with options after the rig's own.
// The hold is released and the proxy restored before anything else of the rig is torn down, since
// nats.go's Close and RemoveStatusListener wait for its connection lock, which a held handshake
// holds.
func newDownSentRig(t *testing.T, subject string, options ...ConnectOption) *downSentRig {
	t.Helper()
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, subject)
	hold := testnats.StartHandshakeHold(t, relay.URL())
	responder := testnats.Connect(t, uri)
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		_ = msg.Respond([]byte(downSentReply))
	}); err != nil {
		t.Fatalf("subscribe the responder on %s: %v", subject, err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder's subscription on %s: %v", subject, err)
	}
	settings := append([]ConnectOption{
		WithReconnectWait(time.Hour), WithStreamSubjectsRefresh(time.Hour), WithKeepInterval(time.Hour),
	}, options...)
	client, err := Connect([]string{hold.URL()}, answered(t, settings...)...)
	if err != nil {
		t.Fatalf("connect through the handshake hold and the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	if conn == nil {
		t.Fatal("the client has no NATS connection after Connect")
	}
	r := &downSentRig{
		client: client, conn: conn, hold: hold, relay: relay, subject: subject,
		reconnecting: conn.StatusChanged(nats.RECONNECTING),
		connected:    conn.StatusChanged(nats.CONNECTED),
	}
	t.Cleanup(func() {
		conn.RemoveStatusListener(r.reconnecting)
		conn.RemoveStatusListener(r.connected)
	})
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	testnats.OwnConnectTimeout(t, conn)
	CurrentLife(conn)
	return r
}

// dropFirst cuts the connection (drop) and waits for the drain to end the life the drop ended, so a
// request made from now on reads the connection down and finds the drain's current life one the
// drop has not ended: no life a request takes from now on ends unless a later report ends it.
func (r *downSentRig) dropFirst(t *testing.T) {
	t.Helper()
	life := followedLife(r.conn)
	r.drop(t, "the first drop")
	testwait.Receive(t, "the drain to end the life the first drop ended", life)
}

// drop cuts the connection (testnats.Proxy.Cut), waits for nats.go's RECONNECTING report of what,
// the drop, and then reads the connection's status. nats.go sends the report inside the hold of its
// connection lock in which it then closes the dropped socket (v1.55.0 processOpErr), and the status
// read waits for that lock, so once drop returns that close, and the move of the loss epoch it
// makes, is done: a request whose call takes the epoch from then on, with no lock, takes a later
// one.
func (r *downSentRig) drop(t *testing.T, what string) {
	t.Helper()
	r.hold.Cut()
	testwait.Receive(t, "nats.go's RECONNECTING report of "+what, r.reconnecting)
	if status := r.conn.Status(); status == nats.CONNECTED {
		t.Fatalf("control: the connection reads %s after nats.go reported %s; want it down", status, what)
	}
}

// failHandshake makes one reconnect attempt whose socket the proxy accepts and whose handshake
// fails: it holds the handshake of the next connection (Hold), has nats.go make one attempt
// (ForceReconnect), waits until that attempt's CONNECT is held with nats.go's connection lock
// taken (AwaitAttempt), then drops the held connection (Cut), and waits for nats.go's RECONNECTING
// report of the failed handshake (nats.go v1.55.0 doReconnect, the report after a failed
// processConnectInit). nats.go then waits an hour for its next attempt, with its lock free. n
// names the attempt in the waits.
func (r *downSentRig) failHandshake(t *testing.T, n int) {
	t.Helper()
	before := r.hold.Attempts()
	r.hold.Hold()
	if err := r.conn.ForceReconnect(); err != nil {
		t.Fatalf("make reconnect attempt %d: %v", n, err)
	}
	r.hold.AwaitAttempt(t, r.conn, before)
	r.hold.Cut()
	testwait.Receive(t, fmt.Sprintf("nats.go's RECONNECTING report of failed handshake %d", n), r.reconnecting)
}

// reconnect lets the handshakes through (Release, Restore), has nats.go make one attempt
// (ForceReconnect) and waits for nats.go's CONNECTED report of it. nats.go sends that report in the
// hold in which it then drops its pending buffer and lets its lock go, so a publish made after the
// report goes out on the new socket.
func (r *downSentRig) reconnect(t *testing.T) {
	t.Helper()
	r.hold.Release()
	r.hold.Restore()
	if err := r.conn.ForceReconnect(); err != nil {
		t.Fatalf("make the reconnect attempt: %v", err)
	}
	testwait.Receive(t, "nats.go's CONNECTED report of the reconnect", r.connected)
}

// dropUnderHeldReconnect drops the connection and holds the handshake of nats.go's next attempt
// until the row ends it, as HoldReconnectUntilEnded does (the rig's connection already has the
// test's own connect timeout); the attempt is made with ForceReconnect, since the rig's client
// makes none of its own. It returns once the attempt's CONNECT is held with nats.go's connection
// lock taken.
func (r *downSentRig) dropUnderHeldReconnect(t *testing.T) {
	t.Helper()
	before := r.hold.Attempts()
	r.hold.Hold()
	testwait.Receive(t, "nats.go's RECONNECTING report of the drop under the held reconnect", r.reconnecting)
	if err := r.conn.ForceReconnect(); err != nil {
		t.Fatalf("make the held reconnect attempt: %v", err)
	}
	r.hold.AwaitAttempt(t, r.conn, before)
}

// downSentHoldDrain holds the drain of conn's lives (BeforeReportEndsLife) at the next report it
// takes, before it ends the life at that report, until release. entered is closed once the drain
// holds that report. Every later report passes, and the test's end releases the hold, before the
// client closes.
func downSentHoldDrain(t *testing.T, conn *nats.Conn) (entered <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	BeforeReportEndsLife(conn, func() {
		once.Do(func() {
			close(in)
			<-out
		})
	})
	release = sync.OnceFunc(func() { close(out) })
	t.Cleanup(release)
	return in, release
}

// downSentNothingYet fails t when ch holds a value, read at once, naming what: the value came before
// the row let what would send it happen.
func downSentNothingYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("%s: %v", what, got)
	default:
	}
}
