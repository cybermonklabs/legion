package metrics

import (
	"slices"
	"time"
)

type pendingWait struct {
	label     string
	accounted time.Time
}

// LockWaitStarted begins a blocking acquisition. Its completion function must
// run once the acquisition succeeds or fails. Sampling and completion share a
// lock so each interval contributes to the counter exactly once.
func (r *Registry) LockWaitStarted(label string) func(bool) {
	if r == nil || r.registry == nil {
		return func(bool) {}
	}
	if !slices.Contains(r.families["legion_lock_wait_seconds_total"].family.Labels[0].Values, label) {
		return func(bool) {}
	}
	r.waitMu.Lock()
	w := &pendingWait{label: label, accounted: r.now()}
	r.waits[w] = struct{}{}
	r.waitMu.Unlock()
	return func(took bool) {
		r.waitMu.Lock()
		defer r.waitMu.Unlock()
		if _, ok := r.waits[w]; !ok {
			return
		}
		r.accountWait(w, r.now())
		delete(r.waits, w)
		if took {
			r.families["legion_lock_takes_total"].counter.WithLabelValues(label).Inc()
		}
	}
}

// SampleLockWaits accounts the elapsed portion of each still-blocked wait.
func (r *Registry) SampleLockWaits() {
	if r == nil || r.registry == nil {
		return
	}
	r.waitMu.Lock()
	defer r.waitMu.Unlock()
	now := r.now()
	for w := range r.waits {
		r.accountWait(w, now)
	}
}

func (r *Registry) accountWait(w *pendingWait, now time.Time) {
	if elapsed := now.Sub(w.accounted); elapsed > 0 {
		r.families["legion_lock_wait_seconds_total"].counter.WithLabelValues(w.label).Add(elapsed.Seconds())
		w.accounted = now
	}
}
