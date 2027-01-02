package bus

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const sessionWakeOutcomePrefix = DirectSendReceiptPrefix + "handled.wake_outcome."

// SessionWakeOutcomeSubject names the one record a daemon's original outbox key may decide.
func SessionWakeOutcomeSubject(delivery listenerwire.SessionWakeDelivery) string {
	return fmt.Sprintf("%s%x.v1.0.0.0", sessionWakeOutcomePrefix, sha256.Sum256([]byte(delivery.Sender+"\x00"+delivery.Key)))
}

type storedSessionWake struct {
	Digest  [32]byte                      `json:"digest"`
	Session string                        `json:"session"`
	Guard   listenerwire.SessionWakeGuard `json:"guard"`
	State   string                        `json:"state"`
	EventID string                        `json:"event_id,omitempty"`
}

// SessionWakeStream checks the operator's fence on the live stream before an outcome operation.
func (c *Client) SessionWakeStream(ctx context.Context, fence, subject string) error {
	if fence == "" || c == nil {
		return fmt.Errorf("the listener has no session wake writer fence")
	}
	conn := c.Connection()
	if conn == nil {
		return fmt.Errorf("the session wake stream has no connection")
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	stream, err := js.Stream(ctx, Stream)
	if err != nil {
		return err
	}
	info := stream.CachedInfo()
	if info.Created.UTC().Format(time.RFC3339Nano) != fence || !info.Config.AllowAtomicPublish ||
		info.Config.Storage != jetstream.FileStorage || info.Config.PersistMode == jetstream.AsyncPersistMode {
		return fmt.Errorf("the notification stream is not the fenced file stream with atomic publish")
	}
	for _, pattern := range info.Config.Subjects {
		if SubjectContains(pattern, subject) {
			return nil
		}
	}
	return fmt.Errorf("the fenced stream does not retain %s", subject)
}

// ReadSessionWake reads the leader's last outcome and verifies its binding to the original delivery.
func (c *Client) ReadSessionWake(ctx context.Context, delivery listenerwire.SessionWakeDelivery, digest [32]byte, stream string) (listenerwire.SessionWakeResponse, error) {
	msg, err := c.LastStoredMessage(ctx, SessionWakeOutcomeSubject(delivery))
	if err != nil {
		return listenerwire.SessionWakeResponse{}, err
	}
	var stored storedSessionWake
	if err := json.Unmarshal(msg.Data, &stored); err != nil {
		return listenerwire.SessionWakeResponse{}, err
	}
	if stored.Digest != digest || stored.Session != delivery.Session || stored.Guard.Stream != stream || msg.Sequence == 0 {
		return listenerwire.SessionWakeResponse{}, fmt.Errorf("stored session wake does not match its delivery or stream")
	}
	switch stored.State {
	case listenerwire.WakeOpen:
		if stored.Guard.Sequence != 0 || stored.EventID != "" {
			return listenerwire.SessionWakeResponse{}, fmt.Errorf("invalid open session wake")
		}
		stored.Guard.Sequence = msg.Sequence
	case listenerwire.WakeOriginal, listenerwire.WakeFallback:
		if stored.Guard.Sequence == 0 || stored.Guard.Sequence >= msg.Sequence || (stored.EventID != "") != (stored.State == listenerwire.WakeOriginal) {
			return listenerwire.SessionWakeResponse{}, fmt.Errorf("invalid terminal session wake")
		}
	default:
		return listenerwire.SessionWakeResponse{}, fmt.Errorf("unknown session wake outcome %q", stored.State)
	}
	return listenerwire.SessionWakeResponse{DeliveryDigest: stored.Digest, Guard: stored.Guard, State: stored.State, EventID: stored.EventID}, nil
}

// WriteSessionWake appends the outcome only at its open record. The original event and its outcome
// are one server batch, so a rejected terminal append stores no event on the session's inbox.
func (c *Client) WriteSessionWake(ctx context.Context, delivery listenerwire.SessionWakeDelivery, outcome listenerwire.SessionWakeResponse, item *contracts.Envelope) error {
	data, err := json.Marshal(storedSessionWake{Digest: outcome.DeliveryDigest, Session: delivery.Session, Guard: outcome.Guard, State: outcome.State, EventID: outcome.EventID})
	if err != nil {
		return err
	}
	end := nats.NewMsg(SessionWakeOutcomeSubject(delivery))
	end.Data = data
	end.Header = expectLastSubjectSequence(outcome.Guard.Sequence)
	end.Header.Set(nats.ExpectedStreamHdr, Stream)
	if item != nil {
		if err := c.stageSessionWake(ctx, *item, end); err != nil {
			return err
		}
	}
	_, err = c.sendStoredWithin(ctx, end)
	return err
}

func (c *Client) stageSessionWake(ctx context.Context, item contracts.Envelope, end *nats.Msg) error {
	const (
		batchID     = "Nats-Batch-Id"
		batchSeq    = "Nats-Batch-Sequence"
		batchCommit = "Nats-Batch-Commit"
	)
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	msg := nats.NewMsg(item.Topic)
	msg.Data = data
	msg.Header.Set(batchID, item.EventID)
	msg.Header.Set(batchSeq, "1")
	msg.Header.Set(nats.ExpectedStreamHdr, Stream)
	if err := c.checkSend(msg); err != nil {
		return err
	}
	if err := c.connForRequest(ctx); err != nil {
		return err
	}
	conn := c.Connection()
	if conn == nil {
		return fmt.Errorf("the session wake has no connection")
	}
	if err := conn.PublishMsg(msg); err != nil {
		return err
	}
	end.Header.Set(batchID, item.EventID)
	end.Header.Set(batchSeq, "2")
	end.Header.Set(batchCommit, "1")
	return conn.FlushWithContext(ctx)
}
