// Package daemon runs one legion: it opens the store its configuration names, brings the schema
// forward, records the boot, supervises every role claim — the worker stream the shims dial, the
// runtime their processes run under, one machine per claim — serves the API, and stops in the
// order the durable record needs.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	// migrationTimeout bounds schema changes without charging a table rewrite to the ordinary
	// boot budget (bootTimeout). It remains cancelable by the daemon's shutdown context.
	migrationTimeout = 10 * time.Minute
	// admissionReconcileBound gives the transaction that reconciles the whole project room to
	// finish on large projects, without waiting forever for a database that stops answering.
	admissionReconcileBound = 5 * time.Minute
	// storeOpenAttempt bounds one attempt to open the store (storeOpenRetry). With no
	// connect_timeout in the DSN, pgxpool bounds a connection it opens at two minutes, so without
	// this bound a connection the database takes and never answers would hold the attempt that long.
	storeOpenAttempt = 10 * time.Second
	// catchUpAttemptBound bounds one attempt of each of the boot's catch-ups, of the roots that run
	// or wait on a person and of check states. Each root, and each page of an issue's log the
	// catch-up of check states reads, has bootTimeout of its own, and what finished survives a
	// retry, so this bound is no budget for the work, only the end of an attempt that would
	// otherwise never return. catchUpAttempt and checkStatesAttempt classify that end for each
	// catch-up (catchUpAttemptOf).
	catchUpAttemptBound = time.Hour
	// stopBudget bounds how long the daemon's stop waits for its own work, from the moment the stop
	// begins (supervision.halt: at the signal, at serve's end, or when supervision fails to start,
	// once the daemon is ready) until the daemon stamps its boot. The halt cancels every decision
	// the daemon makes itself — the machines' own events, the workflow's outbox, the controller
	// keeper — and the boot's own steps, so work that answers to its context ends at once. The API's
	// drain, which starts with the stop, gets the budget's first four fifths (8 s): a decision a
	// route asked for runs on until the drain ends, so an operator's suspension whose process is
	// already exiting is recorded rather than undone at the next boot. The last fifth leaves room
	// for the work the drain's end cuts short to return before the budget runs out. A commit whose
	// caller's context the stop or the drain's end cancels waits at most pg.CommitSettleBound
	// more for its outcome, counted from that cancel (store.Transact), which fits the budget's last
	// fifth (TestTheCommitSettleFitsTheStopsLastFifth). Work still running at the budget's end, a
	// call into a process that does not answer, is logged with each claim still deciding and not
	// waited on: the next boot re-adopts each process a claim records and relaunches each launch
	// left unrecorded. natsCloseTimeout bounds the close of the
	// workflow's NATS connection, stampTimeout the stamp, storeCloseTimeout the store's close
	// after it, and lockReleaseTimeout the release of the project's hold, last, so the daemon
	// returns at most stopBudget+natsCloseTimeout+stampTimeout+storeCloseTimeout+lockReleaseTimeout
	// (26 s) after its stop begins, inside the 30 seconds a pod is given between SIGTERM and
	// SIGKILL. Before the daemon is ready, a signal ends the daemon through each boot step's own
	// bounds, as Run says, and a boot with the workflow it ends after its record is stamped within
	// stampTimeout (stampBoot).
	stopBudget = 10 * time.Second
	// natsCloseTimeout bounds the close of the workflow's Envoy NATS connection on the stop path
	// (closeWorkflowNATS). nats.Conn.Close flushes the outbound buffer while it holds the
	// connection's own lock (nats.go v1.55.0, nats.go:6242-6312: nc.bw.flush() when the socket is
	// up and no reconnect is in progress), that write goes through timeoutWriter, whose deadline
	// is Opts.FlusherTimeout (nats.go:2341-2346, :7026-7029), and the default is a minute
	// (nats.go:67), which natsauth.Connect leaves as it is. So a server that has stopped reading
	// from a full send buffer would hold the stop there for up to that minute. A connection the
	// daemon stops waiting for costs nothing: the process is ending, and the server drops the
	// socket when it goes.
	natsCloseTimeout  = 2 * time.Second
	stampTimeout      = 10 * time.Second
	storeCloseTimeout = 2 * time.Second
	// lockReleaseTimeout bounds the release of the project's hold, the last step of every return of
	// run once the hold is taken (projectHold.release).
	lockReleaseTimeout = 2 * time.Second
	// streamSocket is the worker stream's unix socket under the state directory: the one address
	// every pane's shim dials under tmux (decision 2 — no configuration key).
	streamSocket = "worker-stream.sock"
	// orphanSweepInterval and orphanGrace are the periodic reconciliation: every minute, a Legion
	// process nothing records is ended once it has idled for two.
	orphanSweepInterval = time.Minute
	orphanGrace         = 2 * time.Minute
	// bootOrphanReconcileAttempts bounds the immediate retry before a previously unrecorded
	// launch may be relaunched. An error is not an absent pane: the claim stays queued and the
	// periodic retry owns it until tmux can say the old pane was reaped or absent.
	bootOrphanReconcileAttempts   = 3
	bootOrphanReconcileRetryDelay = 100 * time.Millisecond
	// launchBackoffFirst is the machines' first wait before a launch is tried again after a
	// charged launch failure (supervise.Timeouts.LaunchBackoff), doubled for each one after it: a
	// three-failure budget's tries span three seconds at least, never a moment one fault lasts.
	launchBackoffFirst = 2 * time.Second
	// busyBackoffFirst is the Sandbox runtime's first wait before a launch's request the API server
	// answered overloaded is sent again (sandbox.Options.BusyBackoff), doubled up to 8 s.
	busyBackoffFirst = 250 * time.Millisecond
	// cleanSessionStopBudget bounds one clean stop of an Envoy session registration — the
	// registry read and the delete that follows it, together (cleanSessionStop). It is longer
	// than the listener's own budget for one route (sendRequestBudget,
	// packages/envoy/cmd/listener/api.go: 3.5 s) and shorter than two of them, so a listener
	// answering promptly answers both inside it, while a read that spends the whole budget sends
	// no delete and one answered late leaves the delete less than its own route's budget — which
	// costs that session at most the wait it already had. It is short enough that a listener
	// which never answers is abandoned while the claim's relaunch is still a launch backoff and
	// a process boot away (launchBackoffFirst), rather than left in flight for as long as the
	// listener likes, and it is at most half of stopBudget, so a stop the daemon's stop waits for
	// (sessionStopsInFlight) that was sent before the halt or in the first half of the stop's
	// budget ends inside that budget. What keeps a stop that does land late off the relaunch's
	// registration is the two conditions the stop carries (cleanSessionStop), not this bound.
	cleanSessionStopBudget = 5 * time.Second
)

// bootTimeout bounds ordinary stretches of boot work so a dependency that accepts a connection
// and never answers cannot hang the daemon. The admission reconcile uses admissionReconcileBound.
// The plugin gate waits out host load, and the store open, GitHub App logins and key proof, and
// image probe have retries of their own (storeOpenRetry, appCallBounds.retry, imageProbeRetry).
// It is a variable registered with programbound, so a test that reads what a step leaves of the
// boot's budget sets a short one of its own. The boot's claim steps after the boot record
// (supervision.start) have no budget of it: each dependency call of theirs has a bound of its own,
// bootCallBound, derived from it.
var bootTimeout = 30 * time.Second

func init() {
	programbound.Register(&bootTimeout)
}

