package bus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A call BoundedOnConnection waits for goes out on the connection its admission made ready. When
// nats.go has closed the client's connection on a running client (here a conn.Close() that is not
// the owner's) and the client's recovery has not yet replaced it, the admission
// (connForRequest, ensureConnWithContext) dials and installs the replacement, and call runs on
// it. The early signals the helper took before the admission are the closed connection's: its
// close for good is already closed, or published closed by the terminal worker. The row requires
// call's own answer, the responder's reply over the replacement, with answered true. It fails when
// the wait keeps the closed connection's early signals, which end it at once with
// ErrRequestLostWithConnection while call runs on a healthy connection.
//
// The client's handling of the close (onClosed) is held at its seam (WithClosedHook), so its
// recovery does not replace the connection before the call; the responder holds its reply until
// the call's request has reached it, so the answer cannot come before the wait has had the closed
// connection's signals in hand.
func TestABoundedCallWhoseAdmissionReplacesAClosedConnectionAnswersFromTheReplacement(t *testing.T) {
	t.Parallel()
	const subject = "bounded.replacement.probe"
	uri := testnats.URL(t)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	handling := make(chan struct{}, 1)
	client, err := Connect([]string{uri}, answered(t, WithStreamSubjectsRefresh(time.Hour), WithClosedHook(func() {
		select {
		case handling <- struct{}{}:
		default:
		}
		<-release
	}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(releaseOnce)

	responder := testnats.Connect(t, uri)
	arrived := make(chan struct{}, 1)
	replyGate := make(chan struct{})
	openReply := sync.OnceFunc(func() { close(replyGate) })
	t.Cleanup(openReply)
	if _, err := responder.Subscribe(subject, func(m *nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-replyGate
		_ = m.Respond([]byte("answered"))
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}

	closed := client.Connection()
	closed.Close()
	testwait.Receive(t, "the client's handling of the close to begin, held before its recovery", handling)
	if got := client.Connection(); got != closed || !closed.IsClosed() {
		t.Fatalf("control: the client serves with %p (closed: %v), want the closed connection %p before the call", got, closed.IsClosed(), closed)
	}

	bound := ownWait(t)
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	type answer struct {
		value    string
		answered bool
		err      error
	}
	answers := make(chan answer, 1)
	go func() {
		value, ok, err := BoundedOnConnection(ctx, client, func() (string, error) {
			msg, err := client.Connection().Request(subject, nil, bound)
			if err != nil {
				return "", err
			}
			return string(msg.Data), nil
		})
		answers <- answer{value: value, answered: ok, err: err}
	}()
	select {
	case <-arrived:
	case got := <-answers:
		t.Fatalf("BoundedOnConnection answered %q (answered %v), %v, before its call's request reached the responder over the replacement; want the call's answer, not the closed connection's end", got.value, got.answered, got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the call's request to reach the responder")
	}
	if got := client.Connection(); got == closed {
		t.Fatal("control: the call's request reached the responder, but the client still serves with the closed connection")
	}
	openReply()
	got := testwait.Receive(t, "BoundedOnConnection's answer", answers)
	if got.err != nil || !got.answered || got.value != "answered" {
		t.Fatalf("BoundedOnConnection, whose admission replaced the closed connection, answered %q (answered %v), %v; want the call's own answer %q from the replacement, answered true, not ErrRequestLostWithConnection of the connection it replaced",
			got.value, got.answered, got.err, "answered")
	}
}
