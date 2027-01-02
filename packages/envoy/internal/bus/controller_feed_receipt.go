package bus

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

const ControllerFeedReceiptHeader = "Envoy-Controller-Feed-Receipt"
const ControllerFeedAcceptedReply = "controller-feed-accepted:v1"

const (
	ControllerFeedIntakePrefix       = "envoy.controller-feed.intake."
	ControllerFeedIntakeAnswerPrefix = "envoy.controller-feed.intake-answers."
	ControllerFeedIntakeQueue        = "controller-feed-intake"
	ControllerFeedSignedReplyPrefix  = "controller-feed-accepted:v2:"
)

// ControllerFeedID identifies one exact representation of a Dispatch feed.
type ControllerFeedID struct {
	Role     string
	Project  string
	EventID  int64
	IssuedAt int64
	Digest   string
}

// ControllerFeedOf recognizes the original Dispatch feed or its payload manifest.
func ControllerFeedOf(item contracts.Envelope) (ControllerFeedID, bool) {
	if item.Source != "dispatch" || item.SourceSession != "" {
		return ControllerFeedID{}, false
	}
	id, err := strconv.ParseInt(item.SourceEventID, 10, 64)
	if err != nil || id <= 0 || item.IssuedAt <= 0 || item.SourceEventID != strconv.FormatInt(id, 10) || item.EventID != "dispatch-"+item.SourceEventID {
		return ControllerFeedID{}, false
	}
	var event struct {
		ID      int64  `json:"id"`
		Type    string `json:"type"`
		Project string `json:"project"`
		Actor   struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
		Payload struct {
			Project string `json:"project"`
			Parts   *struct {
				SourceSHA256 string `json:"source_sha256"`
			} `json:"parts"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(item.Payload), &event) != nil || event.ID != id || event.Type != "controller.feed" ||
		event.Actor.Kind != "system" || event.Actor.ID != "controller-feed" || event.Project != event.Payload.Project ||
		(event.Payload.Parts != nil && !controllerFeedDigestValid(event.Payload.Parts.SourceSHA256)) {
		return ControllerFeedID{}, false
	}
	role := contracts.ControllerRoleToken(strings.ToLower(event.Project))
	topic, _ := contracts.CanonicalTopic(item.Topic)
	if _, ok := ControllerNoticeLane(role); !ok || topic != contracts.RoleSubject(contracts.RoleProject(role), role) ||
		event.Project != contracts.RoleProject(role) {
		return ControllerFeedID{}, false
	}
	return ControllerFeedID{Role: role, Project: event.Project, EventID: id, IssuedAt: item.IssuedAt,
		Digest: contracts.ControllerFeedPayloadDigest(item.Payload)}, true
}

func controllerFeedDigestValid(digest string) bool {
	if len(digest) != 64 || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

// ControllerFeedReceiptIDs returns a feed's exact receipt key and the key for its canonical manifest.
func ControllerFeedReceiptIDs(item contracts.Envelope) []ControllerFeedID {
	id, ok := ControllerFeedOf(item)
	if !ok {
		return nil
	}
	ids := []ControllerFeedID{id}
	if manifest, _, err := contracts.DispatchControllerFeedManifest(item); err == nil {
		if split, valid := ControllerFeedOf(manifest); valid && split != id {
			ids = append(ids, split)
		}
	}
	return ids
}

func AcceptedControllerFeed(ctx context.Context, reader interface {
	ReadControllerFeedReceipt(context.Context, ControllerFeedID) (ControllerFeedReceipt, time.Time, error)
}, ids []ControllerFeedID) (time.Time, error) {
	for _, id := range ids {
		_, accepted, err := reader.ReadControllerFeedReceipt(ctx, id)
		if err != nil || !accepted.IsZero() {
			return accepted, err
		}
	}
	return time.Time{}, nil
}

func (id ControllerFeedID) receiptSubject() string {
	return topology.ControllerFeedReceiptPrefix + id.Role + "." + strconv.FormatInt(id.EventID, 10) + "." + strconv.FormatInt(id.IssuedAt, 10) + "." + id.Digest
}

// ControllerFeedReceipt names the exact recipient and broker delivery that accepted a feed.
type ControllerFeedReceipt struct {
	Recipient string `json:"recipient"`
	StreamID  string `json:"stream_id"`
	Sequence  uint64 `json:"sequence"`
}

// ReadControllerFeedReceipt reads the receipt from the stream's leader, returning a zero time when the leader finds no receipt.
func (c *Client) ReadControllerFeedReceipt(ctx context.Context, id ControllerFeedID) (ControllerFeedReceipt, time.Time, error) {
	var receipt ControllerFeedReceipt
	subject := id.receiptSubject()
	stored, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.RawStreamMsg, error) {
		return c.JS().GetLastMsg(topology.ControllerFeedReceiptsStream, subject, nats.Context(ctx))
	})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return receipt, time.Time{}, nil
	}
	if err != nil {
		return receipt, time.Time{}, err
	}
	if stored.Subject != subject || stored.Time.IsZero() || json.Unmarshal(stored.Data, &receipt) != nil ||
		receipt.Recipient == "" || !ConcreteSubject(contracts.LegacyAgentSubject(receipt.Recipient)) ||
		strings.Contains(receipt.Recipient, ".") || receipt.StreamID == "" || receipt.Sequence == 0 {
		return ControllerFeedReceipt{}, time.Time{}, fmt.Errorf("invalid controller feed receipt on %s", subject)
	}
	return receipt, stored.Time, nil
}

// ErrControllerFeedReceiptsFull reports that the receipt store refused a new receipt at its byte or
// message limit (DiscardNew): no retry stores it until the store has room again.
var ErrControllerFeedReceiptsFull = errors.New("stream " + topology.ControllerFeedReceiptsStream + " is full")

const maxMsgsExceeded = "maximum messages exceeded"

// StoreControllerFeedReceipt records the first acceptance, keeping it when the relay retries the write.
// A write the store refuses at its byte or message limit answers ErrControllerFeedReceiptsFull, with
// the server's answer (error 10077) kept inside. With no receipt store, the error carries the
// server's nats.ErrStreamNotFound from the read that follows the failed write.
func (c *Client) StoreControllerFeedReceipt(ctx context.Context, id ControllerFeedID, receipt ControllerFeedReceipt) error {
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = c.JS().Publish(id.receiptSubject(), body, nats.Context(ctx), nats.ExpectStream(topology.ControllerFeedReceiptsStream), nats.ExpectLastSequencePerSubject(0))
	if err == nil {
		return nil
	}
	_, recorded, readErr := c.ReadControllerFeedReceipt(ctx, id)
	if readErr == nil && !recorded.IsZero() {
		return nil
	}
	if errors.Is(readErr, nats.ErrStreamNotFound) {
		return fmt.Errorf("%w: %w", readErr, err)
	}
	var refusal *nats.APIError
	if errors.As(err, &refusal) && refusal.ErrorCode == jsStreamStoreFailed &&
		(refusal.Description == maxBytesExceeded || refusal.Description == maxMsgsExceeded) {
		return fmt.Errorf("%w: %w", ErrControllerFeedReceiptsFull, err)
	}
	return err
}
