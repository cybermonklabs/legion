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

// IsUpdateAskKey recognizes only this claim's ask, including a listener-forwarded copy, in the form
// UpdateAskKey writes, whatever count of refusals AfterRefusals put after it, and in the form of a
// release before it, legion-update-ask:<token>:<row>, which an ask in flight across that upgrade
// still names and which carries no refusals.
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
