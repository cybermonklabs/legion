package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	legionclock "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// workflowRuntime is the daemon-owned integration surface around the pure transition engine.
// It is absent for Stage 2 configurations, whose unchanged supervision proof deliberately has no
// Dispatch, Apps, or Envoy stream configured.
type workflowRuntime struct {
	// pool is the daemon's guarded pool (store.Pool): every transaction the runtime's loops,
	// lanes and callbacks open comes from it, and each of them marks a context of its own so a
	// second connection asked for under a held one is refused at that call rather than waited for
	// (poolguard.ErrNestedAcquire).
	pool               *store.Pool
	records            record.Store
	engine             *workflow.Engine
	virtualWorkspaceOf func(runtime.Locator) (bool, error)
	admission          *admit.Admission
	handlers           []intake.Handler
	dispatch           dispatch.Client
	// runner is the workflow core's runner (workflowcore.RunnerUnder, under coreLimits), which
	// decides what a phase worker's completion advances and is told each delivery of a task it owed.
	runner *corerun.Runner[coredaemon.WorkflowState, coredaemon.WorkflowEvent, coredaemon.WorkflowEffect]
	// startFailures retries observations that could not be stored while leaving the launch free
	// to continue; the store checks the original live episode again on every attempt.
	startFailures *startFailureQueue
	// alerts is the route shared by the outbox and watched-workflow intake. Alerts go to this
	// route, never to the controller; without a topic they are logged as undelivered.
	alerts *alertline.Route
	// Nil for a workflow that authenticates with dispatch_token_file.
	putProjectController func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	// controllerP0 is `controller_p0`, which each outbox's controller publication reads.
	controllerP0    bool
	blockerEvidence func(context.Context, string) (dispatch.BlockerEvidence, error)
	// recordStore is the Postgres store openWorkflow builds records over (projectRecords), kept so
	// the boot can turn its state events on once the boot event is queued (publishRecordStates).
	recordStore *record.Postgres
	// stateRun is the run id the boot turned the state events on under (publishRecordStates), the
	// `run` of every state message this daemon run publishes, which the state route serves as
	// `daemon.stateRun` (source.stateRun). The boot writes it once, before the API serves.
	stateRun string
	// bootSchemaVersion is the schema version this boot's boot event carries, read in the boot's
	// record (recordBoot), which run's line that turns the state events on names.
	bootSchemaVersion int64
	// issueLocks is the daemon's one coordination of the writers of an issue's Dispatch status
	// (issuelock.Locks), shared by the API's sign_off and close_root, the outbox's status rows and
	// the engine's status repair: one daemon process serves the project, so a lock of the process
	// holds every writer of its issues' statuses.
	issueLocks *issuelock.Locks
	// gatedSteps are the design-gate steps the project gates, which the send-time narrowing of a
	// held architect task reads (rootTask). The catch-up it writes to another tree's architect goes
	// through the engine (workflow.Engine.CatchUpTheTreesOwed) and is composed under the engine's
	// own steps, not these. The empty list gates no step (config.Gates.Steps).
	gatedSteps []record.DesignStep
	// bootRecord is this boot's daemon_boot row, which openWorkflow writes in bootStore before any
	// fact, in the transaction of the reset after an earlier release's boot (recordBoot). While it
	// is set the runtime answers for the row's stamp: a boot that returns before run takes the row
	// over (takeBoot) stamps it at openWorkflow's own failure or at the runtime's stop, which each
	// of run's returns before then calls (stampRecordedBoot), so a daemon_boot row with no end is a
	// boot that never shut down. run records no second row, and stamps the one it took at its own
	// stop.
	bootRecord int64
	bootStore  *store.Store
	// release is the build this daemon names itself by (dispatchRelease), recorded on its boot row
	// once its repair of the open production checks commits (repairOpenChecks,
	// store.RecordBootRelease); "" for a build that names none.
	release string
	// tokens mints every lease the workflow's own reads and writes use. apps is that same token
	// source whole, the leases and the owners each App is installed on (appauth.Source), which
	// the daemon hands on to the runtime it builds and to the API's routes (run, serve): both
	// build gh bundles, which need the owners too. The workflow itself asks for no owner list,
	// so its own code and its tests hold the narrower type.
	tokens appauth.Tokens
	apps   appauth.Source
	// forget drops the token source's cached leases for an App and owner, a token GitHub refused
	// (tokenRefused).
	forget          appauth.Forgetter
	grants          *credential.Grants
	projectID       string
	dispatchProject string
	stateDir        string
	log             *slog.Logger
	// acts is the acts boot chose (newPaneActs): the outbox makes its workspace acts through them
	// (newOutbox), and the backfill reads the repositories' spellings through their reader of the
	// shared clones (paneActs.SharedClones): under a pane user that user's helper owns every shared
	// clone and may have left an entry of its own among them.
	acts paneActs
	// conn is the Envoy NATS connection. It is written only on run's own goroutine while the
	// daemon boots, once per connect attempt: connect runs there, inside bootprobe.Run, which
	// retries it, and a failed attempt stores nil (daemon.go). Every one of those writes is
	// before the serving goroutine starts. It is read afterwards from several others — the serving
	// goroutine's workflowRuntime.stop, reconnectWatchdog, the intake group — and from run itself
	// once awaitStop has returned. Two of those close it at once when the stop's budget runs out
	// (closeNATS), so the field is held atomically rather than leaving each reader to prove its
	// own ordering, and internal/daemon runs under the race detector in CI
	// (//packages/daemon/internal/daemon:daemon_test and its group parts set race = "on", in the
	// test-x86_64 legs of .github/workflows/ci.yaml).
	conn atomic.Pointer[nats.Conn]
	// dialed, when a test sets it, hears the name of each NATS connection the daemon's one dial
	// (dial) opens, so a test can tell that a connection went through it; nil in production.
	dialed    func(name string)
	consumers *intake.Consumers
	// setRepositories replaces the repositories GitHub intake hears, the one route the runtime
	// reaches that stream call by (updateSubscription). The boot leaves it nil, which means
	// w.consumers.SetRepositories: the boot opens the consumers (connect) before anything that
	// hears a repository runs — a fact that records an issue, a launch, the refresher's backfill —
	// so no caller asks whether they are open. A test sets it to a stand-in, since consumers is the
	// concrete *intake.Consumers: a test of the heard set's publication, which has to hold the call
	// while it proves no transaction waits on it, and a test whose runtime opens no
	// consumers and whose launch or backfill hears a repository (hearsNothing).
	setRepositories func(ctx context.Context, repositories []ghrepo.Repository) error
	// setRankProjects stands in for the Dispatch durable's filter update in reader tests.
	setRankProjects func(context.Context, []string) error
	// githubBacklog stands in for the consumers' reading of the GitHub backlog that the start read
	// waits on (awaitGitHubBacklog) in a test. Nil means w.consumers, and a runtime that opens no
	// consumers, as a reader test's, waits for nothing. catchUpBound and catchUpEvery are a test's
	// bound and interval of that wait; zero means startReadCatchUpBound and startReadCatchUpEvery.
	githubBacklog              githubBacklog
	catchUpBound, catchUpEvery time.Duration
	outbox                     *outbox
	// outboxWake is the outbox as the records' wake reaches it (wakeOutbox): the records are built
	// at open, before the outbox exists, and the facts the boot applies before attach write rows
	// through them, so the wake forwards to whatever attach has stored, and to nothing before
	// then — the outbox's boot sweep finds every row written before it ran. The engine's read of a
	// step's agent reaches the supervisor through it too (stepAgent), and reads nothing before.
	outboxWake atomic.Pointer[outbox]
	// gatewayClassLane is the boot's own outbox runner of the gateway-class lane alone
	// (startGatewayClassLane), which runs from before the boot's listing, before the roots'
	// catch-up and attach; nil where the runtime writes no mark (gatewayClassWriter) or
	// before the boot started it. The records' wake of a row of that lane reaches it (wakeOutbox),
	// and the outbox attach builds leaves the lane to it.
	// stopGatewayClassLane ends it and waits for it to return (stop). stopLaunchMarks ends the
	// drainer of the launches' words (launchMarks.bind) and waits for it, nil where none was bound.
	gatewayClassLane     atomic.Pointer[outbox]
	stopGatewayClassLane func()
	stopLaunchMarks      func()
	catchUps             *catchUpPacing
	// totalsClock is the clock of each fact's reads of its agents' totals and its waits for their
	// final totals (readTotals): plan.totalsClock, which run sets before any fact applies. nil, in
	// a runtime a test builds by hand, is the wall clock.
	totalsClock supervise.Clock
	// totalsRead is overrides.totalsRead, a test's seam after each fact's reads (readTotals). nil
	// runs nothing.
	totalsRead func(agents []claim.Token, reads workflow.FactReads)
	// finalsWaitBegan is overrides.finalsWaitBegan, a test's seam once a fact begins to wait for
	// writes of final totals (awaitKept). nil runs nothing.
	finalsWaitBegan func(agents []claim.Token)
	// taskConfirmedApplied is overrides.taskConfirmedApplied, a test's seam after each
	// confirmation of a task has been applied (taskConfirmed). nil runs nothing.
	taskConfirmedApplied func(token claim.Token, delivery string, err error)
	// pauses is the project's pause (projectPause): the pause service the
	// API's routes are handed, with the stop transaction, the let-out stamp and the after-commit
	// steps the machines and the service call. run builds it once this runtime is open and before
	// supervision, since a pause's stops run on this runtime's outbox; a runtime a test builds by
	// hand holds none.
	pauses *projectPause
	// limits are where the deployment's claim budgets run out (supervise.Limits, built once at
	// daemon_supervision.go's Deps), taken from the supervisor at attach: a failed claim's fact
	// carries them to the workflow engine (applyTerminal), which holds neither the claim nor the
	// configuration and so has no other way to read them.
	limits supervise.Limits
	// dropConsumedEvent is overrides.dropConsumedEvent, taken at attach: the facts of the intake
	// consumers the workflow's handlers skip (consumerHandlers). nil, in production, skips none.
	dropConsumedEvent func(intake.Fact) bool
	// bootID disambiguates this boot's synthetic Dispatch consumer position facts from another
	// boot's, or another project's daemon: processed_events is keyed only on (source, event_id),
	// shared by every project's daemon in the database, and a stream recreated by a later boot
	// would otherwise repeat the same (ack floor, idle) pairs and have its own releases swallowed
	// as duplicates of the previous boot's.
	bootID string
	// caughtUp names each root (key and generation) the boot's catch-up finished, so a retry of the
	// catch-up resumes after it rather than reading it again (catchUpAwaiting), and the reconcile's
	// retry does not hold it again (holdForCatchUp). The boot alone writes it, from its one
	// readiness goroutine.
	caughtUp map[string]struct{}
	// checkStatesRead is how far the boot's catch-up of check states read each issue's log, and
	// whether it finished the issue, caught up or passed over, so a retry of that catch-up reads on
	// after the last event it handled rather than from the issue's cursor, and passes over an issue
	// it finished (catchUpCheckStates). The boot alone writes it, from its one readiness goroutine.
	checkStatesRead map[string]*checkStatesProgress
	// listedSeqs is how far each issue's Dispatch event log had run when the boot's listing read
	// it (reconcile, dispatch.IssueSummary.LastSeq), so the boot's catch-up of check states reads
	// no log that runs no further than its cursor (catchUpCheckStates), which clears it once it
	// finishes. The boot alone writes it, from its one readiness goroutine.
	listedSeqs map[string]int64
	// catchUpRootTimeout bounds each attempt of a boot catch-up of one root, or of one page of an
	// issue's log the catch-up of check states reads (readWithRetries); zero means bootTimeout. A
	// test shortens it.
	catchUpRootTimeout time.Duration
	// catchUpRetryDelay is the wait between two reads of one issue Dispatch refused with an error
	// it may stop giving; zero means catchUpRetryDelay's default. A test shortens it.
	catchUpRetryDelay time.Duration
	// holdPollInterval is pollHoldRelease's ticker period; zero means the production default. A
	// test shortens it to bound how long a release takes to observe.
	holdPollInterval time.Duration
	// controllerWake is tickController's period (`controller_wake_interval_seconds`); zero, in a
	// test that builds the runtime by hand, means the configuration's default hour.
	controllerWake time.Duration
	// controllerFirstWake replaces firstControllerTick in a test; zero is the production delay.
	controllerFirstWake time.Duration
	// controllerTicks is overrides.controllerTicks: when not nil, tickController applies a tick at
	// each moment it delivers and at no other, in place of both its timers. nil, in production, is
	// the timers.
	controllerTicks <-chan time.Time
	// workerTicks, when not nil, is tickWorkerLane's one source of ticks, in place of its
	// tickPeriod ticker: a test delivers the moments. nil, in production, is the ticker.
	workerTicks <-chan time.Time
	// keptSweepTicks is overrides.keptSweepTicks, the intake consumers' KeptSweepTicks (connect):
	// when not nil, the deletion pass of kept facts runs once per moment it delivers. nil, in
	// production, is the pass's ticker.
	keptSweepTicks <-chan time.Time
	// idlePeriod is how long an issue pod must have had no turn in progress and no turn due
	// before the daemon releases it (runtime.kubernetes.idle_release.idle_minutes); zero turns
	// release off, as `idle_minutes: 0` and every runtime but Kubernetes do. idleStore is the
	// daemon's store, which holds the idle view and the release's mark, and idleRuntime the
	// runtime the pass asks about the pod itself — its image, its Sandbox (issuePods); both nil
	// when release is off. idleTick is the tick's period, zero being idleTickInterval; a test
	// shortens it.
	idlePeriod  time.Duration
	idleStore   *store.Store
	idleRuntime issuePods
	idleTick    time.Duration
	// idleRepositoryDrifted is whether the issue's pod was built from a repository its record no
	// longer holds (supervision.podRepositoryDrifted), the idle rule's repository hold. It is a
	// function and not the runtime for the reason plan.recordedRepository is one: the
	// answer is a reading of the runtime against the workflow's own record, and the pass wants
	// the reading. Nil where release is off and in a test that builds the runtime by hand, which
	// reads as no drift.
	idleRepositoryDrifted func(ctx context.Context, issue string) bool
	// releaseMark is the daemon's project release mark, set by attach: while it holds, the idle and
	// unowned ticks decide no pod (idlePass) and the wakes fire nothing (wakePass). Nil, in a test
	// that builds the runtime by hand, holds nothing.
	releaseMark *projectRelease
	// releaseStopped is the claims a boot found stopped by a project release whose sessions do not
	// hold their roles yet, the set attach also gives the outbox: a claim's turn or failure takes
	// it out (claimDurableState). Nil, in a test that builds the runtime by hand, holds no claim.
	releaseStopped *releaseStoppedClaims
	// now is the daemon's one clock (overrides.clock, the machines' clock, the wall clock in
	// production), which the engine stamps its deadlines with (workflow.Config.Clock) and the
	// idle, wake and stuck passes read their now from, so a test clock moves all of them
	// together; nil, in a runtime a test builds by hand, is the wall clock (clockNow).
	now func() time.Time
	// entrySweep is tickEntrySweep's period, zero being entrySweepInterval; a test shortens it
	// so it waits out its own period rather than the daemon's minute.
	entrySweep time.Duration
	// lingerWake carries the deadline each admission pass that judges the block reports (admit's
	// block rule, Admission.Apply), the next moment that block can change with no write, to the
	// daemon's one timer for it (wakeAtLingerDeadlines); openWorkflow registers it with the
	// admission pass.
	lingerWake *lingerWake
	rankWake   chan struct{}
	// rankClock is the rank reader's clock (rankReadClock): the request stamp of each decision, and
	// the waits for a retry and for a decision's expiry. nil means real; a test supplies a
	// clocktest.Fake to choose when a wait ends.
	rankClock legionclock.Clock
	// owedPasses carries each owe and each committed pass admission reports (admit's pass rule,
	// Admission.Apply) to the daemon's one timer for the owed admission pass (wakeForOwedPasses);
	// openWorkflow registers it with the admission. owedRest is the floor of the rest that timer
	// keeps after the last pass (overrides.owedRest), zero being owedPassRest; a test lowers it.
	owedPasses *owedPassTimer
	owedRest   time.Duration
	// outboxSweep is how often the outbox sweeps its lanes (overrides.outboxSweep), which attach
	// hands the outbox (outbox.sweepEvery); zero is outboxLease.
	outboxSweep time.Duration
	// coreLimits are the limits the workflow core's composed step runs under (overrides.coreLimits,
	// which openWorkflow takes before it builds the engine); the zero value is
	// coredaemon.DefaultLimits.
	coreLimits coredaemon.Limits
	// holdWarnAfter and holdWarnEvery bound the watchdog log a hold that never releases gets: zero
	// means the production defaults. A test shortens both to bound how long the warning takes to
	// observe.
	holdWarnAfter, holdWarnEvery time.Duration
	// reconnectPollInterval and reconnectWarnEvery bound reconnectWatchdog's ticker and how often
	// it logs while NATS has not reconnected: zero means the production defaults. A test
	// shortens both to bound how long the warning takes to observe.
	reconnectPollInterval, reconnectWarnEvery time.Duration
	// githubAPI is the GitHub REST root the workflow calls: the per-issue read reads under it, and
	// the outbox's issue_branch rows call under it. Empty, in production, is
	// https://api.github.com, and a test points it at a stand-in.
	githubAPI string
	// defaultBranches is each repository as GitHub names it and its default branch, read under
	// githubAPI and kept defaultBranchTTL: what an issue's record takes its repository and default
	// branch from when it is first recorded (ResolveRepository, through the repository state that
	// its preparations fill). Every read of it is made of the repository the rename rule serves
	// the asked-for one as (repositories.serving), so a name recorded before a configured rename's
	// transfer is read on the installation that holds the repository now.
	defaultBranches *defaultBranches
	// roleFiles reads a repository's role file, `.legion/roles/<role>.md`, for a launch:
	// a worker's at its issue's recorded default branch and the controller's from the project's
	// default repository (repositoryRoles), which the plan lends the launch's specs and the
	// controller secret route.
	roleFiles *repositoryRoles
	// repositories is the repository state: what GitHub answered for each repository the daemon
	// prepared, and the repositories the live records name. installs answers each App's
	// installation on a repository (prepareName). followRequested counts the follows asked for
	// (requestFollow, requestFollowOf), followApplied is the last of them a pass completed
	// (followRecorded), and followEvery and followOwed, under followMu, are what the follows no
	// pass has taken yet are of: every recorded issue (followEvery), which a boot's listing asks
	// for, and each recorded issue a follow is owed for alone (followOwed): requestFollowOf says
	// who asks for one, and oweFollows what a pass gives back. recovering is each repository,
	// lowercased, GitHub answered for again whose issues are still to recover from Dispatch's
	// listing (recoverRepositories): one a preparation left unread and whose reads a later
	// preparation got answered, or that a recovery found an entry of another name answering for
	// (readAnswered, deferUnreadIssues), under recoveringMu. silenced is, by the same
	// repository, each issue whose apply said nothing because the repository was unread
	// (noteUnread), which the repository's recovery takes into its scope whatever the issue
	// resolves to by then; releaseWaits is, by repository, each child a release_children left
	// unrecorded on it (awaitRecovery), whose architect the recovery tells of each it did not
	// record (tellReleaseWaits), and which leave with the repository's own marker where a pass
	// stops reading GitHub for it (settleRecovery, tellLetGoWaits); recoveryHeldSince is when a
	// recovery's listing was first found held with waits to tell (zero for none), so a hold past
	// the read bounds' holdBound (repositoryReadBounds) tells them, and recoveryBoundChecked
	// whether a run of the recovery has begun with that bound passed (recoverRepositories), after
	// which the refresher no longer cuts its wait to it.
	// recheckAfter is the refresher's wait before it runs a job of its own (refreshRepositories),
	// time.After when nil; a test sees each wait through it.
	repositories         *repositories
	installs             appauth.Installations
	followMu             sync.Mutex
	followRequested      atomic.Uint64
	followApplied        atomic.Uint64
	followEvery          bool
	followOwed           map[string]bool
	recoveringMu         sync.Mutex
	recovering           map[string]bool
	silenced             map[string]map[string]bool
	releaseWaits         map[string]map[string]releaseWait
	recoveryHeldSince    time.Time
	recoveryBoundChecked bool
	recheckAfter         func(time.Duration) <-chan time.Time
	// listedWritesOwed is each recorded issue a listing left out of admission because the read of
	// its event log for the write of its listed status failed on Dispatch's side
	// (listedWriteLeftOut), with what the retry after the boot owes it (listedWriteOwed), under
	// listedWritesMu: that retry, the refresher's eighth job, reads each one again
	// (retryListedWritesOnce).
	listedWritesMu   sync.Mutex
	listedWritesOwed map[string]listedWriteOwed
	// issueReconcileWake is the issue reconcile's wake, the refresher's ninth job (reconcileOwed),
	// one request held at most (wake), and issueReconcileOwed what its next pass owes, under
	// issueReconcileMu: the issues whose Dispatch event the intake gave up
	// (intake.ConsumerSpec.DispatchGivenUp), and whether every issue of the project is owed a read
	// because the Dispatch consumer was created past a gap (intake.ConsumerSpec.DispatchGap).
	// issueRepairs counts every field of a record the reconcile has repaired since the daemon
	// started, which each repair's line carries.
	issueReconcileWake chan struct{}
	issueReconcileMu   sync.Mutex
	issueReconcileOwed issueReconcileOwed
	issueRepairs       atomic.Uint64
	// rereadWake, recoverWake, heardWake, heldWake, liveWake and followWake are the refresher's
	// wakes, one request held at most each (wake): a bad answer kept outside the refresher (its
	// second job's clock), a repository left unread or answered again (its third,
	// recoverRepositories), a consumer update JetStream refused (its fourth, republishHeard), a
	// default branch held through a rate limit (its fifth, rereadHeldBranches), a write that can
	// change the live records (its sixth, refreshLive), and a follow asked for (its seventh,
	// followRecorded). heldReads is each repository whose default branch is held through a rate
	// limit, by its lowercased <owner>/<name>, with the limit's end
	// (heldThroughLimit), under heldMu. backfillPending marks a record the backfill left without
	// its repository columns, which the second job tries again (backfillLater).
	rereadWake, recoverWake, heardWake, heldWake, liveWake, followWake chan struct{}
	heldMu                                                             sync.Mutex
	heldReads                                                          map[string]limitedRead
	backfillPending                                                    atomic.Bool
	// heard is what GitHub intake hears (heardRepositories): the boot's set (heardAtBoot), each
	// repository a record first names, a launch works or the refresher's backfill writes on a
	// record added to it with no read of the records (hearOrPend, hearRepository), and the whole set
	// published again after JetStream refused an addition (republishHeard). Every write holds
	// heardMu, and publishes a set that holds every repository the one before it held; a recording
	// reads it with no lock at all, so one whose repository it names waits on nothing
	// (hearRepository, which says why reading it without the lock is sound).
	// heardPending marks a consumer update JetStream refused, and heardMissed is each repository
	// whose own addition it refused, under heardMu, which the refresher's next publication adds.
	// unread is each repository whose GitHub reads a preparation could not make (leaveUnread) or
	// the boot's listing did not make (leaveForRecovery), lowercased, with why, under
	// recoveringMu: while any is, the refresher recovers again of its own and so reads GitHub again
	// for the issues each left. unreadMarks is, by the same repository, the last mark a
	// preparation's failure or GitHub's answer gave it (markUnread, readAnswered), each a value of
	// the sequence unreadMarked no mark held before, under recoveringMu. It exists because a
	// marker already present is no evidence that nothing happened: leaveUnread returns at once
	// when the repository was unread already, recording nothing, so without the mark a preparation
	// that failed inside a recovery's own window — an issue moved to todo after its listing was
	// read — is invisible to the pass that then lets the repository go, and that issue's note of
	// its silence is read by no later pass (settleRecovery). cacheRepos is what the runtime keeps
	// a repository cache of (cacheRepositories), published for the sweep to read without a lock.
	heardMu      sync.Mutex
	heard        atomic.Pointer[[]ghrepo.Repository]
	heardPending atomic.Bool
	heardMissed  []ghrepo.Repository
	unread       map[string]string
	unreadMarks  map[string]uint64
	unreadMarked uint64
	cacheReposMu sync.Mutex
	cacheRepos   atomic.Pointer[[]ghrepo.Repository]
	// launched is the repository and default branch kept for each issue the workflow does not
	// record, by its lowercased key, at the first launch of a claim on it (unrecordedRepository),
	// under launchedMu; workspaceHeld is whether an issue still holds its workspace, which a kept
	// one is answered only while it does (keptRepository): its Sandbox under Kubernetes, its
	// workspace directory otherwise, set at attach, and nil — no workspace held — before it.
	launchedMu    sync.Mutex
	launched      map[string]ghbranch.Repository
	workspaceHeld func(issue string, repo ghrepo.Repository) bool
	// reviewAppLogin is the review App's bot login from its boot lease, as the engine holds it: a
	// review it submits decides a round by that login and the reviewer's recorded session
	// (workflow's DecidesRound), so reviewerCanWrite asks GitHub nothing about it.
	reviewAppLogin string
	// oneApp is github_apps.one_app_for_both_roles.
	oneApp bool
	// permissions holds, by repository and login, until when reviewerCanWrite's read of GitHub
	// stands as no write access; permissionTTL is how long one stands, zero, in production, being
	// reviewPermissionTTL, and a test shortens it. limitedUntil is when GitHub's last rate limit
	// stops asking to be left alone: while it stands, no read is made.
	permissionsMu sync.Mutex
	permissions   map[permissionKey]time.Time
	permissionTTL time.Duration
	limitedUntil  time.Time
	// failed carries the first supervision terminal fact that could not be applied. serve stops
	// the daemon with it: the claim's terminal state is durable, so the next boot's replay applies
	// the fact the failed callback lost.
	failed chan error
	// readied is the architects claimReady recorded whose waiting notices releaseReadied has not
	// released yet.
	readied *wakeSet[claim.Token]
	// handedOff is each read of a task's pull request an agent's handoff the API recorded asked
	// for (handoffCompleted) that readHandedOff has not made yet, taken in the order of their issues
	// and then their tasks (compareTaskReads), which is what makes a second completion of the same
	// task, while the first is still queued, one read rather than two.
	handedOff *wakeSet[taskRead]
	// mergeStates is each pull request a fact owes a read of GitHub's merge state (queueMergeStateOf,
	// the engine's Config.ReadMergeState: a review with unresolved GitHub state or a head move on an
	// active issue), each the start read
	// found GitHub still computing (readIssuesAtStart), and each a second read of a conflicting head
	// left reading no answer (queueMergeStateFollow), that readMergeStates has not started a ladder
	// for yet; mergeStateQueued is what each of them asked for, the pull request its ladder hands
	// to the reads of its base, as the read that handed it over held it, or nil for a climb
	// (queueMergeStateRead); and mergeStateRunning each pull request whose ladder is still climbing
	// (mergeStateRun), which is why a second fact of a pull request already being read starts no second
	// ladder. mergeStateRetry is how long a ladder waits between reads of a state GitHub answers
	// `unknown` for, the unit the reads after a ladder wait in, and how long the outbox's
	// merge-queue read and second conflict read wait before they read again (mergeStateWait, which
	// attach hands the outbox), mergeStateLadderWait when zero, which a test shortens
	// (overrides.mergeStateRetry). mergeStateClock is the ladders' clock (ladderClock):
	// nil means real; a test supplies a clocktest.Fake to choose when a wait ends.
	//
	// baseReads is each base of a repository whose owed pull requests the daemon reads in batches
	// (merge_state_batches.go's baseRead): a push to that base owes them a read (queueBaseMergeStates,
	// the engine's Config.ReadBaseMergeStates), or a ladder handed it a head GitHub still answers
	// `unknown` for (followOnBase). baseReadOf is the base each owed pull request is read under,
	// baseWake the bases readBaseMergeStates has not started a batch ladder for yet, and baseAsks
	// the number of the last request put in any batch (putLocked, baseOwed.asked): one count for
	// the runtime, so a batch made again for a base whose last batch ended reuses no number a climb
	// or a read still holds. All of it is guarded by mergeStateMu, so a request moves a pull request
	// between a ladder of its own and its base's batch under one lock. baseChunk is how many pull
	// requests one query of a batch asks for, baseReadChunk when zero, which a test shortens.
	mergeStates       *wakeSet[pullRead]
	mergeStateMu      sync.Mutex
	mergeStateQueued  map[pullRead]*record.PullRequest
	mergeStateRunning map[pullRead]*mergeStateRun
	mergeStateRetry   time.Duration
	mergeStateClock   legionclock.Clock
	baseWake          *wakeSet[string]
	baseReads         map[string]*baseRead
	baseReadOf        map[pullRead]string
	baseAsks          uint64
	baseChunk         int
	// gates is each installation's GraphQL queries, by the implement App's scope for the owner
	// (implementScope; merge_state_gate.go's queryGate): one rate-limit hold, one pace and one
	// query at a time, shared by every base's batch of that installation. gateMu guards the map.
	// graphQLShare is the share of the time each gate's queries may keep GitHub at work, the
	// configuration's `github_graphql_share` (queryShare).
	gateMu       sync.Mutex
	gates        map[string]*queryGate
	graphQLShare float64
	// etags is what the conditional reads of a pull request and of its base's rules keep
	// (githubrest.ETags, readPullRequest, readBaseRules): GitHub answers an unchanged one 304, which
	// costs the implement App's installation none of its rate limit.
	etags *githubrest.ETags
	// appCalls are the start's App-call bounds the daemon was given (overrides.appCalls), nil for
	// the production ones (callBounds): they bound the start's App calls and the runtime's reads
	// that take the same bound (recordedRepositories, recordedBranches, rereadHeldBranches).
	appCalls *appCallBounds
	// readBounds are the bounds of the runtime's reads for a repository and of the refresher's
	// waits, nil for the production ones (reads). Only a test sets them (withReads).
	readBounds *repositoryReadBounds
	// rates is the GitHub rate reading (rateReader), which run starts beside the other loops:
	// the reading of the token manager the workflow makes itself, and nil beside a token source
	// a test supplies, whose calls nothing counts.
	rates *rateReader
	// rateEvents is the daemon's github_rate messages (rateEvents), which run
	// publishes on the workflow's NATS connection beside the other loops: of the same counter as
	// rates, and nil beside a token source a test supplies.
	rateEvents *rateEvents
	// receipts belongs to the owned token manager and REST transport, and closes after they stop.
	// A supplied token source owns no stream, so this is nil when ownsTransport is false.
	receipts *githubrate.ReceiptStream
	// ownsTransport says the workflow put the process's REST client on its rate counter's
	// transport (countingTokens), which stop gives back, so no later boot or test inherits it. A
	// workflow over a supplied token source put nothing there, and resets nothing.
	ownsTransport bool
}

