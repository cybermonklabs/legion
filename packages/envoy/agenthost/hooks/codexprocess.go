package hooks

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

const psTimeout = 1000 * time.Millisecond

const psLaterTimeout = time.Hour

type processIdentity struct {
	PID     int
	Started string
}

func (r *Invocation) processIdentity(ctx context.Context, pid int) (processIdentity, error) {
	started, failure := r.ProcessStarted(ctx, pid, psTimeout)
	if started == "" {
		if failure == "" {
			failure = "no start was read"
		}
		return processIdentity{}, errors.New("process " + strconv.Itoa(pid) + " cannot be named: " + failure)
	}
	return processIdentity{PID: pid, Started: started}, nil
}

func (r *Invocation) hasProcessEnded(ctx context.Context, id processIdentity) bool {
	if !ProcessExists(id.PID) {
		return true
	}
	state, ok := r.ProcState(id.PID)
	if !ok {
		if out, failure := r.PsNow(ctx, "stat", id.PID, psLaterTimeout); failure == "" {
			state, ok = out, true
		}
	}
	if ok && (strings.HasPrefix(state, "X") || strings.HasPrefix(state, "Z")) {
		return true
	}
	now, _ := r.ProcessStarted(ctx, id.PID, psLaterTimeout)
	return now != "" && now != id.Started
}
