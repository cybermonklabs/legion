package bus

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ControllerHistoricalMailOperation records a retained copy without returning any of its content.
const ControllerHistoricalMailOperation = "record-historical-mail"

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
		Replicas int               `json:"num_replicas"`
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
	if err := answeredByLeader(info.Cluster, info.Config.Replicas); err != nil {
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

// HistoricalMailQuarantine checks the candidate listener's attestation under the old-writer
// fence. A lower ACK floor alone leaves open an out-of-order ACK of this exact copy.
// An exact relay redelivery uses the broker's delivery count because each retry increments
// Delivered.Consumer while only the original copy contributes to AckPending.
func (c *Client) HistoricalMailQuarantine(ctx context.Context, req ControllerHistoricalMailRequest, copy HistoricalMailCopy) (quarantined, settled bool) {
	if req.Role != "" {
		cursor, err := c.ReadHistoricalKeptMailCursor(ctx, copy.Stream, copy.Stored)
		return err == nil && cursor.Pending, err == nil && cursor.Settled
	}
	return c.historicalMailQuarantine(ctx, req, copy)
}

// HistoricalMailOperatorQuarantine reads proof that a retained original has not settled while the
// operator holds ordinary writers and consumers at the cutover fence. It consumes no messages. The
// error says why the floor could not be read, or that only the floor-only process's snapshot
// answered it, which never proves an inventory-only copy pending.
func (c *Client) HistoricalMailOperatorQuarantine(ctx context.Context, req ControllerHistoricalMailRequest, copy HistoricalMailCopy) (pending, settled bool, err error) {
	floor, err := c.historicalMailCopyFloor(ctx, req, copy)
	if err != nil {
		return false, false, err
	}
	if floor.Responder != "" {
		return false, false, ErrHistoricalMailFloorSnapshotRefused
	}
	pending, settled = c.judgeHistoricalMailFloor(ctx, req, copy, floor, true)
	return pending, settled, nil
}

// HistoricalMailHeldSettled proves that the original of a copy a listener held in custody settled:
// the session mailbox's floor selects the original and its ack floor reaches it. A floor from the
// floor-only process's snapshot counts, since that process read it before the released owner
// started. ErrHistoricalMailOriginalPending says that the ack floor is below the original.
func (c *Client) HistoricalMailHeldSettled(ctx context.Context, req ControllerHistoricalMailRequest, subject string, source HistoricalMailStream) error {
	stream, err := c.readHistoricalMailStreamInfo(ctx, []byte(`{}`))
	if err != nil {
		return err
	}
	if stream.identity() != source || req.StreamID != source.ID || req.Sequence > stream.State.Last {
		return ErrHistoricalMailCoordinates
	}
	floor, err := c.RequestHistoricalMailboxFloor(ctx, HistoricalMailFloorRequest{StreamID: req.StreamID, SessionID: req.SessionID, Last: stream.State.Last})
	if err != nil {
		return err
	}
	if !floor.Covers(subject, req.Sequence) {
		return fmt.Errorf("%w: the mailbox floor of %s does not select the original", ErrHistoricalMailFloorRefused, req.SessionID)
	}
	if floor.AckFloor < req.Sequence {
		return ErrHistoricalMailOriginalPending
	}
	return nil
}

func (c *Client) historicalMailQuarantine(ctx context.Context, req ControllerHistoricalMailRequest, copy HistoricalMailCopy) (quarantined, settled bool) {
	floor, err := c.historicalMailCopyFloor(ctx, req, copy)
	if err != nil || floor.Responder != "" {
		return false, false
	}
	return c.judgeHistoricalMailFloor(ctx, req, copy, floor, false)
}

func (c *Client) historicalMailCopyFloor(ctx context.Context, req ControllerHistoricalMailRequest, copy HistoricalMailCopy) (HistoricalMailboxFloor, error) {
	stream, err := c.readHistoricalMailStreamInfo(ctx, []byte(`{}`))
	if err != nil || stream.identity() != copy.Stream || req.StreamID != copy.Stream.ID || req.Sequence < stream.State.First || req.Sequence > stream.State.Last {
		return HistoricalMailboxFloor{}, ErrHistoricalMailCoordinates
	}
	floor, err := c.RequestHistoricalMailboxFloor(ctx, HistoricalMailFloorRequest{StreamID: req.StreamID, SessionID: req.SessionID, Last: stream.State.Last})
	if err != nil {
		c.log().Warn("historical Dispatch mail custody could not read the mailbox floor", "session", req.SessionID, "sequence", req.Sequence, "error", err)
		return HistoricalMailboxFloor{}, err
	}
	return floor, nil
}

func (c *Client) judgeHistoricalMailFloor(ctx context.Context, req ControllerHistoricalMailRequest, copy HistoricalMailCopy, floor HistoricalMailboxFloor, operator bool) (pending, settled bool) {
	if !floor.Covers(copy.Stored.Subject, copy.Stored.Sequence) {
		return false, false
	}
	if err := c.CheckHistoricalMailStream(ctx, copy.Stream); err != nil {
		return false, false
	}
	relay := !operator && req.hasRelayDelivery()
	if relay && (req.ConsumerSequence == 0 || req.ConsumerDeliveries == 0 || req.ConsumerDeliveries > req.ConsumerSequence ||
		req.ConsumerName == "" || req.ConsumerName != floor.Name ||
		req.ConsumerCreatedAt == nil || floor.Created == nil || !req.ConsumerCreatedAt.Equal(*floor.Created)) {
		return false, false
	}
	if floor.AckFloor >= copy.Stored.Sequence {
		return false, true
	}
	if floor.Source != "consumer" || floor.Delivered == nil || floor.Created == nil || floor.Created.After(copy.Stored.Time) {
		return false, false
	}
	if floor.Delivered.Stream < copy.Stored.Sequence {
		return !relay && floor.Pending > 0, false
	}
	if floor.RawAckFloor == nil || floor.AckPending <= 0 || floor.Delivered.Consumer <= floor.RawAckFloor.Consumer {
		return false, false
	}
	if relay {
		if req.ConsumerSequence <= floor.RawAckFloor.Consumer || req.ConsumerSequence > floor.Delivered.Consumer {
			return false, false
		}
		if req.ConsumerDeliveries > 1 {
			return true, false
		}
	}
	if uint64(floor.AckPending) != floor.Delivered.Consumer-floor.RawAckFloor.Consumer {
		return false, false
	}
	if operator {
		return true, false
	}
	if !relay {
		return false, false
	}
	return (req.ConsumerSequence == floor.Delivered.Consumer) == (copy.Stored.Sequence == floor.Delivered.Stream), false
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
