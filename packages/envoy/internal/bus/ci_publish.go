package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
// not an ErrRefused, since the stream would store the same publish once age has made room. The
// webhook route answers it 503 with Retry-After, counts it and logs its delivery. The error still
// matches nats-server's *nats.APIError.
var ErrCIStreamFull = errors.New("stream " + CIEventsStream + " is full")

// ErrCIUnsigned is the error of a CI-lane publish on a client that holds no signing key
// (WithCISigner). Nothing is sent: a reader refuses every unsigned CI-lane message.
var ErrCIUnsigned = errors.New("this client holds no CI signing key")

// ErrCINotStored is wrapped by the error of a CI-lane publish whose acknowledgement names another
// stream than CIEventsStream, or no sequence: no copy on that stream is known, whatever answered.
var ErrCINotStored = errors.New("the acknowledgement names no copy " + CIEventsStream + " holds")

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope), on its own
// topic to CIEventsStream, signed by the client's key (WithCISigner) for item's delivery (its
// SourceEventID), under the message id the key derives for that subject and delivery
// (contracts.CISigner.MessageID), and returns the stream's acknowledgement. Every CI-lane reader
// trusts a message only through that signature (contracts.VerifyCIMessage), since a client of the
// hub's account can have the server store bytes of its own on a CI subject; and no such client can
// compute the message id, so no record it stores first is answered as a duplicate in place of this
// copy, as one under the envelope's dedupe key would be.
// The publish expects that stream (nats.go's expected-stream header),
// so no other stream stores it, and a publish no stream answers fails rather than reaching a core
// subscriber alone. An acknowledgement that still names another stream, or no sequence, fails
// wrapping ErrCINotStored: such an answer comes from no copy on CIEventsStream. Its bound is the
// stored path's: publishBound for the acknowledgement, within ctx. A send no stream answers is
// followed by a read of CIEventsStream's info (sendStored), which the webhook listener's grant
// holds (natsgrant.WebhookListener). Under a grant that lacks the read the server refuses it, the
// read returns at once as ErrPublishDenied (the client's own JetStream context reads the refusal
// through refusedBy), and the connection logs the refusal as one ERROR line naming
// $JS.API.STREAM.INFO.ENVOY_CI_EVENTS. No send again can change a grant, so the publish then fails
// after that one send, as for a stream that is gone, and under such a grant a leader change of the
// stream fails each publish rather than sending it again.
//
// A client with no signing key answers ErrCIUnsigned and sends nothing; an item the key does not
// sign (a topic outside the CI lane, no delivery) is ErrRefused. A full CIEventsStream answers
// ErrCIStreamFull, and a message past the stream's or the server's largest ErrTooLarge. Its other
// answers are those of every stored publish: ErrInvalidSubject before anything is sent,
// ErrPublishDenied where the grant denies the subject, the server's other refusals (a closed store
// among them), nats.ErrNoStreamResponse without ErrUnacknowledged when no stream answered the
// subject, since no stream stored it, and a failure after a send that may have reached the stream
// (a timeout, a connection lost or a context ended after the send), which wraps ErrUnacknowledged.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	if c.ciSigner == nil {
		return StoredAck{}, ErrCIUnsigned
	}
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	signature, err := c.ciSigner.Sign(item.Topic, item.SourceEventID, data, time.Now())
	if err != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{CIEventsStream}}
	for name, value := range signature {
		header.Set(name, value)
	}
	ack, err := c.publishStoredData(ctx, item.Topic, data, c.ciSigner.MessageID(item.Topic, item.SourceEventID), header)
	if err != nil {
		return StoredAck{}, ciRefusal(err)
	}
	if ack.Stream != CIEventsStream || ack.Sequence == 0 {
		return StoredAck{}, fmt.Errorf("%w: stream %q, sequence %d", ErrCINotStored, ack.Stream, ack.Sequence)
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
