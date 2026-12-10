package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/natsgrant"
)

func (state *startupState) startDelivery() (waitIntakes func()) {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	broker, attributor, boot := state.broker, state.attributor, state.boot
	natsClient, envoyConfig, env := state.natsClient, state.envoyConfig, state.env
	recordGitHubRead := state.recordGitHubRead
	leases, wakes := state.leases, state.wakes
	deliveryReconcileLeases, intakeLeases, legionIntakeLeases := leases.deliveryReconcile, leases.intake, leases.legionIntake
	settingsWake, legionSettingsWake, deployFanOutWake := wakes.settings, wakes.legionSettings, wakes.deployFanOut
	cancel := state.cancel
	hasIntakes := natsClient != nil
	waitIntakes = func() {}
	returned := false
	defer func() {
		if !returned && hasIntakes {
			stopIntakesOnExit(cancel, waitIntakes)
		}
	}()
	// LEGION-567: the delivery timeline's 5-minute GitHub-App reconcile runs regardless of NATS
	// (it never touches it); the NATS consumer that catches events between reconcile passes needs
	// a client, exactly like the outbox (startOutbox). Both take the event broker: each writes
	// issue.deployed on a pull request's issue once its shipping run is known (LEGION-781).
	reconcile := delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).RecordGitHubReads(recordGitHubRead)
	reconcile.ClosePullRequests(boot.pullRequestCloser(database.Pool, appCtx.GitHub(), broker, attributor, appCtx.APIDeps().Envoy))
	slog.Info("dispatch: automatic pull request close", "enabled", boot.ClosePullRequests)
	if boot.ReconcileAtStart {
		reconcile.FirstPassAtStart()
	}
	if boot.DeliveryReconcileInterval > 0 {
		reconcile.TickEvery(boot.DeliveryReconcileInterval)
	}
	go reconcile.Run(ctx, deliveryReconcileLeases)
	// Every process announces the recorded deploys on their open issues, in batches after each
	// deploy's own write commits; the route, the intake and the reconcile write deploys alike.
	go delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	// waitIntakes waits for the three intakes and the CI revisions reader to stop once ctx is
	// cancelled: the two delivery intakes, the Legion state intake and the reader of intake's CI
	// evidence revisions. StartIntakes and legion.StartIntake each return their stop as a function a
	// second call of which returns once the first has, and so does the reader's stop, so a second
	// call of waitIntakes does too. The shutdown runs it before it closes the database pool: each
	// stop closes its intakes' NATS clients after their Runs return, then waits for any hand-back
	// finalizer to release its duty.Hold through that pool. A hold left in place for its TTL
	// names the stopped process's deliver subject, which a process of the build before holds,
	// binding by lookup, goes on delivering at, so the next holder would read that binding as a dead
	// holder's and take it over. Every exit after the intakes start runs it too (exitAfterIntakes,
	// stopIntakesOnExit, and the stop during the registry's admission wait), since each intake can
	// hold its durable before this process serves anything. With no NATS client there is nothing
	// to wait for.
	if natsClient != nil {
		// The intake and the job intake (LEGION-690) each bind a durable, and the Legion state
		// intake a third, so each takes a client of its own (delivery.StartIntakes,
		// legion.StartIntake). Their Runs begin stopping at the signal beside the HTTP drain and
		// document shutdown, and return once a message in a handler has been acknowledged or given
		// up at its stop budget and handed back. StartIntakes and legion.StartIntake then close
		// their clients, wait for each pending hand-back's finalizer to release the hold through
		// the pool, and return. Each connects in the background as the publisher does, and its poll
		// takes the durable's hold once it has, whether or not delivery settings are saved. The
		// intake hands each push of a branch to the architecture importer the ticker and the routes
		// share, which imports the enabled sources on that repository and branch at once; a push it
		// hands over once the importer's Close has begun starts nothing
		// (architecture.Importer.Pushed). Each intake's client writes with the deadline
		// delivery.IntakeWriteDeadline, which says how long a write to a frozen link holds the
		// client's Close and why no fixed time bounds that Close. The CI revisions reader's
		// connection takes that deadline too: it publishes only small answers, acknowledgements
		// among them, and the CI head backfill's read requests, a few hundred bytes each. No other
		// client of the server takes it, since the publisher and the agent stream relay publish
		// payloads a slow link can take longer than that to accept.
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
		// The intake records each merge group event of a repository DISPATCH_MERGE_GROUP_CANCELS
		// lists, apart from the merge window's list, before it acknowledges the message, for the
		// merge-group cancel (mergecancel.RecordEvent).
		stopIntakes, err := delivery.StartIntakes(ctx, connectIntake, database.Pool, intakeLeases, appCtx.GitHub(), broker, settingsWake, appCtx.Architecture(), attributor, boot.MergeWindowRepos, boot.MergeGroupCancels)
		if err != nil {
			slog.Error("dispatch delivery: connect NATS", "error", err)
			os.Exit(1)
		}
		// dispatch://INFRA-3931: each project whose legion_settings row names a Legion daemon has
		// its observations written from the state events that daemon publishes, which the Legion
		// state intake takes from its held durable, with or without the GitHub App; it reads a
		// daemon's `GET /legion/v1/state` whole only for the reasons legion's ReadReason constants
		// name, a project's reads at least legion.ReadRetryAfter apart, and no recurring timer
		// reads one. A connect that fails stops the delivery intakes before the exit, since they
		// may hold their durables already.
		stopLegionIntake, err := legion.StartIntake(ctx, connectIntake, database.Pool, legionIntakeLeases, legionSettingsWake)
		if err != nil {
			slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
			cancel()
			stopIntakes()
			os.Exit(1)
		}
		// The reader of intake's CI evidence revisions writes Dispatch's copy of them in every
		// process, with no lease: two revisions of one head apply one after the other under the
		// lock of the head's row (delivery.CIRevisions). It pulls on a connection of its own, of
		// Dispatch's NATS user, whose inbox prefix is under the reply root
		// (natsgrant.DispatchCIRevisionsInbox), where the publisher's and the intakes' are
		// nats.go's _INBOX., so no pull's answer reaches a session on a shared host user. It binds
		// the durable provisioning made and makes none: a durable it cannot bind, absent or refused
		// by the grant, is logged and bound again a minute later while the server serves on. A
		// test process binds the name its own file gives and waits its own wait
		// (boot.ciRevisionsDurable, DISPATCH_TEST_CI_REVISIONS_REBIND_AFTER). Its stop waits for its
		// Run, which returns once ctx ends, and then closes its connection.
		revisionsConn, err := bus.Dial("dispatch-ci-revisions", envoyConfig.Envoy.NatsURLs, env.lookup,
			append(serverBus(), bus.WithWriteDeadline(delivery.IntakeWriteDeadline), bus.WithInboxPrefix(natsgrant.DispatchCIRevisionsInbox))...)
		if err != nil {
			slog.Error("dispatch: connect the CI revisions reader to NATS", "error", err)
			cancel()
			stopIntakes()
			stopLegionIntake()
			os.Exit(1)
		}
		revisions := delivery.NewCIRevisions(revisionsConn, database.Pool, state.renames, state.met, nil, nil).
			BindNamesFrom(boot.ciRevisionsDurable()).RebindAfter(boot.CIRevisionsRebindAfter)
		revisionsDone := make(chan struct{})
		go func() {
			defer close(revisionsDone)
			revisions.Run(ctx)
		}()
		// The CI head backfill asks intake's read for each head a results read enrolled and the
		// copy holds no revision of, through Dispatch's one sender of the read request
		// (delivery.CIHeadReads), on the reader's connection, so the answer to each put comes
		// under the reader's inbox prefix too. The sender opens the CI store's handle at its first
		// ask and never makes the store, so a store that is absent or that the grant does not let
		// Dispatch open fails that ask, which the backfill logs and asks again at its next pass,
		// while the server serves on. joinRegistry runs it once this process is registered, on the
		// registry prune's goroutine and lease connection; once ctx ends it asks no more, so the
		// reader's stop may close the connection. A test process sets its own period
		// (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL). Where the process has the GitHub App, each pass
		// holds back the heads of an installation low on budget: it looks up a head's installation
		// through the API's client, which caches it, and reads that installation's newest core
		// counter from the rate reading startGitHubLoops started (state.rateReading), behind the
		// reading's own lock, as the reading runs on a goroutine of its own. Without the App the
		// backfill holds nothing back.
		backfill := delivery.NewCIHeadBackfill(database.Pool, attributor, delivery.NewCIHeadReads(revisionsConn).AskForBackfill, nil, nil).
			Every(boot.CIHeadBackfillInterval)
		if gitHub, reading := appCtx.GitHub(), state.rateReading; gitHub != nil && reading != nil {
			backfill.HoldBackBy(delivery.CIHeadBudget{InstallationOf: gitHub.RepositoryInstallation, NewestCore: reading.newestCore})
		}
		state.ciHeadBackfill = backfill
		stopRevisions := sync.OnceFunc(func() {
			<-revisionsDone
			closeNATSOnExit("ci-revisions", revisionsConn.Close)
		})
		waitIntakes = func() {
			stopIntakes()
			stopLegionIntake()
			stopRevisions()
		}
	} else {
		slog.Info("dispatch: no NATS client — the delivery intakes, the Legion state intake, the CI revisions reader and the CI head backfill are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.waitIntakes = waitIntakes
	returned = true
	return waitIntakes
}

// pullRequestCloser uses the same GitHub and Envoy clients as the API.
func (boot *bootConfig) pullRequestCloser(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *dispatchenvoy.Client) delivery.PullRequestCloses {
	if !boot.ClosePullRequests {
		return nil
	}
	return prclose.New(pool, github, broker, attributor, envoyClient)
}

// ciRevisionsDurable is the CI revisions reader's lookup of the durable it binds
// (delivery.CIRevisions.BindNamesFrom): nil where DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE names no
// file, which leaves the reader's own, the contract's fixed name; else one called at each bind that
// answers that file's trimmed content, read anew at each call, so a test moves the selection by
// writing the file, with no restart. A read that fails is logged at ERROR and answers no name,
// whose bind the reader fails, logs and makes again after its rebind wait.
func (boot *bootConfig) ciRevisionsDurable() func() string {
	path := boot.CIRevisionsDurableFile
	if path == "" {
		return nil
	}
	return func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Error("dispatch: CI revisions: read the name of the durable to bind", "setting", "DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE", "path", path, "error", err)
			return ""
		}
		return strings.TrimSpace(string(data))
	}
}

// stopIntakesOnExit is main's deferred stop of the intakes: it cancels the process context, then
// waits for them (waitIntakes). The intakes' Runs return only once that context ends, and main's own
// deferred cancel, made before the intakes start, runs after this one; so a panic between the
// intakes' start and serveUntilStopped -- in routes.New, newHTTPServer or joinRegistry -- would
// otherwise wait here forever, with the panic unprinted and the intake still consuming. On every
// other way out the context has already ended, and the cancel does nothing.
func stopIntakesOnExit(cancel context.CancelFunc, waitIntakes func()) {
	cancel()
	waitIntakes()
}