// stalePluginReadBound bounds each read of a claim's plan the stale-plugin pass makes, at boot
// and at each sweep (refreshStalePlugins): a store that takes a read and never answers ends
// that one read, which the next sweep makes again. It bounds one read; the boot's pass as a
// whole is bounded by stalePluginBootBound. Both are the boot's budget, read as every reader of
// it reads it (programbound.Of).
func stalePluginReadBound() time.Duration { return programbound.Of(&bootTimeout) }

// stalePluginBootBound bounds the boot's stale-plugin pass as a whole (bootStalePlugins). The
// API starts only once that pass returns, so a store that takes reads and never answers holds
// the boot this long at most, whatever the number of stale claims, and the claims the pass has
// not read by then are named in one line and left to the next sweep.
func stalePluginBootBound() time.Duration { return programbound.Of(&bootTimeout) }

// bootCallBound is the bound of each dependency call of the boot's claim steps
// (supervision.start: each Postgres transaction, claim write, suspension and runtime call it
// makes), each on a context of its own that a stop of the daemon ends (plan.claimCall). It is
// bootTimeout less the store's commit grace (pg.CommitSettleBound), so a call whose statements
// end inside its bound and whose commit lands in that grace still ends inside bootTimeout. It
// reads the boot's budget as every reader of it does (programbound.Of).
func bootCallBound() time.Duration { return programbound.Of(&bootTimeout) - pg.CommitSettleBound }

// bootOrphanReconcileBound is the boot's orphan reconciliation's own bound, its retries included
// (reconcileBootOrphans), on the context supervision.start runs its steps on (starting), which a
// stop of the daemon ends. The reconciliation is the one step of that start which ends without
// failing the boot when its time runs out: it answers false, the unfinished launches stay
// uncertain, and the relaunch pass retries it at the orphan sweep's cadence
// (relaunchUnfinished). starting has no deadline (run), so with no bound of its own a
// reconciliation that does not answer would hold the boot until the daemon's stop.
func bootOrphanReconcileBound() time.Duration { return programbound.Of(&bootTimeout) }

// storeOpenRetry is the wait between two attempts to open the store whose error the next attempt
// can clear (fault.StoreOpen). Ten attempts with fault.Backoff wait 255 s in all, so with
// each attempt at its limit (storeOpenAttempt) the start refuses at most 5 min 55 s after
// its first attempt, naming the last error. The numbers are a
// choice, not a measurement: no production start has met a connection error on this path, and
// the bound is longer than the 60 s the Cloud SQL proxy sidecar's startup probe lets a restarted
// proxy take, and shorter than the 14-minute progress deadline of the daemon's Deployment.
var storeOpenRetry = bootprobe.Retry{Initial: fault.Backoff(0), Max: fault.BackoffMost, Attempts: 10}

// storeOpenLongest is the longest the store's attempts take under retry: every attempt at its
// limit (storeOpenAttempt), and every wait between two of them as bootprobe.Run waits it
// (bootprobe.Retry.Delay).
func storeOpenLongest(retry bootprobe.Retry) time.Duration {
	longest := time.Duration(retry.Attempts) * storeOpenAttempt
	for transients := range retry.Attempts - 1 {
		longest += retry.Delay(transients)
	}
	return longest
}

// Run is the daemon. It refuses what it cannot run on before it touches anything — the
// configuration first, then, under tmux, the plugin gate, which holds the Oh My Pi plugin every
// pane will load to this daemon's contract, then the credential its Dispatch client presents
// (dispatchCredential) — then opens the store (trying again a connection error the next attempt
// can clear, and refusing by the host it could not reach), takes its project's hold (waiting for
// a live daemon of the project to let it go, and refusing by that daemon once the wait is spent:
// takeProjectHold), migrates, takes its API listener and its worker stream, builds the runtime
// (under kubernetes, once Agent Sandbox's install check passes), proves the worker image under
// kubernetes, records the boot (a daemon with the workflow records it earlier, below), supervises
// every claim the store holds, serves the API, and blocks until ctx is done. Then it stops: it
// stops checking its hold, says so, cancels the decisions it makes itself, drains the API and the
// decisions its routes asked for, ends the workflow and supervision, stamps the boot's end, closes
// the pool and lets its project's hold go, in that order, because the stamp needs the pool and
// the next daemon of the project waits on the hold. The waits before the stamp share one budget,
// which a boot that has not finished supervising its claims shares too (stopBudget).
//
// A daemon without the workflow records its boot once it is ready, after everything that can
// refuse: a boot it recorded is a boot that served, and a daemon whose port, socket, tmux,
// cluster, or image refused it never ran. A daemon with the workflow records its boot before it
// applies any fact, in one transaction with the reset after an earlier release's boot
// (workflowRuntime.recordBoot): after its GitHub Apps' key proof, and before its port, its
// supervision, the image probe and its readiness probes. A boot of it that one of those refuses,
// or that a signal ends there, keeps its row, stamped as it returns, and `daemon.boots` counts it.
//
// ctx decides one thing: how long the daemon serves. The boot's record and its stamp are the
// daemon's own bookkeeping. A daemon without the workflow records its boot on a context the
// shutdown did not cancel, so a signal that arrives once its store is open still leaves it a
// recorded, stamped boot, unless a step that waits on ctx (below) is still to come; a daemon with
// the workflow records its boot on ctx, so a signal before that record leaves it none. The stamp
// runs on a context the shutdown did not cancel on every return after the record (stampBoot): at
// the daemon's own stop, and, for a daemon with the workflow, at a return before it is ready
// (workflowRuntime.stampRecordedBoot), so a row with no end is a boot that never shut down. A
// signal that arrives while the plugin gate, the Dispatch credential's trade or read, the store's
// attempts to open, the tries of the project's hold, the GitHub Apps' logins and key proof, the
// image probe or the workflow's readiness probes wait ends the daemon there, cleanly: it has
// served nothing, and it records nothing beyond the boot a daemon with the workflow recorded
// after its key proof, which it stamps. Every return once the hold is taken lets it go before run
// returns (projectHold.release), so a daemon booted as soon as run returns takes it at once.
//
// listener, when not nil, is the API listener the daemon serves on in place of binding cfg's bind
// and port: the socket `legion start` inherited (LEGION_LISTEN_FD), which it checked names both.
// Run closes it once it stops serving, as it closes a listener it binds; a refusal before the
// listener is taken leaves it to the caller to close.
//
// release names the build the daemon runs in every request its Dispatch client makes
// (`legion-daemon/<release>`); empty names none.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, listener net.Listener, release string) error {
	return run(ctx, cfg, log, overrides{listen: handed(listener), release: release})
}

// handed is the listen of a daemon handed listener: it takes listener, whatever address it is
// asked for, and binds nothing. A nil listener hands nothing, and the daemon binds its own address.
func handed(listener net.Listener) func(network, address string) (net.Listener, error) {
	if listener == nil {
		return nil
	}
	return func(string, string) (net.Listener, error) { return listener, nil }
}

