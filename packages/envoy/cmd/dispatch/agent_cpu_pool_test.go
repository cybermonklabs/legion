package main

// The whole-run pooling rule of check c29 (TestTheAgentLeavesTheServerItsCPU in
// agent_load_test.go). This file carries no build tag, unlike agent_load_test.go (memory), so
// every untagged run of this package's tests holds the rule, with no server and no database.

import (
	"math"
	"slices"
	"testing"
	"time"
)

// percentile is the share q of times at or under it, q from 0 to 1.
func percentile(times []time.Duration, q float64) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	return sorted[max(0, int(math.Ceil(q*float64(len(sorted))))-1)]
}

// cpuRunP99 pools every read of idleWindows into one set and every read of busyWindows into one
// set, computes the p99 of each pooled set, and reports whether the pooled busy p99 stays under
// twice the pooled idle p99. Each inner slice holds one window's reads; the caller passes only
// judged busy windows and no reads taken while the agent was idle, starting or setting up.
func cpuRunP99(idleWindows, busyWindows [][]time.Duration) (idleP99, busyP99 time.Duration, within bool) {
	idle := poolDurations(idleWindows)
	busy := poolDurations(busyWindows)
	idleP99 = percentile(idle, 0.99)
	busyP99 = percentile(busy, 0.99)
	return idleP99, busyP99, busyP99 < 2*idleP99
}

// poolDurations concatenates every window's reads into one slice without altering any window's
// slice.
func poolDurations(windows [][]time.Duration) []time.Duration {
	total := 0
	for _, window := range windows {
		total += len(window)
	}
	pooled := make([]time.Duration, 0, total)
	for _, window := range windows {
		pooled = append(pooled, window...)
	}
	return pooled
}

// fillDurations returns count reads all equal to d.
func fillDurations(count int, d time.Duration) []time.Duration {
	reads := make([]time.Duration, count)
	for index := range reads {
		reads[index] = d
	}
	return reads
}

// mixedDurations returns count reads of which slow are slowTime and the rest are fastTime.
func mixedDurations(count int, fastTime time.Duration, slow int, slowTime time.Duration) []time.Duration {
	reads := fillDurations(count, fastTime)
	for index := range slow {
		reads[index] = slowTime
	}
	return reads
}

// TestTheCPURunPoolsEveryJudgedWindow holds cpuRunP99 to c29's whole-run rule: the pooled p99 of
// every read across every judged busy window stays under twice the pooled p99 of the idle
// windows' reads. Each row uses 3,000 idle reads at 1 ms (p99 1 ms, bound 2 ms) against three
// busy windows of 1,000 reads each (3,000 busy reads in all):
//   - one window with 15 reads at 20 ms breaches on its own (its p99 is 20 ms) and pulls the
//     average of per-window p99s above 7 ms, while the pooled busy p99 stays 1 ms and passes;
//   - every busy read at 2.5 ms (2.5 times idle) holds the bound to twice idle rather than a
//     looser multiple, and fails;
//   - one window with 50 reads at 20 ms pushes more than a hundredth of all 3,000 busy reads to
//     20 ms, so the pooled busy p99 is 20 ms and fails; leaving out that window, or pooling the
//     3,000 idle reads into the busy set, would pass it.
func TestTheCPURunPoolsEveryJudgedWindow(t *testing.T) {
	t.Parallel()
	const (
		ms   = time.Millisecond
		idle = ms
		slow = 20 * ms
	)
	idleWindows := [][]time.Duration{fillDurations(3000, idle)}
	for _, row := range []struct {
		name        string
		busyWindows [][]time.Duration
		wantBusyP99 time.Duration
		wantWithin  bool
	}{
		{
			name: "one breaching window whose pooled p99 stays under twice idle passes",
			busyWindows: [][]time.Duration{
				fillDurations(1000, idle),
				fillDurations(1000, idle),
				mixedDurations(1000, idle, 15, slow),
			},
			wantBusyP99: idle,
			wantWithin:  true,
		},
		{
			name: "a run slowed across every busy window fails",
			busyWindows: [][]time.Duration{
				fillDurations(1000, 2500*time.Microsecond),
				fillDurations(1000, 2500*time.Microsecond),
				fillDurations(1000, 2500*time.Microsecond),
			},
			wantBusyP99: 2500 * time.Microsecond,
			wantWithin:  false,
		},
		{
			name: "one window slow past a hundredth of the run's busy reads fails",
			busyWindows: [][]time.Duration{
				fillDurations(1000, idle),
				fillDurations(1000, idle),
				mixedDurations(1000, idle, 50, slow),
			},
			wantBusyP99: slow,
			wantWithin:  false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gotIdle, gotBusy, within := cpuRunP99(idleWindows, row.busyWindows)
			if gotIdle != idle {
				t.Errorf("pooled idle p99 is %v, want %v", gotIdle, idle)
			}
			if gotBusy != row.wantBusyP99 {
				t.Errorf("pooled busy p99 is %v, want %v", gotBusy, row.wantBusyP99)
			}
			if within != row.wantWithin {
				t.Errorf("within bound is %v (pooled busy p99 %v against twice idle %v), want %v",
					within, gotBusy, 2*gotIdle, row.wantWithin)
			}
		})
	}
}
