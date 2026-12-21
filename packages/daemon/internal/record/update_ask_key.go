package record

import (
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const updateAskKeyPrefix = "legion-update-ask:"

// UpdateAskKey identifies one update ask after the outbox row has been retired.
// A listener may prefix a forwarded key, but it keeps this claim and row suffix.
func UpdateAskKey(token claim.Token, row int64) string {
	return updateAskKeyPrefix + string(token) + ":" + strconv.FormatInt(row, 10)
}

// NoticeRowOfKey reads the original sender key of a notice report. A key rewritten by a listener
// names no row here: the report carries the original key separately.
func NoticeRowOfKey(key string) (int64, bool) {
	if row, ok := ParseOutboxKey(key); ok {
		return row, true
	}
	rest, found := strings.CutPrefix(key, updateAskKeyPrefix)
	cut := strings.LastIndexByte(rest, ':')
	if !found || cut <= 0 {
		return 0, false
	}
	row, err := strconv.ParseInt(rest[cut+1:], 10, 64)
	if err != nil || row <= 0 || UpdateAskKey(claim.Token(rest[:cut]), row) != key {
		return 0, false
	}
	return row, true
}

// IsUpdateAskKey recognizes only this claim's ask, including a listener-forwarded copy.
func IsUpdateAskKey(token claim.Token, key string) bool {
	if token == "" {
		return false
	}
	_, number, found := strings.Cut(key, updateAskKeyPrefix+string(token)+":")
	if !found {
		return false
	}
	row, err := strconv.ParseInt(number, 10, 64)
	return err == nil && row > 0
}
