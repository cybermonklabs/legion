package hubcompare

import (
	"testing"
	"time"
)

func TestPairComparison(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		left, right []State
		want        bool
	}{
		{"equal", []State{{First: 1, Last: 10, Messages: 8}}, []State{{First: 1, Last: 10, Messages: 8}}, true},
		{"empty", []State{{First: 11, Last: 10}}, []State{{First: 11, Last: 10}}, true},
		{"busy rewrites", []State{{First: 1, Last: 100, Messages: 80}, {First: 2, Last: 105, Messages: 82}}, []State{{First: 2, Last: 103, Messages: 82}, {First: 1, Last: 104, Messages: 80}}, true},
		{"same ends hide hole", []State{{First: 1, Last: 100, Messages: 80}, {First: 2, Last: 105, Messages: 82}}, []State{{First: 1, Last: 100, Messages: 79}, {First: 1, Last: 104, Messages: 83}}, false},
		{"disjoint gap", []State{{First: 1, Last: 100, Messages: 80}, {First: 2, Last: 105, Messages: 82}}, []State{{First: 2, Last: 103, Messages: 70}, {First: 1, Last: 104, Messages: 72}}, false},
		{"age limited front cleanup", []State{{First: 1, Last: 100, Messages: 100, MaxAge: time.Hour}, {First: 2, Last: 102, Messages: 101, MaxAge: time.Hour}}, []State{{First: 2, Last: 101, Messages: 100, MaxAge: time.Hour}, {First: 1, Last: 101, Messages: 101, MaxAge: time.Hour}}, true},
		{"age limited interior hole", []State{{First: 1, Last: 100, Messages: 80, MaxAge: time.Hour}, {First: 2, Last: 105, Messages: 82, MaxAge: time.Hour}}, []State{{First: 2, Last: 103, Messages: 82, MaxAge: time.Hour}, {First: 2, Last: 104, Messages: 80, MaxAge: time.Hour}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pair Pair
			var passed bool
			for i := range tc.left {
				var err error
				passed, err = pair.Observe(at.Add(time.Duration(i)*time.Minute), tc.left[i], tc.right[i])
				if err != nil {
					t.Fatal(err)
				}
				if i == 0 && len(tc.left) > 1 && passed {
					t.Fatal("unequal reading passed before a minute")
				}
			}
			if passed != tc.want {
				t.Fatalf("passed = %v, want %v", passed, tc.want)
			}
		})
	}
}

func TestPairRejectsUnreadableState(t *testing.T) {
	t.Parallel()
	for _, state := range []State{{First: 10, Last: 2, Messages: 1}, {First: 1, Last: 2, Messages: 3}, {First: 0, Last: 2, Messages: 1}, {First: 1, Last: 1, Messages: 1, Unreadable: "lost block"}} {
		var pair Pair
		if passed, err := pair.Observe(time.Now(), state, state); err == nil || passed {
			t.Fatalf("unreadable state passed: %+v, %v", state, err)
		}
	}
}

func TestComparisonAtLeastAllowsLowerReference(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "KV_store"}
	for _, tc := range []struct {
		name                 string
		candidate, reference State
		want                 bool
	}{
		{"lower damaged reference", State{First: 1, Last: 20, Messages: 18}, State{First: 3, Last: 10, Messages: 7}, true},
		{"candidate count behind", State{First: 1, Last: 20, Messages: 7}, State{First: 3, Last: 10, Messages: 8}, false},
		{"candidate first behind", State{First: 3, Last: 20, Messages: 18}, State{First: 1, Last: 10, Messages: 8}, false},
		{"unreadable reference", State{First: 1, Last: 20, Messages: 18}, State{Unreadable: "lost block"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := Reading{Server: "n0", Start: at, Stores: map[Store]State{store: tc.candidate}}
			reference := Reading{Server: "n2", Start: at, Stores: map[Store]State{store: tc.reference}}
			var comparison Comparison
			if unmet := comparison.ObserveAtLeast(at, candidate, reference); len(unmet) == 0 {
				t.Fatal("unequal reading passed before one minute")
			}
			unmet := comparison.ObserveAtLeast(at.Add(time.Minute), candidate, reference)
			if (len(unmet) == 0) != tc.want {
				t.Fatalf("directional comparison = %v, want pass %v", unmet, tc.want)
			}
			if len(unmet) != 0 && unmet[0].Store != store {
				t.Fatalf("unmet store not named: %v", unmet)
			}
		})
	}
}

