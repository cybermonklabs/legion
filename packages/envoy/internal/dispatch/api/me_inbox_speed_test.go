package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// meInboxSpeedReader is the login a seeded corpus gives a heavy reader's Inbox
// (`dispatch-seed --profile expert-press --inbox-reader inbox-reader@example.com`).
const meInboxSpeedReader = "inbox-reader@example.com"

// The benchmark's sizes (decision 10 of dispatch://INFRA-1152/artifact/plan-md): 200 alternating
// samples of each arm, a bootstrap of 10,000 resamples, and at most two reruns of an undecided gate
// with twice the samples each.
const (
	meInboxSpeedSamples    = 200
	meInboxSpeedResamples  = 10_000
	meInboxSpeedReruns     = 2
	meInboxSpeedEntryBytes = 160
)

// meInboxVerdict is a gate's decision: passed, failed or undecided.
type meInboxVerdict string

const (
	meInboxPassed    meInboxVerdict = "passed"
	meInboxFailed    meInboxVerdict = "failed"
	meInboxUndecided meInboxVerdict = "undecided"
)

// meInboxBench serves the reader's requests on one server over the clone, with the reader's own
// signed session cookie and the display trees, as the page reads.
type meInboxBench struct {
	handler http.Handler
	cookie  *http.Cookie
	db      *meInboxDBTime
	random  *rand.Rand
}

// serve sends the reads of one arm together, as the page sends them, and answers the wall time
// of the slowest and the database time of all of them; each read must answer 200. Each read runs
// under the pprof label reads, its arm's targets, which every goroutine it starts inherits, so a
// CPU profile of the run (go test -cpuprofile) gives each arm's own CPU time (pprof -tagfocus).
func (b *meInboxBench) serve(t *testing.T, targets []string) (time.Duration, time.Duration) {
	t.Helper()
	before := b.db.total.Load()
	var wait sync.WaitGroup
	codes := make([]int, len(targets))
	started := time.Now()
	arm := pprof.Labels("reads", strings.Join(targets, " "))
	for index, target := range targets {
		wait.Add(1)
		go func() {
			defer wait.Done()
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.AddCookie(b.cookie)
			request.Header.Set(displayTreesHeader, "1")
			response := httptest.NewRecorder()
			pprof.Do(request.Context(), arm, func(context.Context) { b.handler.ServeHTTP(response, request) })
			codes[index] = response.Code
		}()
	}
	wait.Wait()
	elapsed := time.Since(started)
	for index, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200", targets[index], code)
		}
	}
	return elapsed, time.Duration(b.db.total.Load() - before)
}

// meInboxSamples is one arm's wall times and database times.
type meInboxSamples struct {
	wall, db []time.Duration
}

func (s meInboxSamples) percentile(p int) time.Duration { return percentileOf(s.wall, p) }

func (s meInboxSamples) dbPercentile(p int) time.Duration { return percentileOf(s.db, p) }

// sample serves targets count times.
func (b *meInboxBench) sample(t *testing.T, targets []string, count int) meInboxSamples {
	t.Helper()
	var samples meInboxSamples
	for range count {
		wall, db := b.serve(t, targets)
		samples.wall, samples.db = append(samples.wall, wall), append(samples.db, db)
	}
	return samples
}

// alternate serves first and second count times each, one after the other in turn, so drift over
// the run falls on both.
func (b *meInboxBench) alternate(t *testing.T, first, second []string, count int) (meInboxSamples, meInboxSamples) {
	t.Helper()
	var a, c meInboxSamples
	for range count {
		wall, db := b.serve(t, first)
		a.wall, a.db = append(a.wall, wall), append(a.db, db)
		wall, db = b.serve(t, second)
		c.wall, c.db = append(c.wall, wall), append(c.db, db)
	}
	return a, c
}

// decide times newer against older and older against itself, and decides the gate by decision 10's
// rule for p50 and p90; a gate passes only where both pass.
func (b *meInboxBench) decide(t *testing.T, newer, older []string) meInboxVerdict {
	t.Helper()
	count := meInboxSpeedSamples
	for run := 0; ; run++ {
		newSamples, oldSamples := b.alternate(t, newer, older, count)
		floorA, floorB := b.alternate(t, older, older, count)
		verdict := meInboxPassed
		for _, p := range []int{50, 90} {
			low, high := bootstrapDifference(b.random, newSamples.wall, oldSamples.wall, p)
			_, floor := bootstrapDifference(b.random, floorB.wall, floorA.wall, p)
			pVerdict := meInboxUndecided
			switch {
			case high <= floor:
				pVerdict = meInboxPassed
			case low > floor:
				pVerdict = meInboxFailed
			}
			t.Logf("run %d, %d samples, p%d: new %s, old %s (db new %s, old %s); new minus old in [%s, %s], floor %s: %s",
				run, count, p, newSamples.percentile(p), oldSamples.percentile(p), newSamples.dbPercentile(p),
				oldSamples.dbPercentile(p), low, high, floor, pVerdict)
			switch {
			case pVerdict == meInboxFailed:
				verdict = meInboxFailed
			case pVerdict == meInboxUndecided && verdict == meInboxPassed:
				verdict = meInboxUndecided
			}
		}
		if verdict != meInboxUndecided || run == meInboxSpeedReruns {
			return verdict
		}
		count *= 2
	}
}

