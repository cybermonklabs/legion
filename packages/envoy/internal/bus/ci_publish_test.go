package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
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
