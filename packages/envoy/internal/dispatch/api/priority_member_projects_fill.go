package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RunPriorityMemberProjectsFill(ctx context.Context, database *store.Store) {
	ctx = store.WithSystemWork(ctx)
	for {
		_, err := database.FillPriorityMemberProjects(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		if errors.Is(err, store.ErrPriorityMemberProjectsProgressGone) {
			slog.Error("dispatch: the priority member projects fill has no progress record", "error", err)
			return
		}
		slog.Warn("dispatch: the priority member projects pass failed", "error", err)
		if err := clock.Real().Sleep(ctx, time.Second); err != nil {
			return
		}
	}
}

func RunPriorityMemberProjectsDrain(ctx context.Context, database *store.Store) {
	ctx = store.WithSystemWork(ctx)
	for {
		err := database.RunPriorityMemberProjectsDrain(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("dispatch: the priority member projects drain failed", "error", err)
		if err := clock.Real().Sleep(ctx, time.Second); err != nil {
			return
		}
	}
}
