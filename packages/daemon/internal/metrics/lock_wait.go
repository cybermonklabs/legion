package metrics

import (
	"slices"
	"time"
)

type pendingLockWait struct {
	label     string
	accounted time.Time
}

// LockWaitStarted records time at the acquisition call. The database key is
// known only when the statement returns: a reentrant take can therefore add
// time already sampled if the statement itself exceeds a sampler interval.
// Its completion drops the unsampled remainder and never counts a second take.
func (r *Registry) LockWaitStarted(label string) func(int64, bool, bool) {
	if r == nil || r.registry == nil {
		return func(int64, bool, bool) {}
	}
	if !slices.Contains(r.families["legion_lock_wait_seconds_total"].family.Labels[0].Values, label) {
		r.refuseLabel("lock", label)
		return func(int64, bool, bool) {}
	}
	r.waitMu.Lock()
	if r.waits == nil {
		r.waits = make(map[*pendingLockWait]struct{})
	}
	wait := &pendingLockWait{label: label, accounted: time.Now()}
	r.waits[wait] = struct{}{}
	r.waitMu.Unlock()
	return func(_ int64, _ bool, took bool) {
		r.waitMu.Lock()
		defer r.waitMu.Unlock()
		if _, ok := r.waits[wait]; !ok {
			return
		}
		if took {
			r.accountLockWait(wait, time.Now())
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
