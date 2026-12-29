package config

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const (
	StallCallGrace     = 5 * time.Minute
	StallCallBound     = time.Hour
	StallCallBoundLong = 4 * time.Hour
	StallStep          = 2 * time.Minute
)

const StallDeclaredDeadlineCap = time.Hour

func StallCallBoundFor(role claim.Role) time.Duration {
	if role == claim.RoleImplementer || role == claim.RoleReviewer {
		return StallCallBoundLong
	}
	return StallCallBound
}
