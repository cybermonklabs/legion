package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

func (startup *startupState) buildAppContext() bool {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	broker, boot, built := startup.broker, startup.boot, startup.built
	releaseEnv := startup.releaseEnv
	if !boot.MigrateStep {
		// Finish the status fix before assigning owners and before the server can write.
		releaseEnv.ParentStatusRule = boot.ParentStatusRule
		releaseEnv.ParentStatusDeps = api.Deps{Store: database, Docs: documentService, Events: broker}
		releaseEnv.ParentStatusLeases = startup.leases.parentStatusFix
		if err := releasePasses[parentStatusReleasePass].run(ctx, releaseEnv); err != nil {
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				slog.Info("dispatch: stopped while waiting for the parent status fix")
				return false
			}
			slog.Error("dispatch: run the parent status fix", "error", err)
			os.Exit(1)
		}
	}
	parentStatusRule, err := api.ReadParentStatusFix(ctx, database.Pool, boot.ParentStatusRule)
	if err != nil {
		if !boot.MigrateStep && ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return false
		}
		slog.Error("dispatch: read the parent status fix", "error", err)
		startup.exitBoot()
	}
	if !boot.MigrateStep {
		releaseEnv.ProjectOwnerFallback = boot.ProjectOwnerFallback
		if err := releasePasses[projectOwnersReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: give every project an owner", "error", err)
			os.Exit(1)
		}
	}
	// The app context is built only now, so the rule the fix answered reaches the server
	// (api.DepsInput through appContextOptions). Nothing above reads it.
	built.ParentStatusRule = parentStatusRule
	recipientDeps := startup.roleHolderDeps(database)
	built.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, recipientDeps, ids)
	}
	appCtx, err := routes.BuildAppContext(appContextOptions(boot, built))
	if err != nil {
		slog.Error("dispatch: build app context", "error", err)
		startup.exitBoot()
	}
	startup.appCtx = appCtx
	return true
}
