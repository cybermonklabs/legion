package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInFlightLockWaitIsSampledOnce(t *testing.T) {
	now := time.Unix(0, 0)
	r := New("TEST", BuildInfo{}, testSets())
	r.now = func() time.Time { return now }
	finish := r.LockWaitStarted("apply_fact")
	now = now.Add(2 * time.Second)
	r.SampleLockWaits()
	assertLockSample(t, r, `legion_lock_wait_seconds_total{lock="apply_fact",project="TEST"} 2`)
	now = now.Add(time.Second)
	finish(true)
	finish(true)
	r.SampleLockWaits()
	assertLockSample(t, r, `legion_lock_wait_seconds_total{lock="apply_fact",project="TEST"} 3`)
	assertLockSample(t, r, `legion_lock_takes_total{lock="apply_fact",project="TEST"} 1`)
}

func TestCancelledBlockingWaitIsNotATryLockRefusal(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	finish := r.LockWaitStarted("apply_fact")
	finish(false)
	assertLockSample(t, r, `legion_lock_refusals_total{lock="apply_fact",project="TEST"} 0`)
	assertLockSample(t, r, `legion_lock_takes_total{lock="apply_fact",project="TEST"} 0`)
}

func assertLockSample(t *testing.T, r *Registry, sample string) {
	t.Helper()
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "\n"+sample+"\n") {
		t.Errorf("missing sample %q", sample)
	}
}
