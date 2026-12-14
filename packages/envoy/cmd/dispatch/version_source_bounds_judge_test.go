package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The readers and rules of scripts/e2e/version-source-bounds.sh's driver
// (version_source_bounds_test.go, built with -tags bounds): what it reads of the servers' logs, the
// census's lines and its own clock, and how it judges them. They carry no build tag, so the tests
// below hold them to lines in the form each writer writes, in every run of this package's tests.

// The messages the driver reads.
const (
	boundsAccessMessage     = "dispatch: request"
	boundsTimingMessage     = "dispatch: a version write captured its source"
	boundsBatchMessage      = "dispatch: a capture visit committed a batch"
	boundsRetiredMessage    = "dispatch: the capture walker retired capture rows"
	boundsSettleMessage     = "dispatch: a room's settle timer fired"
	boundsCompactionMessage = "dispatch: document compaction sweep"
)

// boundsRoute is a write route the run times, as the access log names it: its method and its
// pattern.
type boundsRoute struct{ method, pattern string }

func (r boundsRoute) String() string { return r.method + " " + r.pattern }

// The write routes the run drives and judges.
var (
	boundsEditRoute   = boundsRoute{"POST", "/api/v1/artifacts/{id}/edits"}
	boundsUploadRoute = boundsRoute{"POST", "/api/v1/issues/{key}/artifacts"}
	boundsKeepRoute   = boundsRoute{"POST", "/api/v1/artifacts/{id}/blocks/{block_id}/keep"}
	boundsWriteRoutes = []boundsRoute{boundsEditRoute, boundsUploadRoute, boundsKeepRoute}
)

// boundsLine is one line a process logged with slog's text handler: its time and its fields.
type boundsLine struct {
	at     time.Time
	fields map[string]string
}

// boundsLines is each line of output whose message is message, oldest first. A line that is no
// slog text line, which a process's output may hold beside them, is no line of any message.
func boundsLines(output, message string) []boundsLine {
	var lines []boundsLine
	for text := range strings.Lines(output) {
		if !strings.Contains(text, `msg="`+message+`"`) {
			continue
		}
		pairs, err := slogTextFields(text)
		if err != nil {
			continue
		}
		fields := make(map[string]string, len(pairs))
		for _, pair := range pairs {
			fields[pair[0]] = pair[1]
		}
		if fields["msg"] != message {
			continue
		}
		at, err := time.Parse(time.RFC3339, fields["time"])
		if err != nil {
			continue
		}
		lines = append(lines, boundsLine{at: at, fields: fields})
	}
	return lines
}

// time is the field name's value read as a time, and whether it is one.
func (l boundsLine) time(name string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, l.fields[name])
	return at, err == nil
}

// number is the field name's value read as an integer, and whether it is one.
func (l boundsLine) number(name string) (int64, bool) {
	n, err := strconv.ParseInt(l.fields[name], 10, 64)
	return n, err == nil
}

// boundsWindow is a span of wall-clock time, both ends included.
type boundsWindow struct{ from, to time.Time }

// overlaps reports whether w and other share a moment. slog writes a time to the millisecond, so
// two windows read from lines that touch within a millisecond share it.
func (w boundsWindow) overlaps(other boundsWindow) bool {
	return !w.to.Before(other.from) && !other.to.Before(w.from)
}

func (w boundsWindow) String() string {
	return fmt.Sprintf("%s..%s", w.from.UTC().Format("15:04:05.000"), w.to.UTC().Format("15:04:05.000"))
}

// boundsAccess is one request the access log logged: its route, status and elapsed_ms.
type boundsAccess struct {
	route   boundsRoute
	status  int
	elapsed float64
}

// boundsAccesses is each request of routes the access log of output logged.
func boundsAccesses(output string, routes []boundsRoute) []boundsAccess {
	var requests []boundsAccess
	for _, line := range boundsLines(output, boundsAccessMessage) {
		route := boundsRoute{line.fields["method"], line.fields["route"]}
		if !slices.Contains(routes, route) {
			continue
		}
		status, statusOK := line.number("status")
		elapsed, elapsedOK := line.number("elapsed_ms")
		if !statusOK || !elapsedOK {
			continue
		}
		requests = append(requests, boundsAccess{route: route, status: int(status), elapsed: float64(elapsed)})
	}
	return requests
}

