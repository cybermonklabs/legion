package daemon

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/agenthistory"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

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
	// planRole is the reader of a role an issue's plan defines that run builds (planRoleOf), which
	// the stall backstop reads for a role the deployment gives a bound of its own (stallBackstopOf)
	// and the pod-update walk for a start that waits in a slot of another name (readPodPlanRoles);
	// nil in a supervision a test builds by hand reads no plan.
	planRole planRoleReader
	// recorder records the daemon's agents' conversations and writes them to the Envoy listener's
	// Legion agent registry for supervision's life (registryRecorder): every claim's registration
	// (supervise.Deps.Registered) and the operator's controller's (api.Options.ControllerRegistered).
	// Its Mirror is started with the machines, and is nil with no envoy_url.
	recorder agenthistory.Recorder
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
	// afterMachinesRead is a test's seam right after a read of the project pause's holds has read
	// the claims' machines (podPauseHolds, claimStopViews) and before it counts and logs the stops
	// they owe (owedStopHolds), run on the reader's goroutine; nil runs nothing. A test sets it on
	// the supervision its rig builds to run another read of the holds between the two, as the
	// sweep, the controller's request and the launches' hook can on goroutines of their own. No
	// production path sets it.
	afterMachinesRead func()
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
	// owedStopsLoggedMu guards owedStopsLogged: by claim, the project pauses whose stop of that
	// claim the claim's machine owes the store (supervise.Machine.OwedPauseStops) and which a read of
	// the pause's holds has counted as a hold of the issue's pod and logged why its round waits
	// (owedStopHolds), so each such stop is logged once, at the first read that counts it. A pause
	// goes from it at the first read of the holds that finds the claim's machine, as it publishes
	// then, no longer owing the stop, and a claim with none goes. Nothing of it is in the store: a
	// restart forgets it with the machines' owed writes. A mutex of its own, because the reads come
	// from the sweep, the controller's request and the launches' hook, each on a goroutine of its
	// own.
	owedStopsLoggedMu sync.Mutex
	owedStopsLogged   map[claim.Token][]int64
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
	sup := newSupervisor(supervising, st, p.project, cfg.Project, cfg.StateDir, log)
	sup.beforeDecision = p.beforeDecision
	sup.claimCall = p.claimCall
	sup.worksCurrentRun = p.worksCurrentRun
	listener, err := stream.Listen(draining, p.stream,
		sup.helloResolver(tokens, cfg.WorkerRPCTimeout), stream.Options{
			RPCTimeout: cfg.WorkerRPCTimeout, Log: log, Listen: p.streamListen, Alerts: alerts, Modes: p.paneModes,
		})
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
		IssueInTurn:               sup.claimInTurn,
		RoleCommits:               roleCommits(cfg.Deployment(), planRole),
		ReviewHead:                p.reviewHead,
		FirstMessageKeepEnds:      p.firstMessageKeepEnds,
		IssueBackgroundWork:       sup.claimBackgroundWork,
		AdoptionBackgroundLimit:   cfg.WorkerBackground,
		AdoptionBackgroundStalled: p.adoptionBackgroundStalled,
		Secrets:                   p.secretsEnroller,
		Registrar:                 p.secretsRegistrar,
		StepStands:                p.stepStands,
		RecordStartFailure:        p.recordStartFailure,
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
		LockedOut: func(token claim.Token, generation uint64) (bool, time.Duration, bool) {
			out, locked := listener.LockedOut(token)
			// The listener runs on the wall clock, so the end's age is read on it too.
			return lockOutHold(out, locked, generation, time.Now())
		},
		// A timer that fires and a prompt's send each apply their decision on a goroutine of
		// their own, beside the machine's feeding goroutine, so each takes a hold mark of its own,
		// and every claim write of a decision counts in the supervise class.
		Worker: func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		// A claim write's bound counts from its connection: a boot relaunches every unfinished
		// claim at once through the one pool, and a bound that counted the queue for it cut the
		// last writes for the writes ahead of them (supervise.Deps.BoundWrite).
		BoundWrite: pg.BoundAfterAcquire,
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
		PodStarts:          podStarts(cfg, p.clock, p.podLoadSettle),
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: p.pluginRelaunchable,
		NoPluginInstall: func(ctx context.Context, c supervise.Claim) (bool, error) {
			return noPluginInstall(ctx, cfg, backends, c)
		},
		PaneDataDirs: paneDataDirs(rt, cfg),
	}
	// Every registration a claim persists is recorded, and written to the listener's Legion agent
	// registry (registryRecorder). The claims loaded above, every claim of the project in any state,
	// are the agents the daemon ran before it recorded registrations: each session they record now,
	// the one each last abandoned, and each other session claim_sessions holds for one of them are
	// restored into the record before the mirror's first batch reads it, so the registry names each
	// of those sessions too (agenthistory.Recorder.Restore). So is the session the project's
	// controllers row records, the operator's controller's, which holds no claim (controllerOfRecord).
	recorder := registryRecorder(cfg, p, st, backends, log)
	recorder.Restore(boot, p.project, append(slices.Clip(claims), controllerOfRecord(boot, st, p.project, log)...))
	sup.deps.Registered = recorder.Registered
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
	supervisionOf.backends, supervisionOf.planRole, supervisionOf.recorder = backends, planRole, recorder
	// The machines' report of a stalled turn they ended goes to supervision, which is built
	// after their deps: the one callback whose receiver is supervision itself, set here before
	// any machine exists, as every answer the workflow lends supervision is on the plan built
	// before it.
	sup.deps.StallBackstopped = supervisionOf.stallBackstopped
	supervisionOf.holdReviewDeliveries(sup)
	return supervisionOf, nil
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

