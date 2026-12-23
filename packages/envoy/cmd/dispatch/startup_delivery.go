package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (state *startupState) startDelivery() (waitIntakes func()) {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	broker, attributor, boot := state.broker, state.attributor, state.boot
	envoyConfig, env := state.envoyConfig, state.env
	recordGitHubRead := state.recordGitHubRead
	leases, wakes, runner := state.leases, state.wakes, &state.runner
	settingsWake, legionSettingsWake, deployFanOutWake := wakes.settings, wakes.legionSettings, wakes.deployFanOut
	cancel := state.cancel
	hasIntakes := state.startsIntakes()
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
	var reconcile *delivery.Reconcile
	if runner.allows(jobDeliveryReconcile) {
		reconcile = delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).RecordGitHubReads(recordGitHubRead).ServesBuild(buildCommit)
		reconcile.ClosePullRequests(boot.pullRequestCloser(database.Pool, appCtx.GitHub(), broker, attributor, appCtx.APIDeps().Envoy))
		slog.Info("dispatch: automatic pull request close", "enabled", boot.ClosePullRequests)
		if boot.ReconcileAtStart {
			reconcile.FirstPassAtStart()
		}
		if boot.DeliveryReconcileInterval > 0 {
			reconcile.TickEvery(boot.DeliveryReconcileInterval)
		}
		if boot.ParentPullRequestReadEvery > 0 {
			reconcile.ReadParentPullRequestsEvery(boot.ParentPullRequestReadEvery)
		}
		// Timer that stays.
		runner.startJob(jobDeliveryReconcile, func() { reconcile.Run(ctx, leases.jobs[jobDeliveryReconcile]) })
	}
	// Woken loop with a recurring missed-notification scan; each batch claims its own work.
	runner.startJob(jobDeployFanOut, func() {
		delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	})
	// waitIntakes waits for the four intakes to stop once ctx is cancelled: the two delivery
	// intakes, the Legion state intake and the CI intake. StartIntakes, legion.StartIntake and
	// delivery.StartCIIntake each return their stop as a function a second call of which returns once the first has, so a second call of
	// waitIntakes does too. The shutdown runs it before it closes the database pool: each stop
	// closes its intakes' NATS clients after their Runs return, then waits for any hand-back
	// finalizer to release its duty.Hold through that pool. A hold left in place for its TTL
	// names the stopped process's deliver subject, which a process of the build before holds,
	// binding by lookup, goes on delivering at, so the next holder would read that binding as a dead
	// holder's and take it over. Every exit after the intakes start runs it too (exitAfterIntakes,
	// stopIntakesOnExit, and a step-off stop during admission), since an intake can hold its
	// durable before this process serves requests. With no NATS client there is nothing to wait for.
	if hasIntakes {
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
		// client's Close and why no fixed time bounds that Close. No other client of the server
		// takes that deadline, since the publisher and the agent stream relay publish payloads a
		// slow link can take longer than that to accept.
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
		stopIntakes := func() {}
		// A test process ends each intake's try to take its durable at its own give-up
		// (DISPATCH_TEST_INTAKE_TAKE_DEADLINE).
		takeDeadline := delivery.WithTakeDeadline(boot.IntakeTakeDeadline)
		if runner.allows(jobDeliveryIntakes) {
			// The intake records each merge group event of a repository DISPATCH_MERGE_GROUP_CANCELS
			// lists, apart from the merge window's list, before it acknowledges the message, for the
			// merge-group cancel (mergecancel.RecordEvent). The window's journal needs the plain
			// CI reader because it does not retry and uses the incoming message's deadline.
			// Held duties with a woken settings cache.
			stop, err := delivery.StartIntakes(ctx, connectIntake, database.Pool, leases.deliveryIntakes, appCtx.GitHub(), broker, settingsWake, appCtx.Architecture(), attributor, boot.MergeWindowRepos, state.windowRecords, boot.MergeGroupCancels, takeDeadline)
			if err != nil {
				slog.Error("dispatch delivery: connect NATS", "error", err)
				// exitBoot's os.Exit skips main's deferred stop of the rate publisher, which runs by
				// now: end the process's loops first, as the other exits do, then stop it.
				cancel()
				state.stopGitHubRate()
				state.exitBoot()
			}
			stopIntakes = stop
			if appCtx.GitHub() != nil {
				runner.recordJob(jobDeliveryIntakes)
			}
		}
		// dispatch://INFRA-3931: each project whose legion_settings row names a Legion daemon has
		// its observations written from the state events that daemon publishes, which the Legion
		// state intake takes from its held durable, with or without the GitHub App; it reads a
		// daemon's `GET /legion/v1/state` whole only for the reasons legion's ReadReason constants
		// name, a project's reads at least legion.ReadRetryAfter apart, and no recurring timer
		// reads one. A connect that fails stops the delivery intakes before the exit, since they
		// may hold their durables already.
		stopLegionIntake := func() {}
		if runner.allows(jobLegionIntake) {
			readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
			// Held duty with a woken settings worker.
			stop, err := legion.StartIntake(ctx, connectIntake, database.Pool, leases.legionIntake, legionSettingsWake, readers, takeDeadline)
			if err != nil {
				slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
				cancel()
				stopIntakes()
				state.stopGitHubRate()
				state.exitBoot()
			}
			stopLegionIntake = stop
			runner.recordJob(jobLegionIntake)
		}
		// The CI intake, the one writer of Dispatch's CI record, reads the GitHub lane's CI copies
		// on the notification stream through its durable dispatch-ci, which it creates itself and
		// never deletes. It needs no GitHub App. It takes a client of its own without the intakes'
		// write deadline, since it publishes replay messages, payloads of up to the hub's 1 MiB. A
		// connect that fails stops the other intakes before the exit, since they may hold their
		// durables already.
		stopCIIntake := func() {}
		if runner.allows(jobCIIntake) {
			connectCIIntake := func(name string) (*bus.Client, error) {
				return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name))...)
			}
			stop, err := delivery.StartCIIntake(ctx, connectCIIntake, database.Pool, leases.ciIntake, state.met)
			if err != nil {
				slog.Error("dispatch: connect the CI intake to NATS", "error", err)
				cancel()
				stopIntakes()
				stopLegionIntake()
				state.exitBoot()
			}
			stopCIIntake = stop
			runner.recordJob(jobCIIntake)
		}
		waitIntakes = func() {
			stopIntakes()
			stopLegionIntake()
			stopCIIntake()
		}
	} else if runner.allows(jobDeliveryIntakes) || runner.allows(jobLegionIntake) || runner.allows(jobCIIntake) {
		slog.Info("dispatch: no NATS client — the delivery intakes, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.waitIntakes = waitIntakes
	returned = true
	return waitIntakes
}

// startsIntakes reports whether startDelivery starts an intake: with NATS, in a process whose
// roles run the delivery intakes, the Legion state intake or the CI intake.
func (state *startupState) startsIntakes() bool {
	runner := &state.runner
	return state.natsClient != nil && (runner.allows(jobDeliveryIntakes) || runner.allows(jobLegionIntake) || runner.allows(jobCIIntake))
}

// pullRequestCloser uses the same GitHub and Envoy clients as the API.
func (boot *bootConfig) pullRequestCloser(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *dispatchenvoy.Client) delivery.PullRequestCloses {
	if !boot.ClosePullRequests {
		return nil
	}
	return prclose.New(pool, github, broker, attributor, envoyClient)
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
