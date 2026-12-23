package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/poolguard"
)

// buildAppContext answers false for a stop during the step-off boot's parent status repair.
func (startup *startupState) buildAppContext() bool {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	parentStatusRule, err := api.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		slog.Error("dispatch: read the projects of the parent status rule", "error", err)
		startup.exitBoot()
	}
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
	if !boot.MigrateStep {
		releaseEnv := startup.releaseEnv
		// The passes write through this context's store, which a caller that builds the context
		// without openDatabase, as a test does, gives only here.
		releaseEnv.Database = database
		// The repair restores asks as a person's reopen does, so it runs on the API's own
		// dependencies (appCtx.APIDeps), which the routes run on. It can restore asks and take the
		// copy lock, so it runs before the owner grants append events.
		releaseEnv.ParentStatusDeps = appCtx.APIDeps()
		// Boot pass.
		err := releasePasses[parentStatusReleasePass].run(ctx, releaseEnv)
		if ctx.Err() != nil {
			slog.Info("dispatch: stopped during the parent status repair")
			return false
		}
		if err != nil {
			slog.Error("dispatch: run the parent status repair", "error", err)
			os.Exit(1)
		}
		releaseEnv.ProjectOwnerFallback = boot.ProjectOwnerFallback
		// Boot pass.
		if err := releasePasses[projectOwnersReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: give every project an owner", "error", err)
			os.Exit(1)
		}
	}
	startup.appCtx = appCtx
	return true
}
