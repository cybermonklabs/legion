package bus

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The CI lane's stream and subjects. The hub's topology provisioning makes the stream; no program
// of this module makes it or changes it, and no other stream captures its subjects.
const (
	// CIEventsStream is the stream the CI lane's publications are stored in.
	CIEventsStream = "ENVOY_CI_EVENTS"
	// CISubjects begins every CI-lane subject, notifications.ci.<owner>.<repo>.<kind>.
	CISubjects = "notifications.ci"
)

// ErrCIStreamFull is wrapped by the error of a CI-lane publish that CIEventsStream did not store
// because it holds one of its limits: a stream of discard new refuses the new message and keeps
// every one it holds. It is not an ErrRefused: the same publish is stored once the stream has room,
// so the lane's caller keeps the delivery for later and the other lanes go on. The error still
// matches nats-server's *nats.APIError.
var ErrCIStreamFull = errors.New("stream " + CIEventsStream + " is full")

// PublishCIObservation publishes item, a CI-lane envelope, on its own topic to CIEventsStream and
// returns the stream's acknowledgement. The publish expects that stream (nats.go's expected-stream
// header), so a publish another stream would answer is refused rather than stored there, and its
// message id is the envelope's dedupe key alone. A GUID that nats.go would change in a header,
// or whose whole header block would not fit, takes github:token:<SenderToken(GUID)> instead.
// Its bound is PublishStoredAck's: publishBound for the acknowledgement, and during a reconnect up
// to the connect wait more.
//
// A full CIEventsStream answers ErrCIStreamFull, named from the server's error code and never from
// its text, and a message above the stream's largest ErrTooLarge. Its other refusals are those of
// every stored publish: ErrTooLarge and ErrInvalidSubject before anything is sent, ErrPublishDenied
// where the grant denies the subject, and a failure after a send nothing answered (a timeout, or no
// stream that answers the subject), which wraps ErrUnacknowledged.
func (c *Client) PublishCIObservation(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{CIEventsStream}}
	ack, err := c.publishStoredEnvelope(ctx, CallerStoredPublish, item.Topic, item, ciMessageID(item, header), header)
	if err != nil {
		return StoredAck{}, ciRefusal(err)
	}
	return ack, nil
}

// ciMessageID keeps one id for every copy of a delivery, with no topic: each delivery makes one
// CI observation. The token form keeps GUIDs distinct where nats.go would trim whitespace or
// replace a line break, or where the full header block would pass the server's limit.
func ciMessageID(item contracts.Envelope, header nats.Header) string {
	guid := item.SourceEventID
	if guid == textproto.TrimString(guid) && !strings.ContainsAny(guid, "\r\n") &&
		headerBlock(header, item.DedupeKey) <= maxHeaderBlock {
		return item.DedupeKey
	}
	return githubSource + ":token:" + SenderToken(guid)
}

// ciRefusal names the server's answer to a CI-lane publish by its error code and never by its
// text: a message the stream did not store (jsStreamStoreFailed, JSStreamStoreFailedF, which
// nats-server v2.15.1 answers a publish only when the stream holds its message, byte or per-subject
// limit or its store is closed, server/stream.go's processJetStreamMsg, with the store's own text
// as its description) is ErrCIStreamFull, and one above the stream's largest
// (jsStreamMessageExceedsMaximum) ErrTooLarge. An unanswered earlier send stays ambiguous
// (ErrUnacknowledged), but the notification stream's ErrStreamFull does not apply to this stream.
// Any other error is returned as it is.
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
