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

// LockWaitStarted records time at the acquisition call. The database key is
// known only when the statement returns. A reentrant or no-row call keeps the
// portion of its own latency sampled before its last tick, at most that latency.
// Completion drops its unsampled remainder and counts no take.
func (r *Registry) LockWaitStarted(label string) func(int64, bool, lockobserve.Outcome) {
	if r == nil || r.registry == nil {
		return func(int64, bool, lockobserve.Outcome) {}
	}
	if !slices.Contains(r.families["legion_lock_wait_seconds_total"].family.Labels[0].Values, label) {
		r.refuseLabel("lock", label)
		return func(int64, bool, lockobserve.Outcome) {}
	}
	r.waitMu.Lock()
	if r.waits == nil {
		r.waits = make(map[*pendingLockWait]struct{})
	}
	wait := &pendingLockWait{label: label, accounted: time.Now()}
	r.waits[wait] = struct{}{}
	r.waitMu.Unlock()
	return func(_ int64, _ bool, outcome lockobserve.Outcome) {
		r.waitMu.Lock()
		defer r.waitMu.Unlock()
		if _, ok := r.waits[wait]; !ok {
			return
		}
		if outcome == lockobserve.Taken || outcome == lockobserve.Failed {
			r.accountLockWait(wait, time.Now())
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