// claimCallBound is the bound of each dependency call of the boot's claim steps: the one a test
// set (overrides.bootCall), else bootCallBound.
func (p plan) claimCallBound() time.Duration {
	return cmp.Or(p.bootCall, bootCallBound())
}

// The names bootCallBegan is told the boot's bounded calls by (tellBootCall), one for each
// bounded call of the boot; restoreWriteCall, stopControllerCall and suspendCall name a call by the
// claim it is made for.
const (
	heldCatchUpsRestoreCall      = "restore held catch-ups"
	pauseReadCall                = "pause read"
	startStoppedResumeClocksCall = "start stopped resume clocks"
	holdRecordedSessionsCall     = "hold recorded sessions"
	askLivePauseStopsCall        = "ask live pause stops"
	expeditePauseStopsCall       = "expedite pause stops"
	readControllerRecordCall     = "read controller record"
	mintControllerCall           = "mint controller"
	readSessionConflictsCall     = "read session conflicts"
)

// restoreWriteCall is the name of the restore's write of the claim token (supervisor.restore).
func restoreWriteCall(token claim.Token) string { return "restore write " + string(token) }

// stopControllerCall is the name of the boot's stop of the controller's claim token, the
// Handle(RequestStop) of stopLaunchedController.
func stopControllerCall(token claim.Token) string { return "stop controller " + string(token) }

// suspendCall is the name of the boot's suspension of the claim token (suspendSessionConflicts).
func suspendCall(token claim.Token) string { return "suspend " + string(token) }

// claimCall is the context of one dependency call of the boot's claim steps, named call, and its
// cancel: parent bounded by claimCallBound, made just before the call and cancelled as soon as it
// returns, so the bound is that call's alone and never a budget over the calls after it. A test's
// bootCallBegan is told of it before this returns (tellBootCall).
func (p plan) claimCall(parent context.Context, call string) (context.Context, context.CancelFunc) {
	began := p.bootCallMade()
	ctx, cancel := context.WithTimeout(parent, p.claimCallBound())
	p.tellBootCall(ctx, call, began)
	return ctx, cancel
}

// heldCatchUpsRestore is the context of settle's restore of the held catch-ups, and its cancel:
// parent under pg.BoundAfterAcquire, so the restore's transaction waits at most replayAcquire for
// a connection and runs at most bootTimeout from the moment it holds one, or the bound a test set
// (overrides.bootCall). A test's bootCallBegan is told of it with that context's own deadline:
// replayAcquire, the restore's bound and pg.CommitSettleBound after it was made (tellBootCall).
func (p plan) heldCatchUpsRestore(parent context.Context) (context.Context, context.CancelFunc) {
	began := p.bootCallMade()
	ctx, cancel := pg.BoundAfterAcquire(parent, replayAcquire, cmp.Or(p.bootCall, programbound.Of(&bootTimeout)))
	p.tellBootCall(ctx, heldCatchUpsRestoreCall, began)
	return ctx, cancel
}

// bootCallMade is the moment the context of a bounded call of the boot is made, read only for a
// test's bootCallBegan; the zero time, with no clock read, where none is set.
func (p plan) bootCallMade() time.Time {
	if p.bootCallBegan == nil {
		return time.Time{}
	}
	return time.Now()
}

