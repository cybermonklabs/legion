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

func NoticeRowOfKey(key string) (int64, bool) {
	if part, found := strings.CutPrefix(key, outboxKeyPrefix); found {
		if row, _, ok := parseRowAt(part); ok {
			return row, true
		}
		split := strings.LastIndexByte(part, ':')
		if split < 0 || len(part)-split-1 != 12 {
			return 0, false
		}
		row, at, ok := parseRowAt(part[:split])
		if !ok || at.IsZero() {
			return 0, false
		}
		for i := split + 1; i < len(part); i++ {
			b := part[i]
			if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
				return 0, false
			}
		}
		return row, true
	}
	rest, found := strings.CutPrefix(key, updateAskKeyPrefix)
	token, part, split := strings.Cut(rest, ":")
	if !found || !split || token == "" {
		return 0, false
	}
	row, _, ok := parseRowAt(part)
	return row, ok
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