// openWorkflow opens the workflow in the order a refusal names its cause: the configuration, the
// Apps' logins, the proof of each App's key (proveAppKeys, which records the owners each App is
// installed on into installed), the records and the pool, the boot's own record, in one
// transaction with the reset of the project's design gates where an earlier release booted since
// this release's last boot (recordBoot), the fill of any record written before the record
// carried its repository (backfillRepositories, which leaves a record it cannot fill for the
// refresher), then the deployment's design-gate steps queued for the project's Dispatch row
// (queueGatedStepsPublish) and the recorded gate of every issue Dispatch has not closed queued
// for its own, with a seed for each step that waits on an ancestor's request
// (queueRecordedGatesPublish). The key proof under the App's JWT mints no token for an owner. It
// reads GitHub for a repository only to fill a record that lacks its repository columns, one read
// per such record bounded by the read attempt bound (repositoryReadBounds.attempt, backfillRead),
// which mints the token that read needs, a read that fails leaving the record for the refresher;
// the preparation of the
// repositories the records name is the refresher's first job, once the API serves
// (prepareAtStart), beside the boot, so no other read of GitHub for a repository here can stop or
// slow the boot. The boot's one-time rename pass, which runs after this (renameAtBoot), reads
// GitHub for a configured pair only while a stored row still names the pair's `from`.
//
// dispatchTransport presents the Dispatch credential boot settled (dispatchCredential): the bearer
// dispatch_token_file names, or the daemon's own broker token under dispatch_token_broker. Every
// Dispatch call of the workflow goes through it.
//
// hookPrompts are the words boot read for every hook whose `prompt_file` names a file, by hook
// name (readBoot): the engine is given each hook's words, never a path.
//
// pacer is the daemon's one wake pacer as the engine's catch-ups reach it (run builds it, before
// this and before supervision, whose launches wait in the same two queues): the catch-up a start
// writes in place of a launch joins its second queue (workflow's claimReady, catchUpPacing), and
// nil while the operator paces nothing, which is the engine's reading of the pacing off — the
// catch-up is then due at once, as it always was.
//
// release is the build the daemon's Dispatch client names itself by (dispatch.Release); empty names
// none.
//
// clock is the daemon's one clock (the machines', overrides.clock), which the engine and this
// runtime's idle, wake and stuck passes read (workflowRuntime.now); production passes the wall
// clock.
//
// source is the random source every `random` experiment is drawn with (overrides.experimentSource):
// the engine holds it, and the admission draws with the engine's (workflow.Engine's
// ExperimentSource). nil is the engine's own, experiment.CryptoSource.
//
// appCalls are the start's App-call bounds (overrides.appCalls): nil, in production, is
// productionAppCalls.
//
// acts is the acts boot chose for this host's workspaces (plan.paneActs), which the outbox makes
// its workspace acts through and through which the backfill reads the shared clones.
//
// run is the id of this daemon run (run's runID), which the boot event the boot's record queues
// carries (recordBoot).
//
// coreLimits are the limits the workflow core's composed step runs under (overrides.coreLimits):
// the zero value, in production, is coredaemon.DefaultLimits.
func openWorkflow(ctx context.Context, cfg config.Config, st *store.Store, run string, projectID string, dispatchTransport http.RoundTripper, hookPrompts map[string]string, repos *repositories, installed *appauth.Installed, log *slog.Logger, suppliedTokens appauth.Source, githubAPI string, pacer *wakepace.Pacer, release string, clock func() time.Time, source func(uint64) (uint64, error), appCalls *appCallBounds, acts paneActs, coreLimits coredaemon.Limits, quota *gitHubQuotaListener) (opened *workflowRuntime, _ error) {
	if cfg.DispatchURL == "" {
		return nil, nil
	}
	// The steps below are the boot's and run one after another, so they share one hold mark for
	// the pool (poolguard.WithTransactionTracking): the repository backfill and the two publications
	// it queues are refused a second connection taken under one of their own transactions
	// (poolguard.ErrNestedAcquire) instead of waiting for a boot that can no longer finish.
	ctx = pg.Track(ctx, pg.ClassBoot)
	log.Info("legion workflow boot stage", "stage", "config")
	tokens := suppliedTokens
	var owned *appauth.Manager
	var rates *rateReader
	var events *rateEvents
	var receipts *githubrate.ReceiptStream
	if tokens == nil {
		// Every call the daemon makes to GitHub with an installation token counts on that
		// installation (countingTokens): the manager's own and every workflow read's, all through
		// the process's REST client. The rate reading logs the counts beside GitHub's own counters,
		// and the github_rate messages publish them on the notification stream each minute, the
		// installations a token_command releases written to the database at each release
		// (recordRateReleases).
		// The manager mints at the same GitHub root as the workflow reads (empty is
		// api.github.com).
		var counter *githubrate.Counter
		owned, counter = countingTokens(cfg.GitHubApps, githubAPI, recordRateReleases(st.Pool(), log), log)
		if quota != nil {
			quota.observe(counter)
		}
		receipts = githubrate.NewReceiptStream(githubrate.NativeIdentity("daemon", cfg.Revision), log, time.Now)
		counter.SetReceiptStream(receipts)
		tokens = owned
		rates = newRateReader(owned, counter, cfg.GitHubApps, cfg.Project, githubAPI, log)
		events = newRateEvents(counter, st.Pool(), cfg.GitHubApps, cfg.Project, rates.listedScopes, log)
	}
	// The process runs one workflow, which owns the REST client's transport and the manager it
	// made. A boot that fails before returning the workflow gives the transport back and closes
	// the manager, so neither the counter nor a token_command outlives the failed boot.
	ownsTransport := owned != nil
	defer func() {
		if opened != nil {
			return
		}
		if owned != nil {
			owned.Close()
		}
		if ownsTransport {
			githubrest.SetTransport(nil)
			receipts.Close()
		}
	}()
	installs, ok := tokens.(appauth.Installations)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source answers no App installation on a repository, which the daemon reads both role Apps' installations on each repository it works with")
	}
	logins, ok := tokens.(appauth.Logins)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source answers no App login, which the workflow judges pushes and reviews by")
	}
	forget, ok := tokens.(appauth.Forgetter)
	if !ok {
		return nil, fmt.Errorf("the GitHub App token source cannot drop a token GitHub refused, which a review's reads mint again")
	}
	client := daemonDispatchClient(cfg, dispatchTransport, release, log)
	w := &workflowRuntime{
		tokens: tokens, apps: tokens, forget: forget, installs: installs, dispatch: client, repositories: repos,
		grants: credential.New(nil), projectID: projectID, dispatchProject: cfg.Project, stateDir: cfg.StateDir, acts: acts, log: log, release: release,
		failed:     make(chan error, 1),
		rereadWake: make(chan struct{}, 1), recoverWake: make(chan struct{}, 1), heardWake: make(chan struct{}, 1),
		heldWake: make(chan struct{}, 1), liveWake: make(chan struct{}, 1), followWake: make(chan struct{}, 1), issueReconcileWake: make(chan struct{}, 1),
		readied: newWakeSet[claim.Token](), handedOff: newWakeSetBy(compareTaskReads), mergeStates: newMergeStateSet(),
		mergeStateRunning: map[pullRead]*mergeStateRun{}, baseWake: newWakeSet[string](), etags: githubrest.NewETags(etagBytes),
		controllerWake: cfg.ControllerWakeInterval, githubAPI: githubAPI, now: clock, graphQLShare: cfg.GitHubGraphQLShare, appCalls: appCalls,
		defaultBranches: newDefaultBranches(tokens, repos, githubAPI, defaultBranchTTL, time.Now),
		rates:           rates, rateEvents: events, receipts: receipts, ownsTransport: ownsTransport, coreLimits: coreLimits,
	}
	// A read of a default branch GitHub's rate limit refuses, answered from the branch held, is
	// logged and read again once the limit has passed, wherever it is made.
	w.defaultBranches.onHold = w.heldThroughLimit
	w.roleFiles = newRepositoryRoles(tokens, repos, githubAPI, w.defaultBranches, cfg.Project, client.ProjectDefaultRepo, clock, log)
	// The alert route is made before any GitHub call, so a deployment whose alert topic names no
	// topic stops here, before the boot spends anything.
	alerts, err := alertRouteFromEnvironment(ctx, log, cfg.Project)
	if err != nil {
		return nil, err
	}
	w.alerts = alerts
	log.Info("legion workflow boot stage", "stage", "appauth")
	// One policy and one clock for every wait of the start for GitHub's rate limit: the App logins
	// read, then the key proof (appCallBounds.rateLimits).
	waits := newStartWaits(w.callBounds())
	reviewAppLogin, err := appLoginsAtBoot(ctx, logins, cfg.GitHubApps.OneAppForBothRoles, waits, log)
	if err != nil {
		return nil, err
	}
	w.oneApp = cfg.GitHubApps.OneAppForBothRoles
	implementCredential := "private_key_command"
	if cfg.GitHubApps.Implement.TokenCommand != "" {
		implementCredential = "token_command"
	}
	log.Info("legion daemon: github apps", "project", cfg.Project, "one_app_for_both_roles", w.oneApp,
		"implement_app_id", strings.TrimSpace(cfg.GitHubApps.Implement.AppID), "review_app_id", strings.TrimSpace(cfg.GitHubApps.Review.AppID),
		"review_login", reviewAppLogin, "implement_credential", implementCredential)
	readOwners := tokens.InstalledOwners
	if owned != nil {
		readOwners = owned.BootInstalledOwners
	}
	if err := proveAppKeys(ctx, readOwners, installed, w.oneApp, waits, log); err != nil {
		return nil, err
	}
	// The database is shared by every project's daemon: the workflow reads this project's issues.
	// The rows the workflow writes through these records wake the outbox's lanes (projectRecords),
	// through the runtime, since the outbox itself is built later (attach), and each write that can
	// change the live records asks the refresher to read them again at its commit (wakeLive). The
	// record store is kept beside the scoped records for the switch that turns its state events on
	// (publishRecordStates).
	w.catchUps = &catchUpPacing{ctx: ctx, pool: st.Pool(), pacer: pacer, now: clock, wake: w.wakeOutbox, log: log}
	if cfg.BlockerMergeEndsWait {
		w.blockerEvidence = client.BlockerEvidence
		w.recordStore = record.NewStoreWithBlockerMerges(cfg.Project, 2*cfg.ControllerWakeInterval, clock)
	} else {
		w.recordStore = record.NewStore()
	}
	w.records = projectRecords{Store: w.recordStore, project: cfg.Project, wake: w.wakeOutbox, live: w.wakeLive, log: log, catchUps: w.catchUps,
		gateSteps: cfg.Gates.Steps(), publishGates: true}
	w.pool = st.Pool()
	w.startFailures = newStartFailureQueue(func(ctx context.Context, token claim.Token, identity supervise.StartObligation, launch uint64, text string) (bool, error) {
		if identity.Project != w.dispatchProject {
			return false, fmt.Errorf("the start failure names project %s, not this daemon's project", identity.Project)
		}
		var written bool
		err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			written, err = w.records.RecordLiveStartFailure(ctx, tx, token, identity, launch, text)
			return err
		})
		return written, err
	}, time.Second)
	engineCfg := engineConfig(cfg, reviewAppLogin, hookPrompts)
	// The engine reads and writes the pod tables of the idle release through the store's own
	// view of this project (store.Store.PodRecordsOf), which derives the claim token's spelling
	// of the project the tables are keyed by.
	if engineCfg.Pods, err = st.PodRecordsOf(cfg.Project); err != nil {
		return nil, err
	}
	engineCfg.Repositories, engineCfg.NoteUnread = w, w.noteUnread
	engineCfg.ReadMergeState, engineCfg.HearRepository, engineCfg.LinksTaken = w.queueMergeStateOf, w.hearRecorded, w.linksTaken
	engineCfg.FollowIssue = w.requestFollowOf
	engineCfg.ReadBaseMergeStates, engineCfg.BasePushed = w.queueBaseMergeStates, w.roleFiles.pushed
	w.keptFactsConfig(&engineCfg)
	engineCfg.StepAgent = w.stepAgent
	engineCfg.ReadTotals = w.readTotals
	// The one wake the engine causes is the catch-up a start writes in place of a launch
	// (workflow's claimReady), and it is paced with the launches it stands among, in the one
	// pacer run built for both lanes. A deployment that paces nothing gives the engine no hold at
	// all, which is the pacing off: the engine then writes that catch-up due at once, as it
	// always did.
	if pacer != nil {
		engineCfg.HoldCatchUp = w.catchUps.hold
	}
	engineCfg.MessageMarked = w.messageMarked
	engineCfg.PublishRoleHolders = w.enqueueRoleHolders
	// The engine stamps its deadlines on the daemon's one clock, which the machines and this
	// runtime's passes read too.
	engineCfg.Clock = clock
	engineCfg.ExperimentSource = source
	// The status repair asks these locks whether a sign_off or a close_root is under way on an
	// issue, which the API's routes and the outbox's status rows share (issueLocks).
	w.issueLocks = &issuelock.Locks{}
	engineCfg.IssueLocks = w.issueLocks
	var handlers []intake.Handler
	w.engine, w.admission, handlers = composeWorkflow(w.records, cfg, engineCfg, w.workflowCore, clock, log)
	// The tick's slots reading counts a holder `stopped` for a claim nothing will wake, judged as
	// `legion state` judges it (workflow.Stranded), and a released claim is judged by the wakes
	// of its released pod, which only the store of this daemon holds (strandedReleaseWakes).
	releaseToken, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	w.admission.UseReleasedWakes(func(ctx context.Context, tx pgx.Tx, claims []supervise.Claim) ([]workflow.ReleasedWake, error) {
		return strandedReleaseWakes(ctx, st, tx, releaseToken, claims, clock().UTC())
	})
	// Every admission pass that judges the block reports the next linger deadline it reads, and
	// the daemon's one timer for it runs a pass then (wakeAtLingerDeadlines, which run starts). A
	// pass reports only with the state events on, which the boot turns on after this.
	w.lingerWake = newLingerWake()
	w.admission.UseLingerWake(w.lingerWake.arm)
	// Every fact that owes an admission pass, every catch-up release and every committed pass tell
	// the daemon's one timer for the owed pass, which applies it once the rest after the last pass
	// has passed (wakeForOwedPasses, which run starts). It is registered before any fact applies,
	// so it hears the boot's own passes.
	w.owedPasses = newOwedPassTimer()
	w.admission.UseOwedPassTimer(w.owedPasses)
	w.useRankWake()
	// The chain and why its order is load-bearing are admit.Handlers'. Neither decider could write
	// the mirror row itself: the engine returns early on an event whose sequence or status it has
	// already seen (Engine.dispatchIssue), which is exactly the blocked-by-only edit the mirror
	// exists for, and admission runs second in any case.
	w.handlers, w.reviewAppLogin = handlers, reviewAppLogin
	w.gatedSteps = cfg.Gates.Steps()
	// The boot records itself, with the reset after an earlier release's boot and the run's boot
	// event, before its first write of a record and before any fact (recordBoot). A step after it
	// that fails stamps the row it recorded, as the runtime's stop does on a failure after
	// openWorkflow returns (stampRecordedBoot).
	if err := w.recordBoot(ctx, st, run, api.SettingsOf(cfg)); err != nil {
		return nil, err
	}
	defer func() {
		if opened == nil {
			w.stampRecordedBoot()
		}
	}()
	// The boot writes through the bare records, so it asks for no follow of a record it fills:
	// backfillRepositories says why.
	left, err := backfillRepositories(ctx, repositoryBackfill{
		pool: w.pool, records: w.records, client: w.dispatch, project: cfg.Project, stateDir: cfg.StateDir,
		acts: w.acts, named: w.defaultBranches, renames: cfg.RepositoryRenames, reads: w.reads(), log: log,
	})
	if err != nil {
		return nil, err
	}
	w.backfillPending.Store(left)
	if err := w.queueGatedStepsPublish(ctx); err != nil {
		return nil, err
	}
	if err := w.queueRecordedGatesPublish(ctx); err != nil {
		return nil, err
	}
	if err := w.queueRoleHoldersPublish(ctx); err != nil {
		return nil, err
	}
	if cfg.DispatchTokenBroker {
		w.putProjectController, w.controllerP0 = client.PutProjectController, cfg.ControllerP0
		st.PublishProjectController(projectID, w.enqueueProjectController)
		if err := st.AdvanceControllerPublication(ctx, projectID); err != nil {
			return nil, fmt.Errorf("queue the controller publication at boot: %w", err)
		}
	}
	return w, nil
}

