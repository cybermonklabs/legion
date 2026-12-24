package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

const coverageFillURLEnv = "DISPATCH_COVERAGE_FILL_URL"

const coverageFillTimeoutHook = "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT"

var (
	coverageFillStartedLine    = logLine("dispatch embedqueue: coverage counts fill started")
	coverageRecountStartedLine = logLine("dispatch embedqueue: coverage counts recount started")
	coverageRecountFailedLine  = logLine("dispatch embedqueue: coverage counts recount failed; it runs again later").at("ERROR")
)

const (
	fillLengthStartWithin = 2 * time.Minute
	fillLengthEndMargin   = 2 * time.Minute
)

type countsStart struct {
	listened   time.Time
	sinceStart int64
	timeout    time.Duration
	elapsed    time.Duration
	ended      time.Time
}

func (s countsStart) endedAfterListening() time.Duration { return s.ended.Sub(s.listened) }

// TestTheServerFillsTheCoverageCountsAtScale is the fill-length check's start at scale S: the
// head's binary started (startDispatchProcessWith) on the database DISPATCH_COVERAGE_FILL_URL
// names, scripts/coverage-scale.sh's copy of the corpus at S with done_at unset, as the first
// deploy of the counts finds production, and started again on it once its fill has ended, with
// done_at set. It reads every time from the server's own lines: since_start_ms of `dispatch:
// listening`; the first run's start line, which names the timeout it runs under; and its end
// line's elapsed_ms and time, against the listening line's time. The first start is stopped once
// its fill line is logged.
//
// It prints one line that starts `fill-length:` for each result, and last a line that starts
// `fill-length: pass` or `fill-length: FAIL` naming every number the verdict rests on. A missing
// line fails it at once. The first start fails it when it listened after its fill ended (or in
// the same millisecond), when the fill failed or reached its timeout, or when coverageFillTimeout
// is less than four times the fill's time; the second start fails it when it logged a fill, when
// it listened after its recount ended, when the recount failed or reached its bound, or when
// coverageRecountTimeout is less than four times the recount's time.
//
//nolint:paralleltest // load can slow the fill or recount past a quarter of its timeout, which the test checks.
func TestTheServerFillsTheCoverageCountsAtScale(t *testing.T) {
	databaseURL := os.Getenv(coverageFillURLEnv)
	if databaseURL == "" {
		t.Skip(coverageFillURLEnv + " is unset: it must name the copy of the corpus at scale S that " +
			"packages/envoy/scripts/coverage-scale.sh makes under COVERAGE_SCALE_SERVE=1; CI never sets it")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("read %s: %v", coverageFillURLEnv, err)
	}
	database, err := store.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open %s: %v", config.Database, err)
	}
	t.Cleanup(database.Pool.Close)
	fillLengthLine("database %s", config.Database)
	if filled(t, database) {
		failFillLength(t, nil, "search_coverage_filled holds done_at before the first start, so %s is no first deploy's database", config.Database)
	}
	options := dispatchOptions{}
	if timeout := os.Getenv(coverageFillTimeoutHook); timeout != "" {
		options.Env = map[string]string{coverageFillTimeoutHook: timeout}
		fillLengthLine("both starts run with %s=%s from the test's environment", coverageFillTimeoutHook, timeout)
	}

	var failures []string
	first := startDispatchProcessWith(t, databaseURL, options)
	awaitServing(t, first, "the first start")
	fill := readCountsStart(t, first, "the first start", "fill", coverageFillStartedLine, coverageFilledLine, coverageFillFailedLine)
	fillLengthLine("first start (done_at unset): listened at since_start_ms=%d", fill.sinceStart)
	fillLengthLine("first start: the fill took elapsed_ms=%d", fill.elapsed.Milliseconds())
	fillLengthLine("first start: the fill ended %d ms after the server listened", fill.endedAfterListening().Milliseconds())
	fillLengthLine("first start: coverageFillTimeout in force %v, 4 x the fill %v", fill.timeout, 4*fill.elapsed)
	if fill.endedAfterListening() <= 0 {
		failures = append(failures, fmt.Sprintf("the first start listened %d ms after its fill ended, so the start waited for the fill",
			-fill.endedAfterListening().Milliseconds()))
	}
	if fill.timeout < 4*fill.elapsed {
		failures = append(failures, fmt.Sprintf("coverageFillTimeout, %v, is less than four times the fill's %d ms", fill.timeout, fill.elapsed.Milliseconds()))
	}
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	if !filled(t, database) {
		failFillLength(t, first, "the first start logged its fill's end and left done_at unset")
	}

	second := startDispatchProcessWith(t, databaseURL, options)
	awaitServing(t, second, "the second start")
	recount := readCountsStart(t, second, "the second start", "recount", coverageRecountStartedLine, coverageRecountedLine, coverageRecountFailedLine)
	loggedFill := second.logged(coverageFillStartedLine) || second.logged(coverageFilledLine) || second.logged(coverageFillFailedLine)
	fillLengthLine("second start (done_at set): listened at since_start_ms=%d", recount.sinceStart)
	fillLengthLine("second start: logged a fill: %t", loggedFill)
	fillLengthLine("second start: the recount took elapsed_ms=%d", recount.elapsed.Milliseconds())
	fillLengthLine("second start: the recount ended %d ms after the server listened", recount.endedAfterListening().Milliseconds())
	fillLengthLine("second start: coverageRecountTimeout in force %v, 4 x the recount %v", recount.timeout, 4*recount.elapsed)
	if loggedFill {
		failures = append(failures, "the second start, on counts a fill had filled, logged a fill")
	}
	if recount.endedAfterListening() <= 0 {
		failures = append(failures, fmt.Sprintf("the second start listened %d ms after its recount ended, so the start waited for the recount",
			-recount.endedAfterListening().Milliseconds()))
	}
	if recount.timeout < 4*recount.elapsed {
		failures = append(failures, fmt.Sprintf("coverageRecountTimeout, %v, is less than four times the recount's %d ms", recount.timeout, recount.elapsed.Milliseconds()))
	}
	second.Terminate(t)
	second.WaitExit(t, "SIGTERM")

	verdict := "pass"
	if len(failures) > 0 {
		verdict = "FAIL: " + strings.Join(failures, "; ")
	}
	fillLengthLine("%s: database %s; the first start listened at since_start_ms=%d, its fill took %d ms and ended %d ms after it listened, "+
		"coverageFillTimeout %v against 4 x the fill %v; the second start logged a fill: %t, listened at since_start_ms=%d, its recount took %d ms "+
		"and ended %d ms after it listened, coverageRecountTimeout %v against 4 x the recount %v",
		verdict, config.Database, fill.sinceStart, fill.elapsed.Milliseconds(), fill.endedAfterListening().Milliseconds(), fill.timeout, 4*fill.elapsed,
		loggedFill, recount.sinceStart, recount.elapsed.Milliseconds(), recount.endedAfterListening().Milliseconds(), recount.timeout, 4*recount.elapsed)
	for _, failure := range failures {
		t.Error(failure)
	}
}

