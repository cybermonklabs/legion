package bus

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// These subjects are covered by the existing kept-role grant. Their three tokens after
// KeptRoleSubjectPrefix make them neither role lanes nor expiry notices, including on old listeners.
const KeptAnswerForwardSubject = KeptRoleSubjectPrefix + "answer.forward.notice"

const keptAnswerLookupSubject = KeptRoleSubjectPrefix + "answer.forward.lookup"

// KeptAnswerForward is written before the corresponding send may start. The notice names the
// exact storage ID used by that send. Dispatch still has to find the forward on the named
// session's subject, even if the listener never received the acknowledgement.
type KeptAnswerForward struct {
	Role          string `json:"role"`
	Session       string `json:"session"`
	SourceEventID string `json:"source_event_id"`
	EnvelopeID    string `json:"envelope_id"`
	DedupeKey     string `json:"dedupe_key"`
	KeptSequence  uint64 `json:"kept_sequence"`
	KeepAttempt   int    `json:"keep_attempt"`
	ForwardKey    string `json:"forward_key"`
	ForwardID     string `json:"forward_id"`
}

func IsKeptAnswer(item contracts.Envelope) bool {
	if ClassifyKeptCopy(item) != KeptCopyOutbox || !NamesDispatchEvent(item.SourceEventID) {
		return false
	}
	var event struct {
		Type string `json:"type"`
	}
	return json.Unmarshal([]byte(item.Payload), &event) == nil && event.Type == "ask.answered"
}

// KeptAnswerNotice names the kept frame. The sender adds the identity of the forward it will make.
func KeptAnswerNotice(stored StoredMessage, item contracts.Envelope, role, session string) *KeptAnswerForward {
	if stored.Sequence == 0 || !IsKeptAnswer(item) {
		return nil
	}
	attempt, _, _ := ValidatedKeptAttempt(stored, item, role)
	return &KeptAnswerForward{
		Role: role, Session: session, SourceEventID: item.SourceEventID, EnvelopeID: item.EventID,
		DedupeKey: cmp.Or(stored.Keep.Key, item.DedupeKey), KeptSequence: stored.Sequence, KeepAttempt: attempt,
	}
}

func (c *Client) PublishKeptAnswerForward(ctx context.Context, notice KeptAnswerForward, msgID string) error {
	msg, err := c.keptAnswerForwardMessage(notice, string(c.storageID(messageStorageKind, msgID)))
	if err != nil {
		return err
	}
	_, err = c.publishStoredRaw(ctx, msg.Subject, msg.Data, msg.Header)
	return err
}

func (c *Client) keptAnswerForwardMessage(notice KeptAnswerForward, forwardID string) (*nats.Msg, error) {
	notice.ForwardID = forwardID
	data, err := json.Marshal(notice)
	if err != nil {
		return nil, err
	}
	// A fresh notice covers each try, even when it uses a message ID from a much older try.
	return &nats.Msg{
		Subject: KeptAnswerForwardSubject, Data: data,
		Header: msgIDHeader(c.storageID("kept-answer-forward", uuid.NewString())),
	}, nil
}

func (w *window) storeKeptAnswerForward(ctx context.Context, notice KeptAnswerForward, forwardID string) error {
	msg, err := w.client.keptAnswerForwardMessage(notice, forwardID)
	if err != nil {
		return err
	}
	msg.Header.Set(nats.ExpectedStreamHdr, Stream)
	if err := w.client.lineFits(msg, asyncReply); err != nil {
		return err
	}
	if err := w.pinFitting(msg, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	answer := w.stored(w.writeMessage(msg))
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) ReadKeptAnswerForward(ctx context.Context, notice KeptAnswerForward) (StoredMessage, error) {
	seq, found, err := c.storedUnderID(ctx, keptAnswerLookupSubject, physicalMessageID(notice.ForwardID))
	if err != nil {
		return StoredMessage{}, err
	}
	if !found {
		return StoredMessage{}, nats.ErrMsgNotFound
	}
	return c.StoredCopyAt(ctx, seq, contracts.LegacyAgentSubject(notice.Session), native.DispatchAgentPrefix+"*."+notice.Session)
}

func (rp *ReplyPath) ReadKeptAnswerForward(ctx context.Context, notice KeptAnswerForward) (StoredMessage, error) {
	return rp.client.ReadKeptAnswerForward(ctx, notice)
}
