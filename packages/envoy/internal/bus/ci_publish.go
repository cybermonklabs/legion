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

// ErrCINotStored is wrapped by the error of a CI-lane publish for which no signed copy on
// CIEventsStream is known: an acknowledgement that names another stream than CIEventsStream, or
// no sequence, whatever answered; a duplicate whose held record could not be read; or a held
// record that is still not the client's own copy of the delivery after the publish under the id
// bound to the record it first found.
var ErrCINotStored = errors.New("no signed copy " + CIEventsStream + " holds is known")

// ciCopyAPI reads one message CIEventsStream holds, by sequence: the webhook listener's grant holds
// it (natsgrant.WebhookListener), and it reads, creates or changes nothing else.
const ciCopyAPI = "$JS.API.STREAM.MSG.GET." + CIEventsStream

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope), on its own
// topic to CIEventsStream, signed by the client's key (WithCISigner) for item's delivery (its
// SourceEventID), under the message id the key derives for that subject and delivery
// (contracts.CISigner.MessageID), and returns the stream's acknowledgement. Every CI-lane reader
// trusts a message only through that signature (contracts.VerifyCIMessage), since a client of the
// hub's account can have the server store bytes of its own on a CI subject.
//
// The stream answers a publish under a message id it holds within its duplicate window as a
// duplicate of the record it holds, whatever that record's bytes, and another client can hold the
// id: it cannot compute it, but it can read it off an earlier copy (a source of the stream, a
// stream made again). So a duplicate counts as stored only once the record it names is read
// (ciCopyAPI) and is the client's own signed copy of the delivery on item's topic. When it is not,
// the message is published once more under the id the key derives, under a key of its own, for
// that delivery and the record's sequence (contracts.CISigner.HeldMessageID), which no delivery id
// can spell and no other client can compute before the copy exists, and that answer is judged the
// same way; a duplicate whose record still fails, or that cannot be read, wraps ErrCINotStored.
//
// The publish expects that stream (nats.go's expected-stream header), so no other stream stores it,
// and a publish no stream answers fails rather than reaching a core subscriber alone. An
// acknowledgement that still names another stream, or no sequence, fails wrapping ErrCINotStored:
// such an answer comes from no copy on CIEventsStream. One publishBound, within ctx, bounds the
// whole call: each send, each acknowledgement and each read of a held record. A send no stream
// answers is followed by a read of CIEventsStream's info (sendStored), which the webhook listener's
// grant holds (natsgrant.WebhookListener). Under a grant that lacks the read the server refuses
// it, the read returns at once as ErrPublishDenied (the client's own JetStream context reads the
// refusal through refusedBy), and the connection logs the refusal as one ERROR line naming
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
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	defer cancel()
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
	ack, err := c.publishCICopy(ctx, item.Topic, data, header, c.ciSigner.MessageID(item.Topic, item.SourceEventID))
	if err != nil || !ack.Duplicate {
		return ack, err
	}
	if own, err := c.heldCopyIsOwn(ctx, item.Topic, item.SourceEventID, ack.Sequence); err != nil || own {
		return ack, err
	}
	held := ack.Sequence
	ack, err = c.publishCICopy(ctx, item.Topic, data, header, c.ciSigner.HeldMessageID(item.Topic, item.SourceEventID, held))
	if err != nil || !ack.Duplicate {
		return ack, err
	}
	if own, err := c.heldCopyIsOwn(ctx, item.Topic, item.SourceEventID, ack.Sequence); err != nil || own {
		return ack, err
	}
	return StoredAck{}, fmt.Errorf("%w: the records at %d and %d under the delivery's ids are not this client's copies", ErrCINotStored, held, ack.Sequence)
}

// publishCICopy is PublishCI's one publish of data on subject, signed in header, under id, with
// its acknowledgement checked to name CIEventsStream at a sequence.
func (c *Client) publishCICopy(ctx context.Context, subject string, data []byte, header nats.Header, id string) (StoredAck, error) {
	ack, err := c.publishStoredData(ctx, subject, data, id, header)
	if err != nil {
		return StoredAck{}, ciRefusal(err)
	}
	if ack.Stream != CIEventsStream || ack.Sequence == 0 {
		return StoredAck{}, fmt.Errorf("%w: the acknowledgement names stream %q, sequence %d", ErrCINotStored, ack.Stream, ack.Sequence)
	}
	return ack, nil
}

// heldCopyIsOwn reads the record CIEventsStream holds at seq and reports whether it is the client's
// own signed copy of delivery on subject. A read that fails wraps ErrCINotStored. The read is
// Bounded with no conn, as a legacy JetStream read is: its subscribe, publish and flush take
// nats.go's connection lock before they look at ctx, which a stalled write can hold past the
// call's bound.
func (c *Client) heldCopyIsOwn(ctx context.Context, subject, delivery string, seq uint64) (bool, error) {
	request, err := json.Marshal(struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
	if err != nil {
		return false, err
	}
	reply, _, err := Bounded(ctx, nil, func() (*nats.Msg, error) { return c.requestConfirmed(ctx, ciCopyAPI, request) })
	if err != nil {
		return false, fmt.Errorf("%w: read the record at %d: %w", ErrCINotStored, seq, err)
	}
	var answer struct {
		Message *struct {
			Subject string `json:"subject"`
			Header  []byte `json:"hdrs"`
			Data    []byte `json:"data"`
		} `json:"message"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil || answer.Message == nil {
		return false, fmt.Errorf("%w: read the record at %d: %v %v", ErrCINotStored, seq, err, answer.Error)
	}
	header := nats.Header{}
	if len(answer.Message.Header) > 0 {
		if header, err = nats.DecodeHeadersMsg(answer.Message.Header); err != nil {
			return false, nil
		}
	}
	verified, err := c.ciSigner.Verify(answer.Message.Subject, header, answer.Message.Data)
	return err == nil && answer.Message.Subject == subject && verified.Delivery == delivery, nil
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
