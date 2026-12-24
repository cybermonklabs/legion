//go:build memory

package main

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
)

var liveHeapServerEnv = []string{
	"GOGC=5",
	"GODEBUG=gctrace=1,gcstoptheworld=1",
}

var gctraceLine = regexp.MustCompile(`gc (\d+) @[^\n]*? (\d+)->(\d+)->(\d+) MB, \d+ MB goal`)

func collections(output string) ([]collection, error) {
	var found []collection
	for _, match := range gctraceLine.FindAllStringSubmatch(dispatchlog.WithoutServerLines(output), -1) {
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

func (p *memoryServer) tryLiveHeapAboveIdle(during func() error) (int64, error) {
	if err := p.refuseWriter(); err != nil {
		return 0, err
	}
	opened := time.Now()
	idle, beforeIdleMarker, err := p.tryCollect()
	if err != nil {
		return 0, err
	}
	operationErr := during()
	last, _, err := p.tryCollect()
	if err != nil {
		return 0, errors.Join(operationErr, err)
	}
	window := p.outputFrom(beforeIdleMarker)
	if err := noBlockIndexPass(window, opened); err != nil {
		return 0, errors.Join(operationErr, err)
	}
	held, err := liveHeapFromTrace(idle, last, window)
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

// TestCollectionsSkipsALogLineInsideATraceLine cuts a collection's trace line, as the runtime
// wrote it under GODEBUG=gctrace=1, with a captured line of the server in each form its log
// takes, which landed between the runtime's writes of it: collections reads that collection, and
// the whole one after it, each with its live heap.
func TestCollectionsSkipsALogLineInsideATraceLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		form, fixture string
		read          func(string) (dispatchlog.Line, error)
	}{
		{"slog's text", "text.stderr", dispatchlog.TextLine},
		{"slog's JSON", "text.stderr", dispatchlog.SlogJSONLine},
		{"logging.NewCloudHandler's JSON", "json.stderr", dispatchlog.CloudLine},
	} {
		t.Run(row.form, func(t *testing.T) {
			t.Parallel()
			var logged string
			for line := range strings.Lines(serverLinesFixture(t, row.fixture)) {
				if _, err := row.read(strings.TrimSuffix(line, "\n")); err == nil {
					logged = line
					break
				}
			}
			if logged == "" {
				t.Fatalf("the captured %s holds no line in %s", row.fixture, row.form)
			}
			output := "gc 52 @0.554s 28%: 0.18+6.1+0.004 ms clock, 0.56+0/9.1/0+0.013 ms cpu, 10->10->" + logged +
				"9 MB, 10 MB goal, 0 MB stacks, 0 MB globals, 3 P\n" +
				"gc 53 @0.562s 28%: 0.11+4.0+0.003 ms clock, 0.34+0/8.1/0+0.011 ms cpu, 10->10->8 MB, 10 MB goal, 0 MB stacks, 0 MB globals, 3 P\n"
			got, err := collections(output)
			want := []collection{{number: 52, live: 9 << 20}, {number: 53, live: 8 << 20}}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("collections of a trace line cut by a log line = %+v, %v; want %+v\n%s", got, err, want, output)
			}
		})
	}
}

func recordColdLiveEdit(t *testing.T, name string, answer response, held int64) {
	t.Helper()
	t.Logf("%s: a cold one-word edit answered %d, %d MiB of live heap above idle", name, answer.status, held>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
}
