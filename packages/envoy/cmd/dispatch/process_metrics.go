package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
)

const runCountTimeout = 2 * time.Second

type runFigures struct {
	background  api.Background
	documents   *docs.Service
	conditional *githubapp.ConditionalReads
}

func registerRunMetrics(registry *metrics.Registry, figures runFigures) {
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