// errTotalsBound is the cause that ends a fact's reads of its agents' totals at streamDrainBound
// (readTotals).
var errTotalsBound = errors.New("the read of an agent's calls ran out its bound")

// phaseRole answers supervise's Deps.PhaseRole from the issue record: the worker of key's first
// step that takes work (record.Issue.FirstOpenStep, which reads the running steps with the issue),
// which the pod start gate puts first among the starts no request
// raised — deaths, a roles container's restart, a pod an update round replaced.
// An issue in a phase the architect works (admitted, accepting)
// has no phase worker, so the order falls back to claim.Roles there, and so does an issue the
// daemon does not record, which has no phase: the answer is "" for both, as it is for an issue no
// step of which takes work. The gate orders one role first, so of several running steps the first
// in task id order is its.
func (w *workflowRuntime) phaseRole(ctx context.Context, key string) (claim.Role, error) {
	issue, err := w.recordedIssue(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read %s for the role of its phase: %w", key, err)
	}
	if issue == nil {
		return "", nil
	}
	if open, ok := issue.FirstOpenStep(); ok {
		return open.Role, nil
	}
	return "", nil
}

// waitsOnChildren answers supervise's Deps.WaitsOnChildren from the issue record: c's issue waits
// on its open children (record.Issue.WaitsOnChildren) and c works none of its running steps that
// take work (record.Issue.TakesWork, workflow.WorksItsRolesStep): a held step, the wait's own
// among them, keeps no worker at work. An issue the daemon does not record waits on nothing.
func (w *workflowRuntime) waitsOnChildren(ctx context.Context, c supervise.Claim) (bool, error) {
	waits := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil || !issue.WaitsOnChildren() {
			return err
		}
		steps := slices.DeleteFunc(slices.Clone(issue.Running), func(step record.RunningStep) bool { return !issue.TakesWork(step) })
		if len(steps) == 0 {
			waits = true
			return nil
		}
		runs, err := w.records.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		waits = !slices.ContainsFunc(steps, func(step record.RunningStep) bool {
			return workflow.WorksItsRolesStep(c, *issue, step, runs)
		})
		return nil
	}); err != nil {
		return false, fmt.Errorf("read %s for its wait on its open children: %w", c.Issue, err)
	}
	return waits, nil
}

