package main

import (
	"fmt"
	"testing"
	"time"
)

func TestTheOwedWakeRetryScheduleDueAtProductionVolumeIsAboutOneRecordAnHourForEachWake(t *testing.T) {
	t.Parallel()
	// This bounds the records the schedule makes due; TestOwedWakeSweepsReadEachDueRecordAndItsEntry…
	// counts the reads the sweeps make for each due record (two, the record and its session's entry)
	// and their hourly list of every record.
	const (
		// Production's agent and followed-topic wakes that resolved no project, read 2026-12-24: about
		// 6,000 in 12 hours. Each is its own record here, which is the most reads they can cost.
		arrivals = 6000
		per      = 12 * time.Hour
		maxAge   = 72 * time.Hour
		run      = 2 * maxAge
	)
	every := per / arrivals
	h := &legionHandoff{}
	start := time.Unix(0, 0)
	owedAt := map[string]time.Time{}
	next, made := start, 0
	readsIn := map[int]int{}
	steadyFrom := start.Add(maxAge + owedRetryMax)
	maxSweep, sweeps := 0, 0
	for now := start.Add(owedWakeSweep); now.Before(start.Add(run)); now = now.Add(owedWakeSweep) {
		for ; !next.After(now); next = next.Add(every) {
			key := fmt.Sprintf("wake.%d", made)
			made++
			owedAt[key] = next
			h.retryAt(key, owedRetryAt(next, next))
		}
		due := h.dueOwed(now)
		for _, key := range due {
			var kept []owedWake
			if now.Sub(owedAt[key]) < maxAge {
				kept = []owedWake{{OwedAt: owedAt[key].UnixMilli()}}
			} else {
				delete(owedAt, key)
			}
			h.scheduleOwed(key, kept, now)
		}
		if now.Before(steadyFrom) {
			continue
		}
		readsIn[int(now.Sub(steadyFrom)/time.Hour)] += len(due)
		maxSweep = max(maxSweep, len(due))
		sweeps++
	}
	owed := len(owedAt)
	maxHour := 0
	for hour, reads := range readsIn {
		if hour < int((run-maxAge-owedRetryMax)/time.Hour) {
			maxHour = max(maxHour, reads)
		}
	}
	// Each wake past its first hour is read once an hour, at its own minute; one in its first hour is
	// read at 1, 3, 7, 15, 31 and 63 minutes.
	perHour := arrivals*int(time.Hour)/int(per)*6 + int(maxAge/per)*arrivals
	t.Logf("steady state: %d wakes owed, at most %d records read in an hour (bound %d) and %d in a sweep (bound %d), over %d sweeps",
		owed, maxHour, perHour, maxSweep, perHour/60+perHour/600, sweeps)
	// A wake ends at its first retry past the stream's maximum age, at most an hour after it.
	if want := int((maxAge+owedRetryMax)/(per/arrivals)) + 1; owed > want {
		t.Errorf("%d wakes owed at the end, want at most %d: a wake outlived the stream's maximum age by more than a retry", owed, want)
	}
	if maxHour > perHour {
		t.Errorf("a steady hour read %d records, want at most %d", maxHour, perHour)
	}
	if maxSweep > perHour/60+perHour/600 {
		t.Errorf("a steady sweep read %d records, want at most %d", maxSweep, perHour/60+perHour/600)
	}
}
