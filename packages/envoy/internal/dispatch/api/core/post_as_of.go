package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

func DeletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return deletedAt != nil && deletedAt.After(cut.Time())
}
