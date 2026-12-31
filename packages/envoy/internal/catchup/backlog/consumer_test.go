package backlog

import (
	"cmp"
	"math"
	"slices"
	"testing"
	"time"
)

func TestFullPlayConsumerBeginsAboveRequested(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		skips   int
		jump    fullPlayJump
		ways    int
		lookups bool
	}{
		{"once", 1, fullPlayJump{}, 2, false},
		{"repeatedly", 1000, fullPlayJump{}, 2, true},
		{"in_the_middle", 0, fullPlayJump{at: 15, by: 10, left: 1}, 2, false},
		{"to_the_end", 0, fullPlayJump{at: 15, by: 1 << 40, left: 1}, 1, false},
		{"in_the_middle_as_the_delivery_number_shows", 0, fullPlayJump{at: 15, by: 10, left: 1, shows: true}, 1, false},
		{"at_each_try_as_the_delivery_number_shows", 0, fullPlayJump{at: 15, by: 10, left: math.MaxInt, shows: true}, 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newFullPlay(t, 0, 2)
			p.fits = false
			for range 30 {
				p.store(1, false)
			}
			want := slices.Clone(p.numbers[1])
			p.once[want[0]], p.jump = row.skips, row.jump
			p.play(time.Minute)
			if p.got[1] != len(want) || p.place[1] != want[len(want)-1] || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Fatalf("got %d of %d through %d, losses %v, alerts %v", p.got[1], len(want), p.place[1], p.lost, p.alerts)
			}
			jumped := cmp.Or(row.jump.at, want[0])
			if len(p.starts) < row.ways || row.ways == 1 && len(p.starts) != 1 || p.starts[0] != want[0] || p.starts[row.ways-1] > jumped {
				t.Fatalf("after going on above %d the reader begins at %v, want %d ways up with the last from %d or below", jumped, p.starts, row.ways, jumped)
			}
			if got := p.gets != 0; got != row.lookups {
				t.Fatalf("leader lookups %d, want lookup fallback %t", p.gets, row.lookups)
			}
		})
	}
}

func TestAStretchEndsAtACopyWhoseDeliveryNumberDoesNotFit(t *testing.T) {
	t.Parallel()
	var f Feed
	takes := func(number, delivery uint64, want bool) {
		t.Helper()
		if got := f.Takes(number, delivery); got != want {
			t.Fatalf("copy %d with the delivery number %d is taken: %t, want %t", number, delivery, got, want)
		}
	}
	begins := func(from uint64, want bool) {
		t.Helper()
		if got := f.Begins(from, from+99, 100); got != want {
			t.Fatalf("a stretch from %d resets the consumer: %t, want %t", from, got, want)
		}
	}
	ends := func(want uint64, wantAgain bool) {
		t.Helper()
		if through, again := f.Ends(1000); through != want || again != wantAgain {
			t.Fatalf("the stretch ends at %d, again %t, want %d and %t", through, again, want, wantAgain)
		}
	}
	begins(10, true)
	takes(12, 1, true)
	takes(40, 2, true)
	takes(41, 4, false)
	takes(42, 3, false)
	ends(40, true)
	begins(41, true)
	takes(41, 1, true)
	takes(140, 2, true)
	ends(140, false)
	begins(141, false)
	takes(141, 1, false)
	ends(140, true)
	begins(141, true)
	takes(140, 1, false)
	ends(140, true)
	begins(141, true)
	f.Fails()
	begins(141, true)
}

func TestAPlaceEndsFiveStretchesInARowAtMost(t *testing.T) {
	t.Parallel()
	var f Feed
	try := func(from uint64, want bool) {
		t.Helper()
		f.Begins(from, from+99, 100)
		if got := f.Takes(from+5, 7); got != want {
			t.Fatalf("a copy that does not fit is taken: %t, want %t", got, want)
		}
	}
	for range EndsAtMost {
		try(10, false)
	}
	try(10, true)
	if !f.Takes(20, 30) {
		t.Fatal("the rest of the stretch is not taken whatever its numbers are")
	}
	for range EndsAtMost {
		try(21, false)
	}
	try(300, false)
	try(21, false)
}
