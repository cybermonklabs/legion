// Package daemon runs one legion: it opens the store its configuration names, brings the schema
// forward, records the boot, supervises every role claim — the worker stream the shims dial, the
// runtime their processes run under, one machine per claim — serves the API, and stops in the
// order the durable record needs.
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/tlstimeout"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	// caller's context the stop or the drain's end cancels waits at most store.CommitSettleBound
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
// boot's budget sets a short one of its own.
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

// overrides are the parts of a daemon a test replaces, and what `legion start` hands it: the
// listener it inherited and the build's release; the zero value is the real daemon binding its own
// address and naming no release.
type overrides struct {
	// runtime builds the runtime over the worker stream in place of the configured one; nil is the
	// configured runtime.
	runtime runtimeFactory
	// clock is the machines' time; nil is the wall clock.
	clock supervise.Clock
	// noWakeJitter, when true, builds the wake limiter with no jitter (wakepace.New with nil), so
	// every paced release falls an exact interval after the one before it and
	// wakepace.Limiter.Pace counts each turn as one interval; false, in production, keeps the
	// limiter's random draw. It is a test seam for the booted tests that hold the daemon to a fixed
	// rate.
	noWakeJitter bool
	// getenv is the environment the OMP invocation is resolved against; nil is the process's.
	getenv func(string) string
	// environ is the environment provider keys are resolved under (`secrets get`) and the NATS
	// nkey seed is read from when the configuration names no file; nil is the process's.
	environ []string
	// orphanSweep is how often orphans are reconciled; zero is orphanSweepInterval.
	orphanSweep time.Duration
	// outboxSweep is how often the outbox sweeps its lanes (outbox.sweepEvery, which attach hands
	// it); zero is outboxLease.
	outboxSweep time.Duration
	// controllerRetry is the first wait before a failed daemon-launched controller is retried; zero
	// is controllerRetryFirst.
	controllerRetry time.Duration
	// stopBudget is how long the daemon's stop waits for its own work once it begins; zero is
	// stopBudget.
	stopBudget time.Duration
	// controllerFirstWake is how soon after the workflow runtime starts it applies its first
	// controller tick (workflowRuntime.controllerFirstWake); zero is firstControllerTick.
	controllerFirstWake time.Duration
	// controllerTicks, when not nil, is the moments the workflow runtime applies a controller tick
	// at, in place of its first wake and its interval's ticker (workflowRuntime.tickController): a
	// whole-daemon test sends one to run one real tick when it chooses, and none runs otherwise.
	// nil, in production, is the timers.
	controllerTicks <-chan time.Time
	// keptSweepTicks, when not nil, is the moments the intake's deletion pass of kept facts runs at
	// (intake.ConsumerSpec.KeptSweepTicks), one pass per moment and none else, in place of its
	// minute's ticker: a whole-daemon test sends one to run a pass on the daemon's clock (clock).
	// nil, in production, is the ticker.
	keptSweepTicks <-chan time.Time
	// idleTick is how often the daemon decides every pod of its project and fires the backstops
	// that came due (workflowRuntime.idleTick, both ticks); zero is the production minute. A test
	// of release and wake shortens it, so it waits out its own period rather than the daemon's.
	idleTick time.Duration
	// mergeStateRetry is how long the merge-state ladder, the merge-queue read and the second read
	// of a conflicting head wait between two reads of GitHub, and the unit the reads after a
	// ladder wait in (workflowRuntime.mergeStateRetry, read through mergeStateWait); zero is the
	// production mergeStateLadderWait. A whole-daemon test of those reads shortens it, so it waits
	// out its own wait rather than half a minute a read.
	mergeStateRetry time.Duration
	// catchUpRetry is the wait between two reads of one root the boot's catch-up makes after
	// Dispatch refused it with an error it may stop giving (workflowRuntime.catchUpRetryDelay);
	// zero is the production catchUpRetryDelay. A whole-daemon test whose Dispatch stand-in refuses
	// the catch-up's reads shortens it, so each of its boots does not wait out two seconds a read.
	catchUpRetry time.Duration
	// catchUpRootTimeout bounds each attempt of a boot catch-up of one root, or of one page of an
	// issue's event log the catch-up of check states reads (workflowRuntime.catchUpRootTimeout);
	// zero is the production bootTimeout. A whole-daemon test whose Dispatch stand-in holds such a
	// read until its deadline passes, as a page Dispatch does not serve in time, shortens it, so
	// each hold costs its boot seconds rather than bootTimeout's 30 s.
	catchUpRootTimeout time.Duration
	// catchUpAttemptBound bounds one boot catch-up attempt; zero is the production
	// catchUpAttemptBound. A whole-daemon test shortens it to observe the readiness retry without
	// waiting an hour.
	catchUpAttemptBound time.Duration
	// admissionReconcileBound bounds the boot's admission reconcile; zero is the production
	// admissionReconcileBound. A whole-daemon test shortens it to observe a PostgreSQL deadline
	// refusal without waiting five minutes.
	admissionReconcileBound time.Duration
	// appCalls are the bounds of the start's App calls (appCallBounds): their attempt, the retry
	// between attempts that failed transiently, the rate-limit policy, and the clock every wait of
	// theirs reads and waits on; nil is productionAppCalls. A test of the boot's App calls shortens
	// them, or puts their waits on a clock of its own, for the daemons it boots alone, so it runs
	// beside every other test.
	appCalls *appCallBounds
	// entrySweep is how often the daemon converges the phase entries with no fact arriving
	// (workflowRuntime.entrySweep); zero is the production minute, entrySweepInterval. A test of
	// the sweep shortens it, so it waits out its own period rather than the daemon's.
	entrySweep time.Duration
	// owedRest is the floor of the rest the daemon's owed admission pass keeps after the last pass
	// (workflowRuntime.owedRest); zero is the production owedPassRest. The tests' boots lower it
	// (startDaemonLoggingFor), so a fact's owed pass runs within milliseconds of the last pass
	// rather than two seconds of the wall clock after it.
	owedRest time.Duration
	// owedPasses is a test's read of the workflow runtime's owed-pass timer, called once after
	// openWorkflow creates it and before the runtime runs. nil, in production, reads nothing.
	owedPasses func(*owedPassTimer)
	// gate stands in for the plugin gate when runtime is replaced: nil is none, since a replaced
	// runtime launches no Oh My Pi to gate. With the tmux runtime, the gate is always the real one.
	gate func(ctx context.Context) error
	// probe stands in for the worker image probe when runtime is replaced under kubernetes: nil is
	// none. With the Agent Sandbox runtime, the probe is always the real one.
	probe func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error)
	// storeOpenRetry is the policy of the boot's attempts to open the store; nil is the production
	// storeOpenRetry. A test of the ten attempts shortens the waits between them to milliseconds.
	storeOpenRetry *bootprobe.Retry
	// storeTracer sees each statement the boot's store sends (store.OpenTraced); nil is none, as in
	// production. A test that holds the daemon to the claims reads it makes sets it.
	storeTracer pgx.QueryTracer
	// projectLockWait is the policy of the boot's tries of its project's hold
	// (takeProjectHold); nil is the production projectLockWait. A test of a refusal gives it a
	// try or two, milliseconds apart, so it waits out none of the production 92 s.
	projectLockWait *bootprobe.Retry
	// projectLockCheck is how often the daemon checks its project's hold (projectHold.watch);
	// zero is the production projectLockCheck. The hold's idle bound stays projectIdleBound
	// whatever it is.
	projectLockCheck time.Duration
	// exitProcess ends the process when a check finds another daemon holding the project
	// (projectHold.check), with code and that daemon's application_name; nil, in production, is
	// os.Exit(code). A test reads the call in its place.
	exitProcess func(code int, holder string)
	// holdStep is told each step of the stop around the project's hold, on the goroutine that runs
	// it: "stop" once the stop has begun and the hold's check has stopped, before the drain
	// (supervision.halt), and "release" just before the hold is let go, last of all
	// (projectHold.release). nil, in production, tells no one. A step waits for it to return.
	holdStep func(step string)
	// workflowTokens replaces the GitHub App token manager in a workflow integration test. The
	// production daemon always mints through appauth.New.
	workflowTokens appauth.Source
	// githubAPI is the GitHub REST root a workflow integration test points the workflow at (its
	// required-checks reads and its issue branches' creates) and the Kubernetes runtime's read of
	// the shared public leak check at (sandboxRuntime); empty, in production, is
	// https://api.github.com.
	githubAPI string
	// listen takes the API listener for cfg's bind and port; nil binds them with net.Listen. Run's
	// serves the socket `legion start` inherited from LEGION_LISTEN_FD (handed); a test's hands
	// over a listener it holds.
	listen func(network, address string) (net.Listener, error)
	// release is the build `legion start` names this daemon by (cmd/legion's release, else its
	// revision): what the daemon's Dispatch client names itself with (dispatch.Release). Empty, in a
	// test, names none, which the client sends as `legion-daemon/(devel)`.
	release string
	// paneLegion is the legion executable a tmux daemon's boot hands workerbin.Install, which every
	// script of the panes' launcher directory execs: bin/legion, bin/gh, bin/git and bin/jj. Empty,
	// in production, is this process's own executable. A test whose panes run these scripts (a live
	// proof over localRuntime, through its daemonOverrides) names the legion it built
	// (buildProofLegion).
	paneLegion string
	// paneUser stands in for the steps readTmux asks this host about the pane user through
	// (paneUserHost); nil, in production, is thisHost. A test host has one user, and
	// paneuser.Lookup refuses the daemon's own and every name it has no account for, so a test
	// whose boot must write what it writes under a pane user names an account of its own in
	// runtime.tmux.pane_user, as an operator names one, and stands in here for that account's
	// lookup, the sudo, the daemon's membership of its group — the account's group is the test
	// process's, since a process may give a file away only to a group it is itself in — and the
	// build of the pane user whole, with a switch standing in for the helper.
	paneUser *paneUserHost
	// streamListen takes the worker stream's listener for the address the stream binds
	// (stream.Options.Listen); nil, in production, binds it. A test whose two daemons must listen
	// on one worker_stream_port hands over a socket it holds across both, so the port is never free
	// between its pick and a bind (controllerSandboxRig, idleWakeRig).
	streamListen func(network, address string) (net.Listener, error)
	// fleetAlerts is set only by a test. It receives the loaded writer once per boot.
	// In production it is nil and does nothing.
	fleetAlerts func(*fleetalert.Writer)
	// strandedReported runs once the boot's report of the claims nothing will wake has finished,
	// whether it logged or not (reportStranded); nil, in production, is nothing. The report runs
	// beside the API, so a test that asserts on its line waits for this rather than for /healthz.
	strandedReported func()
	// beforeServingLatched runs once the goroutine that serves the API has begun and before the
	// daemon's readiness latch is set (serve, servingLatch), on a context that ends when serving
	// does, so a hook that waits never outlives the daemon's stop; nil, in production, is nothing.
	// It is the seam a test holds the daemon at the moment it serves HTTP and reports itself not
	// ready, which is what /readyz answers 503 for, and the signal the tests' startDaemonLogging
	// waits on to know the daemon serves, in place of polling /healthz against a clock.
	beforeServingLatched func(ctx context.Context)
	// pluginRelaunchable overrides whether a stale-plugin claim can be relaunched onto a plugin
	// (supervise.Deps.PluginRelaunchable), bypassing the configuration-derived default: nil keeps
	// that default, which a kubernetes-runtime test without a real cluster has no other way to
	// drive, since such a test configures no runtime.kubernetes.plugins and links no plugin pair.
	pluginRelaunchable *bool
	// checkLaunch stands in for the store's own CheckLaunch (supervise.Store), wrapping the real
	// store so every launch's recheck refuses first when this does, then asks the real store
	// (launchGatedStore, internal/daemon/launchgate.go): a test's way to refuse a relaunch the way
	// a reserved tree cleanup or a transient store error would, without a lifecycle this pod has
	// none of to reserve. nil, in production, is nothing: every launch reaches the real store's
	// own check.
	checkLaunch func(context.Context, supervise.Claim) error
	// holdOutbox answers whether the workflow's outbox leaves row unrun for now (outbox.hold):
	// the listed row is deferred before claim without acquiring a lease, and is checked again
	// when due. A test holds selected rows until it has done what it needs done before them,
	// and releases them by answering false. nil, in production, holds nothing.
	holdOutbox func(record.OutboxRow) bool
	// outboxLaneCount observes the granted permit count in whole-daemon tests.
	outboxLaneCount func(int)
	// beforeStartTask runs on a start row's lane once the start has asked the claim's machine to
	// bring the claim back and before it hands the claim the task the row carries (the outbox's
	// supervise, its start), naming the row and its payload, on a context that ends with the lane;
	// nil, in production, is nothing. An agent that registers between the two finds its claim
	// still holding an earlier task, and a test holds the hand-over here to put every run in that
	// order.
	beforeStartTask func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	// gateRegistrationRead is api.Options.GateRegistrationRead: told of each register_gate call
	// once its Dispatch reads are made and before its fact is applied, on the route's goroutine,
	// so a test can act on Dispatch between the two and release the call by returning. nil, in
	// production, tells no one.
	gateRegistrationRead func(ctx context.Context, issue string)
	// afterSignOffStatusWrite is api.Options.AfterSignOffStatusWrite: told of each sign_off once
	// its status write in Dispatch has landed and before its fact is applied, on the route's
	// goroutine, so a test can act while Dispatch shows the issue accepted and this daemon does not
	// record it so, and release the call by returning. nil, in production, tells no one.
	afterSignOffStatusWrite func(ctx context.Context, issue string)
	// beforeOutboxStatusWrite is the workflow's outbox's beforeStatusWrite: told of each Dispatch
	// status row, once the fact that queued it has committed and before the outbox executes it, on
	// the lane's goroutine, so a test can act while the daemon records a move that Dispatch may not
	// show yet, and release the row by returning. nil, in production, tells no one.
	beforeOutboxStatusWrite func(record.OutboxRow)
	// statusWriteRead is api.Options.StatusWriteRead: told of each status write of set_status,
	// release_children and rerun_child once the route holds the reading it writes at and before
	// the write goes to Dispatch, on the route's goroutine, so a test can act on Dispatch between
	// the two and release the write by returning. nil, in production, tells no one.
	statusWriteRead func(ctx context.Context, route, issue string)
	// dropConsumedEvent answers whether the workflow's handlers skip a fact the intake consumers
	// delivered (workflowRuntime.consumerHandlers): the event is acknowledged and recorded as
	// applied (processed_events), as every delivered event is, and nothing of the workflow acts
	// on it, so a test reads what the daemon does with an event it missed. nil, in production,
	// drops nothing.
	dropConsumedEvent func(intake.Fact) bool
	// failOutboxFinish answers whether the workflow's outbox's finish of row fails (outbox.finish):
	// an error is the finish's failure, as a finish whose transaction did not commit fails, so the
	// row is left leased and runs again once its lease lapses (outbox.settle); nil lets the finish
	// run. A test fails the finish of the row it names, once, to read what the row's run after it
	// does. nil, in production, fails nothing.
	failOutboxFinish func(record.OutboxRow) error
	// supervising hands a whole-daemon test the supervisor run built and a function that applies
	// one fact with the workflow's own handlers (intake.ApplyFact over the workflow's pool, as the
	// daemon's consumers, its API and its own passes apply each fact), once run has built both and
	// before any claim is restored (supervision.start). It is the seam the pause's tests post the
	// machines' events through and apply the listener's wakes, the CI settlements and the handoffs
	// through (pause_rig_test.go). A daemon with no workflow hands nothing. nil, in production, is
	// nothing.
	supervising func(sup *supervisor, apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error))
	// streamWaitBegan runs, naming the claim, once an agent's request has queued its mark on the
	// worker stream and begins to wait for the claim's machine to handle what the stream read
	// before it (supervision.awaitStreamWithin); nil, in production, is nothing. It is the seam a
	// test learns at that the request has reached that wait, which nothing outside the daemon can
	// read: the wait writes nothing and answers nothing until the machine lets it go or its bound
	// runs out.
	streamWaitBegan func(claim.Token)
	// beforeDecision runs on a claim's feed before its machine decides each event the feed took
	// (supervisor.add), naming the claim and the event, with no lock of the machine's held; nil, in
	// production, is nothing. It is the seam a test holds an event at while the stream has read it
	// and the machine has not decided it, with the machine free for every reader: a hold inside
	// the decision would hold the machine's lock, which an agent's request waits on at its grant
	// check (supervise.Machine.Claim).
	beforeDecision func(claim.Token, supervise.Event)
	// experimentSource is the random source admission and the workflow draw every `random`
	// experiment with: admission's draw of each tree and issue it records, and the workflow's of
	// each child it records (experiment.Draw). nil, in production, is experiment.CryptoSource; a
	// test that compares a run's draws with a seed's hands in a source of that seed. The API's draw
	// at an operator's spawn keeps its own: it draws only the tree-unit experiments, and an
	// experiment that sets how an issue is done draws for each issue (config's checkExperimentPlans).
	experimentSource func(uint64) (uint64, error)
	// totalsRead runs once each fact's read of its agents' totals has made its reads, before the
	// fact's transaction, on the fact's own goroutine (workflowRuntime.readTotals). It is given the
	// agents read and the reads that gave totals. nil, in production, is nothing. It is the seam a
	// test holds a fact at between its read and its transaction.
	totalsRead func(agents []claim.Token, reads workflow.FactReads)
	// totalsClock is the clock of each fact's reads of its agents' totals and its waits for their
	// final totals: it bounds them together at streamDrainBound and stamps when each answer came.
	// nil is clock, the machines' own. A test gives it a clock of its own, whose bound it fires.
	totalsClock supervise.Clock
	// beforeKeepFinal runs on the goroutine that keeps a launch's final totals, before its write
	// (supervision.keepFinal), given those totals; nil, in production, is nothing. It is the seam a
	// test holds that write at.
	beforeKeepFinal func(stream.FinalTotals)
	// finalsWaitBegan runs, naming the claims, once a fact begins to wait for writes of their final
	// totals (workflowRuntime.awaitKept); nil, in production, is nothing. It is the seam a test
	// learns at that the fact reached that wait.
	finalsWaitBegan func(agents []claim.Token)
	// taskConfirmedApplied runs once the fact that a role's agent took its work has been applied, on
	// that fact's own goroutine (workflowRuntime.taskConfirmed). It names the claim, the delivery
	// the turn confirmed ("" for a claim that held none), and the error the fact met, nil where it
	// applied. nil, in production, is nothing. The fact reads its agents' totals first, so it is the
	// seam a test waits on before it holds those reads.
	taskConfirmedApplied func(token claim.Token, delivery string, err error)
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
// hold mark (store.WithTransactionTracking), since the boot's steps run one after another on it: a
// step that asks the pool for a connection while one of its own transactions holds one is refused
// at that call (store.ErrNestedAcquire) rather than waiting out a boot that can no longer finish.
// Which context each step of the boot runs on, this budget or ctx, is said where run calls it.
func bootBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(store.WithTransactionTracking(context.WithoutCancel(ctx)), programbound.Of(&bootTimeout))
}

func run(ctx context.Context, cfg config.Config, log *slog.Logger, o overrides) error {
	ctx = pods.WithClaimRoles(ctx, pods.ClaimRolesOf(cfg.Deployment()))
	if log == nil {
		log = slog.Default()
	}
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
	settled, err := settleCredentials(ctx, cfg, plan.dispatchToken, plan.secrets["ENVOY_TOKEN"], o.release, func(name string) string {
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
	var st *store.Store
	var openFault *fault.Error
	err = bootprobe.Run(store.WithTransactionTracking(ctx), "Postgres store", openRetry, log,
		readinessAttempt(func(attempt context.Context) error {
			var err error
			st, err = store.OpenTraced(attempt, cfg.PostgresDSN, o.storeTracer)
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
	// own, since they run beside each other (store.ForConcurrentWorker).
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
	migrationCtx, cancelMigration := context.WithTimeout(store.WithTransactionTracking(ctx), migrationTimeout)
	applied, err := st.Migrate(migrationCtx)
	cancelMigration()
	if err != nil {
		st.Close()
		if ctx.Err() != nil {
			log.Info("legion daemon stopped during database migrations", "project", cfg.Project)
			return nil
		}
		return err
	}
	boot, cancelAfterMigration := context.WithTimeout(store.WithTransactionTracking(context.WithoutCancel(ctx)), remaining)
	defer cancelAfterMigration()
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
	// The workflow and supervision share the reader of the issue's plan roles and their Apps.
	planRole := planRoleOf(st)
	claimApps := roleApps(plan.deploymentApps, planRole)
	workflow, err := openWorkflow(ctx, cfg, st, plan.project, settled.dispatch, plan.hookPrompts, plan.repositories, plan.installed, log, o.workflowTokens, o.githubAPI, wakePacer, o.release, plan.clock.Now, o.experimentSource, o.appCalls, plan.paneActs)
	if err != nil {
		st.Close()
		// openWorkflow runs on ctx, so a stop ends whichever of its steps is under way: the Apps'
		// logins and key proof; the boot's record, which the stop rolls back, leaving no row; or,
		// after the record, the repository backfill and the publications and seeds it queues,
		// where the stop leaves the boot's row, which openWorkflow stamped as it returned
		// (stampRecordedBoot).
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
		// The git identity reads each role's App over the boot's one reader of a claim's App
		// (claimApps: plan.deploymentApps, and a role of an issue's plan by its type), set before
		// the plan lends it below: nothing asks it while openWorkflow runs.
		workflow.roleApps = claimApps
		plan.identity, plan.identityAs = workflow.identity, workflow.identityAs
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
		plan.enqueue, plan.enqueueOnce = workflow.enqueueOutbox, workflow.enqueueOutboxOnce
		plan.enqueueOnceWith, plan.leaveKeeps = workflow.enqueueOutboxOnceWith, workflow.engine.LeaveKeeps
		plan.ensureWorkspace = workflow.ensureWorkspace
		plan.prepareReview, plan.reviewHead = workflow.ensureReviewObjects, workflow.reviewHead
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
		plan.launchStarted = workflow.launchStarted
		plan.sessionLost, plan.sessionStoreFault = workflow.sessionLost, workflow.sessionStoreFault
		plan.startAtRefused = workflow.startAtRefused
		plan.branchStarted, plan.markBranchStarted = workflow.branchStarted, workflow.markBranchStarted
		plan.claimWriteRefused = workflow.claimWriteRefused
		// The run's boot event, and from it on the state event of every write the run makes. The
		// boot row is queued in a transaction of its own, which commits before either switch below
		// is on, so it takes the project's next state sequence before any state row this run
		// writes: supervision's restore, the boot probes' reconcile pass and every later issue,
		// slot, claim and admission write queue theirs after it, and openWorkflow above wrote none,
		// since nothing was on while it ran. A row an earlier run left unpublished holds a lower
		// sequence still, so the project's state lane publishes it first and the boot event follows
		// it with no gap. Both switches carry this run's id and wake the project's state lane once
		// a write that queued a row commits (publishRecordStates, publishClaimStates). Only a
		// daemon with a workflow runs the outbox that sends and deletes the rows, so a daemon with
		// none writes no boot row and turns nothing on. The event carries the schema version the
		// store records now that this boot's migrations ran (stateevent.Boot).
		schemaVersion, err := st.SchemaVersion(boot)
		if err != nil {
			workflow.stop()
			st.Close()
			return fmt.Errorf("read the schema version of the boot event: %w", err)
		}
		if err := workflow.queueStateBoot(boot, runID, api.SettingsOf(cfg), int64(schemaVersion)); err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		publishRecordStates(workflow, runID)
		workflow.stateRun = runID
		publishClaimStates(st, workflow, runID)
		log.Info("legion daemon state events on", "project", cfg.Project, "run", runID, "schemaVersion", schemaVersion)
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
		// stop transaction and its let-out stamp (openSupervision), and the boot loads its flag
		// before any claim is restored (supervision.start).
		pauses, err := newProjectPause(ctx, cfg, st, plan.project, workflow, plan.clock, log)
		if err != nil {
			workflow.stop()
			st.Close()
			return err
		}
		workflow.pauses = pauses
		// The Kubernetes runtime's repository cache sweep reads the pause's flag through the
		// holder its factory closed over (pauseFlag), filled here, before the runtime is built.
		if plan.pauseFlag != nil {
			plan.pauseFlag.bind(pauses.service.Paused)
		}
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
		workflow.renameAtBoot(store.WithTransactionTracking(ctx), s.runtime)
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
		probing := store.WithTransactionTracking(ctx)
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
			bound := o.admissionReconcileBound
			if bound == 0 {
				bound = admissionReconcileBound
			}
			err = bootprobe.Run(probing, "list Dispatch issues for admission", readinessRetry, log,
				readinessAttempt(workflow.reconcile, bound, dispatch.Unreachable))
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
		// every issue the workflow records that is not done and does not linger, after the issue's
		// cursor, a page at a time, and applies the check.state_changed events it finds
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
				return intake.ApplyFact(ctx, workflow.pool, source, eventID, fact, workflow.handlers...)
			})
		}
		// Both waited out whatever they waited out on ctx, which the boot budget does not bound:
		// what follows gets a budget of its own, as the App mint and the image probe's callers
		// already do, for supervision's start (starting).
		var cancelAfterReady context.CancelFunc
		boot, cancelAfterReady = bootBudget(ctx)
		defer cancelAfterReady()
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
	// From here every way the daemon ends halts supervision before anything waits: the signal, at
	// once, serve's end, or a start that failed. The signal also ends the boot's own steps: those on
	// starting, and the settle's, which run on ctx. Supervision's start, the settle and serve run on
	// a goroutine of their own, so run waits for them only until the stop's budget runs out
	// (awaitStop), and then stamps the boot whatever is still running.
	starting, endStarting := context.WithCancel(boot)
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
	// late counts, recoverLateCounts) run on ctx, each on a budget of its own, not on starting: the
	// steps of supervision's start before them can spend the whole of starting's budget. The
	// restore, replayLaunches and replayTerminal are bounded as each read and fact of a replay is:
	// each waits at most replayAcquire for a connection of the pool, and each transaction it opens
	// runs at most bootTimeout from the moment it holds one (store.BoundAfterAcquire). Each replay
	// takes that bound per read and per fact, since one budget would end it on the number of facts
	// no daemon applied. recoverLateCounts runs one transaction on context.WithTimeout(ctx,
	// bootTimeout), which counts its budget from before the wait for a connection. All four are boot
	// steps run one after another on start's goroutine after the claims' restore, so they share one
	// hold mark (a sequential flow).
	var settle func() error
	if workflow != nil {
		settle = func() error {
			settling := store.WithTransactionTracking(ctx)
			restoring, cancelRestoring := store.BoundAfterAcquire(settling, replayAcquire, programbound.Of(&bootTimeout))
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
	// idempotent.
	closeWorkflowNATS(workflow, log)

	stopErr := stampBoot(ctx, st, bootID)
	closeStore(st, log)
	log.Info("legion daemon stopped", "project", cfg.Project, "boot", bootID)

	return errors.Join(liveErr, stopErr)
}

// stampBoot stamps the end of the boot id (store.Store.StopBoot) on a context the shutdown did not
// cancel, within stampTimeout: run stamps its boot so at its own stop, and a boot with the
// workflow that returns between its record and its readiness stamps the one it recorded so
// (workflowRuntime.stampRecordedBoot). The stop cancelled store queries in flight, and a pooled
// connection one of them ran on can still carry the read deadline that cancellation set, which
// failed the stamp with `stop boot N: timeout: read tcp …: i/o timeout` (a socket deadline, not
// the stamp's context). The stamp runs on a connection opened after the reset.
func stampBoot(ctx context.Context, st *store.Store, id int64) error {
	st.Pool().Reset()
	stamp, cancel := context.WithTimeout(context.WithoutCancel(ctx), stampTimeout)
	defer cancel()
	return st.StopBoot(stamp, id, time.Now().UTC())
}

// queueStateBoot queues the boot event of run (record.StateBoot) in a transaction of its own
// (enqueueOutbox): the settings the state route serves (api.SettingsOf), and schemaVersion
// (stateevent.Boot says what it is and why a reader compares it). The row carries the bare Dispatch
// project key in its issue column, as every state row does, so it runs on the project's one state
// lane (record.LaneState), and it takes the lane's next sequence when the transaction commits. run
// calls it before it turns the state events on, so that sequence is below every one the run's other
// state rows take. The key is the project's own, so enqueueOutbox always writes the row
// (claim.KeyOfProject).
func (w *workflowRuntime) queueStateBoot(ctx context.Context, run string, settings api.Settings, schemaVersion int64) error {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encode the settings of the boot event of %s: %w", w.dispatchProject, err)
	}
	if _, err := w.enqueueOutbox(ctx, w.dispatchProject, record.StateBoot{
		Project: w.dispatchProject, Run: run, Settings: encoded, SchemaVersion: schemaVersion,
	}); err != nil {
		return fmt.Errorf("queue the boot event of %s: %w", w.dispatchProject, err)
	}
	return nil
}

// publishRecordStates turns the state events of the issue and slot writes and of the admission
// block on (record.Postgres.PublishState) for run, the id of this daemon run, in the record store
// the workflow's records are built over (workflowRuntime.recordStore), whose switch the admission
// pass reads as well (record.Store.StatePublished). The store tells each write that queued a state
// row, and the project's state lane is woken once that write's transaction commits
// (projectRecords.wakeOnCommit), as publishClaimStates routes the claim writes' wake: every state
// row of the project names the lane by the bare project key in its issue column, which an issue
// or a slot write does not name.
func publishRecordStates(workflow *workflowRuntime, run string) {
	lane := projectRecords{project: workflow.dispatchProject, wake: workflow.wakeOutbox, log: workflow.log}
	workflow.recordStore.PublishState(run, func(ctx context.Context) { lane.wakeOnCommit(ctx, lane.stateLane()) })
}

// publishClaimStates turns the state events of the claim writes on (store.Store.PublishState) for
// run, the id of this daemon run, under the workflow's Dispatch project, through the record store's
// queue of a state change (record.Postgres.EnqueueStateChange), which checks and inserts each claim
// write's change as it does the changes of the issue and slot writes. Their wake is routed as the
// role-holder publication's is, not through the record store's call (publishRecordStates): once a
// claim write that queued a state row commits, the store tells it, and the project's state lane is
// woken (workflowRuntime.wakeOutbox), which every state row of the project names by the bare
// project key in its issue column. Only a daemon with a workflow calls it (run says why), and it is
// called before supervision restores a claim, as PublishRoleHolders is, so that no claim write of
// the boot goes without its event.
func publishClaimStates(st *store.Store, workflow *workflowRuntime, run string) {
	st.PublishState(workflow.dispatchProject, run, workflow.recordStore.EnqueueStateChange, func() {
		workflow.wakeOutbox(workflow.dispatchProject, record.OutboxKindStateChange)
	})
}

// awaitStop waits, once the stop has begun (stopping), for the daemon's own work to end and report
// on lived, until the stop's budget runs out (stopBy). Then it logs each claim still deciding and
// leaves it to the next boot; a start that failed, reported on failed before the stop began, is
// returned either way.
func (s *supervision) awaitStop(lived, failed <-chan error, bootID int64) error {
	<-s.stopping.Done()
	deadline := time.NewTimer(time.Until(s.stopBy))
	defer deadline.Stop()
	select {
	case err := <-lived:
		return err
	case <-deadline.C:
	}
	s.log.Warn("legion daemon stopped waiting for its work", "project", s.cfg.Project, "boot", bootID,
		"after", s.plan.stopBudget.String(), "deciding", s.supervisor.inDecision())
	select {
	case err := <-failed:
		return err
	default:
		return nil
	}
}

// closeWorkflowNATS closes the workflow's Envoy NATS connection and nothing else
// (workflowRuntime.closeNATS), waiting for it up to natsCloseTimeout: nats.Conn.Close flushes the
// outbound buffer under the connection's own lock, with a write deadline of a minute by default,
// which the stop has no room for (natsCloseTimeout). It is safe on a nil workflow, as
// workflowRuntime.closeNATS is.
func closeWorkflowNATS(workflow *workflowRuntime, log *slog.Logger) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		workflow.closeNATS()
	}()
	timer := time.NewTimer(natsCloseTimeout)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		log.Warn("legion daemon stopped waiting for its NATS connection to close", "after", natsCloseTimeout.String())
	}
}

// closeStore closes the store, waiting for it up to storeCloseTimeout: the pool's close waits for
// every connection a query holds, and a query the stop stopped waiting for may be waiting on
// Postgres.
func closeStore(st *store.Store, log *slog.Logger) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		st.Close()
	}()
	timer := time.NewTimer(storeCloseTimeout)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		log.Warn("legion daemon stopped waiting for its store to close", "after", storeCloseTimeout.String())
	}
}

// credentials are what the daemon's own calls present, which boot settles once, before anything
// opens (settleCredentials).
type credentials struct {
	// dispatch is the transport every Dispatch call goes through (dispatchCredential); nil
	// without dispatch_url.
	dispatch http.RoundTripper
	// listener is what every call to the Envoy listener presents (listenerCredentialOf).
	listener listenerCredential
}