// reconcile takes Dispatch's bounded boot read to admission. Only admission acts on a snapshot:
// a move a human made while the daemon was down carries its own event, which the durable stream
// consumer still holds and delivers with the actor that made it, so nothing here re-derives one.
// The listing is read first, then the notification stream's own current position (target), then
// the Dispatch consumer's own. Reading target before the listing could leave a message published
// between them in the listing but uncounted by target. Reading the consumer's position last
// catches it up as far as this call can before deciding what a record behind target must still
// wait for.
//
// The listing reads every status, not only the workflow's own (todo through retro): Dispatch
// already returns its complete project list in one call (HTTPClient.ListIssues filters it
// client-side, at no extra request cost), and a key currently out of that window — moved to
// backlog, or never past triage — while the daemon was down still needs to be held exactly like
// one still in it, so a replayed event that predates the move it fell out on cannot be admitted
// before the move's own event ever arrives.
func (w *workflowRuntime) reconcile(ctx context.Context) error {
	// The listing is read after the consumers were opened, so it holds every move a Dispatch
	// consumer created past a gap at their open may have missed: the read of every issue that gap
	// owes the issue reconcile (wakeIssueRelist) is this one.
	w.relistCovered()
	issues, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		return fmt.Errorf("list Dispatch issues for admission: %w", err)
	}
	// A summary that names no sequence says nothing of how far its log ran, so its issue is read.
	w.listedSeqs = make(map[string]int64, len(issues))
	for _, summary := range issues {
		if summary.LastSeq > 0 {
			w.listedSeqs[summary.Key] = summary.LastSeq
		}
	}
	refused, leftOut, err := w.reconcileListing(ctx, issues, nil, true, nil)
	if err != nil {
		return err
	}
	// The issues the listing left out on a read of the write of their listed status that failed on
	// Dispatch's side are read again once the boot is over (retryListedWritesOnce).
	w.oweListedWrites(leftOut)
	// The boot's listing is read before the catch-up, the API and the consumers apply any fact, so
	// no applied fact should be newer than it and it should refuse no summary (reconcileListing).
	// A summary it did refuse leaves its issue unrecorded until that issue's next event or the next
	// boot, so each one is said at Info, naming the issue.
	if len(refused) != 0 {
		w.log.Info("workflow: the boot's listing was older than an issue fact the daemon had applied for these issues, so it recorded nothing of them; each waits for its next event or the next boot",
			"issues", refused)
	}
	return nil
}

