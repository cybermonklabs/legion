package eventkit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func DeletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return deletedAt != nil && deletedAt.After(cut.Time())
}