// settleCredentials settles, at boot and before anything opens (run), the credentials the daemon's
// own calls present: the transport every Dispatch call goes through (dispatchCredential), and what
// every call to the Envoy listener presents (listenerCredentialOf). dispatchToken is the bearer
// dispatch_token_file names and envoyToken the one envoy_token_file names, each "" where the
// configuration names none (readBoot); release is the build the daemon runs, which its Dispatch
// client names (dispatchCredential).
//
// Where either presents the daemon's own broker token — under dispatch_token_broker, or under
// runtime: kubernetes with no envoy_token_file (config.Config.ListenerPresentsBrokerToken) — the
// daemon's own pod identity is traded at the secrets broker once (tradeBrokerCredential), and that
// one client serves both: one key, one token of the session legion-daemon:<PROJECT> and one renewal
// loop, whichever of the two needs it. The renewal starts only once every check here has passed,
// so a boot that refuses leaves none running. These reads and the first trade are boot's alone,
// never `legion config check`'s (readBoot).
func settleCredentials(ctx context.Context, cfg config.Config, dispatchToken, envoyToken, release string, getenv func(string) string, log *slog.Logger) (credentials, error) {
	brokerClient, held, err := tradeBrokerCredential(ctx, cfg, getenv, log)
	if err != nil {
		return credentials{}, err
	}
	dispatchTransport, err := dispatchCredential(ctx, cfg, dispatchToken, release, brokerClient, log)
	if err != nil {
		return credentials{}, err
	}
	listener, err := listenerCredentialOf(ctx, cfg, envoyToken, brokerClient, log)
	if err != nil {
		return credentials{}, err
	}
	settled := credentials{dispatch: dispatchTransport, listener: listener}
	if brokerClient != nil {
		go renewBrokerCredential(ctx, brokerClient, held, dispatch.DaemonSession(cfg.Project), log)
	}
	return settled, nil
}

// brokerReason names what makes the daemon trade its own pod identity at the secrets broker, the
// words each refusal of that trade opens with: dispatch_token_broker, a listener credential with
// no bearer, or both; "" where nothing does, and the daemon trades nothing.
func brokerReason(cfg config.Config) string {
	var reasons []string
	if cfg.DispatchTokenBroker {
		reasons = append(reasons, "dispatch_token_broker is set")
	}
	if cfg.ListenerPresentsBrokerToken() {
		reasons = append(reasons, "envoy_token_file is unset beside runtime.kubernetes.agent_secrets.exchange_audience")
	}
	return strings.Join(reasons, " and ")
}

// brokerCredentialProbe names the first trade of the daemon's broker credential to the boot gate,
// whose log names it while it waits a broker out (tradeBrokerCredential).
const brokerCredentialProbe = "daemon's broker credential trade"

// tradeBrokerCredential is the broker client of the daemon's own pod identity (daemonBrokerClient)
// and the token its first trade got, where the daemon presents its broker token anywhere
// (brokerReason), and nil, nil, nil otherwise. The first trade runs at the boot gate's pacing
// (readinessRetry): a refusal no retry cures (cipherclient.RefusedError.Permanent) refuses the boot
// in the broker's words, and any other failure is logged and tried again. After boot, a failed
// trade is a failed call that sent nothing: a Dispatch call's dispatch.TransientError, which the
// outbox waits out as it waits out a Dispatch outage, and a listener call's error, which each of
// the listener's callers already reads as a listener it could not reach.
func tradeBrokerCredential(ctx context.Context, cfg config.Config, getenv func(string) string, log *slog.Logger) (*cipherclient.Client, *cipherclient.Token, error) {
	why := brokerReason(cfg)
	if why == "" {
		return nil, nil, nil
	}
	client, broker, err := daemonBrokerClient(cfg, why, getenv, log)
	if err != nil {
		return nil, nil, err
	}
	var held *cipherclient.Token
	err = bootprobe.Run(ctx, brokerCredentialProbe, readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		held, err = client.Token(ctx)
		return err
	}, programbound.Of(&bootTimeout), tradeTransient))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded at %s: %w",
			why, dispatch.DaemonSession(cfg.Project), broker, err)
	}
	return client, held, nil
}

// dispatchCredentialLine is the boot's one line naming the credential the daemon's Dispatch client
// presents (dispatchCredential): credential=broker and the session its token names, or
// credential=file and the file, beside transitionFile where the configuration names one. It names
// no token.
const dispatchCredentialLine = "legion daemon's Dispatch credential"

// dispatchCredential is the transport every Dispatch call of the daemon's goes through, as
// openWorkflow's client sends: without dispatch_url there is none, and it logs nothing.
//
// Without dispatch_token_broker the transport presents dispatchToken, the bearer
// dispatch_token_file names (readBoot), as the client always has (dispatch.BearerTransport). With
// it, it presents brokerClient's token, the daemon's own pod identity traded at the secrets broker
// for a token of the session legion-daemon:<PROJECT> (dispatch.DaemonSession; tradeBrokerCredential),
// as `Authorization: DPoP` beside a proof of the request's own URL (cipherclient.NewTokenTransport),
// renewed ahead of its expiry off the request path (renewBrokerCredential). Dispatch's reading of
// that token, GET /api/v1/whoami, waited out as the boot waits out a Dispatch that does not answer
// (dispatch.Unreachable), must name the daemon's session, its project and a person
// (checkDaemonCaller).
//
// release is the build the whoami's client names itself by (dispatch.Release), as openWorkflow's
// client does; empty names none.
//
// The transition token dispatch_token_transition_file holds (sandbox.DispatchCredential.Transition)
// is never this credential: it is the sandbox runtime's alone, for a launch into a pod built before
// the setting.
func dispatchCredential(ctx context.Context, cfg config.Config, dispatchToken, release string, brokerClient *cipherclient.Client, log *slog.Logger) (http.RoundTripper, error) {
	switch {
	case cfg.DispatchURL == "":
		return nil, nil
	case !cfg.DispatchTokenBroker:
		log.Info(dispatchCredentialLine, "credential", "file", "file", cfg.DispatchTokenFile)
		return dispatch.BearerTransport(dispatchToken, http.DefaultTransport), nil
	}
	transport := cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)
	daemonDispatch := daemonDispatchClient(cfg, transport, release, log)
	var caller dispatch.Caller
	err := bootprobe.Run(ctx, "Dispatch whoami of the daemon's credential", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		var err error
		caller, err = daemonDispatch.Whoami(ctx)
		return err
	}, programbound.Of(&bootTimeout), dispatch.Unreachable))
	if err != nil {
		return nil, err
	}
	if err := checkDaemonCaller(caller, cfg.Project); err != nil {
		return nil, err
	}
	attrs := []any{"credential", "broker", "session", dispatch.DaemonSession(cfg.Project)}
	if cfg.DispatchTokenTransitionFile != "" {
		attrs = append(attrs, "transitionFile", cfg.DispatchTokenTransitionFile)
	}
	log.Info(dispatchCredentialLine, attrs...)
	return transport, nil
}

// daemonDispatchClient is the daemon's Dispatch client of cfg, whose every request goes through
// transport (dispatchCredential). Under dispatch_token_broker every write names the session the
// daemon's broker token proves, legion-daemon:<its own project> (dispatch.WritesAs). Dispatch
// refuses a write whose actor names another session (403 ACTOR_SESSION_MISMATCH), and the daemon
// writes the issues of other projects too, when it runs a claim on one (legion claims spawn). With
// the setting off the bearer proves no session, and each write names the session of the daemon of
// the issue's project (dispatch.DaemonSession), as it did before the setting. release is the build
// the daemon runs, which every request names in its User-Agent, and log is the daemon's logger,
// which the client logs to (dispatch.Logs): the line of each read of an issue's detail that a
// Dispatch not serving the issue's row read makes it read.
func daemonDispatchClient(cfg config.Config, transport http.RoundTripper, release string, log *slog.Logger) *dispatch.HTTPClient {
	options := []dispatch.Option{dispatch.Release(release), dispatch.Logs(log)}
	if cfg.DispatchTokenBroker {
		options = append(options, dispatch.WritesAs(dispatch.DaemonSession(cfg.Project)))
	}
	return dispatch.New(cfg.DispatchURL, transport, options...)
}

// listenerCredentialLine is the boot's one line naming the daemon's broker token as the credential
// its calls to the Envoy listener present (listenerCredentialOf): credential=broker and the session
// the token names. It names no token. A daemon that presents the bearer, or none, logs nothing.
const listenerCredentialLine = "legion daemon's Envoy listener credential"

// listenerCredential is what every call of the daemon's to the Envoy listener presents: the
// outbox's publishes, the supervisor's role lookups and clean stops, and the controller sweep's
// probe (listenerCredentialOf).
type listenerCredential struct {
	// bearer is the token envoy_token_file holds, sent as `Authorization: Bearer`; "" sends none.
	bearer string
	// transport, when set, presents the daemon's own broker token on each request in its place.
	transport http.RoundTripper
}

// listenerCredentialOf is cfg's listener credential: the bearer envoyToken, which envoy_token_file
// holds, or "" where the file names none;
// or, under runtime: kubernetes with no envoy_token_file (config.Config.ListenerPresentsBrokerToken),
// brokerClient's token, the daemon's own pod identity traded for its session legion-daemon:<PROJECT>
// (tradeBrokerCredential), presented as `Authorization: DPoP` beside a proof of each request's URL
// (cipherclient.NewTokenTransport). The listener takes that token for a Legion daemon's own: it may
// make the clean stop of another session's registration, and its notices are not counted by the
// sender limit (packages/envoy/cmd/listener's daemonCaller).
//
// Under the broker the boot reads the project's controller role at the listener with that token
// first, at the boot gate's pacing (readinessRetry), and waits out a listener that does not
// answer, or answers 429, 502, 503 or 504 (listenerUnanswered), as it waits out Dispatch's whoami.
// The boot goes on only on an answer the listener gives behind its credential check: a holder, no
// holder (its 404 naming the role unclaimed), or a 500, which only its route handlers write (a
// role claim it cannot decode), and which the boot does not wait out, since asking again changes
// nothing until an operator mends that claim. Every other answer refuses the boot, naming
// envoy_url and ENVOY_PUBLIC_URL: a 401 or 403, which a listener that takes no broker token and
// has a bearer of its own, or one whose ENVOY_PUBLIC_URL is not envoy_url (the origin every proof
// names), gives every call (an open listener, which checks no credential, admits the lookup and
// is not caught here: docs/kubernetes.md); a
// redirect or a body that is not the listener's (a 404 it cannot read, say), which is a server at
// envoy_url that is not the listener; and every other status, a 408, a 501 or a 505 among them.
// Otherwise every listener call the daemon makes would fail for ever and no line would say why. A
// refusal of the secrets broker that no retry cures (tradeTransient), which the lookup's token
// transport answers when it trades again, as it does once the token in hand lapses while the boot
// waits, refuses the boot too, in the broker's words, as the first trade's refusal does
// (tradeBrokerCredential).
func listenerCredentialOf(ctx context.Context, cfg config.Config, envoyToken string, brokerClient *cipherclient.Client, log *slog.Logger) (listenerCredential, error) {
	if !cfg.ListenerPresentsBrokerToken() {
		return listenerCredential{bearer: envoyToken}, nil
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return listenerCredential{}, err
	}
	credential := listenerCredential{transport: cipherclient.NewTokenTransport(brokerClient, http.DefaultTransport)}
	lookup := credential.publisher(cfg.EnvoyURL).RoleHolder
	err = bootprobe.Run(ctx, "Envoy listener role lookup under the daemon's broker token", readinessRetry, log, readinessAttempt(func(ctx context.Context) error {
		_, _, err := lookup(ctx, string(claim.ControllerToken(project)))
		if refused := (*notify.RoleLookupRefused)(nil); errors.As(err, &refused) && refused.Status == listenerwire.FaultStatus {
			return nil
		}
		return err
	}, programbound.Of(&bootTimeout), listenerUnanswered))
	if err != nil {
		if !tradeTransient(err) {
			return listenerCredential{}, fmt.Errorf("%s: the daemon's broker credential, a token of the session %s, cannot be traded again for the boot's role lookup at the Envoy listener at envoy_url %s: %w",
				brokerReason(cfg), dispatch.DaemonSession(cfg.Project), cfg.EnvoyURL, err)
		}
		return listenerCredential{}, fmt.Errorf("envoy_token_file is unset, so the daemon presents its broker token to the Envoy listener at envoy_url %s, which does not answer it as the listener: %w; the listener must take broker tokens (ENVOY_AGENT_SECRETS_URL and the settings beside it), and envoy_url must be its ENVOY_PUBLIC_URL, the origin every proof names",
			cfg.EnvoyURL, err)
	}
	log.Info(listenerCredentialLine, "credential", "broker", "session", dispatch.DaemonSession(cfg.Project))
	return credential, nil
}

// listenerUnanswered is every failed role lookup the boot asks again: a listener that did not
// answer, or whose answer could not be read to its end, or that answered 429, 502, 503 or 504
// (notify.RoleLookupOutage): the listener's own 503 while its bus fails, a gateway's 502, 503 or
// 504 in front of a listener that is gone or not yet up, and the 429 of a limiter, or of the
// listener itself for a DPoP token presented too often (listenerwire.Outage). It asks again, too,
// where the lookup's token transport traded again and that trade failed in any way but a refusal
// no retry cures (tradeTransient), as the first trade does. Every other failure refuses the boot:
// a refusal (notify.RoleLookupRefused), which the listener gives however often it is asked; every
// other outage status, a 408, a 501, a 505, a 507, a 511 or any other 5xx but the listener's own
// 500, an answer the listener's credential check did not pass; and a refusal of the secrets broker
// that no retry cures, which the token transport answers inside the lookup's *url.Error.
func listenerUnanswered(err error) bool {
	var outage *notify.RoleLookupOutage
	if errors.As(err, &outage) {
		switch outage.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var refused *notify.RoleLookupRefused
	return !errors.As(err, &refused) && tradeTransient(err)
}

// publisher is the daemon's client of the Envoy listener at envoyURL, presenting c.
func (c listenerCredential) publisher(envoyURL string) *notify.HTTPPublisher {
	if c.transport != nil {
		return notify.NewWithTransport(envoyURL, c.transport)
	}
	return notify.New(envoyURL, c.bearer)
}

// renewBrokerCredential renews the daemon's broker token off the request path until ctx ends, so a
// Dispatch or listener call presents the token in hand while it is still good, without trading for
// the next one or waiting on that trade (cipherclient.NewTokenTransport). Boot has just traded for
// held, so the loop starts when held comes due for renewal (cipherclient.Client.RenewalAt) rather
// than trade again at once. The loop is the client's own (cipherclient.Client.Run): it trades
// RenewBefore ahead of each token's expiry, and waits out a broker that does not answer from 15 s
// doubling to 5 minutes. A refusal no retry cures ends it, logged once at Error; the transports then
// trade on the call that finds no token still good, as they would with no loop, and that call
// answers the refusal.
func renewBrokerCredential(ctx context.Context, client *cipherclient.Client, held *cipherclient.Token, session string, log *slog.Logger) {
	due := time.NewTimer(time.Until(client.RenewalAt(held)))
	defer due.Stop()
	select {
	case <-ctx.Done():
		return
	case <-due.C:
	}
	if err := client.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil }); err != nil {
		log.Error("legion daemon's broker credential renewal stopped", "session", session, "error", err)
	}
}

// daemonBrokerClient is the broker client of the daemon's own pod identity, and the broker it
// trades at: the identity getenv names as it does for every machine client of the broker
// (cipherclient.MachineIdentity), at the broker AGENT_SECRETS_URL names, proving
// cipherclient.MachineKey's key, under the daemon's session (dispatch.DaemonSession), and declining
// the launcher credential, since the daemon enrols nothing with this identity. A variable the
// identity needs and does not have is refused by name, after why, what makes the daemon trade
// (brokerReason): AGENT_SECRETS_MACHINE_IDENTITY, the variables the identity it names reads
// (MachineIdentity's own words), and AGENT_SECRETS_URL.
//
// Before it reads the identity it has every client cipherclient.HTTPClient makes in the process
// record each TLS handshake timeout it meets (RecordBrokerTLSTimeouts, tlsTimeouts): the client the
// trade sends over, and those MachineIdentity hands a pool or github-actions identity for its own
// exchange.
func daemonBrokerClient(cfg config.Config, why string, getenv func(string) string, log *slog.Logger) (*cipherclient.Client, cipheraddr.Address, error) {
	RecordBrokerTLSTimeouts(tlsTimeouts)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon trades its own pod identity for its broker credential: %w", why, err)
	}
	if identity == nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon's credential is its own pod identity traded at the secrets broker, and %s names none: a daemon pod sets it to %s, with %s naming its projected service-account token",
			why, cipherclient.IdentityVar, cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar)
	}
	broker := cipheraddr.New(strings.TrimSpace(getenv(cipherclient.BrokerURLVar)))
	if broker.Empty() {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s, so the daemon trades its own pod identity for its broker credential, and %s names no secrets broker to trade it at",
			why, cipherclient.BrokerURLVar)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s: the key the daemon's trade proves: %w", why, err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: dispatch.DaemonSession(cfg.Project),
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: log,
	})
	if err != nil {
		return nil, cipheraddr.Address{}, fmt.Errorf("%s: %w", why, err)
	}
	return client, broker, nil
}

// RecordBrokerTLSTimeouts has every client cipherclient.HTTPClient makes in this process from then
// on send over http.DefaultTransport with a record of each TLS handshake timeout it meets (r),
// which hands the call the transport's own error, so the call fails as it would without it
// (cipherclient.SetTransport). Those clients are a trade's at the secrets broker and the ones
// cipherclient.MachineIdentity hands its pool and github-actions identities for their exchanges,
// so a caller calls it before it reads its identity. Two of the three processes of legion that
// trade at the broker call it: the daemon, for its broker credential (daemonBrokerClient, with
// tlsTimeouts), and `legion controller start`, for its check of the controller's (cmd/legion's
// controllerDispatchBroker). The third, `legion reopened-report` on its `dispatch_token_broker`
// route (cmd/legion's reopenedReportBroker), keeps cipherclient's default and records none: the
// report writes nothing anywhere. Every other process of legion keeps that default too.
func RecordBrokerTLSTimeouts(r *tlstimeout.Recorder) {
	cipherclient.SetTransport(tlstimeout.Transport(http.DefaultTransport, r))
}

// tradeTransient is every failed trade but a refusal no retry cures
// (cipherclient.RefusedError.Permanent): a broker that did not answer or answered 5xx, a 408 or its
// 429, a DPoP refusal, a pod session it holds no registration for yet, and an identity this pod
// could not read yet, such as a projected token the kubelet has not written.
func tradeTransient(err error) bool {
	var refused *cipherclient.RefusedError
	return !(errors.As(err, &refused) && refused.Permanent())
}

// checkDaemonCaller refuses a broker token that is not the daemon's own, as GET /api/v1/whoami
// reads it. Dispatch refuses every write of a token whose session is not the daemon's (403
// ACTOR_SESSION_MISMATCH, every write of the daemon's naming its own session as the actor). The
// outbox reads a 401 and a 403 as an outage (dispatch.PermanentRefusal), so it would wait on each
// such write for ever. A token whose project is not the daemon's, and one that names no owner (an
// exchange entry that names a project names the person it acts for), are not the daemon's own
// either. Each of the three is a fault of the secrets broker's exchange entry for the daemon's own
// account, which the refusal names.
func checkDaemonCaller(caller dispatch.Caller, project string) error {
	session := dispatch.DaemonSession(project)
	const entry = "the deployment must fix the secrets broker's exchange entry for the daemon's own account (BROKER_EXCHANGE_ACCOUNTS)"
	switch {
	case caller.Session == nil || *caller.Session != session:
		return fmt.Errorf("GET /api/v1/whoami answers the session %s for the daemon's broker token, not %s, and Dispatch refuses every write the daemon makes as %s with it (403 ACTOR_SESSION_MISMATCH): %s so that it fixes the session %s",
			whoamiValue(caller.Session), session, session, entry, session)
	case caller.Project == nil || *caller.Project != project:
		return fmt.Errorf("GET /api/v1/whoami answers the project %s for the daemon's broker token, not %s: the token's project is not the daemon's, which is a fault of the exchange entry that gave it, and %s so that it names the project %s",
			whoamiValue(caller.Project), project, entry, project)
	case caller.Owner == nil:
		return fmt.Errorf("GET /api/v1/whoami answers the owner null for the daemon's broker token, which names the daemon's project, and an exchange entry that names a project names the person it acts for: %s so that it names the person the daemon acts for",
			entry)
	}
	return nil
}

// whoamiValue is a field of GET /api/v1/whoami's answer as a refusal quotes it: quoted, or null.
func whoamiValue(value *string) string {
	if value == nil {
		return "null"
	}
	return strconv.Quote(*value)
}

// plan is what the daemon resolved from its configuration before touching anything.
type plan struct {
	// identity is the role's App bot identity on an issue, whose plan can define the role, for
	// the owner whose installation holds the repository it works, from the workflow's token
	// source (workflowRuntime.identity, which maps the record's repository to the one GitHub
	// serves); nil without one.
	identity func(ctx context.Context, issue string, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	// identityAs is identity for a launch that resolved the App its role acts as already
	// (workflowRuntime.identityAs, specs.identity); nil without a workflow.
	identityAs func(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	// knownIdentity is the bot identity of an App that the workflow's token source already holds,
	// read with no mint (workflowRuntime.knownIdentity); nil without a workflow.
	knownIdentity func(app appauth.AppRole) (runtime.GitIdentity, bool)
	// repository is the repository an issue works and its default branch
	// (workflowRuntime.issueRepository: its record's, or, for an issue the workflow does not
	// record, the one Dispatch resolves it to, read at the first launch and kept while the issue
	// holds its workspace); nil without a workflow. It is the narrow half of the read below, for
	// the two consumers that want the repository and its branch alone: the runtime factory, whose
	// tmux runtime reads a pane's repository through it (claimRepository), and a claim's adopted
	// identity (adoptIdentity).
	repository func(ctx context.Context, issue string) (ghrepo.Repository, string, error)
	// launchRepository is what one read of an issue's record tells a launch of its claims
	// (workflowRuntime.issueLaunchRepository, which prepares a recorded issue's repository the
	// cache set does not hold): the repository it works, its default branch and what a
	// correction of its repository left on the record, which every launch from then on is told
	// beside the repository it works now (specs.repository); nil without a workflow, which
	// records no repository and corrects none.
	launchRepository func(ctx context.Context, issue string) (launchRepository, error)
	// recordedRepository is the repository the daemon's record holds for an issue now, and ""
	// for an issue no record holds (recordedRepositoryOf, over workflowRuntime.recordedIssue);
	// nil without a workflow, which records no issue's repository and so has nothing a pod could
	// disagree with. It is the whole of the record the update-round sweep needs to read a pod
	// built from the repository the issue has left (supervision.repositoryDrift, groupDrift) and
	// the idle rule's repository hold reads it through that same comparison
	// (supervision.podRepositoryDrifted). A function for the reason enqueue is one: threading
	// the workflow's record store into supervision to read one column would tie every claim
	// decision to the workflow. A nil field adds no reason, as an issue the record does not hold
	// adds none.
	recordedRepository func(ctx context.Context, issue string) (string, error)
	// ensureWorkspace provisions an issue's workspace on the daemon's host when a launch finds it
	// missing, not checked out, or still carrying a checkout marker (workflowRuntime.ensureWorkspace);
	// nil without a workflow.
	ensureWorkspace func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
	// prepareReview fills an issue workspace's shared object store with a tmux review role's
	// launch's two commits (workflowRuntime.ensureReviewObjects); nil without a workflow.
	prepareReview func(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error
	// reviewHead fences delivery and held messages to the head selected for the claim's run,
	// including the preliminary-review and no-run cases (workflowRuntime.recordedReviewPR);
	// nil without a workflow.
	reviewHead func(ctx context.Context, issue string, role claim.Role, token claim.Token) (string, error)
	// reviewCommits binds that same pull request's recorded head and the forge's base tip to one
	// launch of a review claim raised at raised (workflowRuntime.reviewCommits); nil without a
	// workflow.
	reviewCommits func(ctx context.Context, issue string, role claim.Role, token claim.Token, raised time.Time) (head, base string, err error)
	// roleFile is a repository's role file for a role at a branch, and controllerRoleFile the
	// controller's, from the project's default repository (workflowRuntime.roleFiles: the reads of
	// repositoryRoles), which every launch composes with Legion's role text as its mode says
	// (specs.repositoryRole). controllerRepository is the controller's file
	// as GitHub holds it, front matter included, with its repository's skills, which the
	// controller secret route answers `legion controller start` with
	// (api.Options.ControllerRepository), and controllerSkills the skills of its last read, which
	// the registration of the daemon's own controller answers (api.Options.ControllerSkills). All
	// nil without a workflow.
	roleFile             func(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error)
	controllerRoleFile   func(ctx context.Context) (prompts.RepositoryRole, error)
	controllerRepository func(ctx context.Context) (api.ControllerRepository, error)
	controllerSkills     func() []api.RepositorySkillFile
	// owner is the architect that owns a claim on an issue that is not its tree's root, read from
	// the claims the store records at each launch (workflowRuntime.owningArchitect), which the
	// launch's addressing names; nil without a workflow.
	owner func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
	// repositories is the repository state the workflow fills, empty until its preparations read
	// GitHub: the rename rule every gh bundle resolves a configured pair against
	// (repositories.servesRepository, appauth.GitHubCredential) and, under the Kubernetes runtime,
	// the rule a provisioning mint reads (sandboxRuntime, repositories.serving).
	repositories *repositories
	// installed is the record of the owner accounts each App was last read installed on, made here
	// rather than inside a runtime factory because more than one reader shares it: the boot's proof
	// of each App's key writes its own read first (proveAppKeys, appauth.Installed.RecordProof),
	// the credentials the factory builds write theirs at every bundle (appauth.GitHubCredential,
	// with the LeftOut record beside it), every launch's addressing reads its own App's owners out
	// of it (appOwners, daemon.RepositoriesClause), the boot's read until a bundle of the App is
	// built, and the drift check reads the bundles' reads alone (appauth.GitHubDirs). Never nil: a
	// daemon with no GitHub Apps proves no key and builds no bundle, so nothing is ever recorded
	// in it and its addressing names no owner.
	installed *appauth.Installed
	// left is the record of the gh bundle directories a mint could not fill (appauth.LeftOut),
	// made here beside installed, and not inside a runtime factory, for the same reason: more
	// than one reader shares it. The credentials the factory builds write it, and what a bundle
	// of an App really holds is the installed owners less what this record names
	// (appauth.GitHubDirs): the Kubernetes runtime's drift check reads that, and a launch's
	// addressing reads the same rule here (appOwners, appauth.AddressingDirs), so that it names no
	// owner the role's bundle holds no directory for. A record each factory made for itself
	// would be one the plan could not reach. The configured renames that rule also reads are the
	// repository state's own (repositories.renames, which is cfg.RepositoryRenames). Never nil,
	// as installed is not.
	left *appauth.LeftOut
	// deploymentApps is each role the deployment defines in its settings (`roles`) with the App
	// its github_app names (deploymentApps(cfg.Roles)). It is the one map every reader of a
	// role's App takes, beside a role of an issue's plan (run's claimApps, roleApps): handed to
	// each runtime's bundle source (appauth.GitHubBundles, in tmuxRuntime and sandboxRuntime), the
	// Kubernetes runtime's pods' Apps (sandbox.Options.RoleApps, which its drift check reads), a
	// launch's addressing (appOwners, over sandbox.PodAppRoles) and role identities
	// (specs.deployed), and the workflow's git identity (workflowRuntime.roleApps).
	deploymentApps appauth.DeploymentApps
	// stepStands, lookHolds, retroWakeHolds, retroAfterCloseHolds, rootHears, rootTask, designNews,
	// taskText, workingCopy and treeClosable are the workflow's answers to the supervisor's
	// predicates; nil without a workflow, where every delivery is sent as it was queued and every
	// tree closes.
	stepStands           func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	waitHolds            func(context.Context, supervise.Claim, supervise.Delivery) (bool, error)
	waitTaskCurrent      func(context.Context, supervise.Claim, string) (bool, error)
	lookHolds            func(ctx context.Context, issue string, look supervise.CheckLook, lookID string) (bool, error)
	retroWakeHolds       func(ctx context.Context, issue string) (bool, error)
	retroAfterCloseHolds func(ctx context.Context, issue string, run supervise.RetroRun) (bool, error)
	rootHears            func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	rootTask             func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, []byte, error)
	designNews           func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	taskText             func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	workingCopy          func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error)
	treeClosable         func(ctx context.Context, c supervise.Claim) (bool, error)
	// phaseRole is the workflow's answer to which role works an issue's current phase, which the
	// pod start gate puts first among the starts no request raised (supervise.Deps.PhaseRole); nil
	// without a workflow, where no role is the phase worker.
	phaseRole func(ctx context.Context, issue string) (claim.Role, error)
	// cacheRepositories is the repositories the runtime keeps a repository cache of: those of the
	// project's live issue records and of the launches since their last read
	// (workflowRuntime.cacheRepositories). A daemon with no workflow keeps none.
	cacheRepositories func() []ghrepo.Repository
	// memoryGuardKills is the memory guards' kill holder (memoryGuardKills); nil under tmux, and
	// for a replaced runtime, where no launcher reports.
	memoryGuardKills *memoryGuardKills
	// volumeReports is how the Kubernetes runtime's launcher sessions reach the fact path with
	// one issue pod's volume sweep (volumeTrimReports, prepareSandbox): a pointer, so the
	// factory built before the workflow opens and the boot that fills it once it has hold the
	// one holder. Nil under tmux, and for a replaced runtime, where no launcher reports.
	volumeReports *volumeTrimReports
	// launchRounds is how the Kubernetes runtime's launches read the update round over a pod
	// they would keep (launchRounds, prepareSandbox, sandbox.Options.RoundPodEnds): a pointer, so
	// the runtime built inside openSupervision and the boot that fills it once the supervision is
	// open hold the one holder. Nil under tmux, whose panes run in no pod, and for a replaced
	// runtime, which is handed no such reading.
	launchRounds *launchRounds
	// pauseFlag is how the Kubernetes runtime's repository cache sweep reads the project's pause
	// (pauseFlag, prepareSandbox, sandbox.Options.Paused): a pointer, so the factory built before
	// the workflow opens and the boot that fills it once the pause is built hold the one holder.
	// Nil under tmux, which keeps no repository cache, and for a replaced runtime, which is handed
	// no flag.
	pauseFlag *pauseFlag
	// taskConfirmed tells the workflow each agent that took its task; nil without a workflow.
	taskConfirmed func(c supervise.Claim)
	// launchStarted records actual process starts and their step-run boundaries; nil without a workflow.
	launchStarted func(c supervise.Claim) bool
	// sessionLost and sessionStoreFault tell the workflow that a claim forgot its recorded session
	// and why, and that a start could not reach the session store at all; nil without a
	// workflow, where neither is reported to anyone.
	sessionLost       func(c supervise.Claim, cause supervise.SessionLoss, detail string)
	sessionStoreFault func(c supervise.Claim, detail string)
	// startAtRefused tells the owning architect that the shim refused to start a next change's
	// working copy at its branch, and answers whether that notice is durable; nil without a
	// workflow, where nobody is told.
	startAtRefused func(ctx context.Context, c supervise.Claim, d supervise.Delivery, reason string) error
	// branchStarted and markBranchStarted read and raise the issue's mark that its generation's
	// start of the working copy at its branch ran, around a next change's task's send; nil without
	// a workflow, where every start a task owes is made.
	branchStarted     func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error)
	markBranchStarted func(ctx context.Context, c supervise.Claim, d supervise.Delivery) error
	// providerErrorRunReached tells of a claim whose turns keep ending in a provider error, to the
	// roles its own doc comment names; nil without a workflow, where nobody is told.
	providerErrorRunReached func(c supervise.Claim, reason string)
	// claimWriteRefused tells the workflow of a claim write the store refused for good, once for
	// each refusal, which tells the roles providerErrorRunReached's rule names once for each claim,
	// generation, SQLSTATE and constraint; nil without a workflow, where the refusal's log line is
	// all there is of it.
	claimWriteRefused func(supervise.WriteRefusal)
	// tools are the git and jj boot resolved on the host, by name, for workspace provisioning;
	// nil without a repository, and under a runtime whose agents run the worker image's own.
	tools         map[string]string
	project       string
	operatorToken string
	secrets       map[string]string
	// privateNameRules is the deployment's private-name rule file as boot compiled it
	// (bootReads.privateNameRules), which the outbox's branch create runs (ghbranch.Create); nil
	// when the deployment names none, and the create then runs no private-name rule.
	privateNameRules *leakguard.RuleSet
	// listener is what every call of the daemon's to the Envoy listener presents: the bearer
	// secrets' ENVOY_TOKEN holds, or the daemon's own broker token. run sets it once boot has
	// settled the daemon's credentials (settleCredentials), before anything calls the listener.
	listener listenerCredential
	// nats is the user the daemon's own NATS connection authenticates as (natsConnection); no launch
	// carries its seed unless it is the pane seed.
	nats natsConnection
	// instructions is the path of the daemon's copy of the deployment's instructions, "" when the
	// configuration names none, and instructionsCopies every copy of an instructions file and of a
	// role's prompt file, which each launch reads again first (writeInstructionsCopies).
	instructions       string
	instructionsCopies *instructionsCopies
	// planGuidance is the path of the daemon's copy of the owners' plan guidance, one of
	// instructionsCopies, which each launch reads again first; "" when the configuration names none.
	planGuidance string
	// dispatchToken is the Dispatch bearer dispatch_token_file names; "" without Dispatch, and
	// under dispatch_token_broker, whose credential is the daemon's own (dispatchCredential).
	dispatchToken string
	// hookPrompts are the words boot read for each hook whose `prompt_file` names a file, by
	// hook name (readBoot): the engine is given words and never a path (engineConfig).
	hookPrompts map[string]string
	prompts     *prompts.Composer
	// roleReferences are the task agents and skills the shared role prompts name
	// (prompts.RoleReferences), which the gate on either runtime resolves beside the plugin's own.
	roleReferences promptrefs.Names
	// stream is the worker stream's address: the listener binds it, and every agent's shim dials
	// it, or advertise_host at its port when the file sets one (shimAddress).
	stream     string
	newRuntime runtimeFactory
	// gate is the plugin gate run before anything is opened (pluginGate); nil under a runtime with
	// no host Oh My Pi, and for a replaced runtime without one. Its refusal stops the boot, but
	// under a pane user, whose Oh My Pi profile a pane writes, it makes one attempt of the load
	// probe under a deadline of its own (verifyBeforeLaunch), and the wrapper prepareTmux builds
	// logs its refusal and returns nil so the boot goes on.
	gate func(ctx context.Context) error
	// launchGate is the gate as each launch under a pane user runs it again before its pane starts
	// (prepareTmux), launches that ask at once sharing a run (sharedGate), first of every launch of
	// the tmux runtime (tmux.Options.LaunchGate); nil with no pane user, whose boot the gate's
	// refusal stops instead, for a replaced runtime, and under kubernetes.
	launchGate func(ctx context.Context) error
	// probe proves the runtime's worker image once the runtime is built and before the daemon is
	// ready, so before a daemon without the workflow records its boot and after one with it did
	// (Run), answering what its OK line reported of the image; nil under tmux, and for a
	// replaced runtime without one.
	probe func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error)
	// clusterCheck is the Kubernetes runtime's refusals before the store opens: Agent Sandbox's
	// install check, then the census of Sandboxes of a layout before this one — per-claim pods, or
	// issue pods on one tree volume (sandbox.CensusLegacyIssueSandboxes). Nil under tmux, and for a
	// replaced runtime.
	clusterCheck func(ctx context.Context) error
	// claimsCheck is the Kubernetes runtime's refusal once the store has opened, before it
	// migrates: no stored claim may still carry a per-claim Sandbox locator of the layout before
	// issue pods (store.HasLegacySandboxClaims). Nil under tmux, and for a replaced runtime.
	claimsCheck func(ctx context.Context, st *store.Store) error
	// modelFallback reads, once the gate has passed, whether the host's Oh My Pi falls back to
	// another model (capabilities.ReadModelFallback), as the probe's OK line reports it for a pod:
	// "on", "off", or "" when the read failed, which it logs and never refuses. nil under
	// kubernetes, whose probe reports it, and for a replaced runtime.
	modelFallback func(ctx context.Context) string
	clock         supervise.Clock
	orphanSweep   time.Duration
	// controllerRetry is the controller keeper's first wait before it retries a failed controller.
	controllerRetry time.Duration
	// stopBudget is how long the stop waits for the daemon's own work once it begins (stopBudget).
	stopBudget time.Duration
	// secretsEnroller is the daemon's agent-secrets token login as the machines' Enroller
	// (newSecretsLogin); nil when the deployment enrolls no pod.
	secretsEnroller supervise.Enroller
	// secretsRegistrar is the same login as the machines' Registrar (newRegistrar); nil when the
	// deployment names no exchange_audience, and then no pod session is ever registered.
	secretsRegistrar supervise.Registrar
	// pluginRelaunchable is supervise.Deps.PluginRelaunchable: whether this daemon can relaunch a
	// stale-plugin claim onto a plugin at all. True under tmux always; under Kubernetes, true iff
	// a plugin pair to install is known — plugins below, resolved by ResolvedPlugins from the
	// file's runtime.kubernetes.plugins or the release's linked pair.
	pluginRelaunchable bool
	// plugins is this daemon's resolved Kubernetes plugin pair (ResolvedPlugins), with Contract
	// already api.DaemonAPIVersion: what specs.SpawnSpec installs for a stale-plugin relaunch, and
	// what the boot log and `legion config check` name. nil under tmux, and under
	// Kubernetes when the daemon knows no pair (pluginRelaunchable false); pluginsSource is
	// "legion.yaml" or "binary" with a pair, "" without one.
	plugins       *runtime.PluginInstall
	pluginsSource string
	// secretsLogin is the same login's client, read-only, for the state route to show its
	// current status (source.State, cipher.Client.LoginStatus); nil when the deployment
	// enrolls no pod.
	secretsLogin *cipher.Client
	// strandedReported is overrides.strandedReported; nil runs nothing.
	strandedReported func()
	// beforeServingLatched is overrides.beforeServingLatched; nil runs nothing.
	beforeServingLatched func(ctx context.Context)
	// checkLaunch is overrides.checkLaunch; nil wraps the store with nothing, so every launch
	// reaches the real store's own CheckLaunch.
	checkLaunch func(context.Context, supervise.Claim) error
	// enqueue writes outbox rows of an issue, all of them in one transaction, the workflow's own
	// enqueue (workflowRuntime.enqueueOutbox); nil in a deployment with no workflow, which has no
	// outbox to write to and no Dispatch issue to write on. run fills it beside repository, before
	// the workflow attaches. Supervision reads it through the plan it holds: the update-round sweep's
	// notices, asks and issue message (reconcilePodUpdates) and the stall backstop's owner notices
	// (tellStallBackstopped). Rows that must land together go in one call, since a stall told the
	// controller but not the issue would be told again at every tick (tellUpdateStalled). It
	// answers whether it wrote them: it writes none of a claim of another project's issue, whose
	// rows only that project's daemon runs, and each caller says so rather than report a row it
	// did not write.
	enqueue func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error)
	// enqueueOnce also marks an event in processed_events, for adoption notices across restarts.
	enqueueOnce func(ctx context.Context, issue, eventID string, notice record.Notice) (bool, error)
	// enqueueOnceWith runs a caller's decision in one transaction of the workflow's store and
	// queues the notice it decides once, with the caller's write beside it
	// (workflowRuntime.enqueueOutboxOnceWith), and leaveKeeps answers, inside such a transaction,
	// whether a move of a claim's issue to backlog or icebox leaves that claim running
	// (workflow.Engine.LeaveKeeps). The teller of a held stale-plugin refresh reads both
	// (supervision.refreshHeld); both are nil in a deployment with no workflow, which tells nothing.
	enqueueOnceWith func(ctx context.Context, issue string, decide func(context.Context, pgx.Tx) (*onceNotice, error)) (bool, error)
	leaveKeeps      func(ctx context.Context, tx pgx.Tx, token claim.Token) (bool, error)
	// holdOutbox, beforeStartTask, gateRegistrationRead, statusWriteRead, afterSignOffStatusWrite,
	// beforeOutboxStatusWrite, dropConsumedEvent and failOutboxFinish are the overrides of those
	// names; nil holds, runs, tells, drops and fails nothing.
	holdOutbox              func(record.OutboxRow) bool
	outboxLaneCount         func(int)
	beforeStartTask         func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	gateRegistrationRead    func(ctx context.Context, issue string)
	statusWriteRead         func(ctx context.Context, route, issue string)
	afterSignOffStatusWrite func(ctx context.Context, issue string)
	beforeOutboxStatusWrite func(record.OutboxRow)
	dropConsumedEvent       func(intake.Fact) bool
	failOutboxFinish        func(record.OutboxRow) error
	// streamWaitBegan is overrides.streamWaitBegan; nil runs nothing.
	streamWaitBegan func(claim.Token)
	// beforeDecision is overrides.beforeDecision; nil runs nothing.
	beforeDecision func(claim.Token, supervise.Event)
	// streamListen is overrides.streamListen; nil binds the worker stream's address.
	streamListen func(network, address string) (net.Listener, error)
	// fleetAlerts is overrides.fleetAlerts; nil runs nothing.
	fleetAlerts func(*fleetalert.Writer)
	// totalsClock is overrides.totalsClock, and clock where that is nil: the clock of each fact's
	// reads of its agents' totals and its waits for their final totals (workflowRuntime.readTotals).
	totalsClock supervise.Clock
	// beforeKeepFinal is overrides.beforeKeepFinal; nil runs nothing.
	beforeKeepFinal func(stream.FinalTotals)
	// paneModes is the mode and the group every file and directory a pane reads is written with
	// (paneuser.ModesFor of runtime.tmux.pane_user): what the launcher directory's scripts, the
	// worker stream socket, the launch secrets, the provider keys and the gh bundles are given.
	// The zero Modes is a deployment with no pane user, under which every writer keeps the
	// owner-only modes it has always written, and it is what a Kubernetes daemon carries.
	paneModes paneuser.Modes
	// paneActs is how the daemon makes every act on a workspace of its own host: in its own
	// process without a pane user, and in that user's helper with one (newPaneActs). The outbox
	// and the boot's clone credential fix-up are its callers. A Kubernetes daemon carries the acts
	// of its own process over no tools (ownActs), as a daemon that provisions no workspace of its
	// own does.
	paneActs paneActs
	// projectHold is the daemon's hold on its project, which run takes before it builds
	// supervision: the daemon's stop stops its check first (supervision.halt). nil in a supervision
	// a test builds without run, which takes no hold.
	projectHold *projectHold
}

