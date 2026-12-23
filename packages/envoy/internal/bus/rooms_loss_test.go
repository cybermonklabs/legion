package bus_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room request whose query reached its responder,
// past the flush of its confirmed publish, with the responder's reply withheld (the proxy freezes
// what the server sends), ends with ErrRequestLostWithConnection, which does not match
// nats.ErrConnectionClosed, when its connection goes while its client runs: in the row
// `replaced` the client severs it and dials its replacement (Client.Sever), and the answer comes
// before the client's report of the replacement, which the frozen proxy holds until the
// answer is in; in the row `closed` the connection is closed
// under the running client, and the answer comes within 100 ms of nats.go's report of the close,
// read from a status listener registered before it, and before the client has a replacement. Each
// row logs the time from the event for diagnosis alone.
//
// A Rooms.Request whose wait had no exit at a replacement or a close would wait out its deadline,
// the test's (testnats.Context), and the row would fail there.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after an event's report.
func TestARoomRequestWhoseConnectionIsReplacedOrClosedEndsAtTheLoss(t *testing.T) {
	for _, row := range []string{"replaced", "closed"} {
		t.Run(row, func(t *testing.T) {
			rig := roomConnection(t, nil)
			const subject = "dispatch.rooms.doc-1.loss"
			queries := make(chan *nats.Msg, 1)
			_, err := rig.admin.ChanSubscribe(subject, queries)
			require.NoError(t, err)
			flushRoomConnection(t, rig.admin)

			// The request's bound is the test's deadline (testnats.Context), not a span of the row's
			// own: the row waits for steps the machine can delay while the request is out, and a
			// request whose bound ended first would answer that end, not the loss. Rooms.Request
			// refuses a context with no deadline, and testnats.Context shows one under -timeout 0 too.
			ctx := testnats.Context(t)
			type answer struct {
				replies bus.RoomReplies
				err     error
				at      time.Time
			}
			end := make(chan answer, 1)
			go func() {
				replies, err := rig.rooms.Request(ctx, subject, []byte("query"), bus.RoomQueueBound{Messages: 8, Bytes: 1 << 20}, func(bus.RoomMessage) bool { return true })
				end <- answer{replies, err, time.Now()}
			}()
			query := testwait.Receive(t, "the responder to receive the query", queries)
			old := rig.client.Connection()
			// A PONG answers the connection's PINGs in order, so once this flush is answered the
			// request's own flush is too, and the request waits for its reply.
			flushRoomConnection(t, old)
			rig.proxy.FreezeServerReplies()
			t.Cleanup(rig.proxy.Restore)
			require.NoError(t, query.Respond(bus.SealRoomForTest(rig.rooms, query.Reply, []byte("the withheld reply"))))
			flushRoomConnection(t, rig.admin)
			closedAt := statusReportOf(t, old, nats.CLOSED)

			var got answer
			event := time.Now()
			switch row {
			case "replaced":
				replacedAt := replacementOf(t, rig.client, old)
				rig.client.Sever()
				got = testwait.Receive(t, "the request's answer after the replacement", end)
				rig.proxy.Restore()
				replaced := testwait.Receive(t, "the client's report of the replacement", replacedAt)
				afterReplacement := got.at.Sub(replaced)
				t.Logf("answer %s after the sever, %s after the client reported the replacement: %v", got.at.Sub(event), afterReplacement, got.err)
				require.ErrorIs(t, got.err, bus.ErrRequestLostWithConnection, "the request whose connection the client replaced")
			case "closed":
				old.Close()
				got = testwait.Receive(t, "the request's answer after the close", end)
				afterClose := got.at.Sub(testwait.Receive(t, "nats.go's report of the close", closedAt))
				t.Logf("answer %s after the close, %s after nats.go reported it: %v", got.at.Sub(event), afterClose, got.err)
				require.ErrorIs(t, got.err, bus.ErrRequestLostWithConnection, "the request whose connection was closed under its running client")
				require.LessOrEqual(t, afterClose, 100*time.Millisecond, "the loss answered too long after nats.go reported the close")
				if conn := rig.client.ConnectedConn(); conn != nil && conn != old {
					t.Errorf("the request answered %v only once the client had replaced the closed connection, want it before the replacement", got.err)
				}
			}
			require.NotErrorIs(t, got.err, nats.ErrConnectionClosed)
			require.NoError(t, ctx.Err(), "the request answered only at its deadline")
			require.Zero(t, got.replies.Read)
		})
	}
}

// statusReportOf returns where the time comes at which nats.go reports status on conn, to a status
// listener registered before statusReportOf returns, as a goroutine parked on it reads the report.
// The listener is removed at the test's end.
func statusReportOf(t *testing.T, conn *nats.Conn, status nats.Status) <-chan time.Time {
	t.Helper()
	reports := conn.StatusChanged(status)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	at := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			at <- time.Now()
		}
	}()
	return at
}

// replacementOf returns where the time comes at which client reports, by a connection event, a
// connection connected and installed in place of old. The event channel is taken before the
// connection is read, so an install between the two closes it.
func replacementOf(t *testing.T, client *bus.Client, old *nats.Conn) <-chan time.Time {
	t.Helper()
	replaced := make(chan time.Time, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			changed := client.ConnectionChanged()
			if conn := client.ConnectedConn(); conn != nil && conn != old {
				replaced <- time.Now()
				return
			}
			select {
			case <-changed:
			case <-done:
				return
			}
		}
	}()
	return replaced
}
