package catchup

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAnOlderOwedSampleNeverReplacesANewerOne(t *testing.T) {
	at := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name         string
		older, newer time.Duration
	}{
		{"older has no debt", 0, 12 * time.Second},
		{"newer has no debt", 12 * time.Second, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var ages owedAges
			ages.record("S.C", owedCheck{checked: at.Add(time.Second), age: row.newer})
			ages.record("S.C", owedCheck{checked: at, age: row.older})
			if got := ages.oldest(at.Add(2 * time.Second)); got != int64(row.newer/time.Second) {
				t.Errorf("the reverse-order observations owe %d seconds, want the newer sample's %d", got, row.newer/time.Second)
			}
			if got := ages.oldest(at.Add(contracts.SessionHeartbeat + time.Second)); got != int64(row.newer/time.Second) {
				t.Errorf("the newest sample expired at the older sample's heartbeat: got %d, want %d", got, row.newer/time.Second)
			}
		})
	}
}
