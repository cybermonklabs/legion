package bus

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const storageIDPrefix = "envoy.storage.v1."

const messageStorageKind = "envelope"

type physicalMessageID string

func (c *Client) storageID(kind, logical string) physicalMessageID {
	if logical == "" || c.messageIDKey == nil {
		return physicalMessageID(logical)
	}
	data, _ := json.Marshal([2]string{kind, logical})
	mac := hmac.New(sha256.New, c.messageIDKey.key[:])
	_, _ = mac.Write(data)
	var digest [sha256.Size]byte
	out := mac.Sum(digest[:0])
	return physicalMessageID(storageIDPrefix + hex.EncodeToString(out))
}

// KeyedMessageID reports whether a stored message id is a keyed one, which tells a reader nothing of its logical id.
func KeyedMessageID(msgID string) bool {
	digest, ok := strings.CutPrefix(msgID, storageIDPrefix)
	if !ok || len(digest) != sha256.Size*2 {
		return false
	}
	for i := range len(digest) {
		b := digest[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

// PublishOwnNotice stores a notice that the caller itself wrote.
// A notice id with a random nonce stays as it is on every subject, so the notice lane and a session's agent subject hold one copy between them.
// Any other id is stored as PublishStoredAs stores it.
// The write carries the condition that WithLastOn put on ctx.
func (c *Client) PublishOwnNotice(ctx context.Context, subject string, notice contracts.Envelope, msgID string) error {
	if form, _, random := native.ParseLaneMessageID(msgID); !random || form != native.LaneMessageIDNoticeKept {
		_, err := c.publishStoredAck(ctx, subject, notice, msgID, nil, withLastOn(ctx, nil), nil)
		return err
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return subjectNotDeployed(subject)
	}
	_, err := c.publishStoredEnvelopeAs(ctx, subject, notice, physicalMessageID(msgID), withLastOn(ctx, nil), nil, 0)
	return err
}
