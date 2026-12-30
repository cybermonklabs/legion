package lists

import (
	"crypto/rand"
	"encoding/hex"
)

// newID is a name of 32 lowercase hexadecimal digits, for a writing or a gap.
func newID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand never returns an error: it ends the program instead.
	return hex.EncodeToString(id[:])
}