// appOwners is, for a daemon of runtimeName, the owner accounts the addressing of every launch
// of a role names as the ones its own GitHub App is installed on and its token reaches
// (specs.appOwners, daemon.RepositoriesClause): the owners that App was last read installed on
// (appauth.Installed: the last gh bundle of it, or, while none has been built, the boot's proof
// of its key), which costs the launch no read of its own, less every one the role's container
// holds no directory for.
//
// An installed owner is not always one the role's container holds a directory for. A mint GitHub
// answers definitively about the owner's installation — not installed there after all,
// suspended, granted none of the role's permissions, the permissions refused — leaves that
// owner's directory out of the bundle (appauth's mintBundle, recorded in left), and so does a
// login that is no directory's name (appauth's bundleDirs). Under the Kubernetes runtime there
// is a third way: an issue pod projects only the directories every one of its roles' bundles
// holds (sandbox's gitHubBundles), and its roles run as two Apps, so an owner the other App is
// not installed on, or whose directory the other App's mint left out, is in no container of
// the pod, the implementer's included (sandbox.PodAppRoles). A tmux pane holds its own role's
// bundle and no other, so there the role's own App is the whole answer. The clause says the
// role's token reaches every repository of each owner it names, which is false of any such
// owner, so it is not named. The rule is asked of the one place that holds it and not written
// a second time: appauth.AddressingDirs is the directories a bundle of those Apps built now would
// hold — GitHubDirs' set, which is what the Kubernetes drift check reads a pod against, but read
// from the boot's proof of an App's key while no bundle of it has been built — and the owners
// kept are the installed ones it names. It names one more directory for each owner a configured
// rename moved a repository away from, which is no installed owner and so is never one of these.
//
// The boot's proof of each App's key records its owners before any launch (proveAppKeys), so
// every launch of a daemon with a workflow has an answer to name; a daemon with no GitHub Apps has
// none, and its addressing names no owner. GitHubDirs itself names nothing until a bundle of
// those Apps is built, since no pod may be compared against the boot's read, so it is not what
// this asks.
//
// app is the App the claim's role acts as on its issue, which the launch resolved once
// (resolveClaimRole): a role of the deployment's is named the owners of the App its github_app
// names (plan.deploymentApps), a role of the issue's plan the owners of the App of its type, and
// an issue pod runs those roles beside Legion's, so a role of a plan reaches what its pod's other
// roles reach (sandbox.PodAppRoles, which reads role with plan.deploymentApps). A role that acts as
// no App (app "") or whose pod's Apps cannot be read holds no bundle, so its addressing names no
// owner.
func (p plan) appOwners(runtimeName string) func(app appauth.AppRole, role claim.Role) []string {
	return func(app appauth.AppRole, role claim.Role) []string {
		if app == "" {
			return nil
		}
		roles := []appauth.AppRole{app}
		if runtimeName == "kubernetes" {
			var err error
			if roles, err = sandbox.PodAppRoles(role, p.deploymentApps); err != nil {
				return nil
			}
		}
		owners, read := p.installed.Owners(app)
		for _, other := range roles {
			if _, otherRead := p.installed.Owners(other); !otherRead {
				read = false
			}
		}
		if !read {
			return nil
		}
		held := appauth.AddressingDirs(p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, roles, ghrepo.Repository{})
		return slices.DeleteFunc(owners, func(owner string) bool { return !slices.Contains(held, owner) })
	}
}

// runtimeFactory builds the runtime over the worker stream (C3): ctx is supervision's lifetime,
// listener the stream listener, address the one every agent's shim dials (shimAddress), tokens the
// workflow's App tokens and repository the workflow's repository of an issue (issueRepository;
// both nil without a workflow), roleApps the boot's one reader of a claim's App (roleApps), which
// the runtime's gh credential and its walks read, st the store the runtime reads, and cached the
// repositories the Sandbox runtime keeps a repository cache of: the repositories of the project's
// live issue records and of the launches since their last read (workflowRuntime.cacheRepositories;
// none without a workflow). The rename rule every role's gh bundle resolves a configured pair by,
// one repository at a time (appauth.GitHubCredential, repositories.servesRepository), is the
// repository state's own and is given to the factory where it is built. openSupervision hands it
// the plan the workflow completed, so no factory reads a field the workflow sets after prepare.
type runtimeFactory func(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
	repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error)

// writeOnIssue posts one message on the issue, with the document it links when it links one,
// through the outbox's Dispatch message row that the plan's enqueue writes, and answers whether
// it queued it: it queues none on another project's issue (plan.enqueue), and refuses the write
// where there is no enqueue: a deployment with no workflow has no outbox to write to and no
// Dispatch issue to write on. Supervision writes through it, by the plan it holds (podupdate's
// podWentWithoutItsRound).
func (p plan) writeOnIssue(ctx context.Context, issue string, post record.MessagePost) (bool, error) {
	if p.enqueue == nil {
		return false, fmt.Errorf("write on %s: this deployment has no workflow to write through", issue)
	}
	return p.enqueue(ctx, issue, post)
}

// adoptionBackgroundStalled queues an architect notice for a turn, send or running report holding
// adoption. The holding claim need not own the phase or be owed a prompt.
func (p plan) adoptionBackgroundStalled(ctx context.Context, waiting supervise.Claim, stall supervise.AdoptionBackgroundStall) (bool, error) {
	if p.enqueueOnce == nil {
		return false, nil
	}
	var id, reason string
	if stall.Turn {
		// A delivery gets one turn-hold notice, even if its holder changes or a daemon restart
		// starts its in-memory wait clock again. Background notices keep their report identity.
		id = fmt.Sprintf("adoption-turn:%s:%s", waiting.Token, stall.DeliveryID)
		reason = fmt.Sprintf("Phase task %s for %s still cannot adopt after waiting %s. %s currently holds adoption with a turn or send in flight. The task still waits. Let that turn or send finish, or ask the controller to stop or retry the holding claim.",
			stall.DeliveryID, waiting.Token, stall.Age.Round(time.Second), stall.Holder)
	} else {
		work := "background work"
		if len(stall.Kinds) > 0 {
			work += " (" + strings.Join(stall.Kinds, ", ") + ")"
		}
		id = fmt.Sprintf("adoption-background:%s:%d:%s:%s:%s", stall.Holder, stall.HolderGeneration,
			stall.Since.UTC().Format(time.RFC3339Nano), waiting.Token, stall.DeliveryID)
		reason = fmt.Sprintf("Phase task %s for %s cannot adopt. %s reported %s running %s ago. End the job in that session, or ask the controller to stop or retry the claim.",
			stall.DeliveryID, waiting.Token, stall.Holder, work, stall.Age.Round(time.Second))
	}
	return p.enqueueOnce(ctx, waiting.Issue, id, record.Notice{
		Kind: record.WorkerBackgroundStalledNotice, Role: waiting.Role, Phase: stall.Phase,
		Reason: reason,
	})
}

// prepare is every refusal that needs nothing but the configuration and the machine (readBoot's,
// then what writes or runs something: the state directory, the instructions copy, the plan guidance
// copy, and what the runtime needs) — all before the plugin gate runs and before any agent can
// launch. It logs the boot's one line on the deployment's private-name rules: privateNameRulesNone
// before readBoot, the first thing that can stop the boot, where the deployment names no rule
// file; and the file, its sha256 and its number of rules once readBoot has compiled it where it
// names one, since a file readBoot cannot use stops the boot with its own message instead.
func prepare(cfg config.Config, log *slog.Logger, o overrides) (plan, error) {
	getenv := o.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if cfg.PrivateNameRulesFile == "" {
		log.Info(privateNameRulesNone)
	}
	// A test that replaced the runtime runs no host Oh My Pi, so boot resolves no OMP invocation.
	hostOMP := o.runtime == nil
	host := thisHost()
	if o.paneUser != nil {
		host = *o.paneUser
	}
	reads, err := readBoot(cfg, o.environment(), getenv, hostOMP, host, log)
	if err != nil {
		return plan{}, err
	}
	if reads.privateNameRules != nil {
		logPrivateNameRules(log, cfg.PrivateNameRulesFile, reads.privateNameRules)
	}
	warnWhatEveryPaneReaches(cfg, reads, log)
	// The pane user's modes, which every writer of a file or a directory a pane reads is handed
	// (paneuser.Modes): the zero Modes where the deployment names none, under which each writes
	// exactly the owner-only modes it always has. This is the boot's one maker of the
	// directories a pane reaches, each named by the package that owns it (tmux.StateDirLayout).
	paneModes := reads.tmux.pane.Modes()
	if err := paneuser.PrepareStateDir(cfg.StateDir, paneModes, tmux.StateDirLayout(cfg.StateDir), log); err != nil {
		return plan{}, fmt.Errorf("create state directory %s: %w", cfg.StateDir, err)
	}
	composer, err := prompts.New(cfg.StateDir)
	if err != nil {
		return plan{}, fmt.Errorf("construct role prompts: %w", err)
	}

	copies, instructions, planGuidance, err := writeInstructionsCopies(cfg, reads, log)
	if err != nil {
		return plan{}, err
	}

	clock := o.clock
	if clock == nil {
		clock = supervise.RealClock{}
	}
	totalsClock := o.totalsClock
	if totalsClock == nil {
		totalsClock = clock
	}
	orphanSweep := o.orphanSweep
	if orphanSweep == 0 {
		orphanSweep = orphanSweepInterval
	}
	controllerRetry := o.controllerRetry
	if controllerRetry == 0 {
		controllerRetry = controllerRetryFirst
	}
	stop := o.stopBudget
	if stop == 0 {
		stop = stopBudget
	}
	secretsEnroller, secretsRegistrar, secretsLogin := newSecretsLogin(cfg, log)
	plugins, pluginsSource := ResolvedPlugins(cfg)
	pluginRelaunchable := cfg.Runtime.Name == "tmux" || plugins != nil
	if o.pluginRelaunchable != nil {
		pluginRelaunchable = *o.pluginRelaunchable
	}
	p := plan{
		repositories: newRepositories(cfg.Project, cfg.RepositoryRenames), installed: appauth.NewInstalled(), left: appauth.NewLeftOut(), deploymentApps: deploymentApps(cfg.Roles),
		project: reads.project, operatorToken: reads.operatorToken, secrets: reads.secrets, privateNameRules: reads.privateNameRules, nats: reads.nats, instructions: instructions, instructionsCopies: copies, planGuidance: planGuidance,
		dispatchToken: reads.dispatchToken, hookPrompts: reads.hookPrompts, prompts: composer, roleReferences: prompts.RoleReferences(),
		tools: reads.tmux.tools, clock: clock, orphanSweep: orphanSweep, controllerRetry: controllerRetry, stopBudget: stop,
		secretsEnroller: secretsEnroller, secretsRegistrar: secretsRegistrar, secretsLogin: secretsLogin, strandedReported: o.strandedReported,
		beforeServingLatched: o.beforeServingLatched,
		pluginRelaunchable:   pluginRelaunchable, plugins: plugins, pluginsSource: pluginsSource, checkLaunch: o.checkLaunch,
		holdOutbox: o.holdOutbox, beforeStartTask: o.beforeStartTask, gateRegistrationRead: o.gateRegistrationRead, statusWriteRead: o.statusWriteRead, dropConsumedEvent: o.dropConsumedEvent,
		outboxLaneCount:         o.outboxLaneCount,
		afterSignOffStatusWrite: o.afterSignOffStatusWrite, beforeOutboxStatusWrite: o.beforeOutboxStatusWrite, failOutboxFinish: o.failOutboxFinish,
		streamWaitBegan: o.streamWaitBegan, beforeDecision: o.beforeDecision, streamListen: o.streamListen,
		fleetAlerts: o.fleetAlerts,
		totalsClock: totalsClock, beforeKeepFinal: o.beforeKeepFinal, paneModes: paneModes,
	}
	if cfg.Runtime.Name == "kubernetes" {
		p.paneActs = ownActs{}
		err = prepareSandbox(cfg, o, reads.sandbox, &p)
	} else {
		err = prepareTmux(cfg, log, o, reads.dispatchToken, reads.tmux, &p)
	}
	if err != nil {
		return plan{}, err
	}
	return p, nil
}

// warnWhatEveryPaneReaches is the two lines a boot logs, at every boot, about what the agents
// this daemon launches hold of its own credentials. Neither is a refusal: each is a deployment
// an operator may have chosen, and each carries no value.
//
// The first is for a tmux deployment whose panes run as the daemon's own Unix user: the agent in
// a pane is that user, so every key the daemon reads it reads too. `legion config check` logs
// neither, since both are facts about this boot rather than refusals of the configuration.
//
// The second is for a daemon whose own NATS credential is the pane seed, under either runtime:
// the seed every agent is handed is the one the daemon connects with, so every agent can act as
// the daemon on the bus. It is logged with a pane user or without one, since giving the panes a
// user of their own takes nothing away from the agent that holds the seed.
func warnWhatEveryPaneReaches(cfg config.Config, reads bootReads, log *slog.Logger) {
	if cfg.Runtime.Name != "kubernetes" && reads.tmux.pane == nil {
		log.Warn("legion daemon: every pane runs as this daemon's own Unix user, so an agent can read every key the daemon reads: its database URL (postgres_dsn, or LEGION_POSTGRES_DSN), its database password file, its own NATS credential and its operator token. Give the panes a Unix user of their own with runtime.tmux.pane_user (docs/deployment.md, \"The `runtime.tmux` block\")")
	}
	if reads.nats.credential.Source() == natsauth.SourcePaneSeed {
		log.Warn("legion daemon: this daemon connects to NATS with the pane seed every agent it launches is handed, so every agent holds the daemon's own NATS identity. Give the daemon a credential of its own with nats_daemon_nkey_seed_file or nats_daemon_service_token_file")
	}
}

// prepareTmux is what panes on this host need beyond readBoot's: the plugin gate on the OMP
// invocation readBoot resolved, the Dispatch bearer written where every pane reads it, and the
// provider keys resolved from secretsd into the files every pane's shim reads. The worker stream is
// a unix socket under the state directory (decision 2 — no configuration key). The runtime gets a
// Launcher for each backend readBoot resolved (tmuxReads.launches); the gate and the model-fallback
// read are Oh My Pi's, since the architect runs on it alone (runtime.Backends).
func prepareTmux(cfg config.Config, log *slog.Logger, o overrides, dispatchToken string, reads tmuxReads, p *plan) error {
	path, _ := environLookup(o.environment())("PATH")
	p.paneActs = newPaneActs(reads.pane, p.tools, path)
	invocation := reads.launches[runtime.BackendOmp].invocation
	p.newRuntime, p.gate = o.runtime, o.gate
	p.stream = "unix://" + filepath.Join(cfg.StateDir, streamSocket)
	launchers := map[runtime.Backend]tmux.Launcher{}
	for _, backend := range cfg.Backends() {
		read, ok := reads.launches[backend]
		if !ok {
			continue
		}
		launchers[backend] = read.launcher
		if p.newRuntime == nil {
			read.log(log)
		}
	}
	dispatchTokenFile := ""
	if dispatchToken != "" {
		var err error
		if dispatchTokenFile, err = runtime.WriteDispatchTokenFile(cfg.StateDir, dispatchToken, p.paneModes); err != nil {
			return fmt.Errorf("write the pane Dispatch token file: %w", err)
		}
	}
	// Last of the refusals: resolving a human-tier key may cost a YubiKey tap, which a
	// configuration refused a line earlier should never have asked for.
	providerEnvDir, err := config.MaterializeProviderKeys(cfg.ProviderKeys, cfg.StateDir, o.environment(), p.paneModes, log)
	if err != nil {
		return err
	}
	if p.newRuntime == nil {
		env, err := gateEnvironment(os.Environ(), providerEnvDir, cfg.Runtime.Tmux, reads.pane.Account())
		if err != nil {
			return err
		}
		// Every Oh My Pi below is a pane's own, so under a pane user it runs as that user, in a
		// helper of its own (the gate whole, the capability reads one run each), and it runs in
		// `<state_dir>/panes` rather than the state directory: that is the one directory below
		// the state directory the pane user writes, and the state directory itself it may pass
		// through and not list (paneuser.Modes.Root).
		probesIn := cfg.StateDir
		if reads.pane != nil {
			probesIn = paneuser.PaneStateDir(cfg.StateDir)
		}
		gate := pluginGate{
			env:            env,
			workDir:        probesIn,
			invocation:     invocation,
			prefix:         cfg.OmpLaunchPrefix,
			timeout:        cfg.SlowCommandTimeout,
			retry:          bootprobe.Daemon,
			contract:       api.DaemonAPIVersion(),
			roleReferences: p.roleReferences,
			pane:           reads.pane,
			log:            log,
		}
		image := capabilities.Image{Launch: omplaunch.WithPrefix(cfg.OmpLaunchPrefix, invocation), Shown: omplaunch.WithPrefixShown(cfg.OmpLaunchPrefix, invocation),
			Prefix: cfg.OmpLaunchPrefix, Env: environPairs(env), WorkDir: probesIn, PaneUser: reads.pane}
		// Under a pane user every run of the gate, the boot's as each launch's, makes one attempt
		// of the load probe under a deadline of its own (verifyBeforeLaunch): the profile it
		// reads is one a pane writes, so the boot logs a refusal and goes on (below), and a pane
		// whose probe hangs, or that stops the gate's helper, holds the boot no longer than that
		// one attempt. With no pane user the boot's gate waits a transient failure out
		// (bootprobe.Daemon) and its refusal stops the boot.
		verify := gate.verify
		if reads.pane != nil {
			verify = gate.verifyBeforeLaunch
		}
		// The role overlays first: a cheap read whose refusal names the operator's file, before the
		// plugin gate's slower load probes. Then whether the pane's Oh My Pi takes the
		// --resume-in-cwd every resume carries, once the plugin gate has seen it load.
		p.gate = func(ctx context.Context) error {
			if err := checkPaneRoleOverlays(ctx, cfg, image, log); err != nil {
				return err
			}
			if err := verify(ctx); err != nil {
				return err
			}
			return checkPaneResumeInCWD(ctx, cfg, image)
		}
		if reads.pane != nil {
			// Under a pane user the boot goes on past a gate that refuses (below), so each launch
			// runs the whole gate again as that user before its pane starts: the overlays' check,
			// each of its runs under the run op's own bound, then the one attempt of the load
			// probe, then the read of whether its Oh My Pi takes --resume-in-cwd. Launches that ask
			// while a run is in flight share the next run (sharedGate), so the boot that relaunches
			// every claim does not run the gate once per claim at once. A launch whose pane would
			// not load Legion's plugins, or whose Oh My Pi would stop at --resume-in-cwd, fails with
			// the gate's reason, and one after the profile or the install is put right starts, with
			// no restart.
			//
			// Where the boot's probe of the pane user proved nothing, because it ended before it
			// answered or finished or the daemon could not read its self-test helper's /proc
			// entry (readTmux), the launch first runs that probe again, and is refused with its
			// reason until a run of it answers with no fault, finishes and reads that entry
			// (launchProbe), so no pane starts on a setup no probe has proven.
			launches, unproven := &sharedGate{gate: p.gate}, reads.unproven
			p.launchGate = func(ctx context.Context) error {
				if unproven != nil {
					if err := unproven.beforeLaunch(ctx); err != nil {
						return err
					}
				}
				if err := launches.run(ctx); err != nil {
					return fmt.Errorf("the boot gate, run again as the pane user before this launch, refused it: %w", err)
				}
				return nil
			}
		}
		p.modelFallback = func(ctx context.Context) string {
			state, err := capabilities.ReadModelFallback(ctx, image)
			if err != nil {
				log.Warn("the daemon could not read whether the host's Oh My Pi falls back to another model; the model-fallback capability is reported as not read", "error", err)
				return ""
			}
			return state
		}
		p.newRuntime = tmuxRuntime(cfg, p, launchers, providerEnvDir, dispatchTokenFile, reads, log)
	}
	if reads.pane != nil && p.gate != nil {
		// Under a pane user the gate reads that user's Oh My Pi profile, which every pane loads
		// and can write, and a pane cannot stop a boot: the gate made one attempt under a
		// deadline of its own (verifyBeforeLaunch), its refusal or its end is one line, and each
		// launch runs the gate again before its pane starts, failing with the same reason until
		// the profile is put right (launchGate, which runs the gate as it was built above). The
		// refusal is the helper's, cut where the act read it (PaneAct), with the bytes it cut
		// named. A gate that a stop of the boot ended answers that end, which run reads.
		gate := p.gate
		p.gate = func(ctx context.Context) error {
			err := gate(ctx)
			if err == nil || ctx.Err() != nil {
				return err
			}
			log.Warn("legion daemon: the boot gate as the pane user refused, and the boot goes on; each launch runs the gate again as that user before its pane starts, and fails with this reason until the pane user's Oh My Pi profile is put right (docs/deployment.md, \"Running panes as their own user\")",
				"error", err.Error())
			return nil
		}
	}
	return nil
}

// checkPaneResumeInCWD is the boot gate's read of whether the host's Oh My Pi, run as a pane runs
// it (image: the configured invocation behind omp_launch_prefix, under the pane's environment),
// takes --resume-in-cwd, which every Oh My Pi resume a pane makes carries (tmux's innerCommand), so
// the resumed session runs in the pane's launch directory and not in the directory it was saved
// in. One `--help` read answers it (capabilities.ReadOmpSessionFlags). Help that lists no such
// flag refuses the boot, and so does help that could not be read, since an Oh My Pi that does not
// take the flag stops at it and no resumed role would start: the refusal names the invocation as
// Image.Shown has it, never a launch-prefix argument, and its version, or that the version could
// not be read. A deployment that runs no role on Oh My Pi resumes none (config.Backends) and
// reads nothing; the architect runs on Oh My Pi alone, so every deployment reads it today.
func checkPaneResumeInCWD(ctx context.Context, cfg config.Config, image capabilities.Image) error {
	if !slices.Contains(cfg.Backends(), runtime.BackendOmp) {
		return nil
	}
	flags, err := capabilities.ReadOmpSessionFlags(ctx, image)
	if err == nil && flags.ResumeInCWD == bootprobe.OmpFlagTaken {
		return nil
	}
	shown := image.Shown
	if shown == "" {
		shown = image.Launch
	}
	version, versionErr := capabilities.ReadOmpVersion(ctx, image)
	if versionErr != nil {
		version = "whose version could not be read"
	} else {
		version = "version " + version
	}
	const why = "every Oh My Pi resume a pane makes carries --resume-in-cwd, so the session runs in the pane's launch directory rather than in the directory it was saved in, " +
		"and an Oh My Pi without the flag stops at it, so no resumed role would start: install an Oh My Pi that takes --resume-in-cwd " +
		"(the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261203-024609; the release's .omp-pin names one) and point omp_invocation or LEGION_OMP_PATH at it"
	if err != nil {
		return fmt.Errorf("boot gate: the daemon could not read whether the configured Oh My Pi invocation %s, %s, takes --resume-in-cwd: %v; %s", shown, version, err, why)
	}
	return fmt.Errorf("boot gate: the configured Oh My Pi invocation %s, %s, does not take --resume-in-cwd (its help lists no such flag); %s", shown, version, why)
}

