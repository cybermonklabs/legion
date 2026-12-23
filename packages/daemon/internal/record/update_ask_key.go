package record

import (
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const updateAskKeyPrefix = "legion-update-ask:"

func UpdateAskKey(token claim.Token, row int64, createdAt time.Time) string {
	return updateAskKeyPrefix + string(token) + ":" + rowAt(row, createdAt)
}

func IsUpdateAskKey(token claim.Token, key string) bool {
	if token == "" {
		return false
	}
	base, refusals := cutRefusals(key)
	_, rest, found := strings.Cut(base, updateAskKeyPrefix+string(token)+":")
	if !found {
		return false
	}
	_, createdAt, ok := parseRowAt(rest)
	return ok && (refusals == 0 || !createdAt.IsZero())
}
