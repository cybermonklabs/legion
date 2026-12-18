package main

import (
	"context"
	"errors"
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

// buildAppContext answers closeWatch, the end of the CI verify requests watch of the CI reconcile
// pass it builds before the app context, for main to defer. ok is false for a stop during the
// parent status fix's wait, which comes before the watch is made, and closeWatch is then nil.
func (startup *startupState) buildAppContext() (closeWatch func(), ok bool) {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	broker, boot, built := startup.broker, startup.boot, startup.built
	appCfg, natsClient, gitHubCalls := startup.appCfg, startup.natsClient, startup.gitHubCalls
	parentStatusFixLeases := startup.leases.parentStatusFix
	// R25's one-time fix, with DISPATCH_PARENT_STATUS_RULE on (api.RunParentStatusFixAtBoot): one
	// process unlinks each open issue from its done parent and moves each not-started ancestor of an
	// issue in work to in_progress, under the lease parent-status-fix, and then records that it ran.
	// A process that finds the lease held waits for that record. The fix runs here, before the
	// outbox, every loop and the listen, so the server takes no write and no loop writes until it is
	// over. With the setting off it reads and writes nothing. A stop during the wait is a clean stop,
	// as one during the registry's admission wait in serve is; a step that fails ends the boot with
	// no record, and the next boot plans again from what stands.
	parentStatusRule, err := api.RunParentStatusFixAtBoot(poolguard.WithTransactionTracking(ctx),
		api.Deps{Store: database, Docs: documentService, Events: broker}, parentStatusFixLeases, boot.ParentStatusRule)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			slog.Info("dispatch: stopped while waiting for the parent status fix")
			return nil, false
		}
		slog.Error("dispatch: run the parent status fix", "error", err)
		os.Exit(1)
	}
	// Every project has an owner: a project the access migration left with none is given to
	// DISPATCH_PROJECT_OWNER_FALLBACK's full member, recorded as an operator's grant is
	// (giveOwnerlessProject), and while one still has none the boot refuses, naming each and both
	// repairs. The grant appends events, so it runs after every step of the boot that takes the copy
	// lock (restoreDecidedWordings, which main runs before this stage, and the parent status fix
	// just before it), and before the outbox, every loop and the listen, so the server serves no
	// project without an owner.
	if err := projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ProjectOwnerFallback, giveOwnerlessProject); err != nil {
		slog.Error("dispatch: give every project an owner", "error", err)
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
		os.Exit(1)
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
			return database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+documentService.ProcessID())
		},
	}
	built.Notices = listenerHub
	startup.listenerHub = listenerHub
	appCtx, err := routes.BuildAppContext(appContextOptions(boot, built))
	if err != nil {
		slog.Error("dispatch: build app context", "error", err)
		os.Exit(1)
	}
	// The asks a close or a reopen by a release older than the withdrawal left: at boot, then on an
	// interval (api.RunIssueAskRepair, in startStoreLoops). The pass restores an approval request as
	// a reopen does, so it runs on the API's own dependencies (appCtx.APIDeps), which the routes run
	// on, and never on a set built here beside them that could leave a field out. It appends events
	// and takes no copy lock, so it runs after restoreDecidedWordings, which takes the copy lock
	// (see above), and after the parent status fix, before which nothing writes.
	repairIssueAsks(ctx, appCtx.APIDeps(), issueAskRepairBootTimeout)
	startup.appCtx = appCtx
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = ciInstance
	startup.reconciler = reconciler
	startup.windowRecords = windowRecords
	returned = true
	return closeWatch, true
}
