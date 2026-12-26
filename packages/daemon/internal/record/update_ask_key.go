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
	_, ok := CanonicalUpdateAskKey(token, key)
	return ok
}

func CanonicalUpdateAskKey(token claim.Token, key string) (string, bool) {
	if token == "" {
		return "", false
	}
	key = strings.TrimPrefix(key, "envoy.role.forward.")
	rest, found := strings.CutPrefix(key, updateAskKeyPrefix+string(token)+":")
	if !found {
		return "", false
	}
	if _, _, ok := parseRowAt(rest); !ok {
		return "", false
	}
	return key, true
}
