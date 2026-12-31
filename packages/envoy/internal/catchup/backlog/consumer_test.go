package backlog

import (
	"slices"
	"testing"
	"time"
)

func TestFullPlayConsumerBeginsAboveRequested(t *testing.T) {
	for _, row := range []struct {
		name    string
		skips   int
		lookups bool
	}{
		{"once", 1, false},
		{"repeatedly", 1000, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, 0, 2)
			p.fits = false
			for range 30 {
				p.store(1, false)
			}
			want := slices.Clone(p.numbers[1])
			p.once[want[0]] = row.skips
			p.play(time.Minute)
			if p.got[1] != len(want) || p.place[1] != want[len(want)-1] || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Fatalf("got %d of %d through %d, losses %v, alerts %v", p.got[1], len(want), p.place[1], p.lost, p.alerts)
			}
			if len(p.starts) < 2 || p.starts[0] != want[0] || p.starts[1] != want[0] {
				t.Fatalf("after starting above %d the reader begins at %v, want another pass from %d", want[0], p.starts, want[0])
			}
			if got := p.gets != 0; got != row.lookups {
				t.Fatalf("leader lookups %d, want lookup fallback %t", p.gets, row.lookups)
			}
		})
	}
}
