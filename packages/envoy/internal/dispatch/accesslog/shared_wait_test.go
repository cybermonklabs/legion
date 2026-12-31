package accesslog

import (
	"context"
	"testing"
	"time"
)

func TestARequestTakesThePartOfASharedReadsWaitThatItSatThrough(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name         string
		read         func(*SharedWait)
		joined, left time.Duration
		later, want  time.Duration
	}{
		{"the request that began the read", func(w *SharedWait) { w.Begin(at); w.End(at.Add(800*ms), true) }, -ms, 900 * ms, 3 * time.Second, 800 * ms},
		{"one that joined it", func(w *SharedWait) { w.Begin(at); w.End(at.Add(800*ms), true) }, 300 * ms, 900 * ms, 3 * time.Second, 500 * ms},
		{"one that joined once the read had its connection", func(w *SharedWait) { w.Begin(at); w.End(at.Add(800*ms), true) }, 850 * ms, 900 * ms, 3 * time.Second, 0},
		{"one that left while the read waited", func(w *SharedWait) { w.Begin(at) }, 300 * ms, 700 * ms, 0, 400 * ms},
		{"a read that got no connection", func(w *SharedWait) { w.Begin(at); w.End(at.Add(800*ms), false) }, 300 * ms, 900 * ms, 0, 500 * ms},
		{"a read with a second statement", func(w *SharedWait) {
			w.Begin(at)
			w.End(at.Add(10*ms), true)
			w.Begin(at.Add(20 * ms))
			w.End(at.Add(2*time.Second), true)
		}, -ms, 3 * time.Second, 0, 10 * ms},
		{"a read that asked for no connection", func(*SharedWait) {}, 0, 900 * ms, 3 * time.Second, 3 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var rec recorder
			ctx := context.WithValue(t.Context(), callerKey{}, &rec)
			running, wait := ShareWait(ctx)
			row.read(SharedWaitOf(running))
			JoinWait(ctx, at.Add(row.joined), at.Add(row.left), wait)
			if row.later > 0 {
				began := at.Add(row.left)
				TimingOf(ctx).EndFirstWait(began, began.Add(row.later), true)
			}
			if got := time.Duration(rec.timing.firstWait.Load()); got != row.want {
				t.Errorf("the first wait is %v, want %v", got, row.want)
			}
		})
	}
}

func TestASharedReadInsideAnotherPassesItsWaitOn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	outer, outerWait := ShareWait(t.Context())
	inner, innerWait := ShareWait(context.Background())
	SharedWaitOf(inner).Begin(at)
	SharedWaitOf(inner).End(at.Add(time.Second), true)
	JoinWait(outer, at.Add(200*time.Millisecond), at.Add(2*time.Second), innerWait)
	var rec recorder
	JoinWait(context.WithValue(t.Context(), callerKey{}, &rec), at, at.Add(2*time.Second), outerWait)
	if got := time.Duration(rec.timing.firstWait.Load()); got != 800*time.Millisecond {
		t.Errorf("the first wait is %v, want the 800ms that the outer read waited on the inner one's connection", got)
	}
}
