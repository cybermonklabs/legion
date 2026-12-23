package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

func (startup *startupState) buildAppContext() (closeWatch func(), ok bool) {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	appCfg, natsClient, gitHubCalls := startup.appCfg, startup.natsClient, startup.gitHubCalls
	parentStatusRule, err := api.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		slog.Error("dispatch: read the projects of the parent status rule", "error", err)
		startup.exitBoot()
	}
	ciReconcileInterval := cireconcile.Interval
	if boot.CIReconcileInterval > 0 {
		ciReconcileInterval = boot.CIReconcileInterval
	}
	ciInstance := &registeredInstance{}
	ciVerifyWatch := newCIVerifyWatch()
	endWatch := func() { endCIVerifyWatch(clock.Real(), ciVerifyWatch.End, startup.exitDeadline) }
	returned := false
	defer func() {
		if !returned {
			endWatch()
		}
	}()
	reconciler, err := ciReconciler(natsClient, database, appCfg, boot.GitHubAPIBase, boot.VerdictAppID, ciReconcileInterval, ciInstance, gitHubCalls, ciVerifyWatch)
	if err != nil {
		slog.Error("dispatch: open the CI reconcile pass", "error", err)
		startup.exitBoot()
	}
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	if natsClient != nil {
		built.CIRecords = settlerRecords
		built.CIStamps = ciRecordStamps{records: windowRecords}
		built.CheckStatesCurrentHeadExpiry = reconciler == nil
	}
	built.ParentStatusRule = parentStatusRule
	recipientDeps := startup.roleHolderDeps(database)
	built.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, recipientDeps, ids)
	}
	// This process's one shared LISTEN connection (configureWakes registers the loops' wakes and
	// startStoreLoops the document rooms' room sync on it). It is built here, before the app
	// context, because the server hears the relay's settle notices on it (api.Deps.Notices,
	// through appContextOptions): a message create's and a Retry's wait for the relay's outcome
	// answers within the second spec R5 asks (dispatch://INFRA-7343). The API registers its
	// handler as routes.New builds the server, so prepareServer runs the hub after that line - a
	// hub takes no registration once it runs.
	listenerHub := &pglisten.Hub{
		Owner: "dispatch",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+startup.documentService.ProcessID())
		},
	}
	built.Notices = listenerHub
	startup.listenerHub = listenerHub
	appCtx, err := routes.BuildAppContext(appContextOptions(boot, built))
	if err != nil {
		slog.Error("dispatch: build app context", "error", err)
		startup.exitBoot()
	}
	if !boot.MigrateStep {
		releaseEnv := startup.releaseEnv
		releaseEnv.Database = database
		releaseEnv.ParentStatusDeps = appCtx.APIDeps()
		err := releasePasses[parentStatusReleasePass].run(ctx, releaseEnv)
		if ctx.Err() != nil {
			slog.Info("dispatch: stopped during the parent status repair")
			return nil, false
		}
		if err != nil {
			slog.Error("dispatch: run the parent status repair", "error", err)
			os.Exit(1)
		}
		releaseEnv.ProjectOwnerFallback = boot.ProjectOwnerFallback
		if err := releasePasses[projectOwnersReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: give every project an owner", "error", err)
			os.Exit(1)
		}
	}
	startup.appCtx = appCtx
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = ciInstance
	startup.reconciler = reconciler
	startup.windowRecords = windowRecords
	startup.windowReconcileRecords = windowRecords.BoundedHeadReads()
	returned = true
	return endWatch, true
}
