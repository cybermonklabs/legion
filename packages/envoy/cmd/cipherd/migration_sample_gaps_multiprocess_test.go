//go:build multiprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A monitor records each gap that leaves its observation UNKNOWN, measured as its own verdict
// measures it, so a gapped run says where the time went: before the query was sent, on the way to
// the server, in the server or on the way back, beside how the test container's and the PostgreSQL
// container's stall counters rose over it. The records decide nothing.
const (
	// sampleGapsKept is how many of a monitor's gaps its record keeps whole: its largest, so the
	// one its largest gap names is always among them. It counts the rest.
	sampleGapsKept = 16
	// nearMissGap is the interval a monitor counts as close to raceSampleBound. The count decides
	// nothing.
	nearMissGap = 50 * time.Millisecond
	// cgroupDir is where a container reads its own cgroup v2 files.
	cgroupDir = "/sys/fs/cgroup"
)

// stallFiles are the cgroup v2 files stallCounters come from, in the order a monitor's query reads
// them on the server.
var stallFiles = [...]string{"cpu.stat", "cpu.pressure", "memory.pressure", "io.pressure"}

// stallCounters are the cumulative cgroup v2 counters a gap's record compares across the gap: how
// often and how long the CPU quota throttled the cgroup and the CPU it used (cpu.stat), and how
// long some or all of its tasks stalled on CPU, memory and I/O (each pressure file's totals). Every
// time is in microseconds.
var stallCounters = [...]struct{ file, line, field string }{
	{"cpu.stat", "nr_throttled", ""},
	{"cpu.stat", "throttled_usec", ""},
	{"cpu.stat", "usage_usec", ""},
	{"cpu.pressure", "some", "total"},
	{"cpu.pressure", "full", "total"},
	{"memory.pressure", "some", "total"},
	{"memory.pressure", "full", "total"},
	{"io.pressure", "some", "total"},
	{"io.pressure", "full", "total"},
}

// runtimeHistograms are the driver's own stalls a gap's record compares across the gap: its
// stop-the-world GC pauses and how long its runnable goroutines waited for a thread.
var runtimeHistograms = [...]string{"/sched/pauses/total/gc:seconds", "/sched/latencies:seconds"}

var (
	errNoReading         = errors.New("no reading at that end of the gap")
	errNoEarlierReading  = errors.New("no earlier reading to compare with")
	errUnsupportedMetric = errors.New("this Go runtime does not report it")
	errStallFileTooLong  = errors.New("longer than the reader's buffer")
	errServerFileGone    = errors.New("the PostgreSQL server read no such file in this sample")
	errNoBackendRow      = errors.New("the sample read no backend row, so the server gave no counters")
	// errServerFilesRefused is why a monitor whose role may not read server files reads none of
	// stallFiles there.
	errServerFilesRefused = errors.New("postgres counters unreadable: the monitor's role may not read server files (pg_read_file needs EXECUTE and pg_read_server_files, which a superuser has)")
)

// stallCounterName names counter i in a record: its file, its line and its field.
func stallCounterName(i int) string {
	c := stallCounters[i]
	return strings.TrimSpace(c.file + " " + c.line + " " + c.field)
}

// stallCounterAbsent is why counter i has no value in a file that was read without it.
var stallCounterAbsent = func() (absent [len(stallCounters)]error) {
	for i, c := range stallCounters {
		absent[i] = fmt.Errorf("%s has no %s", c.file, strings.TrimSpace(c.line+" "+c.field))
	}
	return absent
}()

// counterReading is one reading of stallCounters: each counter's value, or the error that left it
// unread. A counter neither read nor refused was not asked for.
type counterReading struct {
	value   [len(stallCounters)]uint64
	read    [len(stallCounters)]bool
	missing [len(stallCounters)]error
}

// parse reads file's counters from its content.
func (r *counterReading) parse(file string, content []byte) {
	for i, c := range stallCounters {
		if c.file != file {
			continue
		}
		r.value[i], r.read[i] = stallValue(content, c.line, c.field)
		r.missing[i] = nil
		if !r.read[i] {
			r.missing[i] = stallCounterAbsent[i]
		}
	}
}

// refuse leaves file's counters unread, for err.
func (r *counterReading) refuse(file string, err error) {
	for i, c := range stallCounters {
		if c.file == file {
			r.value[i], r.read[i], r.missing[i] = 0, false, err
		}
	}
}

// stallValue is the counter on content's line that starts with line: the number after it, or,
// with field, the number of its field=number pair.
func stallValue(content []byte, line, field string) (uint64, bool) {
	for rest := content; len(rest) > 0; {
		var text []byte
		text, rest, _ = bytes.Cut(rest, []byte("\n"))
		key, values, _ := bytes.Cut(text, []byte(" "))
		if string(key) != line {
			continue
		}
		if field == "" {
			return parseCounter(values)
		}
		for len(values) > 0 {
			var pair []byte
			pair, values, _ = bytes.Cut(values, []byte(" "))
			if name, value, ok := bytes.Cut(pair, []byte("=")); ok && string(name) == field {
				return parseCounter(value)
			}
		}
		return 0, false
	}
	return 0, false
}

func parseCounter(b []byte) (uint64, bool) {
	value, err := strconv.ParseUint(string(bytes.TrimSpace(b)), 10, 64)
	return value, err == nil
}

// counterDeltas is how much each counter of one group rose over a gap, by name, and why any other
// has no number: a counter that could not be read is never a 0.
type counterDeltas struct {
	Deltas  map[string]uint64 `json:"deltas,omitempty"`
	Missing map[string]string `json:"missing,omitempty"`
}

func (d *counterDeltas) miss(name string, err error) {
	if d.Missing == nil {
		d.Missing = map[string]string{}
	}
	d.Missing[name] = err.Error()
}