// checkPaneRoleOverlays is the boot gate's read of the overlays each role names beyond the
// operator's own (config.Config.OverlayRoles: Legion's, then each role the deployment defines),
// as that role's pane will start Oh My Pi: its PI_CONFIG_FILES,
// runtime.tmux.pi_config_files then the role's own files (role_config_files) and, for a workflow
// role of a project that declares an arm naming overlays, that arm's files after them
// (runtime.RoleOverlayValues, which the image probe's manifest builds its values with too), each
// file read and each read alone by image's Oh My Pi (capabilities.CheckOverlays), so a file a
// pane's Oh My Pi would refuse refuses the boot, naming the key and the file, rather than every
// launch that names it; under a pane user, whose Oh My Pi profile a pane writes, the boot logs
// that refusal and goes on, and each launch runs this read again and fails with it (prepareTmux's
// gate and launchGate). Legion names no overlay of its own, so those lists are the whole of a
// pane's PI_CONFIG_FILES.
//
// Each distinct file is read alone once and each distinct whole value is read once, over every
// role and every arm (capabilities.OverlayReads, which the image probe's own read holds too).
// The refusal still names the first role and the first value that holds what Oh My Pi refuses,
// since the loops reach them before any other.
//
// No mode is read here, since a unit already drawn into an arm names that arm's overlays
// whatever the mode is now. A run that never reached an exit of its own is logged, not refused,
// as the model-fallback read is.
func checkPaneRoleOverlays(ctx context.Context, cfg config.Config, image capabilities.Image, log *slog.Logger) error {
	var every []string
	if block := cfg.Runtime.Tmux; block != nil {
		every = block.PiConfigFiles
	}
	declared := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	reads := capabilities.OverlayReads{}
	for _, role := range cfg.OverlayRoles() {
		own := cfg.RoleConfigFiles[role]
		ownField := "role_config_files." + string(role)
		for _, value := range runtime.RoleOverlayValues(role, own, declared) {
			unread, first := reads.Unread(value.Files)
			if !first {
				continue
			}
			field := ownField
			if value.Variant != nil {
				field = value.Variant.ConfigFilesField
				if len(own) > 0 {
					field = ownField + " with " + field
				}
			}
			why, err := capabilities.CheckOverlays(ctx, image, slices.Concat(every, value.Files), unread)
			if err != nil {
				log.Warn("boot gate: Oh My Pi did not answer on some of a role's overlays; its files were read", "role", role, "error", err)
			}
			if why != "" {
				return fmt.Errorf("boot gate: %s: the %s's Oh My Pi would not start: %s", field, role, why)
			}
		}
	}
	return nil
}

// launchVariants is the one reader a launch's arms come from: the experiments the project
// declares, resolved against the answers the daemon's own store recorded for the launch's unit
// and against the launch's role (experiment.Launch, which decides which keys to read and which
// arms the rows put the launch in). Everything here is the transaction that reads those rows.
//
// It reads the daemon's own store rather than the workflow's, in a transaction of its own as the
// supervisor's predicates read a record: the operator's spawn draws a tree's experiments through
// the same store with no workflow configured (api's drawExperiments), and a launch that could not
// read that draw back would run the unit against an arm the daemon had already recorded for it.
// A declaration no launch could use names no key to read, so such a deployment opens no
// transaction per worker spawn at all (experiment.Launch.Keys).
func launchVariants(st *store.Store, declared []config.Experiment, stateDir string) func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error) {
	launch := experiment.ForLaunch(declared, stateDir)
	records := record.NewStore()
	return func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error) {
		keys := launch.Keys(tree, issue)
		if len(keys) == 0 {
			return experiment.Arms{}, nil
		}
		var recorded map[string][]record.Assignment
		if err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			recorded, err = records.AssignmentsFor(ctx, tx, keys)
			return err
		}); err != nil {
			return experiment.Arms{}, err
		}
		return launch.Arms(recorded, tree, issue, role), nil
	}
}

// launchMergedHeads is the one reader a launch's merged heads come from (specs.mergedHeads): the
// merged heads the record of the launch's issue names, read from the daemon's own store for
// project, the claim token's spelling (store.Store.MergedHeads), as the reads of the issue's
// workspace that the idle release and the update round make read them. There is one only under a
// runtime rt that sends them, one whose launch reads the issue's pod through its launcher before
// its own replacement of that pod (runtime.PodWorkspaceReader, the Sandbox runtime's
// launchTaken); under any other, tmux's among them, it is nil, and a launch reads and carries
// none.
func launchMergedHeads(rt runtime.Runtime, st *store.Store, project string) func(ctx context.Context, issue string) ([]string, error) {
	if _, ok := rt.(runtime.PodWorkspaceReader); !ok {
		return nil
	}
	return func(ctx context.Context, issue string) ([]string, error) {
		return st.MergedHeads(ctx, project, issue)
	}
}

// tmuxRuntime builds the tmux runtime over the worker stream: the listener is its connection
// directory, and the listener's address is the `--connect` every pane's shim is started with;
// providerEnvDir, when set, is the `--provider-env-dir` beside it. The workflow's App tokens, when
// the daemon has them, are every tree pane's gh bundle (appauth.GitHubBundles, minted as the App
// the pane's role acts as on its issue, as the boot's one reader of a claim's App answers it,
// roleApps: a role the plan in force of the issue defines as the App of its type, and any other
// role the deployment defines as the App its github_app names, plan.deploymentApps) and the
// controller pane's own (appauth.ControllerCredential), which its refresh asks by the default
// owner its launch recorded, both built over the owner accounts each App is installed on, which
// the bundle reads at every build (appauth.Manager.InstalledOwners: from GitHub each time under
// the App's JWT; in token mode the App's token_command's release of every installation, which may
// be that of a run that finished up to appauth's finishedRunKeep before) and no repository list
// bounds, and over the rename rule's answer of whether a repository is served
// (p.repositories.servesRepository), with gh, the real gh boot resolved
// (daemonTools, reads.tools), the one each pane's `legion gh` runs, and the repository each
// claim's issue works (claimRepository over the workflow's repository), which an adopted pane's
// gh bundle is built for, whose directory (ghconfig.RouteDir) is the bundle's default; a daemon
// with no GitHub Apps hands the runtime none, and its panes hold no gh files. The records the
// credentials write are p's (plan.installed, plan.left). p.launchGate, nil for none, is what the
// runtime runs first of every launch (tmux.Options.LaunchGate). Each of p's fields is read when
// tmuxRuntime is called, not when the factory runs. The private server's environment is
// scrubbed before anything is launched on it.
//
// reads is what boot read of this host for the runtime (readTmux): the daemon's own
// environment, the tmux every command of the runtime runs and every pane's marker command names
// (resolveTmux), and the pane user whole, nil for a deployment that names none. tmuxOptions
// hands all of them over in one place.
func tmuxRuntime(cfg config.Config, p *plan, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads, log *slog.Logger) runtimeFactory {
	project, served, installed, left, launchGate := p.project, p.repositories.servesRepository, p.installed, p.left, p.launchGate
	return func(ctx context.Context, listener *stream.Listener, streamAddress string, tokens appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		opts := tmuxOptions(cfg, project, launchers, providerEnvDir, dispatchTokenFile, reads, log)
		opts.StreamAddress, opts.Conns, opts.LaunchGate = streamAddress, listener, launchGate
		if tokens != nil {
			// The two records the credentials write, shared by both as the Kubernetes runtime's
			// three share them (appauth.Installed and appauth.LeftOut, kubernetes.go's
			// sandboxRuntime). Both are the daemon's own (plan.installed, plan.left), since
			// every launch's addressing reads the owners its App reaches out of them. A pane
			// projects nothing and nothing compares one against left — a directory left out
			// of one pane's bundle is left out of the next pane's by the mint, not by a
			// record — so the addressing is this runtime's one reader of it. Each memo reads a
			// role's App over roleApps, the boot's one reader of a claim's App.
			opts.GitHubBundles, opts.GH = appauth.GitHubBundles(tokens, served, cfg.RepositoryRenames, installed, left, roleApps, log), reads.tools["gh"]
			opts.ControllerCredential = appauth.ControllerCredential(tokens, served, cfg.RepositoryRenames, installed, left, log)
			opts.ClaimRepository = claimRepository(st.ClaimIssue, repository)
			opts.ClaimRole = st.ClaimRole
		}
		rt, err := tmux.New(opts)
		if err != nil {
			return nil, err
		}
		removed, err := rt.ScrubServerEnvironment(ctx)
		if err != nil {
			return nil, fmt.Errorf("scrub the private tmux server's environment: %w", err)
		}
		if len(removed) > 0 {
			log.Info("tmux runtime: removed variables the pane environment does not carry", "removed", removed)
		}
		return rt, nil
	}
}

// claimRepository is the repository a claim's issue works: the claim's issue (issueOf, the
// daemon's own claims; a token spells its issue lowercased), then the repository it works
// (repository, the workflow's issueRepository: its record's, or, for an issue the workflow does
// not record, the one kept for it at its first launch). It is the repository the gh bundle of a
// tmux pane adopted after a restart is built for (tmux.Options.ClaimRepository), whose directory
// (ghconfig.RouteDir) is the bundle's default as at its launch, read from the daemon's own state
// and nothing a pane can write.
func claimRepository(issueOf func(context.Context, claim.Token) (string, error),
	repository func(context.Context, string) (ghrepo.Repository, string, error)) func(context.Context, claim.Token) (ghrepo.Repository, error) {
	return func(ctx context.Context, token claim.Token) (ghrepo.Repository, error) {
		issue, err := issueOf(ctx, token)
		if err != nil {
			return ghrepo.Repository{}, err
		}
		repo, _, err := repository(ctx, issue)
		if err != nil {
			return ghrepo.Repository{}, err
		}
		return repo, nil
	}
}

// tmuxOptions translates the configuration and what boot read of this host into the tmux
// runtime's Options, all but the worker stream and the GitHub credential function, which boot
// hands the factory: the `runtime.tmux` block's pane variables, Oh My Pi overlays and take_over
// among them, each role's own overlays (role_config_files), every declared experiment's arms
// (experiment.DeclaredVariants), and the checker of the deployment's shared leak check
// (leak_check), which every pane is told.
//
// reads is what readTmux read, handed over whole here: the pane user (tmuxReads.pane, nil where
// the deployment names none), whose group and modes every file a launch writes is given and
// whose switch every act the daemon may no longer make in its own process runs through; the tmux
// the runtime runs, which boot resolved from the daemon's environment (resolveTmux); and that
// environment itself (overrides.environment()), which every pane inherits less the names Legion
// owns and, under a pane user, less the names of the daemon's own account
// (tmux.PaneUserEnvironment): the runtime reads the environment readBoot checked, never this
// process's own, so a test and a daemon are told the same thing.
func tmuxOptions(cfg config.Config, project string, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads, log *slog.Logger) tmux.Options {
	opts := tmux.Options{
		Project:                 project,
		StateDir:                cfg.StateDir,
		DaemonURL:               cfg.DaemonURL,
		EnvoyURL:                cfg.EnvoyURL,
		NatsURLs:                cfg.NatsURLs,
		DispatchURL:             cfg.DispatchURL,
		DispatchTokenFile:       dispatchTokenFile,
		Launchers:               launchers,
		StopGrace:               cfg.WorkerStopTimeout,
		ProbeInterval:           cfg.ProbeInterval,
		AdoptTimeout:            cfg.SlowCommandTimeout,
		ProviderEnvDir:          providerEnvDir,
		RoleConfigFiles:         cfg.RoleConfigFiles,
		LeakCheckManifestSHA256: cfg.LeakCheck.ManifestSHA256,
		PaneUser:                reads.pane,
		TmuxPath:                reads.tmuxPath,
		Environ:                 reads.environ,
		Log:                     log,
	}
	if block := cfg.Runtime.Tmux; block != nil {
		opts.PaneEnv, opts.PiConfigFiles, opts.TakeOver = block.PaneEnv, block.PiConfigFiles, block.TakeOver
	}
	opts.ExperimentVariants = experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	return opts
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

// reconfigureCloneCredential brings every shared clone an earlier daemon provisioned under the state
// directory, one per repository, to the helper every clone gets now
// (workspace.ConfigureRepositoryCredential): a clone provisioned before each pane read GitHub from
// its own gh files names that daemon's `legion credential` by the pane launcher's path, which
// answers no pane now, so its first push would fail. It runs the git boot resolved (tools), as the
// outbox's provisioning does, and logs each clone it rewrote. A state directory with no clone yet
// is nothing to do: provisioning writes the helper into a clone it makes, and a configuration with
// no repository resolved no git to run. It runs under its own bound, cloneCredentialFixUpBound,
// whose end names the configure-credential op and that bound (paneuser.BoundError) in either mode:
// under a pane user the switch answers the bound's end itself, and with no pane user, whose git
// runs in the daemon's own process and says of that end only that its command timed out, the
// bound's end is said before the fix-up's error here.
//
// Under a pane user the whole of it runs in that user's own helper (acts): the clones belong to
// it, and git answers nothing of a clone the daemon cannot enter. The daemon logs each clone the
// helper names, as it logs each one it rewrote itself, and each entry the helper passed over with
// why (ConfigurePaneUsersCloneCredentials). That user writes every directory the clones stand
// in, and owns the helper, so nothing of the fix-up stops such a boot: an act that fails whole —
// its helper refused, ended at its bound, or a line of its refused as untrusted — is one line
// with the reason, which names the clones the helper said it had not configured where it said so,
// and the boot goes on (paneUserActs.ConfigureCloneCredential). A clone left unconfigured keeps
// the helper it had until its repository's next provision writes it again (workspace.Provision),
// which fails that provision alone where git still cannot. With no pane user every clone is the
// daemon's own, and the fix-up's error stops the boot, as it always has
// (ownActs.ConfigureCloneCredential).
//
// The helper is the pane user's, so how many clones and entries it names, and how long each name
// and reason is, are that user's to choose: the clones rewritten and the entries passed are each
// one step's entries (paneuser.Entries), which the act names within that bound itself
// (paneuser.StepLog), the first paneuser.EntriesLogged of each named and the rest counted in one
// line, and every path and reason the helper wrote cut to paneuser.LineKept. The error the act
// answers was cut where the act read it (PaneAct), and names the bytes it cut itself, so its line
// logs it as it is.
func reconfigureCloneCredential(ctx context.Context, cfg config.Config, tools map[string]string, acts paneActs, log *slog.Logger) error {
	if tools == nil {
		return nil
	}
	ctx, done := paneuser.WithBoundOf(ctx, paneuser.OpConfigureCredential, programbound.Of(&cloneCredentialFixUpBound))
	defer done()
	err := acts.ConfigureCloneCredential(ctx, cfg.StateDir, paneuser.Entries{
		Log: log, Level: slog.LevelInfo,
		Message: "legion daemon set the shared clone's git credential helper",
		Summary: "legion daemon set the git credential helper of more shared clones than it names with a line each, and counts the rest here",
		Attrs:   []any{"helper", workspace.GitHubCredentialHelper},
	}, paneuser.Entries{
		Log: log, Level: slog.LevelWarn,
		Message: "legion daemon: the boot's credential fix-up passed over an entry below the shared clones that it could not configure, and the boot goes on; a clone passed keeps the helper it had until its repository's next provision writes it again. Look at it, and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
		Summary: "legion daemon: the boot's credential fix-up passed over more entries below the shared clones than it names with a line each, and counts the rest here; it passed over every one of them, and the boot goes on. Look below the shared clones, and remove what a pane left there (docs/deployment.md, \"Running panes as their own user\")",
	}, log)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return err
}

// sharedClones is every shared clone a daemon provisioned under stateDir, one per repository,
// with the repository as the clone's path spells it, in path order. A directory of the layout that
// holds no git checkout is not one. Directory links are followed, and a directory that cannot be
// listed contributes no clone.
func sharedClones(stateDir string) ([]workspace.Workspace, error) {
	root := workspace.CloneRoot(stateDir)
	owners, _ := os.ReadDir(root)
	var clones []workspace.Workspace
	for _, owner := range owners {
		ownerDir := filepath.Join(root, owner.Name())
		repos, _ := os.ReadDir(ownerDir)
		for _, entry := range repos {
			path := filepath.Join(ownerDir, entry.Name())
			if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("read the shared clone %s: %w", path, err)
			}
			repo, err := ghrepo.Parse("the shared clone "+path, owner.Name()+"/"+entry.Name())
			if err != nil {
				return nil, err
			}
			clones = append(clones, workspace.Workspace{Clone: path, Repo: repo})
		}
	}
	return clones, nil
}

// paneUsersSharedClones is every shared clone under stateDir as a deployment with a pane user
// reads them, in path order: each that paneuser.SharedClones finds, reached through no symlink
// and holding a `.git` directory, whose `<owner>/<repo>` names a repository (ghrepo.Parse), with
// the repository as its path spells it. The pane user writes every directory the clones stand in,
// so anything else there may be a pane's own: each such entry is handed to passed with its path
// and why, and the read goes on past it, so nothing a pane left there stops a boot.
func paneUsersSharedClones(stateDir string, passed func(path, why string)) []workspace.Workspace {
	var clones []workspace.Workspace
	for _, path := range paneuser.SharedClones(workspace.CloneRoot(stateDir), passed) {
		repo, err := ghrepo.Parse("the shared clone "+path, filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path))
		if err != nil {
			passed(path, err.Error())
			continue
		}
		clones = append(clones, workspace.Workspace{Clone: path, Repo: repo})
	}
	return clones
}

// refuseWhatThePaneUserDoesNotOwn refuses a deployment whose state directory holds a shared
// clone or an issue's workspace that an earlier daemon made as its own user, naming the one
// command that puts it right. Under a pane user every one of them is made by that user's helper
// and belongs to it; one an earlier daemon made belongs to the daemon's own user, which that
// helper may not write, so its first provision would fail halfway through a repository's clone. A
// deployment that names no pane user is told nothing here: every clone is the daemon's own, as it
// always was. A retired review clone an earlier build kept under `reviews` is no part of it: the
// daemon removes it in its own process under either mode (outbox.removeWorkspace), and the pane
// user writes nothing there.
//
// readTmux makes it, so the boot and `legion config check` refuse the same state from the same
// read. The pane user writes the directories these stand in, so a pane may put a symlink, a file
// or a directory of its own, or one of the daemon's it moved, at any name there, and none of them
// may stop a boot. paneuser.EarlierClone walks each row with no symlink followed and takes for an
// earlier daemon's clone only what no pane can make: a directory of the daemon's user with no
// setgid bit, reached from its row through such directories alone, whose `.jj` or `.git` is a
// directory of the daemon's user. Every other entry is passed and the boot goes on; a symlink, a
// file or a directory of another user's that the walk meets is logged on log, one line each.
// Nothing is renamed aside, since the daemon itself writes at none of these names, so the check,
// whose logger drops every line (CheckStart), passes the same entries with no word and writes
// nothing either.
//
// The walk stops at a clone's own directory, and nothing is re-owned: the ownership of what is
// below it is the operator's `chown -R` to change while the daemon is stopped. A walk of every
// clone at each boot would cost a whole-tree walk of the volume, and one stopped partway would
// leave a tree half of each user's.
//
// The command names what lies below `repos/github.com` and `workspaces` and never one of those
// two itself. Each is a row of the state directory's own table, which the daemon makes and gives
// its mode and its group at every boot (paneuser.PrepareStateDir): a row handed to the pane user
// takes neither from a daemon that no longer owns it — fchown and fchmod answer EPERM — and a
// `repos/github.com` of that user's is an entry the next boot renames aside, stranding every
// clone under it. One level below each row is where the helper's own directories start: the
// owner of a shared clone (workspace.CloneRoot) and of an issue's workspace
// (workspace.WorkspaceRoot, workspace.Location). Each walk's depth is where those stand below
// their row: a shared clone at `<owner>/<repo>`, and a workspace at `<owner>/<repo>/<issue>`.
func refuseWhatThePaneUserDoesNotOwn(stateDir string, pane *paneuser.Deployment, log *slog.Logger) error {
	if pane == nil {
		return nil
	}
	account := pane.Account()
	clones, workspaces := workspace.CloneRoot(stateDir), workspace.WorkspaceRoot(stateDir)
	below := func(row string) string { return filepath.Join(row, "*") }
	for _, found := range []struct {
		what  string
		row   string
		depth int
	}{
		{"shared clone", clones, 2},
		{"workspace", workspaces, 3},
	} {
		path, owner := paneuser.EarlierClone(found.row, found.depth, account, log)
		if path == "" {
			continue
		}
		return fmt.Errorf("runtime.tmux.pane_user is %s (uid %d), and the %s %s belongs to uid %d: under a pane user every clone and workspace on this host is that user's, made and written by its own helper, and this daemon writes none of them. Stop the daemon and run, as root, `chown -R %s: %s %s`, then start it again (docs/deployment.md). This daemon re-owns nothing itself: a walk of every clone at each boot costs a walk of the whole volume, and one stopped partway leaves a tree half of each user's",
			account.Name, account.UID, found.what, path, owner, account.Name, below(clones), below(workspaces))
	}
	return nil
}

// supervision is everything that runs a claim: the worker stream, the runtime, and the machines,
// with the goroutines that feed them.
type supervision struct {
	cfg        config.Config
	log        *slog.Logger
	plan       plan
	stream     *stream.Listener
	runtime    runtime.Runtime
	supervisor *supervisor
	tokens     *api.BootTokens
	claims     []supervise.Claim
	// alerts is the daemon's one writer of fleet alert lines. Boot loads it before the worker
	// stream listens. The worker stream and the reach keeper will open their lines through it.
	alerts *fleetalert.Writer
	// refreshGate is the daemon's one stale-plugin refresh gate, the same object every machine of
	// this supervision holds on its Deps (supervise.RefreshGate, built in run and handed to
	// openSupervision beside the wake limiter). Supervision keeps the reference because the
	// refresh pass is its own: each sweep corrects the gate from the wakes the machines publish
	// (waitingWakes) and then asks it for each stale claim it is about to post
	// (refreshStalePlugins). openSupervision sets it beside the other fields that run the claims,
	// so every supervision the daemon runs holds one, never nil: a test that builds one by hand
	// and runs the refresh pass gives it supervise.NewRefreshGate(0), the gate of a daemon that
	// paces nothing, which grants every refresh. The state fixtures' supervision (newSupervision
	// alone) holds none, since the state route never reads it.
	refreshGate supervise.RefreshAdmitter
	// backends is the harness a role runs on for a claim of an issue (roleBackends), for the two
	// readers that hold no resolution of the claim's role: the stale-plugin rule (noPluginInstall)
	// and the API's compaction route (api.Options.Backend). The launch resolves the role itself
	// (resolveClaimRole). Nil, in a supervision a test builds by hand, reaches the API as nil, which
	// answers Oh My Pi for every role; only noPluginInstall reads worker_backends alone for it.
	backends roleBackend
	// planRole is the reader of a role an issue's plan defines that run builds (planRoleOf), which
	// the stall backstop reads for a role the deployment gives a bound of its own (stallBackstopOf)
	// and the pod-update walk for a start that waits on its pod or a claim on it
	// (readPodPlanRoles); nil in a supervision a test builds by hand reads no plan.
	planRole planRoleReader
	// afterRefreshAdmit is a test's seam between Admit and supervisor.post in
	// refreshStalePlugins, run for each admitted claim with no lock held; nil runs nothing. A
	// test sets it on the supervision it builds by hand, and no production path sets it.
	afterRefreshAdmit func(claim.Token, *supervise.RefreshCredit)
	// afterPauseHoldsRead is a test's seam right after each read of the project pause's holds
	// returns from the store (podPauseHolds), run on the reader's goroutine once the read's
	// transaction has ended; nil runs nothing. A test sets it on the supervision its rig builds,
	// before the sweep it is for, to land a pause's hold between the sweep's read of the holds and
	// a later read of them. No production path sets it.
	afterPauseHoldsRead func()
	// pauses is the project's pause (projectPause), nil without a workflow: the boot loads its
	// flag before it restores any claim, and asks the stop of every claim it finds live while the
	// project is paused (start).
	pauses *projectPause
	// imageReport is what the worker image's passed probe reported: of the image, from its OK line,
	// and of the pool, the attempts that waited on its capacity (bootprobe.ImageReport); under
	// tmux, the model-fallback mark alone, read by plan.modelFallback. probed is whether the probe
	// passed (kubernetes), so the image rows of the capability report read present.
	imageReport bootprobe.ImageReport
	probed      bool
	// cacheStatuses is the runtime's repository caches, each with its last health read, which the
	// tick's capability report reads their room from (caches) and the state route reads once a
	// request (source.caches): repositoryCachesOf(runtime), nil under any runtime but the Sandbox
	// runtime, which alone keeps caches. A field, so that a test gives the report caches of its own
	// without a cluster.
	cacheStatuses func() []sandbox.CacheStatus
	// reportMu guards reportedGaps and reports: the tick's reads, the API's readies and boot's run
	// on different goroutines. reportedGaps are the open capabilities the last report logged
	// (reportCapabilities). reports is each claim's latest capability report, as its
	// session's ready carried it (capabilityReported) or the store held it at boot (openSupervision),
	// whatever process reported: deployment fences each against its claim's current process.
	reportMu     sync.Mutex
	reportedGaps []string
	reports      map[claim.Token]capabilities.Report
	// podUpdateMu guards podUpdateOpenedAt and podUpdateOpened, what the update-round sweep keeps
	// between ticks to pace its openings (reconcilePodUpdates): when this daemon last opened a pod
	// round, and the rounds it has opened whose claims have not recorded one yet, by issue, each
	// with the reasons it posted. The two pace the sweep's openings, and the controller's
	// (requestPodUpdate), under `pod_update_rounds_per_minute` and `pod_update_max_open_rounds`;
	// nothing of either is in the store, because neither decides a round, and a daemon that has
	// just booted opens its first round at its first sweep. The sweep runs on one goroutine and the
	// controller's request on an API one, and the mutex is what keeps their reads whole.
	podUpdateMu       sync.Mutex
	podUpdateOpenedAt time.Time
	podUpdateOpened   map[string]podUpdateOpening
	// podUpdateWalk is the turn the sweep's walk over the issues (walkPodUpdates) and the
	// controller's request for one issue's round (requestPodUpdate) each hold: the walk from before
	// its read of the pause holds, through its finish of each standing replacement record
	// (finishReplacements, two API server reads of up to 30 seconds for each) and its read of the
	// project's limits, to the last opening it makes on them; the request from its read of the
	// claims to its post. The request comes on an API goroutine, and an opening weighed against
	// limits another opening has moved since they were read would take the project over them: two
	// openings each reading the one slot left. The sweep's replacements and its reads of kept pods
	// run after the walk, outside it, since each waits on a pod. It is a one-slot semaphore rather
	// than a mutex so the request waits for it only while its own context lives and at most
	// roundRecordBound (postRequestedPodUpdate), as stream.Conn's negotiation is, and is refused
	// POD_UPDATE_BUSY after that; the walk waits for it as long as it takes. podUpdateWalkOnce makes
	// it at its first use (podUpdateWalkTurn), so a supervision a test builds by hand needs none of
	// its own.
	podUpdateWalkOnce sync.Once
	podUpdateWalk     chan struct{}
	// podRoundRecordBound is how long the controller's request for a pod's round waits for a claim
	// to record the round it posted (awaitPodRoundRecorded), and at most how long it waits for the
	// sweep's walk to give it the turn (postRequestedPodUpdate), both read through roundRecordBound;
	// zero is defaultPodRoundRecordBound, the value the daemon runs. A test sets a shorter one so it
	// need not wait out the default.
	podRoundRecordBound time.Duration
	// podUpdateRoundsMu guards podUpdateRounds, what the last sweep decided under those two limits
	// as the operator's claim listing serves it (api.PodUpdateRounds, podUpdateRoundsView): the
	// issues that held an open round and the issues each limit held back. It is the sweep's own
	// word and no claim carries it — an issue a limit held back is posted nothing at all — and it
	// is kept in the shape the route answers, so nothing between the sweep and the wire translates
	// it. A mutex of its own, because the API's reader is another goroutine than the sweep and
	// neither waits on what the other is doing.
	podUpdateRoundsMu sync.Mutex
	podUpdateRounds   api.PodUpdateRounds
	// podUpdateEndedMu guards podUpdateEnded, what the update-round sweep keeps between ticks of
	// the rounds it has ended: by issue, the round whose end the sweep last posted to the round's
	// members (endPodUpdates). The post is asynchronous (supervisor.post), and a member whose
	// machine is in a relaunch takes it only once that relaunch is done, so its claim records the
	// round until then. While a claim of the issue records that round, the sweep reads the claim
	// as the end leaves it and decides nothing of that round again (reconcileIssuePodUpdate), and
	// the round holds no open-round slot (beginPodUpdateSweep). The entry goes at the first sweep
	// where no claim of the issue records the round (endedRounds). Within one daemon a post to a
	// machine's queue is never lost (inbox), so the end reaches every member. Nothing of it is in
	// the store: a restart forgets it with the posts not taken yet, and the next boot makes the end
	// once more for a claim the store still holds in the round. A mutex
	// of its own, because it has nothing to do with the pace podUpdateMu guards; the sweep is its
	// one goroutine all the same.
	podUpdateEndedMu sync.Mutex
	podUpdateEnded   map[string]string
	// podWaitHeldTold is, by issue, what the walk last told the controller holds back the round
	// that the starts and claims waiting on the issue's pod would open (a decline, a pause's hold,
	// or the project's round limits), with the waits it named, each by its role and slot
	// (podWaitKey, tellWaitOnce). Only the walk reads
	// and writes it, under its turn (podUpdateWalkTurn), so it takes no mutex of its own; nil is
	// nothing told. A restart forgets it, and a claim's wait begins again with it
	// (supervise.Claim.AwaitsPodSince).
	podWaitHeldTold map[string]podWaitHeld
	// podUpdateBootMu guards podUpdateBootSwept, podUpdateBootRounds and podUpdateRestated: whether
	// the daemon's first sweep has run, and the rounds that sweep found open, an older daemon's,
	// whose pod's drift no sweep has read since (noteBootRounds). Such a round ends with no
	// replacement at its first reading where the pod's drift only drains, and goes on with its
	// reasons written again where it breaks (endRoundOverDrainingDrift, restateRoundReasons);
	// a launch into its pod before that reading reads the drift itself
	// and keeps the pod unless a kind of it breaks (bootReadingAtLaunch), and before the first sweep
	// every round is such a round. A round this daemon opens is never one. An entry goes at its
	// reading (takeBootRound), or at the first sweep where no claim records it (forgetBootRounds).
	// podUpdateRestated is, by round, the terms a boot reading wrote again, which every decision
	// of the round reads (roundTerms) until no claim records the round. Nothing of it is in the
	// store: a restart is the boot it is for. A mutex of its own, for the reason
	// podUpdateWorkspaceMu has one.
	podUpdateBootMu     sync.Mutex
	podUpdateBootSwept  bool
	podUpdateBootRounds map[string]bool
	podUpdateRestated   map[string]string
	// podUpdateLaunchMu guards podUpdateLaunchReplaced, what the launches into an issue's pod
	// decided of the update round open over it (roundPodEndsAtLaunch, launchRound): by issue, the
	// round, whether a launch replaced its pod as the round's own replacement and what that launch
	// read of the round's end, and each claim whose launch into the pod the hook kept the pod for.
	// The hook writes it inside a launching machine's decision and under the pod's launch turn; the
	// next launch into the pod reads the claims it kept the pod for, and
	// the sweep that reads a replaced pod gone, or another pod in its place, ends the round as the
	// replacement the round made (endRoundALaunchReplaced). The entry goes where the sweep ends the
	// round (endPodUpdates), where the hook writes one of another round of the issue, and at the
	// first sweep that finds no claim of the issue that has not retired (forgetLaunchRounds).
	// Nothing of it is in the store: a restart forgets it, and the sweep then ends the round as the
	// replacement from the record the launch wrote in the store (finishReplacements), whose end
	// names the members by the same rule (lostClaims), where each machine built over its stored
	// claim reads its set of pods as unknown wherever the stored claim shows a session (supervise's
	// bootRegisteredPods). A mutex of its own, never held across a runtime call, because the hook
	// runs on a launching machine's goroutine beside the sweep.
	podUpdateLaunchMu       sync.Mutex
	podUpdateLaunchReplaced map[string]*launchRound
	// reportStore persists each report as it arrives (store.Store), so a restart renders the
	// sessions it re-adopts without waiting for them to report again.
	reportStore capabilityReportStore
	// applySweepFacts applies the facts a sweep of supervision read, through the workflow's own
	// handlers (workflowRuntime.applySweepFacts); nil in a deployment with no workflow, which
	// records no issue a fact could be about. It is the whole of what the silence sweep needs of
	// the workflow (tellSilentPhaseWorkers): the sweep filters on the live claims, and every
	// decision about a silence is the handler's, inside the fact's own
	// transaction (workflow.(*Engine).workerSilent). The facts of one sweep go in one call so the
	// ids it minted can be read against what this daemon has applied in one query rather than one
	// transaction each. The workflow sets it where it attaches, before supervision restores or
	// launches any claim, as it sets the supervisor's durable-state callback there.
	applySweepFacts func(ctx context.Context, facts []sweptFact) error
	// openRuns reads, for each of issues, the latest run of a step that started and has not ended
	// (workflowRuntime.openRuns), in one read-only transaction; nil in a deployment with no
	// workflow. The silence sweep reads it for the issues of the architects it finds idle, so the
	// fact it mints for such an owner is keyed on the run it is silent over (ownerSilentEventID):
	// a run that starts later is a new fact, and a run that has not started mints none.
	openRuns func(ctx context.Context, issues []string) (map[string]record.Run, error)
	// finalKept settles this project's pending counts from stored final totals after a launch's
	// final is kept (workflow.(*Engine).CountLateFinal). It runs under the fact lock; nil when no
	// workflow exists. The workflow sets it before the stream pump starts.
	finalKept func(ctx context.Context, tx pgx.Tx) error
	// backstopMu guards backstopOwed: the owner notices of turns the stall backstop ended that
	// the store has refused, by claim, waiting for the next sweep to write them
	// (stallBackstopped, tellStallsOwed). A mutex, because the machine's own goroutine records
	// one and the sweep writes it. Nothing of it goes in the store, as the pod-update sweep's
	// own pace does not (podUpdateOpenings), and one claim owes at most one: a later stall of
	// the same claim carries the record its owner wants.
	backstopMu   sync.Mutex
	backstopOwed map[claim.Token]stallNoticeOwed

	cancel context.CancelFunc
	// draining is the worker stream's life and what the API's routes run their decisions on
	// (api.Options.Drained), one context because they end together: when the API's drain does
	// (endDrain). decided is the claims those routes are deciding (api.RouteDecisions), whose
	// connections the halt keeps open. stopping ends when the stop begins (halt), for awaitStop and
	// the API's routes (api.Options.Stopping); stopBy is when the stop must end by, and drainBy when
	// the API's drain must, both set before.
	draining  context.Context
	endDrain  context.CancelFunc
	decided   *api.RouteDecisions
	stopping  context.Context
	beginStop context.CancelFunc
	stopBy    time.Time
	drainBy   time.Time
	haltOnce  sync.Once
	wg        sync.WaitGroup
	stopOnce  sync.Once
	// sessionStops counts the clean stops of session registrations in flight, which stop waits for
	// last (sessionStopsInFlight says which).
	sessionStops *sessionStopsInFlight
	// reviewRolePods holds the tasks and held messages of a review role the deployment or the
	// issue's plan defines in an issue pod whose role-init prepares no recorded review commits for
	// it (reviewer_pod.go, Deps.DeliveryWaits, outbox.deliverHeld). Nil holds nothing, as under a
	// runtime without issue pods.
	reviewRolePods *reviewRolePods
}

