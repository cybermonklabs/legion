package main

import "testing"

func TestCheckpointFindsExpiredUncoveredRange(t *testing.T) {
	first, last, advance := checkpointDecision(0, 11, 10, false)
	if first != 1 || last != 10 || advance != 10 {
		t.Fatalf("gap = %d..%d, advance=%d, want 1..10 and 10", first, last, advance)
	}
}

func TestCheckpointDoesNotReportCoveredExpiry(t *testing.T) {
	first, last, advance := checkpointDecision(10, 11, 10, true)
	if first != 0 || last != 0 || advance != 10 {
		t.Fatalf("gap = %d..%d, advance=%d, want no gap and 10", first, last, advance)
	}
}

func TestCheckpointDoesNotCoverPendingEvents(t *testing.T) {
	first, last, advance := checkpointDecision(5, 1, 20, false)
	if first != 0 || last != 0 || advance != 5 {
		t.Fatalf("gap = %d..%d, advance=%d, want no gap and 5", first, last, advance)
	}
}
