package record

import (
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const updateAskKeyPrefix = "legion-update-ask:"

// UpdateAskKey identifies one update ask after the outbox row has been retired: the claim, the row
// and the row's created_at, legion-update-ask:<token>:<row>:<created_at in integer microseconds
// since the epoch>, for the reason OutboxPublishKey gives. A listener may prefix a forwarded key,
// but it keeps this suffix.
func UpdateAskKey(token claim.Token, row int64, createdAt time.Time) string {
	return updateAskKeyPrefix + string(token) + ":" + rowAt(row, createdAt)
}

// NoticeRowOfKey reads the row of an original publication key, dated or undated. It does not
// accept a forwarded key: the report carries the original key separately.
func NoticeRowOfKey(key string) (int64, bool) {
	if row, _, ok := ParseOutboxKey(key); ok {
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

// IsUpdateAskKey recognizes only this claim's ask, including a listener-forwarded copy, in the form
// UpdateAskKey writes and in the form of a release before it, legion-update-ask:<token>:<row>, which
// an ask in flight across that upgrade still names.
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
