package main

import (
	"cmp"
	"context"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/poolguard"
)

func (startup *startupState) buildAppContext() bool {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	appCfg, natsClient := startup.appCfg, startup.natsClient
	parentStatusRule, err := issues.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		slog.Error("dispatch: read the projects of the parent status rule", "error", err)
		startup.exitBoot()
	}
	ciReconcileInterval := cmp.Or(boot.CIReconcileInterval, cireconcile.Interval)
	ciPollingAvailable := natsClient != nil && appCfg != nil && appCfg.PEM != ""
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	if natsClient != nil {
		built.CIRecords = settlerRecords
		built.CIStamps = ciRecordStamps{records: windowRecords}
		built.CheckStatesCurrentHeadExpiry = !ciPollingAvailable
	}
	built.ParentStatusRule = parentStatusRule
	built.ControllerFeedWrites = boot.ControllerFeedWrites
	built.ControllerDeliveryGate = boot.ControllerDeliveryGate
	built.StagedCI = true
	processIDTestHook(func() string {
		if registration := startup.registered.Load(); registration != nil {
			return registration.ID
		}
		return ""
	}, &built)
	recipientDeps := startup.roleHolderDeps(database)
	if reader, ok := recipientDeps.RoleClaims.(*roles.Buckets); ok {
		built.ControllerHolders = reader.ReadControllerHolders
		built.ControllerFeedHolder = func(ctx context.Context, project string) (string, error) {
			role := contracts.ControllerRoleToken(strings.ToLower(project))
			resolution, err := reader.ResolveHolderFromLeader(ctx, role)
			if err != nil || resolution.State != roles.Live {
				return "", err
			}
			return resolution.Holder, nil
		}
	}
	built.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, recipientDeps, ids)
	}
	listenerHub := &pglisten.Hub{
		Owner: "dispatch",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return database.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+startup.documentService.ProcessID())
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
