package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// buildAppContext answers closeWatch, the end of the CI verify requests watch of the CI reconcile
// pass it builds before the app context, for main to defer. ok is false for a stop during the
// parent status fix's wait, which comes before the watch is made, and closeWatch is then nil.
func (startup *startupState) buildAppContext() (closeWatch func(), ok bool) {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	broker, boot, built := startup.broker, startup.boot, startup.built
	appCfg, natsClient, gitHubCalls := startup.appCfg, startup.natsClient, startup.gitHubCalls
	releaseEnv := startup.releaseEnv
	if !boot.MigrateStep {
		// Finish the status fix before assigning owners and before the server can write.
		releaseEnv.ParentStatusRule = boot.ParentStatusRule
		releaseEnv.ParentStatusDeps = api.Deps{Store: database, Docs: documentService, Events: broker}
		releaseEnv.ParentStatusLeases = startup.leases.parentStatusFix
		// Boot pass.
		if err := releasePasses[parentStatusReleasePass].run(ctx, releaseEnv); err != nil {
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				slog.Info("dispatch: stopped while waiting for the parent status fix")
				return nil, false
			}
			slog.Error("dispatch: run the parent status fix", "error", err)
			os.Exit(1)
		}
	}
	parentStatusRule, err := api.ReadParentStatusFix(ctx, database.Pool, boot.ParentStatusRule)
	if err != nil {
		if !boot.MigrateStep && ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return nil, false
		}
		slog.Error("dispatch: read the parent status fix", "error", err)
		startup.exitBoot()
	}
	if !boot.MigrateStep {
		releaseEnv.ProjectOwnerFallback = boot.ProjectOwnerFallback
		// Boot pass.
		if err := releasePasses[projectOwnersReleasePass].run(ctx, releaseEnv); err != nil {
			slog.Error("dispatch: give every project an owner", "error", err)
			os.Exit(1)
		}
	}
	// The CI reconcile pass is built here, before the app context, and startGitHubLoops starts it
	// with the loops that read GitHub: whether it runs decides how the check states settler treats
	// the record of a current head (api.Deps.CheckStatesCurrentHeadExpiry).
	ciReconcileInterval := cireconcile.Interval
	if boot.CIReconcileInterval > 0 {
		ciReconcileInterval = boot.CIReconcileInterval
	}
	// The interval is the pass's own bound as well as the loop's period: a pass ends on that
	// bound with the heads it did not reach still unread for the next, so the loop's lease is
	// free when the next pass is due. A test process can end its passes at its own give-up instead
	// (DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE, which startGitHubLoops sets on the pass).
	// ciInstance is filled in once serve registers this process, and each pass records its counts
	// in ci_reconcile_passes under the id it then holds.
	ciInstance := &registeredInstance{}
	// The CI reconciler's writers share one verify requests watch for the process's life.
	ciVerifyWatch := newCIVerifyWatch()
	// The closure reads startup.exitDeadline when main's deferred call runs it, after serve sets it
	// on the serving path; a boot return reads zero and keeps endCIVerifyWatch's 5 s cap.
	closeWatch = func() { endCIVerifyWatch(ciVerifyWatch.End, startup.exitDeadline) }
	returned := false
	defer func() {
		if !returned {
			closeWatch()
		}
	}()
	reconciler, err := ciReconciler(natsClient, database, appCfg, boot.GitHubAPIBase, boot.VerdictAppID, ciReconcileInterval, ciInstance, gitHubCalls, ciVerifyWatch)
	if err != nil {
		slog.Error("dispatch: open the CI reconcile pass", "error", err)
		startup.exitBoot()
	}
	// The process's two readers of the listener's CI record bucket (ciRecordReaders), one each:
	// the merge window reconcile's, which startGitHubLoops gives the reconcile, and which the API's
	// CI verification read shares (api.Deps.CIStamps, through ciRecordStamps), reads the one key a
	// head's identity builds, and the check states settler's, which the API's dependencies carry
	// (api.Deps.CIRecords) and which reads a head under every case spelling of its repository's
	// name. With NATS off neither route has a reader: each check a CI job proves reads unknown for
	// read_failed, and the CI verification read fails.
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	if natsClient != nil {
		built.CIRecords = settlerRecords
		built.CIStamps = ciRecordStamps{records: windowRecords}
		// With NATS on and no CI reconcile pass (no App private key), no pass reads a current
		// head again once its record expires, so the settler wakes itself at that expiry and
		// publishes the head's state from what the bucket then holds.
		built.CheckStatesCurrentHeadExpiry = reconciler == nil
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
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = ciInstance
	startup.reconciler = reconciler
	startup.windowRecords = windowRecords
	returned = true
	return closeWatch, true
}
