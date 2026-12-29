package main

import (
	"context"
	"log/slog"
	runtimemetrics "runtime/metrics"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
)

// runCountTimeout bounds the one statement a scrape of /metrics makes, the count of the command-bar
// runs in each state; a scrape it does not answer within it carries no sample of the runs.
const runCountTimeout = 2 * time.Second

// runtimeSamples are the runtime/metrics samples the process figures read, in the order of
// processFamilies.
var runtimeSamples = [...]string{
	"/sched/goroutines:goroutines",
	"/gc/heap/live:bytes",
	"/memory/classes/total:bytes",
	"/gc/gomemlimit:bytes",
}

var processFamilies = []metrics.GaugeFamily{
	{Name: "envoy_dispatch_process_goroutines", Help: "Goroutines of this process"},
	{Name: "envoy_dispatch_process_heap_live_bytes", Help: "Live heap of this process as of its last collection, in bytes"},
	{Name: "envoy_dispatch_process_memory_total_bytes", Help: "All the memory the Go runtime of this process has mapped, in bytes"},
	{Name: "envoy_dispatch_process_memory_limit_bytes", Help: "The Go memory limit of this process, in bytes: GOMEMLIMIT, or 9223372036854775807 where none is set"},
}

// processFigures is what /metrics reads this process's memory and its command-bar runs from.
type processFigures struct {
	// started is when this process started.
	started time.Time
	// background is the API server's: its runs, its call slots and its caches.
	background api.Background
	// documents holds the document read cache, conditional the GitHub answers kept for
	// conditional reads.
	documents   *docs.Service
	conditional *githubapp.ConditionalReads
}

// registerProcessMetrics adds to registry the figures doc.go names under Prometheus metrics:
// envoy_dispatch_process_goroutines, _heap_live_bytes, _memory_total_bytes, _memory_limit_bytes
// and _start_time_seconds; envoy_dispatch_cache_bytes for each cache a share of the memory limit
// bounds; envoy_dispatch_going_runs, the database's command-bar runs working, queued and waiting
// for their person; and envoy_dispatch_going_call_slots_in_use.
func registerProcessMetrics(registry *metrics.Registry, figures processFigures) {
	registry.NewGaugeGroupFunc(processFamilies, func() [][]metrics.GaugeSample {
		samples := make([]runtimemetrics.Sample, len(runtimeSamples))
		for index, name := range runtimeSamples {
			samples[index].Name = name
		}
		runtimemetrics.Read(samples)
		groups := make([][]metrics.GaugeSample, len(samples))
		for index, sample := range samples {
			if sample.Value.Kind() == runtimemetrics.KindUint64 {
				groups[index] = []metrics.GaugeSample{{Value: int64(min(sample.Value.Uint64(), 1<<63-1))}}
			}
		}
		return groups
	})
	registry.NewGaugeFunc("envoy_dispatch_process_start_time_seconds", "When this process started, in Unix seconds",
		func() int64 { return figures.started.Unix() })
	registry.NewGaugeSetFunc("envoy_dispatch_cache_bytes",
		"Bytes held by each cache whose bound is a share of the memory limit: the document read cache, the display-tree cache, the list-answer cache, the comment-list cache and the GitHub conditional-read cache",
		func() []metrics.GaugeSample {
			return []metrics.GaugeSample{
				{Labels: [][2]string{{"cache", "read"}}, Value: figures.documents.RoomFigures().ReadCache.Bytes},
				{Labels: [][2]string{{"cache", "display_tree"}}, Value: pmdoc.DisplayCacheHeld()},
				{Labels: [][2]string{{"cache", "list_answer"}}, Value: figures.background.ListAnswerBytes()},
				{Labels: [][2]string{{"cache", "comment_list"}}, Value: figures.background.CommentListBytes()},
				{Labels: [][2]string{{"cache", "github_conditional"}}, Value: figures.conditional.Held()},
			}
		})
	registry.NewGaugeSetFunc("envoy_dispatch_going_runs", "Command-bar runs of the database working, queued, and waiting for their person",
		func() []metrics.GaugeSample {
			ctx, cancel := context.WithTimeout(context.Background(), runCountTimeout)
			defer cancel()
			counts, err := figures.background.GoingRunCounts(ctx)
			if err != nil {
				slog.Warn("dispatch: count the command-bar runs in each state for /metrics", "error", err)
				return nil
			}
			return []metrics.GaugeSample{
				{Labels: [][2]string{{"state", "working"}}, Value: counts.Working},
				{Labels: [][2]string{{"state", "queued"}}, Value: counts.Queued},
				{Labels: [][2]string{{"state", "waiting"}}, Value: counts.Waiting},
			}
		})
	registry.NewGaugeFunc("envoy_dispatch_going_call_slots_in_use", "Command-bar calls of this process that hold one of the planner's call slots now",
		figures.background.GoingCallsInUse)
}
