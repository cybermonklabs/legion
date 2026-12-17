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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// buildAppContext answers closeWatch, the end of the CI verify requests watch of the CI reconcile
// pass it builds before the app context, for main to defer. ok is false for a stop during the
// parent status repair, and closeWatch is then nil: the watch is ended already.
func (startup *startupState) buildAppContext() (closeWatch func(), ok bool) {
	ctx, database := startup.ctx, startup.database
	boot, built := startup.boot, startup.built
	appCfg, natsClient, gitHubCalls := startup.appCfg, startup.natsClient, startup.gitHubCalls
	// The parent-status rule in the projects DISPATCH_PARENT_STATUS_RULE_PROJECTS lists
	// (api.NewParentStatusRule): a key that no project has refuses the boot, named. With no project
	// listed it reads nothing. The app context is built with it, so the rule reaches the server
	// (api.DepsInput through appContextOptions).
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
	// the merge window reconcile's, which startGitHubLoops gives the reconcile and which reads the
	// one key a head's identity builds, and the check states settler's, which the API's
	// dependencies carry (api.Deps.CIRecords) and which reads a head under every case spelling of
	// its repository's name. With NATS off the settler has no reader, and each check a CI job
	// proves reads unknown for read_failed.
	windowRecords, settlerRecords := ciRecordReaders(natsClient)
	if natsClient != nil {
		built.CIRecords = settlerRecords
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
	appCtx, err := routes.BuildAppContext(appContextOptions(boot, built))
	if err != nil {
		slog.Error("dispatch: build app context", "error", err)
		os.Exit(1)
	}
	// The parent-status rule's repair at each start (api.RunParentStatusRepairAtBoot): every process
	// that starts reopens each closed issue of a listed project with an open issue below it,
	// through the PATCH's write core as a reopen of a person's is, so it runs on the API's own
	// dependencies (appCtx.APIDeps), which restore the asks a reopen restores. It takes no lease:
	// two processes that start together put each reopen one after the other on the issue's owner
	// locks, and the second finds the issue open and writes nothing. A reopen's restoration takes
	// the copy lock, so the repair runs before the owner grants below, which append events, and
	// before the outbox, every loop and the listen. With no project listed it reads and writes
	// nothing. A stop during it is a clean stop. A reopen that fails is logged and skipped, and the
	// process serves; only a failure to read the issues to repair ends the boot.
	if err := api.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), appCtx.APIDeps()); err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			slog.Info("dispatch: stopped during the parent status repair")
			return nil, false
		}
		slog.Error("dispatch: run the parent status repair", "error", err)
		os.Exit(1)
	}
	// Every project has an owner: a project the access migration left with none is given to
	// DISPATCH_PROJECT_OWNER_FALLBACK's full member, recorded as an operator's grant is
	// (giveOwnerlessProject), and while one still has none the boot refuses, naming each and both
	// repairs. The grant appends events, so it runs after every step of the boot that takes the copy
	// lock (restoreDecidedWordings, which main runs before this stage, and the parent status repair
	// just above), and before the outbox, every loop and the listen, so the server serves no project
	// without an owner.
	if err := store.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ProjectOwnerFallback, giveOwnerlessProject); err != nil {
		slog.Error("dispatch: give every project an owner", "error", err)
		os.Exit(1)
	}
	// The asks a close or a reopen by a release older than the withdrawal left: at boot, then on an
	// interval (api.RunIssueAskRepair, in startStoreLoops). The pass restores an approval request as
	// a reopen does, so it runs on the API's own dependencies (appCtx.APIDeps), which the routes run
	// on, and never on a set built here beside them that could leave a field out. It appends events
	// and takes no copy lock, so it runs after restoreDecidedWordings, which takes the copy lock
	// (see above), and after the parent status repair.
	repairIssueAsks(ctx, appCtx.APIDeps(), issueAskRepairBootTimeout)
	startup.appCtx = appCtx
	startup.ciReconcileInterval = ciReconcileInterval
	startup.ciInstance = ciInstance
	startup.reconciler = reconciler
	startup.windowRecords = windowRecords
	returned = true
	return closeWatch, true
}
