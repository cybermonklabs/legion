package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const readRequestsEnd = 5 * time.Second

func (state *startupState) startDelivery() {
	ctx, database, appCtx := state.ctx, state.database, state.appCtx
	broker, attributor, boot := state.broker, state.attributor, state.boot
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
	outcomes := delivery.NewEventOutcomes(state.met)
	var reconcile *delivery.Reconcile
	if runner.allows(jobDeliveryReconcile) {
		reconcile = delivery.NewReconcile(database.Pool, appCtx.GitHub(), broker, attributor).
			RecordGitHubReads(recordGitHubRead).ServesBuild(buildCommit).
			ImportPushes(appCtx.Architecture()).CountOutcomes(outcomes).ReadWithoutApp(intakeGitHub).
			ReplayPullRequestsWithoutReader(hasIntakes && runner.allows(jobDeliveryIntakes))
		reconcile.ClosePullRequests(boot.pullRequestCloser(database.Pool, appCtx.GitHub(), broker, attributor, appCtx.APIDeps().Envoy))
		slog.Info("dispatch: automatic pull request close", "enabled", boot.ClosePullRequests)
		reconcile.TickEvery(boot.DeliveryReconcileInterval)
		reconcile.ReadParentPullRequestsEvery(boot.ParentPullRequestReadEvery)
		repair, err := ciRepairStep(state.natsClient, database, state.appCfg, boot.GitHubAPIBase, state.gitHubCalls, state.gitHubConditional,
			boot.ciRepairWaits(), state.met)
		if err != nil {
			slog.Error("dispatch: open the CI repair step", "error", err)
			state.exitBoot()
		}
		endRequests, runHeld := func() {}, func() {}
		if repair != nil {
			requests := cistore.NewRequestReader(state.natsClient, logging.NewWithHandler("ci-repair", slog.Default().Handler()))
			repair.ListenerRequests = requests.Requests
			repair.VerdictAppID = boot.VerdictAppID
			endRequests = func() {
				end, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRequestsEnd)
				defer cancel()
				requests.End(end)
			}
			reconcile.WithCIRepair(repair)
			runHeld = func() {
				repair.RunHeld(ctx, leases.jobs[jobDeliveryReconcile], requests.Wake())
			}
		}
		reconcile.RetireJobConsumer(state.natsClient)
		runner.startJob(jobDeliveryReconcile, func() {
			defer endRequests()
			var held sync.WaitGroup
			defer held.Wait()
			held.Go(runHeld)
			boot.beforeDeliveryReconcile(ctx, reconcile, leases.jobs[jobDeliveryReconcile])
			reconcile.Run(ctx, leases.jobs[jobDeliveryReconcile])
		})
	}
	runner.startJob(jobDeployFanOut, func() {
		delivery.RunDeployFanOut(ctx, database.Pool, broker, deployFanOutWake)
	})
	if hasIntakes {
		projections := delivery.NewProjectionTimer(state.met)
		connectIntake := state.connectIntake(bus.WithWriteDeadline(delivery.IntakeWriteDeadline))
		var started []stopStep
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
			}, append(testHookIntakeOptions(boot, state.holds),
				delivery.WithIntakeRepository(boot.ResultsGitHubRepository),
				delivery.WithMetrics(state.met),
			)...)
			if err != nil {
				slog.Error("dispatch delivery: connect NATS", "error", err)
				cancel()
				state.stopGitHubRate()
				state.exitBoot()
			}
			name := jobs[jobDeliveryIntakes].name
			runner.recordJob(jobDeliveryIntakes)
			if intakeGitHub == nil {
				name = "pull request intake and CI record watch"
			}
			started = append(started, stopStep{name, stop})
		}
		if runner.allows(jobLegionIntake) {
			readers := legion.StateReaders{TokenDir: boot.LegionStateTokenDir, URLs: boot.LegionStateTokenURLs}
			stop, err := legion.StartIntake(ctx, connectIntake, database.Pool, leases.legionIntake, legionSettingsWake, readers, boot.takeOptions()...)
			if err != nil {
				slog.Error("dispatch: connect the Legion state intake to NATS", "error", err)
				cancel()
				waitAll(started)
				state.stopGitHubRate()
				state.exitBoot()
			}
			started = append(started, stopStep{jobs[jobLegionIntake].name, stop})
			runner.recordJob(jobLegionIntake)
		}
		if runner.allows(jobCIIntake) {
			window := delivery.CIWindow{Repos: state.mergeWindow, VerdictAppID: boot.VerdictAppID, Projections: projections}
			stop, err := delivery.StartDedicatedCIIntake(ctx, state.connectIntake(), database.Pool, leases.ciIntake, state.met, window)
			if err != nil {
				slog.Error("dispatch: connect the CI intake to NATS", "error", err)
				cancel()
				waitAll(started)
				state.stopGitHubRate()
				state.exitBoot()
			}
			started = append(started, stopStep{jobs[jobCIIntake].name, stop})
			runner.recordJob(jobCIIntake)
		}
		intakes.steps = started
	} else if runner.allows(jobDeliveryIntakes) || runner.allows(jobLegionIntake) || runner.allows(jobCIIntake) {
		slog.Info("dispatch: no NATS client — the delivery intake, the Legion state intake and the CI intake are idle; the delivery reconcile alone still runs")
	}
	state.reconcile = reconcile
	state.intakes = intakes
	returned = true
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

type intakeJoin struct {
	steps []stopStep
}

func (j *intakeJoin) wait() {
	waitAll(j.steps)
}

func (j *intakeJoin) handToShutdown() []stopStep {
	if j == nil {
		return nil
	}
	steps := j.steps
	j.steps = nil
	return steps
}

func stopIntakesOnExit(cancel context.CancelFunc, intakes *intakeJoin) {
	cancel()
	intakes.wait()
}

const ciRepairUserAgent = "envoy-dispatch-ci-repair"

func ciRepairStep(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string,
	counted *githubrate.Counter, conditional *githubapp.ConditionalReads, waits cievents.Waits,
	registry *metrics.Registry) (*cievents.RepairStep, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)),
		githubapp.WithRateCounter(counted), githubapp.WithConditionalReads(conditional), githubapp.WithUserAgent(ciRepairUserAgent))
	if err != nil || github == nil {
		return nil, err
	}
	publisher := &lanerepair.Publisher{GitHub: github, Bus: natsClient, Readers: cievents.Readers()}
	return cievents.NewRepairStep(database.Pool, publisher, waits, slog.Default(), registry), nil
}