// The fill-length check's reader takes its numbers from captured lines of a start of the server:
// the listening line, the counts fill's start line and its end line. It reads them in slog's text,
// which this tree's default logger writes (testdata/coverage-fill-start.stderr, the whole stderr of
// this tree's binary started by startDispatchProcessWith on a coverageDatabase until its fill
// ended and it stopped, with its host name and temporary directory replaced), and in
// logging.NewCloudHandler's form (serverLinesFixture's json.stderr).
func TestTheFillLengthReaderReadsTheLinesTheHeadWrote(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(filepath.Join("testdata", "coverage-fill-start.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		form, output    string
		port            int
		listened, ended time.Time
		sinceStart      int64
		elapsed         time.Duration
	}{
		{
			form: "slog's text", output: string(text), port: 50657,
			listened: time.Date(2026, 12, 23, 4, 14, 46, 95_000_000, time.UTC), ended: time.Date(2026, 12, 23, 4, 14, 46, 135_000_000, time.UTC),
			sinceStart: 983, elapsed: 36 * time.Millisecond,
		},
		{
			form: "the Cloud form", output: serverLinesFixture(t, "json.stderr"), port: 17491,
			listened: time.Date(2026, 12, 18, 23, 34, 38, 789902917, time.UTC), ended: time.Date(2026, 12, 18, 23, 34, 38, 813904418, time.UTC),
			sinceStart: 10740, elapsed: 22 * time.Millisecond,
		},
	} {
		t.Run(row.form, func(t *testing.T) {
			t.Parallel()
			logged := &cmdtest.LockedBuffer{}
			_, _ = logged.Write([]byte(row.output))
			exited := make(chan struct{})
			close(exited)
			process := &dispatchProcess{Process: &cmdtest.Process{Output: logged, Exited: exited}, port: row.port}

			got := readCountsStart(t, process, "the captured start", "fill", coverageFillStartedLine, coverageFilledLine, coverageFillFailedLine)
			if !got.listened.Equal(row.listened) || got.sinceStart != row.sinceStart || got.timeout != 2*time.Minute+40*time.Second ||
				got.elapsed != row.elapsed || !got.ended.Equal(row.ended) {
				t.Errorf("read %+v from the captured start; want it listened at %s with since_start_ms=%d, its fill under a 2m40s timeout, took %v and ended at %s",
					got, row.listened.Format(time.RFC3339Nano), row.sinceStart, row.elapsed, row.ended.Format(time.RFC3339Nano))
			}
			if after := got.endedAfterListening(); after != row.ended.Sub(row.listened) || after <= 0 {
				t.Errorf("the captured fill ended %v after the start listened, want %v", after, row.ended.Sub(row.listened))
			}
		})
	}
}

func awaitServing(t *testing.T, p *dispatchProcess, start string) {
	t.Helper()
	if err := p.healthyOrGiveUp(); err != nil {
		failFillLength(t, nil, "%s never listened: %v", start, err)
	}
}

func readCountsStart(t *testing.T, p *dispatchProcess, start, run string, started, ended, failed lineWant) countsStart {
	t.Helper()
	var read countsStart
	listening := requireLogLine(t, p, start, p.listeningLine())
	read.listened = fillLineTime(t, p, start, listening)
	read.sinceStart = lineMilliseconds(t, p, start, listening, "since_start_ms")

	runStart := awaitLogLine(t, p, fillLengthStartWithin, start, run+"'s start", started, failed)
	if failed.holds(runStart) {
		failFillLength(t, p, "%s: the %s failed before it logged its start: %s", start, run, runStart.Raw)
	}
	timeout, ok := runStart.Field("timeout")
	if !ok {
		failFillLength(t, p, "%s: the %s's start line names no timeout: %s", start, run, runStart.Raw)
	}
	var err error
	if read.timeout, err = time.ParseDuration(timeout); err != nil {
		failFillLength(t, p, "%s: the %s's start line names the timeout %q, which is no duration: %s", start, run, timeout, runStart.Raw)
	}

	runEnd := awaitLogLine(t, p, read.timeout+fillLengthEndMargin, start, run+"'s end", failed, ended)
	if failed.holds(runEnd) {
		reached := ""
		if timedOut, _ := runEnd.Field("timed_out"); timedOut == "true" || strings.Contains(runEnd.Raw, "deadline exceeded") || store.TextNamesSQLState(runEnd.Raw, pgerrcode.QueryCanceled) {
			reached = " and reached its timeout"
		}
		failFillLength(t, p, "%s: the %s failed%s: %s", start, run, reached, runEnd.Raw)
	}
	read.elapsed = time.Duration(lineMilliseconds(t, p, start, runEnd, "elapsed_ms")) * time.Millisecond
	read.ended = fillLineTime(t, p, start, runEnd)
	return read
}

func requireLogLine(t *testing.T, p *dispatchProcess, start string, want lineWant) logtest.Line {
	t.Helper()
	lines := p.logLines(want)
	if len(lines) == 0 {
		failFillLength(t, p, "%s logged no line of %s", start, want)
	}
	return lines[0]
}

func awaitLogLine(t *testing.T, p *dispatchProcess, within time.Duration, start, what string, wants ...lineWant) logtest.Line {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, want := range wants {
			if found := p.logLines(want); len(found) > 0 {
				return found[0]
			}
		}
		select {
		case <-p.Exited:
			for _, want := range wants {
				if found := p.logLines(want); len(found) > 0 {
					return found[0]
				}
			}
			failFillLength(t, p, "%s exited before it logged its %s", start, what)
		default:
		}
		if time.Now().After(deadline) {
			failFillLength(t, p, "%s logged no line of its %s within %v", start, what, within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fillLineTime(t *testing.T, p *dispatchProcess, start string, line logtest.Line) time.Time {
	t.Helper()
	value, ok := line.Field("time")
	if !ok {
		failFillLength(t, p, "%s: a line names no time: %s", start, line.Raw)
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		failFillLength(t, p, "%s: a line names the time %q, which is no time: %s", start, value, line.Raw)
	}
	return at
}

func lineMilliseconds(t *testing.T, p *dispatchProcess, start string, line logtest.Line, key string) int64 {
	t.Helper()
	value, ok := line.Field(key)
	if !ok {
		failFillLength(t, p, "%s: a line names no %s: %s", start, key, line.Raw)
	}
	milliseconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		failFillLength(t, p, "%s: a line names %s=%q, which is no whole number: %s", start, key, value, line.Raw)
	}
	return milliseconds
}

func fillLengthLine(format string, args ...any) {
	fmt.Printf("fill-length: "+format+"\n", args...)
}

func failFillLength(t *testing.T, p *dispatchProcess, format string, args ...any) {
	t.Helper()
	reason := fmt.Sprintf(format, args...)
	fillLengthLine("FAIL: %s", reason)
	if p != nil {
		t.Fatalf("%s\n%s\n%s", reason, dispatchOutputHeading, p.Output.String())
	}
	t.Fatal(reason)
}