// checkBody holds the one read's body to the reads it replaces: no larger than the page's two
// reads together, GET /api/v1/inbox and GET /api/v1/me/replies?kind=reply,agent&state=inbox, and
// no larger than the items its entries equal, GET /api/v1/inbox?assignee=me's and the
// /api/v2/me/threads pages', with meInboxSpeedEntryBytes an entry for what an entry adds. On the
// scale-1 corpus, where the reader can see other people's open asks as production readers do, it
// is also smaller than GET /api/v1/inbox's alone (dispatch://INFRA-1152/spec#b-r-p99): at 0.001
// that read answers little more than the reader's own asks.
func (b *meInboxBench) checkBody(t *testing.T, scale string) {
	t.Helper()
	read := func(target string) []byte {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.AddCookie(b.cookie)
		request.Header.Set(displayTreesHeader, "1")
		response := httptest.NewRecorder()
		b.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d", target, response.Code)
		}
		return response.Body.Bytes()
	}
	one := read("/api/v2/me/inbox")
	var entries struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(one, &entries); err != nil {
		t.Fatal(err)
	}
	mine := len(read("/api/v1/inbox?assignee=me"))
	threads := 0
	for offset := 0; ; offset += 200 {
		page := read(fmt.Sprintf("/api/v2/me/threads?kind=reply,agent&state=inbox&limit=200&offset=%d", offset))
		threads += len(page)
		var listed struct {
			Items []any `json:"items"`
		}
		if err := json.Unmarshal(page, &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Items) < 200 {
			break
		}
	}
	every, replies := len(read("/api/v1/inbox")), len(read("/api/v1/me/replies?kind=reply,agent&state=inbox"))
	items := mine + threads + meInboxSpeedEntryBytes*len(entries.Items)
	t.Logf("body: the one read %d bytes for %d entries; the page's reads %d (GET /api/v1/inbox %d, GET /api/v1/me/replies %d); the items %d (GET /api/v1/inbox?assignee=me %d, the threads pages %d, %d an entry)",
		len(one), len(entries.Items), every+replies, every, replies, items, mine, threads, meInboxSpeedEntryBytes)
	if len(one) > every+replies || len(one) > items {
		t.Errorf("the one read's body is %d bytes, want at most the page's reads' %d and the items' %d", len(one), every+replies, items)
	}
	if scale == "1" && len(one) >= every {
		t.Errorf("the one read's body is %d bytes, want less than GET /api/v1/inbox's %d", len(one), every)
	}
}

// bootstrapDifference is the 95% interval of the p-th percentile of newer less that of older,
// over meInboxSpeedResamples resamples of each with replacement.
func bootstrapDifference(random *rand.Rand, newer, older []time.Duration, p int) (time.Duration, time.Duration) {
	differences := make([]time.Duration, meInboxSpeedResamples)
	a, c := make([]time.Duration, len(newer)), make([]time.Duration, len(older))
	for index := range differences {
		for k := range a {
			a[k] = newer[random.IntN(len(newer))]
		}
		for k := range c {
			c[k] = older[random.IntN(len(older))]
		}
		differences[index] = percentileOf(a, p) - percentileOf(c, p)
	}
	slices.Sort(differences)
	return differences[meInboxSpeedResamples*25/1000], differences[meInboxSpeedResamples*975/1000-1]
}

// percentileOf is the p-th percentile of values, nearest rank.
func percentileOf(values []time.Duration, p int) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := max(1, (p*len(sorted)+99)/100)
	return sorted[rank-1]
}

// meInboxDBTime sums the time of every statement the server sends (a pgx.QueryTracer).
type meInboxDBTime struct {
	total atomic.Int64
}

type meInboxDBStarted struct{}

func (d *meInboxDBTime) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, meInboxDBStarted{}, time.Now())
}

func (d *meInboxDBTime) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(meInboxDBStarted{}).(time.Time); ok {
		d.total.Add(int64(time.Since(started)))
	}
}
