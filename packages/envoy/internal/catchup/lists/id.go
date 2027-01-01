package lists

import (
	"crypto/rand"
	"encoding/hex"
)

func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}
