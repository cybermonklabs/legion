package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/streamsink"
)

// fakeStore stands in for one ClickHouse replica: it answers a loss reading's syncs and reads from
// absence rows, waivers and stored coverage held as intervals, computes the coverage read's holes
// for exactly the parts it is asked for, and records what it was asked.
type fakeStore struct {
	mu        sync.Mutex
	absences  []fakeAbsence
	waivers   []fakeWaiver
	covered   map[incarnation][]streamsink.Range
	failOn    string                    // a step ("sync events.gaps", "absences", "coverage", …) that answers 503
	beforeAns func(step string)         // runs, outside the lock, before a step is answered
	asked     []string                  // every step, in order
	buckets   []int                     // the distinct buckets each coverage read asked for
	parts     [][]bucketPart            // the parts each coverage read asked for
	hold      chan struct{}             // when set, the coverage read waits for it or its request's end
	held      func(step string) bool    // which steps hold
	onRequest func(ctx context.Context) // runs for every request, with its context
	// coverageAnswer, when set, is every coverage read's answer, verbatim.
	coverageAnswer string
	// failCoverageAt, when above 0, makes that coverage read (counting from 1) answer 503;
	// coverageReads counts them.
	failCoverageAt, coverageReads int
	// waiversAfterSync are waivers this replica has not fetched yet: a sync of
	// events.gaps_accepted makes them visible.
	waiversAfterSync []fakeWaiver
	// holdIf, when set with hold, holds the coverage reads it returns true for; it runs under mu,
	// so it must not take mu.
	holdIf func(req *http.Request) bool
}

type fakeAbsence struct {
	inc         incarnation
	first, last uint64
	reason      streamsink.LostReason
	found       time.Time
}

type fakeWaiver struct {
	inc         incarnation
	first, last uint64
}

var specTuple = regexp.MustCompile(`\((\d+),(\d+),(\d+)\)`)

func (f *fakeStore) step(body string) string {
	switch {
	case strings.HasPrefix(body, "SYSTEM SYNC REPLICA "):
		return "sync " + strings.Fields(body)[3]
	case body == absencesQuery:
		return "absences"
	case body == waiversQuery:
		return "waivers"
	case body == lossCoverageQuery:
		return "coverage"
	}
	return "unknown: " + body
}