// promptAgents is the sorted names of every task agent the role prompts dispatch
// (prompts.RoleReferences), which the registration answers (api.Options.PromptAgents, whose
// register writes an empty list for none).
func promptAgents(references promptrefs.Names) []string {
	return slices.Sorted(maps.Keys(references[promptrefs.TaskAgents]))
}

// shimAddress is the address every agent's shim dials: the listener's bound address, or, when
// advertiseHost (the top-level advertise_host, which only runtime: kubernetes accepts) names one,
// that host at the bound port, the kernel's choice when worker_stream_port was 0. A bound address
// it cannot split into tcp://host:port beside an advertiseHost is refused, never handed to pods.
func shimAddress(bound, advertiseHost string) (string, error) {
	if advertiseHost == "" {
		return bound, nil
	}
	hostport, ok := strings.CutPrefix(bound, "tcp://")
	if !ok {
		return "", fmt.Errorf("advertise_host %s needs a tcp:// worker stream, and the listener bound %s", advertiseHost, bound)
	}
	_, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", fmt.Errorf("advertise_host %s: the worker stream listener's address %s: %w", advertiseHost, bound, err)
	}
	return "tcp://" + net.JoinHostPort(advertiseHost, port), nil
}

// waitingWakes is every wake this daemon's machines hold, as each machine last published itself,
// which the state names beside the catch-ups waiting on their rows (api.WakesWaitingOf,
// source.wakes): the published view rather than the claim, so the read never waits on a decision
// in flight — a Sandbox relaunch holds its machine for as long as the runtime waits out its pods,
// and with many claims one is nearly always relaunching — exactly as the operator's claim listing
// and the capability report read their claims. Only the wakes are taken, and nothing is allocated
// while none waits, which is every moment outside a wave (supervise.Machine.WaitingWake). It reads
// memory alone, which is where a machine's wake lives: no store holds one, and a restart raises
// the wave again through its own paths.
func (s *supervision) waitingWakes() []supervise.WaitingWake {
	if s.supervisor == nil {
		return nil
	}
	var waiting []supervise.WaitingWake
	for _, m := range s.supervisor.supervised() {
		if wake := m.WaitingWake(); wake != nil {
			waiting = append(waiting, *wake)
		}
	}
	return waiting
}

// pacedCatchUps is every catch-up the wake pacing is still holding, as the state names them beside
// the machines' own wakes (api.State.WakesWaiting): the notice a start writes to an architect
// already running in place of a launch waits on its row's next_at rather than in a machine
// (workflow's claimReady, record.Notice.PacedAt), so this lane of the wave is read from the store —
// in the state's own snapshot, with everything else the state reads, rather than from a second
// transaction that could see another instant.
//
// The rows are the ones a ready would otherwise release and the pacing holds back (the outbox's
// releaseWaiting reads the same set through the same WaitingNotices and leaves behind exactly the
// rows whose reserved moment is still ahead of now): a row whose moment has come is a wake that
// is running or about to, or one whose attempt failed and is waiting on a backoff of its own, and
// neither is a wake the pacing holds. Each goes to the architect of its own issue, a root's or a
// child's, whose token it is composed for exactly as the line that wake writes composes it (the
// outbox's wakeRan), since the row names the issue and the kind alone. A project whose outbox
// holds no such row allocates nothing.
//
// A row this daemon's pacer still holds in its queue carries no moment of its own
// (record.CatchUpIsHeld), so the state names it with the pacer's estimate for its place
// (catchUpPacing.estimate), and leaves out a held row that has no place yet, whose join is under
// way. A row with a moment of its own is one a release before the pacing's two queues reserved
// for it, named by that moment.
func pacedCatchUps(ctx context.Context, tx pgx.Tx, records record.Store, project, dispatchProject string, now time.Time, pacing *catchUpPacing) ([]api.WakeWaiting, error) {
	waiting, err := records.WaitingNotices(ctx, tx, dispatchProject, now)
	if err != nil {
		return nil, err
	}
	var wakes []api.WakeWaiting
	for _, row := range waiting {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode waiting notice row %d: %w", row.ID, err)
		}
		notice, ok := payload.(record.Notice)
		if !ok || !notice.PacedAt.After(now) {
			continue
		}
		architect, err := claim.NewToken(project, row.Issue, claim.RoleArchitect)
		if err != nil {
			return nil, fmt.Errorf("the architect of the catch-up on row %d: %w", row.ID, err)
		}
		due := row.NextAt.UTC()
		if record.CatchUpIsHeld(due) {
			due = pacing.estimate(row.ID)
			if due.IsZero() {
				continue
			}
		}
		wakes = append(wakes, api.WakeWaiting{
			Claim: architect, Issue: row.Issue, Role: claim.RoleArchitect, Kind: supervise.WakeCatchUp, DueAt: due,
		})
	}
	return wakes, nil
}

// openSupervision reads the claims the store holds and their sessions' capability reports, takes
// the worker stream, and builds the runtime over it, for supervision's lifetime, with the
// workflow's App tokens (nil without a workflow), the boot's one reader of a claim's App
// (claimApps, which run builds once and hands the workflow too) and the reader of a role of a plan
// it is built over (planRole): every step of supervision that can refuse, so a daemon that
// cannot supervise refuses before it is ready: before a daemon without the workflow records its
// boot, and after one with it did, which then stamps that boot (Run).
//
// pacer is the daemon's one wake pacer (run builds it, then shares it with the workflow):
// the two queues every paced launch and catch-up takes a place in, and nil while the operator
// paces nothing, which is the gate's reading
// of the pacing off (supervise's reserveWake). interval is that limiter's Interval, and it must
// come from the same limiter: the gate reads how late a place the boot took may run at once by it
// (supervise.WakePace). The rate and the burst go with them for the line every wake writes, never
// for that decision.
//
// refreshGate is the daemon's one stale-plugin refresh gate, threaded exactly as pacer is and
// from the same place (run builds both, from the one rate): it goes on the machines' Deps, so
// every machine of this daemon asks the same gate, and the supervision keeps the same reference,
// because the refresh pass corrects it from the wakes those machines publish and asks it for
// each claim it posts (refreshStalePlugins, waitingWakes).
//
// pauses is the project's pause (projectPause, nil without a workflow): the machines read its flag
// (Deps.Paused, the service's one atomic load), write a pause's stop through its stop transaction
// (Deps.PauseStopped), stamp each paced launch's let-out moment through it (Deps.WakeLetOut) and
// tell it each paced launch that begins to wait (Deps.WakeQueued); it reads the machines this
// supervisor holds for its catch-up and its resume.
func openSupervision(boot context.Context, cfg config.Config, log *slog.Logger, p plan, st *store.Store, apps appauth.Source, claimApps appauth.RoleApps, planRole planRoleReader,
	pacer *wakepace.Pacer, interval time.Duration, refreshGate supervise.RefreshAdmitter, pauses *projectPause) (*supervision, error) {
	// The boot builds a machine for every claim of the project, retired ones too, so an operator's
	// retry of a retired claim, and an outbox start of a retired role, find its machine after a
	// restart. It reads them in one statement through claims_project (store.EveryClaimOfProject),
	// whatever the project's size.
	claims, err := st.EveryClaimOfProject(boot, p.project)
	if err != nil {
		return nil, err
	}
	reports, err := st.CapabilityReports(boot)
	if err != nil {
		return nil, err
	}
	// Load the daemon's one writer before anything can write a line, so a case that holds
	// through the restart writes none.
	alerts, err := loadFleetAlerts(boot, log, st, cfg.Project)
	if err != nil {
		return nil, err
	}
	if p.fleetAlerts != nil {
		p.fleetAlerts(alerts)
	}

	background := pods.WithClaimRoles(context.Background(), pods.ClaimRolesOf(cfg.Deployment()))
	supervising, cancel := context.WithCancel(background)
	draining, endDrain := context.WithCancel(background)
	tokens := api.NewBootTokens(st)
	sup := newSupervisor(supervising, st, p.project, cfg.StateDir, log)
	sup.beforeDecision = p.beforeDecision
	listener, err := stream.Listen(draining, p.stream,
		sup.helloResolver(tokens, cfg.WorkerRPCTimeout), stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: log, Listen: p.streamListen, Modes: p.paneModes})
	if err != nil {
		cancel()
		endDrain()
		return nil, err
	}
	sup.streamPassed = listener.Pass
	dial, err := shimAddress(listener.Addr(), cfg.AdvertiseHost)
	if err != nil {
		cancel()
		endDrain()
		return nil, err
	}
	cached := p.cacheRepositories
	if cached == nil {
		// A daemon with no workflow has no records to read, so it keeps no repository cache.
		cached = func() []ghrepo.Repository { return nil }
	}
	rt, err := p.newRuntime(supervising, listener, dial, apps, claimApps, p.repository, st, cached)
	if err != nil {
		cancel()
		endDrain()
		return nil, fmt.Errorf("build the %s runtime: %w", cfg.Runtime.Name, err)
	}
	// The clean stops of session registrations the machines send run past their decisions and are
	// counted here (sessionStopsInFlight).
	var sessionStops sessionStopsInFlight
	// The launch's one resolution of a claim's role (resolveClaimRole), the stall backstop and a
	// role's harness (roleBackends) read the plan through planRole alike.
	backends := roleBackends(cfg.BackendFor, planRole)
	sup.deps = supervise.Deps{
		Runtime:                   rt,
		Conns:                     listener,
		Store:                     pruning(gateLaunch(tokens.Recording(st), p.checkLaunch), runtime.SecretsDir(cfg.StateDir), log),
		Specs:                     launchSpecs(cfg, &p, log, !rt.ProvisionsWorkspaces(), launchVariants(st, cfg.ExperimentsDeclared(), cfg.StateDir), launchMergedHeads(rt, st, p.project), planRole),
		Identity:                  adoptIdentity(p.identity, p.repository),
		RoleCommits:               roleCommits(cfg.Deployment(), planRole),
		IssueInTurn:               sup.claimInTurn,
		ReviewHead:                p.reviewHead,
		IssueBackgroundWork:       sup.claimBackgroundWork,
		AdoptionBackgroundLimit:   cfg.WorkerBackground,
		AdoptionBackgroundStalled: p.adoptionBackgroundStalled,
		Secrets:                   p.secretsEnroller,
		Registrar:                 p.secretsRegistrar,
		ControllerOnlyExchange:    cfg.ControllerOnlyExchange,
		StepStands:                p.stepStands,
		WaitHolds:                 p.waitHolds,
		WaitTaskCurrent:           p.waitTaskCurrent,
		LookHolds:                 p.lookHolds,
		RetroWakeHolds:            p.retroWakeHolds,
		RetroAfterCloseHolds:      p.retroAfterCloseHolds,
		PhaseRole:                 p.phaseRole,
		RootHears:                 p.rootHears,
		RootTask:                  p.rootTask,
		DesignNews:                p.designNews,
		TaskText:                  p.taskText,
		WorkingCopy:               p.workingCopy,
		TreeClosable:              p.treeClosable,
		ClaimActivity:             st.ClaimActivity,
		PutClaimActivity:          st.PutClaimActivity,
		TaskConfirmed:             p.taskConfirmed,
		LaunchStarted:             p.launchStarted,
		SessionLost:               p.sessionLost,
		SessionStoreFault:         p.sessionStoreFault,
		StartAtRefused:            p.startAtRefused,
		BranchStarted:             p.branchStarted,
		MarkBranchStarted:         p.markBranchStarted,
		ProviderErrorRunReached:   p.providerErrorRunReached,
		SessionGone:               cleanSessionStop(&sessionStops, cfg.EnvoyURL, p.listener, log),
		RoleHolder:                roleHolderLookup(cfg.EnvoyURL, p.listener),
		Clock:                     p.clock,
		Log:                       log,
		ClaimWriteRefused:         p.claimWriteRefused,
		// A timer that fires and a prompt's send each apply their decision on a goroutine of
		// their own, beside the machine's feeding goroutine, so each takes a hold mark of its own.
		Worker: store.ForConcurrentWorker,
		// A claim write's bound counts from its connection: a boot relaunches every unfinished
		// claim at once through the one pool, and a bound that counted the queue for it cut the
		// last writes for the writes ahead of them (supervise.Deps.BoundWrite).
		BoundWrite: store.BoundAfterAcquire,
		Limits: supervise.Limits{
			LaunchFailures: cfg.LaunchFailureLimit,
			PromptFailures: cfg.PromptFailureLimit,
			PromptRetires:  cfg.PromptRetireLimit,
		},
		// The project controller's session age past which a daemon-driven relaunch starts a fresh
		// session (supervise.Deps.ControllerSessionMaxAge).
		ControllerSessionMaxAge: cfg.ControllerSessionMaxAge,
		Timeouts: supervise.Timeouts{
			Boot:                  cfg.WorkerBootTimeout,
			RegistrationIntervals: cfg.WorkerBootRegistrationDeadlineIntervals,
			RPC:                   cfg.WorkerRPCTimeout,
			Probe:                 cfg.ProbeInterval,
			Stop:                  cfg.WorkerStopTimeout,
			LaunchBackoff:         launchBackoffFirst,
		},
		WakePace: supervise.WakePace{
			Pacer:    pacer,
			Interval: interval,
			Rate:     cfg.WorkerWakesPerMinute,
			Burst:    cfg.WorkerWakeBurst,
		},
		RefreshGate:        refreshGate,
		PodStarts:          podStarts(cfg, p.clock),
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: p.pluginRelaunchable,
		NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
			return noPluginInstall(ctx, cfg, backends, c)
		},
		PaneDataDirs: paneDataDirs(rt, cfg),
	}
	if pauses != nil {
		sup.deps.Paused, sup.deps.PauseStopped, sup.deps.WakeLetOut, sup.deps.WakeQueued =
			pauses.service.Paused, pauses.stopped, pauses.wakeLetOut, pauses.wakeQueued
		pauses.supervisor = sup
	}
	stopping, beginStop := context.WithCancel(background)
	// The part the state route reads is newSupervision's, which the state fixtures build theirs
	// with too; the rest is what runs the claims.
	supervisionOf := newSupervision(cfg, log, p, rt, sup, claims, reports)
	supervisionOf.stream, supervisionOf.tokens, supervisionOf.reportStore, supervisionOf.pauses = listener, tokens, st, pauses
	supervisionOf.alerts = alerts
	supervisionOf.refreshGate = refreshGate
	supervisionOf.cancel, supervisionOf.draining, supervisionOf.endDrain, supervisionOf.decided = cancel, draining, endDrain, api.NewRouteDecisions()
	supervisionOf.stopping, supervisionOf.beginStop, supervisionOf.sessionStops = stopping, beginStop, &sessionStops
	supervisionOf.backends, supervisionOf.planRole = backends, planRole
	// The machines' report of a stalled turn they ended, and every decision of theirs that holds
	// a stale-plugin refresh, go to supervision, which is built after their deps: the two
	// callbacks whose receiver is supervision itself, set here before any machine exists, as every
	// answer the workflow lends supervision is on the plan built before it.
	sup.deps.StallBackstopped, sup.deps.RefreshHeld = supervisionOf.stallBackstopped, supervisionOf.refreshHeld
	supervisionOf.holdReviewDeliveries(sup)
	return supervisionOf, nil
}

// launchSpecs is the specs every launch of the daemon is built by (supervise.Deps.Specs), from its
// configuration and its plan: openSupervision's, over the plan the workflow completed, and the
// launch tests' (bootedChecker), over the plan boot prepared, so a test of a launch runs the
// daemon's own wiring. hostWorkspaces, variants, mergedHeads and planRole need supervision's
// runtime and store: whether the runtime leaves workspaces to the host, each launch's experiment
// arms, merged heads for a runtime.PodWorkspaceReader, and the issue's stored role definitions.
func launchSpecs(cfg config.Config, p *plan, log *slog.Logger, hostWorkspaces bool,
	variants func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error),
	mergedHeads func(ctx context.Context, issue string) ([]string, error), planRole planRoleReader) specs {
	var reviewGit string
	if hostWorkspaces && p.prepareReview != nil {
		reviewGit = resolveReviewGit(p.tools["git"], os.Getenv("PATH"))
	}
	return specs{
		stateDir: cfg.StateDir, project: p.project, instructions: p.instructions, copies: p.instructionsCopies, planGuidance: p.planGuidance, secrets: p.secrets, prompts: p.prompts,
		roleOf:          cfg.RoleOf,
		roles:           cfg.Roles,
		rolePromptFiles: cfg.RolePromptFiles,
		models:          cfg.ListedModels(), planRole: planRole,
		identity: p.identityAs, knownIdentity: p.knownIdentity, repository: p.launchRepository, owner: p.owner, log: log,
		appOwners: p.appOwners(cfg.Runtime.Name), deployed: p.deploymentApps,
		designSteps: cfg.Gates.Steps(), productionCheck: cfg.Projects[cfg.Project].ProductionCheck, slackChannels: cfg.Projects[cfg.Project].SlackChannels,
		runtimeName: cfg.Runtime.Name, plugins: p.plugins,
		commitIssueTrailerRepos: cfg.Projects[cfg.Project].CommitIssueTrailerRepos, same: p.repositories.same,
		backendFor: cfg.BackendFor, hostWorkspaces: hostWorkspaces, ensureWorkspace: p.ensureWorkspace,
		prepareReview: p.prepareReview, reviewGit: reviewGit, reviewCommits: p.reviewCommits,
		roleFile: p.roleFile, controllerRoleFile: p.controllerRoleFile,
		variants: variants, mergedHeads: mergedHeads,
		gitBase: cfg.GitOrigin.Base, paneModes: p.paneModes,
	}
}

// newSupervision is the supervision the boot builds over sup, whose machines hold claims: the
// daemon's configuration, logger and plan, the runtime rt and its repository caches
// (repositoryCachesOf), the supervisor, the claims and their sessions' stored capability reports
// (reportsOfClaims). The state route reads nothing else the boot gives a supervision
// (stateSource); the image probe's report comes after, from run. openSupervision builds the
// daemon's supervision with it and adds what runs the claims, the refresh gate among them, and the
// state fixtures build theirs with it (TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds),
// so a field set here reaches the fixtures as it reaches the daemon's state.
func newSupervision(cfg config.Config, log *slog.Logger, p plan, rt runtime.Runtime, sup *supervisor, claims []supervise.Claim,
	reports []capabilities.Report) *supervision {
	return &supervision{
		cfg: cfg, log: log, plan: p, runtime: rt, supervisor: sup, claims: claims,
		reports: reportsOfClaims(reports, claims), cacheStatuses: repositoryCachesOf(rt),
		reviewRolePods: newReviewRolePods(rt, p.clock.Now, log),
	}
}

// holdReviewDeliveries makes sup's machines and the outbox hold the deliveries to a review role
// whose pod lacks its recorded review commits through s's one record of those holds
// (reviewRolePods): the gate both read (supervise.Deps.DeliveryWaits), the end a machine's
// retirement of its held task gives (supervise.Deps.DeliveryHoldEnds), and the record the outbox
// ends a row's hold in (supervisor.reviewHolds, outbox.releaseReviewHold).
func (s *supervision) holdReviewDeliveries(sup *supervisor) {
	sup.deps.DeliveryWaits, sup.reviewHolds = s.reviewRolePods.waits, s.reviewRolePods
	sup.deps.DeliveryHoldEnds = func(c supervise.Claim, source string) {
		s.reviewRolePods.release(c.Issue, c.Token, source)
	}
}

// cleanSessionStop is what a machine calls once a claim's agent process has ended — a probe
// judged it gone, or a suspension's stop returned (supervise.Deps.SessionGone): it deletes that
// session's registration from the Envoy listener, so the listener reads the session `gone` at
// once instead of holding its issue claims for the whole live window, and
// a message to a released role raises the wake that brings it back rather than being stored for
// a session nothing reads (the role claim stays until the listener's reaper frees it,
// notify.HTTPPublisher.DeleteSession). It runs on the same client the daemon's notices go through
// (listenerCredential.publisher), beside controllerProber, on the same base URL and credential: the
// bearer, or the daemon's own broker token, which the listener takes for this stop of another
// session's registration because it is a Legion daemon's (its daemonCaller).
//
// The machine calls it inside its own decision, under its lock, so the read and the delete run on
// a goroutine of their own, on a context of their own that only cleanSessionStopBudget ends (send):
// not the decision's, which the machine's caller can end the moment the decision returns, and not
// supervision's, which the halt cancels. inFlight is told when the stop starts and, if it counted
// it, when it ends (sessionStopsInFlight says which stops the daemon's stop waits for).
// goneAt, the moment the stop belongs to, is read here, inside the decision, where no lock is
// waited on: for a death before any relaunch (Machine.died calls sessionGone first), and for a
// suspension once the runtime's stop has returned, which both runtimes do only when the process
// has ended, so the process's last heartbeat lands before it.
//
// That delete must never take the registration of the process that replaced the ended one. For
// a death the very decision that asks for the stop goes on to relaunch the claim under the same
// session id (Machine.died); for a suspension a later wake resumes it under that id, which can
// register before the stop's read is answered. Either relaunch registers that id again. So the
// stop names the ended process's own registration — its client instance id, read from the
// listener first (send) — and carries goneAt beside it, and the listener deletes only under
// both. What each condition is for, and why neither alone would do, is on
// notify.DeleteConditions.
//
// The listener keeps the entry when either condition refuses it, so the id rescues no
// registration the moment refuses: a heartbeat whose write lands after the moment, or a listener
// clock ahead of this daemon's, is kept even where the id names the ended process, and that
// session waits for its record to expire.
//
// The read and the delete share one budget, cleanSessionStopBudget, so a listener that never
// answers does not leave the stop in flight for as long as it likes, and nothing else ends them:
// send says why the daemon's stop must not.
//
// A listener that refuses the delete, keeps the registration, or cannot be reached costs the
// session nothing beyond the wait it already had: the registration lapses on its own when its
// record expires (the session bucket's maximum age, 5 minutes by default). With no listener
// configured nothing is told.
func cleanSessionStop(inFlight *sessionStopsInFlight, envoyURL string, credential listenerCredential, log *slog.Logger) func(string) {
	if envoyURL == "" {
		return nil
	}
	stop := sessionStop{sessions: credential.publisher(envoyURL), log: log}
	return func(session string) {
		goneAt := time.Now()
		counted := inFlight.start()
		go func() {
			if counted {
				defer inFlight.end()
			}
			stop.send(session, goneAt)
		}()
	}
}

// roleHolderLookup is the supervisor's read of a role's holder at the Envoy listener
// (supervise.Deps.RoleHolder, notify.HTTPPublisher.RoleHolder), which a forget of a session its
// claim does not hold asks before it clears anything (supervise's mayForget), presenting
// credential. With no listener configured it is nil, and nothing is asked.
func roleHolderLookup(envoyURL string, credential listenerCredential) func(ctx context.Context, role string) (holder, state string, err error) {
	if envoyURL == "" {
		return nil
	}
	return credential.publisher(envoyURL).RoleHolder
}

// sessionStopsInFlight counts the clean stops of session registrations in flight
// (cleanSessionStop), which no decision waits for and the halt does not end. The daemon's stop
// waits for them last, in a final wait (supervision.stop), and that wait is for every clean stop
// started before it began: one sent before the halt, and one sent after it while the daemon's
// stop still waits for the decisions. Each runs to its own budget (cleanSessionStopBudget), so
// one sent late can still be in flight when the stop's budget runs out: run then stops waiting at
// that budget and logs `legion daemon stopped waiting for its work`, whose `deciding` names no
// claim when that stop is all that is left (awaitStop).
//
// A stop started once the final wait has begun is not counted and nothing waits for it: it runs,
// uncounted, to its own budget. A decision can still send one then: a timer the halt did not
// disarm fires its decision on a goroutine of its own, straight into the machine rather than
// through the supervisor the halt closed (Machine.arm), and a death that decision judges sends a
// stop (Machine.died). A sync.WaitGroup has no such cut-off: an Add that starts its count from
// zero while its Wait runs races that Wait, which the race detector reports, and an Add in the
// instant a Done brings the count to zero under a blocked Wait panics. The zero value counts
// nothing and has no wait begun.
type sessionStopsInFlight struct {
	mu    sync.Mutex
	count int
	// waiting is whether the final wait has begun, and drained, made when it begins, is closed
	// once it has and no counted stop is left.
	waiting bool
	drained chan struct{}
}

// start counts one stop, unless the final wait has begun, and reports whether it counted it. A
// stop it counted calls end when it ends.
func (s *sessionStopsInFlight) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting {
		return false
	}
	s.count++
	return true
}

// end is the end of a stop start counted.
func (s *sessionStopsInFlight) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
	if s.waiting && s.count == 0 {
		close(s.drained)
	}
}

// wait begins the final wait, after which start counts no stop, and blocks until every stop
// start counted has ended.
func (s *sessionStopsInFlight) wait() {
	s.mu.Lock()
	if !s.waiting {
		s.waiting = true
		s.drained = make(chan struct{})
		if s.count == 0 {
			close(s.drained)
		}
	}
	drained := s.drained
	s.mu.Unlock()
	<-drained
}

// sessionStop sends this daemon's clean stops, one call of send each; cleanSessionStop says when a
// machine asks for one and what the delete's two conditions keep. It holds what every stop
// shares: the listener client, the log that says what became of each stop, and the budget a
// stop's read and delete share, cleanSessionStopBudget when zero; only a test sets another.
type sessionStop struct {
	sessions *notify.HTTPPublisher
	log      *slog.Logger
	budget   time.Duration
}

