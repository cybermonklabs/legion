package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func subscribedAnswers(t *testing.T) (*nats.Conn, *Answers) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	answers, err := SubscribeAnswers(conn, conn.NewInbox())
	if err != nil {
		t.Fatalf("subscribe to the answers: %v", err)
	}
	return conn, answers
}

// Fault: a channel that nobody closes with its connection.
func TestAReadThatWaitsForAnAnswerEndsWithItsConnection(t *testing.T) {
	t.Parallel()
	conn, answers := subscribedAnswers(t)
	ctx, reader, ended := testwait.Context(t), make(chan uint64, 1), make(chan error, 1)
	go func() {
		reader <- goroutinetest.ID()
		_, err := answers.NextMsgWithContext(ctx)
		ended <- err
	}()
	id := testwait.Receive(t, "the goroutine that reads", reader)
	testwait.Until(t, "the read to wait for an answer", func() (string, bool) {
		return goroutinetest.WaitsIn(id, "select", ".(*Subscription).nextMsgWithContext")
	})
	conn.Close()
	if err := testwait.Receive(t, "the read to end with its connection", ended); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a read whose connection closed = %v, want %v", err, nats.ErrConnectionClosed)
	}
}

// Fault: a read that takes the end of a drained subscription for the end of its answers.
func TestAnAnswerThatWaitsOutlivesADrain(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		send func(conn *nats.Conn, reply string) error
		want error
	}{
		"an answer": {func(conn *nats.Conn, reply string) error { return conn.Publish(reply, []byte("answered")) }, nil},
		"nobody serves the subject": {func(conn *nats.Conn, reply string) error {
			return conn.PublishRequest("notifications.test.nobody-serves", reply, nil)
		}, nats.ErrNoResponders},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, answers := subscribedAnswers(t)
			if err := row.send(conn, answers.Subject); err != nil {
				t.Fatal(err)
			}
			flushConn(t, "the answer", conn)
			if err := answers.Drain(); err != nil {
				t.Fatalf("drain the subscription: %v", err)
			}
			testwait.Until(t, "the drain to end the subscription", func() (bool, bool) { return answers.IsValid(), !answers.IsValid() })
			if answer, err := answers.NextMsgWithContext(testwait.Context(t)); !errors.Is(err, row.want) || (err == nil) != (answer != nil && string(answer.Data) == "answered") {
				t.Errorf("the read of what waited = %+v, %v; want the answer or %v", answer, err, row.want)
			}
			if answer, err := answers.NextMsgWithContext(testwait.Context(t)); !errors.Is(err, nats.ErrBadSubscription) {
				t.Errorf("the read after it = %+v, %v; want %v", answer, err, nats.ErrBadSubscription)
			}
		})
	}
}

// Fault: a channel that is closed each time nats.go calls the handler, which ends the process.
func TestAnswersThatAreUnsubscribedWhileTheyDrainCloseOnce(t *testing.T) {
	t.Parallel()
	_, answers := subscribedAnswers(t)
	if err := answers.Drain(); err != nil {
		t.Fatalf("drain the subscription: %v", err)
	}
	if err := answers.Unsubscribe(); err != nil && !errors.Is(err, nats.ErrBadSubscription) {
		t.Fatalf("unsubscribe while it drains: %v", err)
	}
	testwait.Until(t, "the drain to end", func() (bool, bool) { return answers.IsDraining(), !answers.IsDraining() })
}
