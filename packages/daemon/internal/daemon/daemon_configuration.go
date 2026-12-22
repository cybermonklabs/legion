package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
	// coreLimits are the limits the workflow core's composed step runs under
	// (workflowcore.RunnerUnder); the zero value is coredaemon.DefaultLimits. A test that waits on
	// the real clock for a work point to come due shortens its work limit. Production never sets
	// it.
	coreLimits coredaemon.Limits
	// podLoadSettle is how long after its agent's registration a role's session load holds the
	// next start into its issue pod (supervise.NewPodStartsSettling), for a rig whose role
	// processes are stand-ins that load no session; zero is the gate's own (supervise.NewPodStarts).
	podLoadSettle time.Duration
	// controllerRetry is the first wait before a failed daemon-launched controller is retried; zero
	// is controllerRetryFirst.
	controllerRetry time.Duration
	// claimIndexRetry is the pause after each failed attempt of the build of the indexes of claims
	// (buildClaimIndexes), by the attempt's number from 1; nil is claimIndexPause.
	claimIndexRetry func(attempt int) time.Duration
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
	// bootCall is the bound of each dependency call of the boot's claim steps (plan.claimCallBound)
	// and of the restore of the held catch-ups once it holds a connection (plan.heldCatchUpsRestore);
	// zero is their production bound, bootCallBound for a claim-step call and bootTimeout for the
	// restore. A test of those bounds sets it a few seconds, so a call that does not answer meets
	// its bound in seconds rather than half a minute. Production never sets it.
	bootCall time.Duration
	// bootCallBegan is told, of each bounded call of the boot (plan.claimCall,
	// plan.heldCatchUpsRestore), the call's name, the moment its context was made and that context's
	// deadline, before the call runs: the seam a test of the boot's bounds reads each call's bound
	// from, rather than inferring it from when a statement began. nil, in production, tells no one.
	bootCallBegan func(call string, began, deadline time.Time)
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
	// probe stands in for the worker image probe under kubernetes: when runtime is replaced, nil is
	// none; with the Agent Sandbox runtime, nil is the real probe, and a probe set here runs in its
	// place, as the live proof of the gateway-class mark sets one, since its kind cluster has no
	// route for the agents' models, whose resolution the real probe holds the image to.
	probe func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error)
	// storeOpenRetry is the policy of the boot's attempts to open the store; nil is the production
	// storeOpenRetry. A test of the ten attempts shortens the waits between them to milliseconds.
	storeOpenRetry *bootprobe.Retry
	// storeTracer sees each statement the boot's store sends (store.OpenGated); nil is none, as in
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
	// (projectHold.check), with code and that daemon's application_name, and when a write finds
	// that another boot of the project took a newer leader epoch (deposed), with code 1 and no
	// name; nil, in production, is os.Exit(code). A test reads the call in its place.
	exitProcess func(code int, holder string)
	// holdStep is told each step of the stop around the project's hold, on the goroutine that runs
	// it: "stop" once the stop has begun and the hold's check has stopped, before the drain
	// (supervision.halt), and "release" just before the hold is let go, last of all
	// (projectHold.release). nil, in production, tells no one. A step waits for it to return.
	holdStep func(step string)
	// profilerListen replaces the profiler's loopback listener in tests.
	profilerListen func(network, address string) (net.Listener, error)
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
	// strandedReportContext tags the advisory report's context for tests; nil leaves it unchanged.
	strandedReportContext func(context.Context) context.Context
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
	// outboxAttached is handed the workflow's outbox once attach has built it, so a whole-daemon
	// test reads what the runner holds (the test daemon's UnreadableRows). nil, in production, is
	// handed nothing.
	outboxAttached func(*outbox)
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
	// afterFactHandlers holds a consumed fact in tests after the workflow handlers ran.
	afterFactHandlers func(context.Context, intake.Fact)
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
	// applyOn gives the test the workflow's apply path on a separate pool.
	applyOn func(func(context.Context, store.TxPool, string, string, intake.Fact) (intake.Result, error))
	// bootSupervisor exposes the boot's supervisor to tests, including without a workflow.
	bootSupervisor func(*supervisor)
	// keepRetiredMachines disables eviction for parity tests.
	keepRetiredMachines bool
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
	// holdCatchUp runs once the boot's listing and its scan of the gateway-class marks have applied,
	// the gateway-class lane running since before the listing, and before the catch-up of the
	// roots that run or wait on a person (catchUpAwaiting), on the boot's own goroutine and on a
	// context the daemon's stop ends; the catch-up begins once it returns. nil, in production, holds
	// nothing. A test holds the catch-up there to read what runs before it ends
	// (TestTheGatewayClassLaneRunsBeforeTheCatchUpEnds).
	holdCatchUp func(ctx context.Context)
	// launchMarkRefused hands a test whose runtime is replaced (runtime) the callback the daemon
	// gives the Sandbox runtime's launches for a gateway-class mark they could not write
	// (sandbox.Options.LaunchMarkRefused, launchMarks), bound as the boot binds it, so the test's
	// runtime calls it where the Sandbox runtime's relaunch would. nil, in production, hands nothing.
	launchMarkRefused func(refused func(ctx context.Context, target runtime.GatewayClassTarget))
	// editSandboxOptions edits the Sandbox runtime's Options the boot builds under `runtime:
	// kubernetes` when runtime is not replaced (prepareSandbox), after the daemon's own wiring of
	// them: the live proof of the gateway-class mark (gateway_class_live_test.go) sets its agent
	// stub there and its two holds of a launch (sandbox.Options.Agent, LaunchAfterTemplate and
	// LaunchBeforeRunning), so the whole daemon runs the real Sandbox runtime on a kind cluster.
	// nil, in production, edits nothing.
	editSandboxOptions func(*sandbox.Options)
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
	// firstMessageKeepEnds is when the keep of the first message that gave a claim its launch ends,
	// zero for every other launch (workflowRuntime.firstMessageKeepEnds): the one reviewer launch
	// with no recorded pull request that waits for one; nil without a workflow, which waits for none.
	firstMessageKeepEnds func(ctx context.Context, c supervise.Claim) (time.Time, error)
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
	recordStartFailure   func(context.Context, claim.Token, supervise.StartObligation, uint64, string) (bool, error)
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
	// worksCurrentRun is the workflow's answer to whether a claim still works its issue's current
	// run, which decides whether its background work holds another claim's adoption of the
	// issue's working copy (supervisor.worksCurrentRun); nil without a workflow, where every claim's
	// background work holds.
	worksCurrentRun func(ctx context.Context, c supervise.Claim) (bool, error)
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
	// launchMarks is how the Kubernetes runtime's launches tell the workflow of a gateway-class
	// mark they could not write (launchMarks, prepareSandbox, sandbox.Options.LaunchMarkRefused):
	// a pointer, so the runtime built inside openSupervision and the boot that binds it once the
	// workflow is open hold the one holder. Nil under tmux, whose panes run in no pod.
	launchMarks *launchMarks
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
	// stateToken is the read-only bearer the state route admits beside the operator's
	// (bootReads.stateToken, api.Options.StateToken), "" for none.
	stateToken string
	secrets    map[string]string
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
	// bootCall is the bound a test gave each dependency call of the boot's claim steps and the
	// restore of the held catch-ups (overrides.bootCall); zero is their production bound,
	// bootCallBound for a claim-step call (claimCallBound) and bootTimeout for the restore.
	bootCall time.Duration
	// bootCallBegan is told of each bounded call of the boot as its context is made
	// (overrides.bootCallBegan, tellBootCall); nil tells no one.
	bootCallBegan func(call string, began, deadline time.Time)
	// podLoadSettle is the pod start gate's settle (overrides.podLoadSettle); zero is the gate's own.
	podLoadSettle time.Duration
	// controllerRetry is the controller keeper's first wait before it retries a failed controller.
	controllerRetry time.Duration
	// claimIndexRetry is overrides.claimIndexRetry, or claimIndexPause where it is nil.
	claimIndexRetry func(attempt int) time.Duration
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
	strandedReported      func()
	strandedReportContext func(context.Context) context.Context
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
	// holdOutbox, beforeStartTask, gateRegistrationRead, statusWriteRead, afterSignOffStatusWrite,
	// beforeOutboxStatusWrite, dropConsumedEvent, failOutboxFinish and outboxAttached are the
	// overrides of those names; nil holds, runs, tells, drops, fails and hands nothing.
	holdOutbox              func(record.OutboxRow) bool
	outboxLaneCount         func(int)
	outboxAttached          func(*outbox)
	beforeStartTask         func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	gateRegistrationRead    func(ctx context.Context, issue string)
	statusWriteRead         func(ctx context.Context, route, issue string)
	afterSignOffStatusWrite func(ctx context.Context, issue string)
	beforeOutboxStatusWrite func(record.OutboxRow)
	dropConsumedEvent       func(intake.Fact) bool
	afterFactHandlers       func(context.Context, intake.Fact)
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
	composer, err := prompts.NewForReview(cfg.StateDir, promptReview(cfg))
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
	claimIndexRetry := o.claimIndexRetry
	if claimIndexRetry == nil {
		claimIndexRetry = claimIndexPause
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
		project: reads.project, operatorToken: reads.operatorToken, stateToken: reads.stateToken, secrets: reads.secrets, privateNameRules: reads.privateNameRules, nats: reads.nats, instructions: instructions, instructionsCopies: copies, planGuidance: planGuidance,
		hookPrompts: reads.hookPrompts, prompts: composer, roleReferences: prompts.RoleReferences(),
		tools: reads.tmux.tools, clock: clock, orphanSweep: orphanSweep, podLoadSettle: o.podLoadSettle, controllerRetry: controllerRetry, claimIndexRetry: claimIndexRetry, stopBudget: stop,
		bootCall: o.bootCall, bootCallBegan: o.bootCallBegan,
		secretsEnroller: secretsEnroller, secretsRegistrar: secretsRegistrar, secretsLogin: secretsLogin, strandedReported: o.strandedReported,
		strandedReportContext: o.strandedReportContext,
		beforeServingLatched:  o.beforeServingLatched,
		pluginRelaunchable:    pluginRelaunchable, plugins: plugins, pluginsSource: pluginsSource, checkLaunch: o.checkLaunch,
		holdOutbox: o.holdOutbox, beforeStartTask: o.beforeStartTask, gateRegistrationRead: o.gateRegistrationRead, statusWriteRead: o.statusWriteRead, dropConsumedEvent: o.dropConsumedEvent,
		afterFactHandlers:       o.afterFactHandlers,
		outboxLaneCount:         o.outboxLaneCount,
		outboxAttached:          o.outboxAttached,
		afterSignOffStatusWrite: o.afterSignOffStatusWrite, beforeOutboxStatusWrite: o.beforeOutboxStatusWrite, failOutboxFinish: o.failOutboxFinish,
		streamWaitBegan: o.streamWaitBegan, beforeDecision: o.beforeDecision, streamListen: o.streamListen,
		fleetAlerts: o.fleetAlerts,
		totalsClock: totalsClock, beforeKeepFinal: o.beforeKeepFinal, paneModes: paneModes,
	}
	if cfg.Runtime.Name == "kubernetes" {
		p.paneActs = ownActs{}
		err = prepareSandbox(cfg, o, reads.sandbox, &p)
	} else {
		err = prepareTmux(cfg, log, o, reads.paneDispatchToken, reads.tmux, &p)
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