// deltas is how much each counter rose from r to end, or why it has no number.
func (r counterReading) deltas(end counterReading) counterDeltas {
	var d counterDeltas
	for i := range stallCounters {
		name := stallCounterName(i)
		switch {
		case !r.read[i]:
			d.miss(name, cmp.Or(r.missing[i], errNoReading))
		case !end.read[i]:
			d.miss(name, cmp.Or(end.missing[i], errNoReading))
		case end.value[i] < r.value[i]:
			d.miss(name, fmt.Errorf("fell from %d to %d, as a restarted counter does", r.value[i], end.value[i]))
		default:
			if d.Deltas == nil {
				d.Deltas = map[string]uint64{}
			}
			d.Deltas[name] = end.value[i] - r.value[i]
		}
	}
	return d
}

// histogramStep is how one cumulative runtime histogram grew between two readings: the events it
// counted and the bounds of the highest bucket that rose, or why the growth is unknown.
type histogramStep struct {
	known        bool
	missing      error
	count        uint64
	lower, upper float64
}

// then is s followed by next: their counts added and the higher of their highest buckets.
func (s histogramStep) then(next histogramStep) histogramStep {
	switch {
	case !s.known:
		return s
	case !next.known:
		return next
	}
	if next.count > 0 && (s.count == 0 || next.upper > s.upper) {
		s.lower, s.upper = next.lower, next.upper
	}
	s.count += next.count
	return s
}

// histogramDelta is a histogramStep over a gap, in a record.
type histogramDelta struct {
	Count uint64 `json:"count"`
	// HighestUpperMS is the upper bound of the highest bucket that rose. The histogram's last
	// bucket has no upper bound, so when it rose HighestAboveMS holds its lower bound instead.
	HighestUpperMS float64 `json:"highest_bucket_upper_ms,omitempty"`
	HighestAboveMS float64 `json:"highest_bucket_above_ms,omitempty"`
}

// driverDeltas is the test container's counterDeltas and the driver's runtimeHistograms over a gap.
type driverDeltas struct {
	counterDeltas
	Runtime map[string]histogramDelta `json:"runtime,omitempty"`
}

// addRuntime adds the growth of each of runtimeHistograms over a gap.
func (d *driverDeltas) addRuntime(steps [len(runtimeHistograms)]histogramStep) {
	for i, name := range runtimeHistograms {
		s := steps[i]
		if !s.known {
			d.miss(name, cmp.Or(s.missing, errNoReading))
			continue
		}
		delta := histogramDelta{Count: s.count}
		switch {
		case s.count == 0:
		case math.IsInf(s.upper, 1):
			delta.HighestAboveMS = s.lower * 1000
		default:
			delta.HighestUpperMS = s.upper * 1000
		}
		if d.Runtime == nil {
			d.Runtime = map[string]histogramDelta{}
		}
		d.Runtime[name] = delta
	}
}

// driverReading is what driverStalls read once: the test container's stallCounters, and how each
// of runtimeHistograms grew since its reader's previous reading.
type driverReading struct {
	cgroup  counterReading
	runtime [len(runtimeHistograms)]histogramStep
}

// driverStalls reads the test container's stallCounters and the driver's runtimeHistograms. It
// keeps one buffer, one metrics sample of each histogram and each histogram's previous counts, so a
// reading after each sample costs four small file reads and allocates next to nothing; runtime/metrics
// reads the histograms without stopping the world, as runtime.ReadMemStats would.
type driverStalls struct {
	paths    [len(stallFiles)]string
	buf      []byte
	samples  []metrics.Sample
	previous [len(runtimeHistograms)][]uint64
}

func newDriverStalls(dir string) *driverStalls {
	d := &driverStalls{buf: make([]byte, 4096), samples: make([]metrics.Sample, len(runtimeHistograms))}
	for i, file := range stallFiles {
		d.paths[i] = filepath.Join(dir, file)
	}
	for i, name := range runtimeHistograms {
		d.samples[i].Name = name
	}
	return d
}

func (d *driverStalls) read(into *driverReading) {
	for i, file := range stallFiles {
		content, err := d.file(d.paths[i])
		if err != nil {
			into.cgroup.refuse(file, err)
			continue
		}
		into.cgroup.parse(file, content)
	}
	metrics.Read(d.samples)
	for i, s := range d.samples {
		into.runtime[i] = d.step(i, s.Value)
	}
}

// file is path's content, in the reader's buffer until its next read.
func (d *driverStalls) file(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for n := 0; ; {
		read, err := f.Read(d.buf[n:])
		n += read
		switch {
		case err == io.EOF:
			return d.buf[:n], nil
		case err != nil:
			return nil, err
		case n == len(d.buf):
			return nil, fmt.Errorf("%s: %w", path, errStallFileTooLong)
		}
	}
}

// step is how histogram i grew since the previous reading. runtime/metrics overwrites v's counts
// at the next read, so the reader keeps a copy of its own.
func (d *driverStalls) step(i int, v metrics.Value) histogramStep {
	if v.Kind() != metrics.KindFloat64Histogram {
		return histogramStep{missing: errUnsupportedMetric}
	}
	h := v.Float64Histogram()
	previous := d.previous[i]
	if len(previous) != len(h.Counts) {
		d.previous[i] = slices.Clone(h.Counts)
		return histogramStep{missing: errNoEarlierReading}
	}
	s := histogramStep{known: true}
	for bucket, count := range h.Counts {
		if count > previous[bucket] {
			s.count += count - previous[bucket]
			s.lower, s.upper = h.Buckets[bucket], h.Buckets[bucket+1]
		}
	}
	copy(previous, h.Counts)
	return s
}

// serverStalls is how a monitor's query has PostgreSQL read its own container's stallCounters:
// each of stallFiles through pg_read_file, or null where unread says why the server cannot.
type serverStalls struct {
	unread [len(stallFiles)]error
}

