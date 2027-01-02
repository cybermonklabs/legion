package bus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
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
