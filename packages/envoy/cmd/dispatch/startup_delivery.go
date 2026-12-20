package main

import (
	"context"
	"log/slog"
	"os"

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
	// Timer that stays.
	go reconcile.Run(ctx, deliveryReconcileLeases)
	// Every process announces the recorded deploys on their open issues, in batches after each
	// deploy's own write commits; the route, the intake and the reconcile write deploys alike.
	// Woken loop with a recurring missed-notification scan; each batch claims its own work.
	go delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	// Each step of the fresh consumer names' protocol (ENVOY_CONSUMER_NAMES=fresh), by durable,
	// operation and outcome; registered in every mode, so the series' absence says no step ran.
	durableNameSteps := state.met.NewCounter(
		"envoy_dispatch_durable_names_total",
		"Steps of the fresh consumer names of Dispatch's held durables (ENVOY_CONSUMER_NAMES=fresh), by durable (delivery-events, delivery-jobs, legion-state-events), op (select, create, replace, recover, missing_current, last_floor, cleanup) and outcome (ok, adopted, retired, refused, conflict, limit, error); refused is a call stopped before anything changed: the cutover not run, a missing selection table, sentinel or row, or no safe start",
	)
	// waitIntakes waits for the three intakes to stop once ctx is cancelled: the two delivery
	// intakes and the Legion state intake. StartIntakes and legion.StartIntake each return their
	// stop as a function a second call of which returns once the first has, so a second call of
	// waitIntakes does too. The shutdown runs it before it closes the database pool: each stop
	// closes its intakes' NATS clients after their Runs return, then waits for any hand-back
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
		// client's Close and why no fixed time bounds that Close. No other client of the server
		// takes that deadline, since the publisher and the agent stream relay publish payloads a
		// slow link can take longer than that to accept.
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
		// The intake records each merge group event of a repository DISPATCH_MERGE_GROUP_CANCELS
		// lists, apart from the merge window's list, before it acknowledges the message, for the
		// merge-group cancel (mergecancel.RecordEvent). The window's journal reads a check run's
		// completed_at through the reader the window reconcile reads the CI records with. The
		// delivery intakes and the Legion state intake name their durables by the one naming: each
		// durable's take-over is guarded in the fixed mode and takes a fresh generation in the fresh
		// one (delivery.IntakeNaming).
		intakeNaming := delivery.IntakeNaming{Mode: boot.ConsumerNames, Steps: durableNameSteps, Converted: state.storeConverted}
		// Held duties with a woken settings cache.
		stopIntakes, err := delivery.StartIntakes(ctx, connectIntake, database.Pool, intakeLeases, appCtx.GitHub(), broker, settingsWake, appCtx.Architecture(), attributor, boot.MergeWindowRepos, state.windowRecords, boot.MergeGroupCancels,
			intakeNaming)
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
		readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
		// Held duty with a woken settings worker.
		stopLegionIntake, err := legion.StartIntake(ctx, connectIntake, database.Pool, legionIntakeLeases, legionSettingsWake, readers, intakeNaming)
		if err != nil {
			slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
			cancel()
			stopIntakes()
			os.Exit(1)
		}
		waitIntakes = func() {
			stopIntakes()
			stopLegionIntake()
		}
	} else {
		slog.Info("dispatch: no NATS client — the delivery intakes and the Legion state intake are idle; the delivery reconcile alone still runs")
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