// boundsCaptureTiming is one version write's capture timing line.
type boundsCaptureTiming struct {
	artifact          string
	version           int64
	prepare, inserted float64
}

// boundsCaptureTimings is every capture timing line of output.
func boundsCaptureTimings(output string) []boundsCaptureTiming {
	var timings []boundsCaptureTiming
	for _, line := range boundsLines(output, boundsTimingMessage) {
		version, versionOK := line.number("version")
		prepare, prepareOK := line.number("prepare_us")
		inserted, insertOK := line.number("insert_us")
		if !versionOK || !prepareOK || !insertOK {
			continue
		}
		timings = append(timings, boundsCaptureTiming{artifact: line.fields["artifact_id"], version: version,
			prepare: float64(prepare), inserted: float64(inserted)})
	}
	return timings
}

// boundsBatch is one batch a capture visit committed: who asked for the visit, the document, the
// units it recorded and its recording transaction's window.
type boundsBatch struct {
	visit, artifact string
	units           []string
	window          boundsWindow
}

// boundsBatches is every capture visit batch line of output.
func boundsBatches(output string) []boundsBatch {
	var batches []boundsBatch
	for _, line := range boundsLines(output, boundsBatchMessage) {
		started, startedOK := line.time("started_at")
		committed, committedOK := line.time("committed_at")
		if !startedOK || !committedOK {
			continue
		}
		batches = append(batches, boundsBatch{visit: line.fields["visit"], artifact: line.fields["artifact_id"],
			units: boundsList(line.fields["units"]), window: boundsWindow{started, committed}})
	}
	return batches
}

// boundsList reads a slice of strings as slog's text handler writes one: [a b c].
func boundsList(value string) []string {
	return strings.Fields(strings.TrimSuffix(strings.TrimPrefix(value, "["), "]"))
}

// boundsCensusRead is one document's read as `census --versions` logs it on stderr
// (logCensusReads): its window, or why it was cut.
type boundsCensusRead struct {
	window  boundsWindow
	unknown string
}

// boundsCensusReads is the read line of each document stderr names, by document.
func boundsCensusReads(stderr string) map[string]boundsCensusRead {
	reads := map[string]boundsCensusRead{}
	for _, line := range boundsLines(stderr, versionCensusReadMessage) {
		started, startedOK := line.time("started_at")
		if !startedOK {
			continue
		}
		read := boundsCensusRead{window: boundsWindow{started, started}, unknown: line.fields["unknown"]}
		if committed, ok := line.time("committed_at"); ok {
			read.window.to = committed
		}
		reads[line.fields["artifact_id"]] = read
	}
	return reads
}

// boundsCensusTotals is the census's last line, `census: versions markdown_versions=… documents=…
// unknown=… outcome=…`, as its fields, and whether stdout holds it.
func boundsCensusTotals(stdout string) (map[string]string, bool) {
	for line := range strings.Lines(stdout) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "census: versions markdown_versions=")
		if !ok {
			continue
		}
		fields := map[string]string{}
		for _, word := range strings.Fields("markdown_versions=" + rest) {
			if key, value, ok := strings.Cut(word, "="); ok {
				fields[key] = value
			}
		}
		return fields, true
	}
	return nil, false
}

// boundsFiring is one firing of a room's settle timer: the room's document, the generation the
// timer was armed at, and when it fired on the server's wall clock.
type boundsFiring struct {
	artifact   string
	generation int64
	at         time.Time
}

// boundsFirings is every settle timer firing line of output.
func boundsFirings(output string) []boundsFiring {
	var firings []boundsFiring
	for _, line := range boundsLines(output, boundsSettleMessage) {
		generation, ok := line.number("generation")
		if !ok {
			continue
		}
		firings = append(firings, boundsFiring{artifact: line.fields["artifact_id"], generation: generation, at: line.at})
	}
	return firings
}

// boundsRoomWrite is one room write paired with the firing it armed and the version its settlement
// committed: the update's send on the driver's clock, the firing on the server process's wall
// clock and the version's commit from PostgreSQL's commit timestamps, all three on the one
// machine the run's Job pod is.
type boundsRoomWrite struct {
	artifact                string
	sent, fired, committed  time.Time
	hasFiring, hasCommitted bool
}

// sendToFiring, firingToCommit and sendToCommit are the room write's spans, in milliseconds.
func (w boundsRoomWrite) sendToFiring() float64 { return milliseconds(w.fired.Sub(w.sent)) }

