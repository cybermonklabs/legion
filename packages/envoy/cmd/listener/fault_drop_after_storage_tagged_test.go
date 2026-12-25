//go:build envoyharnessdrop

package main

import "testing"

func setStoredDiscardEvery(t *testing.T, every uint64) {
	t.Helper()
	harnessStoredDiscards.mu.Lock()
	previousEvery, previousSeen, previousDecisions := harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions
	harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions = every, 0, nil
	harnessStoredDiscards.mu.Unlock()
	t.Cleanup(func() {
		harnessStoredDiscards.mu.Lock()
		defer harnessStoredDiscards.mu.Unlock()
		harnessStoredDiscards.every, harnessStoredDiscards.seen, harnessStoredDiscards.decisions = previousEvery, previousSeen, previousDecisions
	})
}

func TestStoredDeliveryDiscardRejectsInvalidBuildPeriods(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "0", "-1", "+1", "1.5", " 100", "abc", "18446744073709551616"} {
		t.Run(value, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("build period %q was accepted, want startup to fail", value)
				}
			}()
			parseHarnessDropEvery(value)
		})
	}
	for _, value := range []string{"1", "3", "100", "18446744073709551615"} {
		t.Run(value, func(t *testing.T) {
			if got := parseHarnessDropEvery(value); got == 0 {
				t.Fatalf("build period %q parsed to zero", value)
			}
		})
	}
}
