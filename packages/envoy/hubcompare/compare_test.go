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
	right.Stores[Store{Account: "$G", Name: "KV_busy"}] = State{First: 1, Last: 10, Messages: 7}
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
