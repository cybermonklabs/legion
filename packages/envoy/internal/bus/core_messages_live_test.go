//go:build natslive

// The core messages a client sends and waits for outside any stream (core_messages.go), against
// the in-process nats-server v2.15.1 packages/envoy/go.mod links. The catch-up service sends a
// run's frames and wakes a waiting read this way, and Verification checks of that service rely on
// it, so the file sits behind the natslive tag, and the envoy-go CI job runs the tests that tag
// adds to this package, their names read off the source by .github/scripts/go-tagged-tests.sh
// (.github/workflows/ci-job-envoy-go.yaml, "Test the container-backed NATS matrix (natslive)").

package bus

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Send hands each message, with its headers, to the connection, and Flush confirms them: a
// subscriber receives every one in the order sent, whole. A subject NATS does not accept, and a
// message past the server's max payload, which MaxPayload answers, are refused before anything is
// sent, and the messages sent after them still arrive.
func TestSendHandsMessagesToTheConnectionAndFlushConfirmsThem(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client := serverClient(t, uri)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	received := make(chan *nats.Msg, 16)
	sub, err := conn.ChanSubscribe("frames.>", received)
	if err != nil {
		t.Fatalf("subscribe to the frames: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if limit := client.MaxPayload(); limit != conn.MaxPayload() || limit <= 0 {
		t.Fatalf("MaxPayload = %d, want the server's limit %d", limit, conn.MaxPayload())
	}

	header := map[string][]string{"Envoy-Frame": {"copy"}}
	for _, data := range []string{"one", "two"} {
		if err := client.Send(SubjectWrite{Subject: "frames.ses_a", Header: header, Data: []byte(data)}); err != nil {
			t.Fatalf("Send(%s): %v", data, err)
		}
	}
	if err := client.Send(SubjectWrite{Subject: "frames..bad", Data: []byte("bad")}); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("Send on an empty token = %v, want ErrInvalidSubject", err)
	}
	tooLarge := bytes.Repeat([]byte("x"), int(client.MaxPayload())+1)
	if err := client.Send(SubjectWrite{Subject: "frames.ses_a", Data: tooLarge}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Send past the server's max payload = %v, want ErrTooLarge", err)
	}
	if err := client.Send(SubjectWrite{Subject: "frames.ses_a", Data: []byte("three")}); err != nil {
		t.Fatalf("Send(three): %v", err)
	}
	if err := client.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	for _, want := range []string{"one", "two", "three"} {
		msg := testwait.Receive(t, "the frame "+want, received)
		if string(msg.Data) != want || msg.Subject != "frames.ses_a" || (want != "three" && !slices.Equal(msg.Header["Envoy-Frame"], []string{"copy"})) {
			t.Errorf("the subscriber received %s %q with %v, want frames.ses_a %q", msg.Subject, msg.Data, msg.Header, want)
		}
	}
}

// AwaitPublication's channel closes at the first message published on its subject after it
// returns, and not at one published before it was called or one on another subject; its function
// ends the wait, after which a publish closes nothing. A subject a read cannot filter on is refused.
func TestAwaitPublicationClosesAtTheNextPublishAfterItReturns(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client := serverClient(t, uri)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	publish := func(subject string) {
		t.Helper()
		if err := conn.Publish(subject, []byte("notification")); err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the publish on %s: %v", subject, err)
		}
	}
	const why = "a publication the wait does not take reports nothing, so only a span shows its channel stays open"

	publish("notifications.agent.ses_a")
	published, stop, err := client.AwaitPublication(testwait.Context(t), "notifications.agent.ses_a")
	if err != nil {
		t.Fatalf("AwaitPublication: %v", err)
	}
	t.Cleanup(stop)
	publish("notifications.agent.ses_b")
	testwait.Quiet(t, "the wait's channel after a publish before the call and one on another subject", published, 200*time.Millisecond, why)
	publish("notifications.agent.ses_a")
	testwait.Receive(t, "the wait's channel to close at the next publish on its subject", published)
	publish("notifications.agent.ses_a")

	ended, stopEnded, err := client.AwaitPublication(testwait.Context(t), "notifications.agent.*")
	if err != nil {
		t.Fatalf("AwaitPublication under a wildcard: %v", err)
	}
	stopEnded()
	if err := client.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush the client: %v", err)
	}
	publish("notifications.agent.ses_c")
	testwait.Quiet(t, "the channel of a wait its function ended", ended, 200*time.Millisecond, why)

	if _, _, err := client.AwaitPublication(testwait.Context(t), "notifications..ses_a"); !errors.Is(err, ErrInvalidSubject) {
		t.Errorf("AwaitPublication on an empty token = %v, want ErrInvalidSubject", err)
	}
}