// send is the work of the goroutine cleanSessionStop starts, with goneAt the moment the machine
// told it the process had ended: a probe's judgement of a death, or the return of a suspension's
// stop. It reads what the listener holds for the session and then deletes that registration by
// name: one read, one delete, one answer, and nothing is sent twice.
//
// A read the listener does not answer sends no delete at all. The moment is this daemon's own,
// but the instance id is not: a failed read leaves unknown whether the entry names a client
// process, and a delete sent then would rest on the moment alone for an entry that may well name
// one, which is the case where the id is the relaunch's guard against a daemon clock ahead of
// the listener's. An entry the listener answers with no instance id is known to name none, so
// the moment-only delete is the only delete there is, and it is sent. A registration left
// standing lapses when its record expires, the wait the session already had. An answer of no
// registration is the outcome the stop asked for, already reached.
//
// It reports the stop refused, kept or done, one line either way, since no decision reads its
// answer. The listener keeps a registration for three separate reasons — another client
// instance owns it, it was written after the moment, or the delete lost its compare-and-swap —
// so the line says only that it was kept and carries the listener's own words for which
// (SessionDeleted.Reason), beside the two conditions the stop named and the registration the
// read answered with. The registration is what the read saw, not what the delete compared, so
// where the entry changed between the two the line cannot say whose write refused it; where it
// did not, it tells a stop refused for a successor's registration from one refused for the ended
// process's own last heartbeat without asking the listener anything.
//
// Nothing but its budget ends it: not the decision that sent it, and not the daemon's stop, which
// waits for it or leaves it running (sessionStopsInFlight). The halt ends the machines' context,
// but a decision can return just before the halt with its stop still in flight — an idle release
// the workflow's outbox decided on serve's context, not the machines', or an operator's
// suspension a route decided — and a released claim is the one a message's wake acts on. Cut
// short there, its stop would leave the registration standing, and a message to the role would
// be stored for a session that reads nothing, with no wake raised, until the registration's
// record expires.
func (s sessionStop) send(session string, goneAt time.Time) {
	budget := s.budget
	if budget == 0 {
		budget = cleanSessionStopBudget
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	registration, err := s.sessions.ReadSessionRegistration(ctx, session)
	if err != nil {
		s.log.Warn("the Envoy listener did not answer what a dead role's session registration is, so no clean stop was sent",
			"session", session, "error", err)
		return
	}
	if !registration.Registered {
		s.log.Info("the Envoy listener answered no registration of a dead role's session, so none was stopped", "session", session)
		return
	}
	stopped, err := s.sessions.DeleteSession(ctx, session, notify.DeleteConditions{
		ClientInstanceID:   registration.ClientInstanceID,
		NotRegisteredAfter: goneAt,
	})
	if err != nil {
		// A refused delete and an unreachable listener did not stop the session, and an answer
		// that could not be read to its end leaves whether it did unknown; the error says which.
		s.log.Warn("the Envoy listener did not confirm the clean stop of a dead role's session", "session", session, "error", err)
		return
	}
	if !stopped.Deleted {
		s.log.Info("the Envoy listener kept the registration of a dead role's session",
			"session", session, "goneAt", goneAt.UnixMilli(),
			"clientInstanceID", registration.ClientInstanceID, "lastSeen", registration.LastSeen,
			"reason", stopped.Reason)
		return
	}
	s.log.Info("the Envoy session of a role whose process is gone was stopped", "session", session)
}

// start supervises every claim the store holds. A claim with a live locator is re-adopted — its
// process told to the runtime and observed from now on, never launched again. Once every claim has
// its machine, the boot orphan reconciliation has run and settle (the workflow's restore of the
// held catch-ups and its terminal replay, nil without a workflow) has restored those catch-ups and
// applied the stored claims' ready and failure facts, hellos are resolved: a shim reconnecting
// across the restart is admitted by a claim already supervised. The boot settles before any
// hello is admitted because a restart brings every live shim back at once:
// each admitted hello's second resolve, its machine's claim write and the facts that machine
// then applies would compete with the replay for the database and the fact lock, and a boot
// replaying a few hundred claims behind a few hundred hellos ran out of its budget and exited at
// every restart while the shims kept redialing. An unrecorded launch is relaunched only
// after that reconciliation proves any pre-crash pane absent or reaped; a failed listing leaves it
// launch_uncertain until the bounded retry succeeds. The relaunches run after hellos are
// resolved, on a goroutine of their own, so start returns, and the API serves, without waiting for
// any (relaunchUnfinished): every re-adopted claim on another plugin contract is posted its boot
// stale-plugin relaunch (refreshStalePlugins) before any claim is relaunched, but for one whose
// record says its end is decided (recordedDeaths), which is relaunched for that end in the
// unfinished launches' own pass and order, on this daemon's contract; a claim a refused attempt
// leaves stale is retried at the orphan sweep's own cadence
// from then on (reconcileOrphans), not just at this boot pass. A daemon that leaves the controller
// to its operator first stops the controller's claim an earlier
// boot under `controller: daemon` left (stopLaunchedController), which leaves it absent or
// retired. The only controller claim among the unrecorded launches is a
// launch a crash cut short, and by then the stop has retired it, so launchUnfinished would not
// relaunch it: its ReleaseUncertainLaunch acts only on a launch-uncertain claim. Dropping that token
// is a second guard beside that check, so boot does not report the retired claim as an unrecorded
// launch. Before any of that, before the first machine exists, every recorded session name no row
// holds is held (holdRecordedSessions): restore builds each machine with its timers armed, and a
// timer decides on its own goroutine the moment it fires, so a restored claim's deadline could
// otherwise relaunch it into a name the hold had not yet given to no claim, and keep it (review
// round 9 of #4220). Then every claim recording a name it does not hold is suspended
// (suspendSessionConflicts); a restored timer that fires between restore and that suspension
// relaunches its claim into the hold's refusal, which holdRecorded refuses before anything starts
// and charges one launch failure. The steps before the relaunches run on boot; settle and the
// stale-plugin pass run on budgets of their own, since the boot's can be spent by then; and the
// relaunches run on the machines' context. The daemon's stop ends every one of them (run).
//
// The project's pause is read before any claim is restored: the flag holds the open pause
// before any machine exists, so every launch
// this boot makes meets the gate. While the project is paused, the boot then asks the stop of each
// live claim but the controller's that the pause has not stopped (projectPause.askBootStops), and
// the relaunches and the stale-plugin pass below meet the gate, so the boot launches nothing but
// the controller (R5). A boot that cannot read the pause, or cannot ask those stops, does not
// start: it would launch roles a pause holds.
func (s *supervision) start(boot context.Context, settle func() error) error {
	var open store.Pause
	paused := false
	if s.pauses != nil {
		var err error
		if open, paused, err = s.pauses.service.Load(boot); err != nil {
			return fmt.Errorf("read whether the project is paused: %w", err)
		}
		// Before any claim is restored, so the machines that park a launch again stop its
		// resume's clock after this has started it (projectPause.startStoppedResumeClocks).
		if err := s.pauses.startStoppedResumeClocks(boot); err != nil {
			return err
		}
	}
	if err := s.holdRecordedSessions(boot); err != nil {
		return err
	}
	unfinished, err := s.supervisor.restore(boot, s.claims)
	if err != nil {
		return err
	}
	if paused {
		if err := s.pauses.askBootStops(boot, open); err != nil {
			return fmt.Errorf("ask the stops of pause %d: %w", open.ID, err)
		}
	}
	if s.cfg.ControllerLaunch != config.ControllerLaunchDaemon {
		if err := s.stopLaunchedController(boot); err != nil {
			return err
		}
		controller := claim.ControllerToken(s.plan.project)
		unfinished = slices.DeleteFunc(unfinished, func(token claim.Token) bool { return token == controller })
	}
	if err := s.suspendSessionConflicts(boot); err != nil {
		return err
	}
	pruneAllBut(runtime.SecretsDir(s.cfg.StateDir), s.claims, s.log)
	reconciled := s.reconcileBootOrphans(boot)
	if !reconciled {
		for _, token := range unfinished {
			s.log.Warn("supervise: unrecorded launch remains uncertain; not relaunching", "claim", token)
		}
	}
	if settle != nil {
		if err := settle(); err != nil {
			return err
		}
	}
	close(s.supervisor.restored)

	observations, err := s.runtime.Observe(s.supervisor.ctx)
	if err != nil {
		return fmt.Errorf("observe the runtime: %w", err)
	}
	s.wg.Add(3)
	go func() {
		defer s.wg.Done()
		for observation := range observations {
			s.supervisor.post(observation.Locator.Claim, supervise.RuntimeObservation{Observation: observation})
		}
	}()
	s.supervisor.pumping.Store(true)
	go func() {
		defer s.wg.Done()
		s.pump()
	}()
	go func() {
		defer s.wg.Done()
		// The sweep runs on a goroutine of its own beside the machines for supervision's life, so
		// it takes a hold mark of its own.
		s.reconcileOrphans(store.ForConcurrentWorker(s.supervisor.ctx))
	}()
	s.endPluginRounds(s.claims)
	// A claim whose record says its end is decided is relaunched for that end in the boot's pass
	// over the unfinished launches, in their order (relaunchUnfinished), and that launch is on this
	// daemon's contract; a stale-plugin relaunch posted to it first would raise its launch outside
	// that order and leave the turn the pass reserves it spent. The orphan sweep's own stale-plugin
	// posts pass over a claim whose relaunch waits (parkedWakes), so this is the one post to skip.
	deaths := recordedDeaths(s.claims)
	s.bootStalePlugins(slices.DeleteFunc(slices.Clone(s.claims), func(c supervise.Claim) bool { return slices.Contains(deaths, c.Token) }), stalePluginBootBound())
	if len(deaths) > 0 {
		s.log.Info("supervise: the previous daemon found these claims' processes dead and their relaunches waiting; this boot raises each relaunch again",
			"claims", len(deaths))
	}
	if len(unfinished) > 0 || len(deaths) > 0 {
		s.relaunchUnfinished(unfinished, deaths, reconciled)
	}
	return nil
}

// bootStalePlugins is the boot's stale-plugin pass (refreshStalePlugins, trigger "boot") over
// claims, the claims the boot restored but those its pass over the unfinished launches relaunches
// for a recorded death (recordedDeaths). It reads the plan of a claim's issue, and the boot's
// budget can be spent by now: the replay before it runs on a budget of its own, since the boot's
// would end it (run). So it runs on the machines' context, which the daemon's stop ends as it ends
// the boot, with a hold mark of its own. The API starts only once it returns, so it is bounded as
// a whole by bound (stalePluginBootBound at the boot), whatever the fleet's size. A daemon that
// cannot relaunch onto a plugin writes its boot line for each stale claim the pass read within
// that bound; one line names how many it did not read, and the next sweep reads them.
func (s *supervision) bootStalePlugins(claims []supervise.Claim, bound time.Duration) {
	pass, end := context.WithTimeout(store.ForConcurrentWorker(s.supervisor.ctx), bound)
	defer end()
	s.refreshStalePlugins(pass, claims, "boot")
}

// endPluginRounds takes every claim this boot restored out of the plugin update round an earlier
// daemon left on it, whatever state the claim is in (supervise.PodUpdateEnded, endPodUpdate).
// Nothing of this release opens a plugin round — the stale-plugin lane replaces a stale process
// and asks its worker nothing (supervise's refreshPlugin, relaunchStale) — but the daemon this
// one replaces could, and a round nobody ends holds the claim's next task behind it for ever:
// the round's own answer is what releases that task, and no sweep of this release opens, carries
// or ends a plugin round at all (reconcilePodUpdates reads pod rounds). So the boot ends them,
// once, over the claims it read from the store.
//
// The end takes the claim out of the round whole: the ask the round left unread goes, every
// round field goes, the claim is written, and the task the round was holding back is sent
// (supervise's endPodUpdate, leaveRound). A claim with no agent is sent nothing by that last
// step and needs nothing more — sendPending hands nothing to a claim that is not ready or idle
// — so the suspended and the failed claims of a round are served by this same post.
//
// It runs before the stale-plugin pass rather than after it, and one machine's inbox is FIFO
// (supervisor.inbox: "unbounded … and in order, so a claim sees its events as its sources
// reported them"), so the StalePlugin that pass posts a moment later is decided behind this
// end. That is what makes the order right: the refresh's own decision reads a claim already out
// of its round. The pass's skip is by round kind for the same reason (refreshStalePlugins): this
// pass walks the boot's own reading, where the round still stands, and the refresh pass reads each
// claim as its machine last published it, which still shows the round until the machine has
// decided this end, so either pass can find the round standing.
//
// A retired claim is posted nothing it needs: its round went with it (supervise's retire calls
// clearUpdate), and the end is ignored in that state anyway. A worker that answers such a round
// after this boot — a turn that was in flight when the daemon restarted — is refused as
// supervise's podUpdateSignalled already refuses an answer for a round its claim is not in:
// nothing is recorded, and the claim is neither failed nor retired for it.
//
// One line is written for the pass, with the number of claims it found, because that number is
// what an operator reads this boot's inheritance by; a daemon that finds none writes nothing,
// which is every boot after the release that deleted the round.
func (s *supervision) endPluginRounds(claims []supervise.Claim) {
	found := 0
	for _, c := range claims {
		if !c.InPluginRound() {
			continue
		}
		found++
		s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: c.UpdateRound})
	}
	if found > 0 {
		s.log.Info("supervise: an earlier daemon left these claims in a plugin update round; this boot takes each of them out of it",
			"claims", found)
	}
}

// refreshStalePlugins posts StalePlugin to every live claim whose recorded plugin contract is not
// this daemon's — an earlier daemon's, or none at all, at the first boot on this release, or one a
// prior relaunch attempt the tree lifecycle or the store refused left stale (launch returns such a
// refusal before the claim's state, locator, or contract change). Trigger says which pass is
// posting: "boot", once over the restored claims before any of them is relaunched
// (relaunchUnfinished runs after this); "sweep", at every orphan sweep's own cadence, over the
// claims it already reads each tick, so a relaunch the boot pass could not complete is retried
// without waiting for the next restart. refreshPlugin's own re-check makes a re-post for a claim a
// prior attempt already moved on — relaunched, or registered current — a no-op. A claim still
// launching is left to its own registration, which decides the comparison the moment it arrives,
// so only the four states whose process has registered are read.
//
// A claim whose launch installs no plugin is never posted, whatever contract it records and
// round or no round (noPluginInstall). A relaunch is the lane's whole act, and for such a claim
// the relaunch cannot work: a Claude Code role's plugin under Kubernetes is the worker image's
// own claude-envoy, which no install reaches, so the launch keeps the pod the claim already runs
// in, the process comes back on that same plugin, registers the same contract again, and the next
// registration is the second relaunch in a row — which staleRegistration would charge, until the
// launch budget fails the claim. The contract decides nothing: a claim at this release's own
// contract is as unreachable by an install as one below it, and the next bump would walk exactly
// that claim to failed. Nothing here can move such a worker's plugin; a new image can, which the
// pod its issue gets after its idle release carries: a pod on an older image opens no update round
// and keeps working. So it is left running, and where a round over its pod
// does open, for drift that breaks the pod, it is asked that round like any other worker, on its
// role's own Envoy topic (supervision.openPodUpdate). staleRegistration
// accepts such a registration and charges it nothing, for the same reason
// (supervise.Deps.NoPluginInstall).
//
// A claim in a pod round is passed over and a claim in a plugin round is not. That term is the
// lane's own rather than this pass's: staleForTheLane holds it and says what each kind of round
// reads as and why, because the count of what the lane has left must name the claims this pass
// posts and no others (claimsToRefresh).
//
// A daemon that cannot relaunch onto a plugin (PluginRelaunchable false: Kubernetes with no
// plugin pair known) posts nothing; it logs one Error line per stale claim at boot only — a sweep's
// finding would only repeat a line the boot already wrote, since nothing relaunchable has changed
// in between.
//
// Every claim it does post takes a credit of the refresh gate but the two named below, and a
// claim the gate refuses is not posted at all (supervise.RefreshGate).
// That is what holds the lane to one minute of the daemon's wake pacing: the gate grants K
// credits, K the rate, and the next sweep — a minute later, by which time this sweep's
// admissions have had their turns — posts the next K. Nothing of the refresh is lost by a
// refusal, since this pass re-reads every stale claim at every sweep, which is why the refused
// claim is passed over in silence rather than remembered anywhere. The admission is taken
// before the post, never after the machine has decided, so a refresh in flight is counted: the
// gate counts every credit it has granted and not had back (supervise.RefreshGate, its rule of
// return). The pass gives back the credit of a post the supervisor drops, because no machine ever
// decides that post (supervisor.post). Before any of this the gate is corrected: it takes back
// each credit, granted before its previous correction, that the machine holding it no longer
// holds for a launch of the lane still owed on it, which is the backstop for a credit lost to a
// path that gives none back, and then sets its count from the refresh wakes the machines' views
// show waiting — the lane's own kind, the one kind only this lane parks
// (supervise.WakePluginRefresh, parkedWakes) — or leaves it at the credits out, whichever is
// more. Every such wake holds a credit, so the reading is above the credits out only by the lag
// of a view a machine has not stored yet. The boot pass corrects an empty gate, which is what a
// restart leaves: no machine of this daemon holds a wake yet, so the reading is zero and the
// fleet's refresh starts with every credit free (supervise.RefreshGate.Correct).
//
// A claim whose machine already holds a waiting wake is passed over before the gate is asked at
// all, read from the same snapshot the correction counts (parkedWakes). The machine decides such
// a claim nothing — refreshPlugin returns over a claim that already holds a wake of any kind, and
// gives back whatever credit the post carried — so asking for one here would spend an admission
// on a claim that raises no relaunch, and spend it for most of the pass, since the machine's
// release lands only when its own goroutine decides the post. At a fleet's worth of stale claims that is
// the lane admitting the K claims it already has waiting and none of the ones it has not, which
// is the drain this change exists to shorten standing still for a sweep.
//
// A claim in a turn is posted with no credit at all, for that same reason read at the other
// end: its relaunch takes no wake now. The machine holds it for the turn's end
// (holdStaleRelaunch), and the relaunch that end runs asks the gate for a credit of its own
// (supervise's refreshPlugin), which is the design requirement R2 states — "A claim in a turn
// takes no admission; its turn's end asks the gate, so it is relaunched then if a credit is
// free and at the next sweep otherwise" (afterTurn).
// Admitted here instead, such a claim would spend one of the K on a relaunch that raises no
// wake, and spend it until the machine's release landed, which is after this pass has walked
// every claim; and a turn is minutes while the sweep is one, so the same claim would spend one
// at every tick of its turn. The tail is where that bites hardest: a refreshed idle claim
// leaves the stale set while a working one stays in it, so the set grows richer in claims in a
// turn as the wave drains, and the last idle stragglers would wait sweeps behind credits that
// raised nothing.
//
// Every term of the lane is read of each claim as its machine last published it
// (supervise.Machine.Published), not as claims holds it: claims says which claims to walk. A
// sweep reads them before its orphan reconciliation, which under Kubernetes lists every Sandbox,
// so by the time this pass walks them a claim can have been suspended, failed or retired, had its
// relaunch start, started a turn, or registered this daemon's contract. A credit posted to such a
// claim comes back only as its machine decides the post, which a machine deciding something else
// first holds until that decision ends — a relaunch waits minutes for its pod — and until then the
// gate counts it out and this pass refuses every claim after it: the lane spends the credit on
// nothing for a sweep or more. The published claim is the one the machine
// decides the post against unless a decision lands in between, so what is left of that window is
// one decision long rather than a reconciliation long.
//
// The skip of a claim in a turn is as imperfect as the parked skip above, and costs what that one
// costs. The machine decides the post as the claim stands when the post reaches it: a claim read
// idle can have started a turn by then, and one read working can have ended it. The first is
// posted a credit the machine gives straight back (refreshPlugin, endRefreshLane) and is
// relaunched at that turn's end or at a later sweep; the second is posted none, and its machine
// asks the gate for a credit of its own as it decides the post (refreshPlugin's guard), so it is
// relaunched then if a credit is free and at the next sweep otherwise.
//
// One line is written for the refusals of a pass, naming how many claims are left for a later
// sweep, rather than one per claim: a boot over a fleet of several hundred refuses hundreds at
// every tick of the sweep, and a line each would bury the log the operator reads the wave from.
// A claim in a turn is in none of that count: nothing refused it, and it is left to no later
// sweep of this pass but to the end of its own turn.
//
// A claim whose read of whether its launch installs a plugin fails is decided nothing by this
// pass: no relaunch is posted and no line says it is stale, since nothing established either.
// One Warn line names the claim and the read's error, and the next sweep reads it again. Each
// read is bounded on its own (stalePluginReadBound), whatever the pass's context allows. A read
// that fails because ctx ended, the daemon stopping, says nothing of the store: the pass writes
// no line for it and ends there, since no sweep follows a stop.
//
// The project controller's claim is posted whatever the gate holds, and takes no credit: its
// relaunch is exempt from the pacing altogether (supervise's reserveWake, claim.IsController), so
// it holds none of what the gate counts, and it is the one session an operator's own reading of a
// running wave relies on. It is posted mid-turn as well, since its turn is never waited out
// (refreshPlugin).
//
// A claim the replacement hold holds is posted with no credit too (supervise.ReplacementHold, read
// once over the published claim with the store row's report merged in where the two are at the
// same launch, withRowActivity): a claim in a turn, whose relaunch takes no wake until that turn's
// end, where it asks the gate itself, and a claim whose process's report holds its refresh — a
// report that names work of the process's own running, no report since its last turn began, or
// none at all. Its machine reads the report again from the store and holds the refresh, so a
// credit taken for it would be one of the K spent on a claim that raises nothing, while a settled
// claim behind it waits a sweep. The pass reads the report for its pacing alone: the machine
// decides from its own read.
//
// A pass that posts at least one claim writes one line naming its trigger and how many claims it
// posted, with a credit and with none: the operator's sign that the lane still has claims, held
// ones among them, and a reader's sign that a sweep ran.
func (s *supervision) refreshStalePlugins(ctx context.Context, claims []supervise.Claim, trigger string) {
	parked, refreshes := s.parkedWakes()
	s.refreshGate.Correct(refreshes)
	refused, posted, credited := 0, 0, 0
	left := 0
	for i, row := range claims {
		if ctx.Err() != nil {
			left = len(claims) - i
			break
		}
		c := row
		if m, supervised := s.supervisor.Machine(row.Token); supervised {
			c = withRowActivity(m.Published(), row)
		}
		// A claim a parked wake holds is passed over before its read on a daemon that can relaunch
		// onto a plugin: nothing below posts it. A daemon that can relaunch onto none still reads
		// every claim, and logs a read that fails (TestTheStalePluginPassLogsAFailedReadOnlyWhileTheDaemonRuns).
		if s.plan.pluginRelaunchable && parked[c.Token] {
			continue
		}
		stale, err := s.laneTakes(ctx, c)
		if err != nil {
			if ctx.Err() != nil {
				left = len(claims) - i
				break
			}
			s.log.Warn("supervise: the stale-plugin pass could not read whether this claim's launch installs a plugin, so it decides nothing for the claim; the next sweep reads it again",
				"claim", c.Token, "trigger", trigger, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion(), "error", err)
			continue
		}
		if !stale {
			continue
		}
		if !s.plan.pluginRelaunchable {
			if trigger == "boot" {
				s.log.Error(supervise.NoPluginSourceMessage,
					"claim", c.Token, "incarnation", c.Locator.Incarnation, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion())
			}
			continue
		}
		// The posts that take no credit, each for the reason above it: the controller's claim,
		// whose relaunch is outside the pacing the gate bounds, and a claim the replacement hold
		// holds, for its turn or for its process's report.
		report := supervise.ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, Kinds: c.ActivityKinds}
		if claim.IsController(c.Role, c.Issue, c.Tree) || supervise.ReplacementHold(c, report, nil) != supervise.HoldNone {
			if s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger}) {
				posted++
			}
			continue
		}
		credit := s.refreshGate.Admit()
		if credit == nil {
			refused++
			continue
		}
		if s.afterRefreshAdmit != nil {
			s.afterRefreshAdmit(c.Token, credit)
		}
		if !s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger, Credit: credit}) {
			credit.Release()
			continue
		}
		posted++
		credited++
	}
	if refused > 0 {
		s.log.Info("supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep",
			"claims", refused, "trigger", trigger)
	}
	if posted > 0 {
		s.log.Info("daemon: the stale-plugin pass posted its claims",
			"trigger", trigger, "posted", posted, "credited", credited, "uncredited", posted-credited)
	}
	// A pass whose own bound ended (bootStalePlugins) says how many claims it left unread; a pass
	// the daemon's stop ended says nothing, since no sweep follows a stop.
	if left > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.log.Warn("supervise: the stale-plugin pass's bound ended before it read every claim; the next sweep reads the rest",
			"claims", left, "trigger", trigger)
	}
}

// raiseStaleRefresh posts token's claim its stale-plugin refresh, with trigger and no credit of the
// refresh gate, where the stale-plugin lane takes the claim by the pass's own rule: the API's
// raise (api.Options.RaiseStaleRefresh), which internal/api's activity route calls with trigger
// `activity` after each settled report of a stale claim, the report that the work its automatic
// refresh waits for has ended (supervise.ReplacementHold).
//
// It reads the claim as its machine last published it (supervise.Machine.Published, which waits
// for no decision) and posts only a claim the pass would post (laneTakes), on a daemon that can
// relaunch onto a plugin at all (plan.pluginRelaunchable). It reads no turn state and no report:
// the machine decides the post as it decides the pass's (refreshPlugin), holding the refresh of a
// claim in a turn for that turn's end (holdStaleRelaunch) and replacing an idle one where nothing
// its process reported runs. The post carries no credit: a report is one claim's, outside the pass
// whose pacing the credits are, and the machine asks the gate itself where it lets the replacement
// through. A claim already holding a wake is posted all the same, and its machine decides the post
// nothing (refreshPlugin).
//
// ctx is the reporting request's own. A read of whether the claim's launch installs a plugin that
// fails decides nothing: nothing is posted, one Warn line names the claim and the read's error
// unless ctx ended, and the lane's next sweep reads the claim again (refreshStalePlugins).
func (s *supervision) raiseStaleRefresh(ctx context.Context, token claim.Token, trigger string) {
	if !s.plan.pluginRelaunchable {
		return
	}
	m, supervised := s.supervisor.Machine(token)
	if !supervised {
		return
	}
	c := m.Published()
	takes, err := s.laneTakes(ctx, c)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("supervise: the stale-plugin raise could not read whether this claim's launch installs a plugin, so it posts nothing; the next sweep reads it again",
				"claim", token, "trigger", trigger, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion(), "error", err)
		}
		return
	}
	if !takes {
		return
	}
	s.supervisor.post(token, supervise.StalePlugin{Claim: token, Trigger: trigger})
}

// laneTakes is whether the stale-plugin lane takes c, read through the lane's one predicate over
// this deployment's configuration (staleForTheLane, noPluginInstall): the rule the pass and the
// raise both read (refreshStalePlugins, raiseStaleRefresh), so neither can read it differently
// from the other. Its read of whether c's launch installs a plugin is bounded on its own
// (stalePluginReadBound), whatever ctx allows, and one that fails is the error.
func (s *supervision) laneTakes(ctx context.Context, c supervise.Claim) (bool, error) {
	return staleForTheLane(ctx, c, func(ctx context.Context, c supervise.Claim) (bool, error) {
		read, end := context.WithTimeout(ctx, stalePluginReadBound())
		defer end()
		return noPluginInstall(read, s.cfg, s.backends, c)
	})
}