// tellBootCall tells a test's bootCallBegan, where one is set, of the bounded call named call whose
// context, ctx, was made at began: the call's name, began and ctx's deadline, before the call runs.
func (p plan) tellBootCall(ctx context.Context, call string, began time.Time) {
	if p.bootCallBegan == nil {
		return
	}
	deadline, _ := ctx.Deadline()
	p.bootCallBegan(call, began, deadline)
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
// and charges one launch failure. The steps before the relaunches run on starting, which carries
// no deadline: each dependency call of the claim steps runs on a bound of its own (plan.claimCall)
// and the orphan reconciliation on a bound of its own (bootOrphanReconcileBound), so no budget
// covers two of the steps or a loop over the claims. Settle and the stale-plugin pass run on
// bounds of their own, and the relaunches on the machines' context. The daemon's stop ends every
// one of them (run).
//
// The project's pause is read before any claim is restored: the flag holds the open pause
// before any machine exists, so every launch
// this boot makes meets the gate. While the project is paused, the boot then asks the stop of each
// live claim but the controller's that the pause has not stopped (projectPause.askBootStops), and
// the relaunches and the stale-plugin pass below meet the gate, so the boot launches nothing but
// the controller (R5). A boot that cannot read the pause, or cannot ask those stops, does not
// start: it would launch roles a pause holds.
func (s *supervision) start(starting context.Context, settle func() error) error {
	var open store.Pause
	paused := false
	if s.pauses != nil {
		var err error
		reading, endReading := s.plan.claimCall(starting, pauseReadCall)
		open, paused, err = s.pauses.service.Load(reading)
		endReading()
		if err != nil {
			return fmt.Errorf("read whether the project is paused: %w", err)
		}
		// Before any claim is restored, so the machines that park a launch again stop its
		// resume's clock after this has started it (projectPause.startStoppedResumeClocks).
		clocks, endClocks := s.plan.claimCall(starting, startStoppedResumeClocksCall)
		err = s.pauses.startStoppedResumeClocks(clocks)
		endClocks()
		if err != nil {
			return err
		}
	}
	if err := s.holdRecordedSessions(starting); err != nil {
		return err
	}
	unfinished, err := s.supervisor.restore(starting, s.claims)
	if err != nil {
		return err
	}
	if paused {
		if err := s.pauses.askBootStops(starting, open, s.plan.claimCall); err != nil {
			return fmt.Errorf("ask the stops of pause %d: %w", open.ID, err)
		}
	}
	if s.cfg.ControllerLaunch != config.ControllerLaunchDaemon {
		if err := s.stopLaunchedController(starting); err != nil {
			return err
		}
		controller := claim.ControllerToken(s.plan.project)
		unfinished = slices.DeleteFunc(unfinished, func(token claim.Token) bool { return token == controller })
	}
	if err := s.suspendSessionConflicts(starting); err != nil {
		return err
	}
	pruneAllBut(runtime.SecretsDir(s.cfg.StateDir), s.claims, s.log)
	// The reconciliation ends without failing the boot when its time runs out, so it runs on a
	// bound of its own (bootOrphanReconcileBound), on starting, which a stop of the daemon ends.
	reconciling, endReconciling := context.WithTimeout(starting, bootOrphanReconcileBound())
	reconciled := s.reconcileBootOrphans(reconciling)
	endReconciling()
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
	// The registry mirror writes for supervision's life, beside the machines (registryRecorder).
	if mirror := s.recorder.Mirror; mirror != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			mirror.Run(s.supervisor.ctx)
		}()
	}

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
		s.reconcileOrphans(pg.Worker(s.supervisor.ctx, pg.ClassSupervise))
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
// for a recorded death (recordedDeaths). It reads the plan of a claim's issue on the machines'
// context, which the daemon's stop ends as it ends the boot, with a hold mark of its own, since
// starting carries the boot's own steps' hold mark and no bound (run). The API starts only once
// it returns, so it is bounded as a whole by bound (stalePluginBootBound at the boot), whatever
// the fleet's size. A daemon that cannot relaunch onto a plugin writes its boot line for each
// stale claim the pass read within that bound; one line names how many it did not read, and the
// next sweep reads them.
func (s *supervision) bootStalePlugins(claims []supervise.Claim, bound time.Duration) {
	pass, end := context.WithTimeout(pg.Worker(s.supervisor.ctx, pg.ClassSupervise), bound)
	defer end()
	s.refreshStalePlugins(pass, claims, "boot")
}
