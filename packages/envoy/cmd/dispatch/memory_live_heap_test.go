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

// The live-heap reading of a cold edit, which TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound
// bounds a full margin's cost by: the most heap the server's collector found live while the edit
// ran, above what a collection found live just before it.
//
// Both cold edits start from the same stored document, one with a full margin and one without.
// A full margin adds a few MiB to what the edit holds, so the comparison needs a reading that
// moves by less than that from run to run. Resident memory above idle (peakAboveIdle) does not:
// read above an idle taken as /healthz first answered, with the boot's dead pg_query heap in
// it or not (memoryHarness.start), the two edits differed by -257 to +256 MiB on a 288-CPU host,
// against the test's 128 (INFRA-3904: rows read 132 and 150); read above an idle taken after a
// collection that gives the free heap back to the system, they still differed by -21 to +24 MiB,
// from where the collector's GOGC=25 margin fell and from pages the heap held free.
//
// Read by the collector instead, what counts is the objects the server can still reach, and not
// pages that are resident but free. Each measured server runs every collection with the world
// stopped (GODEBUG gcstoptheworld=1), so a collection finds live exactly what is reachable when it
// runs, with nothing allocated during a concurrent mark counted live as well; it runs one each time
// the heap grows 5% past what the last found live (GOGC=5); and it writes each collection's live
// heap to its standard error (GODEBUG gctrace=1), which the harness captures with the rest of its
// output. The heap holds every live object, and a collection runs before the heap passes what the
// last one found live by more than about 5%, so when the edit held the most it ever held live, L,
// the last collection had found at least about L/1.05; and none finds more than is reachable. Each
// reading is therefore at most about 5% under the most the edit held, and never over it. The idle
// the reading stands above is a collection the test asks for (collectOnSignal) once /healthz has
// answered, so the boot's dead heap is gone from it too, and a second one closes the window, so a
// window in which the heap never grew enough for a collection of its own still holds one, and what
// the edit left live counts.
//
// The two collections the test asks for report themselves (collectOnSignal), because the runtime
// wakes runtime.GC's caller (here debug.FreeOSMemory) before it writes that collection's trace
// line: the line can come after whatever the caller writes next, and did in 5 of about 80 windows.
// Every collection between the two is read from the trace, where each has written its line before
// the next one begins (a collection holds the runtime's gcsema from its start until after its
// line, and the next one takes gcsema to start), so all of them are there by the time the second
// reports itself.

// liveHeapServerEnv is the environment tryLiveHeapAboveIdle reads a server under: collections
// with the world stopped, one each time the heap grows 5% past what the last found live, and each
// one's live heap on standard error. memoryHarness.launch puts it after its own GOGC=25, so it
// wins, and every server it launches collects on SIGUSR1 (collectOnSignal).
var liveHeapServerEnv = []string{
	"GOGC=5",
	"GODEBUG=gctrace=1,gcstoptheworld=1",
}

// gctraceLine is one collection as GODEBUG gctrace=1 writes it, documented in the runtime
// package: its number, and the heap when it began, when it ended and what it found live, in
// mebibytes (the runtime writes "MB" for 1<<20 bytes).
var gctraceLine = regexp.MustCompile(`gc (\d+) @[^\n]*? (\d+)->(\d+)->(\d+) MB, \d+ MB goal`)

// slogLine is one line slog writes whole on the server's stderr: the default logger's text, from
// its time= on (main's slog.NewTextHandler), or the JSON of a writer with a handler of its own,
// from its time and level on. Either can land between the runtime's writes of a collection's
// line, as can a line in logging.NewCloudHandler's form (dispatchlog.WithoutCloudLines), so
// collections drops each before it reads that line.
var slogLine = regexp.MustCompile(`(?:time=\d{4}-\d\d-\d\dT|\{"time":"\d{4}-\d\d-\d\dT[^"\n]*","level":)[^\n]*\n`)

// collections are the collections output's trace lines report, in order.
func collections(output string) ([]collection, error) {
	var found []collection
	for _, match := range gctraceLine.FindAllStringSubmatch(slogLine.ReplaceAllString(dispatchlog.WithoutCloudLines(output), ""), -1) {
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

// tryLiveHeapAboveIdle runs during on a server started under liveHeapServerEnv and reports the most
// heap the server's collections found live while it ran, above what a collection found live just
// before it. A collection the test asks for after during returns closes the window. Every
// collection between the two must be read from the trace: one the trace lost would leave the most
// live heap unknown, which fails the test rather than reading lower.
func (p *memoryServer) tryLiveHeapAboveIdle(during func() error) (int64, error) {
	if err := p.refuseWriter(); err != nil {
		return 0, err
	}
	// The window opens once the lease is held: measureWindow takes it before this runs
	// (noBlockIndexPass).
	opened := time.Now()
	idle, offset, err := p.tryCollect()
	if err != nil {
		return 0, err
	}
	operationErr := during()
	last, _, err := p.tryCollect()
	if err != nil {
		return 0, errors.Join(operationErr, err)
	}
	window := p.outputFrom(offset)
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
		// The first collection's own line can follow its report, and the last's can still be on
		// its way; their reports already carry both.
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
