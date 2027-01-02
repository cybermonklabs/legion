package hook

import (
	"context"
	"time"
)

const psTimeout = 1000 * time.Millisecond

type processIdentity struct {
	PID     int
	Started string
}

func (r *Run) processIdentity(ctx context.Context, pid int) (processIdentity, error) {
	return processIdentity{PID: pid}, nil
}

func (r *Run) hasProcessEnded(ctx context.Context, id processIdentity) bool { return false }
