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

func TestComparisonRestartsCancelPasses(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	left := Reading{Server: "n0", Start: at, Stores: map[Store]State{{Account: "$G", Name: "KV_busy"}: {First: 1, Last: 10, Messages: 8}}}
	right := Reading{Server: "n1", Start: at, Stores: map[Store]State{{Account: "$G", Name: "KV_busy"}: {First: 1, Last: 10, Messages: 8}}}
	var comparison Comparison
	if unmet := comparison.Observe(at, left, right); len(unmet) != 0 {
		t.Fatal(unmet)
	}
	right.Stores[Store{Account: "$G", Name: "KV_busy"}] = State{First: 2, Last: 11, Messages: 7}
	if unmet := comparison.Observe(at.Add(time.Second), left, right); len(unmet) != 0 {
		t.Fatalf("a pass without a restart was lost: %v", unmet)
	}
	right.Start = at.Add(time.Second)
	if unmet := comparison.Observe(at.Add(2*time.Second), left, right); len(unmet) != 1 {
		t.Fatalf("restart retained pass: %v", unmet)
	}
}

func TestComparisonNamesMissingAndUnclassifiedStores(t *testing.T) {
	t.Parallel()
	at := time.Now()
	left := Reading{Server: "n0", Start: at, Stores: map[Store]State{{Account: "$G", Name: "KV_lost"}: {First: 1, Last: 2, Messages: 2}}}
	right := Reading{Server: "n1", Start: at, Stores: map[Store]State{}}
	var comparison Comparison
	if unmet := comparison.Observe(at, left, right); len(unmet) != 1 || unmet[0].Store.Name != "KV_lost" {
		t.Fatalf("missing store not named: %v", unmet)
	}
	right.Stores[Store{Account: "$G", Name: "KV_lost"}] = State{Unreadable: "configuration missing"}
	if unmet := comparison.Observe(at.Add(time.Minute), left, right); len(unmet) != 1 {
		t.Fatalf("unclassified store passed: %v", unmet)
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

func TestPairJudgesTheLastMinute(t *testing.T) {
	t.Parallel()
	type reading struct {
		second      int
		left, right State
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	whole, hole, headless := State{First: 1, Last: 200, Messages: 100}, State{First: 1, Last: 200, Messages: 80}, State{First: 21, Last: 200, Messages: 80}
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
		{"an hour without a reading", []reading{
			{0, State{First: 1, Last: 100000, Messages: 100000}, State{First: 1, Last: 90000, Messages: 90000}},
			{3600, State{First: 1, Last: 280000, Messages: 280000}, State{First: 1, Last: 270000, Messages: 270000}},
		}, false},
		{"one of two equally close readings shows a hole", []reading{{0, aged(1, 100, 80), aged(2, 101, 84)}, {60, aged(2, 101, 84), aged(1, 100, 83)}}, true},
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

func TestComparisonRemembersHoleAcrossUnreadableReading(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "KV_store"}
	var comparison Comparison
	for _, step := range []struct {
		second      int
		left, right State
		want        int
	}{
		{0, State{First: 1, Last: 100, Messages: 80}, State{First: 1, Last: 100, Messages: 79}, 1},
		{5, State{First: 1, Last: 100, Messages: 80}, State{Unreadable: "lost block"}, 1},
		{10, State{First: 1, Last: 100, Messages: 80}, State{First: 2, Last: 103, Messages: 82}, 1},
		{70, State{First: 2, Last: 105, Messages: 82}, State{First: 1, Last: 104, Messages: 80}, 1},
		{75, State{First: 2, Last: 105, Messages: 82}, State{First: 2, Last: 105, Messages: 82}, 0},
	} {
		left := Reading{Server: "n0", Start: at, Stores: map[Store]State{store: step.left}}
		right := Reading{Server: "n1", Start: at, Stores: map[Store]State{store: step.right}}
		if unmet := comparison.Observe(at.Add(time.Duration(step.second)*time.Second), left, right); len(unmet) != step.want {
			t.Fatalf("a hole was forgotten or never settled: at %ds unmet=%v, want %d", step.second, unmet, step.want)
		}
	}
}