// reconcileListing applies issues, a Dispatch listing of the project, as reconcile says: the
// boot's whole listing (keep nil, boot set, which also holds the roots the boot's catch-up reads
// out of admission's decision and refills the project's rows of the copy of Dispatch's issues
// where its mark asks for it), or a recovery's (recoverRepositories) or a pass's of the retry after
// the boot (retryListedWritesOnce), scoped to the summaries keep keeps, judged against every
// record, while every summary of the listing is still the walk each chain is read up. Once it
// commits it answers the keys admission found older than an issue fact of theirs the daemon
// applied and so recorded nothing from (admit's Reconcile), for a recovery to keep in the scope of
// its next pass. The boot's listing finds none: it is read after every fact the daemon applied
// before it starts, and before the consumers apply any. It answers too each recorded issue it left
// out of admission on a read of the write of its listed status that failed on Dispatch's side
// (listedWriteLeftOut), with what the retry after the boot owes it, for the boot's reconcile and
// the retry to owe it (oweListedWrites); a recovery's listing takes no recorded issue, so it
// leaves none out. watch, where one is given, is filled in the listing's own transaction
// (listingWatch): the issue reconcile's (reconcileIssues), which counts a repair only where that
// transaction changed the record.
func (w *workflowRuntime) reconcileListing(ctx context.Context, issues []dispatch.IssueSummary, keep func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool, boot bool, watch *listingWatch) ([]string, map[string]listedWriteOwed, error) {
	// The transaction performs no I/O: what admission reads of a listed issue's repository, the
	// Dispatch chain above a todo issue's parent, and who set the label of a labelled triage root
	// the workflow does not record, are read now, up one walk over the whole listing
	// (listingAncestry); each listed issue's fact carries that chain, or that setter, to admission.
	// The records are what say which arm a summary takes, and what keep judges a summary against,
	// so they are read with that walk once for the whole listing, before any summary is judged.
	//
	// A listed issue's status write a caller asked for whose event the listing would pass over is
	// applied first, as its event, from Dispatch's event log (catchUpListedOwnWrites): the listing
	// names no actor, so in that event's place it would make the request a person's. The records
	// are read after it, so they hold what it applied. An issue whose log that read cannot decode,
	// whose log page the Dispatch client cannot read, or whose read Dispatch answers with a 5xx is
	// left out of admission's decision with an ERROR line naming it, and the listing goes on; a write
	// the catch-up leaves pending (a RetryLater) is logged at Info and left out the same way, and
	// every other failure of the catch-up fails the listing.
	held, err := w.catchUpListedOwnWrites(ctx, issues)
	if err != nil {
		return nil, nil, err
	}
	var records map[string]*record.Issue
	var walk ancestry
	if keep != nil || len(issues) > 0 {
		if records, walk, err = w.listingAncestry(ctx, issues); err != nil {
			return nil, nil, err
		}
	}
	// Every kept summary is in scope, an issue left out of admission's decision below too: scope
	// feeds the copy of Dispatch's issues, the claims the boot releases, and the boot refill's check
	// of which keys the listing holds.
	scope := make([]dispatch.IssueSummary, 0, len(issues))
	for _, summary := range issues {
		if keep == nil || keep(records, summary) {
			scope = append(scope, summary)
		}
	}
	decides, err := w.personsMoveDecide(ctx, records, scope)
	if err != nil {
		return nil, nil, err
	}
	listed := make([]intake.DispatchIssue, 0, len(scope))
	// leftOut is each recorded issue this listing leaves out of admission on a failed read of the
	// write of its listed status (listedWriteLeftOut), with what the retry after the boot owes it
	// once the listing commits.
	leftOut := map[string]listedWriteOwed{}
	reconcile := watch != nil
	for _, summary := range scope {
		fact := intake.ListedIssue(summary)
		// The links of the row the issue reconcile read for this key ride on the fact, where the
		// read is the summary itself: admission takes them where it applies the summary, at once
		// or at the release of a held one, as a Dispatch event of the issue takes its links past
		// its sequence fence (admit's applySummary, workflow.Engine.TakeRead). A listing the boot
		// or a recovery reads carries none.
		if watch != nil {
			if read, ok := watch.reads[summary.Key]; ok && read.Seq == fact.Seq {
				fact.Links, fact.LinksKnown = read.Links, read.LinksKnown
			}
		}
		labelledTriageRoot := fact.LabelledTriageRoot()
		switch {
		// Every recorded issue of the listing is prepared, whatever its status, and so is every
		// todo: admission's reconcile has the engine follow Dispatch's resolution for each issue it
		// holds a record of (admit's applySummary, workflow.Engine.ApplyRepositoryChange), and a
		// correction writes only what a preparation read of GitHub for it. The boot's listing
		// reads GitHub for no repository, so its preparation of a recorded issue Dispatch moved
		// asks for the follow after the boot instead (prepareRecorded), which reads it; a
		// recovery's listing takes no recorded issue, and the retry after the boot
		// (retryListedWritesOnce) takes only the recorded issues a listing left out, whose preparation
		// reads GitHub as an event's does. An unrecorded todo is what admission records, from the
		// repository this reads for it. Only a todo that queues under its parent takes an ancestry
		// (intake.DispatchIssue.QueuesUnderParent), so an issue of any other status gains none: it
		// gains the repository read alone.
		case records[summary.Key] != nil || fact.Status == "todo":
			prepared, err := w.prepareListed(ctx, records, walk, fact, boot)
			if err != nil {
				return nil, nil, fmt.Errorf("prepare the repository of %s for admission: %w", summary.Key, err)
			}
			// What the preparation read: the chain it walked, and what GitHub answered for the
			// repository the issue resolves to, which this listing's own apply acts on: its
			// refusal and the refusal's kind (intake.DispatchIssue.RepositoryRefusal,
			// RepositoryRefusalKind), which refuses an unrecorded issue and leaves a recorded
			// one's change onto that repository waiting on its record, and, for a recorded issue
			// moved onto one, the read its correction writes (intake.DispatchIssue.RepositoryRead).
			// The boot's own listing reads GitHub for no repository, so a recorded issue's fact
			// carries no read there and its change applies nothing until the follow after it. A
			// recorded issue's fact carries the repository its record held at the preparation
			// too (intake.DispatchIssue.PreparedAgainst), which its correction is applied against.
			fact.Ancestry, fact.RepositoryRead = prepared.Ancestry, prepared.RepositoryRead
			fact.RepositoryRefusal, fact.RepositoryRefusalKind = prepared.RepositoryRefusal, prepared.RepositoryRefusalKind
			fact.PreparedAgainst = prepared.PreparedAgainst
			// The listing carries no write id and no author, so a recorded issue's fact takes them
			// from the status change it shows, where listedWrite reads one. A person's proven move
			// carries that change's sequence (intake.DispatchIssue.StatusMoveSeq), so it bypasses the
			// edit test when it returns to the last observed Dispatch status only while the record
			// has not applied that change when the fact applies (workflow's statusMoved). It names
			// that person too (intake.DispatchIssue.PersonActor), as the change's own event would, so
			// a request it makes keeps who asked, and a done or a backlog it shows is that person's.
			// A session's change other than the daemon's own names that session
			// (intake.DispatchIssue.ActorSession), by the rule the decoder names an event's session by,
			// so the engine sets its lifecycle status back as it sets back that change's own event
			// (workflow's sessionStatusWrite), rather than taking it as a person's move.
			// A read that failed on Dispatch's side leaves the issue out of admission's decision,
			// its record and identity as they stand, and owes it to the caller that reads it again,
			// the retry after the boot or the issue reconcile; every other failed read fails the
			// listing (listedWriteLeftOut says which is which).
			if recorded := records[summary.Key]; recorded != nil {
				change, err := w.listedWrite(ctx, *recorded, fact, decides[summary.Key])
				if w.listedWriteLeftOut(summary.Key, err, reconcile, reconcile && !issueStale(*recorded, summary)) {
					leftOut[summary.Key] = listedWriteOwed{seq: summary.LastSeq, inWorkflow: record.InWorkflow(*recorded)}
					continue
				}
				if err != nil {
					return nil, nil, fmt.Errorf("prepare the write of the status the listing shows of %s for admission: %w", summary.Key, err)
				}
				if change != nil {
					fact.DaemonActor = change.DaemonActor
					if change.Actor.Person() {
						fact.StatusMoveSeq, fact.PersonActor = change.Seq, change.Person()
					}
					if change.Actor.Kind == "session" && !change.DaemonActor {
						fact.ActorSession = change.Actor.ID
					}
					if change.WriteID != "" {
						fact.WriteID, fact.WriteSeq = change.WriteID, change.Seq
					}
				}
			}
		case labelledTriageRoot:
			// A labelled triage root the workflow records nothing of, which the arm above takes
			// every recorded one out of. The listing carries no actor, so the setter is read from
			// the log as an event's is; a recorded root a person moved back to triage is never
			// queued again, so its log is not read. A log the daemon cannot read leaves the issue
			// out of admission's decision, so one such issue does not stop the listing: no record,
			// no queue, no handover. That is a log the daemon read and cannot decode, or a page of
			// the log the Dispatch client cannot read (an event whose seq does not decode, or a seq
			// that does not ascend), each a *dispatch.EventLogError. The log is read from sequence
			// 0, and Dispatch never rewrites a log, so every boot, and every pass of a repository
			// recovery whose scope holds the root, leaves the same root out with a line naming the
			// same event until a person moves it out of triage or takes the label off. Every other
			// failed read fails the listing, every refusal of the read included: the boot waits out
			// Dispatch out of reach (dispatch.Unreachable) and reads again, it stops on every other
			// failure and names it (readinessAttempt), and a recovery tries again. The events route
			// answers 200 for a key no issue holds, and it makes its refusals for every request
			// alike (the credential answers, 400 INVALID_QUERY, the no-route 404), so those say
			// nothing about one issue, and to leave the issue out would pass over every labelled
			// triage root in silence. A 5xx can be about one issue: an ask event in its log whose
			// stored payload Dispatch cannot read answers 500 for that log alone, and the boot
			// waits on it until a person moves the issue out of triage or takes the label off,
			// after which the next attempt reads no log for it. An event that still shows the issue
			// an unrecorded labelled triage root reads the log again, and its preparation fails the
			// same way. A move to todo reads no log, and admission takes the root.
			fact.LabelSetter, err = w.labelSetter(ctx, summary.Key)
			if w.leftOutOfListing(summary.Key, err) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("prepare who set the label of %s for admission: %w", summary.Key, err)
			}
		}
		listed = append(listed, fact)
	}
	target, err := w.consumers.DispatchTarget(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read notification stream target: %w", err)
	}
	position, err := w.consumers.ReconcilePosition(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read Dispatch consumer position: %w", err)
	}
	// The reconcile is its own transaction, so it owns the commit hooks its admission and workflow
	// changes register (pg.OnCommit), as ApplyFact does for a fact, and it records issues, so it
	// runs under the project barrier held exclusive, as every fact does: a read of the live records
	// for the repository caches (refreshLive) never publishes over an issue it is recording. It
	// settles the runs its writes end as a fact does (intake.OpenSettlers), before it commits. The
	// listing's pass report reaches the owed-pass timer before the runner releases the pool's fact
	// gate (intake.OnCommitBeforeNextFact), before another fact takes the gate.
	var refused []string
	if err := store.TransactScoped(ctx, w.pool, "reconcile admission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		refused = nil
		ctx, settle := intake.OpenSettlers(ctx, w.handlers...)
		// The boot's whole listing refills the project's rows of the copy of Dispatch's issues
		// where the project's mark asks for it (record.Store.TakeDispatchRefill): the first boot
		// of a project on the release of 20261120055717_dispatch_issue_value_sequences empties
		// the project's rows here, and the mirror below fills them from this listing, so the
		// empty, the fill and the mark's stamp commit together, under the barrier and before
		// admission's pass, the boot's first decision. A transaction that fails leaves the mark,
		// and the next attempt refills. A recovery's listing is a part of the project, and it
		// never refills. Dispatch deletes no issue and moves none to another project, and the
		// listing is unpaged, so a key the refill removes that the listing does not hold is an
		// anomaly the line below names.
		if boot {
			removed, refilled, err := w.records.TakeDispatchRefill(ctx, tx, w.dispatchProject)
			if err != nil {
				return err
			}
			if refilled {
				inListing := make(map[string]bool, len(scope))
				for _, summary := range scope {
					inListing[summary.Key] = true
				}
				unlisted := make([]string, 0, len(removed))
				for _, key := range removed {
					if !inListing[key] {
						unlisted = append(unlisted, key)
					}
				}
				pg.OnCommit(ctx, func() {
					w.log.Info("workflow: the first boot on this release refilled the copy of Dispatch's issues from the listing",
						"project", w.dispatchProject, "removed", len(removed), "written", len(scope), "removedUnlisted", unlisted)
				})
			}
		}
		// The mirror takes every summary, before admission decides anything from it — including a
		// summary admission defers to the Dispatch consumer: a deferred key's listed status is
		// still the freshest thing the daemon holds about it. Each value a summary carries
		// replaces the copy's only where an older reading wrote it or none did
		// (record.Store.PutDispatchIssue), so a listing no newer than an event already applied
		// changes nothing that event wrote. At the boot that refills, no reading of this boot has
		// reached the copy before this listing: the durable consumers start only in serve, after
		// the catch-up that follows this listing, and the API serves only from serve too (run), so
		// the rows the refill emptied are filled from this listing alone.
		if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, scope); err != nil {
			return err
		}
		// Every root the boot's catch-up will read is held out of the decision whether it waits on
		// a person before admission's pass here, until its catch-up has applied what Dispatch
		// recorded while the daemon was down (catchUpAwaiting).
		if boot {
			if err := w.holdForCatchUp(ctx, tx); err != nil {
				return err
			}
			if err := w.releaseParkedClaims(ctx, tx, scope); err != nil {
				return err
			}
		}
		reconcile := w.admission.Reconcile
		if !boot {
			reconcile = w.admission.Recover
		}
		// A write the catch-up still left pending, one whose writer has not had Dispatch's answer
		// yet or whose issue's event log the catch-up could not read, keeps its issue out of
		// admission's decision: the listing's actorless view must not stand in for the event that
		// says who asked, which applies when it arrives.
		decided, err := w.outsidePendingOwnWrites(ctx, tx, listed, held)
		if err != nil {
			return err
		}
		if watch != nil {
			if watch.before, err = w.recordsOfFacts(ctx, tx, decided); err != nil {
				return err
			}
		}
		if refused, err = reconcile(ctx, tx, decided, target, position); err != nil {
			return err
		}
		if err := settle(ctx, tx); err != nil {
			return err
		}
		if watch != nil {
			if watch.after, err = w.recordsOfFacts(ctx, tx, decided); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("reconcile admission: %w", err)
	}
	return refused, leftOut, nil
}

