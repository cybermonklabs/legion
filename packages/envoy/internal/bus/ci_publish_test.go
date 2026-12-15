package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// nats-server answers a full DiscardNew stream and a closed store with the same code, 10077, and
// tells them apart only by the description. A CI-lane publish names the first ErrCIStreamFull, which
// the webhook route answers 503 with Retry-After and counts full, and leaves the second the
// server's own error, which the route counts failed. It runs the answer through storedRefusal
// first, the mapping sendStored makes, so a change there that stops naming a full stream fails
// this. A message past the stream's largest is ErrTooLarge, and an unanswered earlier send of the
// call stays ErrUnacknowledged under the name.
func TestACIPublishTellsAFullStreamFromAClosedStore(t *testing.T) {
	t.Parallel()
	full := &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: maxBytesExceeded}
	closed := &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: "store is closed"}
	tooLarge := &nats.APIError{Code: 400, ErrorCode: jsStreamMessageExceedsMaximum, Description: "message size exceeds maximum allowed"}
	for _, row := range []struct {
		name                 string
		err                  error
		full, large, unacked bool
	}{
		{name: "a full stream", err: full, full: true},
		{name: "a full stream after an unanswered send", err: fmt.Errorf("%w: %w", ErrUnacknowledged, full), full: true, unacked: true},
		{name: "a closed store", err: closed},
		{name: "a message past the stream's largest", err: tooLarge, large: true},
		{name: "no stream answered", err: fmt.Errorf("%w: %w", ErrUnacknowledged, nats.ErrNoStreamResponse), unacked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := ciRefusal(storedRefusal(row.err))
			if errors.Is(got, ErrCIStreamFull) != row.full || errors.Is(got, ErrStreamFull) {
				t.Errorf("%v: names ErrCIStreamFull %t and ErrStreamFull %t, want %t and false", got, errors.Is(got, ErrCIStreamFull), errors.Is(got, ErrStreamFull), row.full)
			}
			if errors.Is(got, ErrTooLarge) != row.large || errors.Is(got, ErrRefused) != row.large {
				t.Errorf("%v: names ErrTooLarge %t and ErrRefused %t, want %t", got, errors.Is(got, ErrTooLarge), errors.Is(got, ErrRefused), row.large)
			}
			if errors.Is(got, ErrUnacknowledged) != row.unacked {
				t.Errorf("%v: names ErrUnacknowledged %t, want %t", got, errors.Is(got, ErrUnacknowledged), row.unacked)
			}
			var apiErr *nats.APIError
			if _, answered := row.err.(*nats.APIError); answered && !errors.As(got, &apiErr) {
				t.Errorf("%v: no longer matches the server's *nats.APIError", got)
			}
		})
	}
}

// A CI-lane publish the server answers "no response from stream" while CIEventsStream is there and
// captures its subject, as during that stream's leader change, is sent again and stored. The read
// after the answer is of the stream the publish expects, CIEventsStream; the notification stream,
// which captures no CI subject, would stop it after one send, so every workflow_job delivered during
// the change would be answered 503. offSubjectClient sends the first send where no stream captures
// it, and its switch is turned off inside that send, so the next one reaches the CI stream.
func TestACIPublishNoStreamTookIsSentAgainWhileTheCIStreamCapturesIt(t *testing.T) {
	t.Parallel()
	client, counted := offSubjectClient(t)
	if _, err := client.JS().AddStream(&nats.StreamConfig{
		Name: CIEventsStream, Subjects: []string{contracts.CITopicPrefix + ">"}, Storage: nats.MemoryStorage,
	}, nats.Context(rowWait(t))); err != nil {
		t.Fatalf("make %s: %v", CIEventsStream, err)
	}
	counted.after = func(n int, err error) {
		if n == 1 && errors.Is(err, nats.ErrNoStreamResponse) {
			counted.off.Store(false)
		}
	}
	item := contracts.GithubWorkflowJobEnvelope(contracts.GithubEnvelopeInput{
		Event: contracts.GithubWorkflowJob, Delivery: "d-leader-change",
		Body:    map[string]any{"repository": map[string]any{"full_name": "acme/widgets"}},
		EventID: "event-leader-change", TraceID: "trace-leader-change",
	}, []byte(`{"repository":{"full_name":"acme/widgets"}}`))
	ack, err := client.PublishCI(rowWait(t), item)
	sent := counted.messages()
	if err != nil {
		t.Fatalf("a CI publish no stream took, then sent to its own subject = %v (messages a send %v)", err, sent)
	}
	if ack.Sequence == 0 || ack.Duplicate || len(sent) < 2 {
		t.Fatalf("the CI publish was acknowledged %+v after %d sends, want a new message stored by a send after the first", ack, len(sent))
	}
	stored, err := client.JS().GetMsg(CIEventsStream, ack.Sequence, nats.Context(rowWait(t)))
	if err != nil || stored.Subject != item.Topic {
		t.Fatalf("%s at %d holds %v (%v), want the publish on %s", CIEventsStream, ack.Sequence, stored, err, item.Topic)
	}
}