// serverStallsOf decides, once before a monitor's first sample, which of stallFiles its query
// reads on the server: only those a read here returned, and only when the monitor's role may read
// server files. So no refusal can fail a sample query, which would leave the observation UNKNOWN.
func serverStallsOf(ctx context.Context, conn *pgx.Conn) serverStalls {
	var s serverStalls
	var allowed bool
	err := conn.QueryRow(ctx, `select pg_has_role('pg_read_server_files', 'usage') and has_function_privilege('pg_catalog.pg_read_file(text, boolean)', 'execute')`).Scan(&allowed)
	switch {
	case err != nil:
		err = fmt.Errorf("postgres counters unreadable: the check of the monitor's role failed: %w", err)
	case !allowed:
		err = errServerFilesRefused
	}
	for i, file := range stallFiles {
		if err != nil {
			s.unread[i] = err
			continue
		}
		path := cgroupDir + "/" + file
		var content []byte
		if refused := conn.QueryRow(ctx, `select pg_read_file($1, true)`, path).Scan(&content); refused != nil {
			s.unread[i] = fmt.Errorf("postgres counters unreadable: pg_read_file(%s): %w", path, refused)
		} else if content == nil {
			s.unread[i] = fmt.Errorf("%s is not on the PostgreSQL server", path)
		}
	}
	return s
}

// sampleColumns ends a monitor's select list: stallFiles as the server reads them, the arrival of
// the query's Bind, its Execute's statement start, and, last so that it is read after every other
// column, the server's clock.
func (s serverStalls) sampleColumns() string {
	var b strings.Builder
	for i, file := range stallFiles {
		if s.unread[i] != nil {
			b.WriteString(",\n\tnull::text")
			continue
		}
		fmt.Fprintf(&b, ",\n\t(select pg_read_file('%s/%s', true))", cgroupDir, file)
	}
	b.WriteString(",\n\ttransaction_timestamp(), statement_timestamp(), clock_timestamp()")
	return b.String()
}

// serverFiles is one answer's stallFiles, nil where the server read none.
type serverFiles [len(stallFiles)][]byte

// reading is the server's stallCounters in one answer's files.
func (s serverStalls) reading(files serverFiles) counterReading {
	var r counterReading
	for i, file := range stallFiles {
		switch {
		case s.unread[i] != nil:
			r.refuse(file, s.unread[i])
		case files[i] == nil:
			r.refuse(file, errServerFileGone)
		default:
			r.parse(file, files[i])
		}
	}
	return r
}

// noRowReading is the server's counters for an answer with no row.
func noRowReading() counterReading {
	var r counterReading
	for _, file := range stallFiles {
		r.refuse(file, errNoBackendRow)
	}
	return r
}

// sampleClock is one monitor query: its connection's transaction status just before the driver
// sent it, when the driver sent it and read its whole answer, and on the server's clock when its
// Bind arrived, which starts the sample's own transaction, when its Execute started the statement,
// and its last column's clock, each zero when the answer had no row; its failure, the phase the
// monitor named from it, and the counters read beside it.
type sampleClock struct {
	txStatus                     byte
	sent, read                   time.Time
	bound                        time.Time
	statementStart, statementEnd time.Time
	failure                      string
	phase                        string
	driver                       driverReading
	server                       counterReading
}

// sampleGap is one gap that leaves a monitor's observation UNKNOWN, as that monitor's verdict
// measures it: two samples more than raceSampleBound apart, or a stretch with a failed sample in
// it. Open says why a gap never closed, because the monitor ended inside it.
type sampleGap struct {
	Monitor       string         `json:"monitor"`
	Scenario      string         `json:"scenario,omitempty"`
	Start         time.Time      `json:"start,omitzero"`
	End           time.Time      `json:"end,omitzero"`
	Milliseconds  float64        `json:"ms,omitempty"`
	Open          string         `json:"open,omitempty"`
	PhaseAtStart  string         `json:"phase_at_start,omitempty"`
	PhaseAtEnd    string         `json:"phase_at_end,omitempty"`
	Split         *gapSplit      `json:"split,omitempty"`
	FailedSamples []failedSample `json:"failed_samples,omitempty"`
	FailedUnkept  int            `json:"failed_samples_unkept,omitempty"`
	Driver        *driverDeltas  `json:"driver_counters,omitempty"`
	Postgres      *counterDeltas `json:"postgres_counters,omitempty"`
}

// gapSplit is where a gap's time went, in four parts: tick to send, the driver's time before it
// sent the query that ends the gap, a late or missed tick and any stall of the driver included;
// send to the server's transaction_timestamp(), the way to the server; the server's time, from
// transaction_timestamp() to the clock_timestamp() of the query's last column; and the return, from
// that clock to the driver's read of the whole answer. For the closed-set monitor, whose gap runs
// from one send to the next, the query is the one sent at the gap's start, and tick to send runs
// from its read to the next send. Send to the server and the return cross the driver's and the
// server's clocks. Residual is the gap less every part it has.
//
// The server's time starts at transaction_timestamp(), not statement_timestamp(): the driver sends
// a query's Bind and Execute together, and the server sets statement_timestamp() again at the
// Execute, after the Bind has waited for every lock of the statement's plan, so from
// statement_timestamp() a server's lock wait would read as the way to the server.
// BindToStatementMS, from transaction_timestamp() to statement_timestamp(), measures that wait
// inside the server's time. transaction_timestamp() is the Bind's arrival only when the query runs
// alone in the implicit transaction its Bind starts, so no monitor wraps one in a BEGIN, and a
// split whose connection was in a transaction before the send, whose transaction started more than
// a millisecond before the send, or whose server times run out of order is Known false: it keeps
// its values, and Unknown says why.
type gapSplit struct {
	TickToSendMS      float64  `json:"tick_to_send_ms"`
	SendToServerMS    *float64 `json:"send_to_transaction_start_ms,omitempty"`
	ServerMS          *float64 `json:"server_ms,omitempty"`
	BindToStatementMS *float64 `json:"bind_to_statement_start_ms,omitempty"`
	ReturnMS          *float64 `json:"return_ms,omitempty"`
	ResidualMS        float64  `json:"residual_ms"`
	Known             bool     `json:"split_known"`
	Unknown           string   `json:"split_unknown,omitempty"`
}

