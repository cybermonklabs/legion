package bus

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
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

// ciPublishBound bounds a CI publish with every send of it: the webhook route answers GitHub only
// once it returns, and GitHub waits 10 s for a delivery's answer, so the publish and its sends
// again must end well inside that, before the route's other work.
const ciPublishBound = 2 * time.Second

// PublishCI publishes item, a CI-lane envelope (contracts.GithubWorkflowJobEnvelope or
// contracts.GithubCIMarkerEnvelope), on its own topic to topology.CIEventsStream under the message
// id of GitHub's delivery GUID (item.SourceEventID), so the stream keeps one copy of a delivery sent
// again within its duplicate window, and returns the stream's acknowledgement. The publish expects
// that stream (nats.go's expected-stream header), so no other stream stores it. One
// ciPublishBound, within ctx, bounds it.
//
// A send the server answers "no response from stream" while topology.CIEventsStream is there and captures
// the subject, as during a leader change of that stream, is sent again within that bound
// (sendStored, sentAgainWhileNoStream), a few times at most by that loop's growing pauses. Its
// answers are those of every stored publish (publishStoredEnvelope): ErrTooLarge for an envelope
// past the connected server's max payload, read from the server's INFO, before anything is sent,
// and before the envelope is encoded where its payload alone is past it, since the encoding holds
// the payload and more, so a body of up to the webhook route's 25 MiB is not copied to be refused;
// ErrInvalidSubject; ErrPublishDenied where the grant denies the subject;
// nats.ErrNoStreamResponse without ErrUnacknowledged when no stream took it; the server's refusals
// as *nats.APIError; and ErrUnacknowledged wrapping a failure after a send that may have reached
// the stream. A duplicate is no error: it comes back Duplicate. topology.CIEventsStream discards its
// oldest messages at its byte limit, so a full stream refuses nothing.
func (c *Client) PublishCI(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, ciPublishBound)
	defer cancel()
	if maxPayload, known := advertisedMaxPayload(ctx, c.Connection()); known && int64(len(item.Payload)) > maxPayload {
		return StoredAck{}, fmt.Errorf("%w: a payload of %d bytes against the server's max payload of %d bytes",
			ErrTooLarge, len(item.Payload), maxPayload)
	}
	header := nats.Header{nats.ExpectedStreamHdr: []string{topology.CIEventsStream}}
	return c.publishStoredEnvelope(ctx, CallerStoredPublish, item.Topic, item, item.SourceEventID, header)
}

// APIRequester sends one JetStream API request at a time over a client's connection, as
// internal/topology's Requester takes them: each through requestConfirmed, so a request the
// connection's grant refuses ends at once with ErrPublishDenied naming the subject, rather than at
// the end of its wait as a request nothing answered.
type APIRequester struct{ client *Client }

// APIRequester is the requester that the webhook listener's start hands internal/topology's
// CreateOnly, over c's connection.
func (c *Client) APIRequester() APIRequester { return APIRequester{client: c} }

func (r APIRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, CallerStreamSubjects, subject, data)
}

// StartHangGuard is the start's hang guard of c, the bound of each step of a start that waits on
// the cluster (WithStartHangGuard): 36 s in every deployed build.
func (c *Client) StartHangGuard() time.Duration { return c.ownStartGuard() }
