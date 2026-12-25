package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	hashedPrefix = "t-"
	hashedBytes  = 6
	placeNameMax = 26
)

func TaskSlug(id string) string {
	if claim.IsTaskSlug(id) && !hashShaped(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return hashedPrefix + hex.EncodeToString(sum[:hashedBytes])
}

// PlaceSlug names a placement by the whole place key Dispatch binds it to, which is unique to that
// placement and holds characters no branch or directory takes. The hash of the whole key tells two
// placements of one task id apart; the readable part before it is for a person who reads a branch
// or a working copy.
func PlaceSlug(placeKey string) string {
	sum := sha256.Sum256([]byte(placeKey))
	hashed := hex.EncodeToString(sum[:hashedBytes])
	if name := placeName(placeKey); name != "" {
		return name + "-" + hashed
	}
	return hashed
}

func placeName(placeKey string) string {
	var name strings.Builder
	name.Grow(len(placeKey))
	hyphen := false
	for _, r := range strings.ToLower(placeKey) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if hyphen && name.Len() > 0 {
				name.WriteByte('-')
			}
			hyphen = false
			name.WriteRune(r)
			continue
		}
		hyphen = true
	}
	cut := name.String()
	if len(cut) > placeNameMax {
		cut = cut[:placeNameMax]
	}
	return strings.Trim(cut, "-")
}

func hashShaped(slug string) bool {
	digits, ok := strings.CutPrefix(slug, hashedPrefix)
	return ok && len(digits) == 2*hashedBytes && strings.Trim(digits, "0123456789abcdef") == ""
}