// splitOf splits a gap of length gap whose query is q and whose tick to send is tick.
func splitOf(gap, tick time.Duration, q sampleClock) *gapSplit {
	s := &gapSplit{TickToSendMS: milliseconds(tick)}
	parts := tick
	switch {
	case q.failure != "":
		s.Unknown = "the query failed, so the server gave no times"
	case q.statementStart.IsZero():
		s.Unknown = "the answer had no row, so the server gave no times"
	default:
		send, server, back := q.bound.Sub(q.sent), q.statementEnd.Sub(q.bound), q.read.Sub(q.statementEnd)
		s.SendToServerMS, s.ServerMS, s.ReturnMS = new(milliseconds(send)), new(milliseconds(server)), new(milliseconds(back))
		s.BindToStatementMS = new(milliseconds(q.statementStart.Sub(q.bound)))
		parts += send + server + back
		switch {
		case q.txStatus != 'I':
			s.Unknown = fmt.Sprintf("the connection's transaction status before the send was %q, not idle", q.txStatus)
		case q.bound.Before(q.sent.Add(-time.Millisecond)):
			s.Unknown = "transaction_timestamp() is more than 1 ms before the send, so the query did not run alone in the implicit transaction its Bind starts"
		case q.statementStart.Before(q.bound) || q.statementEnd.Before(q.statementStart):
			s.Unknown = "transaction_timestamp(), statement_timestamp() and clock_timestamp() run out of order"
		default:
			s.Known = true
		}
	}
	s.ResidualMS = milliseconds(gap - parts)
	return s
}

// failedSample is one sample query that failed in a gap: when it was sent, how long it took, and its
// error, which carries no row's content.
type failedSample struct {
	Sent         time.Time `json:"sent"`
	Milliseconds float64   `json:"ms"`
	Error        string    `json:"error"`
}

// sampleGaps is one monitor's gap records: the sampleGapsKept largest of the gaps that leave its
// observation UNKNOWN, by start, the count of the rest, the gap it ended inside, if any, and how
// many of its intervals were longer than nearMissGap.
type sampleGaps struct {
	Records    []sampleGap `json:"records,omitempty"`
	Unkept     int         `json:"unkept"`
	Open       *sampleGap  `json:"open,omitempty"`
	NearMisses int         `json:"intervals_over_50ms"`
}

// keep adds r, keeping the sampleGapsKept largest records.
func (g *sampleGaps) keep(r sampleGap) {
	if len(g.Records) == sampleGapsKept {
		g.Unkept++
		smallest := 0
		for i, kept := range g.Records {
			if kept.Milliseconds < g.Records[smallest].Milliseconds {
				smallest = i
			}
		}
		if r.Milliseconds <= g.Records[smallest].Milliseconds {
			return
		}
		g.Records[smallest] = r
	} else {
		g.Records = append(g.Records, r)
	}
	slices.SortFunc(g.Records, func(a, b sampleGap) int { return a.Start.Compare(b.Start) })
}

// answeredGaps records the gaps of a monitor whose gap runs from one answered sample's read to the
// next's, as raceLocks.observe and unrelatedLocks.observe measure MaxGapMS: a gap longer than
// raceSampleBound, or one with a failed query in it, which QueryErrors counts.
type answeredGaps struct {
	sampleGaps
	monitor, scenario string
	last              sampleClock
	answered          bool
	failed            []failedSample
	failedUnkept      int
	// runtime is how runtimeHistograms grew from the last answered sample's reading.
	runtime [len(runtimeHistograms)]histogramStep
}

// fail adds a sample whose query failed.
func (g *answeredGaps) fail(c sampleClock) {
	g.grow(c)
	if len(g.failed) == sampleGapsKept {
		g.failedUnkept++
		return
	}
	g.failed = append(g.failed, failedSample{Sent: c.sent, Milliseconds: milliseconds(c.read.Sub(c.sent)), Error: c.failure})
}

// answer adds an answered sample, which closes the gap since the last one.
func (g *answeredGaps) answer(c sampleClock) {
	g.grow(c)
	failed := len(g.failed) > 0
	switch {
	case g.answered:
		gap := c.read.Sub(g.last.read)
		if gap > nearMissGap {
			g.NearMisses++
		}
		if gap > raceSampleBound || failed {
			g.keep(g.closing(g.last.read, c))
		}
	case failed:
		g.keep(g.closing(g.failed[0].Sent, c))
	}
	g.last, g.answered, g.failed, g.failedUnkept = c, true, nil, 0
	for i := range g.runtime {
		g.runtime[i] = histogramStep{known: true}
	}
}

func (g *answeredGaps) grow(c sampleClock) {
	for i := range g.runtime {
		g.runtime[i] = g.runtime[i].then(c.driver.runtime[i])
	}
}

// closing is the record of the gap from start to c's read.
func (g *answeredGaps) closing(start time.Time, c sampleClock) sampleGap {
	gap := c.read.Sub(start)
	driver := driverDeltas{counterDeltas: g.last.driver.cgroup.deltas(c.driver.cgroup)}
	driver.addRuntime(g.runtime)
	postgres := g.last.server.deltas(c.server)
	return sampleGap{Monitor: g.monitor, Scenario: g.scenario, Start: start, End: c.read, Milliseconds: milliseconds(gap),
		PhaseAtStart: g.last.phase, PhaseAtEnd: c.phase, Split: splitOf(gap, c.sent.Sub(start), c),
		FailedSamples: g.failed, FailedUnkept: g.failedUnkept, Driver: &driver, Postgres: &postgres}
}

