//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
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
	fill := specresults.NewDefaultRepositoryIDsFill(database.Pool, appCtx.GitHub(), slog.Default())
	fillDone := make(chan struct{})
	go func() { defer close(fillDone); fill.Run(ctx) }()
	reconcile := delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).RecordGitHubReads(recordGitHubRead).ServesBuild(buildCommit)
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
	go reconcile.Run(ctx, deliveryReconcileLeases)
	go delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	if natsClient != nil {
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
		takeDeadline := delivery.WithTakeDeadline(boot.IntakeTakeDeadline)
		stopIntakes, err := delivery.StartIntakes(ctx, connectIntake, database.Pool, intakeLeases, appCtx.GitHub(), broker, settingsWake, appCtx.Architecture(), attributor, boot.MergeWindowRepos, state.windowRecords, boot.MergeGroupCancels,
			takeDeadline,
			delivery.WithShortTestHolds(boot.DeliveryShortHolds),
			delivery.WithTestStandbyReports(boot.DeliveryStandbyReports),
			delivery.WithDefaultRepositoryIDsFill(fill.Schedule))
		if err != nil {
			slog.Error("dispatch delivery: connect NATS", "error", err)
			cancel()
			state.stopGitHubRate()
			state.exitBoot()
		}
		readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
		stopLegionIntake, err := legion.StartIntake(ctx, connectIntake, database.Pool, legionIntakeLeases, legionSettingsWake, readers, takeDeadline)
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
		stopCIIntake, err := delivery.StartCIIntake(ctx, connectCIIntake, database.Pool, ciIntakeLeases, state.met)
		if err != nil {
			slog.Error("dispatch: connect the CI intake to NATS", "error", err)
			cancel()
			stopIntakes()
			stopLegionIntake()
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
	waitDeliveries := waitIntakes
	waitIntakes = func() {
		waitDeliveries()
		<-fillDone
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
