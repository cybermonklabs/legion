//go:build multiprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// cgroupDir is where a container reads its own cgroup v2 files.
const cgroupDir = "/sys/fs/cgroup"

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
