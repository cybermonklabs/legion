package accesslog

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// An attachment whose handler aborts after its first byte (a store that fails mid-stream) is
// observed as the 5xx its line logs, timed to that first byte, and never as a 2xx; an event stream
// keeps the class it was observed under at its first byte, since it is observed as that byte is
// sent and holds its connection for as long as its reader stays.
func TestAStreamAbortedAfterItsFirstByteIsClassedByItsKind(t *testing.T) {
	t.Parallel()
	t.Run("an attachment is a 5xx", func(t *testing.T) {
		rig := newObservedRig()
		func() {
			defer func() { _ = recover() }()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/f", nil), "/f", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Disposition", `attachment; filename="notes.bin"`)
				rig.clock.Advance(15 * time.Millisecond)
				_, _ = w.Write([]byte("first bytes"))
				rig.clock.Advance(time.Second)
				panic(http.ErrAbortHandler)
			})
		}()
		requireObserved(t, rig.registry, http.MethodGet, "/f", "5xx", 0.015)
		if _, found := requestSeries(t, rig.registry, http.MethodGet, "/f", "2xx"); found {
			t.Fatalf("the download cut after its first byte was observed under 2xx:\n%s", rig.registry.Text(RequestDurationMetric))
		}
	})
	t.Run("an event stream keeps its first byte's class", func(t *testing.T) {
		rig := newObservedRig()
		func() {
			defer func() { _ = recover() }()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/s", nil), "/s", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(10 * time.Millisecond)
				_ = http.NewResponseController(w).Flush()
				rig.clock.Advance(time.Minute)
				panic(http.ErrAbortHandler)
			})
		}()
		requireObserved(t, rig.registry, http.MethodGet, "/s", "2xx", 0.01)
		if _, found := requestSeries(t, rig.registry, http.MethodGet, "/s", "5xx"); found {
			t.Fatalf("the event stream observed at its first flush was observed again:\n%s", rig.registry.Text(RequestDurationMetric))
		}
	})
}