// bootBudget is a budget of bootTimeout for a step of the boot, on ctx's values but not its
// cancellation: a step run on it ends at that bound and not on the signal. It carries the boot's
// hold mark (poolguard.WithTransactionTracking), since the boot's steps run one after another on it: a
// step that asks the pool for a connection while one of its own transactions holds one is refused
// at that call (poolguard.ErrNestedAcquire) rather than waiting out a boot that can no longer finish.
// Which context each step of the boot runs on, this budget or ctx, is said where run calls it.
func bootBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), programbound.Of(&bootTimeout))
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger, o overrides) error {
	ctx = pods.WithClaimRoles(ctx, pods.ClaimRolesOf(cfg.Deployment()))
	if log == nil {
		log = slog.Default()
	}
	logConsumerNames(log, cfg.ConsumerNames)
	reg := newDaemonMetrics(cfg)
	clock := newStepClock(reg)
	reg.SetStepClock(clock)
	ctx = metrics.With(ctx, reg)
	samplerCtx, stopSampler := context.WithCancel(ctx)
	defer stopSampler()
	sampler := &seriesSampler{log: log}
	sampler.addLockWaits(reg)
	sampler.add("step clock", 0, func(context.Context) error {
		clock.sweep(time.Now())
		return nil
	})
	go sampler.run(samplerCtx)
	// The id of this daemon run, minted once at the process's start: every state event the run
	// writes carries it (record.StateBoot, StateChange, StateAdmission), so a reader of the
	// project's state events tells one run's events from another's. Only a daemon with a workflow
	// writes any (the state events' switches, turned on below).
	runID := uuid.NewString()
	plan, err := prepare(cfg, log, o)
	if err != nil {
		return err
	}
	logLeakCheck(log, cfg.LeakCheck)
	if cfg.Runtime.Name == "kubernetes" {
		logPlugins(log, plan.plugins, plan.pluginsSource)
		logProbeBudget(log, cfg)
	}
	if cfg.DispatchURL != "" {
		log.Info("legion workflow boot stage", "stage", "prompts")
	}
	// Under a pane user the gate logs its own refusal and the boot goes on (prepareTmux), so a
	// refusal here is that of a gate that reads the daemon's own Oh My Pi profile.
	if plan.gate != nil {
		if err := plan.gate(ctx); err != nil {
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its plugin gate passed", "project", cfg.Project)
				return nil
			}
			return err
		}
	}
	// The credentials the daemon's own calls present: to Dispatch, the bearer dispatch_token_file
	// names, or under dispatch_token_broker the daemon's own pod identity traded at the secrets
	// broker; to the Envoy listener, the bearer envoy_token_file names, or where it names none
	// under runtime: kubernetes that same broker token. The first trade, Dispatch's reading of it
	// and the listener's (listenerCredentialOf) wait out a broker, a Dispatch or a listener that
	// does not answer, which the boot budget does not bound, as it does not bound the plugin gate.
	environ := o.environment()
	settled, err := settleCredentials(ctx, cfg, plan.secrets["ENVOY_TOKEN"], o.release, contractDeclarationEvery, func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}, log)
	if err != nil {
		if ctx.Err() != nil {
			log.Info("legion daemon stopped before it settled its credentials", "project", cfg.Project)
			return nil
		}
		return err
	}
	plan.listener = settled.listener

	// The cluster's refusals run before the store opens, so before any schema write, image probe or
	// reconcile: Agent Sandbox must be installed, and no per-claim Sandbox of the layout before issue
	// pods may remain. The claims' half of that layout fence runs once the store opens, before it
	// migrates. The check has a budget of its own (bootTimeout), which starts once the plugin gate
	// has passed, since no budget bounds the gate, and ends with the check.
	if plan.clusterCheck != nil {
		check, cancelCheck := bootBudget(ctx)
		err := plan.clusterCheck(check)
		cancelCheck()
		if err != nil {
			return err
		}
	}

	// The store opens on ctx, outside the budget the cluster check spent: a connection error the
	// next attempt can clear (fault.StoreOpen) is tried again within storeOpenRetry, each
	// attempt bounded by storeOpenAttempt, and a stop ends the attempts at once. The steps after
	// the open get a budget of their own.
	openRetry := storeOpenRetry
	if o.storeOpenRetry != nil {
		openRetry = *o.storeOpenRetry
	}
	log.Info("daemon: opening the store; a connection error that the next attempt can clear is tried again",
		"attempts", openRetry.Attempts, "attemptLimit", storeOpenAttempt.String(), "firstWait", openRetry.Initial.String(),
		"longestWait", openRetry.Max.String(), "longestTotal", storeOpenLongest(openRetry).String())
	gate := pg.Gate{Project: cfg.Project, Deposed: deposed(o, log)}
	var st *store.Store
	var tracer pgx.QueryTracer = store.NewStatementTracer(reg.StatementObserver())
	if o.storeTracer != nil {
		tracer = multitracer.New(tracer, o.storeTracer)
	}
	var openFault *fault.Error
	err = bootprobe.Run(pg.Track(ctx, pg.ClassBoot), "Postgres store", openRetry, log,
		readinessAttempt(func(attempt context.Context) error {
			var err error
			st, err = store.OpenGated(attempt, cfg.PostgresDSN, gate, tracer, pg.WithLockObserver(reg.LockObserver()))
			openFault = fault.Postgres(fault.StoreOpen, err)
			return err
		}, storeOpenAttempt, func(error) bool { return openFault.Class == fault.Transient }))
	if err != nil {
		if st != nil {
			// The stop came as the attempt that opened the store returned.
			st.Close()
		}
		if ctx.Err() != nil {
			log.Info("legion daemon stopped before it opened its store", "project", cfg.Project)
			return nil
		}
		if openFault != nil {
			log.Error("daemon: could not open the store", "boundary", openFault.Boundary,
				"class", openFault.Class.String(), "code", openFault.Code, "error", err)
			return fmt.Errorf("%w [%s]", err, openFault.Label())
		}
		return err
	}
	reg.SetClassCountsSource(st.PG().ClassCounts)
	reg.SetPoolSource(func() (int32, int32, int32) {
		stat := st.PG().Stat()
		return stat.AcquiredConns(), stat.IdleConns(), stat.ConstructingConns()
	})
	// fact_scope: serial makes every scoped transaction take the project barrier exclusively.
	treelock.UseSerial(cfg.FactScope == config.FactScopeSerial)
	// The project's hold is the first thing after the open, before the claims check, the
	// migrations and the boot's record: a live daemon of the project on this database is waited for
	// and then refused by name (takeProjectHold), before this boot reads or writes the store. A stop
	// while it waits ends the boot cleanly. From here every return lets the hold go, last, after
	// every other step of run (projectHold.release), and the daemon's stop stops the hold's check
	// first (supervision.halt), which plan carries to the supervision it builds.
	hold, err := takeProjectHold(ctx, st, cfg.Project, o, log)
	if err != nil {
		st.Close()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped while it waited for its project's hold", "project", cfg.Project)
			return nil
		}
		return err
	}
	defer hold.release(ctx)
	plan.projectHold = hold
	// The boot's budget for the steps after the open. The loops the boot starts take marks of their
	// own, since they run beside each other (pg.Worker).
	boot, cancelBoot := bootBudget(ctx)
	defer cancelBoot()
	if plan.claimsCheck != nil {
		if err := plan.claimsCheck(boot, st); err != nil {
			st.Close()
			return err
		}
	}
	deadline, _ := boot.Deadline()
	remaining := time.Until(deadline)
	cancelBoot()
	if remaining <= 0 {
		st.Close()
		return fmt.Errorf("pre-migration boot checks: %w", context.DeadlineExceeded)
	}
	stopOrFail := func(message string, err error) error {
		st.Close()
		if ctx.Err() != nil {
			log.Info(message, "project", cfg.Project)
			return nil
		}
		return err
	}
	migrationCtx, cancelMigration := context.WithTimeout(pg.Track(ctx, pg.ClassBoot), migrationTimeout)
	applied, err := st.Migrate(migrationCtx)
	cancelMigration()
	if err != nil {
		return stopOrFail("legion daemon stopped during database migrations", err)
	}
	// The boot takes its project's next leader epoch after the hold and the migrations and before
	// any other write: the take waits for each open write of the epoch before (pg.Pool.TakeEpoch),
	// within the span the hold waits for a predecessor.
	taking, cancelTake := context.WithTimeout(pg.Track(ctx, pg.ClassBoot), projectLockSpan)
	epoch, err := st.PG().TakeEpoch(taking)
	cancelTake()
	if err != nil {
		return stopOrFail("legion daemon stopped while it took its project's leader epoch", err)
	}
	log.Info("legion daemon took the leader epoch of its project", "project", cfg.Project, "epoch", epoch.Epoch, "previous", epoch.Previous)
	boot, cancelAfterMigration := context.WithTimeout(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot), remaining)
	defer cancelAfterMigration()
	// A project release lives in the process that started it, so a release no boot has ended is
	// one an earlier process left: this boot ends it before anything of the workflow runs, and the
	// claims it stopped, still suspended by `project_release`, are started again by the boot's
	// own fact (workflow's booted). The line is logged after the end has committed: the end runs
	// in a transaction of its own, which has committed once the call returns nil, so the line never
	// tells of an end that rolled back.
	ended, err := st.EndProjectReleasesAtBoot(boot, plan.project, time.Now().UTC())
	if err != nil {
		st.Close()
		return err
	}
	if ended > 0 {
		log.Info("legion daemon: the boot ended the project releases an earlier process left; it starts the claims they stopped",
			"project", cfg.Project, "releases", ended)
	}
	if cfg.DispatchURL != "" {
		log.Info("legion workflow boot stage", "stage", "store")
	}
	// One limiter and one pacer for the whole daemon, built before either lane that waits in it:
	// every wake the daemon causes — the role processes supervision launches, the stale-plugin
	// lane's relaunches among them, and the catch-up the workflow engine writes in place of a
	// launch — is let out at the same rate, because what the organization's cap counts is the
	// uncached input of the minute after the wake, whichever lane caused it. The limiter's jitter
	// is a draw from [0, interval), its own interval: without one, two daemons restarted together
	// would let their wakes out on the same instants, and the organization they share would see
	// both bursts in one minute.
	//
	// Every paced wake waits in front of that limiter in the pacer's two queues, on the machines'
	// own clock (wakepace.NewPacer, plan.clock): a wake for a role with an Envoy message waiting,
	// or the relaunch of a role whose own process died, goes ahead of a restart's backlog,
	// and the pacer draws each turn from the limiter, so the rate stays
	// the daemon's one rate. wakeInterval is what one wake of the limiter costs, which the gate
	// reads how late a place the boot took may run at once by (supervise.WakePace.Interval). A
	// rate of zero is the pacing off, and each lane is handed no pacer at all rather than one that
	// paces nothing, which is how both read the pacing off (workflow.Config.HoldCatchUp,
	// supervise.WakePace.Pacer).
	var (
		wakePacer    *wakepace.Pacer
		wakeInterval time.Duration
	)
	if cfg.WorkerWakesPerMinute > 0 {
		jitter := rand.N[time.Duration]
		if o.noWakeJitter {
			jitter = nil
		}
		limiter := wakepace.New(cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst, jitter)
		wakeInterval = limiter.Interval()
		wakePacer = supervise.NewPacer(limiter, plan.clock)
	}
	// The one gate of the stale-plugin refresh lane, built here because K is that same rate: the
	// lane may hold one minute of the pacing at a time, and the sweep a minute later admits the
	// next minute's worth (supervise.NewRefreshGate, which says what a lane without it costs).
	// It is built at every rate, the pacing off included, where it grants every request: one
	// gate to hand the machines and the refresh pass, and one place that reads a rate of zero.
	refreshGate := supervise.NewRefreshGate(cfg.WorkerWakesPerMinute)
	// The Apps' logins and the proof of each App's key wait out GitHub's transient failures within
	// the start's retry and its rate limit until the time GitHub names, within the start's own bound
	// (appCallBounds), and the boot budget bounds neither, as it does not bound the plugin gate
	// or the image probe: the work after them has a budget of its own. The key proof under the
	// App's JWT mints no token for an owner (proveAppKeys); every other step of the boot that reads
	// GitHub or writes a cache's credential mints the token that step needs. The fill of a record
	// that lacks its repository columns (backfillRepositories) makes one read per such record,
	// bounded by the read attempt bound (repositoryReadBounds.attempt), and a read that fails leaves the record for the refresher
	// rather than refusing the boot. The one-time rename pass (renameAtBoot, below) reads GitHub for
	// a configured pair only while a stored row still names the pair's `from` (renamePass.run). The
	// refresher prepares the records' repositories once the API serves (prepareAtStart), beside
	// the boot.
	// The workflow reads the machines' clock (overrides.clock, the wall clock in production), so a
	// test clock moves the engine's deadlines and the idle, wake and stuck passes with the
	// machines.
	// The workflow and supervision share the reader of the issue's plan roles and their Apps, with
	// the type of each role of the deployment, which names it to a token_command.
	planRole := planRoleOf(st)
	claimApps := roleApps(plan.deploymentApps, planRole)
	claimApps.Types = appauth.TypesOf(cfg.Roles)
	workflow, err := openWorkflow(ctx, cfg, st, runID, plan.project, settled.dispatch, plan.hookPrompts, plan.repositories, plan.installed, log, o.workflowTokens, o.githubAPI, wakePacer, o.release, plan.clock.Now, o.experimentSource, o.appCalls, plan.paneActs, o.coreLimits)
	if err != nil {
		st.Close()
		// openWorkflow runs on ctx, so a stop ends whichever of its steps is under way: the Apps'
		// logins and key proof; the boot's record, with its reset, its boot event and the
		// design-gate answers that reset moved (recordBoot), which the stop rolls back whole,
		// leaving none of them; or, after the record, the repository backfill and the publications
		// and seeds it queues, where the stop leaves the boot's row, which openWorkflow stamped as
		// it returned (stampRecordedBoot), and its queued boot event and moves, which the next
		// run's boot event follows on the project's state lane.
		if ctx.Err() != nil {
			log.Info("legion daemon stopped while it opened its workflow (its GitHub Apps' logins and key proof, its boot's record, its repository backfill or the publications it queues)", "project", cfg.Project)
			return nil
		}
		return err
	}
	if workflow != nil {
		// The boot openWorkflow recorded is named on the hold's session, so a second daemon of the
		// project is refused naming it.
		hold.nameBoot(ctx, workflow.bootRecord)
		var cancelAfterMint context.CancelFunc
		// A fresh budget for the rest of the boot, since the boot budget bounds neither the
		// Apps' logins nor their key proof above.
		boot, cancelAfterMint = bootBudget(ctx)
		defer cancelAfterMint()
		workflow.controllerFirstWake, workflow.idleTick, workflow.mergeStateRetry, workflow.entrySweep = o.controllerFirstWake, o.idleTick, o.mergeStateRetry, o.entrySweep
		workflow.outboxSweep, workflow.owedRest = o.outboxSweep, o.owedRest
		if o.owedPasses != nil {
			o.owedPasses(workflow.owedPasses)
		}
		workflow.catchUpRetryDelay, workflow.catchUpRootTimeout = o.catchUpRetry, o.catchUpRootTimeout
		workflow.controllerTicks = o.controllerTicks
		workflow.keptSweepTicks = o.keptSweepTicks
		// The reads of the agents' totals before a fact that can start or end a step run on their
		// own clock, and a test's seams see them and each confirmation of a task. Nothing applies a
		// fact before this line.
		workflow.totalsClock, workflow.totalsRead, workflow.finalsWaitBegan = plan.totalsClock, o.totalsRead, o.finalsWaitBegan
		workflow.taskConfirmedApplied = o.taskConfirmedApplied
		plan.identityAs = workflow.identityAs
		plan.knownIdentity = workflow.knownIdentity
		plan.repository, plan.launchRepository = workflow.issueRepository, workflow.issueLaunchRepository
		// The repository the record holds for an issue, which the update-round sweep reads a pod
		// built from the repository the issue has left by (supervision.repositoryDrift) and the
		// idle rule's repository hold reads through it (supervision.podRepositoryDrifted). It is
		// on the plan, as every other answer the workflow lends supervision is, so a supervision
		// built from this plan holds it however it was built: a relaunched one of a test's rig
		// copies the plan and would otherwise read no drift at all.
		plan.recordedRepository = recordedRepositoryOf(workflow.recordedIssue)
		// Supervision's outbox writes use the workflow's transaction and project scope.
		plan.enqueue = workflow.enqueueOutbox
		plan.ensureWorkspace = workflow.ensureWorkspace
		plan.prepareReview, plan.reviewHead = workflow.ensureReviewObjects, workflow.reviewHead
		plan.firstMessageKeepEnds = workflow.firstMessageKeepEnds
		plan.reviewCommits = workflow.reviewCommits
		plan.roleFile, plan.controllerRoleFile = workflow.roleFiles.read, workflow.roleFiles.controller
		plan.controllerRepository, plan.controllerSkills = workflow.roleFiles.controllerRepository, workflow.roleFiles.controllerSkills
		plan.owner = workflow.owningArchitect
		// The arms a launch runs in are read from the daemon's own store (launchVariants), not
		// from here: the operator's spawn draws a tree's experiments with no workflow
		// configured, and the launch that follows it must honour the draw it made.
		// Only a daemon with the workflow configured has issue records to read a step or a tree
		// from; Stage 2's supervision runs on claims alone, where every delivery holds and every
		// tree closes.
		plan.stepStands, plan.rootHears, plan.treeClosable = workflow.stepStands, workflow.rootHears, workflow.treeClosable
		plan.waitHolds, plan.waitTaskCurrent = workflow.waitHolds, workflow.waitTaskCurrent
		plan.lookHolds = workflow.lookHolds
		plan.retroWakeHolds, plan.retroAfterCloseHolds = workflow.retroWakeHolds, workflow.retroAfterCloseHolds
		plan.phaseRole = workflow.phaseRole
		plan.cacheRepositories = workflow.cacheRepositories
		plan.rootTask, plan.designNews, plan.taskText, plan.workingCopy = workflow.rootTask, workflow.designNews, workflow.taskText, workflow.workingCopy
		plan.taskConfirmed = workflow.taskConfirmed
		plan.recordStartFailure = workflow.startFailures.record
		plan.launchStarted = workflow.launchStarted
		plan.sessionLost, plan.sessionStoreFault = workflow.sessionLost, workflow.sessionStoreFault
		plan.claimWriteRefused = workflow.claimWriteRefused
		// The state event of every write the run makes from here on. openWorkflow queued the run's
		// boot event in its boot's record (recordBoot), with the design-gate answers that boot's
		// reset after an earlier release's boot moved right after it, before either switch below is
		// on, so it took the project's next state sequence before any state row this run writes:
		// supervision's restore, the boot probes' reconcile pass and every later issue, slot, gate,
		// claim and admission write queue theirs after it, and openWorkflow wrote no other, since
		// nothing was on while it ran. A row an earlier run left unpublished holds a lower sequence
		// still, so the project's state lane publishes it first and the boot event follows it with
		// no gap. Both switches carry this run's id and wake the project's state lane once a write
		// that queued a row commits (publishRecordStates, publishClaimStates). Only a daemon with a
		// workflow runs the outbox that sends and deletes the rows, so a daemon with none writes no
		// boot row and turns nothing on.
		publishRecordStates(workflow, runID)
		workflow.stateRun = runID
		publishClaimStates(st, workflow, runID)
		log.Info("legion daemon state events on", "project", cfg.Project, "run", runID, "schemaVersion", workflow.bootSchemaVersion)
		// From here on, a claim write that changes a role holder queues its issue's publication in
		// its own transaction, and one that moves a claim off a session it recorded queues the
		// release of the Dispatch claim that session may still hold, since no claims row names it
		// after the write; the store tells the issue once that commits, so its lane is woken at once
		// rather than at its next sweep. Only a daemon with a workflow runs an outbox to send the
		// rows, so only this one turns them on (store.PublishRoleHolders,
		// store.ReleaseLeftSessionClaims). They are turned on before supervision restores a claim,
		// so no claim write of this boot is left out.
		st.PublishRoleHolders(workflow.wakeRoleHolders)
		st.ReleaseLeftSessionClaims(workflow.wakeClaimRelease)
		plan.providerErrorRunReached = workflow.providerErrorRunReached
		// The project's pause runs its stops on this runtime's outbox, so
		// it is built with the workflow, before supervision: the machines are handed its flag, its
		// stop transaction and its let-out stamp (openSupervision), the Kubernetes runtime's
		// repository cache sweep reads its flag through the holder the runtime's factory closed
		// over (plan.pauseFlag), which newProjectPause fills before the runtime is built, and the
		// boot loads its flag before any claim is restored (supervision.start).
		pauses, err := newProjectPause(ctx, cfg, st, plan.project, workflow, plan.clock, log, plan.pauseFlag)
		if err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		workflow.pauses = pauses
		// The memory guards' kill holder is filled here, once the workflow is open
		// (memoryGuardKills).
		if plan.memoryGuardKills != nil {
			plan.memoryGuardKills.bind(workflow.pool, workflow.handlers)
		}
		// The cache trimmers of this project's issue pods report through the pool and the
		// handlers the workflow has just built, which is what turns a sweep of a filling volume
		// into the fact that tells the issue's architect (volumeTrimReports).
		if plan.volumeReports != nil {
			plan.volumeReports.bind(workflow.pool, workflow.handlers)
		}
		// A launch's word of a gateway-class mark that is due queues its row through the
		// workflow's records (launchMarks), bound before the runtime is built (openSupervision);
		// its drainer stops with the mark's lane (stopGatewayClassMarks), before the store closes.
		if plan.launchMarks != nil {
			workflow.stopLaunchMarks = plan.launchMarks.bind(ctx, workflow.enqueueGatewayClass, log)
		}
	}
	if cfg.Runtime.Name == "tmux" {
		executable := o.paneLegion
		if executable == "" {
			executable, err = os.Executable()
			if err != nil {
				workflow.stop()
				st.Close()
				return fmt.Errorf("resolve this daemon's executable for the pane legion launcher: %w", err)
			}
		}
		// Install reads the first git and jj past the launcher directory on the PATH a pane gets,
		// to decide whether the launcher directory holds a wrapper for each. That PATH is the one
		// the launch chooses (tmux's Spawn): runtime.tmux.pane_env's PATH where that names one, else
		// this daemon's own as the boot environment carries it, which the panes inherit
		// (tmux.PaneEnvironment).
		var paneEnvPath string
		if block := cfg.Runtime.Tmux; block != nil {
			paneEnvPath = block.PaneEnv["PATH"]
		}
		bootPath, _ := envValue(environ, "PATH")
		if err := workerbin.Install(cfg.StateDir, executable, cmp.Or(paneEnvPath, bootPath), plan.paneModes); err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		// The fix-up runs under a deadline of its own (cloneCredentialFixUpBound), on ctx's values
		// but not its cancellation, as the boot's budget is: under a pane user a pane can stop its
		// helper or hold git on a clone it owns, which costs the boot that deadline and no more.
		// The boot's budget for the steps after it, openSupervision first, is made once it
		// returns, so none of them shares what the fix-up spent.
		if err := reconfigureCloneCredential(context.WithoutCancel(ctx), cfg, plan.tools, plan.paneActs, log); err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		var cancelAfterFixUp context.CancelFunc
		boot, cancelAfterFixUp = bootBudget(ctx)
		defer cancelAfterFixUp()
		if workflow != nil {
			log.Info("legion workflow boot stage", "stage", "launcher")
		}
	}
	// The API serves on the socket it was handed (Run's listener) or binds cfg's address here.
	address := net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port))
	listen := net.Listen
	if o.listen != nil {
		listen = o.listen
	}
	listener, err := listen("tcp", address)
	if err != nil {
		workflow.stop()
		st.Close()
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	var apps appauth.Source
	var pauses *projectPause
	if workflow != nil {
		apps, pauses = workflow.apps, workflow.pauses
	}
	s, err := openSupervision(boot, cfg, log, plan, st, apps, claimApps, planRole, wakePacer, wakeInterval, refreshGate, pauses)
	if err != nil {
		listener.Close()
		workflow.stop()
		st.Close()
		return err
	}
	// Let the kernel choose the default profiler port after the API and worker
	// listeners hold their sockets.
	profilerAddr, stopProfiler := startConfiguredProfiler(ctx, cfg.ProfilerPort, cfg.WorkerStreamPort, log, o.profilerListen)
	defer stopProfiler()
	if profilerAddr != "" {
		log.Info("profiler: listening", "address", profilerAddr)
	}
	s.supervisor.keepRetiredMachines = o.keepRetiredMachines
	if o.bootSupervisor != nil {
		o.bootSupervisor(s.supervisor)
	}
	// The Sandbox runtime's launches read the update round over a pod they would keep, record what
	// a launch's own replacement of an issue pod is about to take, and tell what it took, through
	// the supervision, which exists only now; the runtime was built inside openSupervision before
	// it (launchRounds). No machine exists yet, so no launch has asked.
	if plan.launchRounds != nil {
		plan.launchRounds.bind(s.roundPodEndsAtLaunch, s.recordLaunchTakes, s.tellLaunchTook)
	}
	if plan.probe != nil {
		report, err := plan.probe(ctx, s.runtime)
		if err != nil {
			s.stop()
			listener.Close()
			workflow.stop()
			st.Close()
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its worker image passed its probe", "project", cfg.Project)
				return nil
			}
			return err
		}
		s.imageReport, s.probed = report, true
		// The probe waits out a cold node and an image pull, which the boot budget does not bound,
		// as it does not bound the plugin gate: the work after the probe has a budget of its own.
		var cancelAfterProbe context.CancelFunc
		boot, cancelAfterProbe = bootBudget(ctx)
		defer cancelAfterProbe()
	} else if plan.modelFallback != nil {
		// The tmux counterpart of the probe's model-fallback mark, read from the host's Oh My Pi
		// under the gate's environment now that the gate has passed. Under a pane user it runs as
		// that user under commandTimeout (and the run op's bound), and a pane that stops its
		// helper or hangs Oh My Pi can spend longer than bootTimeout before the read warns and
		// returns, so the steps after it get a fresh boot budget of their own, as the probe
		// branch makes above.
		s.imageReport.ModelFallback = plan.modelFallback(ctx)
		var cancelAfterModelFallback context.CancelFunc
		boot, cancelAfterModelFallback = bootBudget(ctx)
		defer cancelAfterModelFallback()
	}
	// The deployment's capability report: a gap is logged here, shown in
	// `legion state` and named to the controller on every tick, and never refused.
	s.reportCapabilities()
	if workflow != nil {
		workflow.admission.ReportCapabilities(s.reportCapabilities)
		// This release's one-time rename pass (renameAtBoot), after
		// supervision opened and the worker image passed its probe, so the runtime answers which
		// issues' pods it holds, and before the consumers open, so no fact and no launch reads a
		// record while the pass writes it. Each write is bounded by its own budget, and nothing the
		// pass meets stops the boot. It runs on ctx: a stop ends the pass, and the boot stops at its
		// next step.
		workflow.renameAtBoot(pg.Track(ctx, pg.ClassBoot), s.runtime)
		// The durable consumers exist before the listing is read: a consumer created now delivers
		// only what is published after it, so everything earlier is the listing's, and what the
		// listing misses (a move published while it is read) the consumer delivers. Both wait out
		// an unreachable dependency on ctx, not the bounded boot budget just spent on everything
		// before them, through the same bootprobe.Run mechanism the Apps' key proof uses, here
		// with Attempts left at its unbounded zero. Each judges its own dependency, and package
		// daemon derives neither decision itself: the NATS connect's is the resolved credential's
		// own (plan.nats.credential, natsauth.Credential.WaitsOut), which waits out a NATS not
		// reachable yet for every credential (natsauth.Unreachable) and, for the service token
		// alone, a refusal of the NATS auth service too (natsauth.Refused), and the listing's is
		// dispatch.Unreachable; their own docs are the record of what each one waits on and
		// what it still refuses loud. reconcile's own Postgres transaction is judged by neither: a
		// design choice, not an inability to tell its failures apart from NATS's or Dispatch's — the
		// start judges a Postgres it cannot reach earlier, where it opens the store: it tries again
		// a connection error the next attempt can clear and refuses the rest (fault.StoreOpen,
		// TestRunOpensItsStoreOnTheThirdAttemptAfterTwoResets,
		// TestRunExitsAtOnceWhenPostgresRefusesThePassword,
		// TestRunRefusesAnUnreachablePostgresByHostAndNotByPassword).
		plan.nats.log(log)
		// The open of the uncounted runs, the repair of the open production checks, the three
		// probes and the cutover repair after them run one after another on this goroutine, so they
		// share one hold mark (a sequential flow); whether the daemon is stopping is still read from
		// ctx.
		probing := pg.Track(ctx, pg.ClassBoot)
		// The runs no start of this release counted, which an earlier release began, get their
		// open row first (openUncountedRuns): before the listing's reconcile, the boot's first
		// admission pass, and before any fact, so the settle of each fact ends such a run as an
		// open run, and a fact its agent's request applies waits for that agent's stream. It is
		// one Postgres transaction with a bound of its own, and a failure of it stops the boot as
		// the reconcile's own transaction's does.
		opening, cancelOpening := context.WithTimeout(probing, programbound.Of(&bootTimeout))
		err := workflow.openUncountedRuns(opening)
		cancelOpening()
		// The repair of the open production checks (repairOpenChecks, which runs
		// workflow.Engine.RepairOpenChecks) runs beside the open of the uncounted runs and for the
		// same reason: before the listing's reconcile, whose leaves read a check's generation, and
		// before any fact. It is one Postgres transaction with a bound of its own, and a failure of
		// it stops the boot as the reconcile's own transaction's does.
		if err == nil {
			repairing, cancelRepairing := context.WithTimeout(probing, programbound.Of(&bootTimeout))
			err = workflow.repairOpenChecks(repairing)
			cancelRepairing()
		}
		if err == nil {
			err = bootprobe.Run(probing, "connect Envoy NATS", readinessRetry, log,
				readinessAttempt(func(attempt context.Context) error {
					return workflow.connect(attempt, cfg, plan.nats)
				}, programbound.Of(&bootTimeout), plan.nats.credential.WaitsOut))
		}
		if err == nil {
			consumers := workflow.consumers
			sampler.add("intake", 0, consumers.SampleLag)
		}
		// The gateway-class mark's lane, under a runtime that writes the mark
		// (gatewayClassWriter), starts before the listing: the runtime is told this boot's id, the
		// counter of every write of the controller's mark, and the boot's own runner of the lane
		// starts (startGatewayClassLane), so a change of a record that the listing commits, each
		// event its catch-up of an own write applies on its own among them, runs its row within 30
		// seconds of its commit however long the rest of the listing and the roots' catch-up run.
		// Supervision launches nothing before its start, after attach, so the runtime knows the id
		// before the controller's first launch. It runs on ctx, as the outbox attach builds runs to
		// the daemon's stop, and on a context that also ends when supervision's stop begins
		// (supervision.stopping, which halt ends after its project-hold check, inside the stop's
		// budget), which a failure of the API or the workflow begins without ending ctx: so a later
		// wait for it (stopGatewayClassMarks) waits for its last row's finish (settleContext), and
		// run's last wait for it is bounded (closeWorkflowConnections). workflow.stop ends it on
		// every return before then.
		marks, writesMarks := gatewayClassWriter(cfg, s.runtime)
		if writesMarks && err == nil {
			lane, endLane := context.WithCancel(ctx)
			defer endLane()
			context.AfterFunc(s.stopping, endLane)
			err = workflow.startGatewayClassLane(lane, marks)
		}
		if err == nil {
			bound := o.admissionReconcileBound
			if bound == 0 {
				bound = admissionReconcileBound
			}
			err = bootprobe.Run(probing, "list Dispatch issues for admission", readinessRetry, log,
				readinessAttempt(workflow.reconcile, bound, dispatch.Unreachable))
		}
		// The boot's scan of the marks, once the listing has applied: the rows of the Sandboxes
		// whose mark differs from their target's, read against the records the listing left, are
		// queued (queueGatewayClassBoot). The step reads the cluster's API server and the store, and
		// every failure of it is waited out as an unreachable dependency is, logged at each attempt:
		// a boot whose marks it cannot read is a boot that does not go on.
		if writesMarks && err == nil {
			err = bootprobe.Run(probing, "queue the gateway-class writes of the boot", readinessRetry, log,
				readinessAttempt(func(attempt context.Context) error {
					return workflow.queueGatewayClassBoot(attempt, marks)
				}, programbound.Of(&bootTimeout), func(error) bool { return true }))
		}
		if err == nil && o.holdCatchUp != nil {
			o.holdCatchUp(probing)
		}
		// The catch-up of the roots that run or wait on a person is its own probe, after the
		// reconcile that held them (holdForCatchUp). It reads Dispatch once or twice per root (the
		// issue's latest sequence, its event log after the root's cursor, and the approval of a
		// gate whose document the asks' mirror holds no request of), so it bounds each root by
		// bootTimeout and keeps across retries the roots it finished (catchUpAwaiting).
		// catchUpAttempt classifies the attempt's own bound. The durable consumers start only
		// after it, so no live fact meets a root held for catch-up.
		if err == nil {
			bound := o.catchUpAttemptBound
			if bound == 0 {
				bound = catchUpAttemptBound
			}
			err = bootprobe.Run(probing, "catch up the roots that run or wait on a person", readinessRetry, log,
				readinessAttempt(workflow.catchUpAttempt(probing), bound, dispatch.Unreachable))
		}
		// The catch-up of check states is a probe of its own after it: it reads the event log of
		// every issue the workflow records that is not done and does not linger and whose log the
		// listing shows past the issue's cursor, after that cursor, a page at a time, several
		// issues side by side, and applies the check.state_changed events it finds
		// (catchUpCheckStates), so the daemon holds a state Dispatch published while it was down. It
		// bounds each page by bootTimeout and keeps across retries how far it read each issue, so a
		// retry reads on after the last event it handled. checkStatesAttempt classifies the
		// attempt's own bound, as catchUpAttempt does the roots' one. It runs before the durable
		// consumers start, as the roots' catch-up does: they exist from before the listing, so a
		// state event Dispatch publishes while this reads is theirs to deliver after it, and an event
		// both apply changes nothing the second time.
		if err == nil {
			bound := o.catchUpAttemptBound
			if bound == 0 {
				bound = catchUpAttemptBound
			}
			err = bootprobe.Run(probing, "catch up the check states the daemon missed", readinessRetry, log,
				readinessAttempt(workflow.checkStatesAttempt(probing), bound, dispatch.Unreachable))
		}
		// The repair of the mergers the `awaiting_merge` cutover left stopped is a boot step of its
		// own (repairCutoverMergers): after the listing's reconcile,
		// which is the boot's first admission pass, and after the roots' catch-up, and before attach
		// and the consumers, so no consumer's fact and no wake of this boot comes before it. It is
		// one Postgres transaction, and a failure of it stops the boot as the reconcile's own
		// transaction's does; its bound is its own, so a database that stops answering cannot hang
		// the boot.
		if err == nil {
			repair, cancelRepair := context.WithTimeout(probing, programbound.Of(&bootTimeout))
			err = workflow.repairCutoverMergers(repair)
			cancelRepair()
		}
		if err != nil {
			// The mark's lane stops first: supervision's stop has no bound (stopGatewayClassMarks).
			workflow.stopGatewayClassMarks()
			s.stop()
			listener.Close()
			workflow.stop()
			st.Close()
			if ctx.Err() != nil {
				log.Info("legion daemon stopped before its workflow dependencies were reachable", "project", cfg.Project)
				return nil
			}
			return err
		}
		log.Info("legion workflow boot stage", "stage", "admission")
		workflow.attach(s)
		if o.supervising != nil {
			o.supervising(s.supervisor, func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
				return intake.ApplyFact(ctx, workflow.pool, source, eventID, fact,
					append([]intake.Handler{workflowcore.Completion(workflow.runner, eventID)}, workflow.handlers...)...)
			})
		}
		if o.applyOn != nil {
			o.applyOn(func(ctx context.Context, pool store.TxPool, source, eventID string, fact intake.Fact) (intake.Result, error) {
				return intake.ApplyFact(ctx, pool, source, eventID, fact,
					append([]intake.Handler{workflowcore.Completion(workflow.runner, eventID)}, workflow.handlers...)...)
			})
		}
	}

	// The daemon is ready: startedAt is that moment, which the state serves as `daemon.startedAt`
	// and which `legion state` measures a consumer's stall before its first message from (serve).
	// A daemon with the workflow recorded its boot before its first fact (workflowRuntime.recordBoot),
	// whose row keeps the moment it was written, and run takes that row over here for the stamp at
	// its own stop (takeBoot); one without the workflow records its boot here, at startedAt.
	startedAt := time.Now().UTC()
	var bootID int64
	if workflow != nil {
		bootID = workflow.takeBoot()
	} else {
		if bootID, err = st.RecordBoot(boot, cfg.Project, startedAt); err != nil {
			s.stop()
			listener.Close()
			st.Close()
			return err
		}
		// The boot is named on the hold's session, as a daemon with the workflow names its boot once
		// it recorded it, so a second daemon of the project is refused naming it.
		hold.nameBoot(ctx, bootID)
	}
	if wakePacer != nil {
		wakePacer.SetBoot(bootID)
	}
	// From here every way the daemon ends halts supervision before anything waits: the signal, at
	// once, serve's end, or a start that failed. The signal also ends the boot's own steps: those on
	// starting, and the settle's, which run on ctx. starting carries the boot's hold mark, as
	// bootBudget does, and no deadline, since each dependency call of supervision's start has a
	// bound of its own (plan.claimCall), and its orphan reconciliation too
	// (bootOrphanReconcileBound). Supervision's start, the settle and serve run on a goroutine of
	// their own, so run waits for them only until the stop's budget runs out (awaitStop), and then
	// stamps the boot whatever is still running.
	starting, endStarting := context.WithCancel(pg.Track(context.WithoutCancel(ctx), pg.ClassBoot))
	defer endStarting()
	halting := context.AfterFunc(ctx, func() {
		s.halt(context.Cause(ctx))
		endStarting()
	})
	defer halting()
	failed := make(chan error, 1)
	lived := make(chan error, 1)
	// The settle's four steps (the restore of the held catch-ups, the replay of unapplied launch
	// rows, replayLaunches, the replay of terminal facts, replayTerminal, and the recovery of the
	// late counts, recoverLateCounts) run on ctx, each on a bound of its own: starting carries no
	// deadline, and each fails the boot. The restore, replayLaunches and replayTerminal are bounded
	// as each read and fact of a replay is: each waits at most replayAcquire for a connection of the
	// pool, and each transaction it opens runs at most bootTimeout from the moment it holds one
	// (pg.BoundAfterAcquire; the restore's is a test's bootCall where one is set,
	// plan.heldCatchUpsRestore). Each replay takes that bound per read and per fact, since one
	// budget would end it on the number of facts no daemon applied. recoverLateCounts runs one
	// transaction on context.WithTimeout(ctx, bootTimeout), which counts its budget from before the
	// wait for a connection. All four are boot steps run one after another on start's goroutine
	// after the claims' restore, so they share one hold mark (a sequential flow).
	var settle func() error
	if workflow != nil {
		settle = func() error {
			settling := pg.Track(ctx, pg.ClassBoot)
			restoring, cancelRestoring := plan.heldCatchUpsRestore(settling)
			err := workflow.catchUps.restore(restoring, workflow.records, cfg.Project)
			cancelRestoring()
			if err != nil {
				return err
			}
			if err := workflow.replayLaunches(settling, programbound.Of(&bootTimeout)); err != nil {
				return err
			}
			if err := workflow.replayTerminal(settling, s.claims, programbound.Of(&bootTimeout)); err != nil {
				return err
			}
			return workflow.recoverLateCounts(settling, programbound.Of(&bootTimeout))
		}
	}
	go func() {
		err := s.start(starting, settle)
		switch {
		case ctx.Err() != nil:
			// The signal came while the daemon booted, and cut its own steps short or would have: the
			// daemon is stopping, not failing to start, and it never started.
			log.Info("legion daemon stopped its boot short", "project", cfg.Project, "boot", bootID, "error", err)
			err = nil
			listener.Close()
		case err == nil:
			log.Info("legion daemon started",
				"project", cfg.Project,
				"address", listener.Addr().String(),
				"workerStream", s.stream.Addr(),
				"profiler", profilerAddr,
				"runtime", cfg.Runtime.Name,
				"admissionCap", cfg.AdmissionCap,
				"migrationsApplied", applied,
				"claims", s.supervisor.count(),
				"boot", bootID,
			)
			if workflow != nil {
				log.Info("legion workflow boot stage", "stage", "api")
			}
			err = serve(ctx, cfg, st, startedAt, bootID, listener, s, plan, workflow)
		default:
			failed <- err
			s.halt(err)
			listener.Close()
		}
		// The mark's lane stops first: supervision's stop has no bound (stopGatewayClassMarks).
		workflow.stopGatewayClassMarks()
		s.stop()
		workflow.stop()
		lived <- err
	}()
	liveErr := s.awaitStop(lived, failed, bootID)
	// awaitStop can return through its deadline arm while the goroutine above is still inside
	// supervision.stop, whose wait is unbounded (stop's own comment), so the connection the stop
	// asked workflowRuntime.stop to close is still open when run returns, and the daemon dials
	// under natsauth.ReconnectForever, which never gives a connection up by itself. Only the
	// connection is closed here, not the whole of workflowRuntime.stop: that also closes the token
	// manager, whose Close waits for every running token_command with no bound
	// (internal/appauth/tokencommand.go, Manager.Close), while the daemon's stop contract is that
	// it returns at most stopBudget+natsCloseTimeout+stampTimeout+storeCloseTimeout+lockReleaseTimeout
	// (26 s) after its stop begins, inside a pod's 30 s grace. The close itself is bounded as well
	// (closeWorkflowNATS), because nats.Conn.Close flushes the connection's outbound buffer under
	// its own lock with the default minute's write deadline, which a server that has stopped
	// reading would otherwise hold the stop in, long past that contract. The close is harmless
	// when the goroutine later reaches workflowRuntime.stop, because closing the connection is
	// idempotent. The goroutine may not yet have reached its own stop of the mark's lane (it is
	// still in s.start, serve or s.halt), or be inside it, so the lane is stopped here too, beside
	// the close and within its bound (closeWorkflowConnections), before the store closes; where the
	// goroutine's stop is under way, this one waits for it within the same bound (the lane's stop
	// runs once).
	closeWorkflowConnections(workflow, log)

	stopErr := stampBoot(ctx, st, bootID)
	closeStore(st, log)
	log.Info("legion daemon stopped", "project", cfg.Project, "boot", bootID)

	return errors.Join(liveErr, stopErr)
}

// cloneCredentialFixUpBound is the deadline of the boot's clone credential fix-up
// (reconfigureCloneCredential), which is the fix-up's own: run makes the boot's budget for the
// steps after it once it returns, so no other step of the boot shares what it spent. Under a pane
// user the fix-up is one act in that user's helper, which a pane can stop with SIGSTOP or hold on
// a clone it owns — git blocked on a FIFO that a `.git/config` includes — and the boot goes on
// past its failure, so this bound, and the end of a helper that does not stop after it
// (paneuser.Switch), is what such a pane costs each boot. Two minutes, rather than the
// configure-credential op's ten (paneuser.Bounds): the real helper fixed two clones in 1.34 s
// through sudo, so two minutes holds well over a hundred clones, one per repository, and a clone
// the fix-up did not reach keeps the helper it had until its repository's next provision writes
// it again (workspace.Provision), which a boot that waited longer would buy little against. With
// no pane user it bounds the same fix-up in the daemon's own process, whose failure stops the
// boot. It is a variable registered with programbound, so a test that reads the fix-up's end
// sets a short one of its own.
var cloneCredentialFixUpBound = 2 * time.Minute

func init() {
	programbound.Register(&cloneCredentialFixUpBound)
}
