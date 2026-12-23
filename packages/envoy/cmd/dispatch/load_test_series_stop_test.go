package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The commit stamps' sender sends on a connection of its own, so a stamp queued as the shutdown
// closes the pools still reaches every process listening: its send after the close is heard as
// the one before it was.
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

// The final lines carry every series of loadTestSeriesPrefix the process registers, whichever
// package registers it: the live hub's two series, the count of the server's GitHub calls and a
// series no load test reads yet among them, so a process that ends inside a measured window keeps
// what each counted after its last scrape. A series of any other name is left out, its function
// not called.
func TestTheFinalLinesCarryEverySeriesOfTheLoadTestPrefix(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	registry.NewHistogram(api.DeliveryViewDirtyAgeMetric, "the hub's dirty ages", metrics.DefaultBuckets).Observe(0.5)
	registry.NewHistogram(api.DeliveryViewRecomputeMetric, "the hub's recomputes", metrics.DefaultBuckets).Observe(0.1)
	registry.NewCounter(api.GitHubRequestsMetric, "the server's GitHub calls").Inc([2]string{"caller", "results"})
	added := loadTestSeriesPrefix + "added_by_a_later_change_total"
	registry.NewCounter(added, "a series no load test reads yet").Inc()
	other := "go_final_lines_test_held"
	otherCalls := 0
	registry.NewGaugeFunc(other, "a series of another family", func() int64 { otherCalls++; return 1 })
	logged := &logtest.Buffer{}
	writeFinalMetrics(slog.New(slog.NewJSONHandler(logged, nil)), nil, registry, true)
	lines, _ := finalLines(t, logged)
	for _, series := range []string{api.DeliveryViewDirtyAgeMetric + "_count", api.DeliveryViewRecomputeMetric + "_count", api.GitHubRequestsMetric, added} {
		if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, series) }) {
			t.Errorf("the final lines hold no %s:\n%s", series, finalText(lines))
		}
	}
	if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, other) }) || otherCalls != 0 {
		t.Errorf("the final lines hold %s, whose name lacks %s, or called its function (%d calls):\n%s", other, loadTestSeriesPrefix, otherCalls, finalText(lines))
	}
}