// end records the gap the monitor ended inside: after a failed sample, or, when running says so,
// while the statement it watches still ran.
func (g *answeredGaps) end(running string) {
	var why []string
	if len(g.failed) > 0 {
		why = append(why, "its last sample failed")
	}
	if running != "" {
		why = append(why, running)
	}
	if len(why) == 0 {
		return
	}
	start := g.last.read
	if !g.answered && len(g.failed) > 0 {
		start = g.failed[0].Sent
	}
	g.Open = &sampleGap{Monitor: g.monitor, Scenario: g.scenario, Start: start, Open: strings.Join(why, "; "), PhaseAtStart: g.last.phase,
		FailedSamples: g.failed, FailedUnkept: g.failedUnkept}
}

// closedGapRecords records the gaps closedSampleGaps judges in from..through: each pair of
// consecutive samples that reaches into it and is more than raceSampleBound apart or holds a failed
// sample, where a gap runs from one sample's At, taken before its query, to the next's. When the
// samples do not cover from..through, closedSampleGaps judges no pair, and the record is the open
// gap at the uncovered end.
func closedGapRecords(samples []closedSnapshot, from, through time.Time) sampleGaps {
	var g sampleGaps
	switch {
	case len(samples) == 0 || from.IsZero() || through.IsZero():
		g.Open = &sampleGap{Monitor: "closed", Start: from, End: through, Open: "no samples, or no window to judge"}
		return g
	case samples[0].At.After(from):
		g.Open = &sampleGap{Monitor: "closed", Start: from, End: samples[0].At, Open: "no sample at or before the window's start", PhaseAtEnd: closedPhase(samples[0])}
		return g
	case samples[len(samples)-1].At.Before(through):
		last := samples[len(samples)-1]
		g.Open = &sampleGap{Monitor: "closed", Start: last.At, Open: "the monitor's last sample is before the window's end, " + through.Format(time.RFC3339Nano), PhaseAtStart: closedPhase(last)}
		return g
	}
	for i := 1; i < len(samples); i++ {
		previous, s := samples[i-1], samples[i]
		if s.At.Before(from) || previous.At.After(through) {
			continue
		}
		gap := s.At.Sub(previous.At)
		if gap > nearMissGap {
			g.NearMisses++
		}
		if gap > raceSampleBound || previous.Error || s.Error {
			g.keep(closedGap(previous, s))
		}
	}
	return g
}

// closedGap is the record of the gap between two consecutive closed-set samples.
func closedGap(previous, s closedSnapshot) sampleGap {
	gap := s.At.Sub(previous.At)
	q := previous.clock
	r := sampleGap{Monitor: "closed", Start: previous.At, End: s.At, Milliseconds: milliseconds(gap),
		PhaseAtStart: closedPhase(previous), PhaseAtEnd: closedPhase(s), Split: splitOf(gap, s.At.Sub(q.read), q)}
	for _, sample := range []closedSnapshot{previous, s} {
		if sample.Error {
			r.FailedSamples = append(r.FailedSamples, failedSample{Sent: sample.At, Milliseconds: milliseconds(sample.clock.read.Sub(sample.At)), Error: sample.clock.failure})
		}
	}
	driver := driverDeltas{counterDeltas: q.driver.cgroup.deltas(s.clock.driver.cgroup)}
	driver.addRuntime(s.clock.driver.runtime)
	postgres := q.server.deltas(s.clock.server)
	r.Driver, r.Postgres = &driver, &postgres
	return r
}

// closedPhase is whether a closed-set build or cleanup statement ran in a sample.
func closedPhase(s closedSnapshot) string {
	for _, b := range s.Sessions {
		if b.Build {
			return "closed-set-build-or-cleanup"
		}
	}
	return "no-closed-set-build-or-cleanup"
}

// sampleInjection is a stall the self-test adds to the next sample a monitor takes: delay holds the
// monitor before it sends the query, and serverSleep runs the query in a statement that first
// sleeps that long on the server. A monitor no test sends one to samples as it would without it.
type sampleInjection struct{ delay, serverSleep time.Duration }

// statement is query as the injected sample sends it. The lateral reference runs the sleep before
// the query's own columns, so the clock its last column reads comes after the sleep.
func (i sampleInjection) statement(query string) string {
	if i.serverSleep <= 0 {
		return query
	}
	return fmt.Sprintf("select sampled.* from (select 1 from pg_sleep(%g)) slept(v), lateral (select * from (%s) q where slept.v = 1) sampled", i.serverSleep.Seconds(), query)
}

// injected is the stall a test sent for the next sample, if any.
func injected(inject <-chan sampleInjection) sampleInjection {
	select {
	case i := <-inject:
		return i
	default:
		return sampleInjection{}
	}
}

// clockAt is an answered sample read at read on an idle connection, sent 10 ms before: 1 ms to its
// Bind's arrival, 1 ms more to its Execute's statement start, a statement of 5 ms, and 3 ms back.
func clockAt(read time.Time) sampleClock {
	sent := read.Add(-10 * time.Millisecond)
	return sampleClock{txStatus: 'I', sent: sent, bound: sent.Add(time.Millisecond), statementStart: sent.Add(2 * time.Millisecond), statementEnd: sent.Add(7 * time.Millisecond), read: read}
}

// A split is known only for a query that ran alone in the implicit transaction its Bind started: a
// connection in a transaction before the send, a transaction that started more than a millisecond
// before the send, or server times out of order leave it unknown, its values kept and why named.
func TestASplitIsKnownOnlyInTheSamplesOwnTransaction(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*sampleClock)
		known  bool
	}{
		{"its own implicit transaction", func(*sampleClock) {}, true},
		{"a Bind a millisecond before the send, as two clocks may differ", func(q *sampleClock) { q.bound = q.sent.Add(-time.Millisecond) }, true},
		{"a connection in a transaction before the send", func(q *sampleClock) { q.txStatus = 'T' }, false},
		{"a transaction begun a second before the send", func(q *sampleClock) { q.bound = q.sent.Add(-time.Second) }, false},
		{"a statement that starts before its transaction", func(q *sampleClock) { q.statementStart = q.bound.Add(-time.Microsecond) }, false},
		{"a clock before its statement's start", func(q *sampleClock) { q.statementEnd = q.statementStart.Add(-time.Microsecond) }, false},
	} {
		q := clockAt(time.Unix(5000, 0))
		c.change(&q)
		s := splitOf(20*time.Millisecond, 10*time.Millisecond, q)
		if s.Known != c.known || (s.Unknown == "") != c.known || s.ServerMS == nil || *s.ServerMS != milliseconds(q.statementEnd.Sub(q.bound)) || *s.BindToStatementMS != milliseconds(q.statementStart.Sub(q.bound)) {
			t.Errorf("%s: split %s; want known %t with its values kept", c.name, fieldsOf(map[string]any{"split": s}), c.known)
		}
	}
}

