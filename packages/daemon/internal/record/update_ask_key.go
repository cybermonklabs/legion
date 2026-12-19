package record

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// UpdateAskKey identifies one update ask after the outbox row has been retired: the claim, the row
// and the row's created_at, legion-update-ask:<token>:<row>:<created_at in integer microseconds
// since the epoch>, for the reason OutboxPublishKey gives. A listener may prefix a forwarded key,
// but it keeps this suffix.
func UpdateAskKey(token claim.Token, row int64, createdAt time.Time) string {
	return "legion-update-ask:" + string(token) + ":" + strconv.FormatInt(row, 10) + ":" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}

// IsUpdateAskKey recognizes only this claim's ask, including a listener-forwarded copy, in the form
// UpdateAskKey writes and in the form of a release before it, legion-update-ask:<token>:<row>, which
// an ask in flight across that upgrade still names.
func IsUpdateAskKey(token claim.Token, key string) bool {
	if token == "" {
		return false
	}
	_, rest, found := strings.Cut(key, "legion-update-ask:"+string(token)+":")
	if !found {
		return false
	}
	row, micros, timed := strings.Cut(rest, ":")
	if _, ok := keyNumber(row); !ok {
		return false
	}
	if !timed {
		return true
	}
	_, ok := keyNumber(micros)
	return ok
}
