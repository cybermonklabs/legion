package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const updateAskKeyPrefix = "legion-update-ask:"

func UpdateAskKey(token claim.Token, row int64, createdAt time.Time) string {
	return updateAskKeyPrefix + string(token) + ":" + rowAt(row, createdAt)
}