// staleForTheLane is the stale-plugin lane's own stale claim, in the five terms its three readers
// read alike: a recorded session, a process that holds a capability, a recorded plugin contract
// that is not this daemon's, no pod update round, and a launch that installs a plugin at all.
// The readers are the pass that posts the lane's relaunches (refreshStalePlugins), the raise a
// stale claim's settled report makes (raiseStaleRefresh), and the count of what the lane still has
// to do (claimsToRefresh), and they are one predicate because a term added to one of them alone
// makes the count name work the lane never does or hide work it will — which is the one thing the
// count exists not to do — or has a report relaunch a claim the pass leaves to another replacement.
//
// A claim in a pod round is out of the set, whatever contract it records (InPodRound). That
// round is carrying it, and the process is replaced when the round ends (reconcilePodUpdates),
// so a StalePlugin post would relaunch mid-turn a claim the round is waiting on and take the
// pod's replacement its answer; the count says the same, because a claim the pass will not
// post is not work the lane has left.
//
// A claim in a plugin round is in the set, and the term is by round kind for that reason. The
// boot's own de-round pass has posted such a claim its end a moment before the refresh pass
// runs (endPluginRounds), and one machine's inbox is FIFO, so that end is decided ahead of the
// post and the machine sees a claim in no round at all. What that pass reads is each claim as its
// machine last published it, which still shows the round until the machine has decided that end,
// and the count reads the claims the store holds, where the round stands until that end's own
// write. So a term of "in any round" would pass over exactly the claims the de-round pass has just
// freed and leave each of them a sweep — a whole minute, and a credit of the gate each — behind
// the rest of the fleet, and would have the count hide that work at the one moment it exists to
// be read: a boot over a fleet an earlier daemon left mid-round. A claim whose plugin round is
// somehow still standing when its machine takes the post is decided nothing wrong by it either:
// refreshPlugin relaunches it, and no plugin round holds a relaunch back, since the ask that did
// was deleted with the round. A claim that left its round at a registration speaking this
// daemon's contract (supervise's endCurrentPluginRound) is no longer stale at all, and the
// contract term above passes over it.
//
// noPluginInstall nil is every launch installing a plugin, which only a source a test builds by
// hand holds: serve gives the state's source the rule over this deployment's configuration, and
// the lane's own pass and its raise read it over the same configuration at every call (laneTakes),
// so no daemon reads this term as nil, a tmux daemon included (noPluginInstall, serve, laneTakes).
// The install term is read last, under ctx, once the cheap terms find c stale: it can read the
// plan of c's issue.
//
// A read of whether c's launch installs a plugin that fails is the error, and the claim is then
// neither in the set nor out of it: each reader decides nothing of it and says why, the pass and
// the raise each in a line of its own and the count by ending the state's read with the error.
func staleForTheLane(ctx context.Context, c supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (bool, error) {
	if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !supervise.HoldsCapability(c.State) || c.InPodRound() {
		return false, nil
	}
	return supervise.InstallsPlugin(ctx, c, noPluginInstall)
}

// claimsToRefresh is how many of claims the stale-plugin lane still has to relaunch onto this
// daemon's plugin, which the state serves as `claimsToRefresh` (api.State.ClaimsToRefresh,
// contract 73): a reader of a running wave can then tell what the lane has left from what it
// has already admitted into the pacing, which `wakesWaiting` alone cannot say now that the gate
// holds no more than a minute of that pacing at a time.
//
// The set is the one refreshStalePlugins walks, read through that pass's own predicate and the
// whole of it (staleForTheLane), so no claim the pass would post is left out of this count and
// none it passes over is named by it. It is computed here, where the lane's own rule lives,
// rather than in internal/api, which does not own that rule and which cuts the body to its caller
// only after it is built (api's stateFor).
//
// A claim in a turn is counted, for the same reason the pass posts it: the lane has it left to
// refresh, its relaunch is raised at that turn's end (supervise's holdStaleRelaunch, afterTurn),
// and a count that left it out would read as a drained lane over a fleet still working.
//
// Whether this daemon can relaunch onto a plugin at all is deliberately not a term of it
// (plan.pluginRelaunchable). On a daemon that cannot, the pass posts nothing and writes one
// Error line per stale claim at boot, and this count is what that gap costs, standing at the
// claims the lane cannot act on beside those lines. A count zeroed there would read as a lane
// with nothing left, which is the one thing such a daemon is not.
//
// A claim whose read of the plan fails is the error, and no count: State runs inside its
// snapshot's transaction, which a failure of the server has already ended, so the read ends there
// with the error that ended it rather than at the next read of the snapshot, which would fail on
// the aborted transaction and hide the cause.
func claimsToRefresh(ctx context.Context, claims []supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (int, error) {
	left := 0
	for _, c := range claims {
		stale, err := staleForTheLane(ctx, c, noPluginInstall)
		if err != nil {
			return 0, err
		}
		if stale {
			left++
		}
	}
	return left, nil
}

// parkedWakes is every claim of this daemon whose machine holds a waiting wake of any kind,
// with the refreshes of that same reading counted beside it: the two answers the refresh pass
// needs come from one walk of the published views, so the claims it passes over and the count
// it puts the gate right from are of one instant rather than of two (waitingWakes; the pass
// makes the gate's own correction with this count, supervise.RefreshGate.Correct).
//
// Every kind is in the set, not the lane's own: what the pass reads it for is whether the machine
// would decide this claim anything, and refreshPlugin decides a claim that holds a wake of any
// kind nothing at all. The count beside it is the lane's own kind alone, because those are the
// wakes the gate bounds, and each holds a credit. A launch of the lane that waits outside the
// pacing — held by the pause's gate, parked at its issue pod's start gate, or a retry — is in no
// view as a waiting wake, and the credit it keeps is what the gate counts for it.
//
// The reading is of the views each machine last published, so it lags a decision in flight in both
// directions (Machine.WaitingWake): a claim whose wake was parked a moment ago can be missing from
// it, and one whose wake has just run can still be in it. The first costs nothing here: it is a
// post the machine answers by giving its credit straight back. The second is a claim the pass
// leaves to the next sweep, a minute later, and it can make the count one more than the credits
// out, which admits one fewer until then (supervise.RefreshGate.Correct).
func (s *supervision) parkedWakes() (map[claim.Token]bool, int) {
	parked := map[claim.Token]bool{}
	refreshes := 0
	for _, wake := range s.waitingWakes() {
		parked[wake.Claim] = true
		if wake.Kind == supervise.WakePluginRefresh {
			refreshes++
		}
	}
	return parked, refreshes
}

// noPluginInstall is c's launch installing no plugin at all, whatever contract the claim records:
// the runtime is Kubernetes and the claim's role runs on Claude Code, whose plugin there is the
// worker image's own claude-envoy. No install reaches it (specs.stalePluginInstall installs none
// for that backend, and no npm install reaches the image's own) and no relaunch moves it, because
// the launch keeps the pod the claim already runs in: only a new image carries another
// claude-envoy, which the pod its issue gets after its idle release brings.
//
// Under tmux a Claude Code role is exempt from nothing. Its pane loads the claude-envoy held at
// LEGION_CLAUDE_PLUGIN_DIR (resolveClaude; tmux's ClaudeLaunch, whose MCP configuration and
// plugin argument every launch writes afresh), so a relaunch once that pane's turn ends brings
// the worker up on whatever that directory holds now, exactly as an Oh My Pi pane comes back on
// the plugin installed on the daemon's host. No tmux launch installs a plugin for any backend
// (specs.stalePluginInstall), so a relaunch is the whole of the lane there — and for this role
// it is enough.
//
// It is one rule read in three places, each of which would otherwise act on a claim no install
// of this deployment can move: this package's own stale-plugin lane (staleForTheLane, which its
// pass and its raise read through laneTakes); the machine's stale registration, which supervise
// cannot decide for itself because a role's backend is the daemon's configuration
// (supervise.Deps.NoPluginInstall, handed this same function); and the API's stale-caller
// refusal, which would otherwise hold such a worker's grants and its handoff_complete on a
// relaunch that never comes (api.Options.NoPluginInstall, api's staleClaim). The harness is
// backends' for c's issue (roleBackends); nil reads worker_backends alone. backends reads the
// issue's plan only for a role worker_backends puts on Claude Code that is none of Legion's, the
// one case where a role of the plan, which runs on Oh My Pi, changes the answer, and it reads it
// under ctx, the context of the call that asks, so each reader asks this only of a claim the cheap
// terms of the stale-plugin rule find stale (supervise.StaleRefusesCalls, staleForTheLane). A
// caller that holds a transaction of the store hands in backends that read through it
// (stateNoPluginInstall): the pool refuses such a caller a second connection
// (store.ErrNestedAcquire).
//
// A read of the issue's plan that fails is the error, and the answer beside it says nothing of
// the claim: no reader takes it as a claim an install moves or as one no install moves. Each logs
// the error once, or returns it, and decides nothing on it — no call refused, no relaunch posted,
// no registration charged, no count made — and asks again at its next call or pass
// (staleForTheLane, supervise.StaleRefusesCalls, supervise's staleRegistration).
func noPluginInstall(ctx context.Context, cfg config.Config, backends roleBackend, c supervise.Claim) (bool, error) {
	if cfg.Runtime.Name != "kubernetes" {
		return false, nil
	}
	if backends == nil {
		backends = roleBackends(cfg.BackendFor, nil)
	}
	backend, err := backends(ctx, c.Issue, c.Role)
	if err != nil {
		return false, err
	}
	return runtime.Of(backend) == runtime.BackendClaude, nil
}

// stateNoPluginInstall is noPluginInstall as the state's count asks it (source.noPluginInstall):
// inside the state's snapshot, so the plan of a claim's issue is read through tx, the snapshot's
// own transaction, and never on a connection of its own (planRoleIn).
func stateNoPluginInstall(cfg config.Config) func(context.Context, pgx.Tx, supervise.Claim) (bool, error) {
	return func(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
		return noPluginInstall(ctx, cfg, roleBackends(cfg.BackendFor, planRoleIn(tx)), c)
	}
}

// paneDataDirs is where a claim's own agent keeps the data of the harness it runs, as the
// runtime that launched it names them (supervise.Deps.PaneDataDirs, runtime.PaneDataDirsNamer):
// the tmux runtime's pane user's HOME and XDG_DATA_HOME, and a Claude Code claim's own Claude
// Code directory. The backend is the one the deployment's configuration names for the claim's
// role (config.Config.BackendFor) alone, and nothing the claim records, so it is composed here,
// where both are known. A role an issue's plan defines runs on Oh My Pi whatever that names
// (roleBackends, which noPluginInstall reads), so where a deployment's worker_backends puts a role
// of that name on Claude Code, the directories also hold that claim's own Claude Code directory,
// which no launch of the claim reads. It is nil for a runtime that names no such directories —
// the Sandbox runtime, and the tmux runtime of a deployment that runs its panes as the daemon's
// own user — and the supervisor then refuses no registration by where its session file stands.
func paneDataDirs(rt runtime.Runtime, cfg config.Config) func(supervise.Claim) []string {
	namer, names := rt.(runtime.PaneDataDirsNamer)
	if !names {
		return nil
	}
	return func(c supervise.Claim) []string {
		return namer.PaneDataDirs(c.Token, cfg.BackendFor(c.Role))
	}
}

// podStarts is the gate the machines of this daemon start their roles' processes through
// (supervise.Deps.PodStarts): one per daemon, on the machines' own clock,
// under the Kubernetes runtime alone, where every role of an issue runs in the issue's one pod
// under one memory limit. tmux runs each role in a pane of the host's, with no pod for two loads
// to meet in, so it gets none and no start waits.
func podStarts(cfg config.Config, clock supervise.Clock) *supervise.PodStarts {
	if cfg.Runtime.Name != "kubernetes" {
		return nil
	}
	return supervise.NewPodStarts(clock)
}

// reconcileBootOrphans retries only the boot reconciliation, boundedly. A listing error does not
// prove an unrecorded launch's pane is gone, so callers must not launch the claim again until this
// returns true. Each attempt reads the claims as they are now: a later retry must know the claims
// suspended or retired since boot as they are, not as the boot read them. It reads the live claims
// alone (store.LiveClaims): the runtime is told of every claim that is not retired (knownClaims).
func (s *supervision) reconcileBootOrphans(ctx context.Context) bool {
	for attempt := 1; attempt <= bootOrphanReconcileAttempts; attempt++ {
		claims, err := s.supervisor.LiveClaims(ctx)
		if err == nil {
			err = s.runtime.ReconcileOrphans(ctx, knownClaims(claims), 0)
		}
		if err == nil {
			return true
		}
		if attempt == bootOrphanReconcileAttempts {
			s.log.Warn("reconcile orphans at boot left panes uncertain", "attempts", attempt, "error", err)
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		s.log.Warn("reconcile orphans at boot failed; retrying", "attempt", attempt, "error", err)
		timer := time.NewTimer(bootOrphanReconcileRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

// reconcileOrphans ends, every sweep interval, whatever the runtime holds that belongs to none of
// the claims the daemon has not retired, once it has idled past the grace, releases each hold a
// pod replacement put on a claim's process whose act the runtime reads as not made
// (reconcilePodReplacementHolds), re-posts StalePlugin for every live claim whose contract still
// differs — the retry a relaunch the boot pass (refreshStalePlugins) could not complete needs —
// tells the owner of each claim whose refresh its machine holds past the limit
// (tellHeldRefreshes), carries every update round a step (reconcilePodUpdates), ends the turn of
// every claim whose agent has stopped stepping (backstopStalledTurns), and tells the workflow of
// every phase worker that nothing will prompt (tellSilentPhaseWorkers). All six ride the sweep
// because it is the one periodic pass that already reads the claims, rather than running a timer
// of their own; its minute is far below the smallest backstop bound a configuration can hold, and
// far below the floor under `worker_silence_minutes`. Every one of them takes the one list
// sweepClaims reads.
func (s *supervision) reconcileOrphans(ctx context.Context) {
	ticker := time.NewTicker(s.plan.orphanSweep)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		claims, err := s.sweepClaims(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("reconcile orphans: read the claims", "error", err)
			}
			continue
		}
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		s.reconcilePodReplacementHolds(ctx, claims)
		s.refreshStalePlugins(ctx, claims, "sweep")
		s.tellHeldRefreshes(ctx, claims)
		s.reconcilePodUpdates(ctx, claims)
		s.backstopStalledTurns(ctx, claims)
		s.tellSilentPhaseWorkers(ctx, claims)
	}
}

// sweepClaims is the minute sweep's list of claims, which every consumer of the sweep takes: every
// claim live at the read, through claims_live (store.LiveClaims), and a retired entry for each
// machine the supervisor holds when that read returns whose token the read lacks, carrying the
// identity its machine publishes (project, tree, issue, role, generation) and no step and no
// activity of its own, all in token byte order.
//
// A token the read lacks was retired at the read, or made after it, so a claim made during the
// read can appear a sweep early, as a retired entry. The orphan reconciliation knows every claim
// that is not retired (knownClaims), the plugin refresh and the replacement recovery judge each
// token by its machine as it stands when they run (refreshStalePlugins, finishReplacements), the
// hold recovery reads each entry's hold and, where it differs, the hold its token's machine
// publishes when it runs (reconcilePodReplacementHolds), so a machine-only entry, which carries
// none, is judged by its machine, and the stall backstop and the silence pass judge each claim by
// its listed state, so they pass a machine-only entry over as they pass over a retired claim. A
// claim retired at the read and retried during the reconciliation is refreshed in that same
// sweep: the list names its token, and the refresh judges it by its machine.
func (s *supervision) sweepClaims(ctx context.Context) ([]supervise.Claim, error) {
	live, err := s.supervisor.LiveClaims(ctx)
	if err != nil {
		return nil, err
	}
	machines := s.supervisor.supervised()
	listed := make(map[claim.Token]struct{}, len(live)+len(machines))
	for _, c := range live {
		listed[c.Token] = struct{}{}
	}
	// The read lacks at least the machines past its own count, so the list grows by that many
	// entries at once.
	claims := slices.Grow(live, max(0, len(machines)-len(live)))
	for _, m := range machines {
		published := m.Published()
		if _, held := listed[published.Token]; held {
			continue
		}
		listed[published.Token] = struct{}{}
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateRetired,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, nil
}

// halt begins the stop, once. It sets when the stop and the API's drain must end by (stopBy,
// drainBy), and then, before anything else of the stop, stops the check of the project's hold
// (projectHold.stopCheck), whichever way the stop begins — the signal, serve's end, or a start
// that failed: while a deleted pod drains, its replacement waits on the hold, and a proxy sidecar
// that ends during the pod's termination must not be read as a lost hold, which would end the
// process unstamped. It says the daemon is stopping, why (cause) and which claims are deciding,
// and ends stopping, which tells awaitStop the stop has begun, and the API's routes too
// (api.Options.Stopping), from when an operator's request that would change a claim is refused.
// Then, in this order:
//
//  1. No machine is fed another event (supervisor.halt).
//  2. The worker stream stops answering a shim's hello and closes every shim connection except
//     those of the claims an API route is deciding (stream.Listener.Narrow), so every other shim
//     keeps what its agent says in its backlog for the next daemon rather than hand it to one that
//     no longer acts on it. A kept connection carries its process's shutdown frame; what else it
//     carries until the drain ends (endDrain) is not acted on, since its claim is being suspended
//     or stopped, or is registering an agent the next boot re-adopts.
//  3. The machines' context is cancelled. Every decision the daemon makes itself runs on it — the
//     machines' own events, the controller keeper, the boot's relaunches — or on serve's context,
//     which ends at the same moment (the workflow's outbox), so it ends now rather than when its
//     runtime call's own wait runs out: a Sandbox relaunch waits minutes for the previous pod to
//     go, the tree's other pods to finish workspace-init and the new pod to appear. A decision an
//     API route asked for runs on until the drain ends. The clean stop of a session registration
//     a decision has already sent (cleanSessionStop) is not cancelled: it runs to its own budget,
//     and stop waits for the ones sessionStopsInFlight counts (sessionStop.send says why).
//
// Three orderings are required. The routes learn the stop has begun before the second step, so an
// operator's request that records its claim too late for Narrow to keep its connection finds the
// stop begun and is refused, rather than decided without the connection. The first step comes
// before the second, so the Closed events of the connections Narrow ends reach no machine. The
// second comes before the third, so a hello whose resolve the cancellation fails is already the
// stop's, and closes unrefused. A launch the cancellation cuts short leaves its claim launching
// with no process recorded, which the next boot relaunches once its orphan reconciliation has run.
// The one wait in halt is the check's stop, which lets a check in flight end, within its bound
// (projectLockCheckBound) and in a few milliseconds where the hold's session answers; the stop's
// budget (stopBudget) runs from the moment halt begins, that wait included. A nil cause is a boot
// that refused before it was recorded, which served nothing and says nothing more.
func (s *supervision) halt(cause error) {
	s.haltOnce.Do(func() {
		now := time.Now()
		s.stopBy, s.drainBy = now.Add(s.plan.stopBudget), now.Add(drainOf(s.plan.stopBudget))
		if s.plan.projectHold != nil {
			s.plan.projectHold.stopCheck("stop")
		}
		if cause != nil {
			s.log.Info("legion daemon stopping", "project", s.cfg.Project, "claims", s.supervisor.count(),
				"deciding", s.supervisor.inDecision(), "cause", cause.Error())
		}
		s.beginStop()
		s.supervisor.halt()
		s.stream.Narrow(s.decided.Holds)
		s.cancel()
	})
}

// drainOf is how long the API's drain may take within a stop budget: its first four fifths
// (stopBudget).
func drainOf(budget time.Duration) time.Duration {
	return budget * 4 / 5
}

// stop ends supervision without ending a single agent: it halts it, if nothing has yet, ends the
// drain (endDrain: the routes' decisions and the worker stream), then waits until every decision
// in flight has returned and every send already out has its outcome handled, so nothing writes to
// the store once it closes. It also waits for the clean stops of session registrations, which the
// halt does not end (sessionStopsInFlight says which it waits for and what becomes of the rest):
// an idle release decided on serve's context can return just before the halt with its stop in
// flight, and a released claim is the one a wake acts on (sessionStop.send). A runtime that queues
// memory kill reports is joined too, including each pending report's loss warning, whether or not
// Observe began before boot failed. Last it waits for the writer's records of open fleet alert
// lines, so the next boot reads them as open and writes none of them again. The panes and pods keep
// running. The next boot re-adopts them. This wait is unbounded. On the normal serving path,
// awaitStop bounds how long run waits for cleanup. Early boot failures call stop synchronously,
// without that outer stop budget.
func (s *supervision) stop() {
	s.stopOnce.Do(func() {
		s.halt(nil)
		s.endDrain()
		s.supervisor.stop()
		s.supervisor.wait()
		s.wg.Wait()
		if reports, ok := s.runtime.(runtime.MemoryKillReportWaiter); ok {
			reports.WaitMemoryKillReports()
		}
		s.sessionStops.wait()
		if s.alerts != nil {
			s.alerts.Wait()
		}
	})
}

// servingLatch is the one-way latch GET /readyz answers from (api.Options.Ready): false while the
// boot runs, true from the moment the daemon serves — its pod runtime built and its launcher
// acceptor installed (openSupervision, sandboxRuntime's SetLauncherResolver), and the goroutine
// that runs the API's server.Serve begun (serve) — and never false again of itself. Only the
// daemon's stop makes it 503 once more, which the API server knows for itself
// (api.Options.Stopping).
//
// It reports the boot and nothing else: not the pool, not the database and not the load. The
// daemon's Kubernetes Service carries the API port and the worker stream's port under one
// selector, so a probe that failed while the daemon was busy would take the worker stream out of
// the Service while every pod's launcher was trying to reach it, and the deployment runs one
// replica with the Recreate strategy, so no second pod answers in its place. It is a readiness
// probe and never a liveness probe.
type servingLatch struct{ served atomic.Bool }

// reach marks the daemon serving. serve is the only caller: nothing else sets the latch, and
// nothing clears it.
func (l *servingLatch) reach() { l.served.Store(true) }

// serving reports whether the daemon has reached serving; this is what api.Options.Ready reads,
// on whatever goroutine a probe's request runs on.
func (l *servingLatch) serving() bool { return l.served.Load() }

// serve runs the API on the listener the daemon already took until ctx is done or the server
// fails, and returns once it is closed: one goroutine serves, the other shuts down, and the
// shutdown runs on a context of its own so a cancelled ctx still drains the connections it has.
// The moment serving ends is the moment the daemon's stop begins: it halts supervision before
// anything waits — the workflow's outbox and the controller keeper would otherwise wait on a
// machine whose relaunch holds it, and the stop on them — and then drains the API until drainBy,
// letting the decisions its routes asked for finish, and ends them when the drain does (endDrain).
func serve(ctx context.Context, cfg config.Config, st *store.Store, startedAt time.Time, bootID int64, listener net.Listener, s *supervision, p plan, workflow *workflowRuntime) error {
	// A daemon with no workflow reads the records through the project's scope as one with it does
	// (projectRecords), with no lane to wake.
	records := record.Store(projectRecords{Store: record.NewStore(), project: cfg.Project})
	var handlers []intake.Handler
	var client dispatch.Client
	var tokens appauth.Source
	var grants *credential.Grants
	var claimReady func(supervise.Claim)
	var handoffCompleted func(issue, task string)
	var roleHoldersChanged func(context.Context, supervise.Claim) error
	var prepare func(context.Context, intake.DispatchIssue) (intake.DispatchIssue, error)
	var unread func(string) bool
	var await func(repo, tree, child, parent string) bool
	var githubAPI string
	var consumerLag func(context.Context) []intake.ConsumerLag
	var streamPoint func(context.Context) (intake.StreamPoint, error)
	var architectStalls architectStallReader
	var stateRun string
	var catchUps *catchUpPacing
	// The pause service exists only with the workflow, which run builds it with (projectPause): a
	// daemon without one leaves pauses the nil interface, which the API reads as no pause service
	// and answers every pause and resume PAUSE_UNAVAILABLE.
	var pauses api.PauseService
	// The replay and the discard of the intake's give-ups, which a daemon with no workflow runs
	// no intake for: the API answers their routes 503 then. It is left a nil interface rather than
	// a nil *intake.GiveUps, which the API would read as an intake.
	var giveUps api.GiveUps
	// The workflow's engine judges sign_off and close_root before either writes its status in
	// Dispatch; a daemon without one leaves it the nil interface, which judges nothing. The
	// issue locks are the workflow's own (workflowRuntime.issueLocks), which its outbox and its
	// status repair share with those two routes; a daemon without a workflow has no other writer
	// of an issue's status to coordinate with, and the server takes a set of its own.
	var acceptance api.AcceptanceJudge
	var issueLocks *issuelock.Locks
	// The working copy a completion's remedy names is the one the engine's task text names
	// (workflow.Engine.WorkingCopyArg); a daemon without a workflow names the issue's for every
	// branch.
	var workingCopyArg func(record.Issue, string) string
	if workflow != nil {
		catchUps = workflow.catchUps
		records, handlers, client, tokens, grants = workflow.records, workflow.handlers, workflow.dispatch, workflow.apps, workflow.grants
		claimReady, prepare, unread, await = workflow.claimReady, workflow.prepareObserved, workflow.repositoryUnread, workflow.awaitRecovery
		handoffCompleted = workflow.handoffCompleted
		roleHoldersChanged = workflow.roleHoldersChanged
		githubAPI = workflow.githubAPI
		consumerLag = workflow.consumers.Lag
		streamPoint = workflow.streamAt
		pauses = workflow.pauses.service
		architectStalls = workflow.admission
		// A replay applies a stored message through the handlers a live delivery runs, on the
		// consumers' pool and spec, so it is judged as the same message delivered now would be.
		replays, err := intake.NewGiveUps(workflow.consumers.Records(), workflow.handlers...)
		if err != nil {
			return fmt.Errorf("build the replay of the intake's give-ups: %w", err)
		}
		giveUps = replays
		stateRun = workflow.stateRun
		acceptance, issueLocks = workflow.engine, workflow.issueLocks
		workingCopyArg = workflow.engine.WorkingCopyArg
	}
	// Under `controller: daemon` the keeper launches and keeps the project's controller, and takes
	// its ready. The liveness sweep runs beside it under either mode, never behind it.
	var keeper *controllerKeeper
	if cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		keeper = newControllerKeeper(s.supervisor.ctx, s.supervisor, p.project, p.controllerRetry, cfg.ControllerTurnBound, s.log)
		keeper.recordLaunchesIn(s.runtime, st)
	}
	// The runtime's read of which pod an issue's Sandbox holds now, which the confirmation of an
	// issue pod's release holds the requested pod to (api.Options.IssuePods). A runtime that runs no
	// issue pods leaves it the nil interface, and the API refuses every such confirmation.
	var issuePods runtime.IssuePodReader
	if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
		issuePods = reader
	}
	// The readiness latch the API's /readyz answers from. It is built here, unset: by the time
	// this runs the runtime is built and the launcher acceptor installed, and what is left of the
	// boot is the server goroutine below.
	visibility := newProjectVisibility(tokens, githubAPI, time.Now)
	ready := &servingLatch{}
	server := api.NewServer(cfg.Bind, cfg.Port, api.Options{
		State:                stateSource(cfg, st, records, startedAt, s, p, architectStalls, catchUps, stateRun),
		ConsumerLag:          consumerLag,
		Intake:               giveUps,
		CallerPod:            callerPodOf(s.runtime),
		Ready:                ready.serving,
		Supervisor:           s.supervisor,
		AwaitStream:          s.awaitStream,
		StreamPoint:          streamPoint,
		PodUpdateRounds:      s.podUpdateRoundsView,
		RequestPodUpdate:     s.requestPodUpdate,
		RaiseStaleRefresh:    s.raiseStaleRefresh,
		BootTokens:           s.tokens,
		Project:              p.project,
		DispatchProject:      cfg.Project,
		OperatorToken:        p.operatorToken,
		Controller:           st,
		Steps:                cfg.Gates.Steps(),
		Deployment:           cfg.Deployment(),
		ControllerRepository: p.controllerRepository,
		ControllerSkills:     p.controllerSkills,
		ControllerLaunched:   keeper != nil,
		PluginRelaunchable:   p.pluginRelaunchable,
		NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
			return noPluginInstall(ctx, cfg, s.backends, c)
		},
		Backend:              s.backends,
		Stopping:             s.stopping,
		Drained:              s.draining,
		Decisions:            s.decided,
		Log:                  s.log,
		Pool:                 st.Pool(),
		StateTransactions:    st.Pool(),
		Handlers:             handlers,
		PrepareRepository:    prepare,
		RepositoryUnread:     unread,
		AwaitRecovery:        await,
		Record:               records,
		Dispatch:             client,
		Tokens:               tokens,
		RepositoryVisibility: visibility.read,
		Served:               p.repositories.servesRepository,
		RepositoryRenames:    cfg.RepositoryRenames,
		Serving:              p.repositories.serving,
		GitHubAPI:            githubAPI,
		Grants:               grants,
		Releaser:             s.supervisor.deps.Runtime,
		Trees:                st,
		Experiments:          cfg.ExperimentsDeclared(),
		ClaimReady:           claimReadyHook(keeper, claimReady),
		HandoffCompleted:     handoffCompleted,
		WorkingCopyArg:       workingCopyArg,
		PromptAgents:         promptAgents(p.roleReferences),
		CapabilityReported:   s.capabilityReported,
		RoleHoldersChanged:   roleHoldersChanged,
		ReleaseRecords:       st,
		ClaimActivity:        st,
		// Three test seams alone (overrides.gateRegistrationRead, overrides.statusWriteRead,
		// overrides.afterSignOffStatusWrite); nil in production.
		GateRegistrationRead:    p.gateRegistrationRead,
		StatusWriteRead:         p.statusWriteRead,
		AfterSignOffStatusWrite: p.afterSignOffStatusWrite,
		Acceptance:              acceptance,
		IssueLocks:              issueLocks,
		Pause:                   pauses,
		P0BoundConfigured:       cfg.AdmissionP0Bound,
		PodReleases:             st,
		IssuePods:               issuePods,
	})

	group, serving := errgroup.WithContext(ctx)
	serverStarted := make(chan struct{})
	group.Go(func() error {
		close(serverStarted)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve the API on %s: %w", server.Addr, err)
		}
		return nil
	})
	// The daemon serves from the moment that goroutine has begun, which is what the latch
	// records. While the boot runs the API is not served at all, so /readyz gives no answer;
	// between that goroutine's start and the latch it answers 503, from here 200, and only the
	// stop makes it 503 again (api.Options.Stopping). The hook before the latch is the seam a test
	// holds it at.
	group.Go(func() error {
		select {
		case <-serverStarted:
		case <-serving.Done():
			return nil
		}
		if p.beforeServingLatched != nil {
			p.beforeServingLatched(serving)
		}
		ready.reach()
		return nil
	})
	// The report is advisory: its transaction must never sit in the path from restored claims to a
	// serving API. Start it only after the server goroutine has begun and bound its store read; a
	// lock or unavailable connection is a report error, not a failed or unhealthy boot.
	group.Go(func() error {
		select {
		case <-serverStarted:
		case <-serving.Done():
			return nil
		}
		// The report runs beside every other goroutine of this group for as long as it takes, so
		// it reads under a hold mark of its own (store.ForConcurrentWorker) and its one
		// transaction refuses nothing but itself a second connection.
		report, cancel := context.WithTimeout(store.ForConcurrentWorker(serving), strandedReportTimeout)
		defer cancel()
		reportStranded(report, st, projectRecords{Store: record.NewStore(), project: cfg.Project}, cfg.Project, p.project, cfg.Gates.Steps(), p.clock.Now, s.log)
		if p.strandedReported != nil {
			p.strandedReported()
		}
		return nil
	})
	group.Go(func() error {
		<-serving.Done()
		s.halt(context.Cause(serving))
		drain, cancel := context.WithDeadline(context.WithoutCancel(ctx), s.drainBy)
		defer cancel()
		err := server.Shutdown(drain)
		s.endDrain()
		if errors.Is(err, context.DeadlineExceeded) {
			// The drain's bound is the stop's, not a failure: what still ran ends now (endDrain).
			s.log.Info("legion daemon stopped draining the API; the requests still in flight end with the stop", "project", cfg.Project)
			return nil
		}
		return err
	})
	if workflow != nil {
		// The workflow's loops, the boot fact, the orphan keeper and the controller watch each run
		// for the life of the process beside the others, so each takes a hold mark of its own
		// (store.ForConcurrentWorker): a mark they shared would have one loop's open transaction
		// refuse the rest their first connection.
		group.Go(func() error { return workflow.run(store.ForConcurrentWorker(serving)) })
		// The boot fact runs beside the already-started API server, so a slow census of claims
		// never delays /healthz. A failure while the
		// daemon serves is retried (runBooted); only the daemon's stop ends it unapplied.
		group.Go(func() error {
			workflow.runBooted(store.ForConcurrentWorker(serving), bootID)
			return nil
		})
	}
	if keeper != nil {
		group.Go(func() error {
			keeper.run(store.ForConcurrentWorker(serving), p.orphanSweep)
			return nil
		})
	}
	group.Go(func() error {
		watchController(store.ForConcurrentWorker(serving), st, cfg, p, s.log)
		return nil
	})
	return group.Wait()
}

// source answers the state route out of one repeatable-read snapshot: the daemon itself, the cap
// it admits under, every stored claim filed under the issue it is on, and the project's controller.
// A machine persists its claim before it publishes it to supervision, so the durable snapshot
// prevents a claim view and strandedClaims from describing different instants.
type source struct {
	store        *store.Store
	records      record.Store
	project      string
	projectToken string
	runtime      string
	admissionCap int
	// p0Bound is legion.yaml's P0 bound (config.Config.AdmissionP0Bound), nil for none: the bound
	// in force while no value set while the daemon runs stands.
	p0Bound   *int
	startedAt time.Time
	// now is the daemon's one clock (overrides.clock, the wall clock in production), the moment
	// the state is read at; nil, in a source a test builds by hand, is the wall clock.
	now func() time.Time
	// secretsLogin is the daemon's own agent-secrets token login client (newSecretsLogin), read
	// through LoginStatus for the state route; nil when the deployment enrolls no pod.
	secretsLogin *cipher.Client
	// dispatchSession is the session the daemon's own Dispatch calls run under
	// (dispatch.DaemonSession), and dispatchTokens the Sandbox runtime's counts of the Dispatch
	// tokens its launches hand out (sandbox.Runtime.DispatchTokens), which State serves together
	// as `dispatchCredential`. dispatchTokens is nil without dispatch_token_broker
	// (dispatchTokensOf), and the state then carries no such key.
	dispatchSession string
	dispatchTokens  func() sandbox.DispatchTokens
	// deployment is the deployment's capabilities as this boot knows them with the repository
	// caches it is handed (supervision.deploymentWith), whose report the state carries.
	deployment func([]sandbox.CacheStatus) capabilities.Deployment
	// reports is each claim's latest capability report (supervision.capabilityReports), which the
	// projection shows on the claim's view whatever process reported it.
	reports func() map[claim.Token]capabilities.Report
	// wakes is every wake the daemon's machines hold, as each machine last published it
	// (supervision.waitingWakes); nil for a daemon that supervises nothing.
	wakes    func() []supervise.WaitingWake
	catchUps *catchUpPacing
	// repositories is the repository state the workflow fills, empty for a daemon with no
	// workflow, whose state serves no repository.
	repositories *repositories
	// caches is the Kubernetes runtime's repository caches with their last health reads
	// (supervision.cacheStatuses, sandbox.Runtime.RepositoryCaches); nil under a runtime that keeps
	// none. State reads it once and hands that read to deployment and to the repositories' view
	// alike, so the capability row and `repositories` describe one read.
	caches func() []sandbox.CacheStatus
	// gatedSteps are the design-gate steps the deployment gates (config.Gates.Steps). Every root
	// of the state answers the steps its tree is gated on, which these steps and the root's gate
	// rows make (record.TreeSteps); the empty list gates none.
	gatedSteps []record.DesignStep
	// experiments are the project's declared experiments (config.Project.ExperimentsDeclared),
	// whose order every issue's `assignments` ride in; the empty list declares none. It is read
	// once at boot for the reason settings is.
	experiments []config.Experiment
	// settings is the resolved configuration as the state shows it, built once here: Load reads
	// legion.yaml once and an edit to it restarts the daemon, so once-at-boot is live.
	settings api.Settings
	// noPluginInstall is whether a claim's launch installs no plugin at all (the package's
	// noPluginInstall over this daemon's configuration), the term of the stale-plugin lane's
	// rule that the claim itself does not carry and that State needs to count the lane's work
	// (api.State.ClaimsToRefresh). Nil is every launch installing a plugin, which only a source
	// a test builds by hand reads as: serve sets it over the daemon's own configuration. It reads
	// the plan of a claim's issue through tx, the state's own snapshot (stateNoPluginInstall),
	// since State runs inside that transaction.
	noPluginInstall func(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error)
	// architectStalls is the architect-stalled reading of the workflow's own admission
	// (admit.Admission): every arm that holds for each root's architect, by root key, which State
	// serves as each root's `architectStalls`, and one root's arms, which Record serves; nil for a
	// daemon with no workflow, which weighs no architect and serves no arm.
	architectStalls architectStallReader
	// stateRun is the id of this daemon run, the `run` every state message it publishes carries
	// (workflowRuntime.stateRun), which State serves as `daemon.stateRun`; empty for a daemon with
	// no workflow, which publishes no state event and serves no run.
	stateRun string
}

// architectStallReader is the architect-stalled reading of an admission (admit.Admission): every
// root's arms, which the whole state serves, and one root's, which that root's record serves.
type architectStallReader interface {
	ArchitectStallArms(ctx context.Context, tx pgx.Tx) (map[string][]record.ArchitectStallArm, error)
	ArchitectStallArmsOf(ctx context.Context, tx pgx.Tx, key string) ([]record.ArchitectStallArm, error)
}

// stateSource is the state route's source of this daemon (api.Options.State), as serve builds it
// over st and the records the route reads (records, the workflow's own where it runs one): the
// configuration's project, runtime, cap, gated steps, experiments and settings; the boot's
// start, clock and broker login (p); the supervision's deployment, capability reports, waiting
// wakes and repository caches (s); p's repository state; the session the daemon's own Dispatch
// calls run under and the Sandbox runtime's Dispatch token counts, under dispatch_token_broker
// alone (dispatchTokensOf); architectStalls, nil without a workflow; catchUps, the workflow's
// place of each held catch-up in the wake pacing, nil without a workflow (pacedCatchUps); and
// stateRun, the id of this daemon run that every state message it publishes carries, empty without
// a workflow (workflowRuntime.stateRun). It is the one place a source of a running daemon is
// built, so the state fixtures, which build theirs with it
// (TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds), are what a daemon of the same
// configuration and memory serves.
func stateSource(cfg config.Config, st *store.Store, records record.Store, startedAt time.Time, s *supervision, p plan,
	architectStalls architectStallReader, catchUps *catchUpPacing,
	stateRun string,
) *source {
	return &source{
		store:        st,
		records:      records,
		project:      cfg.Project,
		projectToken: p.project,
		runtime:      cfg.Runtime.Name,
		admissionCap: cfg.AdmissionCap,
		p0Bound:      cfg.AdmissionP0Bound,
		startedAt:    startedAt,
		now:          p.clock.Now,
		secretsLogin: p.secretsLogin,
		deployment:   s.deploymentWith,
		reports:      s.capabilityReports,
		wakes:        s.waitingWakes,
		catchUps:     catchUps,
		repositories: p.repositories,
		caches:       s.cacheStatuses,
		gatedSteps:   cfg.Gates.Steps(),
		experiments:  cfg.ExperimentsDeclared(),
		settings:     api.SettingsOf(cfg),
		// The same rule the lane itself reads, over the same configuration, so the count the state
		// serves and the claims the pass posts are one set (refreshStalePlugins, and serve's
		// NoPluginInstall option).
		noPluginInstall: stateNoPluginInstall(cfg),
		architectStalls: architectStalls,
		stateRun:        stateRun,
		// Under dispatch_token_broker alone: without it the state carries no
		// `dispatchCredential` (dispatchTokensOf).
		dispatchSession: dispatch.DaemonSession(cfg.Project),
		dispatchTokens:  dispatchTokensOf(cfg, s.runtime),
	}
}

// projectRecords scopes the shared daemon database to the daemon's configured project without
// widening record.Store's fixed transaction interface; the workflow, its admission and its
// blockers mirror, the outbox, the API's routes, the project's pause and the state route read the
// store through it.
//
// Its rule is that a record of another project is no record of this daemon's (owns). The issues
// table holds the records of every project on the database, each under its project
// (record.Issue.Project, the Dispatch key, which is project's spelling too), and a record is read
// by key alone (record.Postgres.Issue), or by tree alone (TreeIssues), so a claim of another
// project's issue, which the operator's spawn makes under this daemon's own token, would find the
// record that project's daemon keeps of the issue. A row built from that record would be keyed by
// an issue whose rows the other project's daemon runs, against its own claims, and this daemon's
// outbox never does (record's DueRows reads the rows of its own project's keys); and a drop or a
// write it led to would change that daemon's rows. So each read here that returns issue records
// and names no project answers this project's alone: Issue answers no record, and no error, for
// a record of another project, and TreeIssues, Issues and QueuedRootsUnder leave such records
// out. Every read that starts from them is within this filtered set, and so is every path of a
// claim through the workflow: a claim of another project's issue reads no record at all, as a
// claim of an issue nobody records reads none. The reads that name a project (LiveIssues,
// IssuesOf, AncestorsOf, SlottedIssues, UnfilledIssues, UnnamedIssues) are scoped by their own
// SQL to the project their caller names, which every caller names as this one.
//
// Slots are not filtered here: a slot's index is unique across every project's slots, so
// admission chooses the next one over all of them and counts only its own against its cap
// (record.OwnSlots). The outbox's claim is scoped in its SQL instead, because the lease it takes
// is itself the damage.
//
// Its writes take the same rule from the other side: no row is written into the outbox keyed by
// another project's issue (ownsKey, claim.KeyOfProject). Every write of record.Store that inserts,
// upserts, expedites or deletes outbox rows by a key — Enqueue, EnqueueID, EnqueueStart,
// NameUndeliveredHookPrompt, ExpediteOutbox, EnqueueDesignGates, EnqueueGatedSteps,
// EnqueueProjectController, DropCatchUps, DropUnfencedCheckWakes, DropStatusWrites and
// DropSetBacksOver — refuses a key of another project. EnqueueID refuses it with
// claim.ErrKeyOfAnotherProject. ClearGeneration and
// ClearTreeGeneration refuse one too: they write no outbox row, since their caller queues the
// publication of the gates they empty (workflow's Engine.ClearGeneration, through
// EnqueueDesignGates). The facts they delete belong to that project's daemon, as do the rows
// DropOutboxRows deletes by id, which only its caller's own write or read hands it. The state
// rows that internal/record and internal/store queue inside their own writes (package
// stateevent's comment names them) are not among those writes: each is keyed by the bare
// Dispatch project key of what its write names. The boot row goes in through Enqueue
// (workflowRuntime.queueStateBoot), and its key is the project's own. The rest act on a row by its
// id under a lease this daemon holds of a row its own scope gave it (ClaimRow, RenewOutboxLease,
// FinishOutbox, FinishLeasedOutbox, RetryOutbox), and need no rule here.
//
// It is also where the outbox learns of its rows: every write that makes a row due — Enqueue,
// NameUndeliveredHookPrompt where it opens a message, and ExpediteOutbox — wakes the row's lane
// (outbox.wake) once the transaction has committed, through the transaction's commit hooks
// (store.OnCommit), so no lane runs a row it cannot yet read, and no lane polls for one. A state
// row the store queues itself — the write of an issue, a slot or the admission block that moved
// what Dispatch observes — wakes the project's state lane the same way, through the call the store
// makes once it has queued the row (publishRecordStates). wake is nil where there is no workflow
// to wake, or where the writer wakes its own lanes once it commits: the API-only daemon, the state
// route's reads, the stranded report and the project's pause (projectPause.stopped).
//
// And it is where the refresher learns that the live records may have changed: each write that can
// add a record to the live set or take one out of it — PutStanding, which writes an issue's status
// and its phase copy; and ReleaseSlot, ReleaseSlotForWait and
// ReleaseTreeSlots, which take slots away, the tree's close and its root's re-admission among
// them — and each correction that moves a record onto another repository
// (CorrectIssueRepository, where it wrote the row), which changes the
// repository a live record names, asks for one read of the live records once its transaction
// commits (live, the workflow's wakeLive, which holds one request at most), so the repository
// caches and legion state follow the records without a timer. live is nil where no refresher
// runs.
type projectRecords struct {
	record.Store
	project  string
	wake     func(issue string, kind record.OutboxKind)
	live     func()
	catchUps *catchUpPacing
	// log says when a row was written outside a commit scope, and when a write of a row keyed by
	// another project's issue was refused; nil is the default logger.
	log *slog.Logger
}

// ProjectRecords is the record read through project's scope (projectRecords), with no lane to wake
// and no refresher: an issue of another project reads as no issue. A reader outside the daemon that
// must judge as the daemon does reads through it: the census's base judge (CensusRead.Engine), so a
// branch of another project's issue is no issue's branch there either.
func ProjectRecords(project string) record.Store {
	return projectRecords{Store: record.NewStore(), project: project}
}

func (s projectRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	if err := s.Store.PutStanding(ctx, tx, issue, stands); err != nil {
		return err
	}
	s.liveOnCommit(ctx)
	return nil
}

func (s projectRecords) ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := s.Store.ReleaseSlot(ctx, tx, issue); err != nil {
		return err
	}
	s.liveOnCommit(ctx)
	return nil
}

