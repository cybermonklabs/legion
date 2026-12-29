//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/cievidence"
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
	"github.com/sjawhar/envoy/internal/metrics"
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
	intakeGitHub := state.deliveryGitHubReader()
	waitIntakes = func() {}
	returned := false
	defer func() {
		if !returned && hasIntakes {
			stopIntakesOnExit(cancel, waitIntakes)
		}
	}()
	var reconcile *delivery.Reconcile
	if runner.allows(jobDeliveryReconcile) {
		reconcile = delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).
			RecordGitHubReads(recordGitHubRead).ReadMergedHeadCI(appCtx.APIDeps().CIRecords).ServesBuild(buildCommit)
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
		repair, err := ciRepairStep(ctx, state.natsClient, database, state.appCfg, boot.GitHubAPIBase, state.gitHubCalls,
			state.gitHubConditional, cievidence.CopiesStream, state.repairRegistration, state.met)
		if err != nil {
			slog.Error("dispatch: open the CI repair step", "error", err)
			state.exitBoot()
		}
		if repair != nil {
			repair.Rereads = cievents.RepairRereads(state.met)
			reconcile.WithCIRepair(repair)
		}
		runner.startJob(jobDeliveryReconcile, func() { reconcile.Run(ctx, leases.jobs[jobDeliveryReconcile]) })
	}
	runner.startJob(jobDeployFanOut, func() {
		delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	})
	if hasIntakes {
		projections := delivery.NewProjectionTimer(state.met)
		connectIntake := func(name string) (*bus.Client, error) {
			return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name),
				bus.WithWriteDeadline(delivery.IntakeWriteDeadline))...)
		}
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
			},
				takeDeadline,
				delivery.WithIntakeRepository(boot.ResultsGitHubRepository),
				delivery.WithShortTestHolds(boot.DeliveryShortHolds),
				delivery.WithTestStandbyReports(boot.DeliveryStandbyReports),
			)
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
			connectCIIntake := func(name string) (*bus.Client, error) {
				return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), bus.WithName(name))...)
			}
			window := delivery.CIWindow{Repos: state.mergeWindow, ApprovalCheck: state.approvalCheck, VerdictAppID: boot.VerdictAppID, Projections: projections}
			stop, err := delivery.StartDedicatedCIIntake(ctx, connectCIIntake, database.Pool, leases.ciIntake, state.met, window)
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
		slog.Info("dispatch: no NATS client — the delivery intakes, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.waitIntakes = waitIntakes
	returned = true
	return waitIntakes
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

// ciRepairStep builds the CI repair step, whose GitHub client counts every request on a meter of
// this process (githubapp.WithRepairMeter): registration answers this process's row in the
// registry of server processes, "" until it has one, and its last heartbeat's error. The meter
// adds this build to the builds the fence counts as metered.
func ciRepairStep(ctx context.Context, natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter, conditional *githubapp.ConditionalReads, rawStream string,
	registration func() (string, error), met *metrics.Registry) (*cievents.RepairStep, error) {
	if natsClient == nil {
		return nil, nil
	}
	host, _ := os.Hostname()
	meter := githubapp.NewRepairMeter(database.Pool, host, buildCommit, githubapp.WithRegistrationOf(registration))
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)),
		githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional), githubapp.WithUserAgent(ciRepairUserAgent),
		githubapp.WithRepairMeter(meter))
	if err != nil || github == nil {
		return nil, err
	}
	if err := meter.RegisterBuild(ctx); err != nil {
		return nil, fmt.Errorf("add this build to the CI repair fence's metered builds: %w", err)
	}
	publisher := &lanerepair.Publisher{GitHub: github, Bus: natsClient, Readers: cievents.Readers(), RawStream: rawStream}
	step := cievents.NewRepairStep(database.Pool, publisher, slog.Default())
	step.Meter, step.Metrics = meter, met
	return step, nil
}

// repairRegistration is this process's row in the registry of server processes for the CI repair
// meter: its instance id, "" before it registers, and its last heartbeat's error.
func (state *startupState) repairRegistration() (string, error) {
	r := state.registered.Load()
	if r == nil {
		return "", nil
	}
	return r.ID, r.HeartbeatErr()
}