func (f *fakeStore) handle(w http.ResponseWriter, req *http.Request) {
	raw, _ := io.ReadAll(req.Body)
	body := string(raw)
	step := f.step(body)
	f.mu.Lock()
	f.asked = append(f.asked, step)
	before, fail, onRequest := f.beforeAns, f.failOn == step, f.onRequest
	hold := f.hold != nil && ((f.held != nil && f.held(step)) || (step == "coverage" && f.holdIf != nil && f.holdIf(req)))
	if step == "coverage" {
		f.coverageReads++
		fail = fail || f.coverageReads == f.failCoverageAt
	}
	f.mu.Unlock()
	if onRequest != nil {
		onRequest(req.Context())
	}
	if before != nil {
		before(step)
	}
	if hold {
		select {
		case <-f.hold:
		case <-req.Context().Done():
			return
		}
	}
	if fail {
		http.Error(w, step+" failed", http.StatusServiceUnavailable)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch step {
	case "absences":
		for _, a := range f.absences {
			fmt.Fprintf(w, `{"stream":%q,"created_ns":%d,"first_seq":%d,"last_seq":%d,"reason":%q,"found_ms":%d}`+"\n",
				a.inc.stream, a.inc.created, a.first, a.last, a.reason, a.found.UnixMilli())
		}
	case "waivers":
		for _, v := range f.waivers {
			fmt.Fprintf(w, `{"stream":%q,"created_ns":%d,"first_seq":%d,"last_seq":%d}`+"\n", v.inc.stream, v.inc.created, v.first, v.last)
		}
	case "coverage":
		if f.coverageAnswer != "" {
			io.WriteString(w, f.coverageAnswer)
			return
		}
		q := req.URL.Query()
		created, _ := strconv.ParseInt(q.Get("param_c"), 10, 64)
		inc := incarnation{q.Get("param_s"), created}
		var parts []bucketPart
		distinct := map[uint64]bool{}
		for _, m := range specTuple.FindAllStringSubmatch(q.Get("param_spec"), -1) {
			b, _ := strconv.ParseUint(m[1], 10, 64)
			lo, _ := strconv.ParseUint(m[2], 10, 64)
			hi, _ := strconv.ParseUint(m[3], 10, 64)
			parts = append(parts, bucketPart{b, lo, hi})
			distinct[b] = true
		}
		f.buckets = append(f.buckets, len(distinct))
		f.parts = append(f.parts, parts)
		covered := unionRanges(f.covered[inc])
		for _, p := range parts {
			want := []streamsink.Range{{First: p.bucket*bucketSize + p.lo, Last: p.bucket*bucketSize + p.hi}}
			holes := subtractRanges(want, covered)
			if len(holes) == 0 {
				continue
			}
			var starts, ends []string
			for _, h := range holes {
				starts = append(starts, strconv.FormatUint(h.First-p.bucket*bucketSize, 10))
				ends = append(ends, strconv.FormatUint(h.Last-p.bucket*bucketSize, 10))
			}
			fmt.Fprintf(w, `{"bucket":%d,"lo":%d,"starts":[%s],"ends":[%s]}`+"\n", p.bucket, p.lo, strings.Join(starts, ","), strings.Join(ends, ","))
		}
	case "sync events.gaps_accepted":
		// Waivers another replica took become visible here only once the reader syncs.
		f.waivers = append(f.waivers, f.waiversAfterSync...)
		f.waiversAfterSync = nil
	case "sync events.gaps", "sync events.bus", "sync events.bus_accounted":
	default:
		http.Error(w, "unexpected: "+step, http.StatusBadRequest)
	}
}

func (f *fakeStore) steps() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// serve starts f and returns a sink that reads it, and stops f when the test ends.
func (f *fakeStore) serve(t *testing.T) *clickhouse {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(server.Close)
	c := newClickhouse([]string{server.URL}, "u", "p", nil)
	c.client = ownClient()
	return c
}

// ownClient is an HTTP client with a transport of its own. A test's sink must not share
// http.DefaultTransport: httptest.Server.Close closes that transport's idle connections, which
// breaks a request another parallel test is sending on one of them ("CloseIdleConnections
// called"), as Bazel's run of TestTheChunkLimitCountsBuckets showed.
func ownClient() *http.Client {
	return &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
}

var (
	incA = incarnation{"ENVOY_NOTIFICATIONS", 1700000000000000000}
	incB = incarnation{"ENVOY_NOTIFICATIONS", 1800000000000000000}
)

func old() time.Time   { return time.Now().Add(-2 * time.Hour) }
func young() time.Time { return time.Now() }

func readOnce(t *testing.T, c *clickhouse) lossReading {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := c.readLoss(ctx, time.Hour)
	if err != nil {
		t.Fatalf("read the loss: %v", err)
	}
	return r
}

// A loss is the union of the ranges found at least the window ago, filtered by age before the
// union, minus the stored coverage, minus the waivers, counted per reason and incarnation. The
// fixture's expected count is built so each wrong rule gives another number: a young range aged
// into the union (11-15 counted), coverage ignored (24-27 counted), waivers ignored (29-30
// counted), an overlap summed instead of unioned (45-50 counted twice), the incarnations merged
// (C2's 1-10 lost under C's coverage).
func TestALossIsAgedAbsenceMinusCoverageMinusWaivers(t *testing.T) {
	t.Parallel()
	del := streamsink.LostDeleted
	f := &fakeStore{
		absences: []fakeAbsence{
			{incA, 1, 10, del, old()},
			{incA, 6, 15, del, young()},
			{incA, 21, 30, del, old()},
			{incA, 41, 50, del, old()},
			{incA, 45, 55, del, old()},
			{incB, 1, 10, del, old()},
			{incA, 101, 103, streamsink.LostBeforeFirstRead, old()},
		},
		waivers: []fakeWaiver{{incA, 29, 40}, {incA, 29, 30}},
		covered: map[incarnation][]streamsink.Range{incA: {{First: 24, Last: 27}}, incB: {{First: 50, Last: 60}}},
	}
	got := readOnce(t, f.serve(t)).lost
	// incA: 1-10 (10) + 21-30 less 24-27 and the waived 29-30 (4) + 41-55 (15); incB: 1-10 (10).
	want := map[streamsink.LostReason]uint64{del: 39, streamsink.LostBelowFirst: 0, streamsink.LostBeforeFirstRead: 3}
	if !mapsEqual(got, want) {
		t.Fatalf("the reading counted %v, want %v", got, want)
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func mapsEqual(a, b map[streamsink.LostReason]uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// The decision time is fixed before the coverage sync: a range that is younger than the window
// when the absences are read does not count, even if it is older by the time the slow coverage
// sync returns. The margins are seconds, so a loaded machine's round trips cannot cross them. So a write committed before the range was old enough always precedes the sync its
// count rests on.
func TestEligibilityIsDecidedBeforeTheCoverageSync(t *testing.T) {
	t.Parallel()
	f := &fakeStore{
		// An old range, so the reading does sync the coverage, and a range 8 s old with a 10 s window.
		absences: []fakeAbsence{{incA, 1, 1, streamsink.LostDeleted, old()}, {incA, 5, 5, streamsink.LostDeleted, time.Now().Add(-8 * time.Second)}},
		beforeAns: func(step string) {
			if step == "sync events.bus" {
				time.Sleep(3 * time.Second)
			}
		},
	}
	c := f.serve(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := c.readLoss(ctx, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n := r.lost[streamsink.LostDeleted]; n != 1 {
		t.Fatalf("with a range 8 s old at the decision and a 10 s window, the reading counted %d after a 3 s coverage sync, want only the old range's 1: eligibility was decided after the sync", n)
	}
	// Control: the same range found 11 s ago counts, so the test can tell.
	f.mu.Lock()
	f.absences[1].found = time.Now().Add(-11 * time.Second)
	f.mu.Unlock()
	if r, err = c.readLoss(ctx, 10*time.Second); err != nil || r.lost[streamsink.LostDeleted] != 2 {
		t.Fatalf("control: with the range 11 s old the reading counted %v (%v), want 2", r.lost, err)
	}
}

// One reading runs in one order on one replica: the absences and waivers are synced and read, then
// the coverage tables are synced, then read.
func TestAReadingSyncsAndReadsInOrder(t *testing.T) {
	t.Parallel()
	f := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}}
	readOnce(t, f.serve(t))
	want := []string{"sync events.gaps", "sync events.gaps_accepted", "absences", "waivers", "sync events.bus", "sync events.bus_accounted", "coverage"}
	if got := f.steps(); !slices.Equal(got, want) {
		t.Fatalf("the reading asked %v, want %v", got, want)
	}
}

// Every step that fails makes the reading unknown: an error, never a partial or zero count.
func TestAFailedStepMakesTheReadingUnknown(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"sync events.gaps", "sync events.gaps_accepted", "absences", "waivers", "sync events.bus", "sync events.bus_accounted", "coverage"} {
		f := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}, failOn: step}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		r, err := f.serve(t).readLoss(ctx, time.Hour)
		cancel()
		if err == nil {
			t.Fatalf("with %q failing the reading returned %v and no error", step, r.lost)
		}
	}
}

// A failover repeats the whole order on the next replica, within the one deadline of the whole
// reading: a replica that holds its coverage read until the deadline leaves no time for another.
func TestAFailoverRepeatsTheOrderWithinOneDeadline(t *testing.T) {
	t.Parallel()
	failing := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}, failOn: "sync events.bus"}
	healthy := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}}
	a := httptest.NewServer(http.HandlerFunc(failing.handle))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(healthy.handle))
	defer b.Close()
	c := newClickhouse([]string{a.URL, b.URL}, "u", "p", nil)
	c.client = ownClient()
	r := readOnce(t, c)
	if r.lost[streamsink.LostDeleted] != 3 {
		t.Fatalf("after a failover the reading counted %v, want 3", r.lost)
	}
	want := []string{"sync events.gaps", "sync events.gaps_accepted", "absences", "waivers", "sync events.bus", "sync events.bus_accounted", "coverage"}
	if got := healthy.steps(); !slices.Equal(got, want) {
		t.Fatalf("the second replica was asked %v, want the whole order %v", got, want)
	}

	// The deadline is the whole reading's: a first replica that holds until it leaves the second
	// nothing, and the reading is unknown rather than given a fresh budget.
	holding := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}, hold: make(chan struct{}), held: func(s string) bool { return s == "coverage" }}
	spare := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}}
	h := httptest.NewServer(http.HandlerFunc(holding.handle))
	defer h.Close()
	s := httptest.NewServer(http.HandlerFunc(spare.handle))
	defer s.Close()
	c = newClickhouse([]string{h.URL, s.URL}, "u", "p", nil)
	c.client = ownClient()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	if r, err := c.readLoss(ctx, time.Hour); err == nil {
		t.Fatalf("a reading whose first replica held past the deadline returned %v", r.lost)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("the reading took %s past a 300 ms deadline", took)
	}
	if got := spare.steps(); len(got) != 0 {
		t.Fatalf("the second replica was asked %v after the deadline had passed, want nothing", got)
	}
}

