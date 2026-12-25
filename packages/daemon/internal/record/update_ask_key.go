package record

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const updateAskKeyPrefix = listenerwire.UpdateAskKeyPrefix

func UpdateAskKey(token claim.Token, row int64, createdAt time.Time) string {
	return updateAskKeyPrefix + string(token) + ":" + rowAt(row, createdAt)
}

func IsUpdateAskKey(token claim.Token, key string) bool {
	if token == "" {
		return false
	}
	_, rest, found := strings.Cut(key, updateAskKeyPrefix+string(token)+":")
	if !found {
		return false
	}
	_, _, ok := parseRowAt(rest)
	return ok
}
