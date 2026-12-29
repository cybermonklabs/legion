//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/poolguard"
)

func (startup *startupState) buildAppContext() bool {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	appCfg, natsClient := startup.appCfg, startup.natsClient
	parentStatusRule, err := api.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		slog.Error("dispatch: read the projects of the parent status rule", "error", err)
		startup.exitBoot()
	}
	ciReconcileInterval := cireconcile.Interval
	if boot.CIReconcileInterval > 0 {
		ciReconcileInterval = boot.CIReconcileInterval
	}
	ciPollingAvailable := natsClient != nil && appCfg != nil && appCfg.PEM != ""
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	// Display confirmation and claim protection use the same leader read and grant.
	built.MarkOwners = boot.MarkOwners
	if len(boot.MarkOwners) > 0 {
		if natsClient == nil {
			slog.Error("dispatch: ENVOY_MARK_OWNERS requires a NATS connection")
			startup.exitBoot()
		}
		built.ReadMark, err = dispatchMarkReader(natsClient)
		if err != nil {
			slog.Error("dispatch: open the store for ENVOY_MARK_OWNERS", "error", err)
			startup.exitBoot()
		}
	}
	if natsClient != nil {
		built.CIRecords = settlerRecords
		built.CIStamps = ciRecordStamps{records: windowRecords}
		built.CheckStatesCurrentHeadExpiry = !ciPollingAvailable
	}
	built.ParentStatusRule = parentStatusRule
	built.StagedCI = true
	recipientDeps := startup.roleHolderDeps(database)
	built.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, recipientDeps, ids)
	}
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
			return false
		}
		if err != nil {
			slog.Error("dispatch: run the parent status repair", "error", err)
			startup.exit(1)
		}
		releaseEnv.ProjectOwnerFallback = boot.ProjectOwnerFallback
		releaseEnv.Events = startup.broker
		if err := releasePasses[projectOwnersReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: give every project an owner", "error", err)
			startup.exit(1)
		}
	}
	startup.appCtx = appCtx
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = &registeredInstance{}
	startup.ciPollingAvailable = ciPollingAvailable
	startup.windowRecords = windowRecords
	startup.windowReconcileRecords = windowRecords.BoundedHeadReads()
	return true
}

// The shared NATS client already disables reconnect buffering and can replace its connection.
func dispatchMarkReader(client *bus.Client) (func(context.Context, string, string) (markstore.Reading, error), error) {
	conn := client.Connection()
	store, err := markstore.New(conn, "dispatch", nil)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	return func(ctx context.Context, owner, session string) (markstore.Reading, error) {
		mu.Lock()
		if current := client.Connection(); current != conn {
			replacement, err := markstore.New(current, "dispatch", nil)
			if err != nil {
				mu.Unlock()
				return markstore.Reading{}, err
			}
			conn, store = current, replacement
		}
		reader := store
		mu.Unlock()
		return reader.Read(ctx, owner, session)
	}, nil
}