// A range of 500,000,001 sequences is counted as intervals, read in chunks of at most 1,024
// buckets, every part exactly once, and nothing expands it into sequences.
func TestALargeRangeIsCountedInChunksWithoutExpansion(t *testing.T) {
	t.Parallel()
	const last = 500_000_001
	f := &fakeStore{
		absences: []fakeAbsence{{incA, 1, last, streamsink.LostBeforeFirstRead, old()}},
		covered:  map[incarnation][]streamsink.Range{incA: {{First: 1_000, Last: 1_999}, {First: 300_000_000, Last: 300_000_099}}},
	}
	got := readOnce(t, f.serve(t)).lost[streamsink.LostBeforeFirstRead]
	if want := uint64(last - 1_000 - 100); got != want {
		t.Fatalf("counted %d, want %d", got, want)
	}
	wantBuckets := int(last/bucketSize) + 1
	total := 0
	for _, n := range f.buckets {
		if n > coverageChunk {
			t.Fatalf("one coverage read asked for %d buckets, want at most %d", n, coverageChunk)
		}
		total += n
	}
	if total != wantBuckets || len(f.buckets) != (wantBuckets+coverageChunk-1)/coverageChunk {
		t.Fatalf("%d reads asked for %d buckets in all, want %d reads for %d", len(f.buckets), total, (wantBuckets+coverageChunk-1)/coverageChunk, wantBuckets)
	}
}