// A gap at the bound leaves no record. A gap over it, with a failed query in it, is recorded with
// its split, from the synthetic times, and how each counter rose between the samples on either
// side; a counter one reading lacks is named missing with that reading's error, never a 0.
func TestAGapOverTheBoundIsRecordedWithItsSplitAndCounters(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	unread := errors.New("open /sys/fs/cgroup/memory.pressure: no such file or directory")
	reading := func(throttled, usage uint64, runtime ...histogramStep) driverReading {
		var r driverReading
		r.cgroup.parse("cpu.stat", fmt.Appendf(nil, "usage_usec %d\nuser_usec 1\nnr_periods 9\nnr_throttled %d\nthrottled_usec %d\n", usage, throttled, throttled*1000))
		r.cgroup.parse("cpu.pressure", []byte("some avg10=0.00 avg60=0.00 avg300=0.00 total=100\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=40\n"))
		r.cgroup.refuse("memory.pressure", unread)
		r.cgroup.parse("io.pressure", []byte("some avg10=0.00 avg60=0.00 avg300=0.00 total=7\n"))
		for i := range r.runtime {
			r.runtime[i] = histogramStep{known: true}
		}
		copy(r.runtime[:], runtime)
		return r
	}
	refused := serverStalls{}
	for i := range refused.unread {
		refused.unread[i] = errServerFilesRefused
	}
	sample := func(c sampleClock, d driverReading) sampleClock {
		c.driver, c.server = d, refused.reading(serverFiles{})
		return c
	}
	w := raceLocks{GapsOverBound: answeredGaps{monitor: "locks", scenario: "maintenance-long-runner"}}
	w.answer(raceSample{}, sample(clockAt(at(0)), reading(5, 1000)))
	w.answer(raceSample{}, sample(clockAt(at(100)), reading(5, 2000)))
	if len(w.GapsOverBound.Records) != 0 || w.MaxGapMS != 100 {
		t.Fatalf("a gap of exactly raceSampleBound: max gap %v ms, records %+v; want no record", w.MaxGapMS, w.GapsOverBound.Records)
	}
	w.fail(sample(sampleClock{sent: at(150), read: at(160), failure: "conn busy"}, reading(6, 2500, histogramStep{known: true}, histogramStep{known: true, count: 1, lower: 0.001953125, upper: 0.00390625})))
	w.answer(raceSample{}, sample(clockAt(at(400)), reading(8, 4000, histogramStep{missing: errUnsupportedMetric}, histogramStep{known: true, count: 2, lower: 0.00048828125, upper: 0.0009765625})))
	got := w.finish("stopped")
	if got.MaxGapMS != 300 || got.QueryErrors != 1 || got.GapsOverBound.NearMisses != 2 || got.GapsOverBound.Unkept != 0 || got.GapsOverBound.Open != nil || len(got.GapsOverBound.Records) != 1 {
		t.Fatalf("observed max gap %v ms, %d query errors, gaps %+v; want one record of the 300 ms gap and two intervals over 50 ms", got.MaxGapMS, got.QueryErrors, got.GapsOverBound)
	}
	role := errServerFilesRefused.Error()
	want := sampleGap{
		Monitor: "locks", Scenario: "maintenance-long-runner", Start: at(100), End: at(400), Milliseconds: 300,
		PhaseAtStart: "pre-build", PhaseAtEnd: "pre-build",
		Split:         &gapSplit{TickToSendMS: 290, SendToServerMS: new(1.0), ServerMS: new(6.0), BindToStatementMS: new(1.0), ReturnMS: new(3.0), Known: true},
		FailedSamples: []failedSample{{Sent: at(150), Milliseconds: 10, Error: "conn busy"}},
		Driver: &driverDeltas{
			counterDeltas: counterDeltas{
				Deltas: map[string]uint64{"cpu.stat nr_throttled": 3, "cpu.stat throttled_usec": 3000, "cpu.stat usage_usec": 2000,
					"cpu.pressure some total": 0, "cpu.pressure full total": 0, "io.pressure some total": 0},
				Missing: map[string]string{"memory.pressure some total": unread.Error(), "memory.pressure full total": unread.Error(),
					"io.pressure full total": "io.pressure has no full total", "/sched/pauses/total/gc:seconds": errUnsupportedMetric.Error()},
			},
			Runtime: map[string]histogramDelta{"/sched/latencies:seconds": {Count: 3, HighestUpperMS: 3.90625}},
		},
		Postgres: &counterDeltas{Missing: map[string]string{}},
	}
	for i := range stallCounters {
		want.Postgres.Missing[stallCounterName(i)] = role
	}
	if record := got.GapsOverBound.Records[0]; !reflect.DeepEqual(record, want) {
		t.Errorf("record = %s\nwant %s", fieldsOf(map[string]any{"record": record}), fieldsOf(map[string]any{"record": want}))
	}
	encoded, err := json.Marshal(got.GapsOverBound.Records[0])
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Driver struct {
			Deltas  map[string]json.Number `json:"deltas"`
			Missing map[string]string      `json:"missing"`
		} `json:"driver_counters"`
		Postgres map[string]json.RawMessage `json:"postgres_counters"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, zero := decoded.Driver.Deltas["memory.pressure some total"]; zero || decoded.Driver.Missing["memory.pressure some total"] == "" || decoded.Postgres["deltas"] != nil {
		t.Errorf("the record's JSON reads an unread counter as a number: %s", encoded)
	}
}

// Each monitor keeps its sampleGapsKept largest gaps, by start, its largest among them, and counts
// the rest, so the records it keeps and the rest it counts are every gap over the bound its verdict
// saw.
func TestAMonitorKeepsItsLargestGapsAndCountsTheRest(t *testing.T) {
	t.Parallel()
	gaps := []int{130, 101, 170, 120, 105, 190, 111, 140, 160, 102, 180, 125, 115, 150, 108, 175, 135, 103, 155, 165}
	at := []time.Time{time.Unix(2000, 0)}
	for _, ms := range gaps {
		next := at[len(at)-1].Add(raceSamplePeriod)
		at = append(at, next, next.Add(time.Duration(ms)*time.Millisecond))
	}
	over := 0
	for i := 1; i < len(at); i++ {
		if at[i].Sub(at[i-1]) > raceSampleBound {
			over++
		}
	}
	largest := slices.Sorted(slices.Values(gaps))[len(gaps)-sampleGapsKept:]
	for _, c := range []struct {
		monitor string
		// record feeds the monitor a sample at each of at, and answers its records and, where its
		// verdict measures one, its largest gap.
		record func(at []time.Time) (sampleGaps, *float64)
	}{
		{"race", func(at []time.Time) (sampleGaps, *float64) {
			var w raceLocks
			for _, read := range at {
				w.answer(raceSample{}, clockAt(read))
			}
			got := w.finish("stopped")
			return got.GapsOverBound.sampleGaps, &got.MaxGapMS
		}},
		{"mixed-key", func(at []time.Time) (sampleGaps, *float64) {
			var w unrelatedLocks
			for _, read := range at {
				w.answer(unrelatedSample{}, clockAt(read))
			}
			w.end()
			return w.GapsOverBound.sampleGaps, &w.MaxGapMS
		}},
		{"closed-set", func(at []time.Time) (sampleGaps, *float64) {
			samples := make([]closedSnapshot, len(at))
			for i, sent := range at {
				samples[i] = closedSnapshot{At: sent, clock: clockAt(sent.Add(10 * time.Millisecond))}
			}
			return closedGapRecords(samples, at[0], at[len(at)-1]), nil
		}},
	} {
		t.Run(c.monitor, func(t *testing.T) {
			got, maxGapMS := c.record(at)
			if len(got.Records)+got.Unkept != over || len(got.Records) != sampleGapsKept || got.Open != nil || got.NearMisses != len(gaps) {
				t.Fatalf("kept %d records and counted %d more, with %d intervals over 50 ms and open gap %+v; want %d kept and %d counted of %d gaps over the bound", len(got.Records), got.Unkept, got.NearMisses, got.Open, sampleGapsKept, over-sampleGapsKept, over)
			}
			var kept []int
			for i, r := range got.Records {
				kept = append(kept, int(r.Milliseconds))
				if i > 0 && !r.Start.After(got.Records[i-1].Start) {
					t.Errorf("record %d starts at %s, not after the one before it", i, r.Start)
				}
			}
			if slices.Sort(kept); !slices.Equal(kept, largest) {
				t.Errorf("kept the gaps %v; want the largest, %v", kept, largest)
			}
			if maxGapMS != nil && float64(slices.Max(kept)) != *maxGapMS {
				t.Errorf("kept a largest gap of %d ms beside a verdict's max gap of %v ms", slices.Max(kept), *maxGapMS)
			}
		})
	}
}

// A failed sample is recorded with its error in the gap it leaves, even one under the bound, and
// a monitor that ends after a failed sample, or while the statement it watches still runs, records
// that gap with no end and why. Each of those leaves its verdict UNKNOWN.
func TestAFailedSampleAndAGapThatNeverClosesAreRecorded(t *testing.T) {
	t.Parallel()
	start := time.Unix(3000, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	statement := raceSample{statementPID: 7, phase: scanPhase, runnerClass: 1}
	var w raceLocks
	w.answer(statement, clockAt(at(0)))
	w.fail(sampleClock{sent: at(15), read: at(18), failure: "timeout: context deadline exceeded"})
	w.answer(statement, clockAt(at(40)))
	if records := w.GapsOverBound.Records; len(records) != 1 || records[0].Milliseconds != 40 || len(records[0].FailedSamples) != 1 || records[0].FailedSamples[0].Error != "timeout: context deadline exceeded" {
		t.Fatalf("a failed sample in a 40 ms gap recorded %+v; want that gap with the failure's error", records)
	}
	if got := raceVerdict(raceResult{locks: w}.lockCauses()); got != auditUnknown {
		t.Errorf("a run with a failed sample = %s, want UNKNOWN", got)
	}
	running := w
	if got := running.finish("builder-exit").GapsOverBound.Open; got == nil || !got.Start.Equal(at(40)) || !strings.Contains(got.Open, "still ran") {
		t.Errorf("a monitor that ended while the statement ran recorded open gap %+v; want one from its last sample naming the statement", got)
	}
	failedLast := w
	failedLast.answer(raceSample{}, clockAt(at(60)))
	failedLast.fail(sampleClock{sent: at(70), read: at(75), failure: "conn closed"})
	got := failedLast.finish("builder-exit")
	if open := got.GapsOverBound.Open; open == nil || !open.Start.Equal(at(60)) || !open.End.IsZero() || !strings.Contains(open.Open, "last sample failed") || len(open.FailedSamples) != 1 {
		t.Errorf("a monitor whose last sample failed recorded open gap %+v; want one from its last answer with the failure", open)
	}
	var u unrelatedLocks
	u.answer(unrelatedSample{statement: true, runner: 1}, clockAt(at(0)))
	u.answer(unrelatedSample{statement: true, runner: 1}, clockAt(at(20)))
	u.end()
	if open := u.GapsOverBound.Open; open == nil || !strings.Contains(open.Open, "still ran") || open.PhaseAtStart != "unrelated-statement" {
		t.Errorf("a mixed-key monitor that ended while the unrelated statement ran recorded open gap %+v", open)
	}
	if _, unknown := u.causes(raceResult{}, unrelatedBoot{}); !slices.Contains(unknown, mixedCoverageCause) {
		t.Errorf("a mixed-key monitor that ended inside the statement leaves %q unjudged; want its coverage", unknown)
	}
}

// A closed-set gap runs from one sample's send to the next's, so its query is the one sent at its
// start and its tick to send runs from that query's answer to the next send. Only pairs in the
// judged window count, a failed sample on either side included, and an uncovered window is one
// open record.
func TestClosedGapRecordsSplitFromOneSendToTheNext(t *testing.T) {
	t.Parallel()
	at := time.Unix(4000, 0)
	ms := func(n int) time.Time { return at.Add(time.Duration(n) * time.Millisecond) }
	snapshot := func(sent int, build bool) closedSnapshot {
		c := clockAt(ms(sent + 10))
		s := closedSnapshot{At: ms(sent), clock: c}
		if build {
			s.Sessions = []closedBackend{{Build: true}}
		}
		return s
	}
	failed := snapshot(330, false)
	failed.Error, failed.clock.failure = true, "ERROR: canceling statement due to user request (SQLSTATE 57014)"
	samples := []closedSnapshot{snapshot(0, false), snapshot(20, true), snapshot(170, true), snapshot(190, false), failed, snapshot(350, false)}
	got := closedGapRecords(samples, ms(10), ms(340))
	if len(got.Records) != 3 || got.Unkept != 0 || got.Open != nil || got.NearMisses != 2 {
		t.Fatalf("closed gaps = %+v; want the 150 ms gap, the 140 ms gap the failed sample ends, and the gap it starts", got)
	}
	first := got.Records[0]
	want := &gapSplit{TickToSendMS: 140, SendToServerMS: new(1.0), ServerMS: new(6.0), BindToStatementMS: new(1.0), ReturnMS: new(3.0), Known: true}
	if first.Milliseconds != 150 || !first.Start.Equal(ms(20)) || first.PhaseAtStart != "closed-set-build-or-cleanup" || !reflect.DeepEqual(first.Split, want) {
		t.Errorf("the 150 ms gap = %+v with split %+v; want its query sent at its start and %+v", first, first.Split, want)
	}
	for _, r := range got.Records[1:] {
		if len(r.FailedSamples) != 1 || r.FailedSamples[0].Error != failed.clock.failure {
			t.Errorf("a gap beside the failed sample = %+v; want the failure's error", r)
		}
	}
	if gaps := closedSampleGaps(samples, ms(10), ms(340)); len(gaps) == 0 {
		t.Errorf("closedSampleGaps judged the recorded gaps covered")
	}
	if inside := closedGapRecords(samples, ms(200), ms(320)); len(inside.Records) != 1 || !inside.Records[0].Start.Equal(ms(190)) {
		t.Errorf("the window 200..320 ms recorded %+v; want only the gap that reaches into it", inside.Records)
	}
	if open := closedGapRecords(samples, ms(10), ms(400)).Open; open == nil || !open.Start.Equal(ms(350)) {
		t.Errorf("a window past the last sample recorded open gap %+v; want one from the last sample", open)
	}
}

// The driver reads each counter from its file, or names it missing with the read's error, and its
// runtime histograms' growth only from its second reading on. The server's counters are read only
// from the files the monitor's start found readable, so a refused file is a null column, never a
// failed query.
func TestStallCountersAreReadOrNamedMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"cpu.stat":        "usage_usec 900\nuser_usec 600\nsystem_usec 300\nnr_periods 40\nnr_throttled 3\nthrottled_usec 4500\n",
		"cpu.pressure":    "some avg10=0.00 avg60=0.00 avg300=0.00 total=1200\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=800\n",
		"memory.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=5\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := newDriverStalls(dir)
	var first, second driverReading
	d.read(&first)
	d.read(&second)
	if first.cgroup.value[0] != 3 || first.cgroup.value[1] != 4500 || first.cgroup.value[2] != 900 || first.cgroup.value[3] != 1200 || first.cgroup.value[4] != 800 || first.cgroup.value[5] != 5 {
		t.Errorf("read %+v from the files", first.cgroup)
	}
	if !errors.Is(first.cgroup.missing[7], fs.ErrNotExist) || first.cgroup.read[7] || first.cgroup.missing[6] == nil || first.cgroup.read[6] {
		t.Errorf("a missing file and a missing line read as %v and %v; want each named missing", first.cgroup.missing[7], first.cgroup.missing[6])
	}
	for i, name := range runtimeHistograms {
		if first.runtime[i].known || !second.runtime[i].known {
			t.Errorf("%s: first reading %+v, second %+v; want growth from the second reading on", name, first.runtime[i], second.runtime[i])
		}
	}
	var s serverStalls
	s.unread[3] = errServerFilesRefused
	r := s.reading(serverFiles{[]byte("nr_throttled 1\nthrottled_usec 2\nusage_usec 3\n")})
	if !r.read[0] || r.value[2] != 3 || !errors.Is(r.missing[3], errServerFileGone) || !errors.Is(r.missing[7], errServerFilesRefused) {
		t.Errorf("the server's reading = %+v", r)
	}
	columns := s.sampleColumns()
	if !strings.Contains(columns, "pg_read_file('/sys/fs/cgroup/cpu.stat', true)") || strings.Contains(columns, "io.pressure") || !strings.HasSuffix(columns, "statement_timestamp(), clock_timestamp()") {
		t.Errorf("the sample's columns %q read a refused file, or end with another column than the clock", columns)
	}
}