func TestComparisonAtLeastUsesObservedRangesAndRestartFence(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "KV_store"}
	candidate := Reading{Server: "n0", Start: at, Stores: map[Store]State{store: {First: 2, Last: 20, Messages: 8}}}
	reference := Reading{Server: "n2", Start: at, Stores: map[Store]State{store: {First: 1, Last: 20, Messages: 10}}}
	var comparison Comparison
	if unmet := comparison.ObserveAtLeast(at, candidate, reference); len(unmet) == 0 {
		t.Fatal("unequal reading passed before one minute")
	}
	candidate.Stores[store] = State{First: 1, Last: 20, Messages: 11}
	if unmet := comparison.ObserveAtLeast(at.Add(time.Minute), candidate, reference); len(unmet) != 0 {
		t.Fatalf("observed count and first ranges did not pass: %v", unmet)
	}
	candidate.Stores[store] = State{First: 3, Last: 20, Messages: 7}
	reference.Start = at.Add(time.Second)
	if unmet := comparison.ObserveAtLeast(at.Add(2*time.Minute), candidate, reference); len(unmet) != 0 {
		t.Fatalf("damaged reference restart canceled a pass: %v", unmet)
	}
	candidate.Start = at.Add(time.Second)
	if unmet := comparison.ObserveAtLeast(at.Add(3*time.Minute), candidate, reference); len(unmet) != 1 {
		t.Fatalf("candidate restart retained a pass: %v", unmet)
	}
	comparison.Reset()
	candidate.Stores[store] = reference.Stores[store]
	if unmet := comparison.ObserveAtLeast(at, candidate, reference); len(unmet) != 0 {
		t.Fatalf("exact reading did not pass immediately: %v", unmet)
	}
	delete(reference.Stores, store)
	if unmet := comparison.ObserveAtLeast(at.Add(time.Second), candidate, reference); len(unmet) != 1 {
		t.Fatalf("missing reference store retained a pass: %v", unmet)
	}
	whole := State{First: 1, Last: 20, Messages: 10, Group: "S-1"}
	candidate.Stores[store], reference.Stores[store] = whole, whole
	if unmet := comparison.ObserveAtLeast(at.Add(2*time.Second), candidate, reference); len(unmet) != 0 {
		t.Fatalf("equal figures did not pass: %v", unmet)
	}
	candidate.Stores[store] = State{First: 3, Last: 21, Messages: 7, Group: "S-2"}
	reference.Stores[store] = State{First: 1, Last: 21, Messages: 11, Group: "S-2"}
	if unmet := comparison.ObserveAtLeast(at.Add(3*time.Second), candidate, reference); len(unmet) != 1 {
		t.Fatalf("a store that was made again retained a pass: %v", unmet)
	}
}

func TestComparisonAtLeastBeginsAnewOnceALastSequenceWentBack(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "KV_store"}
	inventory := func(server string, start time.Time, last uint64) Reading {
		return Reading{Server: server, Start: start, Stores: map[Store]State{store: {First: 1, Last: last, Messages: last}}}
	}
	for _, tc := range []struct {
		name                 string
		candidate, reference uint64
		restarted            time.Duration
		want                 bool
	}{
		{"neither", 20, 21, 0, true},
		{"the candidate's", 19, 21, 0, false},
		{"the reference's", 21, 19, 0, false},
		{"the reference's in a restart", 21, 19, time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var comparison Comparison
			if unmet := comparison.ObserveAtLeast(at, inventory("n0", at, 20), inventory("n2", at, 20)); len(unmet) != 0 {
				t.Fatalf("equal figures did not pass: %v", unmet)
			}
			unmet := comparison.ObserveAtLeast(at.Add(5*time.Second), inventory("n0", at, tc.candidate), inventory("n2", at.Add(tc.restarted), tc.reference))
			if (len(unmet) == 0) != tc.want {
				t.Fatalf("unmet = %v, want the pass kept: %v", unmet, tc.want)
			}
		})
	}
}

