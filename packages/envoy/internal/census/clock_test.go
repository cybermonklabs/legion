package census

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestClockCreditsOnlyContinuousStoredTime(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_000_000, 0)
	previous := clockRecord{Version: 1, Owner: token("a"), Start: start.UnixNano()}
	first := clockEntry{Record: previous, Stored: start, Revision: 1}
	for _, row := range []struct {
		name       string
		gap        time.Duration
		stored     time.Duration
		continuous bool
		want       time.Duration
	}{
		{"stored time", 20 * time.Second, 17 * time.Second, true, 17 * time.Second},
		{"monotonic cap", 20 * time.Second, 25 * time.Second, true, 20 * time.Second},
		{"following gap", 20 * time.Second, 20 * time.Second, false, 0},
		{"long gap", 61 * time.Second, 61 * time.Second, true, 0},
		{"long stored gap", 20 * time.Second, 61 * time.Second, true, 0},
		{"stored time moved backwards", 20 * time.Second, -time.Second, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := clockEntry{Record: first.next(previous.Owner, row.gap, row.continuous, 0, false), Stored: start.Add(row.stored), Revision: 2}
			observed, paused, windowStart := entry.totals()
			if observed != uint64(row.want) {
				t.Fatalf("observed %s, want %s", time.Duration(observed), row.want)
			}
			if want := max(row.stored-row.want, 0); paused != uint64(want) {
				t.Fatalf("paused %s, want %s", time.Duration(paused), want)
			}
			if windowStart != start.UnixNano() {
				t.Fatal("a clock step moved the stored window start")
			}
		})
	}
}

func TestATakeoverCreditsNoClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := clockEntry{Record: clockRecord{Version: 1, Owner: token("a")}, Stored: time.Now(), Revision: 1}
		time.Sleep(20 * time.Second)
		next := clockEntry{Record: first.next(token("b"), 20*time.Second, true, 0, false), Stored: time.Now(), Revision: 2}
		if observed, paused, _ := next.totals(); observed != 0 || paused != uint64(20*time.Second) {
			t.Fatalf("observed %s, paused %s; want zero and 20s", time.Duration(observed), time.Duration(paused))
		}
	})
}
