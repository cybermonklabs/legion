//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"log/slog"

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
)

func (state *startupState) startDelivery() {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	broker, attributor, boot := state.broker, state.attributor, state.boot
	envoyConfig, env := state.envoyConfig, state.env
	recordGitHubRead := state.recordGitHubRead
	leases, wakes, runner := state.leases, state.wakes, &state.runner
	settingsWake, legionSettingsWake, deployFanOutWake := wakes.settings, wakes.legionSettings, wakes.deployFanOut
	cancel := state.cancel
	hasIntakes := state.startsIntakes()
	intakeGitHub := state.deliveryGitHubReader()
	intakes := &intakeJoin{}
	returned := false
	defer func() {
		if !returned && hasIntakes {
			stopIntakesOnExit(cancel, intakes)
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
		repair, err := ciRepairStep(state.natsClient, database, state.appCfg, boot.GitHubAPIBase, state.gitHubCalls, state.gitHubConditional, cievidence.CopiesStream)
		if err != nil {
			slog.Error("dispatch: open the CI repair step", "error", err)
			state.exitBoot()
		}
		if repair != nil {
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
			options, err := dispatchIntakeOptions(boot, env, name)
			if err != nil {
				return nil, err
			}
			return bus.Connect(envoyConfig.Envoy.NatsURLs, options...)
		}
		var started []shutdownStep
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
			}, append(testHookIntakeOptions(boot), takeDeadline, delivery.WithIntakeRepository(boot.ResultsGitHubRepository))...)
			if err != nil {
				slog.Error("dispatch delivery: connect NATS", "error", err)
				cancel()
				state.stopGitHubRate()
				state.exitBoot()
			}
			started = append(started, shutdownStep{"delivery_intakes", stop})
			if intakeGitHub != nil {
				runner.recordJob(jobDeliveryIntakes)
			}
		}
		if runner.allows(jobLegionIntake) {
			readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
			stop, err := legion.StartIntake(ctx, connectIntake, database.Pool, leases.legionIntake, legionSettingsWake, readers, takeDeadline)
			if err != nil {
				slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
				cancel()
				waitSteps(started)
				state.stopGitHubRate()
				state.exitBoot()
			}
			started = append(started, shutdownStep{"legion_intake", stop})
			runner.recordJob(jobLegionIntake)
		}
		if runner.allows(jobCIIntake) {
			connectCIIntake := func(name string) (*bus.Client, error) {
				credential, err := busCredential(boot.NATSCredential)
				if err != nil {
					return nil, err
				}
				return bus.Connect(envoyConfig.Envoy.NatsURLs, serverClient(bus.WithEnvironment(env.lookup), credential, bus.WithName(name))...)
			}
			window := delivery.CIWindow{Repos: state.mergeWindow, ApprovalCheck: state.approvalCheck, VerdictAppID: boot.VerdictAppID, Projections: projections}
			stop, err := delivery.StartDedicatedCIIntake(ctx, connectCIIntake, database.Pool, leases.ciIntake, state.met, window)
			if err != nil {
				slog.Error("dispatch: connect the CI intake to NATS", "error", err)
				cancel()
				waitSteps(started)
				state.stopGitHubRate()
				state.exitBoot()
			}
			started = append(started, shutdownStep{"ci_intake", stop})
			runner.recordJob(jobCIIntake)
		}
		intakes.steps = started
	} else if runner.allows(jobDeliveryIntakes) || runner.allows(jobLegionIntake) || runner.allows(jobCIIntake) {
		slog.Info("dispatch: no NATS client — the delivery intakes, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.intakes = intakes
	returned = true
}

func dispatchIntakeOptions(boot bootConfig, env settingValues, name string) ([]bus.ConnectOption, error) {
	credential, err := busCredential(boot.NATSCredential)
	if err != nil {
		return nil, err
	}
	return serverClient(bus.WithEnvironment(env.lookup), credential, bus.WithName(name),
		bus.WithWriteDeadline(delivery.IntakeWriteDeadline)), nil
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

type intakeJoin struct {
	steps []shutdownStep
}

func (j *intakeJoin) wait() {
	waitSteps(j.steps)
}

func (j *intakeJoin) handToShutdown() []shutdownStep {
	if j == nil {
		return nil
	}
	steps := j.steps
	j.steps = nil
	return steps
}

func waitSteps(steps []shutdownStep) {
	for _, step := range steps {
		step.wait()
	}
}

func stopIntakesOnExit(cancel context.CancelFunc, intakes *intakeJoin) {
	cancel()
	intakes.wait()
}

const ciRepairUserAgent = "envoy-dispatch-ci-repair"

func ciRepairStep(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter, conditional *githubapp.ConditionalReads, rawStream string) (*cievents.RepairStep, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)),
		githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil || github == nil {
		return nil, err
	}
	publisher := &lanerepair.Publisher{GitHub: github, Bus: natsClient, Readers: cievents.Readers(), RawStream: rawStream}
	return cievents.NewRepairStep(database.Pool, publisher, slog.Default()), nil
}
