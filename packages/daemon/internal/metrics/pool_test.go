package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPoolAcquireRecordsDuration(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.PoolAcquire(2 * time.Second)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "\n"+`legion_db_pool_acquire_seconds_sum{project="TEST"} 2`+"\n") {
		t.Fatal("pool acquire duration is absent")
	}
}
