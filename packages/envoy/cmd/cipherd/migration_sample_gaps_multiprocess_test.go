//go:build multiprocess

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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
)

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