func TestPairContradictionInvalidatesRangePass(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var pair Pair
	left := State{First: 1, Last: 100, Messages: 80}
	right := State{First: 2, Last: 103, Messages: 82}
	if passed, err := pair.Observe(at, left, right); err != nil || passed {
		t.Fatalf("initial unequal figures: passed=%v err=%v", passed, err)
	}
	left = State{First: 2, Last: 105, Messages: 82}
	right = State{First: 1, Last: 104, Messages: 80}
	if passed, err := pair.Observe(at.Add(time.Minute), left, right); err != nil || !passed {
		t.Fatalf("overlapping ranges did not pass: passed=%v err=%v", passed, err)
	}
	right = State{First: 2, Last: 105, Messages: 81}
	if passed, err := pair.Observe(at.Add(65*time.Second), left, right); err != nil || passed {
		t.Fatalf("same-ends count contradiction retained admission: passed=%v err=%v", passed, err)
	}
}

func TestComparisonAtLeastUsesOnlyTheLastMinute(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "BUSY"}
	var comparison Comparison
	for second := 0; second <= 240; second += 5 {
		candidate := Reading{Server: "n0", Start: at, Stores: map[Store]State{store: {First: 1, Last: uint64(1000 + second), Messages: uint64(900 + second)}}}
		reference := Reading{Server: "n2", Start: at, Stores: map[Store]State{store: {First: 1, Last: uint64(1000 + second), Messages: uint64(1000 + second)}}}
		if unmet := comparison.ObserveAtLeast(at.Add(time.Duration(second)*time.Second), candidate, reference); len(unmet) != 1 {
			t.Fatalf("permanent 100-message deficit passed at %ds: %v", second, unmet)
		}
	}
	caughtUp := Reading{Server: "n0", Start: at, Stores: map[Store]State{store: {First: 1, Last: 1245, Messages: 1200}}}
	reference := Reading{Server: "n2", Start: at, Stores: map[Store]State{store: {First: 1, Last: 1245, Messages: 1245}}}
	if unmet := comparison.ObserveAtLeast(at.Add(245*time.Second), caughtUp, reference); len(unmet) != 0 {
		t.Fatalf("candidate caught up within the trailing minute did not pass: %v", unmet)
	}
}

func TestPairKeepsCheckingAgeHoleAfterRangePass(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var pair Pair
	left := State{First: 1, Last: 100, Messages: 80, MaxAge: time.Hour}
	right := State{First: 2, Last: 103, Messages: 82, MaxAge: time.Hour}
	if passed, err := pair.Observe(at, left, right); err != nil || passed {
		t.Fatalf("initial unequal figures: passed=%v err=%v", passed, err)
	}
	left = State{First: 2, Last: 105, Messages: 82, MaxAge: time.Hour}
	right = State{First: 1, Last: 104, Messages: 80, MaxAge: time.Hour}
	if passed, err := pair.Observe(at.Add(time.Minute), left, right); err != nil || !passed {
		t.Fatalf("overlapping ranges did not pass: passed=%v err=%v", passed, err)
	}
	right = State{First: 2, Last: 106, Messages: 80, MaxAge: time.Hour}
	if passed, err := pair.Observe(at.Add(65*time.Second), left, right); err != nil || passed {
		t.Fatalf("closer ends exposing an age-limited hole retained admission: passed=%v err=%v", passed, err)
	}
}

func TestPairKeepsAHoleForTheStoreThatOneServerNames(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		hole, between [2]string
		want          bool
	}{
		{"each server names the new store once", [2]string{"S-2", ""}, [2]string{"", "S-2"}, true},
		{"one names the new store, then the other the old one", [2]string{"S-2", ""}, [2]string{"", "S-1"}, true},
		{"one names the old store, then the other the new one", [2]string{"", "S-1"}, [2]string{"S-2", ""}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pair Pair
			var passed bool
			for _, r := range []struct {
				second  int
				groups  [2]string
				figures [4]uint64
			}{
				{0, [2]string{"S-1", "S-1"}, [4]uint64{10, 10, 10, 10}},
				{5, tc.hole, [4]uint64{10, 10, 10, 9}},
				{10, tc.between, [4]uint64{11, 11, 12, 11}},
				{15, [2]string{"S-2", "S-2"}, [4]uint64{11, 11, 12, 11}},
				{75, [2]string{"S-2", "S-2"}, [4]uint64{13, 12, 14, 12}},
			} {
				left := State{First: 1, Last: r.figures[0], Messages: r.figures[1], Group: r.groups[0]}
				right := State{First: 1, Last: r.figures[2], Messages: r.figures[3], Group: r.groups[1]}
				var err error
				passed, err = pair.Observe(at.Add(time.Duration(r.second)*time.Second), left, right)
				if refused := r.groups[0] != r.groups[1]; (err != nil) != refused || refused && passed {
					t.Fatalf("at %ds with groups %q: passed=%v err=%v", r.second, r.groups, passed, err)
				}
			}
			if passed == tc.want {
				t.Fatalf("a minute of the new store gave passed=%v, want its hole kept: %v", passed, tc.want)
			}
		})
	}
}

