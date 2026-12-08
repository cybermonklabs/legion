package githubrate

import (
	"net/http"
	"testing"
	"time"
)

// Idle answers across three hours leave at most the live hour's calls in the own counts.
func TestIdleAnswersCannotKeepWindowAliveAcrossHours(t *testing.T) {
	start := time.Date(2026, 11, 30, 14, 35, 25, 0, time.UTC)
	server, path := newWindowServer(t)
	counter := NewCounter()
	now := start.Add(10 * time.Second)
	counter.now = func() time.Time { return now }
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport(nil)}
	server.set(start.Add(time.Hour), 1)
	call(t, client, path, "Bearer ghs_first", "api")
	for step := 1; step <= 45; step++ { // 3 hours
		counter.Register("ghs_first", "101") // re-registered, as each hourly token mint does
		now = start.Add(time.Duration(step) * 4 * time.Minute)
		server.set(now.Add(time.Hour-time.Second), 0)
		call(t, client, path, "Bearer ghs_first", "anomaly")
		now = now.Add(time.Second)
		hour := now.Sub(start) / time.Hour
		server.set(start.Add((hour+1)*time.Hour), 100*step)
		call(t, client, path, "Bearer ghs_first", "api")
	}
	core, _ := counter.OwnCounts("101")
	held, err := counter.Observe("101", Core, Bucket{Used: 1, Limit: 15000, Reset: start.Add(4 * time.Hour)})
	t.Logf("at %s: own %v; held %+v err %v", now.Format(time.TimeOnly), core.Own, held, err)
	if core.Own["anomaly"] > 15 {
		t.Errorf("own counts hold %d anomaly calls made over %s: no window ended at a real reset", core.Own["anomaly"], now.Sub(start).Round(time.Minute))
	}
}