func (w boundsRoomWrite) firingToCommit() float64 { return milliseconds(w.committed.Sub(w.fired)) }

func (w boundsRoomWrite) sendToCommit() float64 { return milliseconds(w.committed.Sub(w.sent)) }

// paired reports whether the write has both its firing and its commit.
func (w boundsRoomWrite) paired() bool { return w.hasFiring && w.hasCommitted }

// mismatched reports a commit that precedes the firing it is paired with: the clocks, or the
// pairing, do not agree, and no span of the write can be read.
func (w boundsRoomWrite) mismatched() bool { return w.paired() && w.committed.Before(w.fired) }

// pairRoomWrites pairs each update sent to a room with the first firing of that room and the first
// of its versions committed, each at or after the update's send and before the room's next one.
// The run's writer sends a room's next update only once the version of its last has committed, so
// the span between two sends holds that update's firing and commit alone. An update with no firing
// or no commit in its span, a settlement that changed nothing among them, stays unpaired.
func pairRoomWrites(sends map[string][]time.Time, firings []boundsFiring, commits map[string][]time.Time) []boundsRoomWrite {
	firedAt := map[string][]time.Time{}
	for _, firing := range firings {
		firedAt[firing.artifact] = append(firedAt[firing.artifact], firing.at)
	}
	var writes []boundsRoomWrite
	for artifact, sent := range sends {
		fired, committed := sortedTimes(firedAt[artifact]), sortedTimes(commits[artifact])
		sent = sortedTimes(sent)
		for i, at := range sent {
			write := boundsRoomWrite{artifact: artifact, sent: at}
			next := time.Time{}
			if i+1 < len(sent) {
				next = sent[i+1]
			}
			if firing := firstAfter(fired, at, next); firing >= 0 {
				write.fired, write.hasFiring = fired[firing], true
			}
			if commit := firstAfter(committed, at, next); commit >= 0 {
				write.committed, write.hasCommitted = committed[commit], true
			}
			writes = append(writes, write)
		}
	}
	slices.SortFunc(writes, func(a, b boundsRoomWrite) int { return a.sent.Compare(b.sent) })
	return writes
}

// firstAfter is the index of the first of times at or after from and before until, -1 for none; a
// zero until bounds nothing.
func firstAfter(times []time.Time, from, until time.Time) int {
	for i, at := range times {
		if at.Before(from) {
			continue
		}
		if !until.IsZero() && !at.Before(until) {
			return -1
		}
		return i
	}
	return -1
}

func sortedTimes(times []time.Time) []time.Time {
	sorted := slices.Clone(times)
	slices.SortFunc(sorted, time.Time.Compare)
	return sorted
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// percentile is the p-th percentile of values by nearest rank: the smallest value at or above p
// percent of them. It answers NaN for no values.
func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}

// median is the median of values by nearest rank, the lower of the two middle ones.
func median(values []float64) float64 { return percentile(values, 50) }

// spread is how far apart the largest and the smallest of values are, 0 for fewer than two.
func spread(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	return slices.Max(values) - slices.Min(values)
}

// boundsReadings are the percentiles a run reads, fixed before it starts.
type boundsReadings []float64

// parseBoundsReadings reads a comma-separated list of percentiles, each above 0 and at most 100,
// each once, in increasing order.
func parseBoundsReadings(list string) (boundsReadings, error) {
	var readings boundsReadings
	for _, word := range strings.Split(list, ",") {
		p, err := strconv.ParseFloat(strings.TrimSpace(word), 64)
		if err != nil || !(p > 0 && p <= 100) {
			return nil, fmt.Errorf("the percentile %q is no number above 0 and at most 100", word)
		}
		if len(readings) > 0 && p <= readings[len(readings)-1] {
			return nil, fmt.Errorf("the percentiles %q are not in increasing order, each once", list)
		}
		readings = append(readings, p)
	}
	return readings, nil
}

func (r boundsReadings) label(p float64) string { return "p" + strconv.FormatFloat(p, 'f', -1, 64) }

// boundsMargin is the margin row's reading at one percentile: for each pair of rounds, the head's
// percentile of the measured document's write latency less the base's; their median; the
// standalone capture time at that percentile; and the spread of the base's own percentile across
// the pairs, the run's noise.
type boundsMargin struct {
	percentile                    float64
	deltas                        []float64
	medianDelta, capture, noise   float64
	baseByPair, headByPair        []float64
	pass                          bool
}

