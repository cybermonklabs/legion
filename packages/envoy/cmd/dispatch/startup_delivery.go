package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

func (state *startupState) startDelivery() (waitIntakes func()) {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	broker, attributor, boot := state.broker, state.attributor, state.boot
	recordGitHubRead := state.recordGitHubRead
	leases, wakes, runner := state.leases, state.wakes, &state.runner
	settingsWake, legionSettingsWake, deployFanOutWake := wakes.settings, wakes.legionSettings, wakes.deployFanOut
	cancel := state.cancel
	hasIntakes := state.startsIntakes()
	intakeGitHub := state.deliveryGitHubReader()
	waitIntakes = func() {}
	returned := false
	defer func() {
		if !returned && hasIntakes {
			stopIntakesOnExit(cancel, waitIntakes)
		}
	}()
	outcomes := delivery.NewEventOutcomes(state.met)
	var reconcile *delivery.Reconcile
	if runner.allows(jobDeliveryReconcile) {
		reconcile = delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).
			RecordGitHubReads(recordGitHubRead).ReadMergedHeadCI(appCtx.APIDeps().CIRecords).ServesBuild(buildCommit).
			ImportPushes(appCtx.Architecture()).CountOutcomes(outcomes).ReadWithoutApp(intakeGitHub)
		reconcile.ClosePullRequests(boot.pullRequestCloser(database.Pool, appCtx.GitHub(), broker, attributor, appCtx.APIDeps().Envoy))
		reconcile.WithAppCoverage(delivery.NewAppCoverage(database.Pool, appCtx.GitHub(), slog.Default()))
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
		repair, err := ciRepairStep(state.natsClient, database, state.appCfg, boot.GitHubAPIBase, state.gitHubCalls, state.gitHubConditional, cievidence.CopiesStream,
			ciRepairWaits(boot), state.met)
		if err != nil {
			slog.Error("dispatch: open the CI repair step", "error", err)
			state.exitBoot()
		}
		endRequests, runHeld := func() {}, func() {}
		if repair != nil {
			requests := cistore.NewRequestReader(state.natsClient, logging.NewWithWriter("ci-repair", state.log))
			repair.ListenerRequests = requests.Requests
			endRequests = func() {
				end, cancel := context.WithTimeout(context.WithoutCancel(ctx), ciVerifyWatchEnd)
				defer cancel()
				requests.End(end)
			}
			reconcile.WithCIRepair(repair)
			runHeld = func() {
				repair.RunHeld(ctx, leases.jobs[jobDeliveryReconcile], duty.MergeWakes(ctx, requests.Wake(), wakes.heldReadsServing))
			}
		}
		reconcile.RetireJobConsumer(state.natsClient)
		runner.startJob(jobDeliveryReconcile, func() {
			defer endRequests()
			var held sync.WaitGroup
			defer held.Wait()
			held.Go(runHeld)
			reconcile.Run(ctx, leases.jobs[jobDeliveryReconcile])
		})
	}
	runner.startJob(jobDeployFanOut, func() {
		delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	})
	if hasIntakes {
		projections := delivery.NewProjectionTimer(state.met)
		connectIntake := state.connectIntake(bus.WithWriteDeadline(delivery.IntakeWriteDeadline))
		stopIntakes := func() {}
		takeDeadline := delivery.WithTakeDeadline(boot.IntakeTakeDeadline)
		if runner.allows(jobDeliveryIntakes) {
			stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
				Connect:      connectIntake,
				Pool:         database.Pool,
				Leases:       leases.deliveryIntakes,
				GitHub:       intakeGitHub,
				Broker:       broker,
				SettingsWake: settingsWake,
				Pushes:       appCtx.Architecture(),
				Attributor:   attributor,
				WindowRepos:  state.mergeWindow,
				WindowCI:     state.windowRecords,
				Cancels:      boot.MergeGroupCancels,
				Projections:  projections,
				Outcomes:     outcomes,
			}, append(testHookIntakeOptions(boot),
				takeDeadline,
				delivery.WithIntakeRepository(boot.ResultsGitHubRepository),
				delivery.WithIntakeLimits(state.intakeLimits),
			)...)
			if err != nil {
				slog.Error("dispatch delivery: connect NATS", "error", err)
				cancel()
				state.stopGitHubRate()
				state.exitBoot()
			}
			stopIntakes = stop
			if intakeGitHub != nil {
				runner.recordJob(jobDeliveryIntakes)
			}
		}
		stopLegionIntake := func() {}
		if runner.allows(jobLegionIntake) {
			readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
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
		stopCIIntake := func() {}
		if runner.allows(jobCIIntake) {
			window := delivery.CIWindow{Repos: state.mergeWindow, ApprovalCheck: state.approvalCheck, VerdictAppID: boot.VerdictAppID, Projections: projections}
			stop, err := delivery.StartDedicatedCIIntake(ctx, state.connectIntake(), database.Pool, leases.ciIntake, state.met, window)
			if err != nil {
				slog.Error("dispatch: connect the CI intake to NATS", "error", err)
				cancel()
				stopIntakes()
				stopLegionIntake()
				state.stopGitHubRate()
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
		slog.Info("dispatch: no NATS client — the delivery intake, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.waitIntakes = waitIntakes
	returned = true
	return waitIntakes
}

func (state *startupState) connectIntake(extra ...bus.ConnectOption) func(name string) (*bus.Client, error) {
	return func(name string) (*bus.Client, error) {
		return state.connectNATS(name, append(extra, state.natsTries.After(state.natsClient))...)
	}
}

func (state *startupState) startsIntakes() bool {
	runner := &state.runner
	return state.natsClient != nil && (runner.allows(jobDeliveryIntakes) || runner.allows(jobLegionIntake) || runner.allows(jobCIIntake))
}

func (state *startupState) deliveryGitHubReader() *githubapp.Client {
	if app := state.appCtx.GitHub(); app != nil {
		return app
	}
	if len(state.mergeWindow) != 0 {
		return state.appCtx.APIDeps().ResultsGitHub
	}
	return nil
}

func (boot *bootConfig) pullRequestCloser(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, directory dispatchenvoy.Directory) delivery.PullRequestCloses {
	if !boot.ClosePullRequests {
		return nil
	}
	return prclose.New(pool, github, broker, attributor, directory)
}

func stopIntakesOnExit(cancel context.CancelFunc, waitIntakes func()) {
	cancel()
	waitIntakes()
}

const ciRepairUserAgent = "envoy-dispatch-ci-repair"

func ciRepairStep(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter, conditional *githubapp.ConditionalReads, rawStream string, waits cievents.Waits,
	registry *metrics.Registry) (*cievents.RepairStep, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)),
		githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil || github == nil {
		return nil, err
	}
	publisher := &lanerepair.Publisher{GitHub: github, Bus: natsClient, Readers: cievents.Readers(), RawStream: rawStream}
	return cievents.NewRepairStep(database.Pool, publisher, waits, slog.Default(), registry), nil
}
