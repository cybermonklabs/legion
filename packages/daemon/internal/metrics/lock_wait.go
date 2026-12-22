package metrics

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

type pendingLockWait struct {
	label     string
	accounted time.Time
}

// LockWaitStarted records a blocking call until it takes the lock, fails, or
// returns without a new take. Sampling retains only elapsed time on that call.
func (r *Registry) LockWaitStarted(label string, start time.Time) func(time.Time, lockobserve.Outcome) {
	if r == nil || r.registry == nil {
		return nil
	}
	if !slices.Contains(r.families["legion_lock_wait_seconds_total"].family.Labels[0].Values, label) {
		r.refuseLabel("lock", label)
		return nil
	}
	r.waitMu.Lock()
	if r.waits == nil {
		r.waits = make(map[*pendingLockWait]struct{})
	}
	wait := &pendingLockWait{label: label, accounted: start}
	r.waits[wait] = struct{}{}
	r.waitMu.Unlock()
	return func(now time.Time, outcome lockobserve.Outcome) {
		r.waitMu.Lock()
		defer r.waitMu.Unlock()
		if _, ok := r.waits[wait]; !ok {
			return
		}
		if outcome == lockobserve.Taken || outcome == lockobserve.Failed {
			r.accountLockWait(wait, now)
		}
		if outcome == lockobserve.Taken {
			r.families["legion_lock_takes_total"].counter.WithLabelValues(label).Inc()
		}
		delete(r.waits, wait)
	}
}

// SampleLockWaits adds each in-flight wait since its previous sample.
func (r *Registry) SampleLockWaits() {
	if r == nil || r.registry == nil {
		return
	}
	r.waitMu.Lock()
	defer r.waitMu.Unlock()
	now := time.Now()
	for wait := range r.waits {
		r.accountLockWait(wait, now)
	}
}

func (r *Registry) accountLockWait(wait *pendingLockWait, now time.Time) {
	if elapsed := now.Sub(wait.accounted); elapsed > 0 {
		r.families["legion_lock_wait_seconds_total"].counter.WithLabelValues(wait.label).Add(elapsed.Seconds())
		wait.accounted = now
	}
}
