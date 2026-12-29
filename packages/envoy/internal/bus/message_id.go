package bus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const storageIDPrefix = "envoy.storage.v1."

func (c *Client) storageID(kind, subject, logical string) string {
	if logical == "" || c.messageIDKey == nil {
		return logical
	}
	if kind == "envelope" {
		if role, _, kept := ParseKeptRoleSubject(subject); kept {
			subject = KeptRoleSubject(role)
		}
	}
	data, _ := json.Marshal([3]string{kind, subject, logical})
	mac := hmac.New(sha256.New, c.messageIDKey.key[:])
	_, _ = mac.Write(data)
	var digest [sha256.Size]byte
	out := mac.Sum(digest[:0])
	return storageIDPrefix + hex.EncodeToString(out)
}

func canonicalStorageID(id string) bool {
	digest, ok := strings.CutPrefix(id, storageIDPrefix)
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
