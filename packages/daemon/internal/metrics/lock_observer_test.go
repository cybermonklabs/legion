package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLockObserverCountsRefusalsWithoutWait(t *testing.T) {
	r := New("TEST", BuildInfo{Version: "dev", Commit: "unknown"}, testSets())
	o := r.LockObserver()
	o.LockWaited("tree", 2*time.Second, true)
	o.LockHeld("tree", 3*time.Second)
	o.LockWaited("project", 4*time.Second, false)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, sample := range []string{
		`legion_lock_wait_seconds_total{lock="tree",project="TEST"} 2`,
		`legion_lock_hold_seconds_total{lock="tree",project="TEST"} 3`,
		`legion_lock_takes_total{lock="tree",project="TEST"} 1`,
		`legion_lock_refusals_total{lock="project",project="TEST"} 1`,
		`legion_lock_wait_seconds_total{lock="project",project="TEST"} 0`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing sample %q", sample)
		}
	}
}
