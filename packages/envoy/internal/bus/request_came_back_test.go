package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cameBackWait is the bound each row of TestARequestSentOnTheConnectionThatCameBackEndsAtItsNextDrop
// gives its request: past the reconnect the row waits for (the client's ReconnectWait, a second),
// with room for a loaded machine, so a request that waits out its own bound fails the row at its
// loss assertion rather than at the test's give-up.
const cameBackWait = 10 * time.Second

// cameBackAnswer is a row's call's answer and the moment it came.
type cameBackAnswer struct {
	err error
	at  time.Time
}

// A request through RequestOnConnection whose connection drops after its connection watch is
// taken and before it goes out, and whose read of the connection's status then finds the
// connection reconnecting, is followed on the connection that came back: a drop of that
// connection after the request went out on it ends the request within 100 ms of nats.go's report
// of that drop, not at the request's own bound. Each row is one shape of request: a JetStream
// request through the client's JetStream context, and nats.go's own request (RequestWithContext).
//
// The send hook (WithBeforeRequestSend) drops the connection through a handshake hold
// (testnats.HandshakeHold), which holds the reconnect's handshake, and returns once nats.go has
// reported the drop: the reconnect waits ReconnectWait before its attempt, so the request's read
// of its connection's status finds it reconnecting. The row's request goes out only once the
// reconnect's attempt holds nats.go's connection lock, as a send made just after that read queues
// behind an attempt that began then. The row lets the handshake go once the attempt is held. The
// first call then has one of two outcomes, and the row logs which it saw: (A) it answers
// ErrRequestLostWithConnection within 100 ms of nats.go's report of the first drop, having sent
// nothing, and the row makes a fresh request; (B) it gives no answer, waits for the connection and
// sends on the connection that came back under a watch of its own. Either way the proxy withholds
// the request it sent on the connection that came back (Proxy.Withhold). The row then drops the
// connection a second time and logs the outstanding request's answer time after nats.go's report
// of that drop, its one timed line.
//
// The control is the code of c88e5ff8, where the request whose status read found the connection
// reconnecting was sent with no watch: it went out on the connection that came back, and the
// second drop left it to its own bound, so each row fails at its loss assertion.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestARequestSentOnTheConnectionThatCameBackEndsAtItsNextDrop(t *testing.T) {
	const durable = "came-back"
	for _, row := range []struct {
		name    string
		subject string
		send    func(context.Context, *Client) error
	}{
		{name: "a JetStream request", subject: consumerAPI("INFO", durable), send: func(ctx context.Context, c *Client) error {
			_, err := c.JS().ConsumerInfo(Stream, durable, nats.Context(ctx))
			return err
		}},
		{name: "nats.go's own request", subject: "envoy.test.came-back", send: func(ctx context.Context, c *Client) error {
			_, err := c.Connection().RequestWithContext(ctx, "envoy.test.came-back", nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cameBackRow(t, row.subject, row.send)
		})
	}
}

// cameBackRow is one row of TestARequestSentOnTheConnectionThatCameBackEndsAtItsNextDrop, for a
// request send makes on subject.
func cameBackRow(t *testing.T, subject string, send func(context.Context, *Client) error) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	var (
		armed     atomic.Bool
		hookConn  atomic.Pointer[nats.Conn]
		before    atomic.Int64
		firstDrop atomic.Pointer[time.Time]
		dropped   = make(chan struct{})
	)
	hookEnd := t.Context().Done()
	client, err := Connect([]string{hold.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour), WithBeforeRequestSend(func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		conn := hookConn.Load()
		reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED)
		defer conn.RemoveStatusListener(reports)
		before.Store(hold.Attempts())
		hold.Hold()
		select {
		case <-reports:
			reported := time.Now()
			firstDrop.Store(&reported)
		case <-hookEnd:
		}
		close(dropped)
	}))...)
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	hookConn.Store(conn)
	reconnectsBefore := conn.Stats().Reconnects
	withheld := hold.Withhold(subject, "")

	request := func(call context.Context) (struct{}, error) {
		for hold.Attempts() <= before.Load() && call.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		return struct{}{}, send(call, client)
	}
	answers := make(chan cameBackAnswer, 2)
	call := func() {
		own, cancel := context.WithTimeout(context.Background(), cameBackWait)
		t.Cleanup(cancel)
		go func() {
			_, err := RequestOnConnection(own, client, request)
			answers <- cameBackAnswer{err: err, at: time.Now()}
		}()
	}
	armed.Store(true)
	call()
	testwait.Receive(t, "the send hook's drop of the connection, and nats.go's report of it", dropped)
	reported := firstDrop.Load()
	if reported == nil {
		t.Fatal("nats.go reported no drop of the connection the send hook cut")
	}
	hold.AwaitAttempt(t, conn, before.Load())
	hold.Release()

	var first cameBackAnswer
	outcome := testwait.Until(t, "the proxy to hold a request on the connection that came back, or the first call to answer", func() (string, bool) {
		select {
		case <-withheld.Held():
			return "B", true
		default:
		}
		select {
		case first = <-answers:
			return "A", true
		default:
		}
		return "neither yet", false
	})
	if outcome == "A" {
		took := first.at.Sub(*reported)
		if !errors.Is(first.err, ErrRequestLostWithConnection) || took > 100*time.Millisecond {
			t.Fatalf("the first call answered %v %s past nats.go's report of the first drop, want ErrRequestLostWithConnection within 100 ms of it, having sent nothing", first.err, took)
		}
		t.Logf("outcome (A): the first call answered the loss %s after nats.go reported the first drop, having sent nothing; the row makes a fresh request", took)
		call()
		testwait.Receive(t, "the proxy to hold the fresh request on the connection that came back", withheld.Held())
	} else {
		t.Log("outcome (B): the first call gave no answer and sent on the connection that came back")
	}
	held := time.Now()
	reconnects := conn.Stats().Reconnects
	if reconnects == reconnectsBefore {
		t.Fatalf("the proxy held the request with the connection never reconnected (reconnects %d)", reconnects)
	}
	t.Logf("nats.go reported the first drop %s before the proxy held the request on the connection that came back (reconnects %d, then %d)",
		held.Sub(*reported), reconnectsBefore, reconnects)

	report := watchDropReport(t, conn)
	cut := time.Now()
	hold.Cut()
	got := testwait.Receive(t, "the answer of the request held on the connection that came back, after its drop", answers)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the second cut and %s after nats.go reported the second drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request held on the connection that came back answered %v %s after its drop, want ErrRequestLostWithConnection", got.err, got.at.Sub(cut))
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s past nats.go's report of the second drop, want within 100 ms", afterReport)
	}
}
