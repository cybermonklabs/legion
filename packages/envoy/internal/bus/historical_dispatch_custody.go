package bus

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
)

// ControllerHistoricalMailOperation records a retained copy without returning any of its content.
const ControllerHistoricalMailOperation = "record-historical-mail"

// ControllerHistoricalMailUnknownCode is the custody authority's refusal to confirm the copy.
const ControllerHistoricalMailUnknownCode = "historical_mail_unknown"

// ErrHistoricalDispatchMailUnknown means custody or delivery has no confirmed proof.
var ErrHistoricalDispatchMailUnknown = errors.New("UNKNOWN: historical mail has no confirmed proof")

// ControllerHistoricalMailRequest identifies a retained notification by its broker coordinates.
type ControllerHistoricalMailRequest struct {
	SessionID          string     `json:"session_id,omitempty"`
	Role               string     `json:"role,omitempty"`
	StreamID           string     `json:"stream_id"`
	Sequence           uint64     `json:"sequence"`
	Quarantined        bool       `json:"quarantined,omitempty"`
	ConsumerSequence   uint64     `json:"consumer_sequence,omitempty"`
	ConsumerName       string     `json:"consumer_name,omitempty"`
	ConsumerCreatedAt  *time.Time `json:"consumer_created_at,omitempty"`
	ConsumerDeliveries uint64     `json:"consumer_deliveries,omitempty"`
}

func (req ControllerHistoricalMailRequest) hasRelayDelivery() bool {
	return req.ConsumerSequence != 0 || req.ConsumerName != "" || req.ConsumerCreatedAt != nil || req.ConsumerDeliveries != 0
}

// ControllerHistoricalMailAnswer confirms that Dispatch has verified durable custody.
type ControllerHistoricalMailAnswer struct {
	Recorded          bool   `json:"recorded"`
	Created           bool   `json:"created"`
	Quarantined       bool   `json:"quarantined,omitempty"`
	Settled           bool   `json:"settled,omitempty"`
	DeliveredSequence uint64 `json:"delivered_sequence,omitempty"`
}

// ControllerHistoricalMailListOperation reads unresolved custody from the restricted listener service.
const ControllerHistoricalMailListOperation = "list-historical-mail-custody"

// ControllerHistoricalMailListRequest identifies the notification generation and the page cursor.
type ControllerHistoricalMailListRequest struct {
	StreamID      string `json:"stream_id"`
	StreamEpoch   int64  `json:"stream_epoch"`
	AfterSequence uint64 `json:"after_sequence,omitempty"`
}

// ControllerHistoricalMailListRow exposes the coordinates of one unresolved copy.
type ControllerHistoricalMailListRow struct {
	Sequence    uint64    `json:"sequence"`
	Subject     string    `json:"subject"`
	StoredAt    time.Time `json:"stored_at"`
	Quarantined bool      `json:"quarantined"`
}

// ControllerHistoricalMailListAnswer contains one page and the generation's total before pagination.
// Unknown means at least one unresolved row could not be bound to this generation.
type ControllerHistoricalMailListAnswer struct {
	Rows         []ControllerHistoricalMailListRow `json:"rows"`
	Total        uint64                            `json:"total"`
	NextSequence uint64                            `json:"next_sequence,omitempty"`
	Unknown      bool                              `json:"unknown,omitempty"`
}

// ErrHistoricalMailListCoordinates means the page is not bound to the current notification stream.
var ErrHistoricalMailListCoordinates = errors.New("historical mail custody list requires the current stream ID, epoch and a valid cursor")

// HistoricalMailStream identifies one generation of the notification stream.
type HistoricalMailStream struct {
	ID    string
	Epoch int64
}

// HistoricalMailCopy holds the original broker copy and its available classification evidence.
type HistoricalMailCopy struct {
	Stream HistoricalMailStream
	Stored StoredMessage
	Mail   HistoricalDispatchMail
}

// ErrHistoricalMailCoordinates means the request does not identify retained ambiguous mail.
var ErrHistoricalMailCoordinates = errors.New("the coordinates do not identify retained ambiguous Dispatch mail for this session or role")

type historicalMailStreamState struct {
	First    uint64            `json:"first_seq"`
	Last     uint64            `json:"last_seq"`
	Messages uint64            `json:"messages"`
	Deleted  []uint64          `json:"deleted"`
	LastTime time.Time         `json:"last_ts"`
	Subjects map[string]uint64 `json:"subjects"`
}

type historicalMailStreamInfo struct {
	Cluster *jetstream.ClusterInfo     `json:"cluster"`
	Error   *nats.APIError             `json:"error"`
	Created time.Time                  `json:"created"`
	Domain  string                     `json:"domain"`
	Total   *int                       `json:"total"`
	Offset  *int                       `json:"offset"`
	Limit   *int                       `json:"limit"`
	State   *historicalMailStreamState `json:"state"`
	Config  struct {
		Name     string            `json:"name"`
		Metadata map[string]string `json:"metadata"`
	} `json:"config"`
}

