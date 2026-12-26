//go:build natslive

// The core messages a client sends outside any stream (core_messages.go), against the in-process
// nats-server v2.15.1 packages/envoy/go.mod links. The catch-up service sends a run's frames this
// way, and Verification checks of that service rely on it, so the file sits behind the natslive
// tag, and the envoy-go CI job runs the tests that tag adds to this package, their names read off
// the source by .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test
// the container-backed NATS matrix (natslive)").

package bus

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Send hands each message, with its headers, to the connection, and Flush confirms them: a
// subscriber receives every one in the order sent, whole. A subject NATS does not accept, and a
// message past the server's max payload, which ObservedMaxPayload answers, are refused before
// anything is sent, and the messages sent after them still arrive.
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
	if limit := client.ObservedMaxPayload(); limit != conn.MaxPayload() || limit <= 0 {
		t.Fatalf("ObservedMaxPayload = %d, want the server's limit %d", limit, conn.MaxPayload())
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
	tooLarge := bytes.Repeat([]byte("x"), int(client.ObservedMaxPayload())+1)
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
