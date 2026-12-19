// Package accesslogtest reads Dispatch's access-log lines back in a test: the lines a log holds
// (Lines) and the four timings a line carries after bytes (Timings), in the order accesslog
// writes them. Three packages read them so: accesslog itself, whose tests write the line;
// internal/dispatch/store, whose tracer adds to the timings; and internal/dispatch/api, whose
// routes write the line for real. It also holds what a test of the priorities series
// (accesslog.PrioritiesRequestDurationMetric) times a read with and reads the series back with:
// a writer whose writes take time on a fake clock (SlowWriter) and the reader of one series of a
// histogram's exposition text (HistogramSeries), which accesslog's tests, api's and
// cmd/dispatch's live test share. It is an ordinary package rather than a _test.go file because
// Go cannot share test-only code across packages (internal/logtest says the same), and it imports
// nothing of accesslog, whose own tests import it: they hold Message to accesslog.Message.
package accesslogtest

import (
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// Message is the msg every access-log line carries, accesslog.Message, which accesslog's own
// tests hold this copy to.
const Message = "dispatch: request"

// Lines are the access-log lines of logged, a log written by slog's text handler as cmd/dispatch
// installs it, in order.
func Lines(logged string) []string {
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+Message+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// timings is the run of an access-log line's fields from status on: status, elapsed_ms and bytes
// next to each other, as a production look reads them
// (packages/dispatch/e2e/acceptance/priorities-production.sh), then the four timings, then the
// line's end or its next field.
var timings = regexp.MustCompile(` status=\d+ elapsed_ms=\d+ bytes=\d+ db_ms=(\d+) db_calls=(\d+) db_wait_ms=(\d+) roster_wait_ms=(\d+)(?: |$)`)

// Timings is the four timings an access-log line carries where the line writes them, in their
// order: db_ms, db_calls, db_wait_ms and roster_wait_ms. A line that does not carry them there
// fails t.
func Timings(t testing.TB, line string) [4]int64 {
	t.Helper()
	match := timings.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("access-log line %q does not carry status, elapsed_ms, bytes, db_ms, db_calls, db_wait_ms and roster_wait_ms in one run", line)
	}
	var read [4]int64
	for index := range read {
		read[index], _ = strconv.ParseInt(match[index+1], 10, 64)
	}
	return read
}

// SlowWriter is a response writer whose every Write and Flush takes its time on its fake clock
// before the bytes go, as a slow client's does, so a reply timed to the end of its last write is
// observed at least that long after its route took it. Its ResponseRecorder holds what it was
// sent.
type SlowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
	per   time.Duration
}

// NewSlowWriter is a SlowWriter onto a new httptest.ResponseRecorder whose every Write and Flush
// moves clock on by per.
func NewSlowWriter(clock *clocktest.Fake, per time.Duration) *SlowWriter {
	return &SlowWriter{ResponseRecorder: httptest.NewRecorder(), clock: clock, per: per}
}

func (w *SlowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(w.per)
	return w.ResponseRecorder.Write(body)
}

func (w *SlowWriter) Flush() {
	w.clock.Advance(w.per)
	w.ResponseRecorder.Flush()
}

// Series is one label set of a histogram as its exposition text holds it: how many observations
// it counted and their sum.
type Series struct {
	Count int64
	Sum   float64
}

// HistogramSeries reads the series of the histogram metric whose labels are labels, as the text
// writes them (`{api="v1",form="full",code="2xx"}`), from text, the exposition text a registry
// or /metrics serves, and whether text holds it at all: a label set nothing observed has no
// lines. A count or a sum that does not parse fails t.
func HistogramSeries(t testing.TB, text, metric, labels string) (Series, bool) {
	t.Helper()
	var series Series
	found := false
	for line := range strings.SplitSeq(text, "\n") {
		space := strings.LastIndexByte(line, ' ')
		if space < 0 {
			continue
		}
		var err error
		switch line[:space] {
		case metric + "_count" + labels:
			series.Count, err = strconv.ParseInt(line[space+1:], 10, 64)
			found = true
		case metric + "_sum" + labels:
			series.Sum, err = strconv.ParseFloat(line[space+1:], 64)
		}
		if err != nil {
			t.Fatalf("the histogram sample %q: %v", line, err)
		}
	}
	return series, found
}