// HistoricalMailStreamFromLeader reads both generation identifiers from one leader reply.
func (c *Client) HistoricalMailStreamFromLeader(ctx context.Context) (HistoricalMailStream, error) {
	stream, _, err := c.readHistoricalMailStream(ctx, false)
	return stream, err
}

func (c *Client) readHistoricalMailStream(ctx context.Context, deletedDetails bool) (HistoricalMailStream, historicalMailStreamState, error) {
	request := []byte(`{}`)
	if deletedDetails {
		request = []byte(`{"deleted_details":true}`)
	}
	info, err := c.readHistoricalMailStreamInfo(ctx, request)
	if err != nil {
		return HistoricalMailStream{}, historicalMailStreamState{}, err
	}
	return info.identity(), *info.State, nil
}

func (info historicalMailStreamInfo) identity() HistoricalMailStream {
	return HistoricalMailStream{ID: info.Config.Metadata[StreamIDMetadataKey], Epoch: StreamEpoch(info.Created)}
}

func (c *Client) readHistoricalMailStreamInfo(ctx context.Context, request []byte) (historicalMailStreamInfo, error) {
	var info historicalMailStreamInfo
	reply, err := c.requestRead(ctx, streamInfoSubject, request, leaderReadTry)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return info, err
	}
	if info.Error != nil {
		return info, info.Error
	}
	if err := answeredByLeader(info.Cluster); err != nil {
		return info, err
	}
	stream := info.identity()
	if info.Config.Name != Stream || info.State == nil || stream.ID == "" || info.Created.IsZero() || stream.Epoch <= 0 {
		return info, errors.New("the notification stream has no generation identity or state")
	}
	return info, nil
}

// ReadHistoricalMailCopy verifies the exact retained message and its destination at the broker's leader.
func (c *Client) ReadHistoricalMailCopy(ctx context.Context, req ControllerHistoricalMailRequest) (HistoricalMailCopy, error) {
	if (req.SessionID == "") == (req.Role == "") || (req.Role != "" && req.hasRelayDelivery()) ||
		req.StreamID == "" || len(req.StreamID) > 128 || req.Sequence == 0 || req.Sequence > math.MaxInt64 {
		return HistoricalMailCopy{}, ErrHistoricalMailCoordinates
	}
	before, err := c.HistoricalMailStreamFromLeader(ctx)
	if err != nil {
		return HistoricalMailCopy{}, err
	}
	if before.ID != req.StreamID {
		return HistoricalMailCopy{}, ErrHistoricalMailCoordinates
	}
	stored, err := c.StoredCopyAt(ctx, req.Sequence)
	if errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, ErrStreamWentBack) {
		return HistoricalMailCopy{}, ErrHistoricalMailCoordinates
	}
	if err != nil {
		return HistoricalMailCopy{}, err
	}
	if stored.Sequence != req.Sequence || stored.Time.IsZero() {
		return HistoricalMailCopy{}, ErrHistoricalMailCoordinates
	}
	mail, err := historicalMailAtDestination(req, stored)
	if err != nil {
		return HistoricalMailCopy{}, err
	}
	if err := c.CheckHistoricalMailStream(ctx, before); err != nil {
		return HistoricalMailCopy{}, err
	}
	return HistoricalMailCopy{Stream: before, Stored: stored, Mail: mail}, nil
}

func historicalMailAtDestination(req ControllerHistoricalMailRequest, stored StoredMessage) (HistoricalDispatchMail, error) {
	if req.Role != "" {
		if role, kept := HistoricalKeptDispatchRole(stored.Subject); !kept || role != req.Role {
			return HistoricalDispatchMail{}, ErrHistoricalMailCoordinates
		}
		mail, historical, err := ReadHistoricalKeptDispatchMail(stored.Subject, stored.Data)
		if err != nil || !historical {
			return HistoricalDispatchMail{}, ErrHistoricalMailCoordinates
		}
		return mail, nil
	}
	if session, direct := HistoricalDirectMailboxSession(stored.Subject); !direct || session != req.SessionID {
		return HistoricalDispatchMail{}, ErrHistoricalMailCoordinates
	}
	var header nats.Header
	if len(stored.HeaderBlock) > 0 {
		header, _ = nats.DecodeHeadersMsg(stored.HeaderBlock)
	}
	mail, historical, _ := ReadHistoricalDispatchMail(stored.Subject, stored.Data, header)
	if !historical || mail.Deliberate {
		return HistoricalDispatchMail{}, ErrHistoricalMailCoordinates
	}
	return mail, nil
}

