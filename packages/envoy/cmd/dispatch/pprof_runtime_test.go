package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

// TestTheProfilerPublishesTheGoRuntimesWaitsAndCollections: /debug/vars on the profiler serves
// go_runtime, the Go runtime's counts of how long goroutines waited to run and of what the
// collector took, as JSON that a reader can difference between two moments: each histogram has
// an upper bound for each of its counts, and none is infinite.
func TestTheProfilerPublishesTheGoRuntimesWaitsAndCollections(t *testing.T) {
	t.Parallel()
	runtime.GC()
	recorder := httptest.NewRecorder()
	pprofHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/debug/vars", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /debug/vars = %d", recorder.Code)
	}
	var vars struct {
		GoRuntime map[string]goRuntimeFigure `json:"go_runtime"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &vars); err != nil {
		t.Fatalf("decode /debug/vars: %v: %.300s", err, recorder.Body.String())
	}
	for _, name := range goRuntimeFigures {
		if _, ok := vars.GoRuntime[name]; !ok {
			t.Errorf("go_runtime holds no %s", name)
		}
	}
	waits := vars.GoRuntime["/sched/latencies:seconds"]
	var counted uint64
	for _, n := range waits.Counts {
		counted += n
	}
	if len(waits.Counts) == 0 || len(waits.Upper) != len(waits.Counts) || counted == 0 {
		t.Errorf("the goroutines' waits = %d counts, %d bounds, %d waits counted; want a bound for each count and the waits of this test's goroutines",
			len(waits.Counts), len(waits.Upper), counted)
	}
	if cycles := vars.GoRuntime["/gc/cycles/total:gc-cycles"].Value; cycles < 1 {
		t.Errorf("go_runtime counts %v collections after one ran", cycles)
	}
}
