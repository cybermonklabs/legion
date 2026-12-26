//go:build catchupload

package loadrun

import (
	"testing"
	"time"
)

func TestRolloutAccountingKeepsSecondsAfterOfferedArrivals(t *testing.T) {
	start := time.Now()
	report := Report{
		Parameters: Run{Duration: time.Second, Rollout: true, Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}}},
		Started:    start, RolloutCompletedAt: start.Add(1500 * time.Millisecond), MeasuredUntil: start.Add(3 * time.Second),
		Seconds: []Second{
			{Index: 0, Kinds: map[string]Counts{"session": {}}},
			{Index: 1, Kinds: map[string]Counts{"session": {}}},
			{Index: 2, Kinds: map[string]Counts{"session": {}}},
		},
	}
	if err := report.CheckAccounting(); err != nil {
		t.Fatalf("actual rollout seconds were refused: %v", err)
	}
	report.Seconds = report.Seconds[:1]
	if err := report.CheckAccounting(); err == nil {
		t.Fatal("rollout accounting accepted clipping to the offered-arrival duration")
	}
}