// ConfirmHistoricalMailPosition returns the listener's verdict for an exact retained direct copy.
func (c *Client) ConfirmHistoricalMailPosition(ctx context.Context, session string, request listenerwire.HistoricalMailPositionRequest) (listenerwire.HistoricalMailPosition, error) {
	coordinates := ControllerHistoricalMailRequest{SessionID: session, StreamID: request.StreamID, Sequence: request.Sequence}
	copy, err := c.ReadHistoricalMailCopy(ctx, coordinates)
	if err != nil || copy.Stream.Epoch != request.StreamEpoch || copy.Stored.Subject != request.Subject {
		return listenerwire.HistoricalMailPosition{}, ErrHistoricalMailCoordinates
	}
	floor, err := c.readHistoricalMailPosition(ctx, copy.Stream, session)
	if err != nil || floor.Source != "consumer" || !floor.Covers(request.Subject, request.Sequence) ||
		floor.Created == nil || floor.RawAckFloor == nil || floor.Delivered == nil || floor.AckPending < 0 {
		return listenerwire.HistoricalMailPosition{}, errors.New("the historical mailbox position could not be verified")
	}
	return listenerwire.HistoricalMailPosition{
		Request: request, Verdict: historicalMailPositionVerdict(floor, request, copy),
		Consumer: floor.Name, ConsumerCreatedAt: *floor.Created, SelectionRevision: new(floor.SelectionRevision),
	}, nil
}

func (c *Client) readHistoricalMailPosition(ctx context.Context, expected HistoricalMailStream, session string) (HistoricalMailboxFloor, error) {
	stream, err := c.readHistoricalMailStreamInfo(ctx, []byte(`{}`))
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	if stream.identity() != expected {
		return HistoricalMailboxFloor{}, ErrHistoricalMailCoordinates
	}
	selection, fresh, err := c.historicalMailSelection(ctx, expected.ID)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	floor, err := c.readHistoricalMailboxFloor(ctx, expected.ID, session, stream.State.Last, fresh, false)
	if err != nil {
		return HistoricalMailboxFloor{}, err
	}
	if after, afterFresh, err := c.historicalMailSelection(ctx, expected.ID); err != nil || fresh != afterFresh ||
		!reflect.DeepEqual(selection, after) {
		return HistoricalMailboxFloor{}, errors.New("the mailbox selection changed while reading its position")
	}
	return floor, c.CheckHistoricalMailStream(ctx, expected)
}

func historicalMailPositionVerdict(floor HistoricalMailboxFloor, req listenerwire.HistoricalMailPositionRequest, copy HistoricalMailCopy) string {
	relay := !req.Operator && (req.RelaySequence != 0 || req.RelayDeliveries != 0 || req.RelayReaderCreatedNS != 0)
	if relay && (req.RelaySequence == 0 || req.RelayDeliveries == 0 || req.RelayDeliveries > req.RelaySequence ||
		req.RelayReaderCreatedNS != floor.Created.UnixNano()) {
		return listenerwire.HistoricalMailIndeterminate
	}
	if floor.AckFloor >= copy.Stored.Sequence {
		return listenerwire.HistoricalMailSettled
	}
	if floor.Created.After(copy.Stored.Time) {
		return listenerwire.HistoricalMailIndeterminate
	}
	if floor.Delivered.Stream < copy.Stored.Sequence && !relay && floor.Pending > 0 {
		return listenerwire.HistoricalMailPending
	}
	if floor.Delivered.Stream < copy.Stored.Sequence || floor.AckPending <= 0 || floor.Delivered.Consumer <= floor.RawAckFloor.Consumer {
		return listenerwire.HistoricalMailIndeterminate
	}
	if relay {
		if req.RelaySequence <= floor.RawAckFloor.Consumer || req.RelaySequence > floor.Delivered.Consumer {
			return listenerwire.HistoricalMailIndeterminate
		}
		if req.RelayDeliveries > 1 {
			return listenerwire.HistoricalMailPending
		}
	}
	if uint64(floor.AckPending) != floor.Delivered.Consumer-floor.RawAckFloor.Consumer {
		return listenerwire.HistoricalMailIndeterminate
	}
	if req.Operator || (relay && (req.RelaySequence == floor.Delivered.Consumer) == (copy.Stored.Sequence == floor.Delivered.Stream)) {
		return listenerwire.HistoricalMailPending
	}
	return listenerwire.HistoricalMailIndeterminate
}

// CheckHistoricalMailStream rejects a changed or unreadable broker generation.
func (c *Client) CheckHistoricalMailStream(ctx context.Context, expected HistoricalMailStream) error {
	actual, err := c.HistoricalMailStreamFromLeader(ctx)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("the broker generation changed during historical mail custody")
	}
	return nil
}
