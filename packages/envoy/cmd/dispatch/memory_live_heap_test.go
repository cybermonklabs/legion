//go:build memory && testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"testing"
	"time"
)

const liveHeapGCPercent = 5

var liveHeapServerEnv = []string{
	"GOGC=100",
	memoryTestMeasureGCEnv + "=" + strconv.Itoa(liveHeapGCPercent),
	"GODEBUG=gctrace=1,gcstoptheworld=1",
}

var gctraceLine = regexp.MustCompile(`gc (\d+) @[^\n]*? (\d+)->(\d+)->(\d+) MB, \d+ MB goal`)

var logLine = regexp.MustCompile(`(?:time=|\{"time":")\d{4}-\d\d-\d\dT[^\n]*\n`)

func collections(output string) ([]collection, error) {
	var found []collection
	for _, match := range gctraceLine.FindAllStringSubmatch(collectedLine.ReplaceAllString(logLine.ReplaceAllString(output, ""), ""), -1) {
		number, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("read collection %q: %w", match[1], err)
		}
		live, err := strconv.ParseInt(match[4], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read collection %d's live heap %q: %w", number, match[4], err)
		}
		found = append(found, collection{number: number, live: live << 20})
	}
	return found, nil
}

func TestCollectionsReadsAcrossEitherLogForm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, line string
	}{
		{"text", "time=2026-12-04T09:00:00Z level=INFO msg=\"dispatch: request\"\n"},
		{"JSON", "{\"time\":\"2026-12-04T09:00:00Z\",\"message\":\"dispatch: request\"}\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := collections("gc 2 @0.2s " + row.line + "10->12->3 MB, 4 MB goal\n")
			if err != nil || len(got) != 1 || got[0].number != 2 || got[0].live != 3<<20 {
				t.Fatalf("collections = %v (%v), want collection 2 with 3 MiB live", got, err)
			}
		})
	}
	t.Run("a trace quoted in an access line is no collection", func(t *testing.T) {
		t.Parallel()
		got, err := collections("{\"time\":\"2026-12-04T09:00:00Z\",\"message\":\"dispatch: request\",\"user_agent\":\"gc 99 @1s 10->12->3 MB, 4 MB goal\"}\n")
		if err != nil || len(got) != 0 {
			t.Fatalf("collections = %v (%v), want no collections", got, err)
		}
	})
}

func (p *memoryServer) tryLiveHeapAboveIdle(during func() error) (int64, error) {
	if err := p.refuseWriter(); err != nil {
		return 0, err
	}
	opened := time.Now()
	idle, asked, reported, err := p.tryCollect()
	if err != nil {
		return 0, err
	}
	if idle.gcPercent != liveHeapGCPercent {
		return 0, fmt.Errorf("the idle heap was read at GOGC=%d, want %d", idle.gcPercent, liveHeapGCPercent)
	}
	operationErr := during()
	last, _, _, err := p.tryCollect()
	if err != nil {
		return 0, errors.Join(operationErr, err)
	}
	if last.gcPercent != liveHeapGCPercent {
		return 0, errors.Join(operationErr, fmt.Errorf("the final heap was read at GOGC=%d, want %d", last.gcPercent, liveHeapGCPercent))
	}
	if err := noBlockIndexPass(p.outputFrom(reported), opened); err != nil {
		return 0, errors.Join(operationErr, err)
	}
	held, err := liveHeapFromTrace(idle, last, p.outputFrom(asked))
	return held, errors.Join(operationErr, err)
}

func liveHeapFromTrace(idle, last collection, window string) (int64, error) {
	trace, err := collections(window)
	if err != nil {
		return 0, err
	}
	held := max(idle.live, last.live)
	next := idle.number + 1
	for _, cycle := range trace {
		if cycle.number <= idle.number || cycle.number >= last.number {
			continue
		}
		if cycle.number != next {
			return 0, fmt.Errorf("the server's trace reports collection %d after %d, so the most heap the window held live is unknown:\n%s", cycle.number, next-1, window)
		}
		held = max(held, cycle.live)
		next++
	}
	if next != last.number {
		return 0, fmt.Errorf("the server's trace reports collections %d to %d of the window's %d to %d, so the most heap it held live is unknown: is GODEBUG gctrace=1 set, and is its line still %q?\n%s",
			idle.number+1, next-1, idle.number+1, last.number-1, gctraceLine, window)
	}
	return held - idle.live, nil
}

func recordColdLiveEdit(t *testing.T, name string, answer response, held int64) {
	t.Helper()
	t.Logf("%s: a cold one-word edit answered %d, %d MiB of live heap above idle", name, answer.status, held>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
}
