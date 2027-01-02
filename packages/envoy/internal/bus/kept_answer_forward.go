package bus

import (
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

func (c *Client) PublishKeptAnswerForward(ctx context.Context, notice KeptAnswerForward, msgID string) error {
	notice.ForwardID = string(c.storageID(messageStorageKind, msgID))
	data, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	// A fresh notice covers each try, even when it uses a message ID from a much older try.
	_, err = c.publishStoredRaw(ctx, KeptAnswerForwardSubject, data, msgIDHeader(c.storageID("kept-answer-forward", uuid.NewString())))
	return err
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
