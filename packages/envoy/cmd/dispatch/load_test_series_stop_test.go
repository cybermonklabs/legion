package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheCommitStampSenderSendsAfterThePoolsAreClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	listening, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("connect the listening process: %v", err)
	}
	defer func() { _ = listening.Close(ctx) }()
	if _, err := listening.Exec(ctx, "listen "+store.CommitsChannel); err != nil {
		t.Fatalf("listen on %s: %v", store.CommitsChannel, err)
	}
	heard := func(want string) {
		t.Helper()
		waiting, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		notification, err := listening.WaitForNotification(waiting)
		if err != nil || notification.Payload != want {
			t.Fatalf("the listening process heard %+v, %v; want the stamp %s", notification, err, want)
		}
	}
	sender := &commitStampSender{pool: database.Pool}
	t.Cleanup(sender.close)
	if err := sender.send(ctx, []string{"1:1"}); err != nil {
		t.Fatalf("send a stamp while the pools serve: %v", err)
	}
	heard("1:1")
	database.Pool.Close()
	if err := sender.send(ctx, []string{"2:2"}); err != nil {
		t.Fatalf("send a stamp once the pools are closed: %v", err)
	}
	heard("2:2")
}

func TestTheFinalLinesCarryEverySeriesOfTheLoadTestPrefix(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	registry.NewHistogram(core.DeliveryViewDirtyAgeMetric, "the hub's dirty ages", metrics.DefaultBuckets).Observe(0.5)
	registry.NewHistogram(core.DeliveryViewRecomputeMetric, "the hub's recomputes", metrics.DefaultBuckets).Observe(0.1)
	registry.NewCounter(api.GitHubRequestsMetric, "the server's GitHub calls").Inc([2]string{"caller", "results"})
	added := loadTestSeriesPrefix + "added_by_a_later_change_total"
	registry.NewCounter(added, "a series no load test reads yet").Inc()
	other := "go_final_lines_test_held"
	otherCalls := 0
	registry.NewGaugeFunc(other, "a series of another family", func() int64 { otherCalls++; return 1 })
	logged := &logtest.Buffer{}
	writeFinalMetrics(slog.New(slog.NewJSONHandler(logged, nil)), nil, registry, true)
	lines, _ := finalLines(t, logged)
	for _, series := range []string{core.DeliveryViewDirtyAgeMetric + "_count", core.DeliveryViewRecomputeMetric + "_count", api.GitHubRequestsMetric, added} {
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, series) }) {
			t.Errorf("the final lines hold no %s:\n%s", series, finalText(lines))
		}
	}
	if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, other) }) || otherCalls != 0 {
		t.Errorf("the final lines hold %s, whose name lacks %s, or called its function (%d calls):\n%s", other, loadTestSeriesPrefix, otherCalls, finalText(lines))
	}
}

// TestTheFinalLinesAreTheScrapesLinesOfThePrefix holds a metric of each kind of the registry under the
// prefix and one under another name, and one gauge group with a family of each.
func TestTheFinalLinesAreTheScrapesLinesOfThePrefix(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	labels := []metrics.Label{{Name: "kind", Values: []string{"b", "a"}}}
	samples := func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Labels: [][2]string{{"kind", "b"}}, Value: 2}, {Labels: [][2]string{{"kind", "a"}}, FloatValue: 1.5}}
	}
	other := "dispatch_db_"
	for _, prefix := range []string{other, loadTestSeriesPrefix} {
		counted := registry.NewCounter(prefix+"test_total", "a counter")
		counted.Inc([2]string{"kind", "b"})
		counted.Inc([2]string{"kind", "a"})
		registry.NewDurationCounter(prefix+"test_duration_seconds_total", "a counter of nanoseconds").Add(int64(1500 * time.Millisecond))
		registry.NewSecondsCounter(prefix+"test_seconds_total", "a counter of seconds").Series([2]string{"kind", "a"}).Add(1234567 * time.Microsecond)
		registry.NewHistogram(prefix+"test_seconds", "a histogram", metrics.DefaultBuckets).Observe(0.3, [2]string{"kind", "a"})
		registry.NewGauge(prefix+"test_gauge", "a gauge").Set(3)
		registry.NewGaugeFunc(prefix+"test_func", "a gauge of a function", func() int64 { return 4 })
		registry.NewOptionalGaugeFunc(prefix+"test_absent", "a gauge with no sample", func() (int64, bool) { return 0, false })
		registry.NewFloatGaugeFunc(prefix+"test_float", "a gauge of a fraction", func() float64 { return 0.25 })
		registry.NewGaugeSetFunc(prefix+"test_set", "a gauge set", samples)
		registry.NewFixedCounter(prefix+"test_fixed_total", "a counter of fixed labels", labels...)
		registry.NewFixedHistogramWithMax(prefix+"test_fixed_seconds", "a histogram of fixed labels and its maximum", metrics.DefaultBuckets,
			clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)), labels...)
	}
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: other + "test_group", Help: "a family of another name"}, {Name: loadTestSeriesPrefix + "test_group_total", Help: "a family of the prefix", Counter: true},
	}, func() [][]metrics.GaugeSample { return [][]metrics.GaugeSample{samples(), samples()} })

	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var want strings.Builder
	types := 0
	for line := range strings.Lines(scrape.Body.String()) {
		name, typed := strings.CutPrefix(line, "# TYPE ")
		if !strings.HasPrefix(strings.TrimPrefix(name, "# HELP "), loadTestSeriesPrefix) {
			continue
		}
		want.WriteString(line)
		if typed {
			types++
		}
	}
	if types != 13 {
		t.Fatalf("premise: the scrape holds %d metrics of %s, want 13:\n%s", types, loadTestSeriesPrefix, scrape.Body)
	}
	logged := &logtest.Buffer{}
	writeFinalMetrics(slog.New(slog.NewJSONHandler(logged, nil)), nil, registry, true)
	if lines, _ := finalLines(t, logged); finalText(lines) != want.String() {
		t.Errorf("the final lines are\n%s\nwant the scrape's lines of %s\n%s", finalText(lines), loadTestSeriesPrefix, want.String())
	}
}
