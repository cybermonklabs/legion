package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// NoticeIdentity holds the three independently minted identifiers of a listener notice.
// A kept cursor or a handover's notice record stores it before its first publish.
type NoticeIdentity struct {
	Nonce     string `json:"nonce"`
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
}

// HandoverNoticeIdentity returns the identifiers of the notice of role's handover from previous
// to successor. The first write wins, including when its acknowledgement is lost. The record
// shares the handover lane's retention and has no role or previous field, so a listener that
// reads only TakeoverRecord ignores it.
func (c *Client) HandoverNoticeIdentity(ctx context.Context, role, previous, successor string, fresh NoticeIdentity) (NoticeIdentity, error) {
	subject := TakeoverSubjectPrefix + "notice." + role + "." + previous + "." + successor
	read := func() (NoticeIdentity, error) {
		stored, err := c.LastStoredMessage(ctx, subject)
		if err != nil {
			return NoticeIdentity{}, err
		}
		var held NoticeIdentity
		if err := json.Unmarshal(stored.Data, &held); err != nil {
			return NoticeIdentity{}, fmt.Errorf("read the handover notice record %s: %w", subject, err)
		}
		return held, nil
	}
	held, err := read()
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return held, err
	}
	body, err := json.Marshal(fresh)
	if err != nil {
		return NoticeIdentity{}, err
	}
	_, err = c.publishStoredRaw(ctx, subject, body, expectLastSubjectSequence(0))
	if err == nil {
		return fresh, nil
	}
	if IsCASConflict(err) || errors.Is(err, ErrUnacknowledged) {
		if held, readErr := read(); readErr == nil {
			return held, nil
		}
	}
	return NoticeIdentity{}, fmt.Errorf("store the handover notice record %s: %w", subject, err)
}
