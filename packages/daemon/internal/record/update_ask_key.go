package record

import (
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// UpdateAskKey identifies one update ask after the outbox row has been retired.
// A listener may prefix a forwarded key, but it keeps this claim and row suffix.
func UpdateAskKey(token claim.Token, row int64) string {
	return "legion-update-ask:" + string(token) + ":" + strconv.FormatInt(row, 10)
}

// IsUpdateAskKey recognizes only this claim's ask, including a listener-forwarded copy.
func IsUpdateAskKey(token claim.Token, key string) bool {
	if token == "" {
		return false
	}
	_, number, found := strings.Cut(key, "legion-update-ask:"+string(token)+":")
	if !found {
		return false
	}
	row, err := strconv.ParseInt(number, 10, 64)
	return err == nil && row > 0
}
