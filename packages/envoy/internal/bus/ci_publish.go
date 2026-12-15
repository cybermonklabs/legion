package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// CIEventsStream is the hub's stream of the CI lane (contracts.CITopicPrefix). The topology
// provisioning makes it (topology.Declared); no serving program makes it or changes it.
const CIEventsStream = topology.CIEventsStream

// ErrCIStreamFull is wrapped by the error of a CI-lane publish that CIEventsStream did not store
// because it holds its byte limit: the stream discards new, so it refuses the new message and
// keeps every one it holds. It is not ErrStreamFull, whose stream is the notification stream, and
// not an ErrRefused: the same publish is stored once age has made room. The error still matches
// nats-server's *nats.APIError.
var ErrCIStreamFull = errors.New("stream " + CIEventsStream + " is full")

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope), on its own
// topic to CIEventsStream, under its dedupe key as its message id, and returns the stream's
// acknowledgement. The publish expects that stream (nats.go's expected-stream header), so no other
// stream stores it, and a publish no stream answers fails rather than reaching a core subscriber
// alone. Its bound is the stored path's: publishBound for the acknowledgement, within ctx.
//
// A full CIEventsStream answers ErrCIStreamFull, and a message past the stream's or the server's
// largest ErrTooLarge. Its other answers are those of every stored publish: ErrInvalidSubject
// before anything is sent, ErrPublishDenied where the grant denies the subject, and a failure
// after a send nothing answered (a timeout, or no stream that answers the subject), which wraps
// ErrUnacknowledged.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{CIEventsStream}}
	ack, err := c.publishStoredEnvelope(ctx, item.Topic, item, item.DedupeKey, header)
	if err != nil {
		return StoredAck{}, ciRefusal(err)
	}
	return ack, nil
}

// ciRefusal names the server's answer to a CI-lane publish by its error code: a message the stream
// did not store (jsStreamStoreFailed, which a stream whose one limit is its byte limit answers
// when that limit is held) is ErrCIStreamFull, and one past the stream's largest message
// (jsStreamMessageExceedsMaximum) is ErrTooLarge. The stored path names the first ErrStreamFull,
// which names the notification stream, so the answer is named again from the server's own error,
// keeping ErrUnacknowledged where an earlier send of the call went unanswered. Any other error is
// returned as it is.
func ciRefusal(err error) error {
	var apiErr *nats.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	var named error
	switch apiErr.ErrorCode {
	case jsStreamStoreFailed:
		named = ErrCIStreamFull
	case jsStreamMessageExceedsMaximum:
		named = ErrTooLarge
	default:
		return err
	}
	return unacknowledged(fmt.Errorf("%w: %w", named, apiErr), errors.Is(err, ErrUnacknowledged))
}
