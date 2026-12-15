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
// keeps every one it holds (dispatch://INFRA-7052/spec#b-storage-full-refuses). It is not
// ErrStreamFull, whose stream is the notification stream, and not an ErrRefused, since the stream
// would store the same publish once age has made room. The webhook route answers it 503 with
// Retry-After, counts it and logs its delivery. The error still matches nats-server's
// *nats.APIError.
var ErrCIStreamFull = errors.New("stream " + CIEventsStream + " is full")

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope), on its own
// topic to CIEventsStream, under its dedupe key as its message id, and returns the stream's
// acknowledgement. The publish expects that stream (nats.go's expected-stream header), so no other
// stream stores it and an acknowledgement is that stream's, and a publish no stream answers fails
// rather than reaching a core subscriber alone. Its bound is the stored path's: publishBound for
// the acknowledgement, within ctx. A send no stream answers is followed by a read of
// CIEventsStream's info (sendStored), which the webhook listener's grant holds
// (natsgrant.WebhookListener): a user refused that read draws no answer to it, which says nothing
// against sending again, so its publish is sent again until the bound even while the stream is
// absent.
//
// A full CIEventsStream answers ErrCIStreamFull, and a message past the stream's or the server's
// largest ErrTooLarge. Its other answers are those of every stored publish: ErrInvalidSubject
// before anything is sent, ErrPublishDenied where the grant denies the subject, the server's other
// refusals (a closed store among them), and a failure after a send nothing answered (a timeout, or
// no stream that answers the subject), which wraps ErrUnacknowledged.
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

// ciRefusal names the server's answer to a CI-lane publish. nats-server answers both a full
// DiscardNew stream and a closed store with code 10077 (jsStreamStoreFailed); only the description
// tells them apart, maxBytesExceeded for a full stream (its ErrMaxBytes) and another, such as
// "store is closed", for the rest. The stored path names the first ErrStreamFull by that code and
// that description (streamFull), and its message names the notification stream, so it is named
// again ErrCIStreamFull here; a closed store stays the server's own error. A message past the
// stream's largest (jsStreamMessageExceedsMaximum) is ErrTooLarge. ErrUnacknowledged is kept where
// an earlier send of the call went unanswered. Any other error is returned as it is.
func ciRefusal(err error) error {
	var apiErr *nats.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	var named error
	switch {
	case errors.Is(err, ErrStreamFull):
		named = ErrCIStreamFull
	case apiErr.ErrorCode == jsStreamMessageExceedsMaximum:
		named = ErrTooLarge
	default:
		return err
	}
	return unacknowledged(fmt.Errorf("%w: %w", named, apiErr), errors.Is(err, ErrUnacknowledged))
}