// Ranges far apart read only the buckets they touch, never those between them; many ranges in one
// bucket are one bucket of one read.
func TestARangesBucketsAreTheOnlyOnesRead(t *testing.T) {
	t.Parallel()
	f := &fakeStore{absences: []fakeAbsence{
		{incA, 5, 5, streamsink.LostDeleted, old()},
		{incA, 1_000_000_000, 1_000_000_000, streamsink.LostDeleted, old()},
		{incA, 70_000, 70_001, streamsink.LostDeleted, old()},
		{incA, 70_010, 70_011, streamsink.LostDeleted, old()},
	}}
	got := readOnce(t, f.serve(t)).lost[streamsink.LostDeleted]
	if got != 6 {
		t.Fatalf("counted %d, want 6", got)
	}
	if len(f.buckets) != 1 || f.buckets[0] != 3 {
		t.Fatalf("the coverage reads asked for %v buckets, want one read of 3", f.buckets)
	}
}

// The chunk limit is buckets, and a bucket's parts are never split across two reads.
func TestTheChunkLimitCountsBuckets(t *testing.T) {
	t.Parallel()
	for _, n := range []int{coverageChunk, coverageChunk + 1} {
		var absences []fakeAbsence
		for b := range n {
			// Two parts in every bucket.
			absences = append(absences,
				fakeAbsence{incA, uint64(b)*bucketSize + 1, uint64(b)*bucketSize + 2, streamsink.LostDeleted, old()},
				fakeAbsence{incA, uint64(b)*bucketSize + 10, uint64(b)*bucketSize + 11, streamsink.LostDeleted, old()})
		}
		f := &fakeStore{absences: absences}
		if got := readOnce(t, f.serve(t)).lost[streamsink.LostDeleted]; got != uint64(4*n) {
			t.Fatalf("%d buckets: counted %d, want %d", n, got, 4*n)
		}
		wantReads := (n + coverageChunk - 1) / coverageChunk
		if len(f.buckets) != wantReads {
			t.Fatalf("%d buckets: %d reads, want %d", n, len(f.buckets), wantReads)
		}
		seen := map[uint64]int{}
		for i, parts := range f.parts {
			for _, p := range parts {
				if prev, ok := seen[p.bucket]; ok && prev != i {
					t.Fatalf("%d buckets: bucket %d split across reads %d and %d", n, p.bucket, prev, i)
				}
				seen[p.bucket] = i
			}
		}
	}
}