// judgeMargin judges the margin at percentile p: the median, over the pairs, of the head's write
// latency less the base's must be at most the standalone capture time at p plus the base's own
// spread at p across the pairs. base and head hold each pair's latencies, in pair order; a pair
// either arm wrote nothing in is left out, and no pair at all fails.
func judgeMargin(p float64, base, head [][]float64, capture []float64) boundsMargin {
	margin := boundsMargin{percentile: p, capture: percentile(capture, p)}
	for i := range min(len(base), len(head)) {
		if len(base[i]) == 0 || len(head[i]) == 0 {
			continue
		}
		b, h := percentile(base[i], p), percentile(head[i], p)
		margin.baseByPair, margin.headByPair = append(margin.baseByPair, b), append(margin.headByPair, h)
		margin.deltas = append(margin.deltas, h-b)
	}
	if len(margin.deltas) == 0 || math.IsNaN(margin.capture) {
		margin.medianDelta = math.NaN()
		return margin
	}
	margin.medianDelta, margin.noise = median(margin.deltas), spread(margin.baseByPair)
	margin.pass = margin.medianDelta <= margin.capture+margin.noise
	return margin
}

func (m boundsMargin) String() string {
	return fmt.Sprintf("p%s: median(head-base)=%.1fms over %d pairs (head %s, base %s) <= capture %.1fms + base spread %.1fms: %t",
		strconv.FormatFloat(m.percentile, 'f', -1, 64), m.medianDelta, len(m.deltas), formatMillis(m.headByPair), formatMillis(m.baseByPair),
		m.capture, m.noise, m.pass)
}

func formatMillis(values []float64) string {
	words := make([]string, len(values))
	for i, v := range values {
		words[i] = strconv.FormatFloat(v, 'f', 1, 64)
	}
	return "[" + strings.Join(words, " ") + "]"
}

// boundsResult is one criterion's verdict at an arm, with its evidence.
type boundsResult struct {
	criterion, arm, outcome, evidence string
}

const (
	boundsPass   = "pass"
	boundsFail   = "fail"
	boundsNotRun = "not-run"
)

func (r boundsResult) String() string {
	return fmt.Sprintf("RESULT %s %s %s %s", r.criterion, r.arm, r.outcome, strings.Join(strings.Fields(r.evidence), " "))
}

// passIf is boundsPass where ok holds, else boundsFail.
func passIf(ok bool) string {
	if ok {
		return boundsPass
	}
	return boundsFail
}

