package accesslogtest

import (
	"fmt"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

const Message = "dispatch: request"

const ShareMessage = "dispatch: caller share"

func Lines(logged string) []string {
	return linesOf(logged, Message)
}

// ShareLines are the share lines of logged, a log written by slog's text handler as cmd/dispatch
// installs it, in order.
func ShareLines(logged string) []string {
	return linesOf(logged, ShareMessage)
}

func linesOf(logged, message string) []string {
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func ShareLine(minute time.Time, kind, caller string, milliseconds int64, share string, total int64) string {
	return fmt.Sprintf(`msg="%s" minute=%s caller_kind=%s caller=%s db_ms=%d share=%s process_db_ms=%d`,
		ShareMessage, minute.UTC().Format(time.RFC3339), kind, caller, milliseconds, share, total)
}

// Charge is one charge a ledger made, as accesslog.Shares.OnChargeForTest hands it on.
type Charge struct {
	Kind, Key    string
	Milliseconds int64
}

var timings = regexp.MustCompile(` status=\d+ elapsed_ms=\d+ bytes=\d+ db_ms=(\d+) db_calls=(\d+) db_wait_ms=(\d+) roster_wait_ms=(\d+)(?: |$)`)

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
