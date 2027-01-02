package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testport"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const metricsText = `# HELP dispatch_db_pool_waiting Acquires of the pool in progress.
# TYPE dispatch_db_pool_waiting gauge
dispatch_db_pool_waiting{pool="requests"} 3
dispatch_db_pool_waiting{pool="rooms"} 0

dispatch_db_pool_acquire_seconds_bucket{pool="requests",le="0.001"} 10
dispatch_db_pool_acquire_seconds_bucket{le="+Inf", pool="requests"} 12 1730000000000
dispatch_http_refused_total{class="read",reason="queue_full"} 1.5e1
dispatch_doc_writer_queued 0
dispatch_label_escapes{path="a\"b\\c\nd"} 1
go_goroutines 42
process_cpu_seconds_total 1.25
`

func TestParseMetricsKeepsTheDispatchSeries(t *testing.T) {
	m, err := parseMetrics(strings.NewReader(metricsText), metricsPrefixes...)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		`dispatch_db_pool_waiting{pool="requests"}`:                           3,
		`dispatch_db_pool_waiting{pool="rooms"}`:                              0,
		`dispatch_db_pool_acquire_seconds_bucket{le="0.001",pool="requests"}`: 10,
		`dispatch_db_pool_acquire_seconds_bucket{le="+Inf",pool="requests"}`:  12,
		`dispatch_http_refused_total{class="read",reason="queue_full"}`:       15,
		`dispatch_doc_writer_queued`:                                          0,
		`dispatch_label_escapes{path="a\"b\\c\nd"}`:                           1,
	}
	if len(m) != len(want) {
		t.Fatalf("parsed %d series %v, want %d", len(m), m, len(want))
	}
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			t.Errorf("%s = %v (present %t), want %v", k, got, ok, v)
		}
	}
	name, labels := splitMetricKey(`dispatch_label_escapes{path="a\"b\\c\nd"}`)
	if name != "dispatch_label_escapes" || labels["path"] != "a\"b\\c\nd" {
		t.Errorf("splitMetricKey: %q %q", name, labels)
	}
	for _, bad := range []string{
		"dispatch_x{pool=\"requests\" 1\n",
		"dispatch_x{pool=requests} 1\n",
		"dispatch_x\n",
		"dispatch_x one\n",
		"dispatch_x 1 2 3\n",
	} {
		if _, err := parseMetrics(strings.NewReader(bad), metricsPrefixes...); err == nil {
			t.Errorf("%q parsed without an error", bad)
		}
	}
}

func TestScrapeMetricsFailsWithoutTheEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/ok/"):
			fmt.Fprint(w, metricsText)
		case strings.HasPrefix(r.URL.Path, "/other/"):
			fmt.Fprint(w, "go_goroutines 3\n")
		case strings.HasPrefix(r.URL.Path, "/cut/"):
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("cut response: %v", err)
				return
			}
			_ = conn.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if m, err := scrapeMetrics(srv.URL + "/ok"); err != nil || m[`dispatch_doc_writer_queued`] != 0 || len(m) != 7 {
		t.Fatalf("scrapeMetrics = %v, %v", m, err)
	}
	for _, base := range []string{srv.URL + "/missing", srv.URL + "/other", srv.URL + "/cut"} {
		if _, err := scrapeMetrics(base); err == nil {
			t.Errorf("scrapeMetrics(%s) found no dispatch series and no error", base)
		}
	}
}

func TestHistogramPctIsTheUpperBoundOfThePercentilesBucket(t *testing.T) {
	inf := math.Inf(1)
	for _, c := range []struct {
		name    string
		buckets []histBucket
		want    float64
		found   bool
	}{
		{"p99 in a middle bucket", []histBucket{{inf, 1000}, {0.001, 980}, {0.005, 995}, {30, 1000}}, 0.005, true},
		{"p99 in the first bucket", []histBucket{{0.001, 100}, {0.005, 100}, {inf, 100}}, 0.001, true},
		{"p99 past the last finite bound", []histBucket{{0.001, 10}, {30, 90}, {inf, 100}}, inf, true},
		{"no acquire", []histBucket{{0.001, 0}, {inf, 0}}, 0, false},
		{"no bucket", nil, 0, false},
	} {
		got, found := histogramPct(c.buckets, 99)
		if found != c.found || (found && got != c.want) {
			t.Errorf("%s: %v, %t; want %v, %t", c.name, got, found, c.want, c.found)
		}
	}
}

func metricsSample(at int, series map[string]float64) sample {
	return sample{At: time.Date(2026, 10, 28, 9, 0, at, 0, time.UTC), InWindow: true, MetricsInWindow: true, Metrics: series}
}

func TestSummarizeMetricsTakesMaximaAndDeltas(t *testing.T) {
	bucket := func(pool, le string) string {
		return metricKey("envoy_dispatch_db_pool_acquire_seconds_bucket", map[string]string{"pool": pool, "le": le})
	}
	pool := func(name, p string) string { return metricKey(name, map[string]string{"pool": p}) }
	class := func(name, c string) string { return metricKey(name, map[string]string{"class": c}) }
	refused := func(c, reason string) string {
		return metricKey("dispatch_http_refused_total", map[string]string{"class": c, "reason": reason})
	}
	dropped := func(level string) string {
		return metricKey("dispatch_log_dropped_total", map[string]string{"level": level})
	}
	first := map[string]float64{
		bucket("requests", "0.001"): 100, bucket("requests", "0.005"): 100, bucket("requests", "30"): 100, bucket("requests", "+Inf"): 100,
		pool("envoy_dispatch_db_pool_acquire_seconds_count", "requests"): 100, pool("envoy_dispatch_db_pool_acquire_seconds_count", "request-role"): 50,
		pool("dispatch_db_pool_waiting", "requests"): 1, pool("dispatch_db_pool_in_use_conns", "requests"): 10,
		class("dispatch_http_queued", "read"): 0, class("dispatch_http_queued", "write"): 2,
		class("dispatch_http_in_flight", "read"): 5, class("dispatch_http_in_flight", "write"): 1,
		refused("read", "queue_full"): 3, refused("write", "queue_full"): 1, refused("read", "wait_exceeded"): 0,
		"dispatch_doc_writer_queued": 0, "dispatch_settlements_running": 1, "dispatch_settlements_waiting": 0,
		dropped("info"): 5, dropped("debug"): 0,
	}
	mid := maps.Clone(first)
	maps.Copy(mid, map[string]float64{
		pool("dispatch_db_pool_waiting", "requests"): 40, pool("dispatch_db_pool_in_use_conns", "requests"): 64,
		class("dispatch_http_queued", "write"): 9, "dispatch_doc_writer_queued": 4, "dispatch_settlements_waiting": 3,
	})
	last := map[string]float64{
		bucket("requests", "0.001"): 1080, bucket("requests", "0.005"): 1095, bucket("requests", "30"): 1100, bucket("requests", "+Inf"): 1100,
		pool("envoy_dispatch_db_pool_acquire_seconds_count", "requests"): 1100, pool("envoy_dispatch_db_pool_acquire_seconds_count", "request-role"): 550,
		bucket("background", "0.001"): 0, bucket("background", "30"): 0, bucket("background", "+Inf"): 10,
		pool("envoy_dispatch_db_pool_acquire_seconds_count", "background"): 10,
		pool("dispatch_db_pool_waiting", "requests"):                       0, pool("dispatch_db_pool_in_use_conns", "requests"): 12,
		class("dispatch_http_queued", "read"): 1, class("dispatch_http_queued", "write"): 0,
		class("dispatch_http_in_flight", "read"): 7, class("dispatch_http_in_flight", "write"): 1,
		refused("read", "queue_full"): 10, refused("write", "queue_full"): 4, refused("read", "wait_exceeded"): 2,
		"dispatch_doc_writer_queued": 1, "dispatch_settlements_running": 2, "dispatch_settlements_waiting": 0,
		dropped("info"): 9, dropped("debug"): 1,
	}
	failed := sample{At: time.Date(2026, 10, 28, 9, 0, 7, 0, time.UTC), InWindow: true, MetricsInWindow: true, FailedReads: []string{readMetrics}}
	outside := metricsSample(59, map[string]float64{pool("dispatch_db_pool_waiting", "requests"): 999})
	outside.InWindow, outside.MetricsInWindow = false, false
	summarize := func(ss ...sample) metricsSummary { return summarizeMetrics(ss, counterIncreases(ss), 500) }
	m := summarize(metricsSample(0, first), metricsSample(5, mid), failed, metricsSample(10, last), outside)

	if m.Scraped != 3 || m.Skipped != 1 {
		t.Fatalf("scraped %d skipped %d, want 3 and 1", m.Scraped, m.Skipped)
	}
	req := m.Pools["requests"]
	if req.WaitingMax == nil || *req.WaitingMax != 40 || req.InUseMax == nil || *req.InUseMax != 64 {
		t.Errorf("requests pool waiting %v in use %v, want maxima 40 and 64", req.WaitingMax, req.InUseMax)
	}
	if req.AcquireP99Ms == nil || *req.AcquireP99Ms != 5 || req.AcquireP99AboveMs != nil {
		t.Errorf("requests pool acquire p99 %v (above %v), want the 5 ms bucket", req.AcquireP99Ms, req.AcquireP99AboveMs)
	}
	if req.Checkouts == nil || *req.Checkouts != 1000 {
		t.Errorf("requests pool checkouts %v, want 1000", req.Checkouts)
	}
	bg := m.Pools["background"]
	if bg.AcquireP99Ms != nil || bg.AcquireP99AboveMs == nil || *bg.AcquireP99AboveMs != 30000 || bg.WaitingMax != nil {
		t.Errorf("background pool: p99 %v above %v waiting %v; want past 30,000 ms and no waiting series", bg.AcquireP99Ms, bg.AcquireP99AboveMs, bg.WaitingMax)
	}
	if m.CheckoutsPerRequest == nil || *m.CheckoutsPerRequest != 3 {
		t.Errorf("checkouts per request %v, want (1000 + 500) / 500 = 3", m.CheckoutsPerRequest)
	}
	if m.HTTPQueuedMax["read"] != 1 || m.HTTPQueuedMax["write"] != 9 || m.HTTPInFlightMax["read"] != 7 || m.HTTPInFlightMax["write"] != 1 {
		t.Errorf("HTTP queued %v in flight %v", m.HTTPQueuedMax, m.HTTPInFlightMax)
	}
	if m.HTTPRefused["queue_full"] != 10 || m.HTTPRefused["wait_exceeded"] != 2 {
		t.Errorf("HTTP refused %v, want queue_full 10 (both classes) and wait_exceeded 2", m.HTTPRefused)
	}
	if *m.DocWriterQueuedMax != 4 || *m.SettlementsRunningMax != 2 || *m.SettlementsWaitingMax != 3 || *m.LogDropped != 5 {
		t.Errorf("doc writer %v settlements %v / %v log dropped %v; want 4, 2 / 3, 5",
			*m.DocWriterQueuedMax, *m.SettlementsRunningMax, *m.SettlementsWaitingMax, *m.LogDropped)
	}

	none := summarize(failed, failed)
	if none.Scraped != 0 || none.Skipped != 2 || none.Pools != nil || none.CheckoutsPerRequest != nil || none.LogDropped != nil {
		t.Errorf("no scrape worked: %+v", none)
	}
	one := summarize(metricsSample(0, first))
	if one.Pools["requests"].WaitingMax == nil || one.Pools["requests"].Checkouts != nil || one.CheckoutsPerRequest != nil || one.LogDropped != nil {
		t.Errorf("one sample: %+v", one)
	}
}

// A restart of Dispatch starts its pool counters again from 0, so the Pools row sums each scrape's
// increase over the one before it: a flagged restart, or a counter that fell, counts the new
// Dispatch's scrape whole, and a scrape taken while the restart runs counts nothing. The window's
// 71 acquires are 50 before the restart, 5 in the new Dispatch's first scrape and 16 after it.
func TestAPoolRowCountsItsAcquiresOnBothSidesOfARestart(t *testing.T) {
	t.Parallel()
	bucket := func(le string) string {
		return metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "requests", "le": le})
	}
	requests := func(name string) string { return metricKey(name, map[string]string{"pool": "requests"}) }
	scrape := func(fast, slow float64) map[string]float64 {
		return map[string]float64{
			bucket("0.001"): fast, bucket("30"): fast + slow, bucket("+Inf"): fast + slow,
			requests(poolAcquireMetric + "_count"): fast + slow, requests("dispatch_db_pool_in_use_conns"): 3,
		}
	}
	at := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	keep := func(s *sampler, m map[string]float64) {
		sm := sample{At: at.Add(time.Duration(len(s.samples)) * 5 * time.Second), InWindow: true, MetricsInWindow: true, Metrics: m}
		sm.restartScrape, sm.newProcesses = s.answeredScrape(s.scrapeGeneration())
		s.keep(sm)
	}
	read := func(v *float64) any {
		if v == nil {
			return "absent"
		}
		return *v
	}
	check := func(what string, s *sampler) {
		t.Helper()
		m := summarizeMetrics(s.all(), counterIncreases(s.all()), 71)
		row := m.Pools["requests"]
		if row.Checkouts == nil || *row.Checkouts != 71 {
			t.Errorf("%s: checkouts = %v, want the 71 acquires on both sides of the restart", what, read(row.Checkouts))
		}
		if m.CheckoutsPerRequest == nil || *m.CheckoutsPerRequest != 1 {
			t.Errorf("%s: checkouts per request = %v, want 71 over 71", what, read(m.CheckoutsPerRequest))
		}
		if row.AcquireP99Ms == nil || *row.AcquireP99Ms != 30_000 {
			t.Errorf("%s: acquire p99 = %v ms, want the 30,000 ms bucket of the 71st of 71 acquires", what, read(row.AcquireP99Ms))
		}
		if row.InUseMax == nil || *row.InUseMax != 3 {
			t.Errorf("%s: in use max = %v, want the gauge's 3", what, read(row.InUseMax))
		}
	}

	flagged := &sampler{}
	keep(flagged, scrape(100, 0))
	keep(flagged, scrape(140, 10))
	flagged.setRestarting("dispatch")
	keep(flagged, scrape(1, 0))
	flagged.endRestart(true)
	keep(flagged, scrape(4, 1))
	keep(flagged, scrape(20, 1))
	check("across a flagged restart", flagged)

	fell := &sampler{}
	for _, m := range []map[string]float64{scrape(100, 0), scrape(140, 10), scrape(4, 1), scrape(20, 1)} {
		keep(fell, m)
	}
	check("across counters that fell", fell)
}

// The window's counts end with the last scrape that answered by the window's end. After a baseline
// that answered in the window, a scrape that answered after the window's end, though its sample is
// in the sampler's window, adds nothing to either table.
func TestAScrapeThatAnswersAfterTheWindowCountsNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var scrapes atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metrics":
			count := 100
			if scrapes.Add(1) > 1 {
				count = 150
			}
			_, _ = fmt.Fprintf(w, "%s_count{pool=\"requests\"} %d\n", poolAcquireMetric, count)
			_, _ = fmt.Fprintf(w, "%s_count{lock=\"owner-lock/project\"} %d\n", advisoryLockWaitMetric, count)
		case "/debug/pprof/goroutine":
			_, _ = fmt.Fprintln(w, "goroutine profile: total 1")
		case "/varz", "/jsz":
			_, _ = fmt.Fprintln(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer endpoint.Close()
	smp := newSampler(endpoints{pids: map[string]int{}, pg: "postgres://postgres@" + testport.Refused(t) + "/window?sslmode=disable",
		pprof: endpoint.URL, metrics: endpoint.URL, natsMon: endpoint.URL})
	start := time.Now()
	winStart, winEnd := start.Add(-time.Minute), start.Add(2*time.Second)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		smp.loop(ctx, winStart, winEnd, log.New(io.Discard, "", 0))
	}()
	testwait.Until(t, "the sampler to keep its baseline", func() (int, bool) {
		n := len(smp.all())
		return n, n >= 1
	})
	testwait.Until(t, "the window to end", func() (time.Duration, bool) {
		left := time.Until(winEnd)
		return left, left < 0
	})
	smp.sampleNow()
	testwait.Until(t, "the sampler to keep the late read", func() (int, bool) {
		n := len(smp.all())
		return n, n >= 2
	})
	cancel()
	testwait.Receive(t, "the sampler loop to finish", loopDone)
	ss := smp.all()
	if base := ss[0]; !base.MetricsInWindow || base.Metrics == nil {
		t.Fatalf("baseline answered %v, window end %v: metrics in window %t; want a baseline that answered in the window", base.MetricsAt, winEnd, base.MetricsInWindow)
	}
	if late := ss[1]; !late.InWindow || late.MetricsInWindow || !late.MetricsAt.After(winEnd) || late.Metrics == nil {
		t.Fatalf("late sample dated %v, metrics answered %v, window end %v: in window %t, metrics in window %t; want a sample within the sampler's window whose metrics answered after the window's end",
			late.At, late.MetricsAt, winEnd, late.InWindow, late.MetricsInWindow)
	}
	increase := counterIncreases(ss)
	if len(increase) != 0 {
		t.Errorf("the scrape that answered after the window counts %v, want nothing", increase)
	}
	if m := summarizeMetrics(ss, increase, 1); m.Scraped != 1 || m.Pools["requests"].Checkouts != nil {
		t.Errorf("the window reads %+v, want the baseline alone and no checkouts", m)
	}
}

// A scrape counts by the state of the restart when its /metrics answered, not when the sampler keeps
// it. The old Dispatch answers 150 over the baseline's 100, and the restart starts while the sample's
// NATS read is held, before the sampler keeps it; the new Dispatch's first scrape answers 5. The
// window's checkouts and lock waits are the 50 before the restart and the new Dispatch's 5, whether
// the restart ends after the old scrape is kept or before.
func TestAScrapeThatAnsweredBeforeARestartKeepsItsIncrease(t *testing.T) {
	t.Parallel()
	for _, endsBeforeKeep := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart ends before the keep %t", endsBeforeKeep), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var scrapes, varz atomic.Int32
			held, release := make(chan struct{}), make(chan struct{})
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/metrics":
					count := [...]int{100, 150, 5}[min(scrapes.Add(1), 3)-1]
					_, _ = fmt.Fprintf(w, "%s_count{pool=\"requests\"} %d\n", poolAcquireMetric, count)
					_, _ = fmt.Fprintf(w, "%s_count{lock=\"owner-lock/project\"} %d\n", advisoryLockWaitMetric, count)
				case "/varz":
					if varz.Add(1) == 2 {
						close(held)
						select {
						case <-release:
						case <-ctx.Done():
							return
						}
					}
					_, _ = fmt.Fprintln(w, "{}")
				case "/debug/pprof/goroutine":
					_, _ = fmt.Fprintln(w, "goroutine profile: total 1")
				case "/jsz":
					_, _ = fmt.Fprintln(w, "{}")
				default:
					http.NotFound(w, r)
				}
			}))
			defer endpoint.Close()
			smp := newSampler(endpoints{pids: map[string]int{}, pg: "postgres://postgres@" + testport.Refused(t) + "/restart?sslmode=disable",
				pprof: endpoint.URL, metrics: endpoint.URL, natsMon: endpoint.URL})
			loopDone := make(chan struct{})
			go func() {
				defer close(loopDone)
				smp.loop(ctx, time.Now().Add(-time.Minute), time.Now().Add(time.Minute), log.New(io.Discard, "", 0))
			}()
			kept := func(want int) {
				t.Helper()
				testwait.Until(t, fmt.Sprintf("the sampler to keep %d reads", want), func() (int, bool) {
					n := len(smp.all())
					return n, n >= want
				})
			}
			kept(1)
			smp.sampleNow()
			testwait.Receive(t, "the old Dispatch's answer to reach the held NATS read", held)
			smp.setRestarting("dispatch")
			if endsBeforeKeep {
				smp.endRestart(true)
			}
			close(release)
			kept(2)
			if !endsBeforeKeep {
				smp.endRestart(true)
			}
			smp.sampleNow()
			kept(3)
			cancel()
			testwait.Receive(t, "the sampler loop to finish", loopDone)
			increase := counterIncreases(smp.all())
			for _, key := range []string{
				metricKey(poolAcquireMetric+"_count", map[string]string{"pool": "requests"}),
				metricKey(advisoryLockWaitMetric+"_count", map[string]string{"lock": "owner-lock/project"}),
			} {
				if got := increase[key]; got != 55 {
					t.Errorf("%s = %g, want the old Dispatch's 50 and the new one's 5", key, got)
				}
			}
		})
	}
}