func TestBoundsLinesReadEachWritersForm(t *testing.T) {
	t.Parallel()
	output := strings.Join([]string{
		`time=2026-12-14T21:31:14.600Z level=INFO msg="dispatch: request" method=POST route=/api/v1/artifacts/{id}/edits path=/api/v1/artifacts/0f4a107d-c8c2-4f04-b89d-6a5954d411f7/edits caller_kind=session caller=session-bounds host=127.0.0.1:41000 address=127.0.0.1:41000 peer=127.0.0.1 user_agent=Go-http-client/1.1 status=200 elapsed_ms=137 bytes=812 db_ms=41 db_calls=19 db_wait_ms=0 roster_wait_ms=0`,
		`time=2026-12-14T21:31:14.601Z level=INFO msg="dispatch: request" method=GET route=/api/v1/artifacts/{id}/text path=/x caller_kind=user caller=bounds-person host=h address=a peer=p user_agent=u status=200 elapsed_ms=3 bytes=10 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`,
		`time=2026-12-14T21:31:14.700Z level=INFO msg="dispatch: a version write captured its source" artifact_id=0f4a107d-c8c2-4f04-b89d-6a5954d411f7 version=12 prepare_us=4210 insert_us=880`,
		`time=2026-12-14T21:31:15.000Z level=INFO msg="dispatch: a capture visit committed a batch" visit=walker process=p1 build=b1 artifact_id=0f4a107d-c8c2-4f04-b89d-6a5954d411f7 units="[keep:d1 keep:d2]" started_at=2026-12-14T21:31:14.900Z committed_at=2026-12-14T21:31:14.990Z`,
		`time=2026-12-14T21:31:15.100Z level=INFO msg="dispatch: a capture visit committed a batch" visit=on_demand_hook process=p1 build=b1 artifact_id=0f4a107d-c8c2-4f04-b89d-6a5954d411f7 units=[keep:d3] started_at=2026-12-14T21:31:15.050Z committed_at=2026-12-14T21:31:15.090Z`,
		`time=2026-12-14T21:31:16.000Z level=INFO msg="dispatch: a room's settle timer fired" artifact_id=5d0c3a43-28f3-4e1f-9d1e-1b2f1b7a1111 generation=7`,
		`a line no slog handler wrote`,
		`{"time":"2026-12-14T21:31:16Z","msg":"dispatch: request"}`,
	}, "\n") + "\n"

	requests := boundsAccesses(output, boundsWriteRoutes)
	if len(requests) != 1 || requests[0].route != boundsEditRoute || requests[0].status != 200 || requests[0].elapsed != 137 {
		t.Errorf("the access lines read %+v, want the one edit at 200 in 137 ms", requests)
	}
	if timings := boundsCaptureTimings(output); len(timings) != 1 || timings[0].version != 12 || timings[0].prepare != 4210 || timings[0].inserted != 880 {
		t.Errorf("the capture timing lines read %+v, want version 12 at 4210 and 880 us", timings)
	}
	batches := boundsBatches(output)
	if len(batches) != 2 || batches[0].visit != "walker" || !slices.Equal(batches[0].units, []string{"keep:d1", "keep:d2"}) ||
		batches[1].visit != "on_demand_hook" || !slices.Equal(batches[1].units, []string{"keep:d3"}) {
		t.Fatalf("the batch lines read %+v, want the walker's two units and the hook's one", batches)
	}
	if got := batches[0].window.to.Sub(batches[0].window.from); got != 90*time.Millisecond {
		t.Errorf("the walker's batch window is %v long, want 90ms", got)
	}
	if firings := boundsFirings(output); len(firings) != 1 || firings[0].generation != 7 || !firings[0].at.Equal(time.Date(2026, 12, 14, 21, 31, 16, 0, time.UTC)) {
		t.Errorf("the firing lines read %+v, want generation 7 at 21:31:16", firings)
	}

	stderr := `time=2026-12-14T21:31:14.618Z level=INFO msg="dispatch: the version census read a document" artifact_id=a1 started_at=2026-12-14T21:31:14.608Z committed_at=2026-12-14T21:31:14.615Z` + "\n" +
		`time=2026-12-14T21:31:19.700Z level=INFO msg="dispatch: the version census read a document" artifact_id=a2 started_at=2026-12-14T21:31:14.700Z unknown=read_cut` + "\n"
	reads := boundsCensusReads(stderr)
	if read := reads["a1"]; read.unknown != "" || read.window.to.Sub(read.window.from) != 7*time.Millisecond {
		t.Errorf("a1's read is %+v, want a committed 7 ms read", read)
	}
	if read := reads["a2"]; read.unknown != "read_cut" {
		t.Errorf("a2's read is %+v, want read_cut", read)
	}
	totals, found := boundsCensusTotals("census: versions page documents=2 unknown=0 next=none complete=true\ncensus: versions markdown_versions=7 documents=3 unknown=1 outcome=incomplete_with_unknowns\n")
	if !found || totals["unknown"] != "1" || totals["documents"] != "3" {
		t.Errorf("the census totals read %v (%t), want documents=3 unknown=1", totals, found)
	}
}

// Two windows overlap where they share a moment, their ends included; a window that ends before
// another begins does not.
func TestBoundsWindowsOverlapOnlyWhereTheyShareAMoment(t *testing.T) {
	t.Parallel()
	at := func(ms int) time.Time { return time.Date(2026, 12, 14, 0, 0, 0, ms*int(time.Millisecond), time.UTC) }
	write := boundsWindow{at(100), at(200)}
	for _, row := range []struct {
		window boundsWindow
		want   bool
	}{
		{boundsWindow{at(50), at(99)}, false},
		{boundsWindow{at(50), at(100)}, true},
		{boundsWindow{at(150), at(150)}, true},
		{boundsWindow{at(200), at(300)}, true},
		{boundsWindow{at(201), at(300)}, false},
		{boundsWindow{at(0), at(1000)}, true},
	} {
		if got := write.overlaps(row.window); got != row.want {
			t.Errorf("%s overlaps %s: %t, want %t", write, row.window, got, row.want)
		}
	}
}