func (s projectRecords) ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	if err := s.Store.ReleaseSlotForWait(ctx, tx, issue, at); err != nil {
		return err
	}
	s.liveOnCommit(ctx)
	return nil
}

// CorrectIssueRepository asks for the read only where it moved the record: the read is what takes
// the repository the issue left out of the cache set and the live set once no other live record
// names it. The follow after a boot moves records with this write alone, so without this the
// repository left would stay cached, and read again by the refresher, until some other write
// asked.
func (s projectRecords) CorrectIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string, at time.Time) (bool, error) {
	corrected, err := s.Store.CorrectIssueRepository(ctx, tx, key, repo, defaultBranch, githubRepo, at)
	if err != nil || !corrected {
		return corrected, err
	}
	s.liveOnCommit(ctx)
	return true, nil
}

func (s projectRecords) ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error) {
	released, err := s.Store.ReleaseTreeSlots(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	s.liveOnCommit(ctx)
	return released, nil
}

// liveOnCommit asks for a read of the live records once the transaction that wrote one commits
// (store.OnCommit), and at once for a write outside a commit scope, whose read then finds the
// write or a later one does.
func (s projectRecords) liveOnCommit(ctx context.Context) {
	if s.live == nil {
		return
	}
	if store.CommitScoped(ctx) {
		store.OnCommit(ctx, s.live)
		return
	}
	s.live()
}

// Issue is the record of key where it is a record of the daemon's project, and nil otherwise.
func (s projectRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !s.owns(*issue) {
		return nil, err
	}
	return issue, nil
}

func (s projectRecords) Issues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	all, err := s.Store.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
}

func (s projectRecords) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	all, err := s.Store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
}

func (s projectRecords) QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]record.Issue, error) {
	all, err := s.Store.QueuedRootsUnder(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
}

// own is every issue of all that the daemon's project owns (owns), in all's order.
func (s projectRecords) own(all []record.Issue) []record.Issue {
	issues := make([]record.Issue, 0, len(all))
	for _, issue := range all {
		if s.owns(issue) {
			issues = append(issues, issue)
		}
	}
	return issues
}

// owns is whether issue is a record of the daemon's project, the rule every read of issue records
// here applies (projectRecords).
func (s projectRecords) owns(issue record.Issue) bool {
	return issue.Project == s.project
}

// ownsKey is whether an outbox row of kind keyed key is the daemon's to write (claim.KeyOfProject),
// the rule every write of a row by key here applies (projectRecords). A write it refuses writes
// nothing and, but for EnqueueID, returns no error: the transaction the caller is in goes on, since
// a row the daemon would never run must not fail the caller's own work. The reads answer no record
// of another project's issue (Issue), so no row built from a record is keyed by one; and the rows
// supervision builds from a claim's issue with no record read, for its update rounds and its stall
// backstop, skip another project's issue before they reach here (workflowRuntime.enqueueOutbox),
// since a claim of one is the operator's ordinary spawn. So a refusal here happens only by a
// defect of the writer, and each is logged at Warn with the kind, the key and the project, so
// nothing is dropped in silence.
func (s projectRecords) ownsKey(kind record.OutboxKind, key string) bool {
	if claim.KeyOfProject(s.project, key) {
		return true
	}
	s.logger().Warn("outbox: refused a row keyed by another project's issue; only that project's daemon runs its rows",
		"kind", kind, "issue", key, "project", s.project)
	return false
}

// logger is log, or the default logger where it is nil.
func (s projectRecords) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

func (s projectRecords) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if !s.ownsKey(row.Kind, row.Issue) {
		return nil
	}
	if err := s.Store.Enqueue(ctx, tx, row); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, row)
	return nil
}

// GiveUpGoneKeptReview gives up a kept review GitHub reports gone (record.Store's) and, where a
// notice counted the give-up, wakes the project's controller-notice lane once the recording
// commits, as a consumer's give-up wakes it (intake's wakeOnGiveUps, ConsumerSpec.WakeOutbox,
// which is the same wake): the notice is a row the recording wrote, and without the wake it would
// wait for the lane's sweep, every outboxLease.
func (s projectRecords) GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (record.IntakeFailure, bool, error) {
	given, ok, err := s.Store.GiveUpGoneKeptReview(ctx, tx, id, lastError, now)
	if err == nil && ok && given.NoticeID != 0 {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: s.project})
	}
	return given, ok, err
}

// EnqueueStart wakes the row's lane as Enqueue does: a phase worker's start is written through
// this statement since the start became a row of its own (workflow.StartOrOwe,
// record.Store.EnqueueStart), so without the wake here the worker whose phase has just been
// handed its work would wait for the lane's next sweep, up to one outbox lease after its
// transition committed.
func (s projectRecords) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if !s.ownsKey(row.Kind, row.Issue) {
		return nil
	}
	if err := s.Store.EnqueueStart(ctx, tx, row); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, row)
	return nil
}

// NameUndeliveredHookPrompt refuses a key of another project and wakes the lane of the message row
// it opens as Enqueue does. A prompt it names in a message already open writes no new row, and that
// row's lane already waits for it.
func (s projectRecords) NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (time.Time, bool, error) {
	if !s.ownsKey(record.OutboxKindDispatchMessage, issue) {
		return time.Time{}, false, nil
	}
	posts, opened, err := s.Store.NameUndeliveredHookPrompt(ctx, tx, issue, role, paragraph, now, window)
	if err != nil {
		return time.Time{}, false, err
	}
	if opened {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindDispatchMessage, Issue: issue})
	}
	return posts, opened, nil
}

// EnqueueID wakes the row's lane as Enqueue does: a start or catch-up naming kept decisions is
// written with its id (workflow.EnqueueNaming), so the row it claims them for waits for no sweep.
//
// Unlike the other writes, it refuses a row keyed by another project's issue with an error
// (claim.ErrKeyOfAnotherProject), as the store's insertOutboxRow does: every caller names the row
// by the id it answers — the decisions a start claims (ClaimKeptDecisions), the claims a re-held
// catch-up takes over (MoveKeptClaims), the start a pause's stop released — and an id of no row
// would name nothing, so the caller's transaction rolls back instead.
func (s projectRecords) EnqueueID(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return 0, fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, claim.ErrKeyOfAnotherProject)
	}
	id, err := s.Store.EnqueueID(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	s.wakeOnCommit(ctx, row)
	return id, nil
}

func (s projectRecords) ExpediteOutbox(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) (bool, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return false, nil
	}
	moved, err := s.Store.ExpediteOutbox(ctx, tx, row, now)
	if err != nil {
		return false, err
	}
	if moved {
		s.wakeOnCommit(ctx, row)
	}
	return moved, nil
}

// DropOutboxRow wakes the deleted row's lane as ExpediteOutbox does for a row made due. A lane
// waiting on a held row's future timer must observe the empty queue and stop its timer.
func (s projectRecords) DropOutboxRow(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (bool, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return false, nil
	}
	dropped, err := s.Store.DropOutboxRow(ctx, tx, row)
	if err != nil {
		return false, err
	}
	if dropped {
		s.wakeOnCommit(ctx, row)
	}
	return dropped, nil
}

// EnqueueDesignGates wakes the issue's board lane as Enqueue does. The enqueue writes its row
// with a statement of its own rather than through Enqueue (record.Postgres.EnqueueDesignGates),
// so this is the one place that can tell the lane a gate change left a publication due.
func (s projectRecords) EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish record.DesignGatesPublish, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, publish.Issue) {
		return nil
	}
	if err := s.Store.EnqueueDesignGates(ctx, tx, publish, nextAt); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: publish.Issue, Kind: record.OutboxKindDesignGatesPublish})
	return nil
}

// EnqueueGatedSteps's row is keyed by the bare project key, not by an issue
// (record.Postgres.EnqueueGatedSteps), so that key is the one the rule reads.
func (s projectRecords) EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish record.GatedStepsPublish, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindGatedStepsPublish, publish.Project) {
		return nil
	}
	return s.Store.EnqueueGatedSteps(ctx, tx, publish, nextAt)
}

// EnqueueProjectController queues a publication by its bare project key
// and wakes the board lane on commit.
func (s projectRecords) EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindProjectControllerPublish, project) {
		return nil
	}
	if err := s.Store.EnqueueProjectController(ctx, tx, project, nextAt); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: project, Kind: record.OutboxKindProjectControllerPublish})
	return nil
}

func (s projectRecords) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	if !s.ownsKey(record.OutboxKindNotice, issue) {
		return nil, nil
	}
	ids, err := s.Store.DropCatchUps(ctx, tx, issue)
	if err == nil && len(ids) != 0 && s.catchUps != nil {
		store.OnCommit(ctx, func() { s.catchUps.drop(ids) })
	}
	return ids, err
}

func (s projectRecords) DropUnfencedCheckWakes(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	if !s.ownsKey(record.OutboxKindCheckWake, check.Issue) {
		return nil
	}
	return s.Store.DropUnfencedCheckWakes(ctx, tx, check)
}

func (s projectRecords) DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropStatusWrites(ctx, tx, issue)
}

func (s projectRecords) DropSetBacksOver(ctx context.Context, tx pgx.Tx, issue, status string) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropSetBacksOver(ctx, tx, issue, status)
}

// ClearGeneration deletes the facts of the issue's generation and answers the issues whose gates
// it emptied, whose publication its caller queues (record.Postgres.clearGates), so a clear of
// another project's issue is refused whole, emptying nothing and answering no issue: the facts it
// would delete are that project's daemon's.
func (s projectRecords) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, issue.Key) {
		return nil, nil
	}
	return s.Store.ClearGeneration(ctx, tx, issue, forget)
}

// ClearTreeGeneration is ClearGeneration for every issue of tree, each of which is of tree's
// project: a record takes its root's project when the workflow writes it.
func (s projectRecords) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, tree) {
		return nil, nil
	}
	return s.Store.ClearTreeGeneration(ctx, tx, tree, generation, forget)
}

// PutSlot grants the slot and then wakes the issue's lifecycle lane once the transaction
// commits. A grant writes a slots row and no outbox row, so nothing would otherwise tell the
// lane that anything changed — and the thing the grant releases is an outbox row: the worker
// start the transition left unclaimable until the issue held a slot
// (record.SuperviseRequest.NeedsSlot). Without this wake that task would sit until the lane's
// next sweep, up to one outbox lease behind the grant. The wake belongs here rather than in
// record.Store for the same reason every other wake does: the store is the daemon's
// transactional record and knows nothing of the lanes that run beside it.
func (s projectRecords) PutSlot(ctx context.Context, tx pgx.Tx, slot record.Slot) error {
	if err := s.Store.PutSlot(ctx, tx, slot); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: slot.Issue, Kind: record.OutboxKindSupervise})
	return nil
}

// stateLane names the project's state lane to wakeOnCommit: every state row of the project
// carries the bare project key in its issue column, so that key and any state kind name the lane
// (publishRecordStates).
func (s projectRecords) stateLane() record.OutboxRow {
	return record.OutboxRow{Issue: s.project, Kind: record.OutboxKindStateChange}
}

// wakeOnCommit wakes the row's lane once the transaction that wrote it commits. A write made
// outside a commit scope (store.Transact) has no commit to wait for: its lane is woken at
// once, and the write is logged with its caller, since a lane woken before the row is visible
// finds nothing and the row then waits for the sweep — every transaction that writes a row is
// meant to be scoped, and one that is not is a bug to fix where the log names.
func (s projectRecords) wakeOnCommit(ctx context.Context, row record.OutboxRow) {
	if s.wake == nil {
		return
	}
	if store.CommitScoped(ctx) {
		store.OnCommit(ctx, func() { s.wake(row.Issue, row.Kind) })
		return
	}
	// Caller 2 is the caller of the method that wrote the row (Enqueue, ExpediteOutbox and the
	// rest), past this helper and the method; for a state row the record store queued, it is the
	// store's own line that called back once it had queued the row (publishRecordStates).
	_, file, line, _ := goruntime.Caller(2)
	s.logger().Error("outbox row written outside a commit scope; its lane is woken at once",
		"kind", row.Kind, "issue", row.Issue, "file", file, "line", line)
	s.wake(row.Issue, row.Kind)
}

// serializedTx runs write in one Transact under the lock every fact applies under
// (intake.SerializeFacts), so no fact applies with a copy of a record read before write wrote it
// or read it: the backfill's writes (fillRepositories, nameRepositories), the rename pass's
// (renamePass.write) and the refresher's read of the live records (refreshLive). write runs on the
// transaction's context, where its commit hooks register (store.OnCommit). A lock not taken is the
// error what names, wrapping the lock's own.
func serializedTx(ctx context.Context, pool *store.Pool, what string, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return write(ctx, tx)
	})
}

// State is the project's state through tx, and the project's claims it read through tx to build
// it (api.StateSource): the route reads the caller's plugin contract from those claims, so the
// body and the contract it is cut to come from one snapshot.
func (s *source) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	version, err := s.store.SchemaVersionTx(ctx, tx)
	if err != nil {
		return api.State{}, nil, err
	}
	boots, firstBootAt, err := s.store.BootsTx(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	// The state publication, read in this same snapshot as everything else the body holds: its
	// sequence and its store id are the body's `daemon.stateSeq` and `daemon.stateId`
	// (api.DaemonInfo.StateSeq and StateID say what each tells a reader). A project with no state
	// row reads 0 and no id, and the 0 is served too.
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	// The whole state shows the claims of every issue the daemon records, so it reads every claim
	// of the project, in one statement through claims_project (store.EveryClaimOfProjectTx).
	claims, err := s.store.EveryClaimOfProjectTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	records := projectRecords{Store: s.records, project: s.project}
	// The state's now is the daemon's one clock, which the wakes' stuck clocks are judged against;
	// a source a test builds by hand reads the wall clock.
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	// What nothing will wake, judged before the projection and handed to it: an issue whose
	// claim is stranded carries that answer on its own view (api.WhyView), and the judgement is
	// the daemon's own over the store, the gated steps and the released wakes, which
	// internal/projection may not read. It is read through tx like every other durable fact
	// here, so the body is still one snapshot, and it is what the state serves as
	// `strandedClaims` below.
	resumes, err := strandedReleaseWakes(ctx, s.store, tx, s.projectToken, claims, now)
	if err != nil {
		return api.State{}, nil, err
	}
	stranded, err := workflow.Stranded(ctx, tx, records, s.project, s.gatedSteps, claims, resumes, now)
	if err != nil {
		return api.State{}, nil, err
	}
	// A wake waits in one of two places, and the state names both as one list (api.WakesWaitingOf):
	// a launch waits in its claim's machine, in memory alone, since no store holds one and a
	// restart raises the wave again through its own paths; a paced catch-up waits on its
	// outbox row, read here in the snapshot every other durable fact of this state is read from.
	//
	// The two are read before the projection and handed to it, so the state's `wakesWaiting` and
	// each claim view's own `wake` are set from one list, the state taking the part of it the
	// pacing holds (api.PacedWakes): a launch held out of the pacing for its claim's failed launches
	// is on that claim's view alone. Each read is of this one snapshot.
	paced, err := pacedCatchUps(ctx, tx, records, s.projectToken, s.project, now, s.catchUps)
	if err != nil {
		return api.State{}, nil, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	// The slots reading names the cap beside the slots in use, and reads each holder's roles
	// through the statement the tick's own reading reads them through, the one that holds when a
	// suspended or a retired claim stopped and what start of each claim is on its way: each start
	// row the outbox holds that names the claim, and a released pod's wake of it
	// (record.Store.HolderClaims).
	holderClaims, err := records.HolderClaims(ctx, tx, s.projectToken, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	state, err := projection.Project(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Claims: claims, Stranded: stranded, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
	})
	if err != nil {
		return api.State{}, nil, err
	}
	state.StrandedClaims = api.StrandedClaimsOf(stranded)
	// Which arms of the architect-stalled reading hold for each root, read in the same snapshot
	// by the reading the admission pass wakes the controller from (admit's ArchitectStallArms),
	// and served on each root's own view whether or not the controller was told. It is the
	// daemon's judgement as strandedClaims is, over records internal/projection may not read, so
	// it is put on the views here, beside that report, rather than judged a second time anywhere.
	if s.architectStalls != nil {
		stalls, err := s.architectStalls.ArchitectStallArms(ctx, tx)
		if err != nil {
			return api.State{}, nil, err
		}
		for key, arms := range stalls {
			if view, shown := state.Issues[key]; shown {
				view.ArchitectStalls = arms
				state.Issues[key] = view
			}
		}
	}
	// The standing hold of each issue's pod, read from pod_holds in the same snapshot, one
	// statement for the whole project. The idle rule writes it to that table alone, so this is the
	// one surface that says why a quiet pod still runs. pod_holds is
	// keyed on the claim token's spelling of the project, as the idle pass writes it
	// (releaseUnownedPods says why the two spellings differ).
	holds, err := s.store.StandingPodHoldsTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	for key, hold := range holds {
		if view, shown := state.Issues[key]; shown {
			view.PodHold = api.PodHoldViewOf(hold)
			state.Issues[key] = view
		}
	}
	// The records of each issue's pods that no path could read, read from their two tables in the
	// same snapshot, two statements for the whole project: each observation with the record of its
	// notices and each person's confirmation, which the idle rule and the update round write and
	// nothing deletes. They are keyed on the claim token's spelling of the project, as pod_holds is.
	releases, err := store.WorkspaceReleaseRecordsOfProjectTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	for key, records := range releases {
		if view, shown := state.Issues[key]; shown {
			view.PodReleaseRecords = new(api.PodReleaseRecordsViewOf(records))
			state.Issues[key] = view
		}
	}
	var noInstall func(context.Context, supervise.Claim) (bool, error)
	if s.noPluginInstall != nil {
		noInstall = func(ctx context.Context, c supervise.Claim) (bool, error) { return s.noPluginInstall(ctx, tx, c) }
	}
	if state.ClaimsToRefresh, err = claimsToRefresh(ctx, claims, noInstall); err != nil {
		return api.State{}, nil, fmt.Errorf("count the claims the stale-plugin lane has left to refresh: %w", err)
	}
	// The project's pause, read through tx as every other durable fact here (api.PauseStateTx):
	// `paused` with the roles it waits on and the rows it holds while the project is paused, and
	// `lastPause` while it runs after a pause has ended.
	if state.Paused, state.LastPause, err = api.PauseStateTx(ctx, tx, s.project, now); err != nil {
		return api.State{}, nil, err
	}
	state.Daemon = s.daemonInfo(version, boots, firstBootAt, published)
	state.Settings = s.settings
	if state.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, nil, err
	}
	controller, _, err := s.store.ControllerTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	state.ControllerLocator = api.ControllerLocatorOf(s.runtime, controller)
	if s.secretsLogin != nil {
		state.AgentSecretsLogin = &api.AgentSecretsLoginView{State: s.secretsLogin.LoginStatus().State}
	}
	if s.dispatchTokens != nil {
		tokens := s.dispatchTokens()
		credential := &api.DispatchCredentialView{
			Session: s.dispatchSession, TransitionLaunches: tokens.TransitionLaunches,
			LiveLaunchesWithDispatchToken: tokens.LiveLaunches,
		}
		if !tokens.LastTransitionLaunch.IsZero() {
			at := tokens.LastTransitionLaunch.UTC()
			credential.LastTransitionLaunchAt = &at
		}
		state.DispatchCredential = credential
	}
	var caches []sandbox.CacheStatus
	if s.caches != nil {
		caches = s.caches()
	}
	state.Capabilities = api.CapabilityStatesOf(s.deployment(caches).Report())
	if s.repositories != nil {
		// The repositories the block lists are those of the live records this same transaction
		// reads, so the list and the issues the body shows agree by construction rather than
		// trailing a record committed since the refresher's last read of the records.
		issues, err := s.records.LiveIssues(ctx, tx, s.project)
		if err != nil {
			return api.State{}, nil, err
		}
		live, err := repositoriesOf(issues)
		if err != nil {
			return api.State{}, nil, err
		}
		state.Repositories = s.repositories.view(live, caches)
	}
	return state, claims, nil
}

// Record is the state one issue's record route answers (api.StateSource), built through tx as
// State builds the whole state, from only the claims key's entry needs: the project's live claims,
// and every claim of key and, where its tree is live, of each member of its tree
// (record.TreeMember), in one statement (store.RecordClaimsTx), read once the admission judgement
// has named the live trees (projection.Inputs.ClaimsOf). The live claims are what the entry's slot
// and line come from; the members' claims are what its tree's quiet measure counts, by each
// member's record, so a child carried into the tree keeps the claims of the tree it left in the
// count. Its slot state reads key's own holder claims
// (record.Store.HolderClaimsOfIssue), its stranded reading key's own claims, and, where key is a
// tree's root, its architect stall arms key's own architect
// (architectStallReader.ArchitectStallArmsOf), which answers none for any other issue.
//
// The claims it answers beside the state are the ones that place caller, a caller in a pod that
// states no contract: the claims of the pod's issue in any state, or the controller's claim for
// the controller's pod, read in tx; nil, where caller is nil, answers none.
func (s *source) Record(ctx context.Context, tx pgx.Tx, key string, caller *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	records := projectRecords{Store: s.records, project: s.project}
	issueClaims, err := s.store.IssueClaimsTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	resumes, err := strandedReleaseWakes(ctx, s.store, tx, s.projectToken, issueClaims, now)
	if err != nil {
		return api.State{}, nil, err
	}
	stranded, err := workflow.Stranded(ctx, tx, records, s.project, s.gatedSteps, issueClaims, resumes, now)
	if err != nil {
		return api.State{}, nil, err
	}
	paced, err := pacedCatchUps(ctx, tx, records, s.projectToken, s.project, now, s.catchUps)
	if err != nil {
		return api.State{}, nil, err
	}
	var held []supervise.WaitingWake
	if s.wakes != nil {
		held = s.wakes()
	}
	holderClaims, err := records.HolderClaimsOfIssue(ctx, tx, s.projectToken, s.project, key)
	if err != nil {
		return api.State{}, nil, err
	}
	state, err := projection.Project(ctx, projection.Inputs{
		Tx: tx, Store: records, Project: s.project, Issue: key, Cap: s.admissionCap, Steps: s.gatedSteps,
		Experiments: s.experiments, Stranded: stranded, Reports: s.reports(),
		Wakes: api.WakesWaitingOf(held, paced), Now: now, HolderClaims: holderClaims,
		ClaimsOf: func(issues []record.Issue, live map[string]struct{}) ([]supervise.Claim, error) {
			return s.store.RecordClaimsTx(ctx, tx, s.projectToken, s.recordIssues(key, issues, live))
		},
	})
	if err != nil {
		return api.State{}, nil, err
	}
	view, shown := state.Issues[key]
	if !shown {
		return state, nil, nil
	}
	if s.architectStalls != nil && claim.IsTreeRoot(key, view.Tree) {
		if view.ArchitectStalls, err = s.architectStalls.ArchitectStallArmsOf(ctx, tx, key); err != nil {
			return api.State{}, nil, err
		}
	}
	hold, standing, err := s.store.StandingPodHoldTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	if standing {
		view.PodHold = api.PodHoldViewOf(hold)
	}
	// The records of key's pods that no path could read, from their two tables in the same
	// snapshot, as State reads the project's: an issue with none carries none.
	releases, err := store.WorkspaceReleaseRecordsTx(ctx, tx, s.projectToken, key)
	if err != nil {
		return api.State{}, nil, err
	}
	if len(releases.Observations) > 0 || len(releases.Confirmations) > 0 {
		view.PodReleaseRecords = new(api.PodReleaseRecordsViewOf(releases))
	}
	state.Issues[key] = view
	placing, err := s.placingClaims(ctx, tx, caller)
	if err != nil {
		return api.State{}, nil, err
	}
	return state, placing, nil
}

// recordIssues is the issues whose every claim one issue's record reads (store.RecordClaimsTx):
// key itself and, where its tree's root is one of live, each issue of this project in that tree
// that is a member of it (record.TreeMember), which its quiet measure counts. A done child is no
// member, so another issue's record reads none of its claims; its own record names its key.
func (s *source) recordIssues(key string, issues []record.Issue, live map[string]struct{}) []string {
	keys := []string{key}
	tree := ""
	for _, issue := range issues {
		if issue.Key == key {
			tree = issue.Tree
		}
	}
	if _, running := live[tree]; tree == "" || !running {
		return keys
	}
	for _, issue := range issues {
		if issue.Key != key && issue.Project == s.project && issue.Tree == tree && record.TreeMember(issue) {
			keys = append(keys, issue.Key)
		}
	}
	return keys
}

// placingClaims is the claims that place caller, read in tx: those of its pod's issue in any state
// for an issue pod, the controller's claim for the controller's pod, and none for no caller or a
// pod of neither kind (api's placingClaims, read in the record's own snapshot).
func (s *source) placingClaims(ctx context.Context, tx pgx.Tx, caller *runtime.CallerPod) ([]supervise.Claim, error) {
	switch {
	case caller == nil:
		return nil, nil
	case caller.Issue != "":
		return s.store.IssueClaimsTx(ctx, tx, s.projectToken, caller.Issue)
	case caller.Controller:
		c, found, err := s.store.ClaimOfProjectTx(ctx, tx, s.projectToken, claim.ControllerToken(s.projectToken))
		if err != nil || !found {
			return nil, err
		}
		return []supervise.Claim{c}, nil
	}
	return nil, nil
}

// Claim is the stored claim of token in this project, in any state, read in tx, and false where
// the project holds none (api.StateSource): the claim one issue's record request names, read in
// the record's own snapshot (store.Store.ClaimOfProjectTx).
func (s *source) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProjectTx(ctx, tx, s.projectToken, token)
}

// ObservedState is the part of the project's state that the observed view reads, through tx, and
// the project's claims it read through tx to build it (api.StateSource): the daemon block and the
// settings State serves, and the admission block and the issues projection.Observe builds, all
// read in tx's one snapshot, so the view's stateSeq is the sequence of the newest state event its
// issues and its admission block hold, as the full state's is. The route reads the caller's plugin
// contract from the claims, as it does for State, so the view and the contract it is cut to come
// from one snapshot. It reads only what the view needs: the schema version, the boots, the state
// publication, the project's claims and the P0 bound in force (`p0BoundView`) here, and what
// projection.Observe reads there; it judges nothing the view does not serve: no stranded claims,
// no stalled architects, no paced wakes.
func (s *source) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	version, err := s.store.SchemaVersionTx(ctx, tx)
	if err != nil {
		return api.State{}, nil, err
	}
	boots, firstBootAt, err := s.store.BootsTx(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	published, err := s.records.StatePublication(ctx, tx, s.project)
	if err != nil {
		return api.State{}, nil, err
	}
	claims, err := s.store.EveryClaimOfProjectTx(ctx, tx, s.projectToken)
	if err != nil {
		return api.State{}, nil, err
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	observed, err := projection.Observe(ctx, projection.ObservedInputs{
		Tx: tx, Store: projectRecords{Store: s.records, project: s.project}, Project: s.project,
		Cap: s.admissionCap, Steps: s.gatedSteps, Claims: claims, Now: now,
	})
	if err != nil {
		return api.State{}, nil, err
	}
	observed.Daemon = s.daemonInfo(version, boots, firstBootAt, published)
	observed.Settings = s.settings
	// The observed view's admission block is the full state's (api.ObservedState), the P0 bound in
	// force included, and its slots reading alone left out: only the full state serves that.
	if observed.Admission.P0Bound, err = s.p0BoundView(ctx, tx); err != nil {
		return api.State{}, nil, err
	}
	return observed, claims, nil
}

// p0BoundView is the P0 bound in force both views of the state serve under `admission`, read
// through tx as every admission pass reads it (api.P0BoundStateTx). The route reads it beside the
// admission judgement, so it is no part of the block a state event carries (record.AdmissionBlock).
func (s *source) p0BoundView(ctx context.Context, tx pgx.Tx) (*api.P0BoundView, error) {
	bound, err := api.P0BoundStateTx(ctx, tx, s.project, s.p0Bound)
	if err != nil {
		return nil, err
	}
	return &bound, nil
}

// daemonInfo is the daemon block both views of the state serve (api.DaemonInfo), from what each
// read in its snapshot: the store's schema version, the project's boots and the state publication.
func (s *source) daemonInfo(version, boots int, firstBootAt time.Time, published record.StatePublication) api.DaemonInfo {
	return api.DaemonInfo{
		Project:       s.project,
		SchemaVersion: version,
		Boots:         boots,
		FirstBootAt:   firstBootAt,
		StartedAt:     s.startedAt,
		StateSeq:      &published.Seq,
		StateID:       published.StateID,
		StateRun:      s.stateRun,
	}
}

// adoptIdentity is the supervisor's identity for a working copy's adoption (supervise.Deps.Identity)
// over identity, for the repository the claim's issue works (repository): its record's, or, for an
// issue the workflow does not record, the one kept for it at its first launch, or read from
// Dispatch where none is (workflowRuntime.issueRepository), and on the claim's issue, whose plan
// can define the role. The owner the lease is minted for is identity's own to decide, since a
// record written before a transfer names an owner whose installation no longer holds the
// repository. nil without a workflow.
func adoptIdentity(identity func(context.Context, string, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error), repository func(context.Context, string) (ghrepo.Repository, string, error)) func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
	if identity == nil || repository == nil {
		return nil
	}
	return func(ctx context.Context, role claim.Role, issue string) (runtime.GitIdentity, error) {
		repo, _, err := repository(ctx, issue)
		if err != nil {
			return runtime.GitIdentity{}, err
		}
		return identity(ctx, issue, role, repo)
	}
}

// repositoryCachesOf is rt's repository caches when rt is the Sandbox runtime, the one runtime that
// keeps them, and nil under any other.
func repositoryCachesOf(rt runtime.Runtime) func() []sandbox.CacheStatus {
	if keeper, ok := rt.(*sandbox.Runtime); ok {
		return keeper.RepositoryCaches
	}
	return nil
}

// dispatchTokensOf is rt's counts of the Dispatch tokens its launches hand out
// (sandbox.Runtime.DispatchTokens) when the deployment runs under dispatch_token_broker and rt is
// the Sandbox runtime, the one runtime the loader takes that setting under, and nil otherwise, as
// repositoryCachesOf is: a deployment without the setting serves no `dispatchCredential`.
func dispatchTokensOf(cfg config.Config, rt runtime.Runtime) func() sandbox.DispatchTokens {
	if counter, ok := rt.(*sandbox.Runtime); ok && cfg.DispatchTokenBroker {
		return counter.DispatchTokens
	}
	return nil
}

// callerPodOf is rt's pod at an address when rt is the Sandbox runtime, the one runtime that runs
// pods, and nil under any other (api's Options.CallerPod).
func callerPodOf(rt runtime.Runtime) func(netip.Addr) (runtime.CallerPod, bool) {
	if pods, ok := rt.(*sandbox.Runtime); ok {
		return pods.PodAt
	}
	return nil
}
