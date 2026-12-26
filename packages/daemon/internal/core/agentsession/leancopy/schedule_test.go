package leancopy_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// A saved schedule reads back as the start state and the events it was written from, for every
// event type and for start states with open turns, calls and compactions, so the schedules the
// simulation saves compare the events its driver fed.
func TestScheduleRoundTrip(t *testing.T) {
	for seed := uint64(1); seed <= 200; seed++ {
		r := generate(seeded(seed), 80)
		half := len(r.events) / 2
		start := r.start
		for _, e := range r.events[:half] {
			start, _ = agentsession.Step(start, e)
		}
		for _, want := range []run{r, {start: start, events: r.events[half:]}} {
			text := leancopy.FormatSchedule(want.start, want.events)
			gotStart, gotEvents, err := leancopy.ParseSchedule(text)
			if err != nil {
				t.Fatalf("seed %d: %v\n%s", seed, err, text)
			}
			if !bytes.Equal(agentsession.EncodeState(gotStart), agentsession.EncodeState(want.start)) {
				t.Fatalf("seed %d: the start state reads back as %+v, want %+v", seed, gotStart, want.start)
			}
			if !reflect.DeepEqual(gotEvents, want.events) {
				t.Fatalf("seed %d: the events read back as\n%+v\nwant\n%+v\n%s", seed, gotEvents, want.events, text)
			}
		}
	}
}