func TestPercentileIsByNearestRank(t *testing.T) {
	t.Parallel()
	values := []float64{9, 1, 8, 2, 7, 3, 6, 4, 5, 10}
	for _, row := range []struct{ p, want float64 }{{50, 5}, {95, 10}, {99, 10}, {10, 1}, {100, 10}} {
		if got := percentile(values, row.p); got != row.want {
			t.Errorf("p%v of 1..10 is %v, want %v", row.p, got, row.want)
		}
	}
	if got := percentile(nil, 50); !math.IsNaN(got) {
		t.Errorf("p50 of nothing is %v, want NaN", got)
	}
}

func TestBoundsReadingsAreFixedIncreasingPercentiles(t *testing.T) {
	t.Parallel()
	if readings, err := parseBoundsReadings("50,95,99"); err != nil || !slices.Equal(readings, boundsReadings{50, 95, 99}) {
		t.Errorf("50,95,99 reads as %v (%v)", readings, err)
	}
	for _, refused := range []string{"", "95,50", "50,50", "0", "101", "p95"} {
		if readings, err := parseBoundsReadings(refused); err == nil {
			t.Errorf("%q reads as %v, want a refusal", refused, readings)
		}
	}
}

// The margin holds where the head's latency over the base's, by its median across the pairs, is
// no more than the standalone capture time and the base's own spread: a head that captures once
// holds it, and one that captures twice per write does not.
func TestTheMarginHoldsOneCaptureAndRefusesTwo(t *testing.T) {
	t.Parallel()
	pairs := func(offset float64) [][]float64 {
		var rounds [][]float64
		for pair := range 4 {
			var round []float64
			for write := range 40 {
				round = append(round, 100+float64(write%10)+float64(pair)+offset)
			}
			rounds = append(rounds, round)
		}
		return rounds
	}
	capture := make([]float64, 30)
	for i := range capture {
		capture[i] = 20 + float64(i%3)
	}
	base := pairs(0)
	if margin := judgeMargin(95, base, pairs(21), capture); !margin.pass {
		t.Errorf("a head one capture slower fails the margin: %s", margin)
	}
	if margin := judgeMargin(95, base, pairs(42), capture); margin.pass {
		t.Errorf("a head two captures slower holds the margin: %s", margin)
	}
	if margin := judgeMargin(95, [][]float64{nil}, [][]float64{{1}}, capture); margin.pass || len(margin.deltas) != 0 {
		t.Errorf("a run with no pair both arms wrote in holds the margin: %s", margin)
	}
}

// Each room update pairs with the room's first firing and first commit at or after its send and
// before the room's next update. A commit before its firing is a mismatch; an update with no
// firing, or no commit, in its span stays unpaired.
func TestRoomWritesPairWithTheirFiringAndCommit(t *testing.T) {
	t.Parallel()
	at := func(ms int) time.Time { return time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond) }
	sends := map[string][]time.Time{"r1": {at(0), at(4000), at(8000), at(12000)}}
	firings := []boundsFiring{{artifact: "r1", at: at(2010)}, {artifact: "r1", at: at(6020)}, {artifact: "r1", at: at(10050)}, {artifact: "r2", at: at(100)}}
	commits := map[string][]time.Time{"r1": {at(2050), at(10010)}}
	writes := pairRoomWrites(sends, firings, commits)
	if len(writes) != 4 {
		t.Fatalf("the writes paired as %+v, want four", writes)
	}
	if w := writes[0]; !w.paired() || w.mismatched() || w.sendToFiring() != 2010 || w.firingToCommit() != 40 || w.sendToCommit() != 2050 {
		t.Errorf("the first write paired as %+v, want 2010 ms to its firing and 40 ms to its commit", w)
	}
	if w := writes[1]; !w.hasFiring || w.hasCommitted {
		t.Errorf("the second write paired as %+v, want its firing and no commit, since none is in its span", w)
	}
	if w := writes[2]; !w.mismatched() {
		t.Errorf("the third write paired as %+v, want a mismatch: its commit precedes its firing", w)
	}
	if w := writes[3]; w.hasFiring || w.hasCommitted {
		t.Errorf("the fourth write paired as %+v, want neither", w)
	}
}
