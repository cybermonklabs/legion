package envoybus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Rooms.Request whose query reached its responder, past the flush of its confirmed publish, with
// the responder's reply withheld (the proxy freezes what the server sends), answers
// ErrLostWithConnection when its connection is closed under the running client, within 100 ms of
// nats.go's report of the close, read from a status listener registered before it. The answer is
// neither ErrClosed, which only Rooms.Close gives, nor nats.ErrConnectionClosed, nor the end of the
// request's deadline, and it hands the callback no reply: the client does not send the sealed query
// again on the connection that replaces the closed one, so the caller is told it was lost.
//
// The requester is the package's Rooms over a client the test holds, so the test can close that
// client's connection, which ConnectRooms keeps from its caller; the responder is the package's
// Rooms on a client of its own, straight to the server. The request's bound is the test's give-up
// (testnats.Context), not a span of the row's own: the row waits for steps the machine can delay
// while the request is out, and a request whose bound ended first would answer that end, not the
// loss. Under -timeout 0 that context shows Rooms.Request a deadline, which it requires
// (ErrNoDeadline), that bounds nothing the row reaches.
//
// The negative control is a Rooms.Request whose wait does not end at its connection's close: it
// waits on for a reply or a replacement, neither of which the frozen proxy lets through, answers
// its deadline, and the row fails at its check of the answer.
//
//nolint:paralleltest // the loss is bounded to 100 ms after nats.go's report of the close.
func TestARoomRequestWhoseConnectionIsClosedAnswersErrLostWithConnection(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	t.Cleanup(proxy.Restore)
	keys := [][]byte{make([]byte, 32)}
	client := roomsClient(t, "requester", proxy.URL())
	requester := roomsOver(t, client, keys)
	responderClient := roomsClient(t, "responder", url)
	responder := roomsOver(t, responderClient, keys)

	const subject = "dispatch.rooms.doc-1.closed"
	queries := make(chan RoomMessage, 1)
	sub, err := responder.Subscribe(subject, QueueBound{Messages: 8, Bytes: 1 << 20}, func(m RoomMessage) { queries <- m }, nil)
	if err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })
	flushRoomsConnection(t, responderClient.Connection())

	ctx := testnats.Context(t)
	type answer struct {
		replies Replies
		err     error
		at      time.Time
	}
	end := make(chan answer, 1)
	go func() {
		replies, err := requester.Request(ctx, subject, []byte("query"), QueueBound{Messages: 8, Bytes: 1 << 20}, func(RoomMessage) bool { return true })
		end <- answer{replies, err, time.Now()}
	}()
	query := testwait.Receive(t, "the responder to receive the query", queries)
	old := client.Connection()
	// A PONG answers the connection's PINGs in order, so once this flush is answered the request's
	// own flush is too, and the request waits for its reply.
	flushRoomsConnection(t, old)
	proxy.FreezeServerReplies()
	if err := responder.Reply(query, []byte("the withheld reply")); err != nil {
		t.Fatalf("reply to the query: %v", err)
	}
	flushRoomsConnection(t, responderClient.Connection())
	reports := old.StatusChanged(nats.CLOSED)
	t.Cleanup(func() { old.RemoveStatusListener(reports) })
	closedAt := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			closedAt <- time.Now()
		}
	}()

	closing := time.Now()
	old.Close()
	got := testwait.Receive(t, "the request's answer after the close", end)
	afterClose := got.at.Sub(testwait.Receive(t, "nats.go's report of the close", closedAt))
	t.Logf("answer %s after the close, %s after nats.go reported it: %v", got.at.Sub(closing), afterClose, got.err)
	if !errors.Is(got.err, ErrLostWithConnection) {
		t.Fatalf("the request whose connection was closed under its running client answered %v, want ErrLostWithConnection", got.err)
	}
	if errors.Is(got.err, ErrClosed) || errors.Is(got.err, nats.ErrConnectionClosed) {
		t.Errorf("the request answered %v, want the loss alone: not ErrClosed nor nats.ErrConnectionClosed", got.err)
	}
	if afterClose > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the close, want within 100 ms", afterClose)
	}
	if err := ctx.Err(); err != nil {
		t.Errorf("the request answered only at its deadline: %v", err)
	}
	if got.replies.Read != 0 {
		t.Errorf("the request handed its callback %d replies, want none: the reply was withheld", got.replies.Read)
	}
	proxy.Restore()
}

// roomsClient is a bus client, named after the test and name, of the NATS server at url, closed
// when the test ends.
func roomsClient(t *testing.T, name, url string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName(t.Name()+"/"+name))
	if err != nil {
		t.Fatalf("connect the %s: %v", name, err)
	}
	t.Cleanup(client.Close)
	return client
}

// roomsOver is the package's Rooms over client, sealing with the first of keys, closed when the
// test ends, before client.
func roomsOver(t *testing.T, client *bus.Client, keys [][]byte) *Rooms {
	t.Helper()
	rooms, err := bus.NewRooms(client, keys)
	if err != nil {
		t.Fatalf("make the rooms: %v", err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	return &Rooms{rooms: rooms}
}

func flushRoomsConnection(t *testing.T, conn *nats.Conn) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the connection: %v", err)
	}
}
