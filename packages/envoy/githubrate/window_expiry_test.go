package githubrate

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// The route memory is bounded: a new route that would take it past routeMemory clears it, so the
// routes it held name no window until an answer names one again, and a route it holds already
// moves to its new window without clearing anything.
func TestTheRouteMemoryClearsAtItsBound(t *testing.T) {
	counter := NewCounter()
	reset := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	route := func(i int) string { return fmt.Sprintf("GET /route/%d", i) }
	counter.mu.Lock()
	for i := range routeMemory {
		counter.noteRoute(routeKey{installation: "7", route: route(i)}, routeWindow{resource: Core, reset: reset})
	}
	counter.noteRoute(routeKey{installation: "7", route: route(0)}, routeWindow{resource: Core, reset: reset.Add(time.Hour)})
	counter.mu.Unlock()
	if _, moved, ok := counter.LastWindow("7", route(0)); !ok || !moved.Equal(reset.Add(time.Hour)) {
		t.Fatalf("a held route's new window = %s (%t), want %s", moved, ok, reset.Add(time.Hour))
	}
	if _, _, ok := counter.LastWindow("7", route(routeMemory-1)); !ok {
		t.Fatalf("a held route's move cleared the memory, want the %d routes it holds kept", routeMemory)
	}
	counter.mu.Lock()
	counter.noteRoute(routeKey{installation: "7", route: route(routeMemory)}, routeWindow{resource: Core, reset: reset})
	held := len(counter.routes)
	counter.mu.Unlock()
	if held != 1 {
		t.Fatalf("the route memory holds %d routes after a new route past its bound of %d, want 1", held, routeMemory)
	}
	if _, _, ok := counter.LastWindow("7", route(0)); ok {
		t.Fatalf("a route the memory held before it was cleared still names a window")
	}
	if _, _, ok := counter.LastWindow("7", route(routeMemory)); !ok {
		t.Fatalf("the route that cleared the memory names no window")
	}
}

// Idle answers across three hours leave at most the live hour's calls in the own counts.
func TestIdleAnswersCannotKeepWindowAliveAcrossHours(t *testing.T) {
	start := time.Date(2026, 11, 30, 14, 35, 25, 0, time.UTC)
	server, path := newWindowServer(t)
	counter := NewCounter()
	now := start.Add(10 * time.Second)
	counter.now = func() time.Time { return now }
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport("", nil)}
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
	core, _ := counter.Own("101")
	held, err := counter.Observe("101", Core, Bucket{Used: 1, Limit: 15000, Reset: start.Add(4 * time.Hour)})
	t.Logf("at %s: own %v; held %+v err %v", now.Format(time.TimeOnly), core, held, err)
	if core["anomaly"] > 15 {
		t.Errorf("own counts hold %d anomaly calls made over %s: no window ended at a real reset", core["anomaly"], now.Sub(start).Round(time.Minute))
	}
}
