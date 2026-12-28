package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const (
	hashedPrefix = "t-"
	hashedBytes  = 6
)

func TaskSlug(id string) string {
	if claim.IsTaskSlug(id) && !hashShaped(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return hashedPrefix + hex.EncodeToString(sum[:hashedBytes])
}

func hashShaped(slug string) bool {
	digits, ok := strings.CutPrefix(slug, hashedPrefix)
	return ok && len(digits) == 2*hashedBytes && strings.Trim(digits, "0123456789abcdef") == ""
}
