package dispatchwire

import (
	"crypto/sha256"

	"github.com/google/uuid"
)

// DaemonAskVersion is reserved for an issue daemon's verified, unanchored asks.
const DaemonAskVersion = 8

// KeyedDaemonAskID is the ID Dispatch assigns to a daemon's keyed ask.
// Legion must know it before sending the request: the answer can reach the
// daemon before the response to its write does.
func KeyedDaemonAskID(issue, key string) uuid.UUID {
	sum := sha256.Sum256([]byte("dispatch:daemon-ask\x00" + issue + "\x00" + key))
	id := uuid.UUID(sum[:16])
	id[6] = id[6]&0x0f | DaemonAskVersion<<4
	id[8] = id[8]&0x3f | 0x80
	return id
}