// A reading cancelled while a coverage read is in flight returns at once, with an error.
func TestACancelledReadingReturns(t *testing.T) {
	t.Parallel()
	f := &fakeStore{absences: []fakeAbsence{{incA, 1, 3, streamsink.LostDeleted, old()}}, hold: make(chan struct{}), held: func(s string) bool { return s == "coverage" }}
	c := f.serve(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.readLoss(ctx, time.Hour)
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(f.steps(), "coverage") {
		if time.Now().After(deadline) {
			t.Fatal("the reading never reached its coverage read")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled reading returned %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled reading did not return within 5 s")
	}
}

// scrape is one scrape of m's handler.
func scrape(t *testing.T, m *storeMetrics) string {
	t.Helper()
	server := httptest.NewServer(m.handler())
	defer server.Close()
	resp, err := http.Get(server.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// sample is the value of series (a name with its labels) in text, and whether it is there.
func sample(text, series string) (int64, bool) {
	for line := range strings.SplitSeq(text, "\n") {
		if v, ok := strings.CutPrefix(line, series+" "); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// A process exports nothing before its first complete reading, every reason after it, and keeps
// the last complete reading, with its time, when later readings fail.
func TestTheGaugesReportTheLastCompleteReading(t *testing.T) {
	t.Parallel()
	f := &fakeStore{absences: []fakeAbsence{{incA, 1, 7, streamsink.LostDeleted, old()}}}
	c := f.serve(t)
	m := newStoreMetrics()
	lost := fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostDeleted)
	if _, ok := sample(scrape(t, m), lost); ok {
		t.Fatal("a process with no complete reading exported a loss")
	}
	if _, ok := sample(scrape(t, m), "event_store_loss_reading_timestamp_milliseconds"); ok {
		t.Fatal("a process with no complete reading exported a reading time")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		readLossEvery(ctx, c, 20*time.Millisecond, time.Hour, 5*time.Second, m, discardLog())
	}()
	var at int64
	deadline := time.Now().Add(10 * time.Second)
	for {
		text := scrape(t, m)
		n, ok := sample(text, lost)
		at, _ = sample(text, "event_store_loss_reading_timestamp_milliseconds")
		if ok && n == 7 && at > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reading of 7 published: %s", text)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, reason := range lostReasons {
		if _, ok := sample(scrape(t, m), fmt.Sprintf("event_store_lost_sequences{reason=%q}", reason)); !ok {
			t.Fatalf("reason %q is not reported", reason)
		}
	}
	// Every later reading fails: the last complete one stays, with its own, unmoving time.
	f.mu.Lock()
	f.failOn = "coverage"
	f.absences[0].last = 100
	f.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	text := scrape(t, m)
	frozen, _ := sample(text, "event_store_loss_reading_timestamp_milliseconds")
	time.Sleep(200 * time.Millisecond)
	text = scrape(t, m)
	n, _ := sample(text, lost)
	still, _ := sample(text, "event_store_loss_reading_timestamp_milliseconds")
	cancel()
	<-done
	if n != 7 || still != frozen {
		t.Fatalf("while readings failed the gauge read %d at %d (then %d), want 7 at an unmoving time", n, still, frozen)
	}
}

// One scrape reports one reading: a reading published while a scrape renders waits for it, so a
// scrape never pairs one reading's loss with another's time.
func TestOneScrapeIsOneReading(t *testing.T) {
	t.Parallel()
	m := newStoreMetrics()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := int64(1); ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// Each reading's loss under every reason is its own time, so a scrape can check its pair.
			at := time.UnixMilli(i)
			lost := map[streamsink.LostReason]uint64{}
			for _, reason := range lostReasons {
				lost[reason] = uint64(i)
			}
			m.publishLoss(lossReading{at: at, lost: lost})
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	scrapes := 0
	for time.Now().Before(deadline) {
		text := scrape(t, m)
		at, ok := sample(text, "event_store_loss_reading_timestamp_milliseconds")
		if !ok {
			continue
		}
		for _, reason := range lostReasons {
			if n, _ := sample(text, fmt.Sprintf("event_store_lost_sequences{reason=%q}", reason)); n != at {
				close(stop)
				wg.Wait()
				t.Fatalf("one scrape paired a loss of %d with the reading time %d", n, at)
			}
		}
		scrapes++
	}
	close(stop)
	wg.Wait()
	if scrapes < 5 {
		t.Fatalf("only %d scrapes in 2 s: the test proves nothing", scrapes)
	}
}

// cancelAfterCoverage is a transport that reads each coverage answer whole and then cancels the
// reading, so the cancellation lands after every byte the reading needs has arrived, and only the
// reading's own local work remains.
type cancelAfterCoverage struct {
	base      http.RoundTripper
	cancel    context.CancelFunc
	cancelled chan time.Time
	once      sync.Once
}

func (c *cancelAfterCoverage) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil || !req.URL.Query().Has("param_spec") {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	c.once.Do(func() {
		c.cancel()
		c.cancelled <- time.Now()
	})
	return resp, nil
}

// alternatingHoles is a coverage answer for sequences 1 through last in which every odd sequence
// is missing, one row per bucket, and the number of holes it holds.
func alternatingHoles(last uint64) (string, int) {
	var b strings.Builder
	holes := 0
	for bucket := uint64(0); bucket*bucketSize <= last; bucket++ {
		var starts []string
		for off := uint64(0); off < bucketSize; off++ {
			if seq := bucket*bucketSize + off; seq >= 1 && seq <= last && seq%2 == 1 {
				starts = append(starts, strconv.FormatUint(off, 10))
			}
		}
		if len(starts) == 0 {
			continue
		}
		holes += len(starts)
		list := strings.Join(starts, ",")
		fmt.Fprintf(&b, `{"bucket":%d,"lo":0,"starts":[%s],"ends":[%s]}`+"\n", bucket, list, list)
	}
	return b.String(), holes
}

// A reading cancelled once its last answer has arrived returns within 3 s: its local work is
// linear in what it read and checks its context between steps. The fixture has 131,072 holes and
// 131,072 waivers that subtract nothing; a subtraction that rescans every waiver for every hole
// spent 16.6 s after the cancellation on the sixth review's machine.
func TestACancelledReadingStopsItsLocalWork(t *testing.T) {
	t.Parallel()
	const last = 262_144
	answer, holes := alternatingHoles(last)
	var waivers []fakeWaiver
	for i := range uint64(131_072) {
		waivers = append(waivers, fakeWaiver{incA, 1_000_000 + 2*i, 1_000_000 + 2*i})
	}
	for _, arm := range []struct {
		name   string
		cancel bool
	}{{"control: not cancelled, the reading counts every hole", false}, {"cancelled", true}} {
		f := &fakeStore{absences: []fakeAbsence{{incA, 1, last, streamsink.LostDeleted, old()}}, waivers: waivers, coverageAnswer: answer}
		c := f.serve(t)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		transport := &cancelAfterCoverage{base: ownClient().Transport, cancel: func() {}, cancelled: make(chan time.Time, 1)}
		if arm.cancel {
			transport.cancel = cancel
		}
		c.client = &http.Client{Transport: transport}
		r, err := c.readLoss(ctx, time.Hour)
		returned := time.Now()
		cancel()
		if !arm.cancel {
			if err != nil || r.lost[streamsink.LostDeleted] != uint64(holes) {
				t.Fatalf("%s: counted %v (%v), want %d", arm.name, r.lost, err, holes)
			}
			continue
		}
		at := <-transport.cancelled
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: returned %v and %v, want context.Canceled", arm.name, r.lost, err)
		}
		if took := returned.Sub(at); took > 3*time.Second {
			t.Fatalf("%s: returned %s after the cancellation, want within 3 s", arm.name, took.Round(time.Millisecond))
		}
	}
}

// Subtracting waivers from holes costs their lengths added: 131,072 of each take well under 5 s
// even under the race detector on a loaded machine (a rescan of every waiver for every hole takes
// over 16 s), and the answer is exact.
func TestSubtractingRangesIsLinear(t *testing.T) {
	t.Parallel()
	var holes, gaps []streamsink.Range
	for i := range uint64(131_072) {
		holes = append(holes, streamsink.Range{First: 2*i + 1, Last: 2*i + 1})
		gaps = append(gaps, streamsink.Range{First: 1_000_000 + 2*i, Last: 1_000_000 + 2*i})
	}
	// Two gaps that do subtract, given out of order and overlapping each other.
	gaps = append(gaps, streamsink.Range{First: 9, Last: 13}, streamsink.Range{First: 3, Last: 11})
	started := time.Now()
	out := subtractRanges(holes, gaps)
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("subtracting 131,074 gaps from 131,072 holes took %s, want under 5 s", took.Round(time.Millisecond))
	}
	if want := uint64(131_072 - 6); rangesLength(out) != want || out[0] != (streamsink.Range{First: 1, Last: 1}) || out[1] != (streamsink.Range{First: 15, Last: 15}) {
		t.Fatalf("left %d sequences starting %v, want %d starting [{1 1} {15 15}]", rangesLength(out), out[:2], want)
	}
}

// A reading whose later coverage read fails, after earlier reads succeeded, is unknown: an error,
// never the holes it had read so far. A later reading starts clean: it counts the facts then, with
// nothing carried from the failed one.
func TestALaterChunkFailureIsUnknownAndTheNextReadingStartsClean(t *testing.T) {
	t.Parallel()
	var absences []fakeAbsence
	for b := range uint64(coverageChunk + 1) {
		absences = append(absences, fakeAbsence{incA, b*bucketSize + 7, b*bucketSize + 9, streamsink.LostDeleted, old()})
	}
	f := &fakeStore{absences: absences, failCoverageAt: 2}
	c := f.serve(t)
	m := newStoreMetrics()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := c.readLoss(ctx, time.Hour)
	if err == nil {
		t.Fatalf("a reading whose second coverage read failed returned %v and no error", r.lost)
	}
	if f.coverageReads != 2 {
		t.Fatalf("the reading made %d coverage reads, want the failing second one", f.coverageReads)
	}
	// The next reading, over changed facts, counts only them.
	f.mu.Lock()
	f.failCoverageAt, f.coverageReads = 0, 0
	f.absences = []fakeAbsence{{incA, 5, 6, streamsink.LostDeleted, old()}}
	f.mu.Unlock()
	r, err = c.readLoss(ctx, time.Hour)
	if err != nil || r.lost[streamsink.LostDeleted] != 2 {
		t.Fatalf("the next reading counted %v (%v), want only the 2 sequences of the facts then", r.lost, err)
	}
	m.publishLoss(r)
	if n, _ := sample(scrape(t, m), fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostDeleted)); n != 2 {
		t.Fatalf("published %d, want 2", n)
	}
}

// A waiver is the fourth input of a reading, read like the absences: it is visible once the
// reader has synced events.gaps_accepted, it counts from the next reading if it lands after the
// reading took its inputs, it waives exactly its incarnation's sequences, and it is permanent:
// the waived sequences do not count again when they are stored and then lost.
func TestAWaiverIsSyncedFrozenScopedAndPermanent(t *testing.T) {
	t.Parallel()
	del := streamsink.LostDeleted
	count := func(t *testing.T, c *clickhouse) uint64 {
		t.Helper()
		return readOnce(t, c).lost[del]
	}
	t.Run("visible after the sync", func(t *testing.T) {
		t.Parallel()
		// The waiver is on another replica until this one syncs events.gaps_accepted; a reading
		// that did not sync it would count the 10 sequences.
		f := &fakeStore{absences: []fakeAbsence{{incA, 1, 10, del, old()}}, waiversAfterSync: []fakeWaiver{{incA, 1, 10}}}
		if n := count(t, f.serve(t)); n != 0 {
			t.Fatalf("counted %d with a waiver of all 10 on a replica that had not fetched it yet, want 0", n)
		}
	})
	t.Run("after the inputs, from the next reading", func(t *testing.T) {
		t.Parallel()
		f := &fakeStore{absences: []fakeAbsence{{incA, 1, 10, del, old()}}}
		f.beforeAns = func(step string) {
			if step == "sync events.bus" {
				f.mu.Lock()
				f.waivers = []fakeWaiver{{incA, 1, 10}}
				f.mu.Unlock()
			}
		}
		c := f.serve(t)
		if n := count(t, c); n != 10 {
			t.Fatalf("a waiver written after the reading took its inputs changed it: counted %d, want 10", n)
		}
		f.mu.Lock()
		f.beforeAns = nil
		f.mu.Unlock()
		if n := count(t, c); n != 0 {
			t.Fatalf("the next reading counted %d, want 0 with the waiver", n)
		}
	})
	t.Run("its own incarnation only", func(t *testing.T) {
		t.Parallel()
		f := &fakeStore{
			absences: []fakeAbsence{{incA, 1, 10, del, old()}, {incB, 1, 10, del, old()}},
			waivers:  []fakeWaiver{{incB, 1, 10}, {incarnation{"OTHER", incA.created}, 1, 10}},
		}
		if n := count(t, f.serve(t)); n != 10 {
			t.Fatalf("counted %d, want incA's 10: a waiver of incB, or of another stream at incA's creation time, waives nothing of incA", n)
		}
	})
	t.Run("permanent across stored and lost again", func(t *testing.T) {
		t.Parallel()
		f := &fakeStore{absences: []fakeAbsence{{incA, 1, 10, del, old()}}, waivers: []fakeWaiver{{incA, 3, 4}}}
		c := f.serve(t)
		if n := count(t, c); n != 8 {
			t.Fatalf("counted %d, want 8 (10 less the 2 waived)", n)
		}
		f.mu.Lock()
		f.covered = map[incarnation][]streamsink.Range{incA: {{First: 1, Last: 10}}}
		f.mu.Unlock()
		if n := count(t, c); n != 0 {
			t.Fatalf("with every sequence stored, counted %d, want 0", n)
		}
		f.mu.Lock()
		f.covered = nil
		f.mu.Unlock()
		if n := count(t, c); n != 8 {
			t.Fatalf("with the stored copy removed again, counted %d, want 8: the waived 2 stay waived", n)
		}
	})
}

// While a reading's later coverage read is outstanding, after its first read has finished, a
// scrape through the real publication path (readLossEvery) shows the last complete reading and
// its unmoving time: never the first read's partial count, whether that part held no loss or
// some. When the held read completes, the whole reading is published with a later time.
func TestAHeldLaterChunkPublishesNothingPartial(t *testing.T) {
	t.Parallel()
	del := streamsink.LostDeleted
	series := fmt.Sprintf("event_store_lost_sequences{reason=%q}", del)
	for _, arm := range []struct {
		name          string
		firstCovered  bool   // whether the first chunk's ranges are stored
		whole         uint64 // the count once the held chunk completes
		firstChunkSum uint64 // what a partial publication of the first chunk would show
	}{
		{"early-zero, later-positive", true, 5, 0},
		{"early-positive, later-held", false, 3*coverageChunk + 5, 3 * coverageChunk},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			held, gated := make(chan struct{}, 1), make(chan struct{}, 1)
			signal := func(ch chan struct{}) {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
			f := &fakeStore{
				// The earlier complete reading: three sequences of bucket 0, read in one chunk.
				absences: []fakeAbsence{{incA, 7, 9, del, old()}},
				hold:     make(chan struct{}),
			}
			// gate, set with the change of facts, fails the next coverage read: the reading that
			// makes it publishes nothing, so from then on the only complete reading is the one
			// before the change, whose time is the baseline. holdIf runs under f.mu.
			gate := false
			f.holdIf = func(req *http.Request) bool {
				if gate {
					gate = false
					f.failCoverageAt = f.coverageReads + 1
					signal(gated)
					return false
				}
				if strings.Contains(req.URL.Query().Get("param_spec"), fmt.Sprintf("(%d,", coverageChunk)) {
					signal(held)
					return true
				}
				return false
			}
			c := f.serve(t)
			m := newStoreMetrics()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				readLossEvery(ctx, c, 20*time.Millisecond, time.Hour, 30*time.Second, m, discardLog())
			}()
			defer func() {
				cancel()
				<-done
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if n, ok := sample(scrape(t, m), series); ok && n == 3 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the earlier reading of 3 was never published")
				}
				time.Sleep(10 * time.Millisecond)
			}
			// The next readings span two chunks: buckets 0..1023 in the first, 1024 in the second.
			var absences []fakeAbsence
			var covered []streamsink.Range
			for b := range uint64(coverageChunk) {
				absences = append(absences, fakeAbsence{incA, b*bucketSize + 1, b*bucketSize + 3, del, old()})
				if arm.firstCovered {
					covered = append(covered, streamsink.Range{First: b*bucketSize + 1, Last: b*bucketSize + 3})
				}
			}
			absences = append(absences, fakeAbsence{incA, coverageChunk*bucketSize + 1, coverageChunk*bucketSize + 5, del, old()})
			f.mu.Lock()
			f.absences = absences
			f.covered = map[incarnation][]streamsink.Range{incA: covered}
			gate = true
			f.mu.Unlock()
			select {
			case <-gated:
			case <-time.After(10 * time.Second):
				t.Fatal("no reading reached the gate")
			}
			// Every reading that took its coverage before the gate has published by now (one
			// reading runs at a time), the gated one publishes nothing, and the next cannot
			// complete while its second chunk is held: this is the previous complete reading.
			before, _ := sample(scrape(t, m), "event_store_loss_reading_timestamp_milliseconds")
			if before == 0 {
				t.Fatal("no reading time before the held reading")
			}
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("no reading asked for its second chunk: a reading completed without it")
			}
			first := scrape(t, m)
			time.Sleep(300 * time.Millisecond)
			second := scrape(t, m)
			for _, text := range []string{first, second} {
				if n, _ := sample(text, series); n != 3 {
					t.Fatalf("while the second chunk was held a scrape showed %d, want the earlier complete reading's 3 (a partial publication of the first chunk would show %d)", n, arm.firstChunkSum)
				}
				if at, _ := sample(text, "event_store_loss_reading_timestamp_milliseconds"); at != before {
					t.Fatalf("while the second chunk was held the reading time was %d, want the previous complete reading's %d", at, before)
				}
			}
			close(f.hold)
			deadline = time.Now().Add(10 * time.Second)
			for {
				text := scrape(t, m)
				n, _ := sample(text, series)
				at, _ := sample(text, "event_store_loss_reading_timestamp_milliseconds")
				if uint64(n) == arm.whole && at > before {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("after the held chunk was released the gauge read %d at %d, want %d at a time after %d", n, at, arm.whole, before)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// afterSnapshot is a transport that, for the first coverage read, takes the whole answer and then
// changes the stored coverage before the reader sees the answer: the answer is a snapshot the
// store has already moved past.
type afterSnapshot struct {
	base   http.RoundTripper
	once   sync.Once
	change func()
}

func (a *afterSnapshot) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := a.base.RoundTrip(req)
	if err != nil || !req.URL.Query().Has("param_spec") {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	a.once.Do(a.change)
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	return resp, nil
}

// A repair or a restore that lands after a reading's coverage read has been answered changes the
// next reading, not that one: the reading publishes what its snapshot showed, and the next
// synchronized reading over the stable changed coverage publishes the change. Two waived
// sequences stay waived throughout. (The schedule is the seventh review's probe.)
func TestARepairOrRestoreAfterTheCoverageReadChangesTheNextReading(t *testing.T) {
	t.Parallel()
	for _, repair := range []bool{true, false} {
		t.Run(fmt.Sprintf("repair %t", repair), func(t *testing.T) {
			t.Parallel()
			f := &fakeStore{absences: []fakeAbsence{{incA, 1, 10, streamsink.LostDeleted, old()}}, waivers: []fakeWaiver{{incA, 3, 4}}}
			stored := map[incarnation][]streamsink.Range{incA: {{First: 1, Last: 10}}}
			if !repair {
				f.covered = stored
			}
			c := f.serve(t)
			c.client = &http.Client{Transport: &afterSnapshot{base: ownClient().Transport, change: func() {
				f.mu.Lock()
				defer f.mu.Unlock()
				if repair {
					f.covered = stored
				} else {
					f.covered = nil
				}
			}}}
			wantFirst, wantNext := uint64(8), uint64(0)
			if !repair {
				wantFirst, wantNext = 0, 8
			}
			first := readOnce(t, c)
			if n := first.lost[streamsink.LostDeleted]; n != wantFirst {
				t.Fatalf("the reading whose coverage changed after its read counted %d, want its snapshot's %d", n, wantFirst)
			}
			m := newStoreMetrics()
			m.publishLoss(first)
			series := fmt.Sprintf("event_store_lost_sequences{reason=%q}", streamsink.LostDeleted)
			if n, ok := sample(scrape(t, m), series); !ok || uint64(n) != wantFirst {
				t.Fatalf("published %d (%t), want %d", n, ok, wantFirst)
			}
			next := readOnce(t, c)
			if n := next.lost[streamsink.LostDeleted]; n != wantNext {
				t.Fatalf("the next reading over the stable changed coverage counted %d, want %d", n, wantNext)
			}
			m.publishLoss(next)
			if n, ok := sample(scrape(t, m), series); !ok || uint64(n) != wantNext {
				t.Fatalf("published %d (%t) for the next reading, want %d", n, ok, wantNext)
			}
		})
	}
}
