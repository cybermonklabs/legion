package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/projectowners"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

func (startup *startupState) buildAppContext() (func(), bool) {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	appCfg, natsClient, gitHubCalls := startup.appCfg, startup.natsClient, startup.gitHubCalls
	parentStatusRule, err := api.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		slog.Error("dispatch: read the projects of the parent status rule", "error", err)
		os.Exit(1)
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
	closeWatch := func() { endCIVerifyWatch(ciVerifyWatch.End, startup.exitDeadline) }
	returned := false
	defer func() {
		if !returned {
			closeWatch()
		}
	}()
	reconciler, err := ciReconciler(natsClient, database, appCfg, boot.GitHubAPIBase, boot.VerdictAppID, ciReconcileInterval, ciInstance, gitHubCalls, ciVerifyWatch)
	if err != nil {
		slog.Error("dispatch: open the CI reconcile pass", "error", err)
		os.Exit(1)
	}
	// Without NATS, the API cannot read CI verification stamps or determine the state of
	// checks that use CI jobs as evidence.
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	if natsClient != nil {
		built.CIRecords = settlerRecords
		built.CIStamps = ciRecordStamps{records: windowRecords}
		// With NATS on and no CI reconcile pass (no App private key), no pass reads a current
		// head again once its record expires, so the settler wakes itself at that expiry and
		// publishes the head's state from what the bucket then holds.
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
		os.Exit(1)
	}
	// Repair can restore asks and take the copy lock. Run it before owner grants append events
	// or ask repair changes pending rows, so neither can precede that lock at startup.
	repairErr := api.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), appCtx.APIDeps())
	if ctx.Err() != nil {
		slog.Info("dispatch: stopped during the parent status repair")
		return nil, false
	}
	if repairErr != nil {
		slog.Error("dispatch: run the parent status repair", "error", repairErr)
		os.Exit(1)
	}
	if err := projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ProjectOwnerFallback, giveOwnerlessProject); err != nil {
		slog.Error("dispatch: give every project an owner", "error", err)
		os.Exit(1)
	}
	repairIssueAsks(ctx, appCtx.APIDeps(), issueAskRepairBootTimeout)
	startup.appCtx = appCtx
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = ciInstance
	startup.reconciler = reconciler
	startup.windowRecords = windowRecords
	// Reconciliation can retry a timed-out read; intake instead needs the envelope's deadline.
	startup.windowReconcileRecords = windowRecords.BoundedHeadReads()
	returned = true
	return closeWatch, true
}
