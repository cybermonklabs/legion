//go:build memory

package main

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
)

type collection struct {
	number      int
	live        int64
	beforeSweep int64
}

type heapBounds struct {
	lower, upper int64
}

var gctraceLine = regexp.MustCompile(`gc (\d+) @[^\n]*? (\d+)->(\d+)->(\d+) MB, \d+ MB goal`)
var logLine = regexp.MustCompile(`time=\d{4}-\d\d-\d\dT[^\n]*\n`)

func collections(output string) ([]collection, error) {
	var found []collection
	for _, match := range gctraceLine.FindAllStringSubmatch(logLine.ReplaceAllString(output, ""), -1) {
		number, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("read collection %q: %w", match[1], err)
		}
		live, err := strconv.ParseInt(match[4], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read collection %d's live heap %q: %w", number, match[4], err)
		}
		beforeSweep, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read collection %d's heap before reclamation %q: %w", number, match[3], err)
		}
		found = append(found, collection{number: number, live: live << 20, beforeSweep: beforeSweep << 20})
	}
	return found, nil
}

func liveHeapFromTrace(idle, last collection, window string) (heapBounds, error) {
	const traceRounding = (1 << 20) - 1
	if last.number <= idle.number {
		return heapBounds{}, fmt.Errorf("final collection %d did not follow idle collection %d", last.number, idle.number)
	}
	trace, err := collections(window)
	if err != nil {
		return heapBounds{}, err
	}
	low, high := max(idle.live, last.live), idle.live
	next := idle.number + 1
	for _, cycle := range trace {
		if cycle.number <= idle.number || cycle.number > last.number {
			continue
		}
		if cycle.number != next {
			return heapBounds{}, fmt.Errorf("the server's trace reports collection %d after %d, so the heap bounds are unknown:\n%s", cycle.number, next-1, window)
		}
		low = max(low, cycle.live)
		// At mark termination, heapLive still counts last cycle's marked
		// bytes and every allocation since it. It bounds every live heap
		// since then. Undo gctrace's truncation to whole MiB.
		high = max(high, cycle.beforeSweep+traceRounding)
		next++
	}
	if next != last.number+1 {
		return heapBounds{}, fmt.Errorf("the server's trace ends at collection %d, want %d:\n%s", next-1, last.number, window)
	}
	if low > high {
		return heapBounds{}, fmt.Errorf("the sampled live heap %d exceeds its upper bound %d:\n%s", low, high, window)
	}
	return heapBounds{lower: max(0, low-idle.live-traceRounding), upper: high - idle.live}, nil
}

func TestLiveHeapTraceBoundsTheWholeWindow(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	idle := collection{number: 1, live: 10 * mib}
	last := collection{number: 3, live: 11 * mib}
	const early = "gc 2 @0.2s 1%: timings, 60->64->39 MB, 25 MB goal\n"
	const final = "gc 3 @0.3s 1%: timings, 78->191->11 MB, 48 MB goal\n"
	bounds, err := liveHeapFromTrace(idle, last, early+final)
	if err != nil || bounds.lower != 28*mib+1 || bounds.upper != 182*mib-1 {
		t.Fatalf("bounds = %+v, error = %v; want a lower bound of 28 MiB plus one byte and an upper bound of 182 MiB less one byte", bounds, err)
	}
	if _, err := liveHeapFromTrace(idle, last, early); err == nil {
		t.Fatal("trace without the final collection gave a bound")
	}
	if _, err := liveHeapFromTrace(idle, last, final); err == nil {
		t.Fatal("trace missing a collection within the window gave a bound")
	}
}