func TestPairJudgesTheLastMinute(t *testing.T) {
	t.Parallel()
	type reading struct {
		second      int
		left, right State
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	whole, hole, headless := State{First: 1, Last: 200, Messages: 100}, State{First: 1, Last: 200, Messages: 80}, State{First: 21, Last: 200, Messages: 80}
	full := func(last uint64) State { return State{First: 1, Last: last, Messages: last} }
	aged := func(first, last, messages uint64) State {
		return State{First: first, Last: last, Messages: messages, MaxAge: time.Hour}
	}
	busy := func(second int, ahead, missing, churn uint64) reading {
		n := uint64(second) * 50
		return reading{
			second,
			State{First: 1 + n + ahead, Last: 200 + n + ahead, Messages: 100 + churn},
			State{First: 1 + n, Last: 200 + n, Messages: 100 + churn - missing},
		}
	}
	for _, tc := range []struct {
		name     string
		readings []reading
		want     bool
	}{
		{"a hole since it was whole", []reading{{0, whole, whole}, {170, whole, hole}}, false},
		{"without its oldest messages since it was whole", []reading{{0, whole, whole}, {1, whole, headless}, {61, whole, headless}}, false},
		{"a hole that began after equal readings", []reading{busy(0, 0, 0, 0), busy(30, 0, 0, 9), busy(35, 5, 20, 0), busy(65, 5, 20, 9), busy(95, 5, 20, 0)}, false},
		{"a small hole that began after equal readings, in a store that changes nothing else", []reading{busy(0, 0, 0, 0), busy(1, 5, 4, 0), busy(31, 5, 4, 0), busy(61, 5, 4, 0)}, false},
		{"a hole at equal ends more than a minute ago", []reading{busy(0, 0, 10, 0), busy(5, 1, 0, 0), busy(65, 1, 0, 0)}, false},
		{"a hole at equal ends before an equal reading", []reading{busy(0, 0, 10, 0), busy(5, 0, 0, 3), busy(10, 1, 0, 0), busy(70, 1, 0, 0)}, true},
		{"a hole at the closest ends more than a minute ago", []reading{
			{0, aged(1, 100, 90), aged(2, 100, 85)}, {5, aged(1, 110, 95), aged(4, 110, 93)}, {65, aged(5, 120, 97), aged(3, 122, 98)},
		}, true},
		{"the first of two equally close readings shows a hole", []reading{{0, aged(1, 100, 80), aged(2, 101, 84)}, {60, aged(2, 103, 84), aged(1, 102, 83)}}, true},
		{"the last of two equally close readings shows a hole", []reading{{0, aged(1, 100, 80), aged(2, 101, 81)}, {60, aged(2, 103, 84), aged(1, 102, 80)}}, true},
		{"both last sequences went back since both were equal", []reading{{0, full(10), full(10)}, {5, full(3), full(1)}}, false},
		{"the first server's last sequence went back since both were equal", []reading{{0, full(10), full(10)}, {5, full(3), full(11)}}, false},
		{"the second server's last sequence went back since both were equal", []reading{{0, full(10), full(10)}, {5, full(11), full(1)}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pair Pair
			var passed bool
			for _, r := range tc.readings {
				var err error
				if passed, err = pair.Observe(at.Add(time.Duration(r.second)*time.Second), r.left, r.right); err != nil {
					t.Fatal(err)
				}
			}
			if passed != tc.want {
				t.Fatalf("the last minute's readings gave passed=%v, want %v", passed, tc.want)
			}
		})
	}
}
