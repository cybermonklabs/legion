//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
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
	deliveryReconcileLeases, intakeLeases, legionIntakeLeases, ciIntakeLeases := leases.deliveryReconcile, leases.intake, leases.legionIntake, leases.ciIntake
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
	reconcile := delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).RecordGitHubReads(recordGitHubRead).ServesBuild(buildCommit)
	reconcile.ClosePullRequests(boot.pullRequestCloser(database.Pool, appCtx.GitHub(), broker, attributor, appCtx.APIDeps().Envoy))
	reconcile.WithCIResults(delivery.NewCIResultsRepair(database.Pool, appCtx.GitHub()))
	reconcile.PassDeadline = boot.DeliveryReconcilePassDeadline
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
	repair, err := ciRepairStep(natsClient, database, state.appCfg, boot.GitHubAPIBase, state.gitHubCalls)
	if err != nil {
		slog.Error("dispatch: open the CI repair step", "error", err)
		state.exitBoot()
	}
	if repair != nil {
		reconcile.WithCIRepair(repair)
	}
	go reconcile.Run(ctx, deliveryReconcileLeases)
	go delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	// Each step of the fresh consumer names' protocol (ENVOY_CONSUMER_NAMES=fresh), by durable,
	// operation and outcome; registered in every mode, so the series' absence says no step ran.
	durableNameSteps := state.met.NewCounter(
		"envoy_dispatch_durable_names_total",
		"Steps of the fresh consumer names of Dispatch's held durables (ENVOY_CONSUMER_NAMES=fresh), by durable (delivery-events, delivery-jobs, legion-state-events), op (select, create, replace, recover, missing_current, last_floor, cleanup) and outcome (ok, adopted, retired, refused, conflict, limit, error); refused is a call stopped before anything changed: the cutover not run, a missing selection table, sentinel or row, or no safe start",
	)
	if natsClient != nil {
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
		intakeNaming := delivery.IntakeNaming{Mode: boot.ConsumerNames, Steps: durableNameSteps, Converted: state.storeConverted}
		takeDeadline := delivery.WithTakeDeadline(boot.IntakeTakeDeadline)
		stopIntakes, err := delivery.StartIntakes(ctx, connectIntake, database.Pool, intakeLeases, appCtx.GitHub(), broker, settingsWake, appCtx.Architecture(), attributor, boot.MergeWindowRepos, state.windowRecords, boot.MergeGroupCancels,
			intakeNaming,
			takeDeadline,
			delivery.WithShortTestHolds(boot.DeliveryShortHolds),
			delivery.WithTestStandbyReports(boot.DeliveryStandbyReports))
		if err != nil {
			slog.Error("dispatch delivery: connect NATS", "error", err)
			cancel()
			state.stopGitHubRate()
			state.exitBoot()
		}
		readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
		stopLegionIntake, err := legion.StartIntake(ctx, connectIntake, database.Pool, legionIntakeLeases, legionSettingsWake, readers, intakeNaming, takeDeadline)
		if err != nil {
			slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
			cancel()
			stopIntakes()
			state.stopGitHubRate()
			state.exitBoot()
		}
		connectCIIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name))...)
		}
		window := delivery.CIWindow{Repos: state.mergeWindow, ApprovalCheck: state.approvalCheck, VerdictAppID: boot.VerdictAppID}
		stopCIIntake, err := delivery.StartCIIntake(ctx, connectCIIntake, database.Pool, ciIntakeLeases, state.met, window)
		if err != nil {
			slog.Error("dispatch: connect the CI intake to NATS", "error", err)
			cancel()
			stopIntakes()
			stopLegionIntake()
			state.stopGitHubRate()
			state.exitBoot()
		}
		waitIntakes = func() {
			stopIntakes()
			stopLegionIntake()
			stopCIIntake()
		}
	} else {
		slog.Info("dispatch: no NATS client — the delivery intakes, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.waitIntakes = waitIntakes
	returned = true
	return waitIntakes
}

func (boot *bootConfig) pullRequestCloser(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *dispatchenvoy.Client) delivery.PullRequestCloses {
	if !boot.ClosePullRequests {
		return nil
	}
	return prclose.New(pool, github, broker, attributor, envoyClient)
}

func stopIntakesOnExit(cancel context.CancelFunc, waitIntakes func()) {
	cancel()
	waitIntakes()
}

const ciRepairUserAgent = "envoy-dispatch-ci-repair"

func ciRepairStep(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter) (*cievents.RepairStep, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)),
		githubapp.WithRateCounter(counted), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil || github == nil {
		return nil, err
	}
	publisher := &lanerepair.Publisher{GitHub: github, Bus: natsClient, Readers: cievents.Readers()}
	return cievents.NewRepairStep(database.Pool, publisher, slog.Default()), nil
}
