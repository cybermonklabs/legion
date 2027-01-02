package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const workspaceGroupExpiryEvery = 30 * time.Second

func (state *startupState) startWorkspaceGroupExpiry() {
	if !state.boot.RoleFront.Enforced() && state.boot.RoleFront.Group("admin") == "\x00" {
		return
	}
	state.runner.startJob(jobWorkspaceGroupExpiry, func() {
		tick := time.NewTicker(workspaceGroupExpiryEvery)
		defer tick.Stop()
		for {
			expireWorkspaceGroups(state.ctx, state.database.Pool, state.broker, time.Now())
			select {
			case <-state.ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
}

func expireWorkspaceGroups(ctx context.Context, pool *store.Pool, broker *events.Broker, now time.Time) {
	var written access.WorkspaceGroupsWritten
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		written, err = access.ExpireWorkspaceGroups(ctx, tx, broker, now)
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the expiry of the workspace groups failed; it runs again", "error", err)
		}
		return
	}
	for _, event := range written.Events {
		broker.Publish(event)
	}
	if len(written.Changed) == 0 {
		return
	}
	age := "no group set was ever received"
	if !written.AsOf.IsZero() {
		age = now.Sub(written.AsOf).Round(time.Second).String()
	}
	slog.Warn("dispatch: emptied every workspace group: the group set from Google Workspace is older than 15 minutes",
		"groups", len(written.Changed), "as_of", written.AsOf.UTC().Format(time.RFC3339), "age", age)
}
