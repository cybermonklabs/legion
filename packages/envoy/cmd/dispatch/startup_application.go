package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/projectowners"
	"github.com/sjawhar/envoy/poolguard"
)

// buildAppContext answers false for a stop during the parent status fix's wait.
func (startup *startupState) buildAppContext() bool {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	broker, boot, built := startup.broker, startup.boot, startup.built
	natsClient := startup.natsClient
	parentStatusFixLeases := startup.leases.parentStatusFix
	// R25's one-time fix, with DISPATCH_PARENT_STATUS_RULE on (api.RunParentStatusFixAtBoot): one
	// process unlinks each open issue from its done parent and moves each not-started ancestor of an
	// issue in work to in_progress, under the lease parent-status-fix, and then records that it ran.
	// A process that finds the lease held waits for that record. The API's HTTP listener and
	// the background loops started after this stage, including the events outbox, wait for it.
	// With the setting off the fix reads and writes nothing. A stop during the wait is clean;
	// a failed step ends boot with no record, so the next boot plans from what stands.
	// Boot pass.
	parentStatusRule, err := api.RunParentStatusFixAtBoot(poolguard.WithTransactionTracking(ctx),
		api.Deps{Store: database, Docs: documentService, Events: broker}, parentStatusFixLeases, boot.ParentStatusRule)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			slog.Info("dispatch: stopped while waiting for the parent status fix")
			return false
		}
		slog.Error("dispatch: run the parent status fix", "error", err)
		os.Exit(1)
	}
	// Every project has an owner: a project the access migration left with none is given to
	// DISPATCH_PROJECT_OWNER_FALLBACK's full member, recorded as an operator's grant is
	// (giveOwnerlessProject), and while one still has none the boot refuses, naming each and both
	// repairs. The grant appends events, so it runs after every step of the boot that takes the copy
	// lock (restoreDecidedWordings, which main runs before this stage, and the parent status fix
	// just before it), and before the API's HTTP listener and the background loops started
	// after this stage, including the events outbox. The server serves no project without an owner.
	// Boot pass.
	if err := projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ProjectOwnerFallback, giveOwnerlessProject); err != nil {
		slog.Error("dispatch: give every project an owner", "error", err)
		os.Exit(1)
	}
	// The process's two readers of the listener's CI record bucket, one each so neither's lookup
	// reaches the other: the merge window reconcile's, which startGitHubLoops gives the reconcile
	// and which reads the one key a head's identity builds, and the check states settler's, which
	// the API's dependencies carry (api.Deps.CIRecords) and which reads a head under every case
	// spelling of its repository's name (cistore.WithSettlerLookup), since the listener keys a
	// record by the name as each webhook spells it. With NATS off the settler has no reader: each
	// check a CI job proves reads unknown for read_failed. No pass reads a current head again once
	// its record expires, so the settler wakes itself at that expiry and publishes the head's state
	// from what the bucket then holds.
	windowRecords := cistore.NewClientReader(natsClient)
	if natsClient != nil {
		built.CIRecords = cistore.NewClientReader(natsClient, cistore.WithSettlerLookup())
		built.CheckStatesCurrentHeadExpiry = true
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
		os.Exit(1)
	}
	// The asks a close or a reopen by a release older than the withdrawal left: at boot, then on an
	// interval (api.RunIssueAskRepair, in startStoreLoops). The pass restores an approval request as
	// a reopen does, so it runs on the API's own dependencies (appCtx.APIDeps), which the routes run
	// on, and never on a set built here beside them that could leave a field out. It appends events
	// and takes no copy lock, so it runs after restoreDecidedWordings, which takes the copy lock
	// (see above), and after the parent status fix.
	// Boot pass (unleased).
	repairIssueAsks(ctx, appCtx.APIDeps(), issueAskRepairBootTimeout)
	startup.appCtx = appCtx
	startup.windowRecords = windowRecords
	return true
}
