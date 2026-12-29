//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/logging"
)

const liveHeapGCPercent = 5

var liveHeapServerEnv = []string{
	"GOGC=100",
	memoryTestMeasureGCEnv + "=" + strconv.Itoa(liveHeapGCPercent),
	"GODEBUG=gctrace=1,gcstoptheworld=1",
}

var gctraceLine = regexp.MustCompile(`gc (\d+) @[^\n]*? (\d+)->(\d+)->(\d+) MB, \d+ MB goal`)

func collections(output string) ([]collection, error) {
	var found []collection
	for _, match := range gctraceLine.FindAllStringSubmatch(collectedLine.ReplaceAllString(dispatchlog.WithoutServerLines(output), ""), -1) {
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

// TestCollectionsSkipsALogLineInsideATraceLine cuts a collection's trace line, as the runtime
// wrote it under GODEBUG=gctrace=1, with a captured line of the server in each form its log
// takes, which landed between the runtime's writes of it: collections reads that collection, and
// the whole one after it, each with its live heap, and none in a request line that quotes a trace.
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
	for _, row := range []struct{ form, line string }{
		{"slog's text", `time=2026-12-04T09:00:00.000Z level=INFO msg="dispatch: request" user_agent="gc 99 @1s 10->12->3 MB, 4 MB goal"`},
		{"logging.NewCloudHandler's JSON", `{"time":"2026-12-04T09:00:00Z","severity":"INFO","message":"dispatch: request","user_agent":"gc 99 @1s 10->12->3 MB, 4 MB goal"}`},
	} {
		t.Run("a trace quoted in a request line in "+row.form, func(t *testing.T) {
			t.Parallel()
			if got, err := collections(row.line + "\n"); err != nil || len(got) != 0 {
				t.Errorf("collections of a request line whose user agent quotes a trace = %+v, %v; want none", got, err)
			}
		})
	}
}

// TestBlockIndexPassInFindsEachLineOfThePass writes the block-index pass's tick, its
// reconciliation error and a skipped document's error with each handler a build of the server
// writes them with, at the start of a line and inside a collection's trace line under
// GODEBUG=gctrace=1: blockIndexPassIn finds each one written after the window opened, and neither
// a tick written before it nor another line.
func TestBlockIndexPassInFindsEachLineOfThePass(t *testing.T) {
	t.Parallel()
	trace := "gc 52 @0.554s 28%: 0.18+6.1+0.004 ms clock, 0.56+0/9.1/0+0.013 ms cpu, 10->10->%s9 MB, 10 MB goal, 0 MB stacks, 0 MB globals, 3 P\n"
	inside := func(logged string) string { return strings.Replace(trace, "%s", logged, 1) }
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"slog's text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"slog's JSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		{"logging.NewCloudHandler's JSON", logging.NewCloudHandler},
	} {
		write := func(at time.Time, level slog.Level, message string, attrs ...slog.Attr) string {
			var written bytes.Buffer
			record := slog.NewRecord(at, level, message, 0)
			record.AddAttrs(attrs...)
			if err := form.handler(&written).Handle(context.Background(), record); err != nil {
				t.Fatalf("%s: write %q: %v", form.name, message, err)
			}
			return written.String()
		}
		opened := time.Now()
		tick := write(opened.Add(time.Second), slog.LevelInfo, "dispatch: block index", slog.Int("documents", 3), slog.Int("items", 7))
		failed := write(opened.Add(time.Second), slog.LevelError, "dispatch: block index reconciliation", slog.String("error", "context deadline exceeded"))
		skipped := write(opened.Add(time.Second), slog.LevelError, "dispatch: block index skipped a document it could not index", slog.String("document", "INFRA-1/spec"), slog.String("error", "unknown node"))
		before := write(opened.Add(-time.Second), slog.LevelInfo, "dispatch: block index", slog.Int("documents", 3), slog.Int("items", 7))
		other := write(opened.Add(time.Second), slog.LevelInfo, "dispatch: listening", slog.String("addr", "127.0.0.1:8766"))
		for _, row := range []struct {
			what, window string
			found        bool
		}{
			{"the tick", tick, true},
			{"the tick inside a collection's line", inside(tick), true},
			{"the reconciliation error", failed, true},
			{"the reconciliation error inside a collection's line", inside(failed), true},
			{"a skipped document", skipped, true},
			{"a skipped document inside a collection's line", inside(skipped), true},
			{"a tick before the window opened", before + inside(before), false},
			{"another line of the server", other + inside(other), false},
		} {
			if line, found := blockIndexPassIn(row.window, opened); found != row.found {
				t.Errorf("%s, %s: blockIndexPassIn = %q, %v; want found %v\n%s", form.name, row.what, line, found, row.found, row.window)
			}
		}
	}
}

func recordColdLiveEdit(t *testing.T, name string, answer response, held int64) {
	t.Helper()
	t.Logf("%s: a cold one-word edit answered %d, %d MiB of live heap above idle", name, answer.status, held>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
}