// listingWatch is what a caller of reconcileListing reads, in the listing's own transaction, of each
// issue admission decides from the listing: its record before admission's reconcile and after the
// transaction's settle, by key, nil for an issue the workflow does not record. The two differ only
// by what that transaction changed, never by a fact applied before or after it, since every fact
// takes the lock the transaction holds. Both stand only once reconcileListing returns no error.
//
// reads is the caller's own input, not a reading: the row of Dispatch each key's read showed the
// caller (the issue reconcile's reads, reconcileIssues). A summary that is that row carries the
// row's links on its fact, which admission takes where it applies the summary (admit's
// applySummary, workflow.Engine.TakeRead). A caller that reads no rows gives none, and its facts
// carry no links: the boot's own listing and a recovery's take their links elsewhere.
type listingWatch struct {
	before, after map[string]*record.Issue
	reads         map[string]intake.DispatchIssue
}

// leftOutOfListing says whether err, the failure of a listed issue's preparation, is an event log
// of the issue the daemon cannot read (*dispatch.EventLogError), which leaves the issue out of
// admission's decision, and logs the line that names the issue, the event and its sequence.
func (w *workflowRuntime) leftOutOfListing(key string, err error) bool {
	var unreadable *dispatch.EventLogError
	if !errors.As(err, &unreadable) {
		return false
	}
	w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log cannot be read",
		"issue", key, "event", unreadable.Event, "seq", unreadable.Seq, "error", err)
	return true
}
