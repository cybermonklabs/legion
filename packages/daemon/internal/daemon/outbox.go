package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	// outboxDeliveryPrefix namespaces a delivery id the outbox mints from its row id, so a row's
	// id cannot collide with a minted one. What a delivery is for is its phase, not its id: the
	// id names the task entry and nothing of the step it serves.
	outboxDeliveryPrefix = "outbox:"
	// outboxLease is how long a claim holds a row, and the sweep's default interval
	// (sweepInterval, outbox_lanes.go): a running row renews its lease every third of it, and a
	// sweep at most this far apart finds a lapsed row within one more. A lease lapses on a run that
	// ended without its finish or retry recorded, and it can lapse while the database answers too,
	// on a run whose renewals are held back past it, as in a process the scheduler stalls. Such a
	// run still goes on to its settle. One that ends after the last lease its renewal committed (the
	// claim's own if none did) is logged at Warn (runRow); a lapse that a later renewal heals is not
	// logged, since a renewal matches on the token alone (record.Store.RenewOutboxLease) and moves
	// the lapsed lease ahead again. A drop of the issue's catch-ups keeps a catch-up naming kept
	// decisions while its claim stands (record.Store.DropCatchUps).
	outboxLease = 30 * time.Second
	// outboxSettleTimeout bounds a row's finish or retry once the daemon's stop has cancelled the
	// lane's context: the row's effect ran, and a settle that waits for the stop's context would
	// never be recorded, leaving the row to run again at the next boot as though it had not.
	outboxSettleTimeout = 5 * time.Second
	// releaseHoldSpacing is how long a row the project release holds waits before its lane reads
	// it again (holdForRelease): one fixed spacing rather than the row's backoff, so a row held
	// for the whole release is due at most this long after the releasing process last read it.
	releaseHoldSpacing = 30 * time.Second
	// heldWarnAfter is how long a due lifecycle row waits behind its issue's running lifecycle row
	// before the running row's lease renewal logs it: a start pulling an image holds the stop
	// behind it for a minute without anything being wrong, and longer than this an operator
	// should look at what the running row is doing.
	heldWarnAfter   = 2 * time.Minute
	messageReadSkew = 5 * time.Second
	// waitWarnAttempts is when a waiting row is logged as a warning: past the backoff's climb to
	// its cap, a wait of about two minutes, what it waits on is not ending on its own, and an
	// operator should look. A routine wait (wait.Routine), one nobody has to act on for Legion, is
	// logged at Info at its first attempt, as settle logs the first attempt of every wait, and stays
	// at debug after it, however long it lasts, where the row's error is made of nothing but
	// routine waits (wait.OnlyRoutine): a fault joined to one — a store that did not answer a
	// start's decision beside the release's wait, which supervise's Machine.handle joins — turns
	// into a warning as any other wait does. These waits are routine. A Dispatch claim
	// release waiting on the claim's holder or on a contended answer (claimHeldWait,
	// claimContendedWait), which the hour claimReleaseWait caps rather than an operator. A
	// child's architect's first start waiting for its tree to run again
	// (childArchitectFirstStart), which a person's move of the tree or of the child ends rather
	// than an operator, and then for the branch row a re-admission queued for the child
	// (startRoot), whose own failures that row logs. A delivery row waiting for a launch the wake
	// pacing parked (parkedWait), which that launch's turn ends, or for a release of the claim's
	// pod still standing, or for a start of its role queued to run, a marked merger start among
	// them, which holds the delivery even with an open resume (wakeForDelivery), which ends as that
	// release or start does. An unconditional merger-start row waiting for the marked merger start
	// to finish its launch (waitForMarkedMergerStart), which that launch ends. A controller notice
	// of a project with no controller
	// registered (controllerHolds), which the controller liveness sweep already reports. A role
	// message owed to a role a pause stopped or a wake is bringing back, waiting for its session
	// to hold its topic (roleMessage's wait on notify.ErrNoHolder), which the role's return or an
	// end of its debt ends (heldMessageOwed, wokenMessageOwed). A next change's start waiting for
	// the head its last pull request merged
	// (mergedHeadWait), of which the owning architect is told once and which a merge the record
	// takes or GitHub's answer ends. A notice held for an owning architect that is coming
	// (noticeAnswered, architectComing), which the queued start that brings the architect back
	// ends. And the project release's refusal of a start until the daemon's next boot
	// (errProjectReleased), which the operator who released the project asked for: a row that
	// meets it while it runs, because the release set its mark after the row began, is retried
	// under this rule, and a row the release holds before it runs is put back with no attempt
	// counted and logged at debug after its first line (outbox.holdForRelease).
	waitWarnAttempts = 7
	// branchRowTimeout bounds the GitHub calls of one issue_branch or task_branch row, its
	// token's mint with them: the row runs on its issue's lifecycle lane, one row at a time, so a
	// call GitHub never answers would hold the lane and every later lifecycle row of the issue
	// behind it — the starts that wait for the branch first of all.
	branchRowTimeout = 30 * time.Second
	// firstPublishAcquire and firstPublishWrite bound the write that keeps a row's first publish
	// (firstPublish) as a claim write is bounded (supervise.Deps.BoundWrite: its wait in the pool's
	// queue, then the write): an update ask publishes under its claim's machine lock
	// (supervise.Machine.PublishUpdateAsk), which a database that stopped answering must not hold
	// for the length of the outage, and no other publish waits on it longer either.
	firstPublishAcquire = 30 * time.Second
	firstPublishWrite   = 5 * time.Second
)

// outbox runs each effect that the workflow transaction committed, one lane per issue and kind of
// work (outbox_lanes.go). Claiming and finishing have separate transactions so a slow external
// service never holds an issue transition lock.
type outbox struct {
	// pool is the daemon's guarded pool (store.Pool): each lane opens its transactions on it
	// under a hold mark of the lane's own (runLane), so a row's work that asks for a second
	// connection while its transaction holds one is refused at that call
	// (poolguard.ErrNestedAcquire). A transaction whose body calls a transaction-owning trees method
	// opens on trees.Pool(), so that method joins it even in a rig whose tree store is separate.
	pool             *store.Pool
	records          record.Store
	dispatch         dispatch.Client
	notices          outboxNotices
	queueWorkerEvent workerEventQueue
	// owed holds, by row id, each role notice the listener took whose record on the worker lane
	// did not commit (recordRoleNotice, oweNotice): the row's finish, retry or end records it, and
	// a later run of the row by this outbox records it and sends nothing (sentBefore). It lives in
	// the process: after a restart the row's next run sends its first publish again.
	owedMu     sync.Mutex
	owed       map[int64]roleNotice
	catchUps   *catchUpPacing
	supervisor *supervisor
	trees      outboxTrees
	tokens     appauth.Tokens
	handlers   []intake.Handler
	// Only a broker-enabled outbox may claim or send controller publications.
	putProjectController func(context.Context, string, dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error)
	// controllerP0 adds the P0 grant to the controller's separate status authority.
	controllerP0 bool
	project      string
	// dispatchProject is the Dispatch project whose issues' rows this outbox claims: the database
	// is shared, and another project's rows are another daemon's.
	dispatchProject string
	stateDir        string
	// gitOrigin is where the daemon's own clones and fetches reach a repository (config.Config's
	// GitOrigin, which attach sets): the zero origin, GitHub, for a runner a test builds by hand.
	gitOrigin workspace.GitOrigin
	// gatedSteps are the design-gate steps the project gates (gates.design), which a root
	// architect's catch-up this runner delivers states (readNoticeTree, workflow.TreeCatchUp; a
	// child's catch-up states none), whose standing gate a root's facts read
	// (classify.StandingGate), and whose kept approval pair a root architect's start task names. A
	// hand-over writes its catch-up through the engine, with the engine's own steps. A test that
	// builds the runner by hand and leaves it nil holds the list of a deployment that gates no
	// step: the single step spec, which no person approves (record.RequiredSteps).
	gatedSteps []record.DesignStep
	// engine is the workflow engine, which attach sets: a hand-over of what a tree keeps writes its
	// catch-up through it and tells the owner its owed acceptance after it (workflow's
	// Engine.HandOverKept, Engine.CatchUpTheTreesOwed), in the settlement's own transaction. A runner
	// a test builds by hand that reaches a hand-over sets it too; a hand-over with none fails.
	engine *workflow.Engine
	log    *slog.Logger
	// alerts receives every controller notice of an alert kind, including when no topic is set.
	// A missing topic fails delivery instead of sending an alert to the controller.
	alerts *alertline.Route
	// owedDelivered tells the workflow core that the task one of its effects owed reached its claim
	// at at, the moment the outbox saw it delivered on the core's clock (coreTime), which is the
	// event's source time (workflowRuntime.owedTaskDelivered).
	owedDelivered func(ctx context.Context, issue string, id core.EffectID, at time.Time) error
	// corePoint applies the point a core_point row carries in the workflow core's runner, which
	// takes it once its time has come on the runner's clock (workflowRuntime.deliverCorePoint,
	// corerun.Runner.DeliverPoint).
	corePoint func(ctx context.Context, issue string, point record.CorePoint) error
	// coreNow is the workflow core's clock, the daemon's one (workflowRuntime.clockNow), which the
	// engine and the core's runner read too: the core-point lane runs on it, since a point's row is
	// due at the point's runner time (nowFor), and a delivery told to the core is stamped with it
	// (owedDelivered). A test that builds the outbox by hand sets it, as it sets owedDelivered and
	// corePoint.
	coreNow   func() time.Time
	coreClock supervise.Clock
	// backstop is how long after a release its one open phase's worker is woken whatever else
	// happens (config.IdleReleaseConfig.Backstop, `backstop_minutes`); zero where the deployment
	// releases no pod, and then a release arms none.
	backstop time.Duration
	// mergeReads is the pass every merge read of this daemon spends its GET attempts from
	// (mergeRead): eight a pass, across every issue whose read is pending.
	mergeReads mergeReadPassCount
	closeReads closeReadStreaks
	// idleReleases is whether the deployment's idle release runs (attachIdleRelease sets it), so
	// the idle rule for a pod with no live claim ends a start's wait for a pod built before its
	// role. False is off (idle_minutes: 0, or a runtime with no issue pods), and then such a wait
	// where no claim records a pod, a process in it or a launch that waits on it, is told to the
	// controller (podlessWaitNotice).
	idleReleases bool
	// pauseStopViews is the daemon's one reading of the machines of an issue's claims
	// (supervision.issueStopViews): the stops of a project's pauses they owe the store, and the
	// first claim whose machine is in a decision. A release's teardown reads it under the
	// runtime's pod lock, just before the transaction that commits the release, which reads the
	// store's stopped rows itself (releaseIssue), and the release passes read its owed stops before
	// their own transaction (workflowRuntime.owedPauseStops). attachIdleRelease sets it with
	// idleReleases; a runner a test builds by hand leaves it nil, which reads no stop owed and no
	// machine deciding.
	pauseStopViews func(issue string) stopViews
	// readPullRequest reads one pull request from GitHub (one GET /pulls/{number}) and answers the
	// implement App's client of its repository with it. The merge-queue read uses applyMergeability,
	// its head-bound prepare-and-apply callback. The conflict confirm follows an open head with
	// followHead, then readMergeabilityAnswer can replace the REST answer with a whole GraphQL
	// answer. A merged answer is recorded by the row and ends it; otherwise applyMergeabilityAnswer
	// applies the mergeability fact, reading the base's rules with the client on a conflicting
	// answer. Each row keeps its own fact source and event ids.
	//
	// mergeStateWait is the wait before another attempt. queueMergeStateFollow hands the
	// conflict confirm's pull request to the merge-state reader when its last attempt read no
	// answer. These are the workflow runtime's own methods, set by attach after newOutbox.
	// Both rows bound their REST read by issueRead, and a whole-daemon test cuts the wait through
	// the runtime's mergeStateRetry. A test that builds the outbox by hand leaves the callbacks
	// nil, and a read row then fails with an error that names the missing read.
	readPullRequest func(context.Context, record.PullRequest) (githubrest.Client, githubPullRequest, error)
	// followHead lets a conflict confirm follow GitHub's newer open head before its first
	// mergeability judgement there. The merge-queue read deliberately never calls it.
	followHead              func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest) (record.PullRequest, error)
	applyMergeability       func(ctx context.Context, github githubrest.Client, pr record.PullRequest, pull githubPullRequest, readAt time.Time, eventID string) (intake.PullRequestMergeability, error)
	readMergeabilityAnswer  func(context.Context, record.PullRequest, githubPullRequest, time.Time) (githubPullRequest, time.Time)
	applyMergeabilityAnswer func(context.Context, githubrest.Client, record.PullRequest, githubPullRequest, time.Time, string) (intake.PullRequestMergeability, error)
	mergeStateWait          func() time.Duration
	queueMergeStateFollow   func(follow *record.PullRequest)
	// readLinkedPullRequest is the read of a pull request an issue links, in its own repository
	// (workflowRuntime.readLinkedPullRequest), and linkHead the decoder's index taking that pull
	// request's head branch and the repository GitHub answered it in once the read's fact has
	// committed (workflowRuntime.setLinkHead): what the pull_request_link_read row runs
	// (pullRequestLinkRead). Set by attach after newOutbox; a test that builds the outbox by hand
	// leaves them nil, and the row then fails with an error that names the missing read.
	readLinkedPullRequest func(ctx context.Context, issue, repo string, number int) (linkRead, error)
	linkHead              func(repo string, number int, answered, branch string)
	// openPullRequestsOn is the list of the open pull requests of a repository on a branch, with
	// the implement App (workflowRuntime.openPullRequestsOn), and heardSpelling the spelling GitHub
	// intake hears a recorded repository under (workflowRuntime.heardSpelling): what the
	// pull_request_branch_read row reads and names its facts by (pullRequestBranchRead), as the
	// per-issue read does. Set by attach after newOutbox; a test that builds the outbox by hand
	// leaves them nil, and the row then fails with an error that names the missing read.
	openPullRequestsOn func(ctx context.Context, repo, branch string) ([]githubrest.PullRequest, error)
	heardSpelling      func(repo string) string
	// streamAt is the notification stream's position read just before the branch read lists
	// GitHub (workflowRuntime.streamAt), the point at which the read records each pull request it
	// finds open (intake.PullRequestBranchReadDone.StreamAt); set by attach, nil in an outbox a
	// test builds by hand, where the row fails naming the missing read.
	streamAt func(ctx context.Context) (intake.StreamPoint, error)
	// podEnded is what the end of an issue's pod runs, for the issues whose pod ended: the drop of
	// a repository kept for each (workflowRuntime.dropLaunchedRepository) and this release's
	// one-time rename pass over them (workflowRuntime.podEndsOn, renamePass). It runs at three
	// places only, each once the runtime's own call has answered that the pod is gone: an idle
	// release's teardown, after ReleaseIssue returns and before the release's mark is cleared
	// (releaseIssue); an issue close, after SuspendIssue returns nil on a close the store did not
	// refuse (suspendIssue, the record.IssueSuspend case of execute); and a workflow tree close,
	// after the tree's cleanup, for each issue of the tree (endTreePods). Never after a pod
	// update's ReplacePod, which starts the next pod at once. Set by attach after newOutbox; a test
	// that builds the outbox by hand leaves it nil, and the end of a pod then runs nothing.
	podEnded func(context.Context, []string)
	// prepareHandover readies the hand-over fact consumeHandover applies, as an event's
	// preparation readies a recorded issue's (workflowRuntime.prepareHandover): where the
	// resolution the status executor read names another repository than the record's, it carries
	// what GitHub answered for that repository now, which the correction admission's hand-over
	// makes is written from. Set by attach after newOutbox; a test that builds the outbox by hand
	// leaves it nil, and the fact then carries no read, so its correction writes nothing.
	prepareHandover func(context.Context, intake.Handover) (intake.Handover, error)
	// now is the moment a row of every lane but the core-point lane (nowFor) is listed, claimed,
	// renewed and retried at, the wall clock as the store writes those rows due at the database's
	// now(); clock arms the lanes' timers — the sweep's, a lane's wait for its next due row, a
	// running row's lease renewal. Both are the wall clock in production, and a test holds both
	// still (heldClock). A test that builds the outbox by hand and only drains it (RunOnce) leaves
	// clock nil, which is the wall clock (timers).
	now   func() time.Time
	clock supervise.Clock
	// Close evidence and the entry it must follow use the same workflow clock.
	closeReadClock func() time.Time
	// sweepEvery is how often Run sweeps the lanes (sweepInterval): zero is outboxLease, the
	// daemon's. A whole-daemon test that changes a row behind the daemon — a lease it lets lapse, a
	// backoff it makes due — sets it short through overrides.outboxSweep (attach), so the row runs
	// at the next sweep rather than up to outboxLease of the wall clock later.
	sweepEvery time.Duration
	// acts makes every act on a workspace of this daemon's host (workspaceActs): in this process
	// where the deployment names no pane user, and in that user's own helper where it names one
	// (paneActs). newOutbox is given the daemon's own; a test that builds the outbox by hand puts
	// a stand-in of its own here.
	acts workspaceActs
	// provisions orders the workspace provisions and removals (provisionLocks): up to
	// provisionConcurrency checkouts at once, one at a time per issue, and one command at a time
	// on each repository's shared clone but for the checkouts — the clone's `jj git fetch`, its
	// git configuration and its bookmarks corrupt or refuse when two write at once. Lanes and
	// launches run issues side by side, so several issues' provisions are in flight together.
	provisions provisionLocks
	// githubAPI is the GitHub REST root a row's GitHub call is made under — an issue_branch row's
	// create: the workflow's (workflowRuntime.githubAPI), which empty, in production, is
	// https://api.github.com.
	githubAPI string
	// repositories is the daemon's view of the project's repositories, which the outbox reads for
	// the deployment's repository equivalence alone (`repository_renames`): which repository
	// GitHub holds a recorded one under now, for the token and the address of every GitHub call
	// it makes (serving). Nil in a test that configures neither, where a recorded repository is
	// served under its own name.
	repositories *repositories
	// privateNameRules is the deployment's private-name rule file as boot compiled it
	// (plan.privateNameRules), which every branch write of the outbox runs before it writes: an
	// issue branch's or a task branch's create over its ref name (ghbranch.Create), and each merge
	// of a task branch's join over its commit message (ghbranch.Merge). Set by attach after
	// newOutbox. Nil where the deployment names no rule file, and in a test that builds the outbox
	// by hand: the write then runs no private-name rule.
	privateNameRules *leakguard.RuleSet
	// limits is every GitHub rate limit a row met, by the budget it exhausted, held until its
	// deadline: a row that spends one of those budgets waits for the latest deadline among them
	// (standingLimit) rather than meet a limit again. The lanes run rows on many goroutines, so
	// limitsMu guards it (deferral, noteLimit).
	limitsMu sync.Mutex
	limits   map[githubrest.Budget]rateLimit
	// release is the daemon's project release mark, set by attach: while it holds, every row that
	// would start or prompt a role waits (runRow, record.HeldByProjectRelease) until the daemon's
	// next boot. Nil, in a test that builds the outbox by hand, holds nothing.
	release *projectRelease
	// releaseStopped holds claims a boot found stopped by a project release, set by attach.
	// A delivery waits where the boot starts the claim, until its session holds its role again
	// (bootStartComing). Nil, in a test that builds the outbox by hand, holds no claim.
	releaseStopped *releaseStoppedClaims
	// hold answers whether a listed row, one no live lease holds, is deferred unrun before its
	// claim, due again outboxHoldRecheck later or at the end of a GitHub rate limit that stands on
	// its kind (runRow). It is a test's seam alone (overrides.holdOutbox), and nil, in production,
	// holds nothing.
	hold func(record.OutboxRow) bool
	// beforeStartTask runs before a start hands its claim the task its row carries (supervise's
	// start op): a test's seam alone (overrides.beforeStartTask), nil in production and in every
	// outbox a test builds by hand, which runs nothing.
	beforeStartTask func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest)
	// beforeStatusWrite is told of each Dispatch status row this outbox executes, before it reads
	// or writes anything of Dispatch for it: the fact that queued the row has committed, so the
	// daemon records the move while Dispatch may not show it yet. A test's seam alone
	// (overrides.beforeOutboxStatusWrite), on the lane's goroutine, so the row waits for it to
	// return; nil in production and in every outbox a test builds by hand, which tells no one.
	beforeStatusWrite func(record.OutboxRow)
	// failFinish answers whether this outbox's finish of a row fails (finish): an error is the
	// finish's failure, before its transaction, so the row is left leased and runs again once its
	// lease lapses, as after a finish whose transaction did not commit (settle). A test's seam alone
	// (overrides.failOutboxFinish); nil in production and in every outbox a test builds by hand,
	// which fails nothing.
	failFinish func(record.OutboxRow) error
	// issueLocks is the daemon's one coordination of the writers of an issue's Dispatch status
	// (issuelock.Locks), which the API's sign_off and close_root hold from their read of Dispatch
	// until their fact commits: each status row takes its issue's lock around its reads and its
	// write (status). Nil, as in every outbox a test builds by hand, serializes nothing.
	issueLocks *issuelock.Locks
	// refreshPause reads the project's open pause into the daemon's flag
	// (internal/pause's Service.Refresh) at each sweep (decision 18 of dispatch://INFRA-3759), so a
	// pause made or ended through a daemon of an earlier release during an upgrade, which takes no
	// project hold, holds this daemon's launches within one sweep. nil — a daemon with no pause
	// service, a test's runner — reads nothing.
	refreshPause func(context.Context) error
	// unheldWarned is every claim publish has written its refusal's Warn line for since that
	// claim's hold last passed (a claim.Token), so a claim's held rows — one at each attempt of its
	// backoff, and several of them taking turns — write one line between them. The claim's next
	// publish the gate admits deletes it, so a later refusal is written again. It holds at most one
	// entry a claim the supervisor holds.
	unheldWarned sync.Map
	// controllerLaunched is `controller: daemon`: the daemon launches the project's controller, so
	// its claim holds the controller's role topic back (heldTopic). False is `controller: operator`.
	controllerLaunched bool
	// beforeUndeliveredEnd, where a test sets it, runs on a held message's row between the read
	// that ends the row undelivered - the workflow's rule of a merge-forward message
	// (mergeForwardMessage), or a claim that failed or retired (deliverHeld) - and the end
	// (endUndelivered), so the test can make something come in between. nil runs nothing, and no
	// production path sets it.
	beforeUndeliveredEnd func(record.OutboxRow)
	// marks is the runtime's write of the gateway-class mark (runtime.GatewayClassWriter), which a
	// gateway_class row's run calls (gatewayClass): the Sandbox runtime under `runtime: kubernetes`
	// (gatewayClassWriter). nil under tmux, whose processes run in no pod, and in an outbox a test
	// builds by hand that sets none: a gateway_class row then finishes with no act.
	marks runtime.GatewayClassWriter
	// runs, where set, is which lanes this outbox runs (runsLane): the boot's own runner of the
	// gateway-class lane runs that lane alone, and the outbox attach builds leaves it to that
	// runner (workflowRuntime.startGatewayClassLane), so each lane has one runner. nil runs every
	// lane, as every outbox a test builds by hand does.
	runs func(record.OutboxLane) bool
	// The lane registry (outbox_lanes.go). mu guards running, laneCtx and lanes; running is true
	// between Run's start and its stop, laneCtx is Run's context, which every lane runs under, and
	// lanes is each live lane by its key. wg counts the lane goroutines, so Run returns only once
	// every lane has.
	mu        sync.Mutex
	running   bool
	laneCtx   context.Context
	lanes     map[record.LaneKey]*outboxLane
	laneCount func(int)
	permits   *lanePermits
	wg        sync.WaitGroup
}

// outboxNotices is the Envoy listener as the outbox uses it: its publishes (notify.Publisher) and
// the read of a role's holder (notify.HTTPPublisher.RoleHolder) that a controller notice waits on
// (controllerHolds). The read is part of the type every outbox is built with, rather than a method
// a publisher may or may not carry, so no publisher can be built into an outbox that would publish
// a controller notice without asking who holds the role: a test's publisher answers it itself.
type outboxNotices interface {
	notify.Publisher
	RoleHolder(ctx context.Context, role string) (holder, state string, err error)
}

// outboxTrees is the store's tree barrier (store.Store) as the outbox runs it: an issue close's
// suspension, an idle release's own two decisions, the check of its workspace, the merged heads
// that check's read is sent (readIssueWorkspace) and the decline that check can record, the read
// and the use of a person's confirmation that the workspace of a pod no path can read may go, a
// finished issue's drop of the record of its pods' disks, a stop's wait for a stored claim's
// machine, a workflow tree close's cleanup, the reopen of a tree past its
// linger for a retro after a close, a delivery wake and the open resume that refuses one, a
// project pause's stop of a role and which pause stopped a role, and the end of a pause's hold of
// a pod a deletion took. The delivery wake's take waits for any release of the issue that still
// stands, not only for one that recorded the role (store.Store.TakeDeliveryWake): the delivery
// wake resumes its claim in process, and that resume does not wait for the release's teardown, as
// a workflow wake's `start` does. It takes nothing either while a start that brings the role back
// is queued, such as a cancel's resume.
type outboxTrees interface {
	Pool() *store.Pool
	IssueSuspension(ctx context.Context, project string, closing store.IssueClose, outOfWorkflow func(status string) bool) (bool, error)
	IssueRelease(ctx context.Context, project string, release store.IssueReleased, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	CommitIssueRelease(ctx context.Context, project string, release store.IssueReleased, fence store.PauseStopFence, outOfWorkflow func(status string) bool) (store.ReleaseDecision, error)
	IssueReleaseStop(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	IssueReleaseCheck(ctx context.Context, project, issue string, row int64) (store.ReleaseDecision, error)
	ReleaseSuspendedClaim(ctx context.Context, project, issue string, token claim.Token, row int64) error
	CancelIssueRelease(ctx context.Context, project, issue string, woken store.ReleaseWokenRow, outOfWorkflow func(status string) bool,
		paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	DeclineIssueRelease(ctx context.Context, project, issue string, decline store.IdleReleaseDecline, woken store.ReleaseWokenRow,
		outOfWorkflow func(status string) bool, paused store.ReleaseCancelPause) (store.ReleaseCancelled, error)
	ForgetIdleDecline(ctx context.Context, project, issue string) error
	MergedHeads(ctx context.Context, project, issue string) ([]string, error)
	DeclineLeftPodClose(ctx context.Context, project, issue string, decline store.IdleReleaseDecline) (bool, error)
	LeftPodTurned(ctx context.Context, project, issue string, turnStart time.Time) (bool, error)
	PodReleaseConfirmationNow(ctx context.Context, project, issue, pod string) (store.PodReleaseConfirmation, bool, error)
	UsePodReleaseConfirmation(ctx context.Context, project, issue, pod string, id int64, act store.PodReleaseAct, at time.Time) (bool, error)
	ReleaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide store.IdleReleaseDecide) (bool, error)
	ClearIssueRelease(ctx context.Context, project, issue string) error
	DeleteIssuePodDisks(ctx context.Context, issue string) error
	NoteReleaseTeardown(ctx context.Context, project, issue string, release int64, teardown store.ReleaseTeardown) error
	StoredClaimMayRun(ctx context.Context, token claim.Token, row int64) (bool, error)
	StoredClaimMayRunIn(ctx context.Context, token claim.Token, tree string) (bool, error)
	ReserveWorkflowTreeCleanup(ctx context.Context, project, tree string, rootGeneration uint64) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
	ReopenTreeForRetro(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, generation uint64, at time.Time, mark int64) (store.DeliveryWake, error)
	OpenPodResume(ctx context.Context, project, issue string, token claim.Token) (id, pause int64, found bool, err error)
	WokenClaim(ctx context.Context, project, issue string, token claim.Token) (bool, error)
	CancelPodBackstopsOf(ctx context.Context, project, issue string, token claim.Token) error
	ReleasedClaimsIn(ctx context.Context, project, issue string) ([]supervise.Claim, error)
	ClaimStatesIn(ctx context.Context, project, issue string) (store.ClaimStates, error)
	ArmPodBackstop(ctx context.Context, backstop store.PodWakeBackstop) error
	PauseByID(ctx context.Context, id int64) (store.Pause, error)
	EndPauseStop(ctx context.Context, pause int64, token claim.Token, end store.PauseStopEnd, at time.Time) (bool, error)
	StoppedByAPause(ctx context.Context, project, issue string, token claim.Token) (int64, error)
	EndPausePodHold(ctx context.Context, project, issue string, end store.PausePodHoldEnd, at time.Time) (bool, error)
}

// newOutbox builds the outbox. controllerLaunched is `controller: daemon` (config.ControllerLaunch),
// which decides whether the launched controller claim holds the controller's role topic back
// (heldTopic). owedDelivered and corePoint are the workflow core's doors (outbox.owedDelivered,
// outbox.corePoint), and coreNow is its clock (outbox.coreNow).
//
// acts is how every act on a workspace of this host is made — in this process where the
// deployment names no pane user, and in that user's own helper where it names one — over the git
// and jj boot resolved (newPaneActs, daemonTools).
func newOutbox(pool *store.Pool, records record.Store, client dispatch.Client, publisher outboxNotices, supervisor *supervisor, trees outboxTrees, tokens appauth.Tokens, handlers []intake.Handler,
	owedDelivered func(ctx context.Context, issue string, id core.EffectID, at time.Time) error, corePoint func(ctx context.Context, issue string, point record.CorePoint) error, coreNow func() time.Time,
	gatedSteps []record.DesignStep, project, dispatchProject, stateDir, githubAPI string, repositories *repositories, acts workspaceActs, controllerLaunched bool, log *slog.Logger) *outbox {
	if log == nil {
		log = slog.Default()
	}
	return &outbox{
		pool: pool, records: records, dispatch: client, notices: publisher, supervisor: supervisor, trees: trees, tokens: tokens,
		handlers: handlers, owedDelivered: owedDelivered, corePoint: corePoint, coreNow: coreNow, gatedSteps: gatedSteps, controllerLaunched: controllerLaunched,
		project: project, dispatchProject: dispatchProject, stateDir: stateDir, githubAPI: githubAPI, repositories: repositories,
		log: log, now: time.Now, clock: supervise.RealClock{}, acts: acts,
	}
}

// publish is every executor's publish to Envoy (r.notices), and publishKept its publish with keep,
// both held to the claims this daemon supervises (heldBack). A publish to the role topic of a
// claim the daemon supervises (heldTopic) is made only while that claim holds the session it
// records (supervise.Machine.HoldsItsSession, plan E's t-e-54): a claim the boot could not suspend
// keeps its process, and that process keeps the Envoy role its session claimed, so a notice, a
// role message, a kept role message, an update ask, a merge-queue removal, a merge forward's
// message or a controller notice would reach a process working under another claim's session, or
// one no claim holds (review rounds 13 to 16 of #4220). Such a publish is not made and answers
// notify.ErrNoHolder, which every executor already answers its own way: a notice is held for its
// architect; a merge-queue removal, a merge forward's message, a controller notice, a kept role
// message inside its hour (publishKeptToRole), a role message a project's pause still owes its
// role (heldMessageOwed) and a role message to a role a wake brought back (wokenMessageOwed)
// wait; and any other role message and an update ask finish undelivered. So an operator's settle
// of the name lets a waiting row's next attempt through, while a row that finished undelivered is
// not sent again. A store that does not answer publishes nothing and fails the attempt, which the
// row's backoff retries.
//
// HoldsItsSession takes no machine lock, so no publish waits out a decision in flight, a launch or
// relaunch in the runtime included (LEGION-650). The gate is here rather than in the publisher
// newOutbox is given, so every executor, and every test that builds an outbox, publishes through
// it. A kept publish is held as much as any other: its copy waits on the role's kept lane for the
// role's next live holder, and while the unheld session's process lives, that holder is it. A
// claim's role topics are held whatever its state: a retired or failed claim's unheld session may
// still be a live process the daemon no longer manages, and the Envoy listener does not yet
// withhold the role from it, so the daemon withholds its own messages. A topic of no claim this
// daemon supervises, and every other topic, is published as made.
//
// Each attempt of row sends the message the row's first publish attempt sent (firstPublish): the
// listener names a daemon's stored message by its dedupe key and a digest of its summary and
// payload, so the retry of a publish it may have stored is the same message only if those bytes
// are the same.
func (r *outbox) publish(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) error {
	_, err := r.publishTo(ctx, row, topic, message, payload, dedupeKey, roles...)
	return err
}

// publishTo is publish answering the session the listener stored the message for, "" where its
// answer names none (notify.Publisher.Publish): the one evidence of who was told at the write, which
// a held message bound to its role's launch reads (deliverHeld). A message the listener took on a
// role topic of an issue is recorded on the worker lane (recordRoleNotice), its role the first of
// roles or else the one its topic's claim names. A run that sends the first publish of an earlier
// run of this outbox whose notice is owed sends nothing and answers what the listener answered that
// run (sentBefore).
func (r *outbox) publishTo(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) (string, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return "", err
	}
	if err := r.beforeRoleSend(ctx, row); err != nil {
		return "", err
	}
	message, payload, dedupeKey, err := r.firstPublish(ctx, row, message, payload, dedupeKey)
	if err != nil {
		return "", err
	}
	if before, sent := r.sentBefore(ctx, row); sent {
		return before.holder, nil
	}
	holder, err := r.notices.Publish(ctx, topic, message, payload, dedupeKey)
	if err == nil {
		r.recordRoleNotice(ctx, row, topic, message, holder, false, payload, dedupeKey, roles)
	}
	return holder, withListenerRetry(err)
}

// publishKept is publish with keep (notify.Publisher.PublishKept), the publish every kept role
// message makes through publishKeptToRole, held as publish is: a topic heldBack refuses is not
// published, kept or not, and answers the gate's notify.ErrNoHolder.
func (r *outbox) publishKept(ctx context.Context, row record.OutboxRow, topic, message string, payload any, dedupeKey string, roles ...claim.Role) (bool, error) {
	if err := r.heldBack(ctx, topic, dedupeKey); err != nil {
		return false, err
	}
	if err := r.beforeRoleSend(ctx, row); err != nil {
		return false, err
	}
	message, payload, dedupeKey, err := r.firstPublish(ctx, row, message, payload, dedupeKey)
	if err != nil {
		return false, err
	}
	if before, sent := r.sentBefore(ctx, row); sent {
		return before.kept, nil
	}
	kept, holder, err := r.notices.PublishKept(ctx, topic, message, payload, dedupeKey)
	if err == nil {
		r.recordRoleNotice(ctx, row, topic, message, holder, kept, payload, dedupeKey, roles)
	}
	return kept, withListenerRetry(err)
}

// firstPublish is the summary, payload and dedupe key this attempt of row sends. A row that kept its
// first publish (record.OutboxRow.FirstPublish) sends it again, whatever its executor composed now.
// The row's first publish attempt keeps the ones given before anything is sent
// (record.Store.KeepFirstPublish), so a daemon that stops between the publish and the row's finish
// leaves them to the next attempt, and keeps them whatever the answer: the listener can answer 404
// after a forward or a keep that may have stored the message
// (packages/envoy/cmd/listener/confirmed.go, roleSend.noHolder). That attempt sends payload as
// given, whose encoding is the bytes kept. A lease that no longer holds the row sends nothing
// (record.ErrOutboxLeaseLost).
func (r *outbox) firstPublish(ctx context.Context, row record.OutboxRow, message string, payload any, dedupeKey string) (string, any, string, error) {
	if first := row.FirstPublish; first != nil {
		return first.Message, json.RawMessage(first.Payload), first.DedupeKey, nil
	}
	if r.pool == nil || r.records == nil {
		return "", nil, "", fmt.Errorf("outbox row %d: the outbox has no store to keep its first publish in", row.ID)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", nil, "", fmt.Errorf("encode the payload of outbox row %d: %w", row.ID, err)
	}
	composed := record.FirstPublish{Message: message, Payload: string(encoded), DedupeKey: dedupeKey}
	var kept record.FirstPublish
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(keeping, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, composed)
		return err
	}); err != nil {
		return "", nil, "", fmt.Errorf("keep the first publish of outbox row %d before it is sent: %w", row.ID, err)
	}
	if kept != composed {
		return kept.Message, json.RawMessage(kept.Payload), kept.DedupeKey, nil
	}
	return message, payload, dedupeKey, nil
}

// heldBack is the gate publish and publishKept share: nil when topic may be published to, and
// otherwise why not.
func (r *outbox) heldBack(ctx context.Context, topic, dedupeKey string) error {
	if token, held := r.heldTopic(topic); held && r.supervisor != nil {
		checked, err := r.holdsTopicSession(ctx, token)
		if err != nil {
			var refusal claim.Refusal
			if !errors.As(err, &refusal) {
				return fmt.Errorf("ask whether %s holds its session before publishing to it: %w", token, err)
			}
			// One line per claim while its hold refuses.
			if _, seen := r.unheldWarned.LoadOrStore(token, true); !seen {
				log := r.log
				if log == nil {
					log = slog.Default()
				}
				log.Warn("outbox: not publishing to a claim that records a session it does not hold",
					"topic", topic, "claim", token, "key", dedupeKey, "error", err)
			}
			return fmt.Errorf("%w: %s records a session it does not hold, so nothing is published to it: %w", notify.ErrNoHolder, token, err)
		}
		if checked {
			r.unheldWarned.Delete(token)
		}
	}
	return nil
}

func (r *outbox) holdsTopicSession(ctx context.Context, token claim.Token) (bool, error) {
	if m, ok := r.supervisor.Machine(token); ok {
		return true, m.HoldsItsSession(ctx)
	}
	if r.supervisor.store == nil {
		return false, nil
	}
	c, found, err := r.supervisor.store.ClaimOfProject(ctx, r.project, token)
	if err != nil {
		return false, fmt.Errorf("read the claim: %w", err)
	}
	if !found || c.State != supervise.StateRetired {
		return false, nil
	}
	return true, supervise.HoldRecordedSession(ctx, &r.supervisor.deps, &c)
}

// heldTopic is the claim whose session a publish to topic is held to (publish): the claim a role
// topic names, but for the controller's role topic under `controller: operator`. There the role is
// the operator's own controller's, so no claim the daemon launched holds it back, a launched
// controller an earlier boot retired included (stopLaunchedController); under `controller: daemon`
// the launched controller claim is the deployment's controller, since one runs per project.
func (r *outbox) heldTopic(topic string) (claim.Token, bool) {
	role, isRole := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !isRole {
		return "", false
	}
	if !r.controllerLaunched && r.project != "" && claim.Token(role) == claim.ControllerToken(r.project) {
		return "", false
	}
	return claim.Token(role), true
}

// roleRefusal is one classified final answer, shared by diagnostics and durable outcomes.
type roleRefusal struct {
	status int
	code   string
	stream bool
	detail string
	cause  error
}

// classifyRoleRefusal is the final answer err carries, nil for none. The listener's refusal of the
// message itself (notify.ErrMessageRefused) is none here: it ends the row by its own rule, with one
// ERROR line and no follow-up of the kind (messageRefused, permanentRefusal, finishRefused), so each
// flow returns it as the run's failure.
func classifyRoleRefusal(err error) *roleRefusal {
	var refused notify.ErrMessageRefused
	if err == nil || errors.As(err, &refused) {
		return nil
	}
	var stream notify.ErrStreamRefused
	refusal := roleRefusal{cause: err}
	if errors.As(err, &stream) {
		refusal.status, refusal.code = http.StatusConflict, listenerwire.CodeStreamRefused
		refusal.stream, refusal.detail = true, stream.Message
	} else if answer, final := notify.FinalRefusal(err); final {
		refusal.status, refusal.code = answer.Status, answer.Code
	} else {
		return nil
	}
	return &refusal
}

// noticeOutcome is what a notice of a pod no path can read writes on the store's record of that
// read for f (noReaderRefusalEnd). The stream's refusal is a far side's text, and the record
// outlives the row, so it keeps that text as the row keeps its error (storetext.FarSideError).
func (f *roleRefusal) noticeOutcome() string {
	if f == nil {
		return "not delivered: the listener refuses the notice however often it is sent"
	}
	if f.stream {
		return fmt.Sprintf("not delivered: the message bus stream refused the notice (%s)", storetext.FarSideError(f.detail))
	}
	answer := notify.ErrPublishRefused{Status: f.status, Code: f.code}
	return fmt.Sprintf("not delivered: the listener refused the notice (%s)", answer.Error())
}

func (f *roleRefusal) hookWhy() string {
	why := fmt.Sprintf("the Envoy listener refused it with status %d", f.status)
	if f.code != "" {
		why += " and code " + f.code
	}
	return why
}

// roleRefusalEnd is one run's final answer to a publish to one role, carried from its executor to
// settle, which finishes the row on it (permanentRefusal, finishRefused): cause is the answer,
// outcome what a notice of a pod no path can read writes as its end on the store's record of that
// read (noReaderRefusalEnd), and told the answer's one ERROR line. Only the finish that ends the
// row under its lease logs told, once it commits (endRefused, endNotice): after a finish that did
// not land, or under a lease another run took, the row's next run meets the same answer, so a line
// logged with the answer would say the row ended where it had not, and say it twice.
type roleRefusalEnd struct {
	cause   error
	outcome string
	told    func()
}

func newRoleRefusalEnd(cause error, outcome string, told func()) *roleRefusalEnd {
	return &roleRefusalEnd{cause: cause, outcome: outcome, told: told}
}

func (e *roleRefusalEnd) Error() string { return e.cause.Error() }

func (e *roleRefusalEnd) Unwrap() error { return e.cause }

// roleRefusalEndOf is refusal, a classified final answer, as the run's end: its line names noun,
// fields, and the answer's status and code, with the stream's refusal or the answer's error.
func (r *outbox) roleRefusalEndOf(refusal *roleRefusal, noun string, fields ...any) *roleRefusalEnd {
	line := "outbox " + noun + " finished undelivered: "
	fields = append(slices.Clip(fields), "status", refusal.status, "code", refusal.code)
	if refusal.stream {
		line += "the message bus stream refused the message"
		fields = append(fields, "refusal", refusal.detail)
	} else {
		line += "the listener refuses it however often it is sent"
		fields = append(fields, "error", refusal.cause)
	}
	return newRoleRefusalEnd(refusal.cause, refusal.noticeOutcome(), func() { r.log.Error(line, fields...) })
}

// RunOnce drains every row of the project due now, in the order the lanes would run them within
// one issue (next_at, then id), on the caller's goroutine: the tests' synchronous drain. Production
// runs the lanes (Run, outbox_lanes.go), which this never starts. Each row is claimed by id as its
// turn comes (runRow), so a row another runner has leased since the list is skipped; and the list
// is made once, so a row that a listed row's finish makes claimable — an issue's second status
// write, once its first is done — runs on the next drain, as it did when the drain claimed a batch.
// As on a board lane, a runner without a broker publisher leaves controller publications queued,
// and a runner that leaves a lane to another (runsLane) leaves that lane's rows to it.
func (r *outbox) RunOnce(ctx context.Context) error {
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.pool == nil || r.records == nil {
		return errors.New("outbox requires Postgres and its record store")
	}
	rows, err := r.listDue(ctx, "", nil, r.now().UTC())
	if err != nil {
		return fmt.Errorf("list due outbox rows: %w", err)
	}
	for _, row := range rows {
		if (row.Kind == record.OutboxKindProjectControllerPublish && r.putProjectController == nil) || !r.runsLane(record.LaneOf(row.Kind)) {
			continue
		}
		// A claim that fails is logged by runRow and its row left for the next drain, as a lane leaves
		// it for the next wake or sweep.
		_ = r.runRow(ctx, row)
	}
	return nil
}

// outboxErrorInFull is the message of the lines that carry a failed run's whole error, in parts
// (settle, storetext.LogWhole), where the row and every other line about it keep only its start.
const outboxErrorInFull = "outbox row's error in full; the row and the lines about it keep its start"

// settle records what a row's run came to, under the lease the run held: a wait or a failure is
// retried on the row's backoff (or after the wait GitHub asks for), a failure no retry repairs is
// finished refused with its kind's follow-up (permanentRefusal, finishRefused), a message to one
// role that the listener refused for the message itself is finished with one ERROR line and no
// follow-up but a notice of a pod no path can read's end on the record of that read
// (messageRefused, noReaderRefusalEnd), a leftover read of an issue out of the workflow that kept
// failing past its bound is finished with one ERROR line (endsLeftover), and anything else is
// finished. A row whose finish or retry fails is logged and left leased: its lease expires and the
// row is due again, so one row's failed transaction never stops the rows after it.
//
// A run's error is a far side's text, which can carry a relayed command's whole stderr. Every
// line about it carries it as the row keeps it (storetext.FarSideError, record.Store.RetryOutbox),
// this function's own and finishRefused's alike, so no line holds more than a log entry takes.
// This is the one place the whole text is logged (storetext.LogWhole), once for each failed
// attempt and only when storetext.FarSideError cuts it: every failed attempt passes here once,
// retried or finished refused, and the whole text is in the log even where the retry's or the
// finish's own write then fails.
func (r *outbox) settle(ctx context.Context, row record.OutboxRow, err error) {
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return
	}
	if errors.Is(err, record.ErrNoticeEnded) {
		if finishErr := r.finishEndedNotice(ctx, row, err); finishErr != nil {
			r.log.Error("outbox notice terminal end not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr)
		}
		return
	}
	if err != nil {
		r.noteLimit(row, err)
		kept := storetext.FarSideError(err.Error())
		// A failure no retry repairs is not logged as the row failing: once its finish commits,
		// finishRefused's own line says what became of the row, and a finish that does not commit
		// is logged below with it as the cause.
		permanent := permanentRefusal(row, err)
		if errors.Is(err, wait.ErrWaiting) {
			// A wait is not a failure (wait.ErrWaiting): a held notice, a suspension or start held
			// for a turn, a task behind the claim's pending delivery, a tree's cleanup reservation,
			// a close waiting for its stops, a claim release Dispatch has yet to allow, a child's
			// architect's first start waiting for its tree to run again, or a next change's start
			// waiting for the head of the merge the change's branch starts from. The row runs again
			// on its backoff, logged when it first waits and as a warning once it has waited long,
			// unless the wait ends on its own.
			level := slog.LevelDebug
			switch {
			case row.Attempts == 0:
				level = slog.LevelInfo
			case row.Attempts >= waitWarnAttempts && !wait.OnlyRoutine(err):
				level = slog.LevelWarn
			}
			r.logWait(ctx, level, row, kept)
		} else if !permanent {
			// A routine refusal that is no wait, the runtime's refusal of a start the project
			// release holds (supervise's startWaitsForRelease), is nothing to act on and is logged
			// at Debug; every other failure at Error (supervise.DecisionErrorLevel).
			r.log.Log(ctx, supervise.DecisionErrorLevel(err), "outbox row failed", "row", row.ID, "kind", row.Kind, "error", kept)
		}
		storetext.LogWhole(r.log, outboxErrorInFull, err.Error(), "row", row.ID, "kind", row.Kind, "issue", row.Issue)
		if permanent {
			if finishErr := r.finishRefused(ctx, row, err); finishErr != nil {
				r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr, "cause", kept)
			}
			return
		}
		if r.endsLeftover(ctx, row, err) {
			return
		}
		if err := r.retry(ctx, row, err); errors.Is(err, record.ErrNoticeEnded) {
			if finishErr := r.finishEndedNotice(ctx, row, err); finishErr != nil {
				r.log.Error("outbox notice terminal end not recorded; it runs again when its lease expires", "row", row.ID, "error", finishErr)
			}
		} else if err != nil {
			r.log.Error("outbox row retry not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
		}
		return
	}
	// The state executor finished the row itself, together with the rows it published beside it,
	// in one transaction fenced on this row's lease (stateEvents): a finish here would find nothing.
	// So did a gateway_class row's run, together with the row its write's answer queues
	// (gatewayClass): a finish here would find nothing, or, where that run's own finish did not
	// commit, would end the row without the row its answer queues, which the row's next run after
	// its lease lapses writes instead.
	if record.LaneOf(row.Kind) == record.LaneState || row.Kind == record.OutboxKindGatewayClass {
		return
	}
	if err := r.finish(ctx, row); err != nil {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err)
	}
}

func (r *outbox) logWait(ctx context.Context, level slog.Level, row record.OutboxRow, text string) {
	r.log.Log(ctx, level, "outbox row waits", "row", row.ID, "kind", row.Kind, "issue", row.Issue,
		"attempts", row.Attempts, "error", text)
}

// leftoverLinkReadAttempts and leftoverGateSeedAge bound the failures of a read of an issue out of
// the workflow (endsLeftover). Neither kind's executor reads the issue's state, and a failure that
// lasts would retry it for ever. A link read's 24 attempts take about 12 hours on its backoff to an
// hour (retryDelay), and the links are read again at a re-admission and at a next change. A gate
// seed's day is counted from its queueing rather than by its attempts, which come a minute apart:
// a next change keeps the root's gate and queues no seed, so the seed must outlive an outage of
// Dispatch that the root re-enters after, and a re-admission registers its gates again.
const (
	leftoverLinkReadAttempts = 24
	leftoverGateSeedAge      = 24 * time.Hour
)

// endsLeftover finishes row, and answers true, where it is a read of an issue out of the workflow
// (or of no recorded issue) whose failure, cause, came past its kind's bound: a pull request link
// read at its leftoverLinkReadAttempts-th failed attempt, or a gate seed whose failed attempt came
// leftoverGateSeedAge or more after it was queued. It logs one ERROR line, naming the bound and the
// last error, where the operator reads failed outbox rows. A wait is no failure, and a failed read
// of the record answers false, so such a row retries.
//
// The line says the row ended, so only a finish that removed the row under this run's lease
// writes it (FinishLeasedOutbox). A run whose lease lapsed, and which another lane claimed since,
// answers true with no line and no retry: the row is that lane's, which decides it, and a line
// here would report an end that did not happen, beside the one that lane may log.
func (r *outbox) endsLeftover(ctx context.Context, row record.OutboxRow, cause error) bool {
	var bound string
	switch {
	case row.Kind == record.OutboxKindPullRequestLinkRead && row.Attempts+1 >= leftoverLinkReadAttempts:
		bound = fmt.Sprintf("%d failed attempts", leftoverLinkReadAttempts)
	case row.Kind == record.OutboxKindGateSeed && r.now().Sub(row.CreatedAt) >= leftoverGateSeedAge:
		bound = fmt.Sprintf("%dh after queueing", int(leftoverGateSeedAge.Hours()))
	default:
		return false
	}
	if errors.Is(cause, wait.ErrWaiting) {
		return false
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil || (issue != nil && record.InWorkflow(*issue)) {
		return false
	}
	kept := storetext.FarSideError(cause.Error())
	switch err := r.finishLeased(ctx, row); {
	case errors.Is(err, record.ErrOutboxLeaseLost):
		return true
	case err != nil:
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "error", err, "cause", kept)
		return true
	}
	r.log.Error("outbox row ends: its issue is out of the workflow and its read kept failing past its bound",
		"row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts+1, "queued_at", row.CreatedAt, "bound", bound, "error", kept)
	return true
}

// finishLeased deletes row where this run's lease still holds it, and answers ErrOutboxLeaseLost
// where it no longer does (FinishLeasedOutbox), after the test seam failFinish, as finish runs it.
func (r *outbox) finishLeased(ctx context.Context, row record.OutboxRow) error {
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

// deferral is the GitHub rate limit a row of kind would meet at now, if one stands (standingLimit),
// read under limitsMu: the lanes run rows on many goroutines, and a limit one row met holds every
// row of the kinds that spend its budget, whichever lane runs them.
func (r *outbox) deferral(kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	return standingLimit(r.limits, kind, now)
}

// noteLimit records the GitHub rate limit err carries, when it does, under the budget it exhausted:
// the latest deadline for a budget wins.
func (r *outbox) noteLimit(row record.OutboxRow, err error) {
	after, budget := githubrest.RetryAfter(err)
	if after <= 0 {
		return
	}
	until := r.now().UTC().Add(after)
	r.limitsMu.Lock()
	defer r.limitsMu.Unlock()
	if r.limits == nil {
		r.limits = map[githubrest.Budget]rateLimit{}
	}
	if held, ok := r.limits[budget]; !ok || until.After(held.until) {
		r.limits[budget] = rateLimit{row: row.ID, err: err, until: until}
	}
}

// finish deletes row under its lease, after the role notice the listener took for it whose record
// did not commit (recordOwedNotice), so a row is never deleted before its notice is recorded; that
// write comes after the decisions and logical key the delete takes first (lockOwedNotice). An
// owner-step row's finish also ends its notice, in the same transaction and only where the delete
// removed the row (finishOwnerStep). A role message's finish also makes the next role message to
// its role due (expediteNextRoleMessage). A lease no longer held finishes nothing and returns no
// error, for an owner-step as for every other row (FinishOutbox).
func (r *outbox) finish(ctx context.Context, row record.OutboxRow) error {
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	step := ownerStepOfRow(row)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockOwedNotice(ctx, tx, row, true); err != nil {
			return err
		}
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if step != nil {
			err := r.finishOwnerStep(ctx, tx, row, *step)
			if errors.Is(err, record.ErrOutboxLeaseLost) {
				return nil
			}
			return err
		}
		if err := r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		return r.expediteNextRoleMessage(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	return nil
}

// expediteNextRoleMessage makes due now, in tx, the oldest role message to the role of row, a role
// message that finishes, that the outbox still holds for row's issue (record.Store
// .OldestRoleMessage): it waited on row (OlderRoleMessageQueued) on a backoff of its own, so
// without this a chain of held role messages would drain one backoff at a time once its role
// holds its topic. The expedite wakes the row's lane as it commits (projectRecords
// .ExpediteOutbox). Any other row, and a conflict notice, which is not ordered with the others,
// make none due.
func (r *outbox) expediteNextRoleMessage(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind != record.OutboxKindRoleMessage {
		return nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	message, ok := payload.(record.RoleMessage)
	if !ok || message.Conflict != nil {
		return nil
	}
	next, found, err := r.records.OldestRoleMessage(ctx, tx, row.Issue, message.Role, row.ID)
	if err != nil || !found {
		return err
	}
	_, err = r.records.ExpediteOutbox(ctx, tx, next, r.now().UTC())
	return err
}

// messageRefusedLine is the one line, at Error, that finishRefused writes once it has finished a
// row of a kind that publishes to one role whose message the listener refused for the message
// itself (messageRefused).
const messageRefusedLine = "outbox row's message refused by the listener and dropped; no retry of the same message is taken, since the listener refuses it however often it is sent"

// finishRefused finishes a row whose failure no retry repairs (permanentRefusal), its follow-up in
// the same transaction and only while the row's lease still holds (endRefused, FinishLeasedOutbox),
// so a worker whose lease expired commits nothing beside the one that holds the row now.
//
// A row of a kind that publishes a message to one role (record.OutboxKind.WaitsForRole) whose
// message the listener refused for the message itself (messageRefused) is read first, and its
// finish tells nobody: the listener answers the same message the same way however often it is
// sent, so the daemon built a message that no session of the role will ever be handed, which
// neither the role nor the issue's architect can repair. No notice is queued and no message goes
// on the issue, not the one an undelivered hook prompt writes either. The one write beside the
// delete is the end of a notice of a pod no path can read on the store's record of that read
// (noReaderRefusalEnd), since the outbox deletes the row and that record is the one word of how
// the notice ended that stays; so only an architect's or a controller's notice has its payload
// decoded here. The one line, at Error once the finish commits, is what says the message is lost:
// it names the row, its kind, its issue, its attempts and the refusal. An architect's notice for an
// owner step still ends its notice beside the delete (finishOwnerStep), as every end of such a row
// does.
//
// A row of such a kind whose run met any other final answer carries it as a roleRefusalEnd, and
// the answer's one line is logged once the finish commits: a notice ends as the local end of its
// telling (endNotice), with its end on the record of a read of a pod no path can read
// (noReaderRefusalEnd); a role message makes the next one to its role due
// (expediteNextRoleMessage); a controller notice writes its end on that record; a hook prompt ends
// as every undelivered hook prompt does, below, its line logged beside that end's; and every other
// kind writes nothing beside the delete (endRoleRefusal).
//
// A status row Dispatch refused finishes so it no longer holds its issue's later writes back. Its
// reason and its status are two writes, and the one the issue's lifecycle stands on is the
// status, so a reason Dispatch refuses for good no longer costs the issue its status: the
// executor writes the status after that refusal and carries the refusal back with the writes
// that stand (statusWriteFailure), and the row only reaches this finish once the status stands
// or Dispatch refused the status itself. Dispatch merely failing the status write is no refusal,
// so the row retries on its own backoff and nothing here runs. The architect is told what
// Dispatch refused and which of the two writes stand (the kind's own refused rule), since
// nothing else would say that the reason is on no issue, or that Dispatch and the daemon's own
// record hold different statuses from here on. A hand-over's row drops its fence instead: the
// write that would hand the child to Legion never lands, so no admission consumes the fence, and
// one left behind would keep naming the child's own tree as its Sandbox's home
// (store.IssueSandboxHome) for good. The child stays where it is until a person labels it, which
// admits it as an orphan. A message row Dispatch refused tells the architect that owns the issue
// (noticeArchitect) what was not posted and Dispatch's own refusal (messagePostRefused), since
// nothing else would: the message is the daemon's only word on the issue for what it carries. A
// hook prompt that ends undelivered (keptRoleMessageEnded) is named in the message on the issue
// for its role's undelivered prompts, one held for an hour from the first of them
// (tellHookPromptUndelivered), since their words reach no session otherwise. An issue's branch row
// GitHub refused for good records the refusal as its issue's refusal of its generation
// (record.Store.RefuseBranch), which the state names, and tells the owning architect
// (branchRefusedNotice) only where that record is new: a second refused row of the generation, and
// one run again after a restart, tell nobody. A controller notice of an alert kind that the
// project's alert route with no topic could deliver to no person (alertline.ErrNoTopic) tells
// nobody and writes a line at ERROR, since the controller hears no alert. An outage write Dispatch
// refused for good tells nobody and writes a line at ERROR that names the refusal, since nothing
// else says the project's outage issue lacks that join or end.
// Each of those rows is written in the finish's own transaction, which owns the commit hook
// that write registers (projectRecords, pg.OnCommit), so the notice's lane is woken as the
// finish commits and the notice is published without a sweep. A hand-over's finish settles as a
// fact's does (settling), since the fence it drops is an input of the end of a merge's run. A
// no-reader notice's end takes the barrier (store.EndNoReaderNoticeTx), so its finish runs under
// the runner, exclusive. Other refused finishes use store.Transact without settling runs. An owner
// step's notice ends in that transaction too (finishOwnerStep). Each line says the refusal as the
// row and the notice keep it (storetext.FarSideError); settle logged it whole.
func (r *outbox) finishRefused(ctx context.Context, row record.OutboxRow, cause error) error {
	kept := storetext.FarSideError(cause.Error())
	if messageRefused(row.Kind, cause) {
		// Nobody is told, and the line is what says the message is lost. It is at Error, since the
		// daemon built a message the listener will never take.
		noReader, err := r.noReaderRefusalEnd(row, refusedNoReaderOutcome+kept)
		if err != nil {
			return err
		}
		told := func() {
			r.log.Error(messageRefusedLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "attempts", row.Attempts, "error", kept)
		}
		if row.Kind == record.OutboxKindNotice {
			// A notice is one telling of its logical notice, which a later report of the same
			// publish could otherwise hold again: its end, the record and the finish commit together
			// as the local end of that telling (endNotice), with no hand-over of what it claims.
			if err := r.endNotice(ctx, row, false, noReader, told); err != nil {
				return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
			}
			return nil
		}
		if noReader != nil {
			return r.endRefusedNoReader(ctx, row, noReader, told)
		}
		var follow func(context.Context, pgx.Tx) error
		if row.Kind == record.OutboxKindRoleMessage {
			// A role message the listener refused is finished, so the next one to its role runs
			// at once (expediteNextRoleMessage). noReaderRefusalEnd writes nothing for a role
			// message.
			follow = func(ctx context.Context, tx pgx.Tx) error { return r.expediteNextRoleMessage(ctx, tx, row) }
		}
		return r.endRefused(ctx, row, follow, told, false)
	}
	var end *roleRefusalEnd
	if errors.As(cause, &end) && row.Kind != record.OutboxKindHookPrompt {
		return r.endRoleRefusal(ctx, row, end)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	// follow is what the transaction does beside the finish, handed the transaction's ctx, and told
	// the line logged once it commits, as its hook. dropsFence is whether follow deletes a
	// hand-over's fence.
	var follow func(context.Context, pgx.Tx) error
	var told func()
	var dropsFence bool
	switch value := payload.(type) {
	case record.StatusWrite:
		refusal, _ := dispatch.PermanentRefusal(cause)
		r.log.Error("outbox status write refused by Dispatch and dropped; the issue's later writes go on",
			"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		rule, err := ruleFor(value.Kind)
		if err != nil {
			return fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
		follow, told, dropsFence = rule.refused(r, row, value, cause)
	case record.MessagePost:
		notice, err := record.NewOutboxRow(row.Issue, messagePostRefused(row.Issue, value, cause), r.now().UTC())
		if err != nil {
			return err
		}
		follow = func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, notice) }
		told = func() {
			r.log.Error("outbox Dispatch message refused and dropped; its architect is told", "row", row.ID, "issue", row.Issue, "error", kept)
		}
	case record.ClaimRelease:
		// Nobody is told: the claim stands where it was, which is the state the daemon would
		// have left behind had the row never run. The line is what says the row ended, since
		// without it a 404 — an issue Dispatch no longer has — would end it in silence. The
		// issue's record says why the claim stands (refused), so a role reading it learns that
		// without the log; it names the holder whose release Dispatch refused
		// (claimReleaseFailure), and none for a read Dispatch refused, which named none.
		refusal, _ := dispatch.PermanentRefusal(cause)
		holder := ""
		var failure *claimReleaseFailure
		if errors.As(cause, &failure) {
			holder = failure.holder
		}
		follow = func(ctx context.Context, tx pgx.Tx) error {
			return r.recordClaimLeft(ctx, tx, row.Issue, holder, record.ClaimLeftRefused)
		}
		told = func() {
			r.log.Warn("outbox claim release refused by Dispatch and dropped", "row", row.ID, "issue", row.Issue,
				"status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.DesignGatesPublish:
		// Nobody is told: the one refusal that ends this row is an issue Dispatch does not know
		// (permanentRefusal, ISSUE_NOT_FOUND), and no architect of such an issue is there to
		// hear it. The line is what says this run ended, since without it the end would be
		// silent, and it names what Dispatch is left holding: whatever set it last took for
		// that issue, which its write advice goes on reading. A newer set a gate change queued
		// while this run held the row is not ended with it: the finish frees the row for that set
		// (record's finishLease) rather than deleting it.
		refusal, _ := dispatch.PermanentRefusal(cause)
		told = func() {
			r.log.Warn("outbox design-gates publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took, and a gate change queued during the run runs the row again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.RoleHoldersPublish:
		// Nobody is told, and the line is what says the run ended. Two refusals end it
		// (permanentRefusal): an issue Dispatch does not know, a WARN, since nothing of this
		// daemon is wrong; and a 400 that refuses the set, an ERROR, since this daemon read a set
		// from its own claims that Dispatch will never take. The issue's next ready, end or other
		// change of a claim queues a fresh publication of the set (roleHoldersChanged, the
		// store's putClaim); one that came while this run held the row is not ended with it, since
		// the finish frees the row for that change (record's finishLease) rather than deleting it.
		// permanentRefusal ended the run only on a coded *dispatch.Error, so refusal is set.
		var refusal *dispatch.Error
		errors.As(cause, &refusal)
		log := r.log.Warn
		if refusal.Status == http.StatusBadRequest {
			log = r.log.Error
		}
		told = func() {
			log("outbox role-holders publish refused by Dispatch and its run ended; the set Dispatch holds for the issue is the last one it took; a change of a claim on the issue queued during the run runs the row again, and the next ready or end of one queues it again",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	case record.StateChange, record.StateAdmission, record.StateBoot:
		// Nobody is told, and the line is what says the event is lost. The row is finished so it
		// no longer holds the project's later state events behind it, and any row that rode beside
		// it in the refused message goes out as the next one, whose first sequence is one above
		// this row's. Dispatch finds the gap the row leaves, and the row's events reach Dispatch at
		// its next whole read of the project. Dispatch makes that read at the gap, or, when its
		// last read of the project is less than a minute old, when that minute ends: the message
		// that found the gap goes back to the stream with a delay of the time left, and its
		// redelivery makes the read (ReadRetryAfter in packages/envoy's legion intake).
		told = func() {
			r.log.Error("outbox state event refused by the listener and dropped; its events reach Dispatch at the next whole read of the project",
				"row", row.ID, "project", row.Issue, "seq", row.StateSeq, "kind", row.Kind, "error", cause)
		}
	case record.WorkerEvent:
		// Nobody is told, and the line is what says the events are lost. The row is finished so it
		// no longer holds the project's later worker events behind it (record's outboxInOrder).
		told = func() {
			r.log.Error("outbox worker event refused by the listener and dropped",
				"row", row.ID, "project", row.Issue, "kind", row.Kind, "error", cause)
		}
	case record.StepRecord:
		// Nobody is told: no architect can change an issue Dispatch does not have, a body it will
		// never take, a writer its route refuses or an id of another issue, and the work the
		// record is of went on without it. The record line stands for two refusals. Where
		// Dispatch refused the record's own write, the line is what says the record is not in
		// Dispatch, since nothing else would. Where it refused the variant's write after it took
		// the record (publishStepExperiment), the record stays in Dispatch with no variant. The
		// line's error tells the two apart: only the variant's names "write the variant of the
		// step record". Where it refused the record's commits after it took the record, and took
		// the experiment and the variant where the record names them (stepCommitsRefused), the
		// line is the commits' own (stepCommitsDropped), since the record is in Dispatch.
		var commits *stepCommitsRefused
		if errors.As(cause, &commits) {
			told = r.stepCommitsDropped(row, value.ID, cause)
		} else {
			told = r.recordDropped(row, "step", value.ID, cause)
		}
	case record.PlanRecord:
		// Nobody is told, for the step record's reasons: the plan is history of a run that went
		// on without it, and the line is what says Dispatch does not hold it.
		told = r.recordDropped(row, "plan", value.ID, cause)
	case record.AttestationRecord:
		key := fmt.Sprintf("%d/%s/%s/%d", value.Generation, value.Task, value.Attester, value.Place)
		// With no step record, there is no *dispatch.Error for the shared log helper to read.
		if errors.Is(cause, errAttestationNoStep) {
			told = func() {
				r.log.Warn("outbox attestation record names no step record and is dropped; Dispatch does not hold the attestation",
					"row", row.ID, "issue", row.Issue, "attestation", key, "error", kept)
			}
		} else {
			told = r.recordDropped(row, "attestation", key, cause)
		}
	case record.HookPrompt:
		// The issue is told, since the prompt's words reach nobody otherwise, in one message for
		// each role and each hour (tellHookPromptUndelivered): the first prompt of the role that
		// ends undelivered writes a message held to the end of hookPromptMessageWindow, and every
		// later one of that role on the issue that ends before then is added to it, so a role that
		// is not coming posts one message an hour rather than one per prompt. The prompt that
		// opens the message also tells the issue's architect, once a message. The message row and
		// the notice are written in the finish's own transaction, so the prompt ends and the
		// message names it together, or neither.
		// The listener's refusal of the message itself was read first (messageRefused), so the
		// hook prompt here ended on a *keptRoleMessageUndelivered, and undelivered is set. One that
		// met another final answer carries it there (roleRefusalEnd), and its line is logged with
		// this end's.
		var undelivered *keptRoleMessageUndelivered
		errors.As(cause, &undelivered)
		var posts time.Time
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			posts, err = r.tellHookPromptUndelivered(ctx, tx, row.Issue, value, undelivered.why)
			return err
		}
		warn := func() {
			r.log.Warn("outbox hook prompt finished undelivered; the issue's message names it", "row", row.ID, "issue", row.Issue,
				"hook", value.Hook, "role", value.Role, "message_posts_at", posts, "error", kept)
		}
		told = warn
		if end != nil {
			if r.failFinish != nil {
				if err := r.failFinish(row); err != nil {
					return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
				}
			}
			told = func() {
				end.told()
				warn()
			}
		}
	case record.IssueBranch:
		kind, _ := ghbranch.PermanentRefusal(cause)
		refusal := record.BranchRefusal{Issue: row.Issue, Generation: value.Generation, Row: row.ID, Write: record.BranchWriteCreate,
			Kind: string(kind), Reason: kept, RefusedAt: r.now().UTC()}
		if value.From != nil {
			refusal.Write = record.BranchWriteMove
		}
		var first bool
		follow = func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if first, err = r.records.RefuseBranch(ctx, tx, refusal); err != nil || !first {
				return err
			}
			notice, err := record.NewOutboxRow(row.Issue, branchRefusedNotice(refusal), r.now().UTC())
			if err != nil {
				return err
			}
			return r.records.Enqueue(ctx, tx, notice)
		}
		told = func() {
			r.log.Error("outbox issue branch refused for good and dropped, and its architect is told once a generation",
				"row", row.ID, "issue", row.Issue, "write", refusal.Write, "refusal", refusal.Kind, "told", first, "error", kept)
		}
	case record.ControllerNotice:
		// Nobody is told: the one failure that ends this row is an alert whose route has no topic
		// (permanentRefusal, alertline.ErrNoTopic), which reaches no
		// person and never the controller. The route wrote the alert line, with the whole text,
		// and its own line at ERROR; this line says the row ended undelivered.
		told = func() {
			r.log.Error("outbox alert finished undelivered: the daemon's alert route has no topic, and the controller is told no alert",
				"row", row.ID, "issue", row.Issue, "kind", value.Kind, "variable", alertline.TopicVariable, "error", kept)
		}
	case record.CoreOutage:
		// Nobody is told: Dispatch refused the daemon's own write, a body it will never take or an
		// effect's key sent with another body, which no architect can repair. permanentRefusal
		// ended the row only on dispatch.PermanentRefusal, so refusal is set.
		refusal, _ := dispatch.PermanentRefusal(cause)
		told = func() {
			r.log.Error("outbox outage write refused by Dispatch for good and dropped; the project's outage issue lacks it",
				"row", row.ID, "issue", row.Issue, "project", value.Project, "action", value.Action, "item", value.Item,
				"effect", value.Effect, "status", refusal.Status, "code", refusal.Code, "error", kept)
		}
	}
	return r.endRefused(ctx, row, follow, told, dropsFence)
}

// endRefused is finishRefused's transaction, the one finish of a refused row: follow, where set,
// then the row's finish (finishRefusedRow). It uses settling where dropsFence says follow deletes a
// hand-over's fence, and store.Transact in its caller's connection class otherwise: no follow it
// is handed takes the barrier. A row whose end takes the barrier finishes through
// endRefusedNoReader instead.
func (r *outbox) endRefused(ctx context.Context, row record.OutboxRow, follow func(context.Context, pgx.Tx) error, told func(), dropsFence bool) error {
	finish := func(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
		return store.Transact(ctx, r.pool, write)
	}
	if dropsFence {
		finish = r.settling
	}
	if err := finish(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if follow != nil {
			if err := follow(ctx, tx); err != nil {
				return err
			}
		}
		return r.finishRefusedRow(ctx, tx, row, told)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	return nil
}

// endRoleRefusal is finishRefused's finish of a row that publishes to one role, but a hook
// prompt, on the final answer its run carried (end): end's line is logged once the finish
// commits. A notice ends as the local end of its telling, its record of a read of a pod no path
// can read written in the same transaction (endNotice, which runs failFinish itself); a controller
// notice of such a pod writes its end on that record through endRefusedNoReader, since that write
// takes the project barrier; every other kind ends through endRefused, a role message making the
// next one to its role due.
func (r *outbox) endRoleRefusal(ctx context.Context, row record.OutboxRow, end *roleRefusalEnd) error {
	if row.Kind == record.OutboxKindNotice {
		noReader, err := r.noReaderRefusalEnd(row, end.outcome)
		if err != nil {
			return err
		}
		if err := r.endNotice(ctx, row, false, noReader, end.told); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
		return nil
	}
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	var follow func(context.Context, pgx.Tx) error
	switch row.Kind {
	case record.OutboxKindRoleMessage:
		follow = func(ctx context.Context, tx pgx.Tx) error { return r.expediteNextRoleMessage(ctx, tx, row) }
	case record.OutboxKindControllerNotice:
		noReader, err := r.noReaderRefusalEnd(row, end.outcome)
		if err != nil {
			return err
		}
		if noReader != nil {
			return r.endRefusedNoReader(ctx, row, noReader, end.told)
		}
	}
	return r.endRefused(ctx, row, follow, end.told, false)
}

// endRefusedNoReader is the finish of a refused notice of a pod no path can read: end writes how
// it ended on the store's record of that read (noReaderRefusalEnd), which takes the project barrier
// (store.EndNoReaderNoticeTx), so the finish runs under the runner, exclusive, with end and then
// the row's finish (finishRefusedRow) in its one transaction.
func (r *outbox) endRefusedNoReader(ctx context.Context, row record.OutboxRow, end func(context.Context, pgx.Tx) error, told func()) error {
	if err := store.TransactScoped(ctx, r.pool, "finish a refused no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := end(ctx, tx); err != nil {
			return err
		}
		return r.finishRefusedRow(ctx, tx, row, told)
	}); err != nil {
		return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
	}
	return nil
}

// finishRefusedRow is a refused row's finish in tx: the delete of row while its lease holds
// (FinishLeasedOutbox), or for an owner step's notice finishOwnerStep, which ends its notice beside
// the delete, as finish does; and told logged once tx commits (pg.OnCommit). Unlike finish, a lost
// lease is returned rather than ignored, so no terminal refusal line is logged for a row this
// worker did not remove.
func (r *outbox) finishRefusedRow(ctx context.Context, tx pgx.Tx, row record.OutboxRow, told func()) error {
	if err := r.recordOwedNotice(ctx, tx, row); err != nil {
		return err
	}
	if step := ownerStepOfRow(row); step != nil {
		if err := r.finishOwnerStep(ctx, tx, row, *step); err != nil {
			return err
		}
	} else if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return err
	}
	if told != nil {
		pg.OnCommit(ctx, told)
	}
	return nil
}

// recordDropped logs a permanent refusal of a record-lane write. The kind (step, plan or
// attestation) names the log field that carries its record ID or attestation key.
func (r *outbox) recordDropped(row record.OutboxRow, kind, id string, cause error) func() {
	return r.refusalDropped("outbox "+kind+" record refused by Dispatch and dropped", row, kind, id, cause)
}

// refusalDropped is the Warn line message that says Dispatch refused a write of the record lane
// for good and its row was finished. It names the row, the issue, the record ID or attestation
// key under idKey, and the status and code of the refusal. It reads Dispatch's own error, not
// dispatch.PermanentRefusal, which answers nothing for a 403 such as STEP_WRITER. recordRefused
// ends a row only on a *dispatch.Error, so the refusal is set.
func (r *outbox) refusalDropped(message string, row record.OutboxRow, idKey, id string, cause error) func() {
	var refusal *dispatch.Error
	errors.As(cause, &refusal)
	return func() {
		r.log.Warn(message, "row", row.ID, "issue", row.Issue,
			idKey, id, "status", refusal.Status, "code", refusal.Code, "error", cause)
	}
}

// messageRefusedPreview is how much of a refused message's first line its notice quotes: enough to
// know which message it was, short enough that the notice is one readable paragraph whatever the
// message was.
const messageRefusedPreview = 200

// messagePostRefused is the architect's notice of a Dispatch message the daemon could not post:
// Dispatch refused the body the way it would refuse every attempt (dispatch.PermanentRefusal), a
// block over its own bound among them, so the row is finished and the message is on no issue.
// Nothing else would tell anyone, since the message is the daemon's only word on the issue for
// what it carries. The reason names the issue, how long the message is, its first line (a READY
// packet opens with its own `READY #<n> at <sha>` line) and Dispatch's own refusal, bounded as a
// far side's error text is (storetext.FarSideError).
func messagePostRefused(issue string, payload record.MessagePost, cause error) record.Notice {
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Dispatch refused the message Legion was posting on %s, so it is on no issue and the daemon will not post it again. The message is %d characters and begins %q. Dispatch answered: %s",
			issue, utf8.RuneCountInString(payload.Body), refusedPreview(payload.Body), storetext.FarSideError(cause.Error()))}
}

// refusedPreview is the first line of a body a notice quotes, cut to messageRefusedPreview.
func refusedPreview(body string) string {
	first, _, _ := strings.Cut(body, "\n")
	if runes := []rune(first); len(runes) > messageRefusedPreview {
		return string(runes[:messageRefusedPreview]) + "…"
	}
	return first
}

// statusWrites is which of a status row's two writes — the reason posted beside the status, and
// the status itself — stand when the row's run ends. Only that run knows: nothing the finish can
// read afterwards holds it, since the reason is one message among the issue's and the status
// Dispatch holds says nothing about which write set it. The architect's notice asks something
// else of the architect in each outcome (statusWriteRefused), so a run that ends with a refusal
// carries both facts back on it (statusWriteFailure).
type statusWrites struct {
	// status is whether the status this row writes is the status Dispatch holds. A row whose
	// reason Dispatch refused for good writes the status all the same and counts it set, and so
	// does a run that finds the issue already at that status: either way no status write of this
	// row's is left to make.
	status bool
	// reason is whether the reason the row posts beside the status is on the issue. It is false
	// for a row that carries no reason, whose notice says nothing of one.
	reason bool
}

// statusWriteFailure is the failure that ended a status row's run, carried back by status()
// together with the writes that stand (statusWrites). permanentRefusal reads Dispatch's own
// refusal through it, so a refusal is finished as any permanent refusal is and anything else
// retries, both exactly as they would without the wrapper. A failure before either write — the
// issue read that opens the run — is returned as it is, and finishRefused reads it as a run
// whose writes both still stand to be made.
type statusWriteFailure struct {
	err   error
	wrote statusWrites
}

func (e *statusWriteFailure) Error() string { return e.err.Error() }

func (e *statusWriteFailure) Unwrap() error { return e.err }

// statusWriteRefused is the architect's notice of a status row Dispatch refused: what it refused,
// and which of the row's two writes stand (wrote, which finishRefused reads off the failure).
// Each outcome leaves the architect something else to do. A reason refused beside a status that
// is set leaves the daemon's only word on why the issue ended on no issue, so the notice says how
// long that reason was and how it began, and the architect posts what a person still needs
// itself. A status Dispatch refused leaves the issue at the status it had while the daemon's own
// record reads the one the row wrote, which only a person's move on the issue settles, and the
// reason beside it may be posted already, which nobody should post a second time.
func statusWriteRefused(issue string, payload record.StatusWrite, cause error, wrote statusWrites) record.Notice {
	told := fmt.Sprintf("Dispatch refused a write Legion was making on %s and the daemon will not make it again. Dispatch answered: %s.", issue, storetext.FarSideError(cause.Error()))
	if wrote.status {
		told += fmt.Sprintf(" The status %s was set on the issue all the same.", payload.Status)
	} else {
		told += fmt.Sprintf(" The status %s is not set, so the issue keeps the status it has while the daemon's own record reads %s: the two disagree, and settling that is yours — ask a person with `dispatch ask` to set the status on the issue.",
			payload.Status, payload.Status)
	}
	if payload.Reason != "" {
		if wrote.reason {
			told += " The reason the write posts beside the status is on the issue already, so no one need post it again."
		} else {
			told += fmt.Sprintf(" The reason the write posts beside the status is on no issue. It is %d characters and begins %q; post what a person still needs yourself.",
				utf8.RuneCountInString(payload.Reason), refusedPreview(payload.Reason))
		}
	}
	return record.Notice{Kind: "message-refused", Role: claim.RoleArchitect, Reason: told}
}

// statusRefusalTold is the architect's notice of a status row Dispatch refused for good, which
// every kind but the hand-over makes: the hand-over has a fence to drop and nothing to report,
// and each of the others leaves the architect to settle what the issue holds now
// (statusWriteRefused). Which of the row's two writes stand is known only to the run that made
// them, so the status executor carries that back on the failure it ends with
// (statusWriteFailure); a cause carrying none ended the run before either write — the issue read
// that opens it — and leaves both still to be made. The notice drops no fence, so its finish
// takes no fact lock (finishRefused).
func statusRefusalTold(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	var failure *statusWriteFailure
	var wrote statusWrites
	if errors.As(cause, &failure) {
		wrote = failure.wrote
	}
	notice, err := record.NewOutboxRow(row.Issue, statusWriteRefused(row.Issue, payload, cause, wrote), r.now().UTC())
	if err != nil {
		return func(context.Context, pgx.Tx) error { return err }, nil, false
	}
	follow := func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, notice) }
	told := func() {
		r.log.Error("outbox status write refused by Dispatch; its architect is told what the issue holds now",
			"row", row.ID, "issue", row.Issue, "status", payload.Status,
			"status_set", wrote.status, "reason_posted", wrote.reason, "error", storetext.FarSideError(cause.Error()))
	}
	return follow, told, false
}

// outboxRetryScheduler adds an error's timing constraints after the common retry policy.
type outboxRetryScheduler interface {
	scheduleRetry(time.Time, *record.OutboxRetry)
}

func scheduleOutboxRetry(cause error, now time.Time, retry *record.OutboxRetry) {
	var scheduler outboxRetryScheduler
	if errors.As(cause, &scheduler) {
		scheduler.scheduleRetry(now, retry)
	}
}

// retry returns row to the outbox, due again after its backoff (retryDelay), or after the short
// backoff (fault.Backoff) where cause is a close read that failed after another read answered
// (answeredMeanwhile), or after the wait GitHub asks for when cause carries GitHub's rate limit
// and asks for longer, or at the moment cause names when it is a wait that knows when it ends
// (wait.Until) and that moment is still ahead: a lingering tree's close waiting for a member's
// production check names the check's bound, and the row runs again then rather than climbing its
// backoff for days. A named moment already past is the backoff's.
func (r *outbox) retry(ctx context.Context, row record.OutboxRow, cause error) error {
	now := r.nowFor(row.Kind)
	delay := retryDelay(row.Kind, row.Attempts)
	if meanwhile := (answeredMeanwhile{}); errors.As(cause, &meanwhile) {
		delay = fault.Backoff(row.Attempts)
	}
	if after, _ := githubrest.RetryAfter(cause); after > delay {
		delay = after
	}
	retry := record.OutboxRetry{NextAt: now.Add(delay)}
	if at, ok := wait.UntilAt(cause); ok && at.After(now) {
		due := at.UTC()
		retry.NextAt = due
		retry.EvaluateAt = &due
		r.log.Debug("outbox row waits until", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "until", at)
	}
	scheduleOutboxRetry(cause, now, &retry)
	return r.retryAt(ctx, row, retry, cause)
}

// readAgainKinds are the kinds whose failed read backs off to an hour (workflow.ReadAgainMost)
// rather than fault.BackoffMost's 64 s: the read of an issue's checks, which costs Dispatch its
// GitHub listing of the issue's results, and the read of a linked pull request, a GitHub call of
// its own. Retried every 64 s, a route that fails for hours spends that budget about once a minute
// with nothing gained. Each still reads at once on an event that changes what it waits for: a waiting
// close read is made due (workflow's askCloseReadAt), and each ask of a link read queues a fresh
// row, which starts at one second.
var readAgainKinds = []record.OutboxKind{record.OutboxKindCloseRead, record.OutboxKindPullRequestLinkRead}

// retryDelay is how long after a failed attempt a row of kind runs again, attempts being the row's
// failed attempts before this one: fault.BackoffUpTo's climb to workflow.ReadAgainMost for a kind
// of readAgainKinds, and fault.Backoff for every other kind. A seed keeps fault.Backoff: it calls
// Dispatch alone, and a step waits on its read.
func retryDelay(kind record.OutboxKind, attempts int) time.Duration {
	if slices.Contains(readAgainKinds, kind) {
		return fault.BackoffUpTo(attempts, workflow.ReadAgainMost)
	}
	return fault.Backoff(attempts)
}

// retryAt returns row to the outbox, due again at nextAt, with cause as its last error. The row
// keeps cause's text as record.Store.RetryOutbox stores it (storetext.FarSideError). The whole
// text is logged where the failed attempt is settled (settle), not here: its callers besides
// settle's retry, runRow's deferrals of a row behind another row's GitHub rate limit and of a row
// the test hold holds, made no attempt, and the error a rate limit's deferral wraps is the limited
// row's own, which that row's settle logged. A cause that is a wait for the issue's pod
// (runtime.ErrAwaitsPodUpdate, roleWaitsForItsPod) hands the store now by the outbox's clock,
// which the row keeps as the moment its wait began; any other cause hands none, and the store
// clears the wait (record.Store.RetryOutbox).
func (r *outbox) retryAt(ctx context.Context, row record.OutboxRow, retry record.OutboxRetry, cause error) error {
	retry.LastError = cause.Error()
	if errors.Is(cause, runtime.ErrAwaitsPodUpdate) {
		retry.AwaitsPodAt = new(r.now().UTC())
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockOwedNotice(ctx, tx, row, false); err != nil {
			return err
		}
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, retry)
	}); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", row.ID, err)
	}
	return nil
}

// rateLimit is a GitHub rate limit a row met: the row, its error, and when the limit ends.
type rateLimit struct {
	row   int64
	err   error
	until time.Time
}

// githubBudgets is the GitHub budgets a row of each kind spends, as the implement App: its REST
// calls (an issue branch's create; a task branch's create, merges, comparisons and pull request;
// the read, comment and close of a task's pull request) spend REST core and secondary budgets.
// A kind not named here is never deferred for a limit another row met. MergeQueueRead and
// ConflictConfirm deliberately stay out: a deferral would spend a mergeStateLadderReads attempt
// without making a read. Their failed reads wait for the longer of the runtime's wait and
// GitHub's Retry-After, including a readBaseRules rate limit. A next change's branch move is
// GraphQL (ghbranch.Reset), and a limit fails its row, whose retry waits for Retry-After.
// MergeRead counts attempts in its own progress, so a deferral spends none and a later shared
// rate-limit deadline holds it.
// CloseRead uses its existing failed-read retry for merge snapshots and ancestry comparisons.
var githubBudgets = map[record.OutboxKind][]githubrest.Budget{
	record.OutboxKindIssueBranch:           {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindTaskBranch:            {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindTaskPullRequestsClose: {githubrest.BudgetCore, githubrest.BudgetSecondary},
	record.OutboxKindMergeRead:             {githubrest.BudgetCore, githubrest.BudgetSecondary},
}

// standingLimit is the limit in limits, among the budgets a row of kind spends, that still stands
// at now and ends last, and whether there is one: that row would meet a limit until then.
func standingLimit(limits map[githubrest.Budget]rateLimit, kind record.OutboxKind, now time.Time) (rateLimit, bool) {
	var latest rateLimit
	for _, budget := range githubBudgets[kind] {
		if limit, ok := limits[budget]; ok && limit.until.After(now) && limit.until.After(latest.until) {
			latest = limit
		}
	}
	return latest, !latest.until.IsZero()
}

// permanentRefusal is a row's failure no retry repairs, so the row is finished with its follow-up
// (finishRefused) rather than retried: a Dispatch status write, message post or outage write
// Dispatch refuses the same way every time (dispatch.PermanentRefusal) — a refused status would
// hold every later status of its issue behind it, and a refused post, a block over Dispatch's own
// bound among them, or a refused outage write, its effect's key sent with another body
// (KEY_REUSED) among them, would retry on its backoff for ever and tell nobody. The outage route's
// 503 OUTAGE_NOT_READY, an end before its join or a join while another item is open, is a 5xx,
// which that rule retries. A claim release is the shared Dispatch rule whole: its executor answers
// both of Dispatch's 409s as waits of its own before this is reached (claimHeldWait,
// claimContendedWait), and each wraps no *dispatch.Error on purpose, because this is computed
// before settle tests wait.ErrWaiting and a wait that let the refusal through here would be
// finished rather than retried. A 404, and every other coded 4xx, stay permanent and end the row.
// Step, plan and attestation records end on permanent route refusals (recordRefused), so a
// credential answer retries. A missing step record also ends an attestation row
// (errAttestationNoStep). The router's 404 for a route not yet supported by Dispatch never
// reaches this for a kind that waits for its route (waitsForTheRoute: a record, the role holders'
// or project controller's publication, an outage write). execute makes both NOT_FOUND for
// /api/v1 and NO_ROUTE for /api/v2 (both dispatch.NoRoute) a wait;
// the wait does not wrap the router error. For every other kind it is the coded 404 it says. An
// issue's branch row ends on GitHub's refusal of its create or its move that
// the same write meets again (ghbranch.PermanentRefusal), since it would otherwise retry for ever
// and tell nobody, while every start of its issue's roles waits behind it. A controller notice
// ends on an alert its route has no topic for (alertline.ErrNoTopic), which no retry delivers. A
// row of a kind that publishes a message to one role (record.OutboxKind.WaitsForRole) ends on the
// listener's refusal of that message itself (messageRefused), read before the kind's own rule,
// which a hook prompt's end still answers beside it (keptRoleMessageUndelivered): retried, such a
// row would meet the same refusal on every attempt for ever, and its finish runs none of its
// kind's follow-ups but a notice of a pod no path can read's end on the record of that read
// (finishRefused, noReaderRefusalEnd). Such a row also ends on every other final answer its run
// carries (roleRefusalEnd), whose finish runs the kind's follow-up (endRoleRefusal).
func permanentRefusal(row record.OutboxRow, err error) bool {
	var end *roleRefusalEnd
	if messageRefused(row.Kind, err) || (row.Kind.WaitsForRole() && errors.As(err, &end)) {
		return true
	}
	switch row.Kind {
	case record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage, record.OutboxKindClaimRelease, record.OutboxKindCoreOutage:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindIssueBranch:
		// Permanent where GitHub, or the deployment's rules, refused the write in a way a retry
		// meets again (ghbranch.PermanentRefusal).
		_, permanent := ghbranch.PermanentRefusal(err)
		return permanent
	case record.OutboxKindDesignGatesPublish:
		// Permanent on the route's own 404 ISSUE_NOT_FOUND alone: an issue Dispatch does not know
		// is one it will not know on the retry either, and nothing an operator does here would
		// land that set. dispatch.PermanentRefusal is deliberately not used, because it calls
		// every coded 4xx permanent, which would end every publication against a Dispatch older
		// than the route: that server's router answers the unknown path 404 under the code
		// NOT_FOUND, a coded refusal that is not this one. It, a 5xx and a transport failure all
		// end on their own, and the set is sent again when they do.
		var refusal *dispatch.Error
		return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
	case record.OutboxKindRoleHoldersPublish:
		// The design-gates rule, and a 400 that carries Dispatch's code besides: the route refuses
		// a set it will never store (INVALID_ROLE_HOLDER), and the set is read from the same claims
		// on the retry, so a retry would send it for as long as the issue lives. A 400 with no code
		// is from whatever stands in front of Dispatch, and it is retried as an outage.
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code == "" {
			return false
		}
		return refusal.Status == http.StatusBadRequest || (refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound)
	case record.OutboxKindStateChange, record.OutboxKindStateAdmission, record.OutboxKindStateBoot:
		// The stream's refusal of the message itself (notify.ErrStreamRefused: a sealed stream, a
		// message past its maxima) is answered the same way however often it is sent, as the
		// failure policy's permanent refusals are, and the state lane publishes in sequence order
		// (record.LaneState), so such a row would hold every later state event of the project
		// behind it for ever.
		var stream notify.ErrStreamRefused
		return fault.EnvoyStatePublishFailure(err).Class == fault.Permanent || errors.As(err, &stream)
	case record.OutboxKindWorkerEvent:
		// The stream's refusal, as for a state row: the worker lane publishes a project's rows in
		// their order (record's outboxInOrder), so such a row would hold every later worker event of
		// the project behind it for ever.
		var stream notify.ErrStreamRefused
		return fault.EnvoyWorkerPublishFailure(err).Class == fault.Permanent || errors.As(err, &stream)
	case record.OutboxKindStepRecord, record.OutboxKindPlanRecord:
		return recordRefused(err)
	case record.OutboxKindAttestationRecord:
		return errors.Is(err, errAttestationNoStep) || recordRefused(err)
	case record.OutboxKindHookPrompt:
		// A prompt whose role will not hold its topic in time (keptRoleMessageEnded): a retry
		// meets the same answer, and the finish posts the message on the issue that says so.
		var undelivered *keptRoleMessageUndelivered
		return errors.As(err, &undelivered)
	case record.OutboxKindControllerNotice:
		// An alert whose route has no topic (alertline.ErrNoTopic): a
		// retry meets the same route, which only a daemon started again with a topic changes, and
		// the row on its issue's board lane would hold every later status write and notice of the
		// issue, the controller's wakes among them, behind it for ever.
		return errors.Is(err, alertline.ErrNoTopic)
	default:
		return false
	}
}

// messageRefused is whether err, what the run of a row of kind ended in, is the Envoy listener's
// refusal of a message to one role (record.OutboxKind.WaitsForRole) for the message itself
// (notify.ErrMessageRefused): a 400 or a 413 carrying the listener's own error, a field or a topic
// it does not take, or a message larger than NATS takes whole. The listener refuses it before it
// stores anything and answers the same message the same way however often it is sent, so no
// holder, session or claim of the role can take it, and no retry changes the answer. The row ends
// at that run (permanentRefusal), with one ERROR line and no follow-up of its kind but a notice of
// a pod no path can read's end on the store's record of that read (finishRefused,
// noReaderRefusalEnd), whatever its executor's rule for its other failures. Every executor of those
// kinds returns the refusal wrapped in the run's error, which is where this reads it. A state row
// ends on the same refusal by its own rule (permanentRefusal), with a line of its own.
func messageRefused(kind record.OutboxKind, err error) bool {
	var refused notify.ErrMessageRefused
	return kind.WaitsForRole() && errors.As(err, &refused)
}

// execute runs one row, and is the one place each row's run passes, so the rule for a Dispatch
// that has no route for a write is here: its router's 404 (dispatch.NoRoute), which a Dispatch
// older than the route answers and so does the older build while a release rolls out, so no
// handler ran. For a kind whose route a Dispatch may not serve yet (waitsForTheRoute) that answer
// is a wait, not a failure, so the daemon and Dispatch deploy in either order: the row runs again
// on its backoff and is logged as a wait is (settle), INFO at its first run, DEBUG after, and WARN
// from waitWarnAttempts on, about two minutes after the first run, once a minute at the backoff's
// cap. The wait wraps nothing of Dispatch's refusal, as the claim release's waits do
// (claimHeldWait), so no reading of permanentRefusal can end the row on it. Every other answer,
// and that answer for every other kind, is decided as its executor and permanentRefusal decide it.
func (r *outbox) execute(ctx context.Context, row record.OutboxRow) error {
	err := r.run(ctx, row)
	if waitsForTheRoute(row.Kind) && dispatch.NoRoute(err) {
		return wait.Errorf("outbox row %d (%s) of %s waits for a Dispatch that serves the route: %v", row.ID, row.Kind, row.Issue, err)
	}
	return err
}

// waitsForTheRoute reports which kinds treat a router's 404 as a wait during rollout.
func waitsForTheRoute(kind record.OutboxKind) bool {
	return record.LaneOf(kind) == record.LaneRecord ||
		kind == record.OutboxKindRoleHoldersPublish || kind == record.OutboxKindProjectControllerPublish ||
		kind == record.OutboxKindCoreOutage
}

// coreOutage carries a composed-core outage obligation to the project's one outage issue through
// Dispatch's dedicated route, under the key of the effect that raised it, so a retry replays or
// recovers Dispatch's first answer and never opens a second issue; a join that comes after its
// item ended is answered ended and posts nothing. Dispatch's 503 OUTAGE_NOT_READY (an end before
// its join, a second item while one is open), a credential answer, 403 ISSUE_CREATE_SCOPE_REQUIRED
// (an outage issue the deployment has not granted the project, whose key Dispatch releases) and
// an outage are retried. The router's 404 of a Dispatch older than the route (waitsForTheRoute)
// is a wait. A refusal Dispatch makes for good, KEY_REUSED among them, ends the row with a line
// that names it (permanentRefusal, finishRefused).
func (r *outbox) coreOutage(ctx context.Context, outage record.CoreOutage) error {
	if outage.Action == "end" {
		return r.dispatch.OutageEnd(ctx, outage.Project, outage.Item, outage.Effect)
	}
	_, err := r.dispatch.OutageJoin(ctx, dispatch.OutageJoin{
		Project: outage.Project, Item: outage.Item, Effect: outage.Effect,
		Kind: outage.Obligation.Kind, Subject: outage.Obligation.Subject, Episode: outage.Obligation.Episode,
		LastError: outage.LastError,
	})
	return err
}

// run is the executor of row's kind.
func (r *outbox) run(ctx context.Context, row record.OutboxRow) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	switch value := payload.(type) {
	case record.StatusWrite:
		return r.status(ctx, row, value)
	case record.MessagePost:
		return r.message(ctx, row, value)
	case record.ClaimRelease:
		return r.releaseClaim(ctx, row, value)
	case record.Notice:
		return r.notice(ctx, row, value)
	case record.ControllerNotice:
		return r.controllerNotice(ctx, row, value)
	case record.CoreOutage:
		return r.coreOutage(ctx, value)
	case record.CorePoint:
		return r.corePoint(ctx, row.Issue, value)
	case record.SuperviseRequest:
		if err := r.supervise(ctx, row, value); err != nil {
			return err
		}
		// Whatever the row made of itself — a task delivered, an earlier generation, a phase left,
		// a lingering tree — the decisions it named are settled here (settleKept), reading from the
		// claim what became of the task: the run itself is over, and what it did is on the claim.
		return r.settleKept(ctx, row, value, false)
	case record.GateSeed:
		return r.seedGate(ctx, row, value)
	case record.PendingBasisSeed:
		return r.seedPendingBasis(ctx, row, value)
	case record.ReparentSeed:
		return r.seedReparent(ctx, row, value)
	case record.LingerClose:
		return r.linger(ctx, row, value)
	case record.IssueSuspend:
		return r.suspendIssue(ctx, row, value)
	case record.IssueWorkspaceCheck:
		return r.checkIssueWorkspace(ctx, row, value)
	case record.IssueRelease:
		return r.releaseIssue(ctx, row, value)
	case record.WorkspaceRemove:
		return r.removeWorkspace(ctx, row, value)
	case record.TaskCopyRemove:
		return r.removeTaskCopy(ctx, row, value)
	case record.RoleMessage:
		return r.roleMessage(ctx, row, value)
	case record.GatedStepsPublish:
		return r.publishGatedSteps(ctx, value)
	case record.ProjectControllerPublish:
		return r.publishProjectController(ctx, row.Issue)
	case record.DesignGatesPublish:
		return r.publishDesignGates(ctx, value)
	case record.RoleHoldersPublish:
		return r.publishRoleHolders(ctx, value)
	case record.StepRecord:
		// A step record carrying a rating is the rating a retro gave the plan, which Dispatch
		// takes on the record's rating route alone (publishStepRating). One naming a commit sends
		// its commits after that write, on the record's commits route alone (publishStepCommits),
		// and one naming the experiment and the variant of its issue sends them after those, on
		// the record's experiment route alone (publishStepExperiment), so a Dispatch older than
		// either route takes the record, and the row waits at the write of the route it lacks,
		// with what comes after it. A refusal of the commits for good costs the record neither its
		// experiment nor its variant: the pair is sent all the same, and the refusal goes back
		// after it (stepCommitsRefused), so the row ends with the line that says Dispatch holds
		// the record without its commits. Any other failure of the commits goes back as it is, and
		// the row retries on its backoff with the pair still to send.
		publish := r.publishStepRecord
		if value.PlanRating != nil {
			publish = r.publishStepRating
		}
		if err := publish(ctx, row, value); err != nil {
			return err
		}
		var refused error
		if commits, named := stepCommitsOf(value); named {
			if err := r.publishStepCommits(ctx, row, value, commits); err != nil {
				if !recordRefused(err) {
					return err
				}
				refused = err
			}
		}
		if value.StepExperiment != nil {
			if err := r.publishStepExperiment(ctx, row, value); err != nil {
				if refused != nil {
					return fmt.Errorf("%w; Dispatch refused the record's commits for good before it: %v", err, refused)
				}
				return err
			}
		}
		if refused != nil {
			return &stepCommitsRefused{err: refused}
		}
		return nil
	case record.PlanRecord:
		return r.publishPlanRecord(ctx, row, value)
	case record.AttestationRecord:
		return r.publishAttestationRecord(ctx, row, value)
	case record.IssueBranch:
		return r.issueBranch(ctx, row, value)
	case record.TaskBranch:
		return r.taskBranch(ctx, row, value)
	case record.TaskPullRequestsClose:
		return r.closeTaskPullRequests(ctx, row, value)
	case record.CheckWakeDue:
		return r.checkWake(ctx, row, value)
	case record.CheckLook:
		return r.checkLook(ctx, row, value)
	case record.CheckBound:
		return r.checkBound(ctx, row, value)
	case record.WaitDue:
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", "wait-due:"+value.ID,
			intake.WaitDue{Issue: row.Issue, ID: value.ID}, r.handlers...)
		return err
	case record.RetroBound:
		return r.retroBound(ctx, row, value)
	case record.PhaseEnded:
		return r.phaseEnded(ctx, row, value)
	case record.HookPrompt:
		return r.hookPrompt(ctx, row, value)
	case record.CapPrompt:
		return r.capPrompt(ctx, row, value)
	case record.UpdateAsk:
		return r.updateAsk(ctx, row, value)
	case record.MergeQueueRead:
		return r.mergeQueueRead(ctx, row, value)
	case record.MergeQueueRemoval:
		return r.mergeQueueRemoval(ctx, row, value)
	case record.DesignNewsReconcile:
		return r.designChanges(ctx, row)
	case record.ConflictConfirm:
		return r.conflictConfirm(ctx, row, value)
	case record.MergeForwardMessage:
		return r.mergeForwardMessage(ctx, row, value)
	case record.PullRequestLinkRead:
		return r.pullRequestLinkRead(ctx, row, value)
	case record.PullRequestBranchRead:
		return r.pullRequestBranchRead(ctx, row, value)
	case record.StackedCarryRead:
		return r.stackedCarryRead(ctx, row, value)
	case record.CloseRead:
		return r.closeRead(ctx, row)
	case record.CloseWaitPublish:
		return r.closeWaitPublish(ctx, row, value)
	case record.MergeRead:
		return r.mergeRead(ctx, row, value)
	case record.ForwardMergeRead:
		return r.forwardMergeRead(ctx, row, value)
	case record.StateChange, record.StateAdmission, record.StateBoot:
		return r.stateEvents(ctx, row, payload)
	case record.WorkerEvent:
		if r.notices == nil {
			return errors.New("worker event executor has no Envoy publisher")
		}
		_, err := r.notices.Publish(ctx, notify.WorkerTopic(r.project), value.Project+" worker event", value, record.OutboxPublishKey(row.ID, row.CreatedAt))
		return err
	case record.GatewayClass:
		return r.gatewayClass(ctx, row, value)
	default:
		return fmt.Errorf("outbox row %d: no executor for %T", row.ID, payload)
	}
}

// gatewayClassPace is how long after a write of the gateway-class mark that Kubernetes refused,
// or whose answer was lost, the row that writes it again is due: a fixed pace, whatever the number
// of tries before it, never the outbox's backoff (fault.Backoff), whose climb to 64 seconds
// would hold a mark past the 30 seconds within which it follows its record once the refusal ends.
const gatewayClassPace = 5 * time.Second

// gatewayClass runs one write of its target's mark through the runtime (marks), which reads the
// Sandbox and the class its target wants and logs the attempt itself. The run acts on the answer
// in the transaction that finishes the row (finishGatewayClass): written, nothing to write and
// gone finish it; a target naming no uid queues a follow-up pinned to the uid the write read,
// due at once; and a refusal, or an answer lost, queues a follow-up naming that uid, due
// gatewayClassPace later. Enqueue merges a follow-up into any unfinished row of the same payload
// at the earlier due time, so repeated triggers do not start separate retry chains.
// A runtime that writes no mark (marks nil: tmux) finishes the row with no act. A read of the
// Sandbox that Kubernetes refused or whose answer was lost answers refused (WriteGatewayClass), and
// so does a write whose own bound ended it, in a patch's retry or in a store call (markRowEnded), so
// its follow-up keeps the pace too; a write that failed otherwise, a read of the record or a raise
// of its counter, is the row's error, which settle retries on the outbox's backoff.
func (r *outbox) gatewayClass(ctx context.Context, row record.OutboxRow, payload record.GatewayClass) error {
	if r.marks == nil {
		r.finishGatewayClass(ctx, row, nil)
		return nil
	}
	target := runtime.GatewayClassTarget(payload)
	write, err := r.marks.WriteGatewayClass(ctx, target)
	if err != nil {
		return fmt.Errorf("outbox row %d: write the gateway-class mark of %+v: %w", row.ID, target, err)
	}
	due := r.now().UTC()
	switch write.Outcome {
	case runtime.GatewayClassWritten, runtime.GatewayClassNothingToWrite, runtime.GatewayClassGone:
		r.finishGatewayClass(ctx, row, nil)
		return nil
	case runtime.GatewayClassUnpinned:
	case runtime.GatewayClassRefused:
		due = due.Add(gatewayClassPace)
	default:
		return fmt.Errorf("outbox row %d: the gateway-class write of %+v answered %s, which no run acts on", row.ID, target, write.Outcome)
	}
	target.SandboxUID = write.SandboxUID
	following, err := gatewayClassRow(r.dispatchProject, target, due)
	if err != nil {
		return fmt.Errorf("outbox row %d: the next gateway-class row of %+v: %w", row.ID, target, err)
	}
	r.finishGatewayClass(ctx, row, &following)
	return nil
}

// finishGatewayClass finishes row under its lease and queues following, where the write's answer
// asks for one, in the same transaction. A row queued again during its run is freed rather than
// deleted by FinishLeasedOutbox: Enqueue then merges following into that freed row at the earlier
// due time. Otherwise the finish deletes row and following inserts or merges with another
// unfinished row of its payload. The outbox's records (projectRecords) wake following's lane
// when the transaction commits.
// The write ran, so the finish uses its own context after the daemon's stop ends ctx
// (settleContext), and a bound of its own while the daemon runs, so a statement or a commit that
// blocks never holds the lane's worker for the issue, which a later change of the same target
// waits on. The finish is bounded by gatewayClassFinishBudget, and each of its tries by
// gatewayClassFinishTry where it tries more than once; the store lets a commit wait for its reply
// up to a second past its context's end and read a lost reply's outcome for one more (pg's
// commitReplyBound and outcomeReadBound), so a finish ends within the budget and those two
// seconds, six in all. A
// finish that must queue following, the pinned row of a target that named no uid or the paced row
// of a refused write, tries again on a fresh transaction after a try that failed, up to
// gatewayClassFinishTries times in all, gatewayClassFinishPause apart, while the budget lasts:
// until it commits, no row can write the mark, so a failed finish there would hold the mark behind
// the row's lease, past the 30 seconds within which it follows its record. A try whose commit's
// answer was lost may have committed: the next try then finds the lease gone (ErrOutboxLeaseLost)
// and stops, so the follow-up is queued once. A finish that queues nothing (of a write that landed,
// needed none or found its Sandbox gone) is tried once, under the budget; where it does not commit,
// it is logged and leaves the row leased: its lease lapses and the sweep runs it again, reading the
// record and the Sandbox anew. So does a finish whose every try failed or whose budget ran out. A
// row another runner leases now is that runner's to finish, and no try goes on past that answer.
// It answers nothing: the outbox and log record the result, and settle finishes no gateway_class row.
func (r *outbox) finishGatewayClass(ctx context.Context, row record.OutboxRow, following *record.OutboxRow) {
	settling, cancel := settleContext(ctx)
	defer cancel()
	finishing, cancelBudget := context.WithTimeout(settling, gatewayClassFinishBudget)
	defer cancelBudget()
	tries := 1
	if following != nil {
		tries = gatewayClassFinishTries
	}
	finish := func() error {
		attempt := finishing
		if tries > 1 {
			var cancelTry context.CancelFunc
			attempt, cancelTry = context.WithTimeout(finishing, gatewayClassFinishTry)
			defer cancelTry()
		}
		return store.Transact(attempt, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
				return err
			}
			if following == nil {
				return nil
			}
			return r.records.Enqueue(ctx, tx, *following)
		})
	}
	var err error
retry:
	for try := 1; ; try++ {
		err = finish()
		if err == nil || errors.Is(err, record.ErrOutboxLeaseLost) || try == tries || finishing.Err() != nil {
			break
		}
		r.log.Warn("outbox row finish not recorded; trying it again, so the row's follow-up is queued",
			"row", row.ID, "kind", row.Kind, "issue", row.Issue, "try", try, "error", err)
		select {
		case <-finishing.Done():
			break retry
		case <-time.After(gatewayClassFinishPause):
		}
	}
	if err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
		r.log.Error("outbox row finish not recorded; it runs again when its lease expires", "row", row.ID, "kind", row.Kind, "issue", row.Issue, "error", err)
	}
}

const (
	// gatewayClassFinishTries is how many times in all a gateway_class row's finish that queues a
	// follow-up is tried (finishGatewayClass), gatewayClassFinishPause the pause between two tries,
	// gatewayClassFinishTry the bound of one try and gatewayClassFinishBudget the bound of the
	// finish, each before the store's two seconds of commit grace: a store fault that ends one
	// transaction, such as a backend the server ended, does not end the next, which a fresh
	// connection of the pool runs, and a statement that blocks costs one try. The six seconds a
	// finish takes at the most leave the follow-up, due at once, the rest of the 30 seconds within
	// which a mark follows its record, beside the row's write before it and the next row's after it.
	gatewayClassFinishTries  = 3
	gatewayClassFinishPause  = 200 * time.Millisecond
	gatewayClassFinishTry    = 1 * time.Second
	gatewayClassFinishBudget = 4 * time.Second
)

// gatewayClassRow is the gateway_class outbox row that writes target's mark, due at at, keyed by
// record.GatewayClassKey under project, the daemon's Dispatch project key: the issue where target
// is an issue of the project, and the bare project key for the controller, an issue of another
// project and a Sandbox named by its name. So the project's own outbox runs every such row, and
// projectRecords.Enqueue refuses none of them (ownsKey).
func gatewayClassRow(project string, target runtime.GatewayClassTarget, at time.Time) (record.OutboxRow, error) {
	payload := record.GatewayClass(target)
	return record.NewOutboxRow(record.GatewayClassKey(project, payload), payload, at)
}

func (r *outbox) status(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if r.dispatch == nil {
		return errors.New("dispatch status executor has no Dispatch client")
	}
	if r.beforeStatusWrite != nil {
		r.beforeStatusWrite(row)
	}
	rule, err := ruleFor(payload.Kind)
	if err != nil {
		return fmt.Errorf("outbox row %d: %w", row.ID, err)
	}
	// The row reads and writes under its issue's lock, which an acceptance holds from its read of
	// Dispatch until its fact commits: no row writes between the acceptance's write and its fact,
	// and a row queued before it reads the record as that fact left it (overAcceptance).
	defer r.issueLocks.Lock(row.Issue)()
	// A row the lane claimed before it waited on the lock may have been deleted meanwhile: the
	// set-back an acceptance queued before its request, which the act's fact drops once taken
	// (workflow's closeRoot, signOff), or which the route deletes once nothing is left to undo (the
	// API's retireSetBack). Its in-memory payload would still run, so the row reads its
	// own lease, without moving it, and where the lease no longer holds it finishes with no Dispatch
	// read or write: its finish fences on the lease token and deletes nothing.
	var held bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return fmt.Errorf("read the lease of outbox row %d after its issue's lock: %w", row.ID, err)
	}
	if !held {
		r.log.Info("outbox status write finished without reading or writing Dispatch: its row was dropped, or another lane leased it, while it waited on its issue's lock",
			"row", row.ID, "issue", row.Issue)
		return nil
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("read Dispatch issue %s before status write: %w", row.Issue, err)
	}
	if issue, err = r.fenceUnlanded(ctx, row, payload, issue); err != nil {
		return err
	}
	proceed, err := rule.firstAttempt(ctx, r, row, payload, issue)
	if err != nil || !proceed {
		return err
	}
	// Somebody moved the issue after the row read it, so the write this row carries is
	// superseded and the row finishes having written nothing. A kind with something of its own
	// to settle when that happens — a hand-over's fence — has just settled it above, which is
	// why the shared answer is taken after the rule rather than before it. A set-back finishes
	// with the seeds the move may owe (finishUnwrittenReading).
	if statusMoved(payload, issue) {
		return r.finishUnwrittenReading(ctx, row, payload)
	}
	if over, err := r.overAcceptance(ctx, row, payload, issue); err != nil || over {
		return err
	}
	// A write's reason goes on the issue first, so it is there before the status moves the issue:
	// a done write's before the close, and a workflow move's before the move it explains.
	// It is posted as this row's message, so a retry after a failed write finds it and posts none.
	// The post is an event of the issue and moves its sequence, so the issue read above is stale
	// the moment it lands and the write is fenced on a read made after it (writeStatus). Fenced on
	// the older read, the first write of every row carrying a reason would be refused
	// (ISSUE_CHANGED) and pay another issue read, and for an ordinary row a record read, before
	// making the write that was always going to land.
	//
	// A reason Dispatch refuses the same way on every attempt (dispatch.PermanentRefusal, a block
	// over its own bound among them) must not cost the issue its status, which is the write its
	// lifecycle stands on: the status is written all the same, and the refusal goes back wrapped
	// (statusWriteFailure) so the row is finished refused with the architect told that the status
	// stands. Any other failure of the post goes back as it is and the row retries on its backoff.
	var refused error
	if payload.Reason != "" {
		if err := r.message(ctx, row, record.MessagePost{Body: payload.Reason}); err != nil {
			if _, permanent := dispatch.PermanentRefusal(err); !permanent {
				return err
			}
			refused = err
		}
		if issue, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
			return fmt.Errorf("read Dispatch issue %s after posting the reason of its status write: %w", row.Issue, err)
		}
	}
	if err := r.writeStatus(ctx, row, payload, rule, issue); err != nil {
		return &statusWriteFailure{err: err, wrote: statusWrites{reason: refused == nil && payload.Reason != ""}}
	}
	// The status stands, so a reason Dispatch refused for good is reported with that fact rather
	// than retried: the row is finished refused and the architect told which of the two writes
	// the issue holds (the kind's refused rule).
	if refused != nil {
		return &statusWriteFailure{err: refused, wrote: statusWrites{status: true}}
	}
	return nil
}

// statusWriteReads bounds how often one status row reads its issue again after Dispatch refused
// the write at the sequence that row read (ISSUE_CHANGED). Every event moves an issue's sequence,
// the daemon's own message posts among them, so a refusal usually says only that the read was
// overtaken and the next one wins; a run of them is an issue being edited faster than the daemon
// writes, which the row's own backoff waits out rather than this loop spinning on.
const statusWriteReads = 3

// writeStatus writes payload's status on the sequence of the read this row has just made
// (dispatch.Client.SetStatusAt), so a change Dispatch recorded after that read is refused rather
// than written over (dispatch://INFRA-714/spec R4). The sequence is the read's, never the one the
// phase decision saw: every event moves it, the daemon's own posts included, so a row carrying
// that older number would be refused almost every time.
//
// ISSUE_CHANGED is no failure of the write and no permanent refusal (dispatch.PermanentRefusal),
// so nothing is dropped over it. The row reads the issue again and writes again only while that
// fresh read passes the rule its own kind is judged by (stillWanted). A read already at the status
// the row carries is this write's work, done by someone else; a read at any other status is a
// change made after the row's read, which the row never writes over, whether it took the issue
// out of the workflow or moved it along within one.
//
// What this read never does is reach the engine. Dispatch's read says what the issue is now and
// never who wrote it, so the engine would have to take every change it shows for a person's, and
// two of the daemon's own rows exist precisely because a change was not a person's: a session's
// own close or park, which the re-assert undoes, would be taken for a person ending the tree,
// lingering it and freeing its slot. A change Dispatch recorded reaches the engine through its
// own event, with its actor (dispatch://INFRA-714/spec R4); this read decides one thing, whether
// to write.
//
// rule is the row's kind's rule, which its caller resolved once for the row (ruleFor) before
// anything was written. It is resolved there rather than here, at the refusal that first asks
// for it, so a kind nobody gave a rule fails its row before the first write and reaches Dispatch
// with nothing, whichever path brought the row here.
//
// Every kind's request is the PATCH (patchStatus) but the todo that starts a next change
// (record.NextChangeStatusRow), whose requests go marked with the row's UUID (nextChangeWrite), each
// after the "already at its status" return below, so no identity is kept for a row that sends
// nothing. Each request, PATCH or marked, is one of the daemon's fenced status writes at the reading
// it is sent at (ownWrite), so its event takes no asker a route recorded below it. Every request
// answers the same question to this loop: whether the issue changed under it, which Dispatch's
// ISSUE_CHANGED and ownWrite's fence of another write at that reading (errOwnWriteFenced) both say,
// and which this loop then reads and judges by the row's rule as for every kind.
func (r *outbox) writeStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) error {
	send := r.patchStatus
	if payload.Kind == record.NextChangeStatusRow {
		send = (&nextChangeWrite{r: r, rule: rule}).send
	}
	for range statusWriteReads {
		// A status Dispatch already shows is this row's work, done: the write is not made again,
		// and the row counts as written. The repair queues a row on every turn while the record's
		// own DispatchStatus is stale (status_repair.go), so without this the daemon would write
		// a status Dispatch holds once a turn for as long as that staleness lasts.
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status and wrote nothing",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return nil
		}
		changed, err := send(ctx, row, payload, read)
		if err != nil || !changed {
			return err
		}
		if read, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
			return fmt.Errorf("read Dispatch issue %s again after it changed under the status write: %w", row.Issue, err)
		}
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status after the issue changed under it",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return nil
		}
		if read.Status != payload.ObservedStatus {
			r.log.Info("outbox status write finished without writing: its issue was moved to another status after the row read it",
				"row", row.ID, "issue", row.Issue, "status", payload.Status, "observed", payload.ObservedStatus, "dispatch", read.Status)
			return r.finishUnwrittenReading(ctx, row, payload)
		}
		wanted, err := rule.stillWanted(ctx, r, row, payload, read)
		if err != nil || !wanted {
			return err
		}
	}
	return fmt.Errorf("set Dispatch issue %s to %s: it changed under each of the %d reads this attempt made",
		row.Issue, payload.Status, statusWriteReads)
}

// errOwnWriteFenced is ownWrite's answer where another status write's row held the reading the
// daemon's write was due at: ownWrite posted that write's fence and sent nothing, and the row reads
// the issue again past the fence.
var errOwnWriteFenced = errors.New("another status write held the reading, and was fenced")

// ownWrite makes write, the daemon's own status write of row's issue to status, fenced on read
// (dispatch.Client.SetStatusAt, a next change's marked todo through SetStatusMarked, or a
// hand-over's HandOver), as one of the daemon's fenced status writes (intake.WriteOwnStatus): its
// row, with no asker and under this outbox row's operation, commits before the write goes, so the
// write's event takes no asker a route recorded below it (intake's takeOwnWriteAsker). A row of
// this outbox row's own earlier attempt at the same reading is its own, and the write goes again.
// Any other row at the reading is a write that has not settled and may still land, whose asker no
// other write may take: ownWrite posts its fence (intake.FenceOwnWrite), after which that write has
// landed or never will, sends nothing, and answers errOwnWriteFenced, so the row reads the issue
// again past the fence rather than wait on a write no one may settle. Dispatch's own refusal of the
// request that recorded the row (unlanded: dispatch.Unlanded for an unkeyed write, markedUnlanded
// for a marked one) drops the row, since that write never lands; every other answer keeps it for
// the write's event, which takes it. A read that names no sequence, which only a Dispatch from
// before sequences answers, fences nothing, so the write goes with no row.
func (r *outbox) ownWrite(ctx context.Context, row record.OutboxRow, read dispatch.Issue, status string, unlanded func(error) bool, write func() error) error {
	if read.LastSeq < 1 {
		return write()
	}
	err := intake.WriteOwnStatus(ctx, r.pool, r.records, intake.OwnWrite{
		Asker:            record.OwnWriteAsker{Issue: row.Issue, ReadingSeq: read.LastSeq, Status: status, Operation: fmt.Sprintf("legion:outbox:%d", row.ID)},
		RetakesSameWrite: true,
		DropFailed: func(_ record.OwnWriteAsker, err error) {
			r.log.Warn("outbox could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
				"row", row.ID, "issue", row.Issue, "sequence", read.LastSeq, "error", err)
		},
		Send: func(_ record.OwnWriteAsker, recorded bool) (bool, error) {
			err := write()
			return err != nil && recorded && unlanded(err), err
		},
	})
	var held *intake.OwnWriteHeld
	if !errors.As(err, &held) {
		return err
	}
	if err := intake.FenceOwnWrite(ctx, r.dispatch, held.Held); err != nil {
		return err
	}
	r.log.Info("outbox status write found another unsettled status write at its reading, fenced it, and reads the issue again",
		"row", row.ID, "issue", row.Issue, "status", status, "sequence", read.LastSeq, "held", held.Held.Status, "requester", string(held.Held.Requester),
		"operation", held.Held.Operation)
	return errOwnWriteFenced
}

// patchStatus makes one request of a status row: payload's status on the sequence of read
// (dispatch.Client.SetStatusAt), with no UUID, the request of every kind but a next change's todo,
// and of that todo too once a Dispatch that does not serve the marked write has answered it
// (nextChangeWrite.patch). The request is one of the daemon's fenced status writes at read
// (ownWrite). It says the issue changed under the request where Dispatch refused it at that
// sequence (ISSUE_CHANGED) or ownWrite fenced another write that held that reading
// (errOwnWriteFenced), which writeStatus reads the issue again for, and answers every other
// failure as the write's.
func (r *outbox) patchStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	err := r.ownWrite(ctx, row, read, payload.Status, dispatch.Unlanded, func() error {
		_, err := r.dispatch.SetStatusAt(ctx, read, payload.Status)
		return err
	})
	if err == nil {
		return false, nil
	}
	if payload.Kind == record.ReassertStatusRow && dispatch.Kept(err) {
		r.log.Info("outbox set-back finished without writing: Dispatch kept the issue as it stands, since a person later closed an ancestor", "row", row.ID, "issue", row.Issue)
		return false, r.finishUnwrittenReading(ctx, row, payload)
	}
	var refusal *dispatch.Error
	if !errors.Is(err, errOwnWriteFenced) && (!errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED") {
		return false, fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
	}
	return true, nil
}

// statusRowRule is what one kind of status row (record.StatusRowKind) does: what its first
// attempt settles against the issue Dispatch shows, and the rule its retry is judged by once
// Dispatch has refused that write (ISSUE_CHANGED). Both decisions live on one value, and this
// interface asks for both, so a kind given one and not the other does not build. A kind with a
// first attempt of its own and no retry rule, or the reverse, would bring back the silence the
// kinds exist to end: the half nobody wrote is lent to the row by whichever branch it falls
// through to, so the row is judged by a rule written for another kind and nothing says so.
type statusRowRule interface {
	// firstAttempt settles what this kind has to settle before the row's first write, against
	// the issue as Dispatch shows it, and says whether that write is still to be made. A rule
	// that has finished the row itself — the write is not wanted, or this kind makes its own —
	// answers proceed false, and the row ends with the error it returns.
	firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (proceed bool, err error)
	// stillWanted says whether a row whose write Dispatch refused may write again. The caller
	// has already taken the two answers every kind shares — the status is the row's own, so
	// someone else did this work, or it is neither the row's nor the one it observed, so
	// somebody moved the issue since — and what is left is the question each kind answers
	// differently.
	//
	// Every kind but the ordinary one is queued at a status that reads as out of the workflow, and
	// for them the ordinary rule reads backwards: a handover of either sort brings an issue into
	// the workflow, a re-assert undoes a session's own move out of it, and a close is the move out. Asking
	// record.OutOfWorkflow of any of them would finish it without writing and log that its issue
	// had left a workflow it never entered, or had left one this very row exists to put it back
	// in.
	stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error)
	// refused is what this kind leaves behind when Dispatch's refusal of the write is permanent
	// and the row is dropped (finishRefused): follow runs in the finishing transaction, handed
	// that transaction's ctx, told logs once that transaction commits, and nil for either says
	// this kind leaves nothing behind. dropsFence says follow deletes a hand-over's fence, an
	// input of the end of a merge's run, so the finishing transaction takes the lock every fact
	// applies under and settles as a fact's does (settling); a kind that answers false finishes
	// in a plain transaction, behind no fact. It is here rather than in finishRefused's own
	// branch for the reason the other two are: it is a decision taken by the row's kind, and a
	// kind whose clean-up nobody wrote would otherwise be dropped as an ordinary row leaves
	// nothing, in silence.
	refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (follow func(context.Context, pgx.Tx) error, told func(), dropsFence bool)
}

// ruleFor is the one place a status row's kind is read: a value per kind and no fallback, so a
// kind added to record.StatusRowKinds without one here fails its row, naming itself, rather than
// being judged in silence by whichever rule a default would lend it. An ordinary default reads
// backwards for every other kind, each queued at or writing a status out of the workflow, and
// would drop the very row that exists to bring the issue back into one.
// TestEveryStatusRowKindHasAStillWantedRule holds the list and this switch to each other, and
// TestAStatusRowKindWithNoRuleFailsBothPathsWithoutWriting holds a row of a kind this switch has
// no value for to failing on both paths with nothing written.
func ruleFor(kind record.StatusRowKind) (statusRowRule, error) {
	switch kind {
	case record.OrdinaryStatusRow:
		return ordinaryRule{}, nil
	case record.PersonHandoverStatusRow:
		return personHandoverRule{}, nil
	case record.ReassertStatusRow:
		return reassertRule{}, nil
	case record.HandOverStatusRow:
		return handOverRule{}, nil
	case record.CloseStatusRow:
		return closeRule{}, nil
	case record.NextChangeStatusRow:
		return nextChangeRule{}, nil
	default:
		return nil, fmt.Errorf("status row kind %q has no rule", kind)
	}
}

// statusMoved says whether somebody moved the issue since the row read the status it observed:
// Dispatch shows neither that status nor the one the row carries, so the row's write is
// superseded by a change made after it was queued.
func statusMoved(payload record.StatusWrite, issue dispatch.Issue) bool {
	return issue.Status != payload.ObservedStatus && issue.Status != payload.Status
}

// overAcceptance says whether row, an ordinary, a re-assert or a next change's status row (whose
// todo is a move inside the workflow, as an ordinary row's), would take Dispatch off
// an acceptance or a close the daemon records: Dispatch shows the issue at retro, the status of
// its accepted phases, and the record holds it accepted (record.Accepted: in retro or merging, or
// held from one of them); or Dispatch shows it done and the record holds it done; and the row
// carries another status. Such a row was queued before the act's fact committed — accepting's
// needs_review, a status repair's, or the set-back an acceptance or a close queues before its write
// (the API's queueSetBack) — and the act's own write and its row carry the status Dispatch owes
// now, so this one finishes having written nothing. Written, it would leave Dispatch showing the
// issue unaccepted while the daemon records it accepted, and another project's daemon would take
// a registration on it; or reopen a closed tree, which the daemon would admit again. The record is
// read under the issue's lock (status), which an acceptance or a close holds until its fact
// commits, so it is the record that fact left.
func (r *outbox) overAcceptance(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue) (bool, error) {
	if payload.Kind != record.OrdinaryStatusRow && payload.Kind != record.ReassertStatusRow && payload.Kind != record.NextChangeStatusRow ||
		payload.Status == shown.Status {
		return false, nil
	}
	var holds func(record.Issue) bool
	switch shown.Status {
	case workflow.PhaseStatus(phase.Retro):
		holds = record.Accepted
	case record.DoneStatus:
		holds = func(recorded record.Issue) bool { return recorded.Status == record.DoneStatus }
	default:
		return false, nil
	}
	recorded, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the status write of %s against its acceptance or close: %w", row.Issue, err)
	}
	if recorded == nil || !holds(*recorded) {
		return false, nil
	}
	r.log.Info("outbox status write finished without writing: the daemon records the acceptance or the close Dispatch shows",
		"row", row.ID, "issue", row.Issue, "status", payload.Status, "dispatch", shown.Status, "phase", recorded.Phase, "recorded", recorded.Status)
	return true, nil
}

// ordinaryRule judges the workflow moving an issue along inside the workflow
// (record.OrdinaryStatusRow).
type ordinaryRule struct{}

// firstAttempt settles nothing of its own: an ordinary row's fences are the ones every kind
// shares, which its caller has taken.
func (ordinaryRule) firstAttempt(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

func (ordinaryRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.statusStillWanted(ctx, row, payload, read)
}

// refused leaves nothing behind: an ordinary row's whole effect is the write Dispatch refused.
func (ordinaryRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

// personHandoverRule judges a person's handover (record.PersonHandoverStatusRow), which stands
// only while the issue still carries the label that person put on it.
type personHandoverRule struct{}

func (personHandoverRule) firstAttempt(_ context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	// A row whose issue has moved since is superseded, which the caller settles for every kind
	// alike, so the label is asked about only while the move this row answers still stands: a
	// person who parked the root since is let stand silently rather than reported as one who
	// took the label off.
	if statusMoved(payload, issue) {
		return true, nil
	}
	return r.personHandoverStands(row, issue), nil
}

func (personHandoverRule) stillWanted(_ context.Context, r *outbox, row record.OutboxRow, _ record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.personHandoverStands(row, read), nil
}

// refused leaves nothing behind: the label this row would have put on the issue is part of the
// write Dispatch refused, and the record holds nothing else for it.
func (personHandoverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

// reassertRule judges the daemon setting its own status back over one a session wrote
// (record.ReassertStatusRow).
type reassertRule struct{}

// firstAttempt asks the question of this kind's own before the row's first write: whether the
// status changed after the write this row undoes (setBackOwed). It is asked before the stop at a
// third status that every kind shares (statusMoved), because Dispatch can show the observed status
// again after a later move: the owning architect's icebox and then backlog end where a worker's
// backlog stood, and only the events between them say that the move came. When the issue read it
// is given ends at that write (issue.LastSeq <= payload.ObservedSeq), no event follows the write,
// so the write is owed and the events are not read. A change that lands after that read is refused
// ISSUE_CHANGED by the write, which is fenced on the read's sequence (writeStatus), and stillWanted
// asks setBackOwed then.
func (reassertRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if issue.LastSeq <= payload.ObservedSeq {
		return true, nil
	}
	return r.setBackStands(ctx, row, payload)
}

func (reassertRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	// The read shows the status the session wrote, which the caller has just required. The record
	// cannot be consulted for the rest, since the status this row restores is the one the record
	// kept (workflow's keepStatus), and the issue's being out of the workflow in Dispatch's eyes
	// is the very thing being undone. What is left is the question of the first attempt, asked
	// again of the events that came since.
	return r.setBackStands(ctx, row, payload)
}

// setBackStands answers setBackOwed for payload, the set-back row carries. Where that set-back has
// no write left to make, the row finishes here, with the seeds that the events setBackOwed read may
// owe (finishUnwritten).
func (r *outbox) setBackStands(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	owed, events, err := r.setBackOwed(ctx, row, payload)
	if err != nil || owed {
		return owed, err
	}
	return false, r.finishUnwritten(ctx, row, events)
}

// setBackOwed says whether the set-back payload still has a write to make: no event after the
// write it undoes (payload.ObservedSeq) changed the issue's status, other than the daemon's own
// (intake.StatusChange.DaemonActor). A later status change is a move this row must not write
// over: the owning architect's move of a child, which the workflow takes as a person's, a
// person's, or the session's own next status, which a set-back of its own answers. The workflow
// drops the row itself as it applies such a change's event (workflow's retireSupersededSetBacks),
// and only Dispatch's log can say that such a change came before that event reaches the daemon,
// since the row runs within milliseconds of the write it undoes. A comment, a message or a write of
// the status the issue already shows changes no status, so the set-back still writes
// (intake.StatusChangeOf). The write itself stays fenced on the sequence of the issue read made
// before this check (writeStatus), so a change that lands after that read is refused
// ISSUE_CHANGED, and the retry asks this again. For that reason the first attempt asks this only
// when that read shows an event after the write the row undoes (reassertRule.firstAttempt). A row
// with no sequence, which an earlier release queued, is owed its write as that release judged it,
// and reads no events. It answers the events it read, nil where it read none.
func (r *outbox) setBackOwed(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, []json.RawMessage, error) {
	if payload.ObservedSeq == 0 {
		return true, nil, nil
	}
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, payload.ObservedSeq)
	if err != nil {
		return false, nil, fmt.Errorf("read the Dispatch events of %s after %d before its set-back: %w", row.Issue, payload.ObservedSeq, err)
	}
	change, err := intake.FirstStatusChange(events, false)
	if err != nil {
		return false, nil, fmt.Errorf("read a Dispatch event of %s after %d before its set-back: %w", row.Issue, payload.ObservedSeq, err)
	}
	if change == nil {
		return true, events, nil
	}
	r.log.Info("outbox set-back finished without writing: the issue's status changed after the write it undoes",
		"row", row.ID, "issue", row.Issue, "seq", change.Seq, "actor", change.Actor.Name())
	return false, events, nil
}

// finishUnwrittenReading is finishUnwritten for a path that holds none of the issue's events: a
// set-back (record.ReassertStatusRow) that finds the issue moved to a third status (statusMoved,
// writeStatus) reads the events after the write it undoes (payload.ObservedSeq) once here. The
// rule's first attempt (reassertRule.firstAttempt) can have read them already, through
// setBackStands, but it gives none of them to this path. Every other kind finishes as it does,
// settle's finish deleting the row, and reads nothing, and so does a set-back with no sequence,
// which an earlier release queued and for which setBackOwed reads no events either. A read that
// fails is logged, and the row finishes the same way, queuing no seed, rather than retrying while
// it holds the issue's later status rows.
func (r *outbox) finishUnwrittenReading(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if payload.Kind != record.ReassertStatusRow || payload.ObservedSeq == 0 {
		return nil
	}
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, payload.ObservedSeq)
	if err != nil {
		r.log.Warn("outbox set-back finished without writing and queued no seed: the issue's events after the write it undoes could not be read",
			"row", row.ID, "issue", row.Issue, "after", payload.ObservedSeq, "error", err)
		return nil
	}
	return r.finishUnwritten(ctx, row, events)
}

// finishUnwritten finishes row, a set-back that writes nothing, where events, the issue's Dispatch
// events after the write it undoes, end on a person's move to an accepted status: the newest event
// of them that changed the status (intake.NewestStatusChangeTo) is a user's, neither a session's
// nor the daemon's, to a status record.AcceptedStatus takes. In that one transaction it deletes the
// row under the lease this run holds (record.Store.FinishLeasedOutbox) and queues the pending-basis
// seed of each step waiting on the issue (queueWaitingSeeds), so the seed reads Dispatch again;
// settle's finish that follows finds the row finished and deletes nothing. Such a move's event may
// never reach the daemon, and the one seed a cue queued before it may have read the status the
// set-back was over and found no acceptance (workflow's pendingBasisRead); nothing else would read
// the wait again. Its read is a fact of its own, or the same read left unspent, so it is no
// duplicate. The seed's verdict reads the copy of Dispatch before its own read
// (record.SeedAcceptance), so a seed queued on any other finish could take the copy's stale session
// retro for an acceptance. Where the person's move is the newest change, the status the seed reads
// is the person's.
//
// A newest change that is a session's, or one to a status that accepts nothing, queues no seed and
// finishes the row as every other row finishes, through settle's finish: a session's change gets a
// set-back of its own when its event arrives, and a session's retro alone accepts nothing. So do
// events of which one does not decode (intake.NewestStatusChangeTo's error), which is logged: the
// row would otherwise fail on every attempt, holding the issue's later status rows. A lease that no
// longer holds the row (record.ErrOutboxLeaseLost) means the row is gone, dropped by the change's
// own event (workflow's retireSupersededSetBacks) or by another path that has done what the wait
// needs, or that another lane claimed it after this lease lapsed and finishes it itself, so this
// run queues nothing. The status repair reads the queued seeds after the pending status writes, so
// it sees one of the two rows whichever side of this commit it reads (workflow's correctStatuses,
// rule 8).
func (r *outbox) finishUnwritten(ctx context.Context, row record.OutboxRow, events []json.RawMessage) error {
	change, err := intake.NewestStatusChangeTo(events)
	if err != nil {
		r.log.Warn("outbox set-back finished without writing and queued no seed: an event of the issue after the write it undoes could not be read",
			"row", row.ID, "issue", row.Issue, "error", err)
		return nil
	}
	if change == nil || !change.Actor.Person() || !record.AcceptedStatus(change.Status) {
		return nil
	}
	var deleted bool
	var queued int
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		deleted, queued = false, 0
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			if errors.Is(err, record.ErrOutboxLeaseLost) {
				return nil
			}
			return err
		}
		deleted = true
		var err error
		queued, err = r.queueWaitingSeeds(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("finish the set-back of %s and queue the seeds of the steps waiting on it: %w", row.Issue, err)
	}
	if deleted {
		r.log.Info("outbox set-back finished without writing under a person's move to an accepted status, and queued the seeds of the steps waiting on its issue",
			"row", row.ID, "issue", row.Issue, "seq", change.Seq, "status", change.Status, "actor", change.Actor.Name(), "seeds", queued)
	}
	return nil
}

// queueWaitingSeeds queues, in tx, the pending-basis seed of each step of another root that waits,
// closed, on a request of issue (workflow.PendingOn), as the boot queues them (queueBasisSeeds): each
// carries its root's generation, read from the root's record in this daemon's own project, and a
// root of another project, or one out of the workflow or whose tree lingers (record.Stopped), gets
// none, as queueBasisSeedsOfOtherProjects reads them. It answers how many it queued.
func (r *outbox) queueWaitingSeeds(ctx context.Context, tx pgx.Tx, issue string) (int, error) {
	gates, err := workflow.PendingOn(ctx, r.records, tx, issue)
	if err != nil || len(gates) == 0 {
		return 0, err
	}
	keys := make([]string, 0, len(gates))
	for _, gate := range gates {
		keys = append(keys, gate.Issue)
	}
	roots, err := r.records.IssuesOf(ctx, tx, r.dispatchProject, slices.Compact(keys))
	if err != nil {
		return 0, err
	}
	generations := make(map[string]uint64, len(roots))
	for _, root := range roots {
		if !record.Stopped(root) {
			generations[root.Key] = root.Generation
		}
	}
	return queueBasisSeeds(ctx, r.records, tx, gates, generations, r.now().UTC())
}

// refused leaves nothing behind: the status the record kept is unchanged by a refusal, and the
// next event about the issue decides what happens to it.
func (reassertRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

// handOverRule judges a child of a closed tree handed to Legion (record.HandOverStatusRow): the
// one kind whose first attempt makes the Dispatch write itself, since the status and the label
// go over together.
type handOverRule struct{}

// firstAttempt hands the child over, so the write its caller would make is never reached: every
// path of it finishes the row.
func (handOverRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if statusMoved(payload, issue) {
		// A person's move superseded the hand-over, so the fence it left goes with it.
		return false, r.dropHandover(ctx, row.Issue, payload)
	}
	if holds, err := r.handOverHolds(ctx, row, payload); err != nil || !holds {
		return false, err
	}
	if issue.Status == payload.Status && issue.HandedOver {
		return false, r.consumeHandover(ctx, row, payload, issue)
	}
	// Every hand-over write is conditional on the sequence just read (dispatch HandOver), the
	// label added when the child lacks it, so a person's move since that read stands. It is one of
	// the daemon's fenced status writes (ownWrite), so its event takes no route's asker; a reading
	// another unsettled write holds is fenced, and the row reads the child again on its retry.
	if err := r.ownWrite(ctx, row, issue, payload.Status, dispatch.Unlanded, func() error { return r.dispatch.HandOver(ctx, issue, payload.Status) }); err != nil {
		return false, fmt.Errorf("hand Dispatch issue %s to Legion as %s: %w", row.Issue, payload.Status, err)
	}
	return false, r.consumeHandover(ctx, row, payload, issue)
}

// stillWanted is unreachable and says so: a hand-over's write is made by its own first attempt,
// which finishes the row whichever path it takes, so no hand-over row ever reaches the retry the
// ISSUE_CHANGED refusal sends an ordinary write to. The interface asks every kind for both
// halves, and the honest answer for this one is that the question cannot arise: a row that got
// here came from a path nobody wrote, which is a defect to see rather than a write to guess at.
func (handOverRule) stillWanted(_ context.Context, _ *outbox, row record.OutboxRow, _ record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return false, fmt.Errorf("outbox row %d: a hand-over's first attempt finishes its row, so it cannot reach the retry's rule", row.ID)
}

// refused drops the fence this hand-over left: the write that would hand the child to Legion
// never lands, so no admission consumes the fence, and one left behind would keep naming the
// child's own tree as its Sandbox's home (store.IssueSandboxHome) for good. The fence is an input
// of the end of a merge's run, so the drop answers dropsFence, and its finish takes the fact lock
// and settles as a fact's does.
func (handOverRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, _ error) (func(context.Context, pgx.Tx) error, func(), bool) {
	follow := func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DeleteHandoverAt(ctx, tx, row.Issue, payload.HandOverTree, payload.HandOverLinger)
	}
	told := func() {
		r.log.Warn("outbox hand-over refused by Dispatch; its fence is dropped and the child is not handed to Legion",
			"row", row.ID, "issue", row.Issue, "tree", payload.HandOverTree, "linger", payload.HandOverLinger)
	}
	return follow, told, true
}

// fenceUnlanded settles the set-back an acceptance or a close queued before one of its requests
// (the API's queueSetBack) where Dispatch still stands at the sequence that request is fenced on
// (ObservedSeq), at another status than the request writes (ObservedStatus): the request has not
// landed by this read, and after an answer the act did not settle, or a daemon that stopped
// mid-write, it may still be in flight in front of Dispatch, where a later commit would stand with
// nothing left to undo it. Dispatch refuses a request fenced on a sequence after which any event
// came (expected_sequence), so the row posts a fence, a message, as its own message (posted once
// whatever its retries), and answers the read made after it: the request's status where it
// landed first, which the row then sets back; the status before it otherwise, off which no request
// fenced on ObservedSeq can now move it. Once Dispatch is past ObservedSeq, the request's outcome is
// final whatever its key's answer says, so nothing here sends it again or reads its key. A
// session's set-back observes the session's own write at its sequence, so it never matches, and
// every other row and read is answered as it stands.
func (r *outbox) fenceUnlanded(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (dispatch.Issue, error) {
	if payload.Kind != record.ReassertStatusRow || issue.LastSeq != payload.ObservedSeq || issue.Status == payload.ObservedStatus {
		return issue, nil
	}
	fence := fmt.Sprintf("The daemon's %s write of %s may not have landed when it was made: this message ends any chance that it lands later. "+
		"If it landed before this message, the daemon writes %s back.", payload.ObservedStatus, row.Issue, payload.Status)
	if err := r.message(ctx, row, record.MessagePost{Body: fence}); err != nil {
		return issue, fmt.Errorf("post the fence of %s's %s write: %w", row.Issue, payload.ObservedStatus, err)
	}
	read, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return issue, fmt.Errorf("read Dispatch issue %s after fencing its %s write: %w", row.Issue, payload.ObservedStatus, err)
	}
	return read, nil
}

// closeRule judges the daemon's own close of an issue (record.CloseStatusRow): the done a merge
// or an architect's close_root writes, queued in the transaction that took the record out of the
// workflow.
type closeRule struct{}

// firstAttempt asks the one question a close has of its own (closeStands): whether the close this
// row carries is still the record's. A row's first attempt is not its first chance to be stale —
// an attempt that ended in a backoff, a Dispatch that answered 5xx, or a daemon that restarted
// before the write leaves the row to a fresh attempt hours later — and a person's reopen in that
// time would otherwise be closed again by the write this row has been holding.
func (closeRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
}

// stillWanted asks the same question after Dispatch refused the write. The caller has already
// required Dispatch to show the status the row observed, so nobody has moved the issue since, and
// what is left is whether the close is still owed. The ordinary rule cannot be asked here — it
// drops a row whose issue has left the workflow, which is every close, so one refusal would leave
// the issue open in Dispatch for good while the tree lingered behind a close nobody ever wrote.
// That is the reason this kind exists.
func (closeRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
}

// closeStands says whether the close row still carries the record's own close: the record stands
// at the generation the row names. A person's reopen re-admits the issue in a generation of its
// own, and that close is no longer owed, whichever attempt of the row reaches this question —
// Dispatch holds what the person put there. A row with no generation is one migration
// 20261102003600 gave its kind, queued by a release that fenced the write on nothing: it writes
// as that release wrote it. An issue the daemon keeps no record of is closed as the row says, as
// every other rule judges such an issue by the row and the read alone.
func closeStands(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	if payload.CloseGeneration == 0 {
		return true, nil
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the close queued for %s: %w", row.Issue, err)
	}
	if issue != nil && issue.Generation != payload.CloseGeneration {
		r.log.Info("outbox close finished without writing: the issue was taken back into the workflow in a generation of its own",
			"row", row.ID, "issue", row.Issue, "closed", payload.CloseGeneration, "recorded", issue.Generation)
		return false, nil
	}
	return true, nil
}

// refused leaves nothing behind: the close's whole effect is the write Dispatch refused, and the
// record already stands where the close left it.
func (closeRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return statusRefusalTold(r, row, payload, cause)
}

func (r *outbox) personHandoverStands(row record.OutboxRow, issue dispatch.Issue) bool {
	if issue.HandedOver {
		return true
	}
	r.log.Info("outbox: a person's handover is not written; the label is gone", "row", row.ID, "issue", row.Issue)
	return false
}

// statusStillWanted says whether a row may write its status after its issue changed under it: the
// fresh read shows a status still in the workflow — neither done nor parked
// (record.OutOfWorkflow) — and the record, read as it stands, still has the issue in the
// workflow too. The read is not applied to the record: it carries no actor, and a change Dispatch
// recorded reaches the engine through its own event (writeStatus). A close or a park is the issue's state now, and the status this
// row carries is of a workflow the issue has left, so the row finishes having written nothing. An
// issue the daemon keeps no record of is judged by the read alone.
func (r *outbox) statusStillWanted(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	left := record.OutOfWorkflow(read.Status)
	if !left {
		issue, err := r.recordedIssue(ctx, row.Issue)
		if err != nil {
			return false, fmt.Errorf("judge the status write of %s: %w", row.Issue, err)
		}
		left = issue != nil && !workflow.InWorkflow(*issue)
	}
	if left {
		r.log.Info("outbox status write finished without writing: its issue left the workflow while the write was on its way",
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "dispatch", read.Status)
		return false, nil
	}
	return true, nil
}

// publishGatedSteps writes the deployment's design-gate steps onto the project's Dispatch row.
// The row's own issue is that project key, and the payload names it too, so the write addresses
// the project the boot that queued it served however the row is read back.
//
// A Dispatch that has not got the route yet answers 404, and nothing here treats that as final:
// the kind is no permanent refusal, so the lane's backoff holds the row until the server has the
// route, which is what lets the daemon and Dispatch deploy in either order.
func (r *outbox) publishGatedSteps(ctx context.Context, payload record.GatedStepsPublish) error {
	if r.dispatch == nil {
		return errors.New("gated steps executor has no Dispatch client")
	}
	if err := r.dispatch.PutGatedSteps(ctx, payload.Project, record.StepNames(payload.Steps)); err != nil {
		return fmt.Errorf("publish the gated steps of %s: %w", payload.Project, err)
	}
	return nil
}

// Read the registration on each attempt: a retry can run after the controller changes.
// Dispatch uses the revision to fence delivery after the runner loses its lease.
func (r *outbox) publishProjectController(ctx context.Context, project string) error {
	if r.putProjectController == nil {
		return errors.New("project controller publication requires a broker-enabled Dispatch client")
	}
	if project != r.dispatchProject {
		return fmt.Errorf("project controller publication of %s: %w", project, claim.ErrKeyOfAnotherProject)
	}
	var session string
	var revision int64
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, revision, err = store.ControllerPublication(ctx, tx, r.project)
		return err
	}); err != nil {
		return err
	}
	publication := dispatch.ProjectControllerPublication{Revision: revision}
	if session != "" {
		publication.StatusSession = &session
		if r.controllerP0 {
			publication.Session = &session
		}
	}
	stored, err := r.putProjectController(ctx, project, publication)
	if err != nil {
		return fmt.Errorf("publish the controller of %s: %w", project, err)
	}
	sameP0 := (publication.Session == nil && stored.Session == nil) ||
		(publication.Session != nil && stored.Session != nil && session == *stored.Session)
	sameStatus := (publication.StatusSession == nil && stored.StatusSession == nil) ||
		(publication.StatusSession != nil && stored.StatusSession != nil && session == *stored.StatusSession)
	if !sameP0 || !sameStatus || stored.Revision == nil || *stored.Revision != revision {
		var sentSession, returnedSession, returnedStatusSession, returnedRevision any
		if publication.Session != nil {
			sentSession = session
		}
		if stored.Session != nil {
			returnedSession = *stored.Session
		}
		if stored.StatusSession != nil {
			returnedStatusSession = *stored.StatusSession
		}
		if stored.Revision != nil {
			returnedRevision = *stored.Revision
		}
		r.log.Warn("Dispatch kept a different project controller publication", "project", project,
			"sent_session", sentSession, "returned_session", returnedSession,
			"sent_status_session", session, "returned_status_session", returnedStatusSession,
			"sent_revision", revision, "returned_revision", returnedRevision)
	}
	return nil
}

// publishDesignGates writes the document each of the issue's design-gate steps records onto the
// issue's Dispatch row. The row's own issue is that issue, and the payload names it too, so the
// write addresses the issue whose gate change queued it however the row is read back. The set is
// sent whole, empty included: it replaces what Dispatch holds, so an issue whose gates record
// nothing clears the set rather than leaving the last one standing. Each entry carries whether it
// holds the issue's tree as the payload says it (record.DesignGateDocument.Holds), null for a row
// an older daemon queued.
//
// A Dispatch that has not got the route yet answers its router's 404 under the code NOT_FOUND,
// and nothing here treats that as final (permanentRefusal, which ends the row on ISSUE_NOT_FOUND
// alone): the lane's backoff holds the row until the server has the route, which is what lets the
// daemon and Dispatch deploy in either order.
func (r *outbox) publishDesignGates(ctx context.Context, payload record.DesignGatesPublish) error {
	if r.dispatch == nil {
		return errors.New("design gates executor has no Dispatch client")
	}
	gates := make([]dispatch.DesignGateDocument, len(payload.Gates))
	for i, gate := range payload.Gates {
		gates[i] = dispatch.DesignGateDocument{Step: string(gate.Step), ArtifactID: gate.ArtifactID, Holds: gate.Holds}
	}
	if err := r.dispatch.PutDesignGates(ctx, payload.Issue, gates, payload.Open); err != nil {
		return fmt.Errorf("publish the design gates of %s: %w", payload.Issue, err)
	}
	return nil
}

// publishRoleHolders writes the session of each Legion role of the issue whose claim holds it
// (supervise.HoldsRole, record.Postgres.RoleHolders) onto the issue's Dispatch row: a claim the
// idle release suspended keeps its role, so neither the release of an idle pod nor the wake that
// brings it back changes the set. The set is read from the claims now, in a transaction of its
// own, not when the row was queued: a claim that ended after the queue is gone from it, and two
// claim changes of one issue never publish a stale set. It is sent whole, empty included, since it
// replaces what Dispatch holds, so a role whose claim ended leaves the set with no delete route.
//
// A Dispatch that has not got the route yet answers its router's 404, which execute makes a wait,
// so the daemon and Dispatch deploy in either order. Every other answer is decided by
// permanentRefusal: the route's own 404 ISSUE_NOT_FOUND and a coded 400 end the row, and a 5xx, a
// codeless 4xx, a handler's 404 NOT_FOUND "not found" and a transport failure are failures retried
// on the row's backoff.
func (r *outbox) publishRoleHolders(ctx context.Context, payload record.RoleHoldersPublish) error {
	if r.dispatch == nil {
		return errors.New("role holders executor has no Dispatch client")
	}
	var held []record.RoleHolder
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.RoleHolders(ctx, tx, payload.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the role holders of %s: %w", payload.Issue, err)
	}
	holders := make([]dispatch.RoleHolder, len(held))
	for i, holder := range held {
		holders[i] = dispatch.RoleHolder{Role: string(holder.Role), Session: holder.Session, Claim: string(holder.Claim), WorksStep: holder.WorksStep}
	}
	if err := r.dispatch.PutRoleHolders(ctx, payload.Issue, holders); err != nil {
		return fmt.Errorf("publish the role holders of %s: %w", payload.Issue, err)
	}
	return nil
}

// publishStepRecord writes one start or one end of a step onto Dispatch's record of it, under the
// row's issue and the record's own id. Dispatch writes each field once and keeps what the write
// leaves out, so the start, the end, the rating, the commits and the variant land in any order,
// and a write that runs again after a lost answer, or after its commits or its variant waited,
// changes nothing.
//
// A Dispatch that has not got the route yet answers its router's 404, which execute makes a wait,
// so the daemon and Dispatch deploy in either order, and once Dispatch serves the route the row's
// next run writes the record and ends it. Every other answer is decided by recordRefused: a refusal
// its route makes for good ends the row, and anything else is a failure retried on the row's
// backoff.
func (r *outbox) publishStepRecord(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStep(ctx, row.Issue, payload.ID, stepWriteOf(payload)); err != nil {
		return fmt.Errorf("write the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// publishStepRating writes the rating a retro gave the plan, which payload carries, onto the
// retro's record on Dispatch, under the row's issue and the record's own id, through the record's
// rating route (dispatch.Client.PutStepRating), with the record's identity, so the write makes the
// record where the retro's start and end have not landed yet. Its answers are decided as a step
// record's are (publishStepRecord).
func (r *outbox) publishStepRating(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepRating(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.PlanRating(*payload.PlanRating)); err != nil {
		return fmt.Errorf("write the rating of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// publishStepExperiment writes the experiment and the variant of the record's issue, which payload
// carries, onto its record on Dispatch, under the row's issue and the record's own id, through the
// record's experiment route (dispatch.Client.PutStepExperiment), with the run's identity. run sends
// it only once the record's own write was taken, so a Dispatch older than that route still holds
// the record: its router's 404 makes the row wait (execute), and each run of the waiting row sends
// the record's own write again before the pair, which changes nothing Dispatch holds. Its answers
// are decided as a step record's are (publishStepRecord).
func (r *outbox) publishStepExperiment(ctx context.Context, row record.OutboxRow, payload record.StepRecord) error {
	if r.dispatch == nil {
		return errors.New("step record executor has no Dispatch client")
	}
	if err := r.dispatch.PutStepExperiment(ctx, row.Issue, payload.ID, stepWriteOf(payload), dispatch.StepExperiment(*payload.StepExperiment)); err != nil {
		return fmt.Errorf("write the variant of the step record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

// Dispatch distinguishes omitted answers from an empty list, which records a step with no call.
func stepWriteOf(payload record.StepRecord) dispatch.StepWrite {
	var answers *[]dispatch.ModelCalls
	if payload.Answers != nil {
		converted := make([]dispatch.ModelCalls, len(*payload.Answers))
		for i, answer := range *payload.Answers {
			converted[i] = dispatch.ModelCalls(answer)
		}
		answers = &converted
	}
	return dispatch.StepWrite{Task: payload.Task, Step: payload.Step, Kind: payload.Kind, Role: payload.Role,
		Type: payload.Type, Agent: payload.Agent, Generation: payload.Generation, Session: payload.Session,
		Model: payload.Model, SetModel: payload.SetModel, Answers: answers, Profile: payload.Profile, StartedAt: payload.StartedAt,
		EndedAt: payload.EndedAt, Result: payload.Result, ReturnedTo: payload.ReturnedTo, Report: payload.Report,
		StepPullRequest: (*dispatch.StepPullRequest)(payload.StepPullRequest)}
}

// publishPlanRecord writes the plan one run of an issue carries out onto Dispatch, under the row's
// issue and the plan's own id, one for each run. The source, the document, the version and the
// tasks are one fact, which each write carries whole: Dispatch replaces all four for a version
// above the one it holds and changes nothing for one at or below it, a version left out (the
// source default) counting as 0, so a write that runs again after a lost answer, or arrives after a
// later version's, changes nothing. A Dispatch that has not got the route yet answers its router's
// 404, which execute makes a wait; every other answer is decided by recordRefused, as a step
// record's is.
func (r *outbox) publishPlanRecord(ctx context.Context, row record.OutboxRow, payload record.PlanRecord) error {
	if r.dispatch == nil {
		return errors.New("plan record executor has no Dispatch client")
	}
	tasks := make([]dispatch.PlanTask, len(payload.Tasks))
	for i, task := range payload.Tasks {
		tasks[i] = dispatch.PlanTask{ID: task.ID, BlockID: task.BlockID, Steps: task.Steps, Needs: task.Needs}
		if task.Attesters != nil {
			attesters := make([]dispatch.PlanAttester, len(*task.Attesters))
			for j, attester := range *task.Attesters {
				attesters[j] = dispatch.PlanAttester(attester)
			}
			tasks[i].Attesters = &attesters
		}
	}
	plan := dispatch.PlanWrite{Generation: payload.Generation, Source: payload.Source,
		PlanDocument: (*dispatch.PlanDocument)(payload.PlanDocument), Tasks: tasks}
	if err := r.dispatch.PutPlan(ctx, row.Issue, payload.ID, plan); err != nil {
		return fmt.Errorf("write the plan record %s of %s: %w", payload.ID, row.Issue, err)
	}
	return nil
}

var errAttestationNoStep = errors.New("the attestation names no step record: no run of its step raised its entry")

func (r *outbox) publishAttestationRecord(ctx context.Context, row record.OutboxRow, payload record.AttestationRecord) error {
	if r.dispatch == nil {
		return errors.New("attestation record executor has no Dispatch client")
	}
	err := errAttestationNoStep
	if payload.Step != "" {
		key := dispatch.AttestationKey{Generation: payload.Generation, Task: payload.Task, Attester: payload.Attester, Place: payload.Place}
		write := dispatch.AttestationWrite{Step: payload.Step, Entry: payload.Entry, Attempt: payload.Attempt,
			TaskBlockID: payload.TaskBlockID, AttesterBlockID: payload.AttesterBlockID,
			SourceHead: payload.SourceHead, ReadHead: payload.ReadHead, Verdict: payload.Verdict, Report: payload.Report}
		err = r.dispatch.PutAttestation(ctx, row.Issue, key, write)
	}
	if err != nil {
		return fmt.Errorf("write the attestation of task %s by %s step %d of %s: %w", payload.Task, payload.Attester, payload.Place, row.Issue, err)
	}
	return nil
}

// recordRefused is whether Dispatch refused a step record, a rating, a record's commits, a variant,
// a plan or an attestation in a way no retry changes: an issue it does not have (404
// ISSUE_NOT_FOUND), a body it will never take (a coded 400 the shared rule calls final, which
// leaves out the refusal of a field this daemon added by a Dispatch from before #2461; no Dispatch
// refused the rating by name), a writer its route refuses (403
// STEP_WRITER, which the step, rating, commits, experiment, plan and attestation routes all
// answer: the daemon names its own session on every write, so the route's rule and the daemon's
// disagree) and an id of another issue (409 STEP_OTHER_ISSUE, or PLAN_OTHER_ISSUE for a plan).
// Everything else retries: a handler's 404 NOT_FOUND, which the code, not the status, tells from
// ISSUE_NOT_FOUND, an outage, "come back later", a codeless answer and a credential an operator
// restores. The router's NOT_FOUND of a Dispatch older than the route never reaches it: execute
// makes that answer a wait.
func recordRefused(err error) bool {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusNotFound:
		return refusal.Code == dispatch.IssueNotFound
	case http.StatusBadRequest:
		_, permanent := dispatch.PermanentRefusal(err)
		return permanent
	case http.StatusForbidden:
		return refusal.Code == steprecord.CodeWriter
	case http.StatusConflict:
		return refusal.Code == steprecord.CodeOtherIssue || refusal.Code == steprecord.CodePlanOtherIssue
	}
	return false
}

// consumeHandover applies the hand-over to the record once Dispatch shows it: the row's hand-over
// write just set it, or Dispatch already showed the todo and label (which a write would make no
// event for). It does not wait for the write's event: a restart between the write and that event's
// publication lets the boot read record the event's sequence, and the live event then stops at the
// sequence fence. The fact is idempotent (admit's consumeHandover reads the fence it deletes), so
// the event, or this row's retry after a failure here, changes nothing more.
//
// read is the issue as the status executor read it from Dispatch before any of this. The fact
// carries its resolution, so the re-admission lands on the repository Dispatch resolves the issue
// to now (admit's consumeHandover): no event and no PATCH of this door says the repository
// changed, so without it the new generation would run on the repository the record holds until
// the issue's next event or the next boot. A read that answered no repository carries none, and
// corrects nothing. The fact carries the read's sequence too, so a record that took a later event
// meanwhile, a person's change of the repository among them, is not corrected back to this read.
// The fact is prepared first (prepareHandover), outside the fact lock, so a resolution that moves
// the issue carries GitHub's read of the repository it moves onto, which the correction writes
// and nothing the daemon kept.
func (r *outbox) consumeHandover(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) error {
	fact := intake.Handover{Issue: row.Issue, Tree: payload.HandOverTree, Generation: payload.HandOverLinger,
		ResolvedRepo: read.ResolvedRepo, Seq: read.LastSeq}
	if r.prepareHandover != nil {
		prepared, err := r.prepareHandover(ctx, fact)
		if err != nil {
			return fmt.Errorf("prepare the hand-over of %s: %w", row.Issue, err)
		}
		fact = prepared
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("handover:%s:%d", row.Issue, row.ID), fact, r.handlers...)
	return err
}

// handOverHolds is an early check only; the durable fence is enforced again by intake when the
// PATCH's daemon event arrives. Its read confirms this row still owns the child and the linger it
// names, avoiding a needless write once a root reopen already removed that fence. The read writes
// nothing a fact reads, so it runs in a plain transaction and waits behind no fact. A fence a
// re-admission cancelled is dropped, and the fence is an input of the end of a merge's run, so
// the drop runs in a transaction of its own that takes the lock every fact applies under and
// settles as a fact does (settling). DeleteHandoverAt matches the tree and the linger generation,
// not the cancel, so the drop reads the fence again under the lock and deletes it only while it
// is still cancelled: a fact that put the fence again since the read committed before the lock
// was taken, and its fence stands; one that puts it later waits for the drop and stands after it.
func (r *outbox) handOverHolds(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	var issue, root *record.Issue
	var handover *record.Handover
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		handover, err = r.records.Handover(ctx, tx, row.Issue)
		if err != nil || handover == nil || handover.Cancelled {
			return err
		}
		root, err = r.records.Issue(ctx, tx, handover.Tree)
		return err
	}); err != nil {
		return false, fmt.Errorf("read hand-over of %s: %w", row.Issue, err)
	}
	if handover != nil && handover.Cancelled {
		if err := r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
			fence, err := r.records.Handover(ctx, tx, row.Issue)
			if err != nil || fence == nil || !fence.Cancelled {
				return err
			}
			return r.records.DeleteHandoverAt(ctx, tx, row.Issue, payload.HandOverTree, payload.HandOverLinger)
		}); err != nil {
			return false, fmt.Errorf("drop the cancelled hand-over of %s: %w", row.Issue, err)
		}
	}
	if record.HandOverHolds(issue, root, handover, payload) {
		return true, nil
	}
	r.log.Info("outbox hand-over no longer holds; finished without writing", "row", row.ID, "issue", row.Issue,
		"tree", payload.HandOverTree, "linger", payload.HandOverLinger)
	return false, nil
}

// dropHandover deletes the fence of a hand-over a person's move superseded, but only this row's
// own: the tree and linger generation the row names. A newer linger's fence on the same child is
// its own row's to settle. The fence is an input of the end of a merge's run, so the delete
// settles as a fact does (settling).
func (r *outbox) dropHandover(ctx context.Context, issue string, payload record.StatusWrite) error {
	return r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.DeleteHandoverAt(ctx, tx, issue, payload.HandOverTree, payload.HandOverLinger)
	})
}

// settling runs write, a write of the outbox that changes an input of the end of a step's run — a
// hand-over's fence — so that it settles as a fact does: in one transaction under the project
// barrier held exclusive (store.TransactScoped), as every fact runs, it runs write on a ctx
// carrying what the settle reads (intake.OpenSettlers over the outbox's handlers) and the commit
// hooks its writes register, and settles the runs it ended before the commit (workflow's
// settleRuns). Every write in it takes that ctx, so the store notes the issues those writes touch.
// Only a transaction that drops a fence runs here: the barrier puts it behind every fact, and a
// write that changes no input of the end has neither a fact to wait for nor a run to settle, so it
// runs in a plain store.Transact.
func (r *outbox) settling(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.TransactScoped(ctx, r.pool, "settle an outbox write", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, r.handlers...)
		if err := write(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	})
}

// message posts under a row's key and checks the marker first. The marker also settles a retry
// after KEY_REUSED or after the key expires. A linked artifact is put on the issue first.
func (r *outbox) message(ctx context.Context, row record.OutboxRow, payload record.MessagePost) error {
	if r.dispatch == nil {
		return errors.New("dispatch message executor has no Dispatch client")
	}
	marker := record.MessageMarker(row.ID)
	bodies, err := r.dispatch.MessageBodiesSince(ctx, row.Issue, row.CreatedAt.Add(-messageReadSkew))
	if err != nil {
		return fmt.Errorf("read Dispatch messages for %s: %w", row.Issue, err)
	}
	for _, body := range bodies {
		if strings.Contains(body, marker) {
			return nil
		}
	}
	if payload.Artifact != nil {
		refusal, err := r.messageArtifact(ctx, row, *payload.Artifact)
		if err != nil {
			return err
		}
		if refusal != nil {
			payload.Body += fmt.Sprintf("\n\nDispatch refused the full list that this message links, with status %d and code %s.", refusal.Status, refusal.Code)
		}
	}
	key := messageKey(r.dispatchProject, row.ID)
	err = r.dispatch.PostMessage(ctx, row.Issue, payload.Posted(row.ID), key)
	switch dispatch.VerdictOf(err) {
	case dispatch.Landed, dispatch.Committed:
		return nil
	case dispatch.Refused:
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.IdempotencyKeyReused {
			// A prior attempt may have posted before an artifact refusal changed the body. Retry
			// without wrapping the refusal so the next marker read can find that post.
			return fmt.Errorf("post Dispatch message for %s under %s: %v", row.Issue, key, err)
		}
	}
	return fmt.Errorf("post Dispatch message for %s: %w", row.Issue, err)
}

func messageKey(project string, row int64) string {
	return "legion-" + project + "-outbox-" + strconv.FormatInt(row, 10)
}

// messageArtifact puts on the issue the document a message links. It reads the issue's artifacts
// and uploads only when none has the document's name, so a row that runs again after its upload
// writes no second version. A read or an upload Dispatch refuses the same way on every run
// (dispatch.PermanentRefusal) is logged and answered, and the message is posted all the same with
// a sentence that says so: the message is the issue's one word on what it carries, and a document
// it could not hold must not cost it that (dispatch://INFRA-2704). Any other failure fails the
// run, and the row runs again. So does an upload Dispatch filed under a slug other than the
// name, since the link names the document by that name.
func (r *outbox) messageArtifact(ctx context.Context, row record.OutboxRow, artifact record.MessageArtifact) (*dispatch.Error, error) {
	held, err := r.dispatch.Artifacts(ctx, row.Issue)
	if err == nil && slices.ContainsFunc(held, func(document dispatch.Artifact) bool { return document.Slug == artifact.Name }) {
		return nil, nil
	}
	slug := ""
	if err == nil {
		slug, err = r.dispatch.UploadArtifact(ctx, row.Issue, artifact.Name, artifact.Content)
	}
	if refusal, permanent := dispatch.PermanentRefusal(err); permanent {
		r.log.Error("outbox Dispatch message's document refused by Dispatch; the message is posted and says so",
			"row", row.ID, "issue", row.Issue, "artifact", artifact.Name, "status", refusal.Status, "code", refusal.Code, "error", err)
		return refusal, nil
	}
	if err != nil {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: %w", artifact.Name, row.Issue, err)
	}
	if slug != artifact.Name {
		return nil, fmt.Errorf("put the document %s of a Dispatch message on %s: Dispatch filed it under %s, so the message's link would name no document", artifact.Name, row.Issue, slug)
	}
	return nil, nil
}

// notice publishes a notice row to its architect (noticeArchitect), on that architect's own role
// topic, and to nothing else: a catch-up to the architect of its own issue, whose state it states,
// and every other notice to the architect that owns its issue. Every notice kind is for an
// architect, and no claim subscribes to an issue topic (packages/pi-legion/src/claim-session.ts),
// so no issue topic carries one. The architect, the earlier notices it waits behind, and whether
// its tree lingers are read from one snapshot of the tree (notice_routing.go). A notice waits
// behind an earlier notice of its tree that is held for the same architect, so each architect is
// told in the order the notices were written: on its backoff (errNoticeWaits), or, when the
// earlier row is itself due at a moment still ahead, at that moment and once (wait.Until). A role
// topic with no live holder refuses the publish (notify.ErrNoHolder): while the architect's claim
// can hold its role again — relaunching, a suspended root (the operator's or the controller's
// suspension until that holder's resume, or the operator's, lifts it; the daemon's until its next
// start; one its own exit suspended, which the row's own attempt resumes by rule, wakeForDelivery),
// or the architect of a catch-up's own issue suspended while that issue is in the workflow, which
// its next start, or the resume that lifts a hold over it, starts again — the row is held for it;
// once nobody will hold that role for this notice — the claim has failed or retired, or its tree
// lingers or has closed — the row finishes
// undelivered with one log line. So does a row whose architect cannot be resolved from the record
// (errNoticeUnroutable), which holds back no later notice either, and, before any publish, a
// changes request the person's approval followed while it waited (changesSuperseded), a row whose
// architect stopped with its finished tree (stoppedWithTree), and a child's catch-up while the
// child is out of the workflow by its status or its phase (record.InWorkflow), whose next launch
// writes a fresh one. A person's spec decision in either of the two cases a notice finishes
// undelivered because nobody will hold the role (its architect stopped with its finished tree, or
// will not hold its role again) goes to the controller instead (parkDecisionIn), and so does a
// notice of the issue pod's disk (tellControllerOfKeptPodIn).
// What the listener's answer to the publish then decides — a delivery the architect's session did
// not confirm, a holder that cannot take the payload, a forward the listener's own NATS grant
// denies, a notice the message bus stream refuses, a holder only unresponsive, a role nobody
// holds — is the re-hold policy's (noticeAnswered, notice_exceptions.go), which a role-lane
// exception of an earlier listener reaches by the same route (rehold). A listener of this release
// never answers that a session did not confirm a delivery (`receipt_timeout`): no session confirms
// a forward any more, since each session reads its own JetStream consumer and no plain NATS
// subscription, and every forward its stream did not store is `delivery_failed`, or, where the
// stream refused the message itself, the stream's 409, which only a listener that tells the
// stream's refusal apart answers, so `receipt_timeout` reaches the policy only from a listener of
// the deployed, older build, until that rollout finishes.
// The runner executes a row it leased from memory, so a row deleted under its lease since (a
// catch-up a newer ready dropped, or a changes request a clear of its generation dropped,
// errNoticeRowGone) is found gone in the tree's snapshot and finishes without a publish, and so
// does a catch-up a newer one superseded (catchUpSuperseded, read against the
// row's own issue as the snapshot holds it and its architect's claim as it runs now): the re-hold
// reads the claim from memory and writes its copy outside ApplyFact's lock, so it can lose the
// race to a ready and commit an older copy after the fresh catch-up. A catch-up that publishes
// records the telling and forgets the decisions it named (toldKept, settleTold), but for a kept
// approval that the told standing alone withheld from a text published under its key before that
// telling, which the delivery marks before each such publish (withheldKept), and whose row it
// leaves kept; one a newer catch-up superseded hands them to a fresh catch-up instead
// (supersededKeptIn), since the newer one was composed without them; one whose re-hold finds its
// architect stopped with its finished tree and its key told by no publish releases them with its
// end, in the re-hold's own transaction (reholdNotice), as its row's deletion would, so that the
// row, run again after a lost finish, holds nothing to hand over; one that finishes any other way
// leaves them claimed until its row's deletion releases them, for the architect's next ready to
// name. However the row ends, a catch-up that told its decisions in any run forgets them here
// rather than let its ending release what the architect has already heard.
//
// A row the wake pacing held to its turn (record.Notice.PacedAt) writes the line a wake writes,
// once, on the attempt that publishes it (noticeAnswered's wakeRan, notice_exceptions.go):
// running the row is the wake only if the architect is given the catch-up to read.
//
// An owner-step row ends its notice when its row finishes, told or not, in the finish's own
// transaction (finish, endRefused, finishOwnerStep), so no end of the row here can leave the end of
// its notice out. A told one has its mark written at the publish (ownerStepTold), before that end.
func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if err := r.deliverNotice(ctx, row, payload); err != nil {
		return err
	}
	return r.settleTold(ctx, row, payload)
}

// wakeRan is the one line a wake the outbox runs writes, where it runs: the catch-up a start row
// wrote in place of a launch, which the pacing held until the moment it reserved (workflow's
// claimReady). It is the shape internal/supervise composes for every wake of the daemon,
// prepended with the claim this one wakes (supervise.WakeRanMessage, WakeRanFields): the shape is
// what matters to its reader, since one grep over the daemon's log finds every wake of a restart
// or a plugin wave, whichever lane caused it, and counts the wakes of a minute against the rate
// and burst each line names. The claim is the architect the catch-up goes to, the architect of
// the row's own issue (noticeArchitect; QueueCatchUp writes the row on that issue), spelled as a
// machine's own lines spell a claim, since this logger is the runner's and carries no claim of its
// own — where a machine's logger carries one already, which is why the field is this caller's to
// add.
//
// The line is written on the attempt that publishes, and so once for the row: a row that waits
// behind an earlier notice of the same architect (errNoticeWaits, wait.Until), finds its role
// topic unheld, or meets a transient publish failure runs again on its backoff, and a line per
// attempt would count one wake many times in the minute it lands in (scripts/wake-windows.py
// counts every paced line and builds a window for each).
//
// How long the wake waited is the row's own record, not a clock and not its next_at: the notice
// carries both the moment the pacing let it out and the moment its hold began, so PacedAt less
// PacedFrom is what the pacing held this wake for, whatever a retry since has written into
// next_at (record.Notice.PacedAt, PacedFrom, the store's RetryOutbox). The pair is one clock's:
// the row's created_at is the database's now() at the start of the fact's transaction, so a wake
// read against it would be the engine's clock less the database's. A row the pacer let straight
// out — the first wake of a wave, let out at the instant it joined, after the commit of the fact
// that wrote it — waited no turn (record.Notice.PacedTurns 0), and its line names no wait: the
// time from the write to the join is that transaction's and its commit's, not a wait of the
// pacing's. Its PacedAt is still the real let-out moment (record.ReleaseHeldCatchUp), so the
// turn's lateness the line reads from the let-out to this publish counts none of the commit
// either. It waited nothing and says so, as supervise's line does; reading the wait from the
// runner's clock instead would call every such row held, by however long the lane took to pick it
// up.
//
// The pace the line names is the one the daemon holds its machines to (supervise.WakePace, set in
// openSupervision), the rate and the burst alone. The queue is the pacer's second, which every
// catch-up waits in (catchUpPacing, dispatch://INFRA-5682 R2), and the turns are the ones its
// let-out recorded on the notice (record.Notice.PacedTurns), which a re-held copy keeps. A
// catch-up carries no message, so the line never says it came late for one. A test that builds
// the runner by hand over a supervisor with no pace reads the pacing off, which is that line's
// own reading of it.
//
// A catch-up that waited in the queue names what a machine's paced launch names of its wait
// (supervise.WakeWait): the due time its join was given, the wakes that
// passed it and that left ahead of it, and its turn's lateness, which its let-out recorded on the
// notice (record.Notice.PacedDue, PacedPassedBy, PacedLeftAhead, PacedLate), against the moment
// its work starts, which for a catch-up is this publish, read from the runner's clock now.
func (r *outbox) wakeRan(row record.OutboxRow, notice record.Notice) {
	architect, _ := claim.NewToken(r.project, row.Issue, claim.RoleArchitect)
	pace := r.supervisor.deps.WakePace
	var waitedFor time.Duration
	if notice.PacedTurns > 0 {
		waitedFor = notice.PacedAt.Sub(notice.PacedFrom)
	}
	fields := append([]any{"claim", string(architect)},
		supervise.WakeRanFields(supervise.WakeCatchUp, true, waitedFor,
			wakepace.Let{At: notice.PacedAt, Queue: wakepace.Second, Turns: notice.PacedTurns, Late: notice.PacedLate}, "", false, pace.Rate, pace.Burst,
			supervise.WakeWait{DueAtJoin: notice.PacedDue, PassedBy: notice.PacedPassedBy, LeftAhead: notice.PacedLeftAhead, RanAt: r.now()})...)
	r.log.Info(supervise.WakeRanMessage, fields...)
}

// deliverNotice is the notice executor's own work: routing the notice, publishing it, and settling
// what a catch-up that will never publish named. Its endings are notice's to read.
//
// A changes request the person's approval followed finishes first, with nothing published and
// one line that names the approved version (stillOwed's changesSuperseded): the workflow
// asked when it queued the notice (workflow's tellChanges), but a row waits here while its
// architect's pod is released or relaunching, and a copy a listener's report queued again
// (reholdNotice) comes through here too, so the delivery asks again on every attempt. It comes
// before the routing because nothing after it can make the request the person's word again: a
// released pod is not woken for it (wakeForDelivery), a later notice of the same architect, the
// approval's own design-approved notice among them, is not held behind it (earlierNoticeFor),
// and a tree whose architect stopped with it would not relay it to the controller either
// (parkDecisionIn also asks workflow.NoticeSuperseded). One window is left: an approval that commits
// between that read and the publish, which reaches the architect after the request it answered.
//
// A catch-up is published as the issues its architect owns stand at its row's first publish
// attempt, not as they stood when the row was queued: that attempt's one read of the tree composes
// it again for the row's own issue (readNoticeTree, workflow.TreeCatchUp: a root's whole tree, a
// child's own issue and every issue under it), and its record half (record.CatchUpTree) is
// replaced whole with what that read states, as the notice's Reason is, so a gate registered or an
// issue added while the row waited reaches the architect with the catch-up. A later attempt of
// the row does not compose it again and sends what the first sent (firstPublish), so the retry of
// a publish the listener may have stored is the same message and wakes the architect no second
// time. The Reason keeps in front of it the sentence of what the architect's last process ended
// that the row was queued with (record.CatchUp.Relaunch), which stays the row's. Decided is written
// again in that read from the decisions the row claimed, each asked of the gates as they stand then
// (workflow.SupersedingApproval), so a decision that stopped being the person's word while the row
// waited is not named. The order is the fence's:
// whether a newer catch-up supersedes this one (catchUpSuperseded) is read on the payload as the
// row holds it, before anything is replaced, because the fence compares the row's Generation and
// Launch with the row's issue and its architect's claim as they are now, and a payload composed
// from the issue now would compare the issue with itself and never be superseded. So Generation and
// Launch stay the row's. So does Kept: the row's own queueing claimed those decisions for this row
// (workflow.EnqueueNaming), and the settling that follows the publish (settleTold, supersededKeptIn)
// is keyed to what the row claimed, not to what a read at delivery would name. The one thing the
// settling takes from the read is whether Decided leaves out the kept approval because the told
// standing alone withholds it (recomposedCatchUp.withheld). That is marked under the key before
// the publish of the attempt that composes the text, until the key is told (withheldKept, which
// says why the mark does not wait for the answer).
func (r *outbox) deliverNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	if r.notices == nil {
		return errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("notice executor has no claim supervisor")
	}
	issue, tree, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without publishing: its row was deleted under its lease", "row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		return r.noReaderNoticeGone(ctx, row, payload)
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue,
			"version", payload.Version, "approved", superseded.approved)
		return noticeEndedLocally{}
	}
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		return r.endNoticeLocally(row, payload, "not delivered: the issue has no architect the notice can reach")
	}
	if err != nil {
		return err
	}
	// A catch-up goes to the architect of its own issue and to no other (noticeArchitect), so it is
	// judged against that architect's claim and that issue's generation: a child's catch-up is
	// superseded by the child's architect's later launch, never by its tree root's.
	architect, err := noticeArchitect(tree.project, tree.issues, issue, payload, r.holdsItsRole)
	if err != nil {
		return fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	var withheld bool
	if payload.CatchUp != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return err
		}
		held := view.Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			// A row that published before told what it named and settles after this run
			// (settleTold); one that never published hands the decisions it names to a fresh
			// catch-up, since the newer catch-up was composed from what nobody claimed and left
			// them out. A catch-up that names none hands nothing over. The hand-over commits only
			// under the lease that ran the row (leasedSettle).
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.leasedSettle(ctx, row, settleLocks{kept: true, handOver: true}, func(ctx context.Context, tx pgx.Tx) error {
					return r.supersededKeptIn(ctx, tx, row.ID, told)
				}); err != nil {
					return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row.ID, tree.root.Key, err)
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return noticeEndedLocally{}
		}
		// A child out of the workflow (record.InWorkflow: by its status, or done, as a parked child
		// stays when a person writes a running status on it without a todo) has its architect
		// suspended or retired with its launch and its generation kept, so nothing supersedes the
		// row. It finishes here, before any publish, since no ready queues a catch-up while the
		// child is out of the workflow (workflow's claimReady, the same rule) and its next launch
		// writes a fresh one. A root's catch-up is not judged by this check: besides the endings
		// every notice has, it ends when a newer one supersedes it (catchUpSuperseded, above), when
		// its architect stopped with its finished tree (stoppedWithTree, below), or when no session
		// holds its role and its claim will not hold it again (noticeAnswered's architectEnded).
		if !claim.IsTreeRoot(issue.Key, issue.Tree) && !record.InWorkflow(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return noticeEndedLocally{}
		}
		if recomposed != nil {
			delivered := *payload.CatchUp
			delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
			payload.CatchUp, payload.Reason = &delivered, recomposed.reason
			withheld = recomposed.withheld
		}
	}
	// The architect whose stop_task stopped the task is answered by its own call, so a
	// task-stopped notice that names it finishes here, and the one the issue's notices reach is
	// told only when that is another claim (record.Notice.StoppedBy). Published keeps the field,
	// so a re-held copy is judged the same way.
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return noticeEndedLocally{}
	}
	// An owner-step names the run of the acceptance it tells (record.Notice.OwnerStep), and a run
	// that ended, or an issue that a hold or a move took off its acceptance, makes it stale: it
	// finishes undelivered with one line, before it wakes anyone (ownerStepRuns). The Reason of one
	// that runs is the whole task of the owner's acceptance as the workflow composed it (workflow's
	// tellOwner), and a later version of the plan can change the text of its task's block while the
	// row waits, so the Reason takes the text the plan in force gives at the row's first publish
	// attempt for the run's own task (record.NoticeStep.Task) in its owners part (withTextInForce)
	// before Published, and that publish and the copy noticeAnswered holds again carry one text. A
	// later attempt sends what the first sent (firstPublish), and reads no text. A notice records no
	// generation (record.Notice), so the read is held to the issue's generation as readNoticeTree
	// read it at the start of this delivery, before ownerStepRuns' own read; a new generation ends
	// the run, so a notice of an earlier generation is stopped by that run check. A failed read
	// retries the row rather than publish the text the Reason was composed with.
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return noticeEndedLocally{}
		}
		if row.FirstPublish == nil {
			if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, issue.Generation, payload.OwnerStep.Task, payload.Reason, nil); err != nil {
				return fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
			}
		}
	}
	// A row waits here while its architect's pod is released or relaunching, and a re-held copy
	// comes through here too, so every attempt asks again, of the issue as the read that routed it
	// holds it (treeSnapshot.phaseRead). A notice no longer true of its issue finishes with one line
	// before anything wakes its architect, and ends no record (endNoticeLocally): a close-wait
	// notice is never the notice of a pod no path can read. Its finish is the local end of its
	// logical notice (noticeEndedLocally), so no later report of an earlier publish holds it again.
	if read := tree.phaseRead; read != nil && !read.holds {
		r.log.Info("outbox notice finished without publishing: its issue left verifying",
			append([]any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue}, read.fields()...)...)
		return noticeEndedLocally{}
	}
	notice, key := payload.Published(row.ID)
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return err
	}
	lingers := tree.root.Lingers()
	stopped := stoppedWithTree(lingers, held)
	if lingers && !stopped && held.ProjectReleased() {
		// A released architect may still own its role without a live session. Only a
		// boot start, such as for an open retrospective, can make it hear this notice.
		until, starts, err := r.bootStartComing(ctx, held)
		if err != nil {
			return err
		}
		if starts {
			return fmt.Errorf("%w: %w", errNoticeWaits, bootStartWait("a notice of "+row.Issue, held, until))
		}
		stopped = true
	}
	if stopped {
		if err := r.endUndeliveredNotice(ctx, row, tree.root.Key, payload, notice, key, architect, "it stopped with its finished tree"); err != nil {
			return err
		}
		r.log.Info("outbox notice finished undelivered: its architect stopped with its finished tree",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "state", held.State, "stopping", held.Stopping)
		return r.endNoticeLocally(row, payload, "not delivered: its architect stopped with its finished tree")
	}
	// A notice whose owning architect's pod was released is that architect's still (holdsRole),
	// and this is the wake that brings it back for it: the row waits on its backoff, as it waits
	// for an architect that is relaunching, and publishes once the woken session holds its role.
	// A launch of the architect the wake pacing holds is waited for until it runs, the claim read
	// again at its turn or parkedWakeBound on, whichever comes first (parkedWait). An architect
	// the daemon's boot starts after a project release is waited for too, and woken by nothing
	// here. Each wait says which it is (wakeForDelivery), and each is a notice held for its
	// architect still (errNoticeWaits). The notice's wait is routine (wait.Routine) exactly when
	// wakeForDelivery's is (wait.OnlyRoutine): errNoticeWaits carries no mark of its own, so a
	// parked launch's wait, or a release's or a queued start's, wrapped beside it unmarked would
	// read as a wait that is not routine, and settle would log it as a warning at every attempt
	// from waitWarnAttempts on.
	if err := r.wakeForDelivery(ctx, architect, "a notice of "+row.Issue, row.HeldByPause); errors.Is(err, wait.ErrWaiting) {
		waits := fmt.Errorf("%w: %w", errNoticeWaits, err)
		if wait.OnlyRoutine(err) {
			return wait.Routine(waits)
		}
		return waits
	} else if err != nil {
		return err
	}
	if earlier, due, held := earlierNoticeFor(tree, architect, r.holdsItsRole); earlier != 0 {
		// A catch-up the wake pacing still holds in its queue has no moment of its own
		// (earlierNoticeFor's held, record.CatchUpIsHeld), so this row waits for the pacer's
		// estimate of its place (catchUpPacing.estimate), or parkedWakeBound where that comes
		// first (parkedWait): a change to the queues or to the pace can move the estimate earlier
		// or later, and a held row with no place yet has none, so the row reads again within the
		// bound.
		if held {
			estimate := r.catchUps.estimate(earlier)
			if !estimate.After(r.now()) {
				estimate = r.now().Add(parkedWakeBound)
			}
			return r.parkedWait(estimate, fmt.Sprintf("%s's notice row %d waits behind its catch-up, row %d, which the wake pacing holds",
				architect, row.ID, earlier))
		}
		// The row the fence holds this one behind is due at a known moment when the wake pacing
		// holds it: the moment the pacing reserved for a catch-up (record.Notice.PacedAt), or its
		// next read of the architect's parked launch, at most parkedWakeBound out (parkedWait).
		// This row runs once, then, rather than climbing its backoff to it — over a hold of tens
		// of minutes that is a Warn every attempt from the seventh (settle), about one wake's
		// worth of noise per architect in a wave. The hold itself is right: it keeps the
		// architect to the one wake its catch-up is.
		if now := r.now().UTC(); due.After(now) {
			return wait.Until(due, fmt.Sprintf("%s's notice row %d waits behind its row %d, due at %s",
				architect, row.ID, earlier, due.Format(time.RFC3339)))
		}
		return fmt.Errorf("%w: %s's notice row %d waits behind its row %d", errNoticeWaits, architect, row.ID, earlier)
	}
	if withheld {
		if err := r.withheldKept(ctx, tree.root.Key, key); err != nil {
			return err
		}
	}
	// The owner's claim is read before the publish of an owner-step, and the publish answers the
	// session the listener forwarded it to; which of the two the step's run records is
	// ownerStepTold's.
	var told supervise.Claim
	if payload.OwnerStep != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return err
		}
		told = view.Claim
	}
	// Keep the key actually sent, including on a retry, so exceptionNotice can recognize a
	// report of this store's publish after the daemon restarts.
	publishKey := payload.PublishKey(row)
	if first := row.FirstPublish; first != nil {
		publishKey = first.DedupeKey
	}
	if err := store.KeepPublishedNoticeKey(ctx, r.pool, publishKey); err != nil {
		return fmt.Errorf("keep the key of the notice for %s before its publish: %w", row.Issue, err)
	}
	recipient, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(architect),
		noticeSummary(payload.Kind, row.Issue), notice, publishKey)
	if published == nil && payload.OwnerStep != nil {
		if err := r.ownerStepTold(ctx, row.Issue, *payload.OwnerStep, told, recipient); err != nil {
			return err
		}
	}
	return r.noticeAnswered(ctx, row, payload, tree, architect, published)
}

// roleMessage publishes one message to a role's topic, keyed by the row so a retried row is one
// delivery (record.RoleMessage). A role with no live holder and no wake coming is told nothing and
// the row is done: the message reports a moment - a head's checks as they settled - that has passed
// by the time anyone claims the role, so waiting would retry forever for a message that is stale
// when it lands. A holder that refuses the message's delivery mode (notify.ErrRefusedByHolder),
// the listener's own NATS grant denying the forward (notify.ErrPublishDenied), the message bus
// stream refusing the message itself (notify.ErrStreamRefused), and every other answer the
// listener gives the message however often it is sent (notify.FinalRefusal: a 4xx except a 408,
// any 429, a complete coded 401 BROKER_TOKEN_NOT_ACTIVE whose exact presentation the broker token
// transport invalidated, and the 404 of a role with no live holder) end the row with one ERROR
// line, since each refuses every attempt until a session or an operator changes something: the run
// carries the answer to settle (roleRefusalEnd), and the row's finish logs the line once it commits
// (finishRefused). A message the listener refuses for itself (notify.ErrMessageRefused) ends the
// row at that run with one ERROR line and no follow-up (messageRefused, permanentRefusal,
// finishRefused). A holder that did not confirm in time (notify.ErrNotDelivered) is retried on the
// row's backoff. So is a holder the listener calls only unresponsive
// (notify.ErrHolderUnresponsive): its session is past the listener's live window but still holds
// the role, so the message is kept for it rather than dropped as a message to a role nobody holds.
//
// A role whose claim is released, and whom no wake is bringing back, ends the row before the
// publish, with no wake (record.RoleMessage says why). The claim is read from its machine's View,
// as wakeForDelivery reads it. One window is
// left: a release between this read and the publish, which the listener refuses (holder_lapsed)
// and wakes the role on. An outbox with no supervisor (a test's), or a role no machine of this
// daemon holds, neither ends the row before the publish nor waits, and publishes as before.
//
// One role with no live holder is waited for: a claim the daemon's boot starts after a project
// release (awaitsBootStart), which is not released (supervise.Claim.Released) and which nothing
// wakes. The release held the message for that role, and its session holds no topic until that
// start has brought it back and the session has taken its role, so the row waits as every other
// delivery for such a claim waits: while the wake pacing holds the start, on the parked launch's
// wait (launchParked), and otherwise with bootStartWait's sentence. It is published once the
// session holds the role again. That wait is read first, before the
// pause's debt below, so a row a pause held for a role the project release stopped since waits
// for the boot's start too rather than ending as a message to a role a takeover suspension holds.
//
// A row a project's pause held (record.OutboxRow.HeldByPause) is ended neither for its released
// claim nor for its role having no live holder while it is owed to its role (R4 of
// dispatch://INFRA-3759): a pause, not a release, took the session the message was for
// (store.StoppedByAPause), and without the pause the role would have had it. The row waits for the
// role to come back, and is published to the role's session once it is back. Its publish is what
// brings the role back: the listener answers that the role has no live holder
// (notify.ErrNoHolder), which for this row is a routine wait (wait.Routine), and reports the
// role's wake beside that answer, and the workflow's wake of a role the pause stopped is that
// pause's held wake, whose task says the pause stopped the session (workflow.WakeTask). The row
// takes no wake of its own, since a delivery wake resumes the role with no task. While the wake
// pacing holds the role's launch over no process, the row waits for that launch's turn
// (parkedLaunch, parkedWait), as a hook prompt does.
//
// The debt reads no ready: the woken agent says it is ready (supervise.SaidReady) before its
// plugin claims the role's topic, and the listener answers a publish in that gap as it answers the
// stopped session, so a live role is owed the row too. Nor does it ask which pause held the row: a
// second pause that begins before the role is back stops nothing of the released role but holds
// the row again, and its resume marks the row with that second pause. The row ends as any row once
// its publish reaches a holder. Which rows are owed, and the events alone that end the debt
// undelivered, are heldMessageOwed's, the one statement of the rule: the role is owed the row
// while its claim is not gone (supervise.Claim.Gone) or is released with an issue that can be
// woken. A row whose debt has ended takes the path above unchanged.
//
// A row whose role a wake is bringing back, or brought back, is owed to it too, and the one
// statement of that debt is wokenMessageOwed: a claim released with the wake's start queued, or
// launched under a wake and not gone. The woken role reads that wake's task alone, so a second CI
// settlement of the same head, which the queued start takes no second wake for, would otherwise end
// here undelivered while the role acts on the first. While the claim is released the row waits and
// publishes nothing, since a publish to a released role raises a wake the queued start already
// brings; once the claim is launched, a publish the listener answers with no holder waits for the
// session to hold its topic, as the paused row's does.
//
// A row waits while an older role message of its issue to the same role is in the outbox, so a
// role reads its messages in the order they were made, the owed rows above included.
//
// A conflict notice instead waits for the assigned owner's session and can wake its released
// claim while the conflict still applies (conflictRoleMessage and deliverHeld), and is not ordered
// with the other role messages.
func (r *outbox) roleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.notices == nil {
		return errors.New("role message executor has no Envoy publisher")
	}
	if payload.Conflict != nil {
		return r.conflictRoleMessage(ctx, row, payload)
	}
	// stopped is the pause of the stop under which the row is owed to its role, and 0 for a row
	// not owed.
	var stopped int64
	var woken bool
	var recipientRole claim.Role
	if r.supervisor != nil {
		// Role messages reach their role in the order they were made: each retries on its own
		// backoff, so a newer one, with fewer attempts, can come due before an older one still owed
		// to the role (heldMessageOwed, wokenMessageOwed), and the role would act on the older list
		// last. A row waits while an older role message of its issue to the same role is in the
		// outbox. It waits on nothing newer, so no two rows wait on each other. The read sits with
		// the debts' reads, which only a daemon that supervises its claims makes.
		var older bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			older, err = r.records.OlderRoleMessageQueued(ctx, tx, row.Issue, payload.Role, row.ID)
			return err
		}); err != nil {
			return err
		}
		if older {
			return wait.Routine(wait.Errorf("%s's role message for %s waits for an older role message to the role, which is still in the outbox",
				row.Issue, payload.Role))
		}
		held, err := r.heldClaim(ctx, nil, claim.Token(payload.Role))
		if err != nil {
			return err
		}
		recipientRole = held.Claim.Role
		if err := r.awaitsBootStart(ctx, held, row.Issue+"'s role message for "+payload.Role); err != nil {
			return err
		}
		if stopped, err = r.heldMessageOwed(ctx, row, held); err != nil {
			return err
		}
		// A released claim's debt is read before the publish, which would raise a wake the queued
		// start already brings; a launched claim's only once the listener answers that no session
		// holds the role's topic (below), so a row a live holder takes makes no wake-debt read.
		if stopped == 0 && held.Released() {
			if woken, err = r.wokenMessageOwed(ctx, held); err != nil {
				return err
			}
		}
		switch {
		case stopped != 0 || woken:
			if turn, parked := parkedLaunch(held); parked {
				return r.parkedWait(turn, fmt.Sprintf("%s's role message for %s, owed to the role, waits for the role's launch, which the wake pacing holds until %s",
					row.Issue, payload.Role, turn.UTC().Format(time.RFC3339)))
			}
			if woken && held.Released() {
				return wait.Routine(wait.Errorf("%s's role message for %s waits for the role, which a wake's queued start is bringing back",
					row.Issue, payload.Role))
			}
		case held.Released():
			r.log.Info("outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake",
				"row", row.ID, "issue", row.Issue, "role", payload.Role)
			return nil
		}
	}
	err := r.publish(ctx, row, notify.RoleTopicPrefix+payload.Role, payload.Body, payload.Body, record.OutboxPublishKey(row.ID, row.CreatedAt), recipientRole)
	if errors.Is(err, notify.ErrNoHolder) && stopped == 0 && !woken && r.supervisor != nil {
		held, readErr := r.heldClaim(ctx, nil, claim.Token(payload.Role))
		if readErr != nil {
			return readErr
		}
		if !held.Released() {
			owed, readErr := r.wokenMessageOwed(ctx, held)
			if readErr != nil {
				return readErr
			}
			woken = owed
		}
	}
	if errors.Is(err, notify.ErrHolderUnresponsive) {
		// A wait, not a failure: settle logs a wait.ErrWaiting at INFO, then DEBUG, and at WARN
		// from attempt waitWarnAttempts on, rather than ERROR on every attempt, as the notice
		// executor's own unresponsive branch does (notice_exceptions.go).
		return wait.Errorf("%s's role message for %s waits for its holder, whose session the listener reports %s: %w",
			row.Issue, payload.Role, notify.StateUnresponsive, err)
	}
	if (stopped != 0 || woken) && errors.Is(err, notify.ErrNoHolder) {
		// A wait as well: the role is coming back for the row, the listener reporting its wake
		// beside this answer, or its session is up and has not claimed the role's topic yet. It is
		// routine (wait.Routine): the role's return ends it, or one of the debt's end events
		// (heldMessageOwed, wokenMessageOwed) does, so nobody has to act on it, and a return that
		// outlasts the backoff's climb to its cap, about two minutes, would otherwise be logged as a
		// warning at every attempt from the seventh (waitWarnAttempts).
		return wait.Routine(wait.Errorf("%s's role message for %s waits for the role's session to hold its topic: the role is coming back or has not claimed its topic yet: %w",
			row.Issue, payload.Role, err))
	}
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	refusal := classifyRoleRefusal(err)
	switch {
	case errors.Is(err, notify.ErrNoHolder):
		r.log.Info("outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
			"row", row.ID, "issue", row.Issue, "role", payload.Role, "error", err)
		return nil
	case errors.As(err, &refused):
		return newRoleRefusalEnd(err, "", func() {
			r.log.Error("outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
				"row", row.ID, "issue", row.Issue, "role", payload.Role, "holder", refused.Holder, "error", err)
		})
	case errors.As(err, &denied):
		return newRoleRefusalEnd(err, "", func() {
			r.log.Error("outbox role message finished undelivered: the listener's own NATS grant denied the forward",
				"row", row.ID, "issue", row.Issue, "role", payload.Role, "denial", denied.Message, "error", err)
		})
	case refusal != nil:
		return r.roleRefusalEndOf(refusal, "role message", "row", row.ID, "issue", row.Issue, "role", payload.Role)
	case err != nil:
		return fmt.Errorf("publish %s's message to role %s: %w", row.Issue, payload.Role, err)
	}
	return nil
}

// heldMessageOwed is the held role message's debt, and the one statement of it (R4 of
// dispatch://INFRA-3759, roleMessage): the pause of the stop under which role message row is owed
// to the role of claim view, and 0 where it is not owed. A row a pause held
// (record.OutboxRow.HeldByPause) for a role a pause stopped, the claim's newest stop that ended
// `stopped` (store.StoppedByAPause), whichever pause made that stop and whichever held the row,
// stays owed until the role holds its topic and the row's publish reaches it. The debt ends
// undelivered on these events alone:
//
//  1. a pod release of the issue recorded after that stop, or a release of it whose teardown gave
//     up on its record after that stop (store.StoppedByAPause);
//  2. a takeover suspension: the claim suspended by any source but the release, an operator's,
//     the daemon's and a root's own exit among them;
//  3. a failure;
//  4. a retirement;
//  5. the issue leaving the workflow, a lingering tree included: a released claim is owed only
//     while its issue can be woken (wakeableIssue), as the workflow's wake of a released role
//     reads it (workflow.wakeReleased).
//
// Events 2 to 4 leave the claim gone (supervise.Claim.Gone) and not released; every claim not
// gone, launch_uncertain among them, is on its way back or live. A later stop of the role that is
// still open, or that ended cancelled, taken over or failed, changes nothing; a later stop that
// ended `stopped` carries the debt itself, under its own pause and with its own pod-release
// comparison. A claim this daemon does not supervise has the zero view, whose issue is empty, and
// answers 0.
func (r *outbox) heldMessageOwed(ctx context.Context, row record.OutboxRow, view supervise.ClaimView) (int64, error) {
	if row.HeldByPause == 0 || view.Issue == "" {
		return 0, nil
	}
	if view.Gone() && !view.Released() {
		return 0, nil
	}
	pause, err := r.trees.StoppedByAPause(ctx, r.project, view.Issue, view.Token)
	if err != nil || pause == 0 {
		return 0, err
	}
	if view.Released() {
		if _, wakeable, err := r.wakeableIssue(ctx, view.Issue, view.Token); err != nil || !wakeable {
			return 0, err
		}
	}
	return pause, nil
}

// wokenMessageOwed is whether a role message row is owed to the role of claim view because a wake
// is already bringing that role back, or brought it back (roleMessage). A released claim is owed it
// while it has a resume a wake opened that has had no first turn yet (store.Store.OpenPodResume),
// which the wake's queued start holds. A launched claim, read only once the listener answered that
// no session holds the role's topic, is owed it while a wake brought it back
// (store.Store.WokenClaim) and it is not gone: the session claims its topic in a call of its own
// once its first turn starts, and makes that claim again, with no limit on its tries, while the
// listener answers it 503, so the row stays owed until the session holds its topic, as a paused
// role's held row does (heldMessageOwed). The debt ends undelivered when the claim is gone
// (supervise.Claim.Gone) and not released, when a released claim's resume closes with no first
// turn, as a later release closes it, and when a released claim's issue can no longer be woken
// (wakeableIssue), which is read only once its resume is open, so a row retried while no wake is
// coming costs one read. It ends delivered when a publish reaches the session. A claim this daemon
// does not supervise has the zero view and is owed nothing.
func (r *outbox) wokenMessageOwed(ctx context.Context, view supervise.ClaimView) (bool, error) {
	if view.Issue == "" || (view.Gone() && !view.Released()) {
		return false, nil
	}
	if !view.Released() {
		return r.trees.WokenClaim(ctx, r.project, view.Issue, view.Token)
	}
	if _, _, open, err := r.trees.OpenPodResume(ctx, r.project, view.Issue, view.Token); err != nil || !open {
		return false, err
	}
	_, wakeable, err := r.wakeableIssue(ctx, view.Issue, view.Token)
	return wakeable, err
}

// phaseEnded publishes the message of a phase-ended row (record.PhaseEnded) to the Envoy topic of
// the worker whose phase the admission pass ended when it moved a parent into awaiting_children
// (workflow's StopForChildren), the claim the row names, else that role's own token on the row's
// issue (record.ClaimOrOwn), and to nothing else. It is no architect notice: it carries one
// sentence of the daemon's own rather than a Notice, waits behind no other row of its issue (its
// own lane, record.LaneRoleMessage), and its recipient is the role the workflow named rather than
// whichever architect owns the issue. The message stops nothing it reaches: pi-envoy hands it to
// an Oh My Pi session at its next model turn and ends a running wait, the Claude Code bridge puts
// it in that session's inbox, and the role's turn, jobs and process run on.
//
// The row publishes with keep and names no source session, through the flow every kept role
// message takes (publishKeptToRole, which says what each answer does to the row). A listener before
// cybermonklabs/legion#5412 answers a topic with no live holder kept: it holds the message on the
// role's kept lane for one hour and hands it to the next session that holds the role live in that
// hour, and the row ends with one log line, since the listener is then the message's keeper. A
// listener from that change on refuses to keep a publish that names no source session, since no
// sender would be told if the copy expired, and answers notify.ErrNoHolder with nothing kept, so
// the row is the message's keeper and waits, tried again on its backoff, as a hook prompt's row
// does. That is what reaches a released role: the row's first attempt wakes the role's pod and
// waits, and the attempts after the resume has launched publish, the first of them before the
// woken session has claimed the role, and one after it delivers. The row's end, a claim that
// failed or was retired or an hour that passed with no wake coming (keptRoleMessageEnded), ends
// the row with the Info line "outbox phase-ended message finished undelivered: no live session
// holds the role" and the end's why, and no message on the issue names it, as one names an
// undelivered hook prompt: the role's next task from the daemon names its phase anyway. A role the
// daemon's boot starts after a project release is published nothing until its session holds the
// role again (deliveryWake's bootStart): the row waits for that start, which the wake pacing lets
// out in its turn, and its hour does not end it meanwhile (wakeComing).
//
// The row is not held for a holder as an architect's notice is held: publishKeptToRole says why a
// kept copy or a waiting row can reach a later round's session and what bounds it, and the phases
// the message names tell its reader which round it was for.
//
// A holder that did not confirm in time (notify.ErrNotDelivered) is a failure the ordinary retry
// can pass: it can take the message on the next attempt. A message the message bus stream refuses
// (notify.ErrStreamRefused), and every other answer the listener gives it however often it is sent
// (notify.FinalRefusal: a holder that does not advertise the delivery mode and a forward the
// listener's own NATS grant denies among them), end the row with one ERROR line: a retry would
// only repeat the refusal until a session or an operator changes something (publishKeptToRole).
func (r *outbox) phaseEnded(ctx context.Context, row record.OutboxRow, payload record.PhaseEnded) error {
	if r.notices == nil {
		return errors.New("phase-ended executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "from", payload.From, "to", payload.To}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the phase-ended message", noun: "phase-ended message", subject: "the end of " + row.Issue + "'s " + string(payload.From) + " phase",
		who: "the role", after: "the phase ended", took: "the message", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox phase-ended message finished: the listener keeps it for the role's next holder",
		fields: fields,
	})
	if ended != nil && ended.refusal == nil {
		r.log.Info("outbox phase-ended message finished undelivered: no live session holds the role", append(fields, "why", ended.why)...)
		return nil
	}
	if ended != nil {
		return ended.cause
	}
	return err
}

// retireStoppedTask runs a `retire_task` row (record.SuperviseRequest): the admission pass's move
// of a parent into awaiting_children stopped the phase its worker was in (workflow's
// StopForChildren), and the task that worker's claim holds for that phase goes — the claim the row
// names, else its role's own token (record.SuperviseRequest.ClaimOf)
// (supervise.Machine.RetireStoppedTask), so no relaunch, fresh session or wake during the wait,
// and no send after the return to that same phase, carries the stopped phase's work. It stops
// nothing and starts no phase. The one prompt it can lead to is the claim's untold record of what
// its last let-go ended, sent alone in place of the retired task that would have carried it
// (supervise's relaunchAfterDrop).
//
// A row of an earlier run finishes without acting, as every supervise row of one does, at the
// generation check supervise makes before it hands the row here. The phase is not fenced: the
// row names the phase the issue has left, and the machine retires only a task of that phase, that
// run and an entry no later than the row's, so the task of the return's own start is never one it
// takes. The machine is the pinned one (Supervisor.MachineOf): an evicted retired claim still
// holds its task in its row, so the row rebuilds its machine to retire it, and only a claim the
// store does not hold has no task to retire. A task on its way to the agent keeps the row
// (supervise.ErrTaskSending, a wait), which runs again once the send has settled.
func (r *outbox) retireStoppedTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if !found {
		return nil
	}
	defer release()
	retired, err := machine.RetireStoppedTask(ctx, payload.Phase, payload.Generation, payload.Entry)
	if err != nil {
		return fmt.Errorf("retire the %s task of %s's %s: %w", payload.Phase, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox retired the task of a stopped phase", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"phase", payload.Phase, "entry", payload.Entry, "held", retired)
	return nil
}

// retireLookTask runs a `retire_look` row (record.SuperviseRequest): the workflow ended a look of
// the issue's production check — a report of it, its bound, a hold its start met, a failed claim,
// a close of the check, a re-entry or a re-admission of its issue (workflow's retireLook) — and the
// task of that look goes from the claim the row names, else from the check role's own token
// (record.SuperviseRequest.ClaimOf, supervise.Machine.RetireLookTask), in whatever state that
// claim stands, suspended and failed included. It stops nothing and starts nothing. The
// machine's look fence alone decides:
// the claim's pending task goes only when it is that look's and its look no longer holds
// (record.LookHolds), a task a turn has taken is left to that turn's end, and every other task
// stays where it is. A Reported row also counts the look served by the claim and starts its prompt
// budgets again, whatever the claim holds.
//
// A claim the store does not hold has no task to retire, and the row finishes; an evicted retired
// claim's machine is rebuilt to retire its task (Supervisor.MachineOf). A task
// on its way to the agent keeps the row (supervise.ErrTaskSending, a wait), which runs again once
// the send has settled. The lines name the look by its number alone, never the look id or the
// task (R3 of dispatch://INFRA-3518).
func (r *outbox) retireLookTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if !found {
		r.log.Info("outbox look retirement finished without acting: the store holds no claim of the check's role", "row", row.ID,
			"issue", issue.Key, "role", payload.Role, "look", payload.CheckLook)
		return nil
	}
	defer release()
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	retired, err := machine.RetireLookTask(ctx, look, payload.Reported)
	if err != nil {
		return fmt.Errorf("retire the task of look %d of %s's production check from its %s: %w", payload.CheckLook, row.Issue, payload.Role, err)
	}
	r.log.Info("outbox ran the retirement of an ended production check look's task", "row", row.ID, "issue", issue.Key, "role", payload.Role,
		"look", payload.CheckLook, "reported", payload.Reported, "retired", retired)
	return nil
}

// hookPrompt publishes the words of a hook-prompt row (record.HookPrompt) to the Envoy topic of
// the role the deployment's hook named: the claim the row names (record.HookPrompt.Claim), which
// the workflow read as the worker on that role's step, or, for a row that names none, the role's
// own token (record.ClaimOrOwn); and to nothing else. The row is the daemon's own facts of the
// firing — the hook, the move back and the counts — and then the deployment's own words for the
// round that move back opened, unchanged (record.HookPrompt.Message). It rides the role-message
// lane (record.LaneRoleMessage), so it waits behind no other row of its issue and reaches the role
// while that round is the round the role works. It stops nothing it reaches: the session takes it
// at its next model turn, and the role's turn, jobs and process run on.
//
// The row publishes with keep and names no source session, since the daemon is none, through the
// flow every kept role message takes (publishKeptToRole, which says what each answer does
// to the row). A listener that keeps such a publish for a role no live session holds answers it
// kept, holding the prompt on the role's kept lane for one hour for the next session that holds the
// role live, and the row ends with one log line, the listener being the prompt's keeper. A listener
// that refuses to keep it — the Envoy listener keeps nothing for a publish naming no source
// session, since no notice of an expired copy could reach its sender — answers notify.ErrNoHolder,
// and the row is then the prompt's keeper: it waits on its backoff while a session of the role can
// still come within keptRoleMessageHoldBound of the later of the row's making and the role's last
// ready (keptRoleMessageEnded), or while a wake of the role is coming. Its end, a claim that failed
// or was retired or an hour that passed with no wake coming (keptRoleMessageEnded), is a failure no
// retry repairs, which finishes the row undelivered with a message on the issue (permanentRefusal,
// finishRefused, tellHookPromptUndelivered). A released role's woken session is the next holder
// either way: the row's first attempt wakes the pod and waits, and the attempts after the resume
// has launched publish, the first of them before the woken session has claimed the role. A role
// the daemon's boot starts after a project release is published nothing until its session holds
// the role again (deliveryWake's bootStart): the row waits for that start, which the wake pacing
// lets out in its turn, and its hour does not end it meanwhile (wakeComing). The release holds the
// row itself until that boot (record.HeldByProjectRelease), unrun and with no attempt counted.
//
// The hook wrote its words for this round, and nothing repeats them: the move back they were
// written for has been made, and no later task of the daemon's carries them, so the kept copy or
// the row is the prompt's one keeper. An unheld topic is besides the ordinary state for a role an
// issue has never had — the deployment's default hook writes a row for the reviewer, and the work
// of an issue may never have reached one — so a reviewer started inside the hour can be handed an
// earlier round's prompt: publishKeptToRole says why that is intended and what bounds it, and the
// move back and the counts the prompt names tell its reader which round it was for.
//
// A holder that did not confirm in time (notify.ErrNotDelivered) is a failure the ordinary retry
// can pass: it can take the prompt on the next attempt. A prompt the message bus stream refuses
// (notify.ErrStreamRefused), and every other answer the listener gives it however often it is sent
// (notify.FinalRefusal: a holder that does not advertise the delivery mode and a forward the
// listener's own NATS grant denies among them), end the row with one ERROR line and post the
// hook prompt's undelivered issue message (publishKeptToRole, finishRefused): a retry would only
// repeat the refusal until a session or an operator changes something. A prompt the listener
// refuses for itself (notify.ErrMessageRefused) is the one final answer that posts no such message:
// it ends with one ERROR line and no follow-up (messageRefused, finishRefused).
func (r *outbox) hookPrompt(ctx context.Context, row record.OutboxRow, payload record.HookPrompt) error {
	if r.notices == nil {
		return errors.New("hook prompt executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	ended, err := r.publishKeptToRole(ctx, row, token, keptRoleMessage{
		what: "the hook prompt", noun: "hook prompt", subject: "the " + payload.Hook + " hook's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the hook fired", took: "it", role: payload.Role, message: payload.Message(row.Issue),
		kept:   "outbox hook prompt finished: the listener keeps it for the role's next holder",
		fields: []any{"row", row.ID, "issue", row.Issue, "hook", payload.Hook, "role", payload.Role, "claim", string(token), "count", payload.Count},
	})
	if ended != nil {
		if ended.refusal != nil {
			ended.why = ended.refusal.hookWhy()
		}
		return &keptRoleMessageUndelivered{what: ended.what, why: ended.why, cause: ended.cause}
	}
	return err
}

// capPrompt publishes a kept prompt to one agent of a task (record.CapPrompt) to the Envoy topic of
// the claim the row names, the worker on that agent's step, and to nothing else. The workflow writes
// one for the head of an input task to an implementation task that reads it (workflow's
// tellInputHead), and for a rejected review to its reviewer or to the implementation tasks it
// failed (workflow's clarifyAttestationFailure, and the workflow core's late review report). Each
// asks that agent for work or
// tells it what its work reads, so it must reach the agent: it publishes with keep and names no
// source session, through the flow every kept role message takes (publishKeptToRole, which says
// what each answer does to the row). A role whose pod an idle release took is woken, and the
// attempts after the resume has launched publish to its woken session; a role no session holds yet
// makes the row its keeper for up to an hour after the later of the row's making and the role's
// last ready (keptRoleMessageHoldBound, keptRoleMessageEnded). It rides the role-message lane
// (record.LaneRoleMessage), so it waits behind no architect notice of its issue, and it stops
// nothing it reaches.
//
// The row's end, a claim that failed or was retired or an hour that passed with no wake coming
// (keptRoleMessageEnded), ends the row with the Info line "outbox cap prompt finished undelivered:
// no live session holds the role" and the end's why, as a phase-ended message's end does, and posts
// nothing on the issue. A prompt the message bus stream refuses (notify.ErrStreamRefused), and
// every other answer the listener gives it however often it is sent (notify.FinalRefusal), ends
// the row with one ERROR line, as every kept role message's does (publishKeptToRole).
func (r *outbox) capPrompt(ctx context.Context, row record.OutboxRow, payload record.CapPrompt) error {
	if r.notices == nil {
		return errors.New("cap prompt executor has no Envoy publisher")
	}
	fields := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "claim", payload.Claim}
	ended, err := r.publishKeptToRole(ctx, row, payload.Claim, keptRoleMessage{
		what: "the task agent's prompt", noun: "task agent's prompt", subject: "the task agent's prompt for " + row.Issue,
		who: "the " + string(payload.Role), after: "the prompt was written", took: "it", role: payload.Role, message: payload.Body,
		kept: "outbox cap prompt finished: the listener keeps it for the role's next holder", fields: fields,
	})
	if ended != nil && ended.refusal == nil {
		r.log.Info("outbox cap prompt finished undelivered: no live session holds the role", append(fields, "why", ended.why)...)
		return nil
	}
	if ended != nil {
		return ended.cause
	}
	return err
}

// updateAsk publishes an update round's ask (record.UpdateAsk) to the Envoy topic of the claim the
// round's sweep asked, the claim the row names, else the row's role's own token on its issue
// (record.ClaimOrOwn), and to nothing else. The text is
// the sweep's, built for the round when it opened (supervise.UpdateTask), and it reaches a worker
// and the issue's architect alike: every role whose process runs in the pod loses that process
// when the round replaces the pod. It rides the role-message lane (record.LaneRoleMessage), so it
// waits behind no architect notice of its issue.
//
// It wakes nothing, where mergeQueueRemoval and mergeForwardMessage call wakeForDelivery first,
// and each kept role message its body, deliveryWake, through publishKeptToRole. The round does
// not ask a claim the daemon suspended (its own rule, a root's exit, an idle release, the project
// release, or an unknown source), and does not wait for it (the sweep's roundAsks). A claim a
// project's pause stopped is the one exception while the pause still keeps it (the sweep's
// podHolds.owes, roundClock.passesOver): the pause suspends it as released, and the round waits
// for it and the sweep asks it once its agent is ready.
// A row the sweep queued before any such suspension still runs, so the machine refuses the ask of
// every claim the daemon suspended, a claim the pause stopped included, before any publish
// (supervise.Machine.PublishUpdateAsk answers UpdateAskSuspended), and the row finishes with one
// line of its own. A publish would go to a role with no holder, and the Envoy listener raises a
// role wake for every publish to a role with no holder (packages/envoy/cmd/listener/confirmed.go,
// roleSend.noHolder). That wake would bring back a pod that an idle release took, or a role that
// the pause stopped, and the round brings back neither. A claim the project release stopped left
// its round in the write that stopped it (supervise's leaveRoundForRelease), so such a row
// finishes at the claim-round read below.
//
// An outbox row cannot be withdrawn, and the round it names can end while the row waits. So the
// row reads the claim before it publishes, through the machine's view as every other read of a
// claim here does (supervisedClaim), and finishes without a publish where the claim no longer
// records the row's round: the round ended, another round replaced it, or this daemon no longer
// supervises the claim. A role is never asked about a round that is not its own.
//
// The publish and the claim's ask mark are one step of the claim's machine
// (supervise.Machine.PublishUpdateAsk), whose comment holds the order and why it neither loses an
// ask nor gives one twice. In short: the machine's lock is taken without waiting, the claim is
// read under it, the ask is published, and the claim is marked asked only once the publish
// reached a session, all before the row can end. A machine whose lock is held is a wait: this
// issue's role-message lane runs one row at a time (record.LaneKey), and a Sandbox relaunch holds
// that lock for minutes, so waiting for it would hold every role message of this issue behind one
// decision. The row keeps its place, nothing was published, and its next attempt is the first
// publish. A claim an earlier ask of the round already reached is published nothing, so a second
// row of one round asks no role twice. A claim that holds an answer of the round is published
// nothing either (supervise.Machine.PublishUpdateAsk answers UpdateAskAnswered), and the row
// finishes with one line of its own: the sweep read the claim before the row ran, and the role
// answered in between. A claim the daemon suspended after it answered ends there too, on that
// line, rather than at UpdateAskSuspended.
//
// A topic with no live holder (notify.ErrNoHolder) is logged on one line and ends the row with
// nothing marked: the ask is lost, not given, and the sweep's next reading of the round asks the
// claim again (askRound). The round waits for every claim it asks until its bound, and a claim
// the ask never reached has nothing to answer: a fresh session that has not claimed its topic yet
// is the ordinary case, and a mark that counted such an ask as given would hold the round for an
// answer nobody was asked for. An ask the message bus stream refuses (notify.ErrStreamRefused),
// and every other answer the listener gives it however often it is sent (notify.FinalRefusal: a
// holder that does not advertise the delivery mode and a forward the listener's own NATS grant
// denies among them), end the row the same way, with one ERROR line, since a retry could only
// repeat the refusal, and the sweep's next reading of the round asks again. A message the listener
// refuses for itself (notify.ErrMessageRefused) ends the row at that run with one ERROR line and
// no follow-up (messageRefused, permanentRefusal, finishRefused), with nothing marked. Every other
// failure of the publish keeps the ordinary retry under the row's key: a holder that did not
// confirm in time, a holder the listener calls unresponsive, a 5xx, a transport error, a 408, any
// 429 and a broker-invalidated coded 401 can each go through on a later attempt. A mark the store
// did not take keeps the row too, and the next attempt writes it and publishes nothing.
//
// An ask of the round of the release this process runs (projectRelease.askRound) is published by
// publishReleaseAsk. One of that release once it finished, and one an earlier process left once
// the boot that ended its release lets it run, meets the claim-round read like any other, and
// since no claim records that round it finishes without a publish: no release would take the
// role's answer.
func (r *outbox) updateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk) error {
	if r.notices == nil {
		return errors.New("update ask executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("update ask executor has no claim supervisor")
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	topic := notify.RoleTopicPrefix + string(token)
	fields := []any{"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "claim", string(token), "role", payload.Role, "topic", topic}
	if hook := r.release.runningHook(); hook != nil && payload.Round == projectReleaseRound(hook.id) {
		return r.publishReleaseAsk(ctx, row, payload, *hook, token, topic, fields)
	}
	machine, found := r.supervisor.Machine(token)
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return err
	}
	if current := view.UpdateRound; !found || current != payload.Round {
		r.updateAskLeftRound(row, payload, token, current)
		return nil
	}
	outcome, err := machine.PublishUpdateAsk(ctx, payload.Round, func(ctx context.Context) (bool, error) {
		return r.publishToRole(ctx, row, record.UpdateAskKey(token, row.ID, row.CreatedAt), topic, payload.Role, payload.Message(row.Issue), "update ask",
			"outbox update ask finished undelivered: no live session holds the role", fields...)
	})
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("the ask of round %s for %s waits for its %s's machine, whose lock is held; nothing is published yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil && (outcome == supervise.UpdateAskDelivered || outcome == supervise.UpdateAskAlreadyDelivered):
		return fmt.Errorf("the ask of round %s for %s reached its %s, and the claim write that marks it asked is not made yet: %w",
			payload.Round, row.Issue, payload.Role, err)
	case err != nil:
		return fmt.Errorf("publish the ask of round %s for %s to its %s: %w", payload.Round, row.Issue, payload.Role, err)
	}
	switch outcome {
	case supervise.UpdateAskDelivered:
		r.log.Info("outbox update ask published to the role topic", fields...)
	case supervise.UpdateAskAlreadyDelivered:
		r.log.Info("outbox update ask finished without a publish: an earlier ask of its round reached the role", fields...)
	case supervise.UpdateAskOutOfRound:
		r.updateAskLeftRound(row, payload, token, machine.View().UpdateRound)
	case supervise.UpdateAskSuspended:
		r.log.Info("outbox update ask finished without a publish: the daemon suspended the claim", fields...)
	case supervise.UpdateAskAnswered:
		r.log.Info("outbox update ask finished without a publish: the role has answered its round", fields...)
	}
	return nil
}

// publishReleaseAsk publishes the ask of the project release this process runs, which rides an
// update-ask row (updateAsk) under the release's own round ("release:<id>", projectReleaseRound).
// No claim records that round: the release keeps its asks on its own record and writes no round
// column and no ask mark of a claim, so no pod update round reads it as its own. So the ask is
// published without the machine's step: no claim's round is read and no claim is marked asked. A
// publish that reached a session tells the release so (releaseAskHook.reached), which counts the
// role as asked only then, and only before its bound. A topic no live session holds is a wait
// until the release's bound, and the row is published again on its backoff: a role that said
// ready takes its topic only at its session's first turn or at the first-turn bound
// (supervise.SaidReady), and the release holds every delivery that would start that turn, so such
// an ask ended at once would leave the pod's work to be deleted with no session asked to push it.
// At or after the bound such a row finishes with its own line, and the release, whose pod's line
// keeps at the bound only the roles the ask reached and those that answered (passBound), leaves a
// pod whose line keeps none (takePod). A message the listener refuses for itself
// (notify.ErrMessageRefused) ends the row at that run with one ERROR line and no follow-up
// (messageRefused, permanentRefusal, finishRefused), as an update round's ask does, and so do the
// message bus stream's refusal and every other final answer (publishToRole), each with one ERROR
// line once the row's finish commits; every other failure keeps the ordinary retry.
func (r *outbox) publishReleaseAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk, asks releaseAskHook, token claim.Token, topic string, fields []any) error {
	r.log.Info("outbox update ask of the running project release; it is published without the claim's round", fields...)
	now := r.now
	if asks.clockNow != nil {
		now = asks.clockNow
	}
	waits := now().Before(asks.bound)
	noHolder := "outbox update ask of the running project release finished undelivered: no live session held the role by the release's bound"
	if waits {
		noHolder = "outbox update ask of the running project release waits: no live session holds the role yet"
	}
	published, err := r.publishToRole(ctx, row, record.UpdateAskKey(token, row.ID, row.CreatedAt), topic, payload.Role, payload.Message(row.Issue),
		"update ask of the running project release", noHolder, fields...)
	switch {
	case err != nil:
		return fmt.Errorf("publish the ask of round %s for %s to its %s: %w", payload.Round, row.Issue, payload.Role, err)
	case published:
		asks.reached(token)
		r.log.Info("outbox update ask published to the role topic", fields...)
	case waits:
		return wait.Errorf("the ask of round %s for %s waits for a session to hold its %s's topic, until the release's bound %s",
			payload.Round, row.Issue, payload.Role, asks.bound.UTC().Format(time.RFC3339))
	}
	return nil
}

// updateAskLeftRound is the one line of an update-ask row that finishes without a publish because
// the claim no longer records the row's round, current being the round it records now.
func (r *outbox) updateAskLeftRound(row record.OutboxRow, payload record.UpdateAsk, token claim.Token, current string) {
	r.log.Info("outbox update ask finished without a publish: the claim no longer records its round",
		"row", row.ID, "issue", row.Issue, "round", payload.Round, "pod", payload.Pod, "current", current, "claim", string(token), "role", payload.Role)
}

// workerToken is the claim of the worker on role's step of issue as the record holds it at the
// call, read in a standalone read-only transaction (store.ReadOnly around roleWorkerTx; the API
// reads the role's open run for a claim named by its issue and role, its workerToken). A step's
// agent can be a second agent of the role, on its own numbered claim, so the role's own token
// would reach the wrong agent.
//
// Its one caller is mergeQueueRemoval, which reads it while a merge-queue removal row runs, with
// that row's own issue (record.OutboxRow.Issue), for the merger's step, and delivers the row's
// message to that claim's Envoy topic (deliverHeld, under notify.RoleTopicPrefix). phaseEnded,
// hookPrompt and updateAsk publish to the claim their row names, else the role's own token, and
// roleDecline names the claim its workspace check names, else the role's own token, in the role
// message of a decline (record.ClaimOrOwn): none of them reads the record for it.
func (r *outbox) workerToken(ctx context.Context, issue string, role claim.Role) (claim.Token, error) {
	token, err := store.ReadOnly(ctx, r.pool, "read the claim that works its step", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		return roleWorkerTx(ctx, tx, r.records, r.project, issue, role)
	})
	if err != nil {
		return "", fmt.Errorf("the %s of %s: %w", role, issue, err)
	}
	return token, nil
}

// roleWorkerTx is the claim of the agent that works role's step of issue now, in project (a
// project token, claim.ProjectToken), read in tx from the issue's open runs
// (record.Store.OpenRuns) by workflow.RoleWorker's rule, which refuses a role whose open runs name
// two claims, for the daemon's reader that holds an issue's key and no read of its runs: the merge
// queue's message (workerToken).
func roleWorkerTx(ctx context.Context, tx pgx.Tx, records record.Store, project, issue string, role claim.Role) (claim.Token, error) {
	runs, err := records.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return "", fmt.Errorf("read the open runs of %s: %w", issue, err)
	}
	return workflow.RoleWorker(project, issue, role, runs)
}

// publishToRole publishes message to topic, the Envoy topic of one claim, the claim the row is for
// (notify.RoleTopicPrefix and the claim's token), under key, the one the caller names for row
// (record.UpdateAskKey), so a retried row is one delivery. It is the publish of updateAsk and
// publishReleaseAsk, with keep: false; each kept role message publishes with keep through
// publishKeptToRole, which also says how each executor that publishes to a role's topic answers
// the publisher.
//
// A topic with no live holder (notify.ErrNoHolder) is logged as noHolder at Info with fields, and
// the answer is false with no error: a pod update round's ask ends the row on it, and the running
// project release's ask waits for a holder until the release's bound (publishReleaseAsk). A final
// refusal is false with the answer as the run's end (roleRefusalEndOf), whose one ERROR line names
// noun and the answer's status and code once the row's finish commits (finishRefused). Every other
// failure is returned as the publisher gave it: a message the listener refuses for itself ends the
// row at that run with one ERROR line and no follow-up (messageRefused, permanentRefusal,
// finishRefused), and every other failure keeps its retry. The answer is true only when the
// publisher took the message, which with keep: false is a live holder's taking it and never a copy
// kept for a later holder: the release counts a role as asked on that answer alone
// (releaseAskHook.reached), and only a live session can act on its ask before the release's
// bound.
func (r *outbox) publishToRole(ctx context.Context, row record.OutboxRow, key, topic string, role claim.Role, message, noun, noHolder string, fields ...any) (bool, error) {
	err := r.publish(ctx, row, topic, message, message, key, role)
	if errors.Is(err, notify.ErrNoHolder) {
		r.log.Info(noHolder, append(fields, "error", err)...)
		return false, nil
	}
	if refusal := classifyRoleRefusal(err); refusal != nil {
		return false, r.roleRefusalEndOf(refusal, noun, fields...)
	}
	return err == nil, err
}

// controllerNotice publishes a controller notice row (record.ControllerNotice) to the role topic
// of the daemon's own project's controller (notify.RoleTopicPrefix and claim.ControllerToken), and
// to nothing else: the Notice it is, under the row's own key. Every kind goes there, and the
// daemon writes only the kinds named here (#4065): a root in triage handed to Legion (`triage`,
// admission); the slot wakes admission sends through wakeController, `slot-free` and `todo`, on
// which the controller runs its prioritization pass and its deployment's intake, and `tick`, its
// periodic wake (admit.Admission.wakeController and its callers say when; the tick alone carries
// `openCapabilities`, the deployment capabilities with no decision,
// admit.Admission.ReportCapabilities); a tree of the project that has stopped (`tree-stalled`,
// admit's tellStalledTrees, once for each stall); a root whose own architect is not taking the
// work the daemon states it is owed (`architect-stalled`, admit's wakeStalledArchitects, once for
// each arm and run of its tree); a person's decision on a tree Legion is not running
// (`parked-decision`, the outbox's parkDecisionIn and workflow's relayParkedDecision); a hold the
// tree's architect escalated (`held` with reason `escalated`, workflow's retryOrEscalate); a tree
// architect's own failed claim while its root is not done (`worker-died`, workflow's claimFailed),
// and the stall of that architect whose replacement failed its claim over a stop the runtime did
// not confirm (`worker-stalled`, the daemon's enqueueStallNotice), both because every other
// notice of the tree reaches that architect; a notice of an issue pod's disk whose owning
// architect will not hold its role again (`workspace-kept` and `workspace-taken`, the outbox's
// tellControllerOfKeptPodIn); an issue whose pod an update round cannot replace (`update-stalled`,
// the daemon's reconcilePodUpdates); a start the session store could not answer
// (`session-store-fault`, workflow's sessionStoreFault); a claim whose turns keep ending in a
// provider error (`provider-errors`, supervise's tellOfProviderErrors), which the issue's
// architect is told as well, unless the run is the tree root's architect's own, and a child's own
// architect's run is told to the architect above that child; a claim write the store refused for
// good (`claim-write-refused`, workflow's claimWriteRefused), once for each claim, generation,
// SQLSTATE and constraint, which reaches the architects a `provider-errors` notice reaches; a fail
// recorded on an issue that this release closed on its checks (`closed-check-failed`, workflow's
// tellClosedCheckFailed), which the controller routes as it routes any defect; a closed issue
// whose request for new
// work waits because the merge read found no merge (`merge-unread`, workflow's tellMergeUnread),
// sent once when the read ends with no answer and then once each UTC day while the request waits
// (workflow's tellEachMergeUnread); one of
// the controller's own programs its pod's memory guard ended (`memory-guard-kill`, workflow's
// controllerMemoryGuardKill, once for each kill); the messages the intake gave up, counted in one
// notice that waits a minute for
// the give-ups after its first (`intake-gave-up`, record's Postgres.GiveUpIntakeMessage), which
// the controller replays or discards (its replay_give_up and discard_give_up); and the operator's
// pause and resume of the project (`project-paused` and `project-resumed`, record.ProjectPause,
// queued in the store's Pause and Resume), of which the controller's own pause or resume tells it
// nothing. A free slot alone is no reason for the controller to take an issue: work reaches Legion
// only when a person hands it over.
//
// A relay of a person's changes request (record.ChangesRequest) is asked first whether its
// publish is still owed (stillOwed): the relay asked when it wrote the row (parkDecisionIn), but the
// row waits here for as long as the registered controller session does not hold the controller's
// role live (controllerHolds, below), and an approval that lands meanwhile would reach the
// controller as a request to act on. The read asks of the decision the row carries
// (record.RelayParkedDecision). A row deleted under its lease, which is what a clear of its
// generation does to a request the person's approval followed, and a request the approval followed
// each finish with nothing published and one line, the second naming the approved version. A
// request a clear found standing keeps its row while the clear deletes its gates, so that row is
// asked of the gates as they stand when it runs. One window is left, as in deliverNotice: an
// approval that commits between that read and the publish, which reaches the controller after the
// request it answered. Every other notice, a kept decision of any other kind among them, is
// published as it is, with no read.
//
// The notice is published only once the session that holds the project's controller registration
// is the controller role's live holder at the listener (controllerHolds), and without keep. Until
// then the row waits on its backoff, with no time bound, and a row that waited is published once
// the registered controller session holds the controller's role live, whatever its age. The rules
// that decide whether a controller row is written at all while no controller is registered stay
// with their writers (admit's wakeController, the pause's notice).
//
// The listener resolves the role at the publish itself (sendToRole,
// packages/envoy/cmd/listener/confirmed.go): it stores the notice on the live holder's own agent
// subject, which that session's consumer follows from its first registration, and answers 200,
// which finishes the row. The 200 is the stream's word that it stored the forward, not the
// holder's that it read it. A session that still holds the role reads it from its backlog, and a
// session that comes back under the same id after its process ended reads it there too. Once the
// role is another session's or no one's, the listener copies the role messages that session did
// not read to the role's kept lane, which hands each to the role's next live holder within the
// hour (packages/envoy/cmd/listener's role_takeover.go and role_keep.go); a session that takes the
// role while the old session's claim still stands is handed the old session's unread role
// messages of the hour before its claim. A kept-lane or takeover copy keeps the event id of the
// forward it copies, which the controller's plugin dedupes a copy on. The one loss left: a notice
// stored for a session whose claim the role claim reaper frees before any session takes the role,
// and that never comes back, reaches no one, and the next controller reads holds from the
// daemon's state at its start (`legion state` and Dispatch).
//
// A role with no live holder at the moment of the publish — a holder whose registration passed
// the live window since controllerHolds read it, or a role no session claims any more — is
// answered 404 and stored for nobody (keep false: notify.ErrHolderUnresponsive or
// notify.ErrNoHolder), and the row waits, as it waits on controllerHolds. Under `controller:
// daemon` the publish is also held to the launched controller claim's session (heldTopic), whose
// refusal, notify.ErrNoHolder, is the same wait: an operator's settle of that claim's name lets the
// next attempt through. Each wait is logged by settle as a wait, never as an Error at every
// attempt; controllerHolds says which of them turn into a warning.
//
// A notice the message bus stream refuses (notify.ErrStreamRefused) ends the row with one ERROR
// line naming the row, its issue, its kind, the topic and the stream's refusal: the stream refuses
// it however often it is sent, until an operator changes the stream. Every other answer the
// listener gives the notice however often it is sent (notify.FinalRefusal) ends the row the same
// way, its one ERROR line naming the answer's status and code (roleRefusalEndOf), but a notice the
// listener refuses for itself (notify.ErrMessageRefused), which ends with one ERROR line and no
// follow-up (messageRefused, finishRefused). Every other failure keeps the row's retry under its
// own key.
//
// The controller's plugin shows each publish to the session as Envoy delivered it; the daemon's
// read of a published notice (api's controllerNoticeRead) still answers a caller that asks.
// Before each publish the outbox records the notice as it will deliver it
// for the daemon's project (store.RetainControllerNotice), since the row is gone once the publish
// finishes it; a record that fails leaves the row to its retry, publishing nothing.
//
// A notice of an alert kind (record.ClassAlert) goes to the daemon's alert route: published there,
// keyed by its row, so the deployment's alert sink posts it once, and never to the controller, nor
// recorded for its read-back. A publish the topic refuses is the row's failure, and the row is tried
// again on its backoff rather than finished with the alert lost. A route with no topic reaches no
// person: the route writes the alert line and a line at ERROR, and answers alertline.ErrNoTopic,
// which finishes the row refused (permanentRefusal, finishRefused), logged at ERROR, never told to
// the controller.
//
// The topic the daemon published controller notices to before dispatch://INFRA-1585,
// notifications.legion.<project>.controller, is still readable at the listener for the daemons of
// other projects at earlier releases; this daemon publishes nothing there.
//
// A controller notice of a pod that no path can read (record.WorkspaceNoReaderNotice) writes its
// delivery, at this run's moment, on the controller's half of the store's record of that read
// (noReaderRecordEnded), the one word of how it ended that stays once its row is deleted; a write
// that fails fails the run, and the row runs again. It writes the reason a final refusal ended it
// in that refusal's finish (noReaderRefusalEnd). While it waits, it writes nothing.
func (r *outbox) controllerNotice(ctx context.Context, row record.OutboxRow, payload record.ControllerNotice) error {
	class, _ := record.ControllerNoticeClass(payload.Kind)
	if class == record.ClassAlert {
		// The key names the row's created_at as well as its id, for the reason
		// record.OutboxPublishKey gives: the alert sink posts one line for each key and UTC day,
		// and a store made afresh, restored or cloned counts its row ids on from a number the old
		// store already used.
		key := "outbox/" + strconv.FormatInt(row.ID, 10) + "/" + strconv.FormatInt(row.CreatedAt.UnixMicro(), 10)
		alert := alertline.Alert{Project: r.dispatchProject, Kind: string(payload.Kind), Issue: row.Issue,
			Role: string(payload.Role), Key: key, Text: alertText(record.Notice(payload))}
		if err := r.alerts.Deliver(ctx, alert); err != nil {
			return fmt.Errorf("deliver the %s alert for %s: %w", payload.Kind, row.Issue, err)
		}
		return nil
	}
	if r.notices == nil {
		return errors.New("controller notice executor has no Envoy publisher")
	}
	if _, asks := record.ChangesRequest(payload); asks {
		read := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := store.TransactWith(ctx, r.pool, read, func(ctx context.Context, tx pgx.Tx) error {
			return r.stillOwed(ctx, tx, row, payload)
		})
		args := []any{"row", row.ID, "issue", row.Issue, "root", payload.Root, "ref", payload.Ref,
			"version", payload.Version}
		var superseded changesSuperseded
		switch {
		case errors.Is(err, errNoticeRowGone):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"its row was deleted under its lease", args...)
			return nil
		case errors.As(err, &superseded):
			r.log.Info("outbox relayed changes request finished without publishing: "+
				"the person's approval followed it", append(args, "approved", superseded.approved)...)
			return nil
		case err != nil:
			return fmt.Errorf("read whether the changes request relayed for %s is still the "+
				"person's word: %w", row.Issue, err)
		}
	}
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		return err
	}
	topic := notify.RoleTopicPrefix + string(role)
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	marked := markedNotice{Notice: record.Notice(payload), Origin: noticeOrigin, Class: class, Key: key}
	var encoded []byte
	if first := row.FirstPublish; first != nil {
		key, encoded = first.DedupeKey, []byte(first.Payload)
	} else {
		var err error
		encoded, err = json.Marshal(marked)
		if err != nil {
			return fmt.Errorf("encode the controller notice for %s: %w", row.Issue, err)
		}
	}
	if err := store.RetainControllerNotice(ctx, r.pool, r.dispatchProject, row.ID, row.Issue, encoded, r.now()); err != nil {
		return fmt.Errorf("record the controller notice for %s before its publish: %w", row.Issue, err)
	}
	err := r.publish(ctx, row, topic, noticeSummary(payload.Kind, row.Issue), marked, key, claim.RoleController)
	refusal := classifyRoleRefusal(err)
	switch {
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return wait.Errorf("the controller notice for %s waits for a live holder of %s: %w", row.Issue, role, err)
	case refusal != nil:
		return r.roleRefusalEndOf(refusal, "controller notice", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "topic", topic)
	case err != nil:
		return fmt.Errorf("publish the controller notice for %s to %s: %w", row.Issue, topic, err)
	}
	return r.noReaderRecordEnded(ctx, row.Issue, row.ID, record.Notice(payload), store.NoReaderController, "", store.NoReaderDelivered)
}

// alertText is the text of the alert line a controller notice of an alert kind is written as: its
// reason, and, where the notice carries more than its kind, role and reason (an update round, a
// failure record), the whole notice as JSON after it, so the line holds everything the row did.
func alertText(notice record.Notice) string {
	rest := notice
	rest.Kind, rest.Role, rest.Reason = "", "", ""
	if reflect.ValueOf(rest).IsZero() {
		return notice.Reason
	}
	encoded, err := json.Marshal(notice)
	if err != nil {
		return notice.Reason
	}
	return notice.Reason + "\nnotice: " + string(encoded)
}

// controllerHolds is nil once the session that holds the project's controller registration is
// the live holder of role, the controller's role, at the Envoy listener (GET /v1/roles/<role>,
// notify.HTTPPublisher.RoleHolder), and a wait until then: no controller registered, a role no
// session claims, a holder the listener reads unresponsive or gone, or a holder that is another
// session than the registered one. A controller registers with the daemon before it claims its
// role (packages/pi-legion's controller-session.ts), so a fresh controller's notices wait the
// seconds its start takes. A read the listener did not answer, and one it refuses however often it
// is asked (notify.RoleLookupRefused), fail the attempt, which the row retries.
//
// The wait on a registered controller is the one settle logs at INFO, then DEBUG, and at WARN from
// attempt waitWarnAttempts on, which is the operator's sign that a registered controller does not
// hold its role. The wait on a project with no controller registered stays at DEBUG after its first
// attempt (wait.Routine): the controller liveness sweep already says so once per boot timeout
// (watchController, controllerNotRegistered), and every waiting row of such a project would
// otherwise repeat it each minute. Both retry on the outbox's own backoff (outbox.retry,
// fault.Backoff: one second, doubling to 64 s). A controller claims its role within the seconds
// its own start takes after its registration answers, which the first
// short retries catch; past that, a holder comes only when a controller session comes back or an
// operator starts a new one, which the 64 s cap waits for at one row read and one listener read a
// minute, so a notice reaches such a controller at most 64 s after it claims the role, and a row
// no controller holds never spins. The wait holds nothing else of the issue behind it: a
// controller notice is a board row, and the outbox holds a due row back only behind an older
// status write or branch of its issue (record's outboxInOrder) or a running lifecycle row
// (outboxLaneFree), so the issue's status writes, messages, other notices and lifecycle rows run
// as they come due.
func (r *outbox) controllerHolds(ctx context.Context, row record.OutboxRow, role claim.Token) error {
	if r.pool == nil || r.records == nil {
		return errors.New("controller notice executor has no store to read the registered controller from")
	}
	var session string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		session, err = r.records.ControllerSession(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		return fmt.Errorf("read the controller session the controller notice for %s is for: %w", row.Issue, err)
	}
	if session == "" {
		return wait.Routine(wait.Errorf("the controller notice for %s waits for a controller to register", row.Issue))
	}
	holder, state, err := r.notices.RoleHolder(ctx, string(role))
	if err != nil {
		return fmt.Errorf("read the holder of %s before the controller notice for %s: %w", role, row.Issue, err)
	}
	if holder != session || state != notify.StateLive {
		return wait.Errorf("the controller notice for %s waits for controller session %s to hold %s live (the listener names %s): sent before then, it reaches no live controller",
			row.Issue, session, role, holderNamed(holder, state))
	}
	return nil
}

// holderNamed is how a wait names the holder the listener answered for a role: the session and
// its state, or no holder at all.
func holderNamed(holder, state string) string {
	if holder == "" {
		return "no holder"
	}
	return fmt.Sprintf("holder %s, %s", holder, state)
}

// stateMessageBound is how large one message of the state lane may be as the listener's envelope
// carries it: 900 KB of its encoding as a JSON string (stateCarried), which leaves the envelope's
// own fields far more room than they take under the 1 MiB a NATS server takes whole by default. A
// transaction whose events would pass it is published as consecutive messages, split between
// events (stateEvents).
const stateMessageBound = 900_000

// stateAtLayout is how a state message writes when its transaction committed: RFC 3339 in UTC with
// the microseconds Postgres keeps, every digit written, so the same commit always reads the same.
const stateAtLayout = "2006-01-02T15:04:05.000000Z07:00"

// stateMessage is one message of the project's state lane (notify.StateTopic), whose contract is
// legionStateMessage (packages/contracts/src/legion-api.ts): the state events of one committed
// transaction in sequence order, or a run of them where the transaction's events are too large for
// one message (stateMessageBound). Project is the Dispatch project key and Run the id of the daemon
// run that wrote the rows, each lifted off the rows' payloads, which every row of one transaction
// carries alike; StateID is the id of the store the rows' sequences are counted in
// (record.StatePublication.StateID), read with the rows, which the state route serves as
// `daemon.stateId` (api.DaemonInfo.StateID); FirstSeq and Seq are the first and the last event's
// sequence, which the events run between with no gap; At is when the transaction committed
// (OutboxRow.StateAt), which every row of it shares (stateAtLayout); More is true on every message
// of a split transaction but its last, and absent from that last message and from every
// transaction that fits in one, so a reader applies a transaction's events only once the message
// without it has arrived. Each event is a stateEvent, encoded once: the encoding the message's size
// is counted on is the one published.
type stateMessage struct {
	Project  string            `json:"project"`
	Run      string            `json:"run"`
	StateID  string            `json:"stateId"`
	FirstSeq int64             `json:"firstSeq"`
	Seq      int64             `json:"seq"`
	At       string            `json:"at"`
	More     bool              `json:"more,omitempty"`
	Events   []json.RawMessage `json:"events"`
}

// stateEvent is one event of a stateMessage: one state row's payload with its project and run taken
// off, its sequence (OutboxRow.StateSeq) put on, and the kind the contract names it by. A change
// (record.StateChange) names its issue and each field the write moved; an admission
// (record.StateAdmission) carries the judged admission block (record.AdmissionBlock, including
// `p0Holders` and without `p0Bound`, which the state route adds separately); a boot
// (record.StateBoot) carries the settings and the schema version stateevent.Boot names.
type stateEvent struct {
	Seq           int64                     `json:"seq"`
	Kind          string                    `json:"kind"`
	Issue         string                    `json:"issue,omitempty"`
	Changes       []record.StateFieldChange `json:"changes,omitempty"`
	Admission     json.RawMessage           `json:"admission,omitempty"`
	Settings      json.RawMessage           `json:"settings,omitempty"`
	SchemaVersion *int64                    `json:"schemaVersion,omitempty"`
}

// stateEventOf is row's event, encoded, and the project and the run its payload names.
func stateEventOf(row record.OutboxRow, payload record.OutboxPayload) (json.RawMessage, string, string, error) {
	var event stateEvent
	var project, run string
	switch value := payload.(type) {
	case record.StateChange:
		event = stateEvent{Kind: "change", Issue: value.Issue, Changes: value.Changes}
		project, run = value.Project, value.Run
	case record.StateAdmission:
		event = stateEvent{Kind: "admission", Admission: value.Admission}
		project, run = value.Project, value.Run
	case record.StateBoot:
		version := value.SchemaVersion
		event = stateEvent{Kind: "boot", Settings: value.Settings, SchemaVersion: &version}
		project, run = value.Project, value.Run
	default:
		return nil, "", "", fmt.Errorf("outbox row %d is a %T, which is no state event", row.ID, payload)
	}
	event.Seq = row.StateSeq
	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, "", "", fmt.Errorf("encode the state event of outbox row %d: %w", row.ID, err)
	}
	return encoded, project, run, nil
}

// stateCarried is how many bytes encoded takes as the payload of the listener's envelope, a JSON
// string: encoding/json writes no control character and no raw <, > or & (it escapes them in every
// string and raw value), so writing its output as a string escapes exactly its quotes and its
// backslashes, each into two bytes.
func stateCarried(encoded []byte) int {
	return len(encoded) + bytes.Count(encoded, []byte{'"'}) + bytes.Count(encoded, []byte{'\\'})
}

// stateEvents publishes the state events of head's transaction, from head's own on, on the
// project's state topic (stateMessage, notify.StateTopic): as one message where they fit, and split
// as below where they do not. head is the project's lowest unfinished state row, the only one its
// lane can claim (record.Store's outboxInOrder): every state row of the project carries the bare
// Dispatch project key as its issue and runs on that one lane (record.LaneState).
// The rows that committed with head (record.Store.StateRowsAfter) hold the sequences that follow
// its own, and ride beside it, so Dispatch takes a transaction's events together and collapses a
// field one fact wrote twice (a pass's slot release and grant) to the value that committed. A
// transaction whose events pass stateMessageBound is split between events: the message ends before
// the event that would pass it, carrying `more`, and the rows after it are the next message, whose
// first row the lane claims once this message's rows are finished; the message that takes the
// transaction's last row carries no `more`, so a reader holds a split transaction's events until
// that message arrives. The head's event goes out whatever its size, so a row too large for any
// message is refused by the listener and dropped rather than held (finishRefused), and its event
// reaches Dispatch at the next whole read of the project. The store id every message carries
// (record.Store.StatePublication) is read in the transaction that reads the rows, from the counter
// row the head's own commit stepped, so it is there for any row the lane can claim.
//
// The message's key is the head's own (record.OutboxPublishKey), sent as the publish's dedupe_key.
// The listener stores a repeat under that key with identical bytes only once within its duplicate
// window. If Dispatch sees a repeat, it still skips sequences already applied for that stateId and
// run. Once the listener has taken the message, head and the rows published beside it are
// finished in one transaction fenced on head's lease
// (record.Store.FinishStateRows), which is why settle finishes no published state row itself; it
// finishes only a head the listener refused (finishRefused). The other rows are not leased, and
// are finished by their sequences instead: while head is unfinished the lane rule lets no runner
// claim them, and a runner whose lease on head lapsed, and was taken by another, finishes nothing,
// the other runner publishing the same message under the same key. A finish that does not commit
// is the row's failure and head runs again; one cut short by the daemon's stop is recorded on a
// bounded context of its own, as settle's is (settleContext), since the message was published.
//
// A publish that fails returns its error, and settle retries head on the outbox's backoff with its
// sequence, or finishes it, logged, where the listener refuses it the same way however often it is
// sent (permanentRefusal, finishRefused); record.OutboxLane's comment, in its paragraph on
// LaneState, says what each holds of the later rows.
func (r *outbox) stateEvents(ctx context.Context, head record.OutboxRow, payload record.OutboxPayload) error {
	if r.notices == nil {
		return errors.New("state event executor has no Envoy publisher")
	}
	var after []record.OutboxRow
	var published record.StatePublication
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if after, err = r.records.StateRowsAfter(ctx, tx, head); err != nil {
			return err
		}
		published, err = r.records.StatePublication(ctx, tx, head.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the state rows committed with outbox row %d: %w", head.ID, err)
	}
	if published.StateID == "" {
		return fmt.Errorf("outbox row %d is a committed state row of %s, and the project's counter holds no store id", head.ID, head.Issue)
	}
	first, project, run, err := stateEventOf(head, payload)
	if err != nil {
		return err
	}
	message := stateMessage{Project: project, Run: run, StateID: published.StateID, FirstSeq: head.StateSeq, Seq: head.StateSeq,
		At: head.StateAt.UTC().Format(stateAtLayout), Events: []json.RawMessage{first}}
	// The message's own fields are counted with the group's last sequence, which no message of the
	// group passes, and with `more`, which a message of the group may carry, so the count is never
	// short of what the message takes.
	frame := message
	frame.Events, frame.More = nil, true
	if len(after) > 0 {
		frame.Seq = after[len(after)-1].StateSeq
	}
	encodedFrame, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("encode the state message of outbox row %d: %w", head.ID, err)
	}
	size := stateCarried(encodedFrame) + stateCarried(first)
	for _, row := range after {
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		event, _, _, err := stateEventOf(row, decoded)
		if err != nil {
			return err
		}
		grown := size + 1 + stateCarried(event)
		if grown > stateMessageBound {
			// The rows from this one on are the transaction's next message.
			message.More = true
			break
		}
		message.Events, message.Seq, size = append(message.Events, event), row.StateSeq, grown
	}
	summary := fmt.Sprintf("%s state %d-%d", project, message.FirstSeq, message.Seq)
	if _, err := r.notices.Publish(ctx, notify.StateTopic(r.project), summary, message, record.OutboxPublishKey(head.ID, head.CreatedAt)); err != nil {
		return fmt.Errorf("publish the state events %d-%d of %s: %w", message.FirstSeq, message.Seq, project, withListenerRetry(err))
	}
	finishCtx, cancel := settleContext(ctx)
	defer cancel()
	if err := store.Transact(finishCtx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishStateRows(ctx, tx, head, message.Seq)
	}); err != nil {
		if errors.Is(err, record.ErrOutboxLeaseLost) {
			// Another runner holds head now, and publishes and finishes the same message.
			return nil
		}
		return fmt.Errorf("finish the state events %d-%d of %s once published: %w", message.FirstSeq, message.Seq, project, err)
	}
	return nil
}

// startRetry is the retry a start row asks of a failed or retired claim (supervise.RequestRetry):
// a new session where the row asks for one. A start a person's re-admission produced
// (record.SuperviseRequest.Readmission) hands that re-admission on (readmissionOf), which starts
// the hour of the claim's failed launches over once for each claim (supervise's takeReadmission):
// the next attempt of the same row hands the same re-admission and
// resets nothing. The retry carries the phase and run the row was queued for (work,
// supervise.StartWork), which the machine judges again under its lock.
func startRetry(token claim.Token, payload record.SuperviseRequest, work supervise.StartWork) supervise.RequestRetry {
	return supervise.RequestRetry{Claim: token, FreshSession: payload.FreshSession,
		Readmission: readmissionOf(payload), Start: work}
}

// readmissionOf is the person's re-admission a start row names (record.SuperviseRequest.Readmission)
// as the machine reads it (supervise.Readmission), the zero value for a row that names none.
func readmissionOf(payload record.SuperviseRequest) supervise.Readmission {
	if payload.Readmission == nil {
		return supervise.Readmission{}
	}
	return supervise.Readmission{Issue: payload.Readmission.Issue, Seq: payload.Readmission.Seq}
}

// checkerWakeEnded is the terminal-state fence for a wake between checks' looks. Such a wake
// never retries a failed or retired claim; a scheduled look still has its one-attempt retry.
// Read it before any start work and again at the final state decision, since the claim can end
// while the row runs.
func checkerWakeEnded(payload record.SuperviseRequest, state supervise.ClaimState) bool {
	return checkWaitStart(payload) && supervise.FailedOrRetired(state)
}

// finishCheckerWake ends a rejected wake's unfinished resume without inventing a first turn.
// Supervise rows share the issue's lifecycle lease, but retries run by next_at, not row id
// (record's outboxInOrder). A later accepted start can therefore precede this obsolete row.
// Its LastStartRow protects the resume once that start is accepted.
func (r *outbox) finishCheckerWake(ctx context.Context, row record.OutboxRow, issue string, token claim.Token,
	machine *supervise.Machine, reason string) error {
	if machine != nil && machine.Claim().LastStartRow > row.ID {
		r.log.Info("outbox obsolete checker wake finished; a newer start keeps its resume",
			"row", row.ID, "issue", issue, "claim", token, "reason", reason)
		return nil
	}
	kept, err := store.FinishRejectedWakeResume(ctx, r.pool, r.project, issue, token, row.ID, r.now().UTC())
	if err != nil {
		return fmt.Errorf("finish rejected checker wake row %d of claim %s: %w", row.ID, token, err)
	}
	r.log.Info("outbox checker wake finished without acting", "row", row.ID, "issue", issue,
		"claim", token, "reason", reason, "resumeKeptForNewerWake", kept)
	return nil
}

// waitForMarkedMergerStart keeps an unconditional merger resume from overtaking a queued marked
// start or superseding its first launch while that launch is still owed (Machine.SignOffLaunchOwed).
// That includes a launch the boot restores as launch_uncertain, and its release to queued until the
// boot's relaunch of it is decided. A claim that relaunch's decision leaves queued is owed no launch,
// so the row then runs as it would with no mark. The row stays retryable, with no phase fence of its
// own: an obsolete marked start can finish without acting and this row still resumes the claim.
// supervise calls this before every claim mutation, especially StartedBy and step preparation.
// An older supervise start does not chronologically hold another supervise start
// (record's outboxInOrder). Branch, teardown and slot holds still apply. This wait releases the
// lane for the marked start rather than waiting on a row held behind this one.
func (r *outbox) waitForMarkedMergerStart(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, token claim.Token) error {
	if payload.Op == "start" && payload.Role == claim.RoleMerger && payload.Generation == issue.Generation &&
		payload.Phase == "" && !payload.AfterSignOff && workflowStart(payload) {
		machine, found := r.supervisor.Machine(token)
		var queued bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = store.SignOffStartQueued(ctx, tx, row.Issue, token, payload.Generation)
			return err
		}); err != nil {
			return err
		}
		markedLaunch := found && machine.SignOffLaunchOwed()
		if queued || markedLaunch {
			return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
				fmt.Sprintf("start row %d of %s waits for the marked merger start to finish its launch", row.ID, issue.Key)))
		}
	}
	return nil
}

// wakeReason is the reason the worker lane gives a start a wake queued (supervise.Delivery.Reason):
// the wake's kind and its detail, "" for a start no wake queued, whose reason its delivery gives.
func wakeReason(kind, detail string) string {
	switch {
	case kind == "":
		return ""
	case detail == "":
		return "wake " + kind
	default:
		return "wake " + kind + ": " + detail
	}
}

// awaitFirstMessageTurn holds a first-message start's row (record.SuperviseRequest.FirstMessage),
// once the start ran, until its message starts a turn of the claim, c's turn after the row was
// made: until then the claim's starts that carry a phase or a task wait behind the row (store's
// outboxInOrder), so the message is the first thing the role reads. The wait is routine
// (wait.Routine): the turn ends it. It ends too once the message can no longer arrive, past
// firstMessageKeepBound from the row's making, whatever the claim's state: a reviewer whose pull
// request was recorded after the keep, or a launch the pause or the wake pacing held past it,
// starts with nothing to read, and its phase start must not wait for a turn that never comes. That
// release is logged at INFO, naming the row, the claim and its state, so an operator reads why the
// role's phase work went ahead without its first message.
func (r *outbox) awaitFirstMessageTurn(row record.OutboxRow, issue string, token claim.Token, c supervise.Claim) error {
	if c.LastTurnStart.After(row.CreatedAt) {
		return nil
	}
	if ends := row.CreatedAt.Add(firstMessageKeepBound); r.now().Before(ends) {
		return wait.Routine(wait.Errorf("first message for %s has not started a turn; its keep ends by %s",
			token, ends.UTC().Format(time.RFC3339)))
	}
	r.log.Info("first-message start released: its message's keep has ended and no turn started from it, so the claim's later starts run",
		"row", row.ID, "issue", issue, "claim", string(token), "state", string(c.State), "queuedAt", row.CreatedAt.UTC(),
		"bound", firstMessageKeepBound.String())
	return nil
}

// owedRowDropped tells the workflow core that the outbox is done with the start payload carries for
// it (record.SuperviseRequest.OwedEffect, an owe_task's or owe_entry's effect), where the row
// finishes without acting before it reaches a claim: of an earlier generation, a phase or an entry
// its role has left, an issue out of the workflow, a stopped task's role, a lingering tree, a stale
// wait-time, or an issue that left while its claim was stored. Such a start is no longer live, but
// the core still owes it until the outbox reports it (the core's queue: an owe leaves by delivery,
// a report or a withdrawal), and a later start of the same task at that place, role and claim (a
// re-admission's start of a mid-phase member, admit's startMidPhaseMembers) would be answered
// "already owed" and lost. The core has one event by which the outbox closes an owe,
// delivered, so it is the one sent; a row that reached its claim reports delivery only where the
// claim has the task (supervise's own report), and none of these rows did. A row that carries no
// owed effect tells the core nothing.
func (r *outbox) owedRowDropped(ctx context.Context, issue string, payload record.SuperviseRequest) error {
	if payload.OwedEffect == 0 {
		return nil
	}
	if err := r.owedDelivered(ctx, issue, core.EffectID(payload.OwedEffect), r.coreTime()); err != nil {
		return fmt.Errorf("tell the workflow core that the outbox is done with the start of %s's %s it owed: %w", issue, payload.Role, err)
	}
	return nil
}

func (r *outbox) supervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	if r.supervisor == nil {
		return errors.New("supervise executor has no claim supervisor")
	}
	// A pause's stop is fenced on its pause alone (pauseStop): it stops every live role of the
	// project whatever the issue's generation, phase or tree, as the pause asked it to.
	if payload.Op == "pause_stop" {
		return r.pauseStop(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	var check *record.ProductionCheck
	var whyLookEnded string
	if payload.Op == "start" && payload.CheckLook > 0 {
		var worker claim.Token
		check, worker, whyLookEnded, err = r.checkLookHolds(ctx, row, payload, issue)
		if err != nil {
			return err
		}
		if check != nil {
			payload.Role, payload.Claim = check.Role, worker
		}
	}
	// The row's claim and slot, resolved once here (claim.ResolveSlot), so a claim of another
	// project is refused before reservedTreeClose reserves the tree's cleanup. pauseStop, dispatched
	// above, reads its own claim on the claim's issue (ClaimIssue).
	token, targetSlot, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	if err := r.waitForMarkedMergerStart(ctx, row, issue, payload, token); err != nil {
		return err
	}
	// A close row of the issue's own tree runs through that tree's cleanup reservation. A suspend
	// or tree close of a tree the issue has since left runs through stopInLeftTree; the checks below
	// decide every other row.
	if payload.Op == "tree_close" && payload.Tree == issue.Tree {
		if handled, err := r.reservedTreeClose(ctx, row, payload, token); handled || err != nil {
			return err
		}
	}
	if (payload.Op == "suspend" || payload.Op == "tree_close") && payload.Tree != issue.Tree {
		return r.stopInLeftTree(ctx, row, payload, issue, token)
	}
	// A look's retirement names a look that has ended, of a check that may have closed since or of
	// an issue running again at a later generation, on a claim in any state: it is decided here,
	// above the look's start fence (checkLookHolds) and the generation and tree checks below, each of
	// which would finish it unrun. The claim's look fence decides what it retires (retireLookTask).
	if payload.Op == "retire_look" {
		return r.retireLookTask(ctx, row, payload, issue, token)
	}
	// A check start (CheckLook) is fenced on the open check — the instance the row names — its look
	// and the look's id (checkLookHolds), where a phase start is fenced on the generation and the
	// phase. An ordinary check's look may run while its issue verifies, or after it is done.
	// Its issue may have entered another run and its tree may linger. A checker's wake or a
	// cancelled release's resume between looks (checkWaitStart) names the open check and no look:
	// it is fenced on that check and its worker claim (workflow.CheckWakeOf), and on the claim's
	// state (checkerWakeEnded). The two starts of the retro Legion runs after a close are fenced on
	// their retro instead: the start of the retro's agent (RetroRun), its task's or the wake of the
	// agent the idle release released, on the run's open retro and its agent (retroHolds), and the
	// wake of a tree root's architect for a finding that retro publishes (RetroWake) on the tree's
	// open retros (retroWakeHolds).
	// roleRun is the run the start's claim runs, or last ran, at the issue's generation (startEntry,
	// record.Store.RunOfClaim), read once for the entry fence below; the design gate's fence of a
	// first phase reads its move from the same run (firstPhaseStart). A start the fence does not
	// read it for, and an architect's start, keep the zero run.
	var roleRun record.Run
	// A claim no start has run against, of an issue that no longer stands in the workflow, is
	// retired here, before the fences below finish that start's retry and every later start of the
	// issue without acting (retireUnstartedOfLeftIssue, which says why). A check start is fenced on
	// its check instead, and starts its look in a lingering tree, and so is a checker's resume
	// between looks, and a retro's start on its retro, which starts the retro's agent after the
	// close.
	if payload.Op == "start" && workflowStart(payload) {
		if _, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key); err != nil {
			return err
		}
	}
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return fmt.Errorf("read claim %s: %w", token, err)
	}
	if release != nil {
		defer release()
	}
	switch {
	case check != nil:
		if found && !check.IsReportRole(machine.Published().Role) {
			return fmt.Errorf("start look %d of %s's production check: claim %s cannot report as %s",
				check.Looks, issue.Key, token, check.Role)
		}
	case whyLookEnded != "":
		// A rejected look still covers the original claim's boot start if a project release
		// stopped it. That start has no look task and does not use the check's recipient.
		started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "production check start finishes without acting",
			"serves a look that does not hold", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook, "why", whyLookEnded)
		if err != nil || !run {
			return err
		}
		payload = started
	case checkWaitStart(payload):
		var waiting *record.ProductionCheck
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			waiting, err = workflow.CheckWakeOf(ctx, r.records, tx, issue, token, payload.CheckOpenedAt)
			return err
		}); err != nil {
			return err
		}
		if waiting == nil || waiting.Role != payload.Role {
			return r.finishCheckerWake(ctx, row, issue.Key, token, machine, "no matching open check and role")
		}
		if !found {
			return r.finishCheckerWake(ctx, row, issue.Key, token, nil, "no supervising machine")
		}
		if checkerWakeEnded(payload, machine.Claim().State) {
			return r.finishCheckerWake(ctx, row, issue.Key, token, machine, "claim failed or retired")
		}
	case payload.RetroRun > 0:
		if holds, err := r.retroHolds(ctx, row, payload, issue, token); err != nil || !holds {
			return err
		}
	case payload.RetroWake:
		if holds, err := r.retroWakeHolds(ctx, row, payload, issue); err != nil || !holds {
			return err
		}
	default:
		// A start of a tree root's architect runs on the tree's generation, which a next change of
		// the root leaves; every other row serves the issue's own (record.Issue.GenerationOf).
		current := issue.GenerationOf(payload.Op, payload.Role)
		// A start of an earlier generation may still be the one start of a claim the project
		// release stopped: a next change raises the issue's generation. It then starts that claim
		// with no task where the boot would start it (releaseStoppedInRun).
		if payload.Generation != current {
			started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue, "outbox supervise row serves an earlier generation; finished without acting",
				"serves an earlier generation", "row", row.ID, "issue", issue.Key, "generation", payload.Generation, "current", current, "op", payload.Op,
				"role", payload.Role)
			if err != nil {
				return err
			}
			// The start that may run in the row's place carries none of the work the row owed.
			if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
				return err
			}
			payload = started
		}
		// A task's retirement names the phase that was stopped, which the issue has left by
		// design — it waits in awaiting_children, or has come back to that phase on an entry of
		// its own — so it is decided here, after the generation check and before the phase and
		// entry fences below, which would finish it unrun. Its own bounds are the run and the
		// entry it names (retireStoppedTask). It carries no check look (record's validation
		// refuses one on any operation but a start), so it always reaches this branch.
		if payload.Op == "retire_task" {
			return r.retireStoppedTask(ctx, row, payload, issue, token)
		}
		// A start names the phase it was queued for, the phase of the step a run of its claim
		// works, and one whose step no longer stands is not its work: the claim runs no open run of
		// the issue at that phase and run whose task is not held (stepStandsIn, over
		// record.Store.StepStands; the run is the one the fence above held the row to). The
		// supervisor asks the same rule again under the machine's lock (supervise.StartWork, the
		// machine's own judge below).
		// A start the phase or entry fence below would finish still starts a claim the project
		// release stopped, with no task (releaseStoppedStart), unless it is a start queued for news
		// alone (record.SuperviseRequest.News), which the fence finishes without acting for that
		// claim too.
		if payload.Phase != "" {
			var stands bool
			if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				stands, err = outboxStartStands(ctx, tx, r.records, issue.Key, token, payload)
				return err
			}); err != nil {
				return fmt.Errorf("read whether the step of outbox row %d of %s stands: %w", row.ID, issue.Key, err)
			}
			if !stands {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves a phase the issue has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return err
				}
				payload = started
			}
		}
		// A start carries the phase entry its task is of (record.SuperviseRequest.Entry), and its
		// claim stands on the entry the start of its run raised (record.Run.Entry), the run the claim
		// runs or last ran at the issue's generation (startEntry), and an architect on its phases
		// row's entry (record.ArchitectRow): the numbering is one count for each issue and role. A
		// row below that number carries work a later entry of the role has superseded, and that
		// entry's own start carries that entry's task, so running this one would hand the worker
		// work the record has moved past. Finishing it here is what lets a start row be a message
		// with no state of its own: a row that outlives its entry is harmless rather than something
		// to rewrite.
		//
		// Only a row that carries an entry and names a phase is held to it: a production check's
		// look carries neither and is fenced on its check above, every start of no entry
		// (record.SuperviseRequest.Entry, which lists them) is held to the generation alone, and
		// so is a root architect's start, which carries an entry and names no phase, since that
		// architect serves every phase of its tree and its row must act whatever phase the root
		// stands in. What keeps one entry to one task for the architect is the claim's own rule:
		// a delivery of an entry it was already queued a task of queues no second one
		// (supervise.Claim.GivenEntry).
		if payload.Entry > 0 && payload.Phase != "" {
			var entry int64
			if entry, roleRun, err = r.startEntry(ctx, issue, payload.Role, token); err != nil {
				return err
			}
			if !entryHolds(payload.Entry, entry) {
				started, run := r.releaseStoppedStart(token, payload, issue, "serves an entry its role has left",
					"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "entry", payload.Entry, "current", entry, "role", payload.Role)
				if err := r.owedRowDropped(ctx, issue.Key, payload); err != nil || !run {
					return err
				}
				payload = started
			}
		}
	}
	if payload.FirstMessage {
		if r.engine == nil {
			return fmt.Errorf("recheck the first-message start %d: no workflow engine", row.ID)
		}
		var valid bool
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			current, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil || current == nil || current.Tree != payload.Tree ||
				current.GenerationOf("start", payload.Role) != payload.Generation {
				return err
			}
			role, agent, found, err := r.engine.FirstMessageWorker(ctx, tx, *current, token)
			valid = found && role == payload.Role && agent == payload.Agent
			return err
		})
		if err != nil {
			return fmt.Errorf("recheck the first-message start %d: %w", row.ID, err)
		}
		if !valid {
			r.log.Info("first-message start no longer names a live task role; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role)
			return nil
		}
	}
	if payload.Tree != issue.Tree {
		return fmt.Errorf("supervise row %d tree %s does not match issue %s tree %s", row.ID, payload.Tree, issue.Key, issue.Tree)
	}
	switch payload.Op {
	case "start":
		// A wake's start (WakeKind) brings a released role back, and one a park, a close or a
		// moved phase took over while the row waited — the pause holds a wake's row for as long as
		// it stands — is that path's to start again, not the wake's: the row finishes here, above
		// StartedBy, so it records no start against the claim (decision 10 of dispatch://INFRA-3759).
		// A wake of the retro after a close (afterCloseStart: its agent's, or the tree root's architect
		// for a finding of it) is the one wake of a claim the daemon took over: the close or the
		// linger suspended that claim, and the retro's open record, which fenced the row above, is
		// what says it is wanted back. The wake of a tree root's architect its own exit suspended
		// (record.SuperviseRequest.ExitWake) finishes here too, once the claim is no longer
		// suspended by its exit: another start or a delivery's exitWake resumed it, or another
		// holder took it over, and its task, which says that exit stopped the session and this wake
		// starts it again, would reach a session that is running or held. One holder is not
		// served so: a project release that stopped the claim after another start resumed it. The
		// daemon's next boot counts this queued start as the claim's one start (workflow's
		// StartFor) and writes none of its own, so the start still starts that claim, with no
		// task, where the boot would start it (releaseStoppedInRun).
		if found {
			held := machine.Claim()
			if payload.WakeKind != "" && !afterCloseStart(payload) &&
				held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon {
				r.log.Info("outbox wake start of a role the daemon took over; finished without acting", "row", row.ID,
					"issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "pause", payload.Pause)
				return nil
			}
			if payload.ExitWake && !held.ExitSuspended() {
				started, run, err := r.releaseStoppedInRun(ctx, token, payload, issue,
					"outbox wake start of a role its own exit no longer holds suspended; finished without acting",
					"serves a wake of a role its own exit no longer holds suspended", "row", row.ID, "issue", issue.Key,
					"role", payload.Role, "wake", payload.WakeKind, "state", held.State, "suspendedBy", held.SuspendedBy)
				if err != nil || !run {
					return err
				}
				payload = started
			}
		}
		// An issue the workflow has taken out — closed, parked, iceboxed, sent back to triage —
		// has had its Sandbox given back by the departure that took it out, so a start that
		// reaches the runner behind that departure would build the pod again and pick up the
		// claim that departure had just put down. The row returns here, above machine.StartedBy,
		// so it records no start against the claim: the departure's own stop is not superseded by
		// it, and the suspension that follows that stop is not dropped for a start that started
		// nothing. admit.(*Admission).finishFencedStarts deletes an owed start of the same shape
		// on the same predicate, so a row that never reaches a lane and one that does are
		// declined alike.
		//
		// The status read is the issue's own recorded Status and not its DispatchStatus: a close
		// the daemon authored writes Status with the rows that carry it out and leaves
		// DispatchStatus at what the board last showed until Dispatch's echo arrives, while
		// Engine.keepStatus writes DispatchStatus and keeps Status for a status the daemon sets
		// back, which leaves the issue in the workflow and its start a start. It is the issue's own
		// status and not its root's, because a child carried into a tree of its own stands in the
		// workflow while the tree it left lingers, and the tree is what the guard below reads. A
		// production check's look is exempt — it is a start an issue out of the workflow
		// still runs — which the enclosing workflowStart(payload) gives it, and so are a checker's
		// resume between looks (checkWaitStart) and the starts of the retro after a close
		// (afterCloseStart), which run after the close too: the check or the retro record that
		// fenced the row above holds it to an issue out of the workflow.
		if workflowStart(payload) {
			if record.OutOfWorkflow(issue.Status) {
				r.log.Info("outbox start of an issue that has left the workflow; finished without acting", "row", row.ID,
					"issue", issue.Key, "status", issue.Status, "role", payload.Role)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
			// The role of a stopped task's step starts again only when its task does
			// (workflow.StoppedStepRole): the start that a later version of the plan, or a person's
			// todo on a stopped root, queues for it comes with the hold cleared. Every other start of
			// that role while the hold stands — a promotion's start of a held member's roles after a
			// hand-over or a re-admission, a wake — finishes here, the one place every start row of
			// a role runs, above StartedBy, so it records no start and the claim stays where the
			// stop left it. A stopped task's step is no running step, so its role is read from the
			// plan rows, of the task the start names (record.SuperviseRequest.PlanTask), or, for a
			// start that names none, of the first stopped task, and only for an issue its stopped
			// task holds.
			if record.HeldFor(issue, record.HoldTaskStopped) {
				var stopped claim.Role
				if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					stopped, err = workflow.StoppedStepRole(ctx, r.records, tx, issue, payload.PlanTask)
					return err
				}); err != nil {
					return fmt.Errorf("read the stopped step of %s for outbox row %d: %w", issue.Key, row.ID, err)
				}
				if stopped == payload.Role {
					r.log.Info("outbox start of the role of a stopped task's step; finished without acting", "row", row.ID,
						"issue", issue.Key, "role", payload.Role, "from", issue.Hold.From)
					return r.owedRowDropped(ctx, issue.Key, payload)
				}
			}
			// A tree that lingers has left the workflow, and linger holds each member where it
			// stood: a start that reaches its claim after the close (queued before it and backing
			// off) finishes without acting and records no start, so the close's suspend still
			// applies. Re-admission starts the member again (admit's startMidPhaseMembers). A
			// check start is one start a lingering tree runs: a look of a closed issue's
			// production check, on the role that check records (record.ProductionCheck.Role),
			// whose worker the linger spares. A checker's resume between looks (checkWaitStart) is
			// another. The starts of a retro after a close are the last (afterCloseStart): the
			// retro's agent, and the root's architect a finding of it wakes.
			//
			// One start waits on its backoff rather than finishing: the first start of a child's own
			// architect that finds no claim (childArchitectFirstStart), for as long as its tree
			// lingers or its root waits in the line for the tree to be opened again
			// (record.QueuedRoot), and then until the branch row the re-admission queued for the
			// child has finished. Re-admission brings back a member's own architect only where it
			// holds a claim, so that start finished here is one nothing queues again, and the child
			// would run to its close with no architect of its own.
			first := !found && childArchitectFirstStart(issue, payload)
			root, waitsFor, err := r.startRoot(ctx, issue, first)
			if err != nil {
				return err
			}
			if waitsFor != "" {
				return wait.Routine(wait.Errorf("the first start of the own architect of %s waits for %s", issue.Key, waitsFor))
			}
			if root != nil && root.Lingers() {
				r.log.Info("outbox start of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
					"tree", issue.Tree, "role", payload.Role)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if payload.WaitID != "" {
			current, err := r.waitTimeCurrent(ctx, issue.Key, token, payload.WaitID)
			if err != nil {
				return err
			}
			if !current {
				r.log.Info("outbox wait-time start is stale; finished without a launch or delivery", "row", row.ID, "wait", payload.WaitID, "claim", token)
				return r.owedRowDropped(ctx, issue.Key, payload)
			}
		}
		if finished, err := r.startOnStepSuspension(ctx, row, issue, payload, machine, found); err != nil || finished {
			return err
		}
		news, finished, err := r.startNewsOf(ctx, row, issue, payload, roleRun, machine, found, token)
		if err != nil || finished {
			return err
		}
		// A start whose claim's slot or step's role the issue's live pod was built before waits on
		// this row, before it creates, retrees or hands anything to a claim: a launch into that pod
		// would replace it with the issue's disk, and only the pod's update round or its release may.
		// The shared rule resolved the claim and its slot above; a second agent's slot
		// (`implementer-2`) need not be the role of its step. A role of the plan needs that slot
		// alone, since it has no deployment-owned resources (roleWaitsForItsPod).
		if held, err := r.roleWaitsForItsPod(ctx, row, issue, targetSlot, payload.Role, check); err != nil || held {
			return err
		}
		// A child carried into a tree of its own — a finished root's hand-over, or a person's label
		// on a child its tree left mid-run — may still run a role of its old tree: one in a turn when
		// the old tree's close held its suspension, which that close's row, and the stop the move
		// queued, still stop when they run (stopInLeftTree), and this start can come first. No role of
		// the new tree starts while one runs.
		if err := r.stopElsewhere(ctx, issue); err != nil {
			return err
		}
		// A child of a closed tree re-admitted as a root of its own keeps its roles' claims, which
		// still name the tree it left; each is re-pointed before anything else here, so it binds this
		// tree's lifecycle and launches in this tree's resources, and so does whatever resumes its
		// agent while this start waits (the resume that lifts a suspension the operator or the
		// controller holds over that agent). The issue the supervisor keeps beside the machine
		// (volumeLost) never moves with it: a claim's issue is fixed for its life.
		if found && machine.Claim().Tree != issue.Tree {
			if err := machine.Retree(ctx, issue.Tree); err != nil {
				return err
			}
		}
		// A suspension that holds — the operator's or the controller's — holds its
		// claim until a resume lifts it: the start, and the task it gives, wait on the row's
		// backoff. StartedBy refuses the same in the claim's own decision. A check start of a new
		// look does not wait: its look cannot run, and ends, its cause naming the holder
		// (checkLookHeld). The boot's new task of a look that is open already
		// (record.SuperviseRequest.LookReissue, workflow's RepairOpenChecks) waits as a phase start
		// does: it starts no look, so the hold ends none, and a last look's end would close the
		// check as not run (R6 of dispatch://INFRA-3518). The look's own bound still ends the look
		// while the row waits, and the row then finishes at its fence (checkLookHolds). A retro's
		// start waits as a phase start does: should the hold last to the retro's bound, the bound
		// ends the retro, and the row's next try finishes (retroHolds).
		if found {
			if held := machine.Claim(); held.RuleHolds() {
				if payload.CheckLook > 0 && !payload.LookReissue {
					return r.checkLookHeld(ctx, row, payload, *check, held.Holder())
				}
				return fmt.Errorf("start %s of %s: %w", payload.Role, issue.Key, held.RuleHoldError())
			}
		}
		// A task of a next change names the start of its role's working copy at the branch its
		// merge moved (record.SuperviseRequest.StartAt, supervise.Delivery.StartAt), which its role
		// makes with `legion working-copy` before it changes a file, as the task's first line names.
		// The start carries the final head of the merge the change's branch starts from, which that
		// command is given, and that head is found here, before any claim is created or
		// told of the start (startMergedHead): the head the start was written with, else the head
		// the issue's start merge names now (record.Issue.NextChangeStart.Head), else the head
		// GitHub answers for the pull request that start merge names. Where none of them gives one,
		// the role's start waits: the owning architect is told once which head is missing
		// (noStartMergedHead), and the row answers a routine wait (mergedHeadWait), so no claim is
		// created, no role starts and no task is queued. The row runs again on its backoff, and the
		// attempt that finds a head starts the role with that head. A start that carries no start
		// at the branch skips all of this and waits for no head: a start of a next change whose run
		// merged nothing in the issue's own repository carries none (workflow's nextChangeStartAt).
		carriesTask := payload.Task != "" || payload.Awaiting != nil || payload.News
		var startAt supervise.StartAt
		if at := payload.StartAt; at != nil && carriesTask {
			head, err := r.startMergedHead(ctx, issue, *at)
			if err != nil {
				return err
			}
			if head == "" {
				if err := r.noStartMergedHead(ctx, issue, payload, at.Bookmark); err != nil {
					return err
				}
				return mergedHeadWait(issue, payload, at.Bookmark)
			}
			startAt = supervise.StartAt{Bookmark: at.Bookmark, Base: at.Base, MergedHead: head}
		}
		// A retro's start in a tree past its linger reopens the tree's lifecycle first, once the
		// linger's cleanup is confirmed, so the claim it resumes, relaunches or creates below binds
		// the reopened epoch (reopenTreeForRetro).
		if afterCloseStart(payload) {
			if err := r.reopenTreeForRetro(ctx, row, issue); err != nil {
				return err
			}
		}
		// The agent this start is a run of (startAgent): the one the decision that brings the claim
		// back records at its admission (revive), and the one a running claim that records no agent of
		// its session takes at the acknowledgement of the start's task (the rule Delivery.Agent owns).
		var held supervise.Claim
		if found {
			held = machine.Claim()
		}
		agent, err := r.startAgent(ctx, issue.Key, token, payload.Agent, held)
		if err != nil {
			return err
		}
		// The work this start brings its claim back for: the phase and run it was queued for, and
		// the agent of its step (supervise.StartWork).
		work := supervise.StartWork{Phase: payload.Phase, Generation: payload.Generation, Agent: agent, PlanTask: payload.PlanTask}
		if payload.Obligation != nil {
			work.Obligation = supervise.StartObligation{
				Project: issue.Project, Issue: issue.Key, Generation: payload.ObligationGeneration,
				Kind: payload.Obligation.Kind, Subject: payload.Obligation.Subject, Episode: payload.Obligation.Episode,
			}
		}
		// The claim is readied for the start before anything brings it back (prepareClaimForStep):
		// its process stops where its session is another agent's, so the steps of one key, one
		// claim, can follow one another across agents. The start then waits for that suspension to
		// land before it brings the claim back for its own agent.
		if found {
			if err := r.prepareClaimForStep(ctx, machine, issue, payload, work); err != nil {
				return err
			}
		}
		if !found {
			if err := r.provisionWorkspace(ctx, issue); err != nil {
				return err
			}
			var releaseCreated func()
			machine, releaseCreated, _, err = r.supervisor.Create(ctx, supervise.Claim{
				Token: token, Project: r.project, Tree: issue.Tree, Issue: issue.Key, Role: payload.Role, State: supervise.StateQueued,
			}, "")
			if err != nil {
				return r.checkLookStartError(ctx, row, issue, check, fmt.Errorf("create claim %s: %w", token, err))
			}
			defer releaseCreated()
			// The create may race a leave or a linger, so the issue is read again now
			// (retireUnstartedOfLeftIssue, which says why): the new claim, and any other no start
			// has run against, is retired where the issue has left the workflow or its tree lingers.
			// A check start is fenced by its check instead, and a retro's start by its retro.
			if workflowStart(payload) {
				left, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key)
				if err != nil {
					return err
				}
				if left {
					r.log.Info("outbox start of an issue that left the workflow while it stored its claim; the claim is retired and the start finished without acting",
						"row", row.ID, "issue", issue.Key, "role", payload.Role, "claim", token)
					return r.owedRowDropped(ctx, issue.Key, payload)
				}
			}
			if check != nil && machine.Published().Role != check.Role {
				return fmt.Errorf("start look %d of %s's production check: claim %s cannot report as %s",
					check.Looks, issue.Key, token, check.Role)
			}
		}
		// The task this start gives the claim, nil for a start that carries none. It is built here,
		// before the start is recorded, because the record reads it: a task the claim holds back
		// for a root that had no architect to hear it goes at the start, unless this start's own
		// task takes its place (supervise.Machine.StartedBy), and that is decided against the
		// request delivered below, so the two never read different starts.
		//
		// The row's phase, already held to the issue's above, travels with the delivery: it is
		// what says the task is still the work to do once the delivery has outlived its id. The
		// row's entry travels with it too, the number the start's own transaction raised on the
		// role's phases row (record.PhaseRow.Entry): it is what the completion this task's turn
		// reports is held to (rule 8 of the workflow core's report, core/workflow/doc.go), and
		// what says a later row carrying the same entry queues no second task of it
		// (supervise.Claim.GivenEntryOf). The row's role travels with the entry
		// (supervise.RequestDeliver.Role), since entries are numbered per role and the claim
		// weighs the entry against what it was given of that role alone: a keyed agent works the
		// steps of two roles in one claim. A start that hands
		// the role the work of the entry its row already names travels with the mark that
		// says so (record.SuperviseRequest.ResendEntry), and the claim takes its task though
		// it was given that entry. A check start's look and check instance travel the same way:
		// the claim serves that look once a turn takes the task (supervise.Claim.ServingCheck, which
		// the owed route reads), and the look fence holds the task to it (supervise's lookHolds).
		// The look's id travels with them: the look's task gives it to the worker, and the claim
		// keeps it with the delivery, where the fence reads it
		// (record.SuperviseRequest.LookID, supervise.Delivery.LookID). A retro start's run travels
		// the same way, and says a completion this task's turn reports that names no check is the
		// report of the retro after the close of that run (supervise.Claim.ServingRetro). The row
		// travels as well: the claim writes it with the delivery, so a retry of this row (a
		// settle or a ClaimReady below that failed, a crash before the row finished) queues the
		// task again neither while it is pending nor once the claim has retired it
		// (supervise.Claim.DeliveredRows), and that same record is what says, when the row
		// settles what its task named, that the claim has it (settleKept). What the task names
		// of what its tree is owed travels with it as well (supervise.Delivery.Kept): the
		// claim's write of the delivery takes those rows from this start row and holds them
		// under that claim and delivery id, and the write recording the turn's confirmation
		// tells them (the claim store's putDelivery, 20261101163106_parked_decisions). So does the
		// fact that a reviewer's task ends with the daemon's two sentences of its review round
		// (record.SuperviseRequest.RoundNamed, or the round newsForStart names on a reviewer's start
		// queued for news alone: startNews.roundNamed): the one place each prompt is composed reads
		// it there, and gives a reviewer's task of a row that lacks it, which only a row of the
		// release before this one can be, those sentences naming no commit and no entry
		// (supervise's Delivery.message). A resume task of an answered root carries no text of its
		// own, and the wait it answers instead (supervise.Delivery.Resume): it is queued with the
		// news its start carries as its whole text, empty where it carries none, and at each send
		// its text is written from the record as it stands then (the daemon's rootTask), with that
		// news rendered after it (narrowedNews). The news the task carries travels the
		// same way (supervise.Delivery.News): the task is the start's own text and the news after
		// it, the round's two sentences after the news where the task names them (renderNews), the
		// send renders that news again from the record (the daemon's designNews), and the write
		// recording the turn's confirmation makes what the prompt of that turn carried the
		// delivery's credit, which the write recording the turn's result folds into the told rows
		// (supervise.Delivery.Carried, the claim store's settleDesignNews). A start queued for news
		// alone travels marked so (supervise.RequestDeliver.NewsOnly, stored as
		// pending_task_deliveries.news_only): its task holds no work, so the machine refuses it
		// behind any task that does, the one a running turn works among them, and the row waits on
		// its backoff until that turn has ended. A task of news alone the worker has not taken
		// gives way to a start of an entry, whose own task carries that same news (supervise's
		// Machine.supersedes), so the start that StartedBy is told of below reads it too.
		// A retro wake of a closed, lingering tree's root architect (record.SuperviseRequest.RetroWake)
		// names no run and holds no decisions: its delivery passes generation 0 (a task of no run)
		// so supervise's asksRoot does not hold it behind Deps.RootHears while the tree lingers. Its
		// id is marked as such a wake's (supervise.RetroWakeTaskID), the one record of what it is: the
		// send drops it once its tree takes the wake no more (Deps.RetroWakeHolds), and the end of
		// the tree's last retro after a close leaves its architect to it (workflow's retroWakeOwed).
		// The plan task whose step the start starts travels too (record.SuperviseRequest.PlanTask,
		// supervise.Delivery.PlanTask), stored with the delivery, so the send-time read of the
		// task's text reads its own task by its id (taskText) after a restart as well.
		var task *supervise.RequestDeliver
		if carriesTask {
			kept, err := keptJSON(payload.Kept)
			if err != nil {
				return err
			}
			resume, err := resumeJSON(payload.Awaiting)
			if err != nil {
				return err
			}
			generation, id := payload.Generation, fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID)
			if payload.RetroWake {
				generation, id = 0, supervise.RetroWakeTaskID(id)
			}
			task = &supervise.RequestDeliver{Claim: token, Task: news.task, Phase: payload.Phase, Generation: generation,
				Entry: payload.Entry, Role: payload.Role, ResendEntry: payload.ResendEntry, RoundNamed: news.roundNamed,
				LookID:   payload.LookID,
				RetroRun: supervise.RetroRun(payload.RetroRun), Agent: agent,
				ID: id, Row: row.ID, Reason: wakeReason(payload.WakeKind, payload.WakeDetail), Kept: kept, Resume: resume, News: news.news, NewsOnly: payload.News, PlanTask: payload.PlanTask, Branch: payload.Branch, WaitID: payload.WaitID,
				StartAt: startAt}
			if payload.CheckLook > 0 {
				task.CheckLook = supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
			}
			task.PhaseAssignment = payload.Phase != "" && !payload.News && payload.WakeKind == "" &&
				payload.CheckLook == 0 && payload.RetroRun == 0 && !payload.RetroWake &&
				(payload.Entry > 0 || payload.LevelResume())
			if task.PhaseAssignment {
				task.PhaseAssignmentEntry = payload.Entry
			}
			if payload.LevelResume() {
				// The row fences the resume to its entry; the existing delivery handshake still sees
				// a level-entry resume as entry zero.
				task.Entry = 0
			}
		}
		// The claim remembers the newest start run against it, so a stop written before this one
		// is finished rather than acted on however late it arrives (see "suspend" below). A claim
		// this row created has no older stop to fence, and recording it here rather than only for
		// a claim that already existed keeps one rule instead of a special case.
		if err := machine.StartedBy(ctx, row.ID, task); err != nil {
			return fmt.Errorf("record the start of claim %s: %w", token, err)
		}
		// A start whose wake carried an Envoy message marks its claim before it asks for the
		// launch, so that launch waits in the pacing's message queue (dispatch://INFRA-5682 R1).
		// The listener's report that raised the wake marked the claim in its own transaction
		// (workflow's listenerWake), and that mark stands unless the role has taken a turn since,
		// so the write here keeps it; it marks a row a daemon before this release queued. The
		// mark is the row's own creation time, which is the moment the wake that wrote it was
		// raised (the outbox's created_at), and not the moment this attempt runs: a row retried
		// or held until after the role has taken a turn would otherwise write a mark later than
		// that turn, which read the message, and the mark would stand, so the claim's next wake,
		// whatever raised it, would take the message queue. Marked at the row's time, such a
		// retry writes a mark that does not stand (the store's MarkClaimMessageTx). The
		// machine is told the mark the store holds, in whatever state the claim is: a start that
		// meets a wake already waiting asks for no launch, and that wake moves by the mark alone.
		// A start of the ruleResume mark (record.SuperviseRequest.RuleResume) writes no mark,
		// whatever its kind: no message raised it. The boot's start of a closed tree root's
		// architect the project release stopped (workflow's startStoppedRetroWake) takes the
		// kind of the retro's wake it restarts, and marked at the row's time it would take the
		// message queue and be read as late for a message nobody sent.
		if kind := payload.WakeKind; !payload.RuleResume && (kind == pods.WakeRoleMessage || kind == pods.WakeAgentMessage || kind == pods.WakeFollowedTopic) {
			mark, err := store.MarkClaimMessage(ctx, r.pool, token, row.CreatedAt.UTC())
			if err != nil {
				return err
			}
			if !mark.IsZero() {
				if err := machine.Handle(ctx, supervise.MessageMarked{Claim: token, At: mark}); err != nil {
					return fmt.Errorf("mark claim %s for its waiting message: %w", token, err)
				}
			}
		}
		if checkerWakeEnded(payload, machine.Claim().State) {
			return r.finishCheckerWake(ctx, row, issue.Key, token, machine, "claim failed or retired while the row ran")
		}
		// Mark sign-off before any decision can launch the merger.
		carriesSignOff, err := r.markSignOff(ctx, machine, token, row, payload, issue.Key, machine.Claim())
		if err != nil {
			return err
		}
		if carriesSignOff {
			work.Phase = phase.Merging
		}
		// A start a person's re-admission produced names it (record.SuperviseRequest.Readmission),
		// and every decision below that brings the claim back hands it on (readmissionOf): the claim
		// takes it once, which starts the hour of its failed launches over for that re-admission
		// alone (supervise's takeReadmission). A start the switch brings back by no decision, and a
		// decision that was refused, has the claim take it after the switch instead
		// (supervise.Machine.TakeReadmission), so the claim takes it at the first start of it that
		// reaches the claim, whatever its state. releasedHold says this row released a launch held for
		// those failures, which the row retried as it retries a failed claim: current is the claim
		// as the switch found it, before any decision took the re-admission.
		current := machine.Claim()
		state := current.State
		var brought error
		releasedHold := false
		switch state {
		case supervise.StateQueued:
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Start: work, Readmission: readmissionOf(payload)}); err != nil {
				brought = fmt.Errorf("start claim %s: %w", token, err)
			}
		case supervise.StateSuspended:
			// The role owns the issue's phase this start is for: the rule resumes it, unless the
			// operator or the controller suspended it meanwhile (supervise's
			// Claim.RuleHolds), when the task's delivery below waits instead. A check start resumes
			// the role the check records the close or the linger suspended, in a Sandbox the resume
			// relaunches (runtime/sandbox's relaunch), and a retro's start resumes the retro's
			// agent the close, the linger, an idle release or the project release suspended, or
			// the root's architect the tree's close or the project release did.
			reason := fmt.Sprintf("start row %d of %s (phase %q)", row.ID, issue.Key, payload.Phase)
			switch {
			case payload.CheckLook > 0:
				reason = fmt.Sprintf("start row %d of %s (production check look %d)", row.ID, issue.Key, payload.CheckLook)
			case payload.RetroRun > 0:
				reason = fmt.Sprintf("start row %d of %s (the %s of run %d)", row.ID, issue.Key, record.RetroName(issue, payload.RetroRun), payload.RetroRun)
			case payload.RetroWake:
				reason = fmt.Sprintf("start row %d of %s (a finding of a retro after a close in its tree)", row.ID, issue.Key)
			}
			if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason, Start: work,
				Readmission: readmissionOf(payload)}); err != nil {
				brought = fmt.Errorf("resume claim %s: %w", token, err)
			}
		case supervise.StateLaunching:
			// A launch held for its claim's failed launches waits launching with no process, its view
			// naming the held launch (supervise's waitOutLaunchFailures, WakeLaunchHeld), and a
			// re-admission meets it there, the park's suspends of the old generation among the rows the
			// re-admission's start fenced off (StartedBy above). A start the re-admission produced is a
			// person's retry of the claim: it goes to the machine as that retry, which under its lock
			// releases the hold, starts the hour over and launches the claim where the claim has not
			// taken that re-admission, and leaves the hold where it took it already (supervise's
			// retryHeldLaunch). Every other launching claim, and every other start of one, is brought
			// back by nothing here: the table answers a launching claim's retry "the claim has not
			// failed". Such a start takes its re-admission after the switch.
			if wake := machine.View().WakeWaiting; payload.Readmission == nil || wake == nil || wake.Kind != supervise.WakeLaunchHeld {
				break
			}
			if err := machine.Handle(ctx, startRetry(token, payload, work)); err != nil {
				brought = fmt.Errorf("release the held launch of claim %s: %w", token, err)
			}
			readmission := readmissionOf(payload)
			releasedHold = !current.Readmissions.Took(readmission) && machine.Claim().Readmissions.Took(readmission)
		case supervise.StateFailed:
			// A boot rule-resume that spent its launch budget is terminal for this row: retrying it
			// with RequestRetry would reset that budget and launch forever. The failure's workflow
			// fact and boot report name it. Other workflow starts retain their existing retry rule.
			if payload.RuleResume {
				r.log.Info("outbox boot rule-resume finished: its claim spent the launch budget", "row", row.ID, "issue", issue.Key, "role", payload.Role)
				return nil
			}
			// A start that asks for a new session has the retry forget the recorded one, inside
			// that one decision: the operator's `legion claims retry --fresh-session`, which is
			// refused by whatever refuses this row rather than having discarded the session first
			// (startRetry, supervise's freshSession).
			// A production check look's start is the half-open trial of a checking role that
			// failed: it retries the claim with one attempt left of each budget its failure spent,
			// never a fresh budget, so a role that cannot start launches once a look rather than
			// until a whole budget runs out at every look up to the check's bound
			// (supervise.RequestRetry.OneAttemptLeft). A check start never asks for a new session
			// (workflow's startLook); the resets a person or the controller makes, which give the
			// whole budget, are the API's retry and fresh session (supervise.RequestAskedRetry).
			again := startRetry(token, payload, work)
			again.OneAttemptLeft = payload.CheckLook > 0
			if err := machine.Handle(ctx, again); err != nil {
				brought = fmt.Errorf("retry claim %s: %w", token, err)
			}
		case supervise.StateRetired:
			// A retired claim was closed with its issue (a child closed as done) or with its tree
			// (whose linger also removed the workspace), its agent reported its own exit (a phase
			// worker or a child's own architect, which supervise's exit retires), or an operator
			// stopped it. So the workspace is provisioned, which brings back one a linger removed,
			// before the agent is launched again on the kept session (a new one once supervise's
			// Machine.forgetSession has dropped it). A check start and a retro's start relaunch so
			// the role their record names, in a tree past its linger in the lifecycle reopened
			// above.
			retry := startRetry(token, payload, work)
			if err := r.provisionWorkspace(ctx, issue); err != nil {
				return err
			}
			if err := machine.Handle(ctx, retry); err != nil {
				brought = fmt.Errorf("relaunch retired claim %s: %w", token, err)
				if !errors.Is(err, supervise.ErrStartLeft) {
					brought = fmt.Errorf("launch again the agent of retired claim %s: %w", token, err)
				}
			}
		}
		// The claim takes the re-admission this start names whatever the decision above did: a
		// claim running a process, or launching one outside a hold, which no decision brings back,
		// and a decision that was refused, take it here. So the failures the claim counts after this
		// start stand against every later start of the same re-admission, the workflow's revive of a
		// failed architect and its restart of a failed owner among them, which name the re-admission
		// that opened the issue's generation (workflow's childArchitectStart). A decision that took
		// it already leaves nothing to take.
		if payload.Readmission != nil {
			if err := machine.TakeReadmission(ctx, readmissionOf(payload)); err != nil {
				return errors.Join(brought, fmt.Errorf("take the re-admission of %s at sequence %d at claim %s: %w",
					payload.Readmission.Issue, payload.Readmission.Seq, token, err))
			}
		}
		if errors.Is(brought, supervise.ErrStartLeft) {
			if payload.AfterSignOff {
				if err := machine.EndSignOffMark(ctx, row.ID); err != nil {
					return fmt.Errorf("end the sign-off mark of claim %s for the start its issue left: %w", token, err)
				}
			}
			r.log.Info("outbox start serves a phase or a run the issue left before its claim was brought back; it starts no process for it", "row", row.ID,
				"issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "readmissionTaken", payload.Readmission != nil, "error", brought)
			return nil
		}
		// An operator's or the controller's stop cut this row's launch short and retired the claim
		// (supervise.ErrStartStopped). The row's work ends with that stop: retried, it would find the
		// claim retired and launch it again with fresh budgets (the StateRetired case above), so the
		// stop would not hold. Before a stop cut a start, it waited for the row's launch, the row
		// finished, and the stop retired the claim; the row ends the same way here.
		if errors.Is(brought, supervise.ErrStartStopped) {
			r.log.Info("outbox start's launch was cut short by a stop of its claim; finished without launching it again",
				"row", row.ID, "issue", issue.Key, "phase", payload.Phase, "role", payload.Role, "error", brought)
			return nil
		}
		if brought != nil {
			return r.checkLookStartError(ctx, row, issue, check, brought)
		}
		// A claim that, once brought back above, still holds a task of this row's phase and run that
		// it will work is given that task: one not yet confirmed (a claim whose process is gone keeps
		// the task it held, and a death in a turn takes the task back unconfirmed, behind the sentence
		// saying so), or one confirmed in the turn the claim is working. The row's own task would
		// follow it as a second prompt for work already under way, so it is not delivered when it is
		// the phase's resume task (promotion's) or this row retried a claim that was running nothing —
		// one that failed, as the architect's retry of the held phase relaunches it, one an operator
		// stopped, as the operator's retry of its phase relaunches it, or one held for its failed
		// launches, which a re-admission's start released (releasedHold) — since the retry sends the
		// kept task itself. A confirmed task on a claim not working is over: the decision above
		// retired it here, or retires it first when a launch whose outcome was uncertain is released
		// and spawned again, after this start, so the row's task goes in its place. A check start
		// and a retro's start name no phase, so neither is ever one of these: each look's task, and
		// the retro's, is delivered, its row id its delivery's, and a delivery with no phase is held
		// by nothing (supervise's stepStands), so the task reaches the role the record names
		// whatever the issue's phase. A newer entry's start of another plan task is delivered too:
		// it replaces the kept task rather than repeating its work (Delivery.SupersededByPlanTask).
		held, gave := machine.Claim(), false
		if task != nil && payload.RuleResume && payload.LevelResume() && !supervise.HoldsWork(held.Pending) {
			// Read only the certificate and work revision: a retirement may have committed
			// after its reply was lost. Compare them with the registered session in memory.
			revision, completion, err := store.ReadPhaseCompletion(ctx, r.pool, token)
			if err != nil {
				return err
			}
			if revision == held.WorkRevision &&
				completion.Matches(held.Session, payload.Generation, payload.Phase, payload.PlanTask, payload.Entry, held.WorkRevision) {
				task = nil
			}
		}
		keeps := (payload.ResumeTask || supervise.FailedOrRetired(state) || releasedHold) && keepsStartTask(held, task)
		waits := false
		if !keeps && task != nil && (payload.ResumeTask || payload.Entry != 0) {
			waits, err = r.startWaits(ctx, issue, token, payload)
			if err != nil {
				return err
			}
			if waits {
				r.log.Info("outbox start resumes its waiting claim without another task", "row", row.ID, "claim", token, "entry", payload.Entry)
			}
		}
		if keeps {
			r.log.Info("outbox start of a claim that holds its phase's task; not delivered again", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "phase", payload.Phase, "held", held.Pending.ID)
			// Which entry the claim is recorded as given here is the entry of the task it is
			// holding, never the entry this row carried, and the two differ.
			//
			// A start of the entry whose work the claim holds records that entry
			// (supervise.Machine.EntryGiven): the claim was given that work, so the difference
			// between the entry the role's phases row names and the entry its claim was given
			// closes without a second task reaching the worker. Where the delivery that queued
			// that task recorded the entry already — supervise's queue writes the entry of the
			// task's role in the transaction that writes the delivery — EntryGiven leaves the
			// number where it stands, since it only rises. The task the claim holds is of this
			// row's entry only where it is of this row's role too (supervise.Claim.HoldsEntryOf):
			// a task of another role carrying the same number is no work of this row's entry.
			//
			// A start of a later entry, whose task the claim is still working, records nothing.
			// That claim was given the earlier entry's work and no other, and recording this row's
			// entry on it is the defect the entry exists to close, rebuilt here: the claim would
			// read level with its phases row, workflow.OwedEntry would answer false, nothing would
			// send the row's own task, and every completion of the task the worker actually holds
			// would be refused as behind. Recording nothing leaves no worker with nothing to do.
			// Which turn that leaves depends on the state this branch was reached in. A working
			// claim finishes the turn it is in; its completion of the earlier entry is refused
			// 409 with nothing recorded, which is right, since the phase was entered again. A
			// failed claim is in no turn at all: the state switch above relaunched it
			// (supervise.RequestRetry), and the relaunch hands it the earlier entry's task,
			// which it still holds unconfirmed (supervise's sendPending), so its first
			// completion is the one refused instead. Either way the admission pass sends the
			// row's own entry's task on the first pass after that task is retired, since it
			// passes over a claim whose pending delivery is still worked (admit's
			// resumeSlottedWorkers, workflow's SendOwedEntry).
			//
			// The gave flag below stays false either way, since what it answers is whether the
			// task was handed over (settleKept), not whether the entry was recorded.
			if held.HoldsEntryOf(payload.Role, payload.Entry) {
				if err := machine.EntryGiven(ctx, payload.Role, payload.Entry); err != nil {
					return fmt.Errorf("record entry %d as given to claim %s: %w", payload.Entry, token, err)
				}
			}
		} else if task != nil && !waits {
			if r.beforeStartTask != nil {
				r.beforeStartTask(ctx, row, payload)
			}
			if err := machine.Handle(ctx, *task); err != nil {
				return fmt.Errorf("deliver to claim %s: %w", token, err)
			}
			gave = true
		}
		// The core waits for the task it owed until the claim has it: given here, held already for
		// this row's entry, or taken by the declared wait the claim resumes. A claim that holds an
		// earlier entry's task has not been given this one.
		if payload.OwedEffect != 0 && (gave || waits || keeps && held.HoldsEntryOf(payload.Role, payload.Entry)) {
			if err := r.owedDelivered(ctx, issue.Key, core.EffectID(payload.OwedEffect), r.coreTime()); err != nil {
				return fmt.Errorf("tell the workflow core that claim %s has the task it owed: %w", token, err)
			}
		}
		// A start that finds an architect running is a return of its issue while its session
		// lived on: a tree's re-admission for a root's architect; for a child's own, the tree's
		// re-admission while the child stands past admitted (admit's startMidPhaseMembers) or the
		// child's next first phase start (a rerun, or a person's move back to todo). The linger
		// suspends every claim of the tree, and a child's leave suspends or closes the child's
		// architect. After either, this happens only when the claim was mid-launch when the
		// suspend ran (the machine ignores a suspend while launching), or the start ran before
		// it. A running child that a person sets back to todo goes through no leave, so its
		// start finds the architect running unless something else stopped it. No ready follows,
		// and a ready is what tells the architect the issues it owns (workflow's claimReady),
		// so the start applies that fact itself, for the running launch, once per start row,
		// on the start's own issue: the architect is told its issues at their new generation, a
		// root's whole tree and a child's own subtree, each through the workflow's one composer
		// (workflow.QueueCatchUp). Its catch-up names what nobody claims, which this row's task
		// may name too, so the decisions the task carries are settled first (settleKept) and the
		// catch-up is composed without them; the settle after the row then finds nothing left to
		// do. A retry of the row queues the task no second time and applies the fact once.
		//
		// That catch-up stands in place of a launch, so it is a wake of the architect and takes a
		// turn in the daemon's pacing like the launch it replaces: the fact says so (Paced), the
		// engine takes the turn inside the fact's transaction and writes the row due at it
		// (workflow's claimReady), and this runner writes the line that wake writes when the row
		// runs (wakeRan). A start that launches instead took its turn at the machine's gate above
		// (supervise's reserveWake), so one start row is one wake either way. This holds for every
		// architect, a root's or a child's own. A start queued for news alone
		// (record.SuperviseRequest.News) is no re-admission of either, and tells the architect its
		// news and nothing else; nor is the wake of a closed tree's root architect for a finding of
		// a retro after a close (RetroWake), whose tree runs no work to catch up on and whose task
		// says what woke it.
		if !payload.FirstMessage && !payload.News && !payload.RetroWake && supervise.SaidReady(state) && payload.Role == claim.RoleArchitect {
			if err := r.settleKept(ctx, row, payload, gave); err != nil {
				return err
			}
			if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("start-running:%s:%d", token, row.ID),
				intake.ClaimReady{Issue: issue.Key, Role: payload.Role, Claim: intake.NamedClaim(machine.Claim()), Launch: machine.Claim().Generation,
					Paced: true}, r.handlers...); err != nil {
				return fmt.Errorf("tell the running architect of %s its issues: %w", issue.Key, err)
			}
		}
		if payload.FirstMessage {
			return r.awaitFirstMessageTurn(row, issue.Key, token, machine.Claim())
		}
		return nil
	case "suspend", "step_stop":
		// A step stop is a suspend of the process of the step a stopped task ran (workflow's
		// stopTask): the same fence, the same source (the daemon), so the session stays, the
		// step's pending task retires with it (supervise's RetiresPhaseTask), the stranded report
		// passes over it and an idle release cannot take it over. It is an op of its own only so
		// the open-issue invariant can tell it from the stop of an issue the workflow takes out.
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		held, stoppable := claimToStop(machine)
		if !stoppable {
			// The claim runs nothing, so there is nothing to suspend.
			return nil
		}
		// Whether the suspend still acts is workflow.StopActs's rule, which promotion reads too, on
		// the claim claimToStop answered. Its LastStartRow is the newest start's even where that is the
		// published view: the start rows that write it (supervise.Machine.StartedBy) run on this row's
		// lane one row at a time, so none is in flight while this row runs. A left pod's close's
		// suspend is also held by the turn fence below.
		if last := held.LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
			r.log.Info("outbox "+string(payload.Op)+" superseded by a newer start; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "phase", issue.Phase, "start-row", last)
			return nil
		}
		// The suspend of a left pod's close is fenced on the turn start its workspace check read
		// (record.SuperviseRequest.TurnStart): a turn of the claim that started after it may have
		// made work the check's read did not see, so the stop finishes without acting, as a
		// release's role stop is cancelled by a turn after its mark. The claim stays live in its
		// pod, the close's Sandbox suspension carries the same fence and finishes without acting
		// (store.IssueSuspension), so nothing of the close outlives the hold, and the next idle
		// pass decides the close again with a read of its own (workflow.LeftPodClose).
		//
		// The two compare on one precision. The fence is claims.last_turn_start, which the
		// database keeps to the microsecond, and the machine's stamp of the same turn carries the
		// nanoseconds of the clock that made it (supervise.Claim.LastTurnStart), so the stamp is
		// read to the microsecond too: the turn the check saw then reads equal to the fence, not
		// after it, and only a later turn holds the stop.
		if fence, turned := payload.TurnStart, machine.Claim().LastTurnStart.Truncate(time.Microsecond); fence != nil && turned.After(*fence) {
			r.log.Info("outbox suspend of a left pod's close held: the claim started a turn after the close's check; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "turn-start", turned, "check-turn-start", *fence)
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByDaemon}); err != nil {
			return fmt.Errorf("suspend claim %s: %w", token, err)
		}
		// A linger, a park, a hand-over, a close and a stopped task all stop a claim through this
		// one body, and each takes a released claim over: the machine re-stamps the suspension's
		// source and cancels only that claim's backstop. Other claims keep their wakes.
		r.takeOverRelease(ctx, row.Issue, token)
		return nil
	case "release":
		// One role stop of an idle pod's release. Its fence is the release's own mark and nothing
		// else (store.IssueReleaseStop), where a suspend reads workflow.StopActs: a start that
		// overtook this stop, and at the boundary a delivery the pod must answer, cancel the
		// whole release rather than skipping one role of it, and a stop of a release that is
		// over does nothing at all.
		//
		// That fence is read before anything about the claim, because the boundary's read is the
		// release's and not the claim's: the first role stop of a release is the one row that
		// answers a delivery queued around the mark, and a boundary whose own claim has failed,
		// retired or lost its machine would otherwise return with that delivery unanswered,
		// leaving the release to run on and the pod to be taken for a wake to bring back.
		decision, err := r.trees.IssueReleaseStop(ctx, r.project, row.Issue, row.ID)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release finished without acting: the pod's release is over",
				"row", row.ID, "issue", issue.Key, "role", payload.Role)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if _, stoppable := claimToStop(machine); !stoppable {
			// The claim runs nothing, so there is nothing to release.
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, Reason: payload.Reason, By: supervise.SuspendedByReleased}); err != nil {
			return fmt.Errorf("release claim %s: %w", token, err)
		}
		// The claim is suspended as `released`, so the release's mark records it: it is that set
		// the cancel resumes, the teardown records as the release's roles, and a later row reads
		// to tell a claim this release suspended that something resumed since from one still in
		// the pod (store.ReleaseSuspendedClaim). The row returns its error rather than swallowing
		// it, so a retry suspends and records together.
		return r.trees.ReleaseSuspendedClaim(ctx, r.project, row.Issue, token, row.ID)
	case "issue_close":
		// A child's close as done: the claim is closed as a tree close closes it, retired with its
		// session kept, since the issue is finished and its next run, should a person set it todo
		// again, resumes that session on a pod and a disk of its own (a new one once supervise's
		// Machine.forgetSession has dropped it). It is fenced as a suspend is, not as a tree
		// close: no linger is involved, and a newer start means a person set the child todo again,
		// whose run the close must not end.
		if !found {
			return r.stopWithoutMachine(ctx, row, token)
		}
		if last := machine.View().Claim.LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
			r.log.Info("outbox issue close superseded by a newer start; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "start-row", last)
			return nil
		}
		if err := machine.Handle(ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
			return fmt.Errorf("close the issue of claim %s: %w", token, err)
		}
		// The issue is done, so no idle release of its pod is coming: the decline of one goes
		// with the backstop.
		r.forgetIdleRelease(ctx, row.Issue)
		return nil
	case "tree_close":
		if !found {
			return nil
		}
		// The close belongs to the linger it expired, the root generation it names
		// (workflow.StopActs). Once re-admission ends that linger, a close still backing off (a
		// release the runtime refused) would retire the claim the tree's new run relaunched, and the
		// task it holds with it, even in a later linger of the tree; it finishes without acting.
		root, err := r.root(ctx, issue)
		if err != nil {
			return err
		}
		if !workflow.StopActs(row.ID, payload, machine.View().Claim.LastStartRow, root) {
			r.log.Info("outbox tree close of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
				"tree", issue.Tree, "role", payload.Role, "linger", payload.Linger)
			return nil
		}
		// A close that reserved, or found reserved, its tree's cleanup ran through reservedTreeClose
		// already; one reaching here closes its claim alone.
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
			return fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
		// The tree is closing, so no idle release of this member's pod is coming.
		r.forgetIdleRelease(ctx, row.Issue)
		return nil
	default:
		return fmt.Errorf("outbox row %d has unknown supervise operation %q", row.ID, payload.Op)
	}
}

// claimToStop is machine's claim as a row that stops it reads it before the stop, and whether the
// claim has anything to stop: a claim its last decision left failed or retired
// (supervise.FailedOrRetired) has let its process go and has no launch under way. It reads the
// published view (supervise.Machine.View), which never waits, and where the view reads the claim
// failed or retired it reads the claim once more through supervise.Machine.Claim before it gives
// up. Giving up decides whether to stop the claim at all, which is "a check a decision must not
// race" (supervise.Machine.Claim): the view reads a failed claim failed until a retry's launch is
// first written (supervise's writeTry), so a row that gave up on the view while a retry's decision
// was in flight would leave that retry to launch the claim the row was to stop. The second read
// waits out the whole decision, the retry's start in the runtime included, which under a Sandbox
// can take minutes; a claim the view reads live is never read that way. The caller's stop decides
// on the claim answered.
func claimToStop(machine *supervise.Machine) (supervise.Claim, bool) {
	held := machine.View().Claim
	if supervise.FailedOrRetired(held.State) {
		held = machine.Claim()
	}
	return held, !supervise.FailedOrRetired(held.State)
}

// keepsStartTask says whether held still holds a task of this start's phase and run that it will
// work: one not yet confirmed — a failed claim keeps the task it held, and a death in a turn takes
// the task back unconfirmed — or one confirmed in the turn the claim is working
// (supervise.Delivery.StillWorked). A confirmed task on a claim not working is over: the claim's
// next decision retires it. A start naming no phase holds none, which is what a production check's
// look is: each look's task is delivered whatever the claim holds. Nor is a task of news alone
// (supervise.Delivery.NewsOnly) the phase's task: a retry of a failed claim that holds only that is
// given its own task, which takes the news task's place where the retry carries an entry, and so
// the news with it (supervise's Machine.supersedes), and otherwise waits behind the news task until
// a turn has taken it. A newer entry's start of another plan task in the same run is not held
// back either (supervise.Delivery.SupersededByPlanTask). StartedBy can already have installed that
// start through Machine.queue; a pending task with this start's id is its own delivery, not
// earlier work to keep. It still reaches Handle to send it and settle the start's kept decisions.
// start is the delivery the outbox already built, the same one it gives StartedBy and Handle.
func keepsStartTask(held supervise.Claim, start *supervise.RequestDeliver) bool {
	pending := held.Pending
	return pending != nil && start != nil && start.Phase != "" && pending.ID != start.ID &&
		pending.StillWorked(start.Generation, start.Phase, held.State) && !pending.SupersededByPlanTask(*start)
}

// claimsOfIssue is the machine of every claim of issue the daemon supervises, whatever its role
// (one of Legion's six or a role the issue's plan defines), in token order (claimsOfIssueWhere). A
// claim that can still run a process is a supervised one, so this is every claim a start or a
// removal of the issue's workspace waits on.
func (r *outbox) claimsOfIssue(issue string) []*supervise.Machine {
	return r.claimsOfIssueWhere(issue, func(supervise.Claim) bool { return true })
}

// claimsOfIssueWhere is the machine of each claim of issue the daemon supervises for which keeps
// answers true, in token order, read from each claim as its machine last published it
// (supervise.Machine.Published), which waits on no decision a claim has in flight, reads no store
// and copies no claim. The claims are kept before they are sorted, so a sort orders only the
// claims kept.
func (r *outbox) claimsOfIssueWhere(issue string, keeps func(supervise.Claim) bool) []*supervise.Machine {
	var machines []*supervise.Machine
	for _, machine := range r.supervisor.supervised() {
		if held := machine.Published(); held.Issue == issue && keeps(held) {
			machines = append(machines, machine)
		}
	}
	slices.SortFunc(machines, func(a, b *supervise.Machine) int {
		return strings.Compare(string(a.Published().Token), string(b.Published().Token))
	})
	return machines
}

// retireUnstartedOfLeftIssue retires each claim of issue that no start has run against since it
// was stored (supervise.Claim.Unstarted), where issue no longer asks a claim no start has run
// against to stand (store.StandsForUnstartedClaim). A leave or a linger closes the claims it reads
// of the issue, so one that
// read them before such a claim was stored names it in no close row, and the tree's cleanup would
// wait for it; each is retired as a tree close retires a claim, but only while it is still unstarted,
// judged under the machine's lock (supervise.RequestTreeClose.IfUnstarted), so a claim an operator's
// spawn launched meanwhile is left alone, as is the claim the issue's open retro after a close holds
// (record.OpenRetroOfIssue, RunRetro.Agent), which the retro's own start brings back. left is
// whether the issue was read and stands no longer; an issue with no such claim is not read.
func (r *outbox) retireUnstartedOfLeftIssue(ctx context.Context, row record.OutboxRow, issue string) (left bool, err error) {
	unstarted := r.claimsOfIssueWhere(issue, supervise.Claim.Unstarted)
	if len(unstarted) == 0 {
		return false, nil
	}
	var stands bool
	var retroAgent claim.Token
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stands, err = store.StandsForUnstartedClaim(ctx, tx, issue, record.OutOfWorkflow); err != nil {
			return err
		}
		// A retro after a close holds its own agent's claim, which StandsForUnstartedClaim does not
		// count: its agent is the one the retro's own start brings back, not a workflow start, so
		// its token is left out of the retirement below (retro.Agent).
		retro, err := r.records.OpenRetroOfIssue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if retro != nil {
			retroAgent = retro.Agent
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("read %s again for the %d claims of it no start has run against: %w", issue, len(unstarted), err)
	}
	if stands {
		return false, nil
	}
	for _, machine := range unstarted {
		token := machine.Published().Token
		if retroAgent != "" && token == retroAgent {
			// The retro's own claim is left alone: an issue standing for nothing but its retro reads
			// as left (StandsForUnstartedClaim), so retiring it here would make the retro's start
			// relaunch it from Retired, which is waste, not loss.
			continue
		}
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token, IfUnstarted: true}); err != nil {
			return false, fmt.Errorf("retire claim %s, stored after %s left the workflow: %w", token, issue, err)
		}
		r.log.Info("outbox start: a claim no start has run against, of an issue that has left the workflow, is retired", "row", row.ID,
			"issue", issue, "claim", token)
	}
	return true, nil
}

// startAgent is the agent a start of the claim token of issue is a run of, the one value of it the
// start hands the decision that brings the claim back (supervise.StartWork.Agent): the agent the
// start names (record.SuperviseRequest.Agent), and, where it names none, the agent the steps give
// the claim's name for a claim that records none (supervise.Claim.SessionAgent) and has run nothing
// (supervise.Claim.Launched) (store.ClaimAgentFromSteps), the rule the migration that added the
// record filled every claim of the release before by; every other start that names none hands
// none. held is the claim as the start finds it, made by this try or an earlier one. The steps are
// asked whichever try of the start made the claim: a try that made it and failed before it was
// brought back leaves it so, and the retry finds it made, recording no agent. A claim that has run
// a process holds a session whose agent the steps do not show, so this hands none for it and the
// claim keeps recording none. The row itself is not written, so it reads as that release wrote it.
func (r *outbox) startAgent(ctx context.Context, issue string, token claim.Token, named stepplan.AgentID, held supervise.Claim) (stepplan.AgentID, error) {
	if named != "" || held.SessionAgent != "" || held.Launched() {
		return named, nil
	}
	return store.ClaimAgentFromSteps(ctx, r.pool, issue, token)
}

// childArchitectFirstStart says whether payload is the start of issue's own architect that a
// child's first phase start queues (workflow's childArchitectStart, from gateOpened): the
// architect's role, on an issue that is not its tree's root, naming no phase and queued for more
// than news. Its task is empty, or the request's (workflow's requestedTask) where the issue stands
// on its next change (record.OnNextChange): childArchitectStart gives the start that task while
// the open next change carries a request for new work, as it does when a request starts a child's
// next change in a running tree. That task is known by the label the request's instruction holds
// (workflow.RequestInstructionLabel), not by its whole text: such a start can wait under a parked
// tree across a release of the daemon, and a release that edits the instruction must still know
// it. A start with any other task is no such start. Other rows of that shape — a failed
// architect's revive (workflow's reviveArchitect), a released one's resume (releaseResume) — start
// a claim that exists, so supervise asks this only of a start that found none, which is the one
// that creates the claim.
//
// A start queued for news alone (record.SuperviseRequest.News) has the same shape, since the
// reconcile queues an architect's with no phase (the daemon's settleNews), and it is no first
// start. It carries news to a claim that already holds its role, and creates none: one that
// reaches no claim finishes (newsOnlyRefusal). The news stays owed on the record, and the
// reconcile the entry sweep queues (queueOwedDesignNews) tells it once a claim holds the role, since
// the start that creates or revives a child's architect (workflow's childArchitectStart) carries no
// news. Read as a first start it would wait on its backoff while the tree lingers, its root waits
// in the line, or the child's branch row is queued, where it should finish.
//
// The first start waits on the row's backoff, where every other start of a member of a tree that
// lingers finishes without acting, for as long as the tree lingers (record.Issue.Lingers) or its
// root waits in the line for the tree to be opened again (record.QueuedRoot), and then for as long
// as a branch row of the child is still queued, which the re-admission queues newer than this start
// (startRoot). Finishing it would leave the child with no architect of its own for the rest of its
// run, because nothing queues the start again: a re-admission brings back a member's own architect
// only where it holds a claim (admit's startMidPhaseMembers), and the child's later phase starts
// revive only a claim that failed (workflow's reviveArchitect). The child's notices would go to the
// architect above it (record.OwningArchitect) to its close, which R2 of dispatch://INFRA-3915 keeps
// only for a child started before that change (plan D9), and this child's first phase start did
// queue the start.
//
// The linger is read as Lingers reads it, a deadline armed, and not as one still running at the
// moment (record.Lingering), since a tree can run again after its deadline: a root past it is
// re-admitted all the same (record.Issue.Readmittable reads Lingers), even before the expiry
// applies, which itself waits for any open production check of the tree (workflow's
// lingerExpired); and a parked root whose expiry closed the tree hands over only its merging
// members, so its later re-admission resumes every other member where it stood. The root waiting
// in the line is read beside it because a re-admission clears the linger at once (admit's
// readmit) while the tree is opened only by the promotion that gives the root its slot.
//
// So the row ends in one of three ways: the tree runs again and the child's branch row finishes,
// and the start creates and spawns the claim as every first start of a child's architect does; the
// child is handed over, adopted into a live tree or taken as a root of its own, each of which moves
// it to a later generation, and supervise's generation fence finishes the start; or the child
// leaves the workflow, and the fence on its own status finishes it. Its one cost is a parked tree
// that is never re-admitted: the row retries at the backoff's 64-second cap for as long as it
// stands, two reads each try (the child and its root), and only a child whose tree left the
// workflow between its first phase start and that start's run ever has such a row.
func childArchitectFirstStart(issue record.Issue, payload record.SuperviseRequest) bool {
	if payload.Role != claim.RoleArchitect || claim.IsTreeRoot(issue.Key, issue.Tree) || payload.Phase != "" || payload.News {
		return false
	}
	return payload.Task == "" || record.OnNextChange(issue) && strings.Contains(payload.Task, workflow.RequestInstructionLabel)
}

// stopElsewhere suspends, as the daemon and keeping its session, every claim of issue that still
// runs a process in a tree other than the issue's, and is a wait (wait.ErrWaiting) until none
// does. A claim already in the issue's tree is skipped on its view, which only Retree changes, so
// a start waits on no decision a sibling claim has in flight. Once this call has stopped a claim,
// it makes close rows of that claim's former tree due now: its cleanup may have been waiting on
// that claim.
func (r *outbox) stopElsewhere(ctx context.Context, issue record.Issue) error {
	var running []string
	var left []string
	for _, machine := range r.claimsOfIssue(issue.Key) {
		tree := machine.View().Claim.Tree
		if tree == issue.Tree {
			continue
		}
		still, stopped, err := r.stopCarried(ctx, machine, issue)
		if err != nil {
			return err
		}
		if still != "" {
			running = append(running, still)
		} else if stopped && !slices.Contains(left, tree) {
			left = append(left, tree)
		}
	}
	if len(running) > 0 {
		return wait.Errorf("start of %s in tree %s waits for %s to stop", issue.Key, issue.Tree, strings.Join(running, ", "))
	}
	for _, tree := range left {
		if err := r.wakeTreeCloses(ctx, tree); err != nil {
			return err
		}
	}
	return nil
}

// stopCarried suspends machine's claim, as the daemon and keeping its session, while it runs a
// process in a tree other than issue's, its stop bounded where that tree's close would have ended
// the turn (carriedStopDeadline). It answers the claim as "token:state in tree T" while it still
// runs there; stopped says it ran when this call began and runs nothing when it returns. A
// suspension the claim holds for its turn or its boot is no error: the caller waits on its backoff
// and asks again.
//
// It reads the claim through supervise.Machine.Claim, before the stop and after it: each read
// decides whether the claim still has to stop, which is "a check a decision must not race"
// (supervise.Machine.Claim).
func (r *outbox) stopCarried(ctx context.Context, machine *supervise.Machine, issue record.Issue) (still string, stopped bool, err error) {
	held := machine.Claim()
	token := held.Token
	if held.Tree == issue.Tree || held.RunsNothing() {
		return "", false, nil
	}
	var oldRoot *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		oldRoot, err = r.records.Issue(ctx, tx, held.Tree)
		return err
	}); err != nil {
		return "", false, fmt.Errorf("read the root of tree %s, which claim %s still runs in: %w", held.Tree, token, err)
	}
	held, err = suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon,
		Deadline: carriedStopDeadline(oldRoot, r.now(), r.supervisor.deps.Timeouts.Stop),
		Reason:   fmt.Sprintf("%s moved from tree %s to tree %s", issue.Key, held.Tree, issue.Tree)})
	if err != nil {
		return "", false, err
	}
	if !held.RunsNothing() {
		return fmt.Sprintf("%s:%s in tree %s", token, held.State, held.Tree), false, nil
	}
	return "", true, nil
}

// stopInLeftTree handles a suspend or tree close that names a tree its issue has left. It stops a
// machine only while the claim still stands in payload.Tree, waits for a stored claim in that tree
// until its machine is available, and otherwise finishes without acting. The claim is the one the
// row names, else its role's own token (record.SuperviseRequest.ClaimOf), which supervise reads
// once and hands down: two claims of one issue can hold one role (a numbered agent of it,
// `<role>-<n>`, on its own claim beside the role's own claim) — and a row of the old tree's close
// names each claim that is not its role's own (workflow's claimTargets).
// This row and a new-tree start run on the issue's lifecycle lane, so the claim cannot be
// re-pointed between this check and the suspension. A stop this call completes wakes the old
// tree's close rows; this row releases no tree resources itself.
func (r *outbox) stopInLeftTree(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) error {
	machine, found := r.supervisor.Machine(token)
	if !found {
		may, err := r.trees.StoredClaimMayRunIn(ctx, token, payload.Tree)
		if err != nil {
			return err
		}
		if may {
			return wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for the supervising machine of its stored claim %s",
				payload.Op, payload.Tree, issue.Key, issue.Tree, token)
		}
		return nil
	}
	if machine.View().Claim.Tree != payload.Tree {
		return nil
	}
	still, stopped, err := r.stopCarried(ctx, machine, issue)
	if err != nil {
		return err
	}
	if still != "" {
		return wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for %s to stop", payload.Op, payload.Tree,
			issue.Key, issue.Tree, still)
	}
	if !stopped {
		return nil
	}
	return r.wakeTreeCloses(ctx, payload.Tree)
}

// wakeTreeCloses makes every close row of tree on the issues still in it due now (TreeCloses), in
// a transaction of its own, which owns the commit hooks the expedites register (projectRecords,
// pg.OnCommit), each moved row's lane woken once it commits, and the hook that logs the rows it
// moved.
func (r *outbox) wakeTreeCloses(ctx context.Context, tree string) error {
	now := r.now()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		closes, err := r.records.TreeCloses(ctx, tx, tree)
		if err != nil {
			return err
		}
		var woken []int64
		for _, due := range closes {
			moved, err := r.records.ExpediteOutbox(ctx, tx, due, now)
			if err != nil {
				return err
			}
			if moved {
				woken = append(woken, due.ID)
			}
		}
		if len(woken) > 0 {
			pg.OnCommit(ctx, func() { r.log.Info("outbox close rows woken", "tree", tree, "rows", woken) })
		}
		return nil
	}); err != nil {
		return fmt.Errorf("wake the close rows of tree %s: %w", tree, err)
	}
	return nil
}

// carriedStopDeadline is when a carried child's role still running in its old tree, under oldRoot,
// is stopped if its turn has not ended: at the old root's linger expiry, where that tree's close
// would have ended it, so a turn the linger leaves room for ends on its own. A root that no longer
// lingers (or is not recorded) has no close left to wait for, so the stop is bounded as the
// operator's is, at stop after now.
func carriedStopDeadline(oldRoot *record.Issue, now time.Time, stop time.Duration) time.Time {
	if oldRoot != nil && oldRoot.LingerUntil != nil {
		return *oldRoot.LingerUntil
	}
	return now.Add(stop)
}

// reservedTreeClose runs a workflow tree close through its tree's durable cleanup reservation, and
// does so before any stale-close fence. A close reserves only while the root still lingers at the
// close's generation. Once it has, a re-admission that ends that linger cannot open the tree's next
// epoch until the cleanup confirms, so every close row of the tree, however stale its own or its
// root's generation has become, still retires its claim and drives the cleanup; were the fences to
// finish those rows without acting, the reservation would never confirm and the re-admitted tree
// would wait forever. The cleanup (store.CleanupReservedTree) waits until every stored claim of the
// tree has retired, then has the runtime release what it holds for the tree and confirms the
// reservation; it is a wait while another close row of the tree runs it. It reports false, acting
// on nothing, when the tree holds no unconfirmed reservation and this close could not take one,
// and false too when another close row confirmed the reservation after this one found it: the
// close that confirmed it ends the tree's pods and tells admission. The ordinary fences then
// decide. A cleanup that finished ends the pods of the tree's issues (endTreePods).
func (r *outbox) reservedTreeClose(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	lifecycle, reserved, err := r.trees.ReserveWorkflowTreeCleanup(ctx, r.project, payload.Tree, payload.Linger)
	if err != nil {
		return true, fmt.Errorf("reserve cleanup of workflow tree %s: %w", payload.Tree, err)
	}
	if !reserved {
		return false, nil
	}
	if machine, found := r.supervisor.Machine(token); found {
		if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
			return true, fmt.Errorf("close the tree of claim %s: %w", token, err)
		}
	}
	r.forgetIdleRelease(ctx, row.Issue)
	if err := r.trees.CleanupReservedTree(ctx, r.project, payload.Tree, lifecycle.Epoch, r.supervisor.deps.Runtime); err != nil {
		if errors.Is(err, treelifecycle.ErrLifecycleClosed) {
			return false, nil
		}
		return true, err
	}
	r.endTreePods(ctx, row.Issue, payload.Tree)
	// The confirmation commits outside any fact, so no fact owes the admission pass a root waiting
	// for this cleanup needs (record.PassedTreeCleanup): the handlers are told, and admission owes it.
	// The tell comes after the old tree's pods have ended, so the owed pass this tell starts cannot
	// admit the root while their end (podEnded's rename and keep) still runs.
	intake.TellCleanupConfirmed(r.handlers...)
	return true, nil
}

// endPods runs the end of issues' pods (podEnded), where attach set it.
func (r *outbox) endPods(ctx context.Context, issues ...string) {
	if r.podEnded != nil {
		r.podEnded(ctx, issues)
	}
}

// endTreePods runs the end of the pods of tree's issues (podEnded) once the tree's cleanup released
// what the runtime held for it, which under the Sandbox runtime waits until no Sandbox of the tree
// is left: each issue the record holds in tree, and issue, the close row's own. A read of the
// tree's issues that fails is logged and ends the pod of issue alone, since the cleanup is done and
// a retry of the row would not run it again; the next boot's rename pass writes what this one left.
func (r *outbox) endTreePods(ctx context.Context, issue, tree string) {
	if r.podEnded == nil {
		return
	}
	var members []record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		members, err = r.records.TreeIssues(ctx, tx, tree)
		return err
	}); err != nil {
		r.log.Warn("outbox: the issues of a cleaned-up tree could not be read for the end of their pods; the row's own issue's pod is ended alone",
			"tree", tree, "issue", issue, "error", err)
	}
	issues := []string{issue}
	for _, member := range members {
		if member.Key != issue {
			issues = append(issues, member.Key)
		}
	}
	r.podEnded(ctx, issues)
}

// root is issue's tree root as recorded, nil when it is not, read in a transaction of its own
// just before the executor acts on a row.
func (r *outbox) root(ctx context.Context, issue record.Issue) (*record.Issue, error) {
	var root *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		root, err = r.records.Issue(ctx, tx, issue.Tree)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the tree root of %s: %w", issue.Key, err)
	}
	return root, nil
}

// startRoot is root for a start and, when first asks, what the first start of a child's own
// architect that found no claim (childArchitectFirstStart) still waits for, "" for nothing: the
// tree of root to run again, while root lingers or waits in the line for its tree to be opened
// (record.QueuedRoot, under the design-gate steps the project gates); then the branch of issue,
// while a branch row of it is still in the outbox (record.Store.BranchQueued). The ordering rule
// holds a start behind an older branch row of its issue alone (record's outboxInOrder), and a
// re-admission queues the child's branch row again, newer than this start, which may have waited
// out the whole linger: so the wait on the row keeps the order the child's first phase start
// queued the two in (workflow's gateOpened), and no role of the issue starts before its branch
// exists. It is all read in one read-only repeatable-read transaction, so the rule judges one state
// of the root, its gate and the outbox, once per try and for that start alone: the gate is not read
// of a root that lingers, nor the branch row of a tree that does not run.
func (r *outbox) startRoot(ctx context.Context, issue record.Issue, first bool) (*record.Issue, string, error) {
	var root *record.Issue
	waitsFor := ""
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if root, err = r.records.Issue(ctx, tx, issue.Tree); err != nil || root == nil || !first {
			return err
		}
		waits := root.Lingers()
		if !waits {
			lifecycle, gate, err := record.RootFacts(ctx, r.records, tx, *root, r.gatedSteps)
			if err != nil {
				return err
			}
			waits = record.QueuedRoot(*root, lifecycle, gate)
		}
		if waits {
			waitsFor = fmt.Sprintf("the tree of %s to run again", root.Key)
			return nil
		}
		branch, err := r.records.BranchQueued(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if branch {
			waitsFor = fmt.Sprintf("the branch of %s, which a row of the outbox has still to create", issue.Key)
		}
		return nil
	}); err != nil {
		return nil, "", fmt.Errorf("read the tree root of %s: %w", issue.Key, err)
	}
	return root, waitsFor, nil
}

// stopWithoutMachine is a stop row — a suspend or an issue close — that finds no machine for its
// claim. Creation persists a claim before publishing its machine in memory, and the stop must not
// be consumed in that interval: while the stored claim may still hold a process, the row waits for
// the machine the later publish brings; a claim that runs nothing, or none at all, leaves it
// nothing to stop.
func (r *outbox) stopWithoutMachine(ctx context.Context, row record.OutboxRow, token claim.Token) error {
	pending, err := r.trees.StoredClaimMayRun(ctx, token, row.ID)
	if err != nil {
		return err
	}
	if pending {
		return wait.Errorf("stop claim %s: waiting for its stored claim's supervising machine", token)
	}
	return nil
}

// suspendIssue is the issue_suspend executor, the durable effect of a close, a park, a linger or
// the close of an issue's last production check: the runtime suspends the issue's Sandbox under
// its pod lock once the store authorizes the close (store.IssueSuspension), waits its pod out and deletes it
// (runtime.IssueSuspender). A pod the runtime deleted, or found gone, once the store authorized
// it, ends the pause's hold of that pod (podDeleted); a pod whose close the store did not refuse
// ends (endPods).
func (r *outbox) suspendIssue(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	if r.supervisor == nil {
		return errors.New("issue suspension executor has no claim supervisor")
	}
	suspender, ok := r.supervisor.deps.Runtime.(runtime.IssueSuspender)
	if !ok {
		return nil
	}
	closing := store.IssueClose{Issue: row.Issue, Tree: value.Tree, IssueGeneration: value.Generation,
		TreeGeneration: value.TreeGeneration, Row: row.ID, TurnStart: value.TurnStart}
	// ended and authorized are the store's answer under the runtime's pod lock, read by two
	// rules. A close the store refused finishes without acting and may leave the pod standing, so
	// it turns both false. The pause's hold of the pod is the store's own record, so it ends only
	// on a close the store authorized: authorized starts false. The end of the pod also follows a
	// runtime that stops the pod without asking the store, its nil return being the stop: ended
	// starts true.
	ended, authorized := true, false
	if err := suspender.SuspendIssue(ctx, row.Issue, value.Tree, func(ctx context.Context) (bool, error) {
		// A close takes the pod its check read, or was queued over, or nothing
		// (record.IssueSuspend.PodUID): the pod a clean read found clean, or the pod a person's
		// confirmation let go where no path could read it. It is read under the pod lock: a pod
		// that took its place is one no read showed clean and no person confirmed, so the
		// suspension finishes without acting, and the next pass decides that pod.
		if value.PodUID != "" && !r.holdsPod(row.Issue, value.PodUID) {
			r.log.Info("outbox: the pod the close's check read is no longer the issue's pod; the suspension takes nothing",
				"issue", row.Issue, "readPod", value.PodUID)
			ended = false
			return false, nil
		}
		act, err := r.trees.IssueSuspension(ctx, r.project, closing, record.OutOfWorkflow)
		ended = act
		authorized = act && err == nil
		return act, err
	}); err != nil {
		return err
	}
	if authorized {
		if err := r.podDeleted(ctx, row.Issue, "the issue's close, park, linger or production check deleted its pod"); err != nil {
			return err
		}
	}
	if ended {
		r.endPods(ctx, row.Issue)
	}
	return nil
}

// podDeleted ends the hold a project's pause has on issue's pod once a row has deleted that pod
// (decision 13 of dispatch://INFRA-3759): the issue's suspension (suspendIssue) and a release's
// teardown (releaseIssue). The tree's cleanup ends the holds of its pods in its own transaction
// (store.CleanupReservedTree). The end takes the issue's lock (store.EndPausePodHoldTx), as every
// writer of a pod hold does. A failed end fails the row, whose retry deletes nothing more, since
// the pod is gone, and ends the hold.
func (r *outbox) podDeleted(ctx context.Context, issue, why string) error {
	ended, err := r.trees.EndPausePodHold(ctx, r.dispatchProject, issue, store.PausePodHoldDeleted, r.now().UTC())
	if err != nil {
		return err
	}
	if ended {
		r.log.Info("pause: a pod's hold ended; the pod was deleted", "issue", issue, "reason", why)
	}
	return nil
}

// releaseIssue is the last act of an idle pod's release, run once the workspace check has found
// nothing in the workspace that origin does not hold (checkIssueWorkspace) and every role stop of
// the release has suspended its claim: it asks the runtime's release (runtime.IssueReleaser),
// which suspends the issue's Sandbox and waits its pod out. A later wake brings the issue's pod
// back (for a pod an open production check or a retro after a close keeps, only the wake of the
// claim that work uses), so the runtime keeps a Sandbox that owns the issue's kept volume,
// Suspended, with that volume, for the issue's next pod, and deletes the Secrets that the next
// launch writes again. It deletes every other Sandbox with the role Secrets it owns, and nothing
// of such a pod's disk survives that.
// That is why the check runs first and the teardown waits for it (store.IssueRelease).
//
// It is the last act of the other release rule too: the release of a pod no role can use
// (workflow.UnownedPodRelease), whose every claim is already failed, retired or suspended. No role
// stop runs before it there, since no role is running; where the release deletes the disk, the
// check before it is the pod's launcher's read (checkIssueWorkspace, record.IssueWorkspaceCheck's
// Launcher), and this teardown runs only once that read found nothing that origin does not hold.
// Its teardown is told from an idle one by the kind its mark carries
// (store.ReleaseDecision.SuspendsNoRole). Such a release
// records no roles, arms no backstop, and logs a line of its own
// naming the Sandbox it released and the state every claim of the issue stood in; each of those
// is explained where it is done.
//
// A release the store no longer authorizes — one whose issue has left the workflow since, or one
// whose pod has been given work again — is cancelled: the pod stays and the claims the release
// suspended are resumed. The authorization the
// teardown acts on is the one the runtime took under its pod lock, not the one this row read
// before it: a notice or a hook prompt runs on a lane of its own, and the wake it makes
// can resume a role between the two reads. So the inner answer is what is carried out — a
// cancel there cancels, and a release that is over by then does nothing — and a pod that still
// stands is never recorded as released, nor given a backstop, nor stripped of its backstops.
//
// A teardown of a release that is over acts on nothing and undoes nothing: a role stop that
// cancelled this release has already resumed what it suspended, and a release that finished
// left the pod gone.
//
// The teardown is one-way from the runtime's read of the store under its pod lock, just before
// the runtime takes the pod: that read commits the release where it acts
// (store.Store.CommitIssueRelease). The runtime reads the issue's Sandbox under that lock first,
// and it asks the store only for a Sandbox of the issue and tree, or for one already gone. It
// refuses a Sandbox labelled for another project, issue or tree before it asks, so that refusal
// commits nothing: the row runs again, and a later takeover or queued start can still cancel the
// release. A step of the runtime after the commit can fail once the pod is gone, and the row then
// runs again. That attempt reads the mark as committed (store.ReleaseDecision.Committed): it
// cancels nothing, and it asks the runtime again, whose steps are each done at most once (a
// Sandbox already gone is done, a Suspended one is not patched again, a Secret already gone
// counts as deleted). Once the runtime has answered, the release's record is the first step, and
// it names the release's mark (store.Store.RecordPodRelease). A record that cannot be written is
// the teardown's error: the mark stands, and the row runs again on the outbox's backoff, until
// workflow.WakeHeldForRelease after the mark (store.ReleaseDecision.MarkedAt), R3's bound. The
// attempt at or past that bound gives up on the record (recordGivenUp) and finishes the steps that
// are left. Its last write, in place of the clear of the mark, settles the wakes taken under the
// mark in place of the record, writes no pod release and clears the mark, in one transaction
// (settleGivenUp, store.Store.SettleUnrecordedRelease), so no wake is taken between the settle and
// the clear. Once that transaction commits, it logs one ERROR line naming the issue, the release
// and the write's error, and the row finishes. A later step that fails runs the row again too.
// Where the record was written, that attempt reads the mark as a release that took its pod
// (store.ReleaseDecision.PodTaken): it asks the runtime nothing, cancels nothing, and finishes the
// steps that are left. A cancel then would resume roles in a pod that is gone and drop the wakes
// the record already counted. Where the teardown gave up on the record, no record names the mark:
// that attempt reads it as committed (store.ReleaseDecision.Committed), cancels nothing, asks the
// runtime again, and writes the record or gives up on it again. The release line follows the
// record's first write, so it is logged once, by the attempt whose record lands, and a teardown
// that gave up on its record logs none.
//
// A release takes the pod it was marked over or nothing (record.IssueRelease.PodUID): the pod its
// check read and found clean, through a role or the pod's launcher, or the pod a person's
// confirmation let go where no path could read it. Whether the runtime still holds that pod is
// read under its pod lock, before the store is. Where the release's workspace check read the disk
// (teardownScope), the teardown then reads the stops of the project's pauses over the pod it takes,
// the pod the check names, else the pod the runtime holds for the issue now (livePod), in two
// halves, owed views first and the store's rows second, as the release passes read them. A pause
// that began after the check can have stopped a role in the pod before the release's own role stop
// reached it, and that role can have left a commit that only the read of every head counts.
//
//   - The claims' machines are read first, on their published views (pauseStopViews,
//     supervision.issueStopViews), never waiting on a decision. A machine of the issue's claims in
//     a decision at that reading keeps the pod, whatever the check's scope, as a replacement by
//     issue gives itself up for one (issuePodKept): the decision can be a pause's stop it has not
//     published yet. The teardown takes nothing, commits nothing and runs again on the row's
//     backoff (wait.ErrWaiting, teardownDecidingWait), by which time the decision has ended. The
//     stops the machines owe the store, whose records did not land, go to the commit.
//   - The commit (store.Store.CommitIssueRelease) makes the one decision, handed the pod, whether
//     the check read every head clean and the owed stops (store.PauseStopFence). It reads the
//     store's stopped rows in its own transaction, and a stop that covers the pod, one a machine
//     owes or one whose record committed before that commit, even after the reading of the views,
//     cancels the release over any other check, with store.ReleaseCausePauseStopped, and commits
//     nothing. A stop after it finds the release committed, which no stop undoes. Such a cancel
//     records workflow.IdleHoldPauseStoppedAfterCheck, and its line names the issue, the pod, the
//     scope of the check's read and that hold (pauseStoppedAfterCheckLine). The pod and its roles
//     stay as any cancel leaves them, and the next pass decides the pod afresh, with the read of
//     every head, since the stop covers it.
//
// Where the runtime no longer holds the pod the release was marked over, the store is read without
// a commit (store.Store.IssueRelease), which cancels a release for two causes only,
// store.ReleaseCauseOvertaken and store.ReleaseCauseUnauthorized (store.ReleaseCausePaused is the
// workspace check's alone, IssueReleaseCheck), and the daemon changes one answer of it:
// store.ReleaseActs for a mark that is neither committed nor recorded (!Committed && !PodTaken)
// becomes a cancel for store.ReleaseCauseOvertaken, since the pod in the old pod's place is one no
// read showed clean and no person confirmed. A line names the pod and the scope of the check's
// read. Every other answer stands, and a cancel keeps the hold that releaseHold gives its cause:
//
//   - store.ReleaseOver, a release whose mark no row holds any more, does nothing and records no
//     hold;
//   - a cancel for store.ReleaseCauseOvertaken, where the pod was given work after the mark,
//     records workflow.IdleHoldOvertaken, the hold the changed answer records too;
//   - a cancel for store.ReleaseCauseUnauthorized, where the issue started verifying, its run
//     moved on, it left the workflow, its tree lingers or its cleanup is reserved, records
//     workflow.IdleHoldUnauthorized;
//   - store.ReleaseActs for a mark that is committed or recorded acts, since an earlier attempt was
//     authorized to take that pod, and the teardown finishes the release as above, whatever the
//     stops and the machines say now.
//
// A teardown of the release of a pod no role can use that took nothing records no pod release and
// logs no release line, which would count one release twice, and logs instead that it found no
// Sandbox to release; it still ends the pause's hold on the pod, runs the end of the pod and
// clears the mark, which are owed whoever took the pod. Whether it took the pod is the runtime's
// own answer (runtime.IssueReleaser), not a read made before it, together with the mark's note of
// an earlier attempt that came to the runtime's first write: store.ReleaseTeardown states the rule,
// the protocol and the window it leaves. A release whose record stands took the pod. The idle
// release's teardown records its release and logs its line whatever the runtime answered.
func (r *outbox) releaseIssue(ctx context.Context, row record.OutboxRow, payload record.IssueRelease) error {
	if r.supervisor == nil {
		return errors.New("issue release executor has no claim supervisor")
	}
	releaser, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser)
	if !ok {
		// A runtime with no shared issue resources has no pod to release.
		return nil
	}
	releasing := store.IssueReleased{Issue: row.Issue, Tree: payload.Tree, IssueGeneration: payload.Generation,
		TreeGeneration: payload.TreeGeneration, Row: row.ID}
	first, err := r.trees.IssueRelease(ctx, r.project, releasing, record.OutOfWorkflow)
	if err != nil {
		return err
	}
	switch first.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release teardown finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return nil
	case store.ReleaseCancel:
		hold, why := releaseHold(first.Cause)
		return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
	}
	// The runtime reads the store again under its pod lock, which is what orders the teardown
	// against a physical start, and that read is the one the pod is taken on: it is kept here
	// and acted on below. A runtime that takes the pod without asking leaves this read's answer
	// standing, which is the same release. That read is the teardown's point of no return, so it
	// commits the release where it acts (store.Store.CommitIssueRelease): the runtime's steps after
	// it can fail once the pod is gone, and the teardown that runs again then acts and never
	// cancels.
	//
	// Where the check read the disk, the teardown first reads the claims' machines on their views
	// (stopViewsOf): a machine in a decision keeps the pod for this attempt (teardownDecidingWait),
	// and the stops the machines owe go to the commit with the pod and the check's proof
	// (store.PauseStopFence). The commit reads the store's stopped rows itself, after these views,
	// so a stop whose record lands between the two is in one of them, and it decides the cancel for
	// a stop of either.
	//
	// Where the runtime no longer holds the pod the release was marked over (record.IssueRelease.PodUID),
	// that read commits nothing, since a committed release cannot be cancelled, and the daemon
	// changes one answer of it only: store.ReleaseActs for a mark that is neither committed nor
	// recorded (!Committed && !PodTaken) becomes a cancel for store.ReleaseCauseOvertaken.
	// store.ReleaseOver, a cancel the store decided and store.ReleaseActs for a committed or
	// recorded mark keep their answers, and a cancel keeps the hold releaseHold gives its cause.
	// The comment of releaseIssue says what each answer does.
	decision := first
	scope := teardownScope(payload, !first.SuspendsNoRole)
	authorize := func(ctx context.Context) (bool, error) {
		pod := payload.PodUID
		if pod != "" && !r.holdsPod(row.Issue, pod) {
			inner, err := r.trees.IssueRelease(ctx, r.project, releasing, record.OutOfWorkflow)
			if err != nil {
				return false, err
			}
			if inner.Act == store.ReleaseActs && !inner.Committed && !inner.PodTaken {
				r.log.Info("outbox: the pod the release was marked over is no longer the issue's pod; the teardown takes nothing and the release is cancelled",
					"issue", row.Issue, "readPod", pod, "workspaceReadScope", scope)
				inner.Act, inner.Cause = store.ReleaseCancel, store.ReleaseCauseOvertaken
			}
			decision = inner
			return inner.Act == store.ReleaseActs, nil
		}
		var fence store.PauseStopFence
		if scope != "" {
			if pod == "" {
				pod = livePod(r.supervisor.deps.Runtime, row.Issue)
			}
			views := r.stopViewsOf(row.Issue)
			if views.deciding.token != "" {
				return false, wait.Errorf("%s: issue %s, pod %q, the machine of claim %s", teardownDecidingWait, row.Issue, pod, views.deciding.token)
			}
			fence = store.PauseStopFence{Pod: pod, AllHeadsClean: scope == shimwire.ReadScopeAllHeads && !payload.ReadConfirmed, Owed: views.owed}
		}
		inner, err := r.trees.CommitIssueRelease(ctx, r.project, releasing, fence, record.OutOfWorkflow)
		if err != nil {
			return false, err
		}
		if inner.Act == store.ReleaseCancel && inner.Cause == store.ReleaseCausePauseStopped {
			r.log.Info(pauseStoppedAfterCheckLine,
				"issue", row.Issue, "pod", pod, "workspaceReadScope", scope, "hold", workflow.IdleHoldPauseStoppedAfterCheck.String())
		}
		decision = inner
		return inner.Act == store.ReleaseActs, nil
	}
	// A release that suspends no role reads the two facts its own line carries — the Sandbox the
	// teardown is about to release, and the state of every claim of the issue — and reads both
	// before the teardown, because the pod and its claims are exactly what the teardown changes.
	var sandboxName string
	var claims store.ClaimStates
	if decision.SuspendsNoRole {
		sandboxName = r.issueSandboxName(row.Issue)
		if claims, err = r.trees.ClaimStatesIn(ctx, r.project, row.Issue); err != nil {
			return err
		}
	}
	// A release whose record stands has taken its pod already: this row is its teardown run
	// again after a step of its own failed (store.ReleaseDecision.PodTaken). The runtime is not
	// asked again, and the steps below finish the release; the record answers the row it wrote and
	// writes nothing. A committed release (store.ReleaseDecision.Committed) asks the runtime again.
	//
	// records is whether this teardown records its release: one whose record stands, one that
	// records it whatever the runtime answers (recordsAnyway), or one whose runtime took the pod
	// (store.ReleaseTeardown).
	records := first.PodTaken
	if !first.PodTaken {
		// recordsAnyway is whether this teardown records its release whatever the runtime answers:
		// the idle release always does, and the release of a pod no role can use does where its
		// mark says an earlier attempt came to the runtime's first write (store.ReleaseTeardown).
		// Where it does not, the runtime's callback notes that on the mark, just before the
		// runtime's first write, and once; where it does, there is nothing to note and the runtime
		// is given no callback.
		recordsAnyway := !decision.SuspendsNoRole || first.Teardown == store.TeardownReached
		var writing func(context.Context) error
		if !recordsAnyway {
			writing = func(ctx context.Context) error {
				return r.trees.NoteReleaseTeardown(ctx, r.project, row.Issue, decision.Release, store.TeardownReached)
			}
		}
		released, err := releaser.ReleaseIssue(ctx, row.Issue, payload.Tree, authorize, writing)
		if err != nil {
			return err
		}
		switch decision.Act {
		case store.ReleaseOver:
			r.log.Info("outbox release teardown finished without acting: the pod's release was over when the runtime asked",
				"row", row.ID, "issue", row.Issue)
			return nil
		case store.ReleaseCancel:
			hold, why := releaseHold(decision.Cause)
			return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
		}
		records = recordsAnyway || released
	}
	// The record of the release comes first, before the teardown's own steps that can fail: it
	// names the release's mark, so a teardown that runs again after one of them failed finishes
	// the release, does not ask the runtime again and records no second release
	// (store.Store.RecordPodRelease). A record that cannot be written is the teardown's error: the
	// mark stands, and the row runs again on the outbox's backoff, until
	// workflow.WakeHeldForRelease after the mark. The attempt at or past that bound gives up on
	// the record (recordGivenUp) and finishes the steps below, and its last write is the settle, in
	// place of the clear of the mark (settleGivenUp). A release that suspended no role records no
	// roles. The release line follows the record's first write, and a retry whose record was
	// already written logs it no second time (recordPodRelease). The line names the read the
	// release's workspace check made before it (teardownRead): its scope, the pod and what it found.
	//
	// unrecorded is the error of the write of rel, the release's record, where this teardown gave
	// up on that record, and nil otherwise: the last write settles the release in rel's place where
	// it is set and clears the mark where it is nil (clearOrSettleRelease).
	var unrecorded error
	var rel store.PodRelease
	if records {
		suspended := decision.Suspended
		if decision.SuspendsNoRole {
			suspended = nil
		}
		rel = r.podRelease(row.Issue, payload.PodUID, decision.Release, payload.Generation, suspended)
		wrote, err := r.recordPodRelease(ctx, rel)
		if err != nil {
			if !r.recordGivenUp(decision) {
				return err
			}
			unrecorded = err
		}
		read := teardownRead(scope, payload.PodUID, payload.ReadConfirmed)
		switch {
		case wrote && decision.SuspendsNoRole:
			r.log.Info("outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation,
					"sandbox", sandboxName, "claims", claims}, read...)...)
		case wrote && payload.ReadConfirmed:
			// The check found no path of the pod that can read the workspace, and a person's
			// confirmation let the release go on (declineRelease): the line says so, and never that
			// the read found nothing.
			r.log.Info("outbox: released the idle pod of an issue that no path could read, on a person's confirmation that its workspace could go; its roles resume in the same sessions at the next wake",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation}, read...)...)
		case wrote:
			// A release that stops live roles reaches teardown only after its workspace check
			// found no work (store.IssueRelease).
			r.log.Info("outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake",
				append([]any{"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation}, read...)...)
		}
	}
	// The pod is gone, whichever act took it: the hold a project's pause had on it holds nothing
	// now (decision 13 of dispatch://INFRA-3759).
	gone := "a release's teardown deleted the pod"
	if !records {
		gone = "a release's teardown found the pod already gone"
	}
	if err := r.podDeleted(ctx, row.Issue, gone); err != nil {
		return err
	}
	// The end of its pod (podEnded) runs here, on the issue's lifecycle lane and before the
	// release's mark is cleared below, so a start queued behind the release waits for it.
	r.endPods(ctx, row.Issue)
	if decision.SuspendsNoRole {
		// No role was suspended, so the record carries none. No
		// backstop is armed either, which is the one act of the idle release this one must not
		// make: armBackstops cancels the issue's open backstops before arming at most one of
		// its own, and this release owes no wake. It
		// suspended no claim, and a claim an earlier idle release left `released` must keep the
		// backstop that release armed for it — the pod this teardown took down is not the pod
		// that claim is waiting to come back to.
		if !records {
			r.log.Info("outbox: the release found no Sandbox of the issue to release and released nothing",
				"issue", row.Issue, "tree", payload.Tree, "generation", payload.Generation, "claims", claims)
		}
		return r.clearOrSettleRelease(ctx, row.Issue, rel, unrecorded)
	}
	// The pod is gone, so the backstop is armed now and not before: a release that stopped short
	// left the pod standing and needs none. Arming cancels the previous release's backstops too,
	// since that pod is gone and its backstop has nothing left to bring back.
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if err := r.armBackstops(ctx, issue); err != nil {
		return err
	}
	return r.clearOrSettleRelease(ctx, row.Issue, rel, unrecorded)
}

// teardownRead is the read the release's workspace check made before the teardown, as the release's
// line names it in the words of the check's and the update round's lines (workspaceRead.attrs):
// what it found, nothing that origin lacks, since a check that found work or failed cancelled the
// release, but for a read that a person's confirmation let through (below), and the teardown waits
// for the check (store.IssueRelease); its scope (teardownScope,
// which releaseIssue reads once); and podUID, the pod it was made over, the pod the teardown takes
// (record.IssueRelease.PodUID), the pod the pass read the runtime holding, whoever made the read,
// and "" where the runtime could not name it. A release whose check read no disk (scope "") names
// none. A check that found no path of the pod that can read it and went on by a person's
// confirmation (confirmed, record.IssueRelease.ReadConfirmed) made a read that failed, so the line
// says so and that the confirmation let it through, never that the read found nothing.
func teardownRead(scope, podUID string, confirmed bool) []any {
	switch {
	case scope == "":
		return []any{"workspaceRead", "none"}
	case confirmed:
		return []any{"workspaceRead", "failed", "workspaceReadScope", scope, "workspaceReadPod", podUID,
			"workspaceReadError", "no path of the pod could read its workspace", "workspaceReadConfirmed", true}
	}
	return []any{"workspaceRead", "found no work", "workspaceReadScope", scope, "workspaceReadPod", podUID}
}

// readScopeUnrecorded is no read's scope and no row's value: it is only the word a release's
// teardown logs for the scope of a row that binds a pod and names no scope, which a release older
// than the row's scope field wrote over its launcher's read (teardownScope). A row's validation
// refuses it (internal/record's IssueRelease.ReadScope), and nothing reads it as the read of every
// head.
const readScopeUnrecorded = "unrecorded"

// teardownScope is the scope of the read the release's workspace check made before payload's
// teardown (record.IssueRelease.ReadScope), and "" where the check read no disk. The teardown
// reads it once, for its stop fence and for each of its lines. idle is whether the release is an
// idle release, every one of which reads the disk first: its row with no scope is one the release
// before wrote, whose check made the ordinary read. A release of a pod no claim owns whose row
// names no scope and binds no pod read no disk, as one whose Sandbox keeps the volume; one whose
// row binds a pod but names no scope is one the release before wrote over its launcher's read,
// whose scope that release did not record (it read every head where a pause's hold stood), and
// its scope is readScopeUnrecorded: a word of the teardown's lines alone, which the fence does not
// read as the clean read of every head.
func teardownScope(payload record.IssueRelease, idle bool) string {
	switch {
	case payload.ReadScope != "":
		return payload.ReadScope
	case idle:
		return shimwire.ReadScopeOrdinary
	case payload.PodUID != "":
		return readScopeUnrecorded
	}
	return ""
}

// pauseStoppedAfterCheck is why a release's teardown takes nothing where a stop of a project's
// pause covers the pod over a workspace check that did not read every head of its disk clean
// (store.ReleaseCausePauseStopped, releaseIssue): the reason of the release's cancel
// (cancelRelease, releaseHold), and the cause the teardown's line of that cancel names
// (pauseStoppedAfterCheckLine).
const pauseStoppedAfterCheck = "a project's pause stopped a role in the pod after the release's workspace check, which did not read every head of its disk"

// pauseStoppedAfterCheckLine is the line the teardown writes where it cancels the release for such
// a stop (releaseIssue's authorize), with the issue, the pod, the check's scope and the hold.
const pauseStoppedAfterCheckLine = "outbox: " + pauseStoppedAfterCheck + "; the teardown takes nothing and the release is cancelled"

// teardownDecidingWait is the wait of a release's teardown that found the machine of a claim of the
// issue in a decision at its reading of the claims' views (releaseIssue's authorize, stopViewsOf): the
// decision can be a pause's stop that the machine has not published, neither owed nor recorded, so
// the teardown takes nothing and commits nothing, and its row runs again on the outbox's backoff
// (wait.ErrWaiting), as a replacement by issue gives itself up for a machine in a decision
// (issuePodKept).
const teardownDecidingWait = "the release's teardown takes nothing while the machine of a claim of its issue is in a decision, which may be a pause's stop that it has not published yet"

// stopViewsOf is the daemon's one reading of the machines of issue's claims (pauseStopViews,
// supervision.issueStopViews), and none where no reading is wired: no stop owed and no machine
// deciding.
func (r *outbox) stopViewsOf(issue string) stopViews {
	if r.pauseStopViews == nil {
		return stopViews{}
	}
	return r.pauseStopViews(issue)
}

// issueSandboxName is the name the runtime holds issue's Sandbox under, and "" where there is
// none to be had: a runtime that runs no issue pods, which is the same type assertion the boot
// makes before it attaches the idle pass (issuePods, workflowRuntime.attachIdleRelease), or one
// that no longer holds a Sandbox for this issue. It is read for the line the release of a pod
// no role can use logs, and a name that cannot be read leaves that line's Sandbox empty rather
// than failing the row: the pod is released either way, and a teardown failed for want of a
// name is one its lane would run again.
func (r *outbox) issueSandboxName(issue string) string {
	podRuntime, ok := r.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return ""
	}
	name, _ := podRuntime.IssueSandbox(issue)
	return name
}

// cancelRelease undoes a release that did not finish: the resume of each claim it suspended and
// still holds is queued with the release's mark deleted, in one transaction
// (store.CancelIssueRelease). The resume is the start row a wake
// writes, which the outbox resumes a suspended claim by, so a cancelled release leaves the pod
// exactly as a wake would have left it — and leaves it durably: a resume the daemon cannot run
// now is a row its lane runs later, where a resume held in memory alone was lost with the
// daemon that was running it, and the mark it had already deleted said nothing was owed.
//
// A cancel whose issue has left the workflow, or whose tree lingers, queues no resume and
// deletes the mark all the same (store.CancelIssueRelease): that pod is a close's to stop, and a
// resume queued above the close's own rows would supersede them and leave the roles of a done
// issue running in a Sandbox nothing deletes.
//
// A cancel while the project is paused queues no resume: the store records each role the release
// had stopped as stopped by the pause, holds the pod, and arms the backstop of the worker of each
// open step as the stop transaction arms one (decision 12 of dispatch://INFRA-3759). The backstop
// is the idle release's own (outbox.backstop), the workers of the open steps are claims, each the
// claim of the open run of one of the issue's steps that take work (workflow.OpenStepsOf,
// workflow.StepWorker, pausedCancel), read in the cancel's transaction, and whether such a
// worker gets a backstop is the rule a release's
// backstop reads (outbox.getsBackstop, getsBackstop, its one statement): a worker that owes its
// phase nothing gets none, but for the two kinds of claim that rule keeps. A wake that a role took
// after the release recorded it is then left as the launch the pause owes that role, and the
// pause's resume runs its start. The task of that start becomes the task of a wake of a role the
// pause stopped (workflow.PausedWakeTask), since the release took no pod. While the project runs,
// the cancel drops that wake and its start instead, and the role's resume carries what the role
// must still read of it (releaseResume). Two kinds of role the release stopped keep their wake's
// start, whose task becomes the task of the same wake in the words of a release that did not
// finish (workflow.TakenOverWakeTask), paused or not: a role whose claim a close, a linger or an
// operator took over, which no cancel resumes, and a role whose stop the release's mark does not
// record, which that start brings back. A role of that second kind with no start queued, as where
// no wake of it was taken, is resumed, or recorded stopped by the pause, as a role the mark
// records is (store.CancelIssueRelease).
//
// The hold the cancel records (store.RecordPodHoldTx) commits in the cancel's own transaction,
// which runs under the project barrier held exclusive (store.TransactScoped) and which
// CancelIssueRelease joins, so it is ordered with every other hold record: a record written after
// the commit, late, would end the streak a newer pass opened. A hold that cannot be recorded fails
// the cancel, and the row's lane runs it again. The line is the commit's hook, so a cancel whose
// reply is lost and that the store says committed still says so.
func (r *outbox) cancelRelease(ctx context.Context, issue, tree string, hold workflow.IdleHold, why string) error {
	return store.TransactScoped(ctx, r.trees.Pool(), "cancel an issue release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, err := r.trees.CancelIssueRelease(ctx, r.project, issue, r.releaseResume(issue, tree), record.OutOfWorkflow,
			r.pausedCancel())
		if err != nil {
			return err
		}
		// The teardown reads a hold and not the view behind it, so its holds carry no detail.
		if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: issue,
			Reason: hold.String(), At: r.now().UTC()}); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			// A release that suspended no role resumes nothing, so the empty set of resumed roles
			// is the whole story rather than a release whose claims another path took over, and
			// the line must not say that the issue's roles go on in the pod, since no role of this
			// issue is running anywhere.
			switch {
			case cancelled.SuspendsNoRole:
				r.log.Info("outbox: the release of an issue's pod that no role can use did not finish; the pod stands with every claim of it as it was",
					"issue", issue, "hold", hold.String(), "reason", why)
			case cancelled.Pause != 0:
				r.log.Info("outbox: the idle release of an issue's pod did not finish while its project is paused; its roles stay stopped by the pause in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "pause", cancelled.Pause, "stopped", cancelled.Stopped)
			default:
				r.log.Info("outbox: the idle release of an issue's pod did not finish; its roles go on in the same pod",
					"issue", issue, "hold", hold.String(), "reason", why, "resumed", cancelled.Resumed)
			}
		})
		return nil
	})
}

// pausedCancel is what a cancel of a release and a decline of one need for the case where the
// project is paused (store.ReleaseCancelPause, cancelRelease says what each part is): the moment
// by the outbox's clock, the idle release's backstop, the claims of the workers of the workflow's
// open steps (each step that takes work, workflow.OpenStepsOf, and the claim of its open run,
// workflow.StepWorker over the issue's open runs, the role's own claim where its run is not open),
// the rule of who gets a backstop, and the workflow's words for the task of a wake the cancel
// keeps. Both build it here alone, so neither can leave a rule out.
func (r *outbox) pausedCancel() store.ReleaseCancelPause {
	return store.ReleaseCancelPause{
		At:       r.now(),
		Backstop: r.backstop,
		OpenWorkers: func(ctx context.Context, tx pgx.Tx, key string) ([]claim.Token, error) {
			issue, err := r.records.Issue(ctx, tx, key)
			if err != nil || issue == nil {
				return nil, err
			}
			steps := workflow.OpenStepsOf(*issue)
			if len(steps) == 0 {
				return nil, nil
			}
			runs, err := r.records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return nil, err
			}
			workers := make([]claim.Token, 0, len(steps))
			for _, step := range steps {
				worker, err := workflow.StepWorker(r.project, key, step, runs)
				if err != nil {
					return nil, err
				}
				if !slices.Contains(workers, worker) {
					workers = append(workers, worker)
				}
			}
			return workers, nil
		},
		GetsBackstop:      r.getsBackstop,
		WakeTask:          workflow.PausedWakeTask,
		TakenOverWakeTask: workflow.TakenOverWakeTask,
	}
}

// releaseResume is the outbox row that brings one claim a cancelled release suspended back: the
// `start` row a wake writes (workflow's wakeRow), at the generation a start of the role serves on
// the issue as the cancel read it (record.Issue.GenerationOf: the tree's run for a root's
// architect), naming no phase. It carries no task where nothing happened to the role but the
// release: its process was stopped and is started again in the pod it was always in, where a
// wake's task tells a role its pod went and came back.
//
// A cancel that dropped a wake of the role, taken after the release recorded it, hands this the
// kind, the detail and the task of that wake (store.DroppedWake). A CI settlement and the backstop
// reach the role only through that task, so the resume carries it (workflow.CancelledWakeTask). A
// task in the release's words is told again in the words of a release that did not finish. A task
// in a pause's words goes as it is, since the cancel kept the pod those words name. Every other
// wake leaves the resume no task, but for the retro's wake of a root architect (below). A
// reviewer's wake task ends with the daemon's two sentences of its review round, as every task the
// workflow queues for the reviewer does (workflow's queuedRow), so a reviewer's resume that carries
// one says so (RoundNamed), and its send adds no second pair.
//
// The cancel hands this the marks of a retro Legion runs after a close (store.DroppedWake.RetroRun
// and RetroWake) where that retro alone holds the pod: the retro's run, on the resume of its agent,
// and the mark of a retro's wake of the tree root's architect for a finding of it, which the start
// the cancel dropped carried. The issue has left the workflow or its tree lingers, so the outbox
// finishes a start of it without acting unless the retro's record fences the start (retroHolds,
// retroWakeHolds), and the role would stay `released` in the pod that stayed. The resume carries
// the marks. The wake of a root architect is a start with a wake's kind (record's validation of
// RetroWake), so its resume carries the dropped wake's kind and detail too, and its task, retold in
// the words of a release that did not finish as a kept wake's start is (workflow.TakenOverWakeTask):
// a task makes the architect's delivery a retro wake's (supervise.RetroWakeTaskID), which the
// claim holds until the turn that takes it ends, so the end of another retro of the tree leaves
// the architect to the turn it reads the finding in (workflow's retroWakeOwed) rather than suspend
// it.
//
// Where an open production check keeps the pod of an issue out of the workflow eligible for
// release, the cancel also hands this the opening of the check whose look has ended
// (store.DroppedWake.CheckOpenedAt), on the resume of a claim of that check's role. The resume
// carries it with no look (record.SuperviseRequest.CheckOpenedAt). That eligibility is the pod's:
// the outbox starts the resume only for that check's own worker claim between looks
// (checkWaitStart, workflow.CheckWakeOf), and finishes it without acting for any other claim.
func (r *outbox) releaseResume(issue, tree string) store.ReleaseWokenRow {
	return func(token claim.Token, role claim.Role, run store.IssueRun, wake store.DroppedWake) (store.IdleReleaseRow, error) {
		read := record.Issue{Key: issue, Tree: run.Tree, Generation: run.Generation, TreeGeneration: run.TreeGeneration}
		task := workflow.CancelledWakeTask(wake.Kind, wake.Detail, wake.Task)
		if wake.RetroWake {
			task = workflow.TakenOverWakeTask(wake.Kind, wake.Detail, wake.Task)
		}
		// The resume names the holder's claim where it is not the role's own token, since a row
		// naming none reads back as that token (record.SuperviseRequest.ClaimOf), and the keyed
		// role runs read a row of a role's own claim only where it names none (record.RoleRuns,
		// SuperviseClaimNamed).
		named, err := record.SuperviseClaimNamed(r.project, issue, role, token)
		if err != nil {
			return store.IdleReleaseRow{}, fmt.Errorf("name the claim of %s's resume of %s: %w", issue, token, err)
		}
		start := record.SuperviseRequest{Op: "start", Tree: tree, Role: role, Claim: named, Generation: read.GenerationOf("start", role), Task: task,
			ReleaseResume: true, RoundNamed: task != "" && role == claim.RoleReviewer, RetroRun: wake.RetroRun, CheckOpenedAt: wake.CheckOpenedAt}
		if task != "" {
			start.WaitID = wake.WaitID
		}
		if wake.RetroWake {
			start.RetroWake, start.WakeKind, start.WakeDetail = true, wake.Kind, wake.Detail
		}
		row, err := record.NewOutboxRow(issue, start, r.now())
		if err != nil {
			return store.IdleReleaseRow{}, fmt.Errorf("encode the resume of %s's claim %s: %w", issue, token, err)
		}
		return store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
}

// podsProvision is whether the runtime provisions each claim's workspace in the claim's own pod
// (C4): then the daemon provisions and removes none on its host.
func (r *outbox) podsProvision() bool { return r.supervisor.deps.Runtime.ProvisionsWorkspaces() }

// provisionWorkspace provisions issue's workspace in the repository its record names, at the
// default branch the record names, as the implement App for that repository's owner.
func (r *outbox) provisionWorkspace(ctx context.Context, issue record.Issue) error {
	if r.podsProvision() {
		return nil
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", issue.Key, err)
	}
	return r.provisionIn(ctx, issue.Key, repo, issue.DefaultBranch, false)
}

// ensureWorkspace provisions key's workspace when a launch finds it missing, not checked out, or
// whole with a checkout marker left on it on the daemon's host (the launch's spec,
// specs.ensureWorkspace): a claim resumed, relaunched or recovered rather than created, whose
// workspace this host never had — its issue ran in another runtime's pods before — or no longer
// has, or whose checkout failed or was cut short (a provision registers a workspace with no files
// and checks it out after, workspace.Provision), where the pane would start in an empty working
// copy, or whose provision stopped after its checkout ended and before it removed the workspace's
// checkout marker (workspace.HasCheckoutMarker). A pane must not start beside that marker: an
// agent's later clear of the workspace's sparse patterns would then read to the next provision as a
// checkout that never finished, which it resets, the agent's files and the issue's bookmark with
// it. A whole workspace with no marker is left as it is. Provisioning checks out the issue's branch
// legion/<KEY> when GitHub has it, and starts at defaultBranch otherwise; on a workspace already
// there it finishes the checkout, or removes the marker a whole one still carries
// (workspace.Provision). The workspace is read under the issue's turn (provisionIn), so a launch
// never reads one the issue's provision is still making.
func (r *outbox) ensureWorkspace(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string) error {
	if r.podsProvision() {
		return nil
	}
	return r.provisionIn(ctx, key, repo, defaultBranch, true)
}

// ensureReviewObjects fills key's workspace's shared object store with the two commits a tmux
// review role's launch reads, base and head, where it lacks them (workspace.PrepareReviewObjects),
// with the same compiled Git the review role reads with, under the issue's turn and the store lock,
// as a provision of the issue's workspace takes them. The review role reads that store without
// changing the checkout. Under a runtime whose pods provision their own workspaces it does
// nothing: the review role's role-init prepares the objects there.
//
// The acts make the preparation (paneActs.PrepareReview): in this process with no pane user, and
// in the pane user's helper under one, since the shared clone is then that user's. A commit the
// store lacks is fetched from where reviewFetchURL says, trusting the configured git origin's CA
// bundle for its base alone (reviewOrigin.Git), with the implement App's read lease of the owner
// GitHub holds the record's repository under now, minted only when that fetch runs, under the
// store lock and the context the act hands it, which under a pane user is the act's own bound
// (reviewOrigin): the acts write it to a one-shot credential where they make a provision's.
func (r *outbox) ensureReviewObjects(ctx context.Context, key string, repo ghrepo.Repository, git, base, head string) error {
	if r.podsProvision() {
		return nil
	}
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return err
	}
	served := r.repositories.serving(repo)
	readToken := func(ctx context.Context) (string, error) {
		if r.tokens == nil {
			return "", errors.New("supervise executor has no GitHub App token manager")
		}
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the read token for %s: %w", served, err)
		}
		return lease.Token, nil
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	return r.acts.PrepareReview(ctx, r.stateDir, reviewObjects{located: located, git: git, base: base, head: head, store: store},
		reviewOrigin{URL: reviewFetchURL(r.gitOrigin, repo, served), Token: readToken, Git: r.gitOrigin},
		paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "review objects: ", Attrs: []any{"issue", key}})
}

// reviewFetchURL is where a tmux review fetches the commits its issue's shared clone lacks: GitHub
// at served, the name a configured rename moved repo to; under a configured git origin, repo under
// its base, the repository the shared clone is provisioned from and a pod's role-init fetches from
// (workspace.PreparePodReviewObjects), so the fetch fills the clone from its own repository.
func reviewFetchURL(origin workspace.GitOrigin, repo, served ghrepo.Repository) string {
	if origin.IsZero() {
		return workspace.GitHubURL(served)
	}
	return origin.URL(repo)
}

// unprovisioned is why key's workspace, working, needs a provision before a launch works in it, or
// "" when it is whole and carries no checkout marker: its directory is absent from the daemon's host
// ("missing"), its checkout never finished ("not checked out"), or its checkout finished and the
// marker its provision removes after that is still there ("checkout marker left"), which the
// provision then removes before the pane starts, as an issue pod's provision at each pod start
// removes it.
//
// The three reads are one act (paneActs.Unprovisioned, workspace.Unprovisioned): under a pane
// user the workspace and its jj repository belong to that user, which the daemon may not read,
// so the whole of the read runs there and answers this one word.
func (r *outbox) unprovisioned(ctx context.Context, key string, working workspace.Workspace) (string, error) {
	found, err := r.acts.Unprovisioned(ctx, working)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace of %s needs a provision: %w", key, err)
	}
	return found, nil
}

// provisionIn provisions key's workspace in repo, at defaultBranch for an issue with no branch, as
// the implement App for repo's owner; with onlyMissing, only when the workspace is still missing,
// not checked out, or whole with a checkout marker left on it once this provision's turn comes
// (unprovisioned), so two launches that both need it provision it once, and the provision removes
// a leftover marker before the launch's pane starts. Provisions of one issue take turns; once it
// has its turn, a provision runs beside other issues' provisions, handed its repository's store
// lock (provisionLocks.stores) and the wait for one of the provisionConcurrency checkout places
// (provisionLocks.slot), which workspace.Provision takes for the checkout alone, once it has let
// the store lock go. The order is issue turn, store lock, checkout place, and nothing that holds a
// place waits on a store lock, so the three never wait in a cycle, and a provision waiting on its
// repository's store lock holds no place another repository's checkout needs. What the provision
// logs is a warning, relayed within the bound the act holds every act's lines within
// (paneuser.Relay); why a launch found its workspace in need of a provision is the act's answer,
// cut to paneuser.LineKept, since under a pane user a helper of that user's answers it.
func (r *outbox) provisionIn(ctx context.Context, key string, repo ghrepo.Repository, defaultBranch string, onlyMissing bool) error {
	located, err := workspace.Location(r.stateDir, repo, key)
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	issue, releaseIssue := r.provisions.issues.take(located.Dir)
	defer releaseIssue()
	issue.Lock()
	defer issue.Unlock()
	if onlyMissing {
		found, err := r.unprovisioned(ctx, key, located)
		if err != nil || found == "" {
			return err
		}
		r.log.Warn("provisioning the workspace a claim's launch found missing, not checked out or still marked", append([]any{"issue", key, "repository", repo.String()}, paneuser.CutAttrs("found", found)...)...)
	}
	if r.tokens == nil {
		return errors.New("supervise executor has no GitHub App token manager")
	}
	// The token is minted when the provision opens GitHub, under the repository's store lock
	// (paneActs.Provision) and the context the act hands it, never here: a provision may wait on
	// that lock behind its repository's whole queue, longer than a cached token has left to live.
	// Its owner is the one GitHub holds the repository under now (serving), since a configured
	// rename's transfer moved the repository onto that owner's installation; the address below
	// stays the repository the record names. GitHub's own documentation of a transfer says "All
	// links to the previous repository location are automatically redirected to the new
	// location. When you use `git clone`, `git fetch`, or `git push` on a transferred repository,
	// these commands will redirect to the new repository location or URL", so the clone this
	// provisions reaches the repository under either name — and the name it keeps is what this
	// issue's workspace, its shared clone and, under the Sandbox runtime, its pod's feed and
	// repository cache are keyed by, which a rename must not move.
	served := r.repositories.serving(repo)
	mint := func(ctx context.Context) (string, error) {
		lease, err := r.tokens.Token(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the implement App token for %s to provision %s: %w", served, key, err)
		}
		return lease.Token, nil
	}
	store, releaseStore := r.provisions.stores.take(located.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	provisioned, err := r.acts.Provision(ctx, workspace.Request{
		StateDir: r.stateDir, Repo: repo, Issue: key, DefaultBranch: defaultBranch, CredentialHelper: workspace.GitHubCredentialHelper,
		Origin:       r.gitOrigin,
		StoreLock:    store,
		CheckoutSlot: r.provisions.slot,
	}, mint, paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "provisioning: ", Attrs: []any{"issue", key}})
	if err != nil {
		return fmt.Errorf("provision workspace for %s: %w", key, err)
	}
	// A warm-up that could not be started fails no provision: the launch this provision serves
	// needs the workspace, and an agent whose index was not built reads the source instead, as it
	// does on a host with no codegraph at all. Its error quotes what the pane user's helper
	// answered, which the act cut to paneuser.LineKept where it read it (PaneAct), naming the
	// bytes it cut.
	if err := r.acts.WarmCodegraphIndex(ctx, r.stateDir, provisioned.Dir); err != nil {
		r.log.Warn("the codegraph index of a provisioned workspace could not be warmed as the pane user", "workspace", provisioned.Dir, "error", err.Error())
	}
	return nil
}

// seedGate reads the document a gate was registered on and applies what Dispatch shows there
// (seedGateDocument), then, for a step an ancestor's approval opened, the ancestor's reviews of the
// version that approval is of (seedGateBasis). The root's own document is read first: a newer
// version of it closes the step and ends its basis, and a step that no longer stands on a basis
// reads no ancestor. Neither read moves a step that stands open on an ancestor's approval except
// as the root's own document moves it (dispatch://INFRA-3320, R3): the read of the registered
// version returns at it, and a person's changes request on the ancestor's version, made after the
// approval, is passed on with the step left open.
func (r *outbox) seedGate(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	if r.dispatch == nil {
		return errors.New("gate seed executor has no Dispatch client")
	}
	if err := r.seedGateDocument(ctx, row, payload); err != nil {
		return err
	}
	return r.seedGateBasis(ctx, row, payload)
}

// seedGateDocument reads the issue the row names, then the approval of the document the gate seed
// names, and applies what it finds as the event that would have carried it.
func (r *outbox) seedGateDocument(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	// The issue is read before the approval, as register_gate reads it, so every event the
	// approval's read does not show has a later sequence than the issue's last_seq (since): Dispatch
	// gives an issue's events their sequence in commit order. A failed read is the row's error, as
	// a failed read of the approval is, and the seed is retried on its backoff. The read's own time
	// is taken before the approval too, so the verdict it carries is marked no earlier than the
	// moment Dispatch gave it.
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return fmt.Errorf("read Dispatch issue %s before the approval of %s: %w", row.Issue, payload.ArtifactID, err)
	}
	since, readAt := issue.LastSeq, r.now().UTC()
	approval, err := r.dispatch.Approval(ctx, payload.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s: %w", payload.ArtifactID, err)
	}
	// The version Dispatch holds is the current one, even one the architect did not see: approved
	// there, the gate opens at it; changes requested on it, the gate closes with the reason, which
	// tells the architect unless the gate already records that review as told; otherwise a later
	// version still moves the gate to it, closed. A review carries its place in the issue's Dispatch
	// event log (Seq, At), which identifies it in the told record, places it against a root's wait,
	// and names it in the fact's id, so a second registration of one version in one generation,
	// whose seed reads a newer review, is not dropped as the first seed's. A version carries no
	// place; it says instead whether the read showed the approval request waiting on the agent
	// (RequestWaitsOnAgent), as a newer version leaves it, which is what lets it answer a root
	// waiting on its gate. A document Dispatch shows below the version the seed was queued at has a
	// gate above any version Dispatch wrote (a daemon that registered the caller's version unchecked
	// could record one), so the seed resets the gate to Dispatch's version with what it read there
	// (intake.GateAboveDispatch). A review also names its reviewer, since the seed is not fenced on
	// the tree's linger and its review may meet a parked tree.
	//
	// The fact is a read (intake.DispatchArtifact.Latest), so a row in hash mode that a Dispatch
	// sending no digest field reads returns to version mode (R3 of dispatch://INFRA-6065). What it
	// records is the one rule register_gate applies too (intake.ReadApproval), so the two record
	// the same of one Dispatch body. Where Dispatch sends digest_owed, the read is of its verdict
	// (R3, "A read"): the approval it shows, at the version approved (approval.version), never the
	// latest, with the review's mark and its reviewer, or a changes request of the latest version
	// as above, or else the latest version; and, where no digest is owed, the verdict at the latest
	// version (dispatch.Approval.Stands), marked by the read as register_gate marks its own: the
	// issue's last_seq read before the approval (since) and the read's own time, each raised to the
	// review's where Dispatch's runs ahead, so no review the read shows is marked after the
	// verdict, and every event the read does not show, a review whose transaction began before the
	// read and committed after it among them, has a later sequence and is ordered after the
	// verdict, in either order the two reach the row. A Dispatch that gives no sequence leaves the
	// read's time alone, which record.EventMark.After orders as it did before Dispatch kept the
	// sequence. Such a read is applied whatever it shows, so a read of the version registered still
	// gives the verdict, a false one among them.
	//
	// The fact is keyed by the issue Dispatch names the document on, so the read of a carried
	// copy's document reaches the copy as its old root's event does (workflow's copyTakes), and the
	// old root's own gate as its own. Such a copy is never reset: the old root's versions move on
	// their own, past any the copy holds. Its verdict's sequence floor is the newest review the read
	// shows (approval.Seq), a place in the old root's event log, where an event the read did not
	// show, an approval among them, commits with a higher sequence; the issue read is of the copy,
	// whose last_seq is no place in that log, so it stays out of the floor.
	carried := approval.IssueKey != "" && approval.IssueKey != row.Issue
	read := intake.ReadApproval(approval, since, readAt, carried)
	// An approval Dispatch does not record as a person's reads as none: the seed logs it, once for
	// this read, before it decides anything.
	shown := approval
	shown.IssueKey = cmp.Or(approval.IssueKey, row.Issue)
	intake.LogRefusedApproval(r.log, payload.ArtifactID, shown)
	verdict := approval.DigestOwed != nil
	if read.Kind == intake.DispatchArtifactVersion && !verdict && approval.LatestVersion == payload.Version {
		return nil
	}
	// The fact is Dispatch's record of the review the read shows, so it carries that review's kind
	// and carry as the read gave them (intake.ApprovalRead), which every reader of the fact reads
	// (intake.DispatchArtifact.OpensGate, Carry, PersonApproval).
	fact := intake.DispatchArtifact{Key: cmp.Or(approval.IssueKey, row.Issue), ArtifactID: payload.ArtifactID, Kind: read.Kind, Version: read.Version,
		Reason: read.Reason, Mark: read.Mark, Actor: read.Actor, Latest: approval.LatestVersion, RequestWaitsOnAgent: approval.AskID != "" && approval.WaitingOn == "agent",
		DigestOwed: read.DigestOwed, Verdict: read.Verdict, VerdictMark: read.VerdictMark, CurrentSHA256: read.CurrentSHA256,
		ReviewKind: read.ReviewKind, CarriesVersion: read.CarriesVersion, CarryKnown: read.CarryKnown}
	found := ""
	if verdict {
		// The id names the latest version too: a read of an approval below it carries its version
		// apart from the latest. It names no part of the verdict's mark, so a later read that finds
		// the same review, digest and verdict is the same fact, whatever its time and since.
		found = fmt.Sprintf(":latest:%d", approval.LatestVersion) + approval.DigestFound()
	}
	if approval.LatestVersion < payload.Version && !carried {
		id := fmt.Sprintf("gate-above:%s:%d:%s:%s:%d:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, payload.Version, fact.Kind, fact.Version, fact.Mark.ID()) + found
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.GateAboveDispatch{Generation: payload.Generation, Above: payload.Version, Read: fact}, r.handlers...); err != nil {
			return fmt.Errorf("reset the gate of %s to the version Dispatch holds: %w", row.Issue, err)
		}
		return nil
	}
	id := fmt.Sprintf("gate-seed:%s:%d:%s:%s:%s:%d:%d", row.Issue, payload.Generation, payload.Step, payload.ArtifactID, fact.Kind, fact.Version, fact.Mark.ID()) + found
	// A version fact carries no mark, so its id also says whether the read showed the request with
	// the agent: a later seed of the same version that finds it moved there is another fact, not a
	// duplicate of one that answered nothing.
	if fact.Kind == intake.DispatchArtifactVersion && fact.RequestWaitsOnAgent {
		id += ":with-agent"
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply approved gate seed for %s: %w", row.Issue, err)
	}
	return nil
}

// seedGateBasis reads, for the step of the row's issue the seed names when it stands open on an
// ancestor's approval (record.DesignGate.OnBasis) on the document the seed names, the ancestor's
// reviews of the version the basis names, and applies each person's changes request on it that
// Dispatch recorded after the approval the step opened on (workflow.BasisChangesRequest, the test
// the live event passes too), oldest first, with the reason the person gave, as a fact of its own
// (intake.BasisChangesRead): a changes request whose event came between register_gate's read and
// the registration's commit, or never came, still reaches the root's architect and the
// ancestor's, naming that reason. The workflow tells each review once, whatever else carried it,
// and leaves the step open. A step on no basis, or on a basis no such review stands on, reads
// nothing more. The document's approval is read as well, for the sequence of the newest review,
// which the review list does not carry.
func (r *outbox) seedGateBasis(ctx context.Context, row record.OutboxRow, payload record.GateSeed) error {
	step := payload.Step.OrSpec()
	var gate *record.DesignGate
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, row.Issue)
		if held, ok := gates[step]; ok {
			gate = &held
		}
		return err
	}); err != nil {
		return fmt.Errorf("read the design gate of %s: %w", row.Issue, err)
	}
	if gate == nil || !gate.OnBasis() || gate.ArtifactID != payload.ArtifactID {
		return nil
	}
	basis := *gate.Basis
	reviews, err := r.dispatch.Reviews(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch reviews of %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	var asked []dispatch.Review
	for _, review := range slices.Backward(reviews) {
		if workflow.BasisChangesRequest(*gate, review.State == "changes_requested", review.Version, review.Actor, record.EventMark{At: review.At}) {
			asked = append(asked, review)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	approval, err := r.dispatch.Approval(ctx, basis.ArtifactID)
	if err != nil {
		return fmt.Errorf("read Dispatch approval %s, the basis of %s: %w", basis.ArtifactID, row.Issue, err)
	}
	for _, review := range asked {
		read := basisReview(review, approval)
		id := fmt.Sprintf("basis-changes:%s:%d:%s:%s:%d:%d", row.Issue, payload.Generation, step, basis.ArtifactID, basis.Version, read.Mark.ID())
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.BasisChangesRead{Issue: row.Issue, Step: step, Generation: payload.Generation,
			BasisArtifactID: basis.ArtifactID, BasisVersion: basis.Version, Changes: read}, r.handlers...); err != nil {
			return fmt.Errorf("apply the gate seed's read of the basis of %s: %w", row.Issue, err)
		}
	}
	return nil
}

// basisReview is review as a seed's fact carries it (intake.BasisReview): its time, who gave it
// and the reason it gave, and, where it is the review the document's approval shows, that
// approval's sequence, which the review list does not carry.
func basisReview(review dispatch.Review, approval dispatch.Approval) intake.BasisReview {
	read := intake.BasisReview{Mark: record.EventMark{At: review.At}, Actor: review.Actor, Reason: review.Reason}
	if approval.Version != nil && *approval.Version == review.Version && approval.State == review.State && approval.At.Equal(review.At) {
		read.Mark.Seq = approval.Seq
	}
	return read
}

// seedPendingBasis reads, for the row's issue, a root whose step waits, closed, on an ancestor's
// approval request (record.PendingBasisSeed), Dispatch's state of the ancestor's document and
// issue, and of the request's close where the document's approval shows it closed (readBasis),
// and applies the read as a fact of its own (intake.PendingBasisRead), never the gate seed's, so
// the read reaches the root's step alone and not the ancestor's own gate. It is the one read that
// opens such a wait, and it ends one on what Dispatch shows; an event no session made, of the
// ancestor's issue, while the copy of Dispatch shows it in retro (workflow's endPendingOnLeave),
// and a parent's move to awaiting_children (workflow's endsAcceptedBases), end one in the
// transaction of the act that makes them and queue no seed. The registration queues it, the boot
// queues it for every such step, every other event that is a cue for the step queues it
// (workflow's pendingBasisCue), and so does a set-back that finishes without writing under a
// person's move to an accepted status
// (finishUnwritten), whose event may never reach the daemon. The workflow judges it by its one
// verdict (workflow's judgeBasisRead): the person's approval of the version, as the document's
// latest review of its latest version, opens the step on an ancestor that still meets R1's first
// condition, and a changes request on that version, a newer version of the document, the request
// no longer open, which the end names with whoever closed it, or the ancestor's leave ends the
// wait. The workflow applies the fact only while the step still waits on that request and
// registration in that generation, so a read of a wait that has opened or ended since changes
// nothing. The fact's id names the step, the request, the registration it reads for (the seed's
// RegisteredAt, which record.PendingBasisSeedOf normalized once as it queued the seed) and what the
// read found (basisReadFound, and the version a carry opens, carryFound, computed once together
// and read by the id and by each line below), so the same read again of the same wait is a
// duplicate, while a read of a later registration on the same request or a read that finds
// anything else, another closer included, is a fact of its own. A read that finds what an earlier
// read of the same wait found is that duplicate, which ApplyFact drops before any handler runs, so
// no workflow line follows it; the seed writes one line of its own for it, naming what it found,
// since the same silence otherwise hides every seed whose world did not change, a step whose
// ancestor a status write had just put back among them. The one exception is a read that changed
// nothing while the ancestor status it read is one the daemon sets back: the workflow leaves that
// fact unspent (intake.Result.Unspent), so the same read once that set-back is gone is judged
// again, and the seed writes a line for it too. A failed read, of any of the four, is the row's
// error, and the row is retried on its backoff (permanentRefusal names no pending-basis seed): no
// event waits on it.
//
// A read no step waits on is not made (workflow.PendingBasisSeedWaits): the fact would change
// nothing, and a root's leave ends every such wait. The row finishes before the first call, and
// after a failed read the same question is asked again, so the row a runner held when its root left
// ends with the attempt that was in flight rather than retrying for ever. A wait that stands is read
// whatever the root's state, since this read is what ends a wait a leave did not.
func (r *outbox) seedPendingBasis(ctx context.Context, row record.OutboxRow, payload record.PendingBasisSeed) error {
	if r.dispatch == nil {
		return errors.New("pending-basis seed executor has no Dispatch client")
	}
	waits, err := r.pendingBasisSeedWaits(ctx, row.Issue, payload)
	if err != nil {
		return err
	}
	if !waits {
		r.log.Info("outbox pending-basis seed finished without reading: no step waits on it",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask)
		return nil
	}
	read, opens, err := readBasis(ctx, r.dispatch, payload, r.log)
	if err != nil {
		if waits, waitErr := r.pendingBasisSeedWaits(ctx, row.Issue, payload); waitErr == nil && !waits {
			r.log.Info("outbox pending-basis seed finishes after its failed read: no step waits on it now",
				"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "error", storetext.FarSideError(err.Error()))
			return nil
		}
		return err
	}
	fact := intake.PendingBasisRead{Issue: row.Issue, Step: payload.Step, Generation: payload.Generation, RegisteredAt: payload.RegisteredAt,
		ArtifactID: payload.ArtifactID, BasisArtifactID: payload.BasisArtifactID, BasisVersion: payload.BasisVersion, Ask: payload.Ask, Read: read}
	found := basisReadFound(read) + carryFound(opens, payload.BasisVersion)
	id := fmt.Sprintf("pending-basis:%s:%d:%s:%s:%d:%s:%d:%s", row.Issue, payload.Generation, payload.Step, payload.Ask, payload.RegisteredAt.UnixMicro(),
		payload.BasisArtifactID, payload.BasisVersion, found)
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply the pending-basis seed of %s: %w", row.Issue, err)
	}
	switch {
	case result.Duplicate:
		r.log.Info("outbox pending-basis seed read what an earlier read of the same wait found, so its fact is a duplicate and changes nothing",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "basis", payload.BasisArtifactID,
			"basis_version", payload.BasisVersion, "ancestor", read.Approval.IssueKey, "ancestor_status", read.Ancestor.Status,
			"found", found)
	case result.Unspent:
		r.log.Info("outbox pending-basis seed read a status the daemon sets back and changed nothing, so its fact is left unspent and the same read is judged again",
			"row", row.ID, "issue", row.Issue, "step", payload.Step, "ask", payload.Ask, "basis", payload.BasisArtifactID,
			"basis_version", payload.BasisVersion, "ancestor", read.Approval.IssueKey, "ancestor_status", read.Ancestor.Status,
			"found", found)
	}
	return nil
}

// pendingBasisSeedWaits is whether a step of key still waits on seed's approval request at its
// registration and generation (workflow.PendingBasisSeedWaits), read in one read-only transaction.
func (r *outbox) pendingBasisSeedWaits(ctx context.Context, key string, seed record.PendingBasisSeed) (bool, error) {
	var waits bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		waits, err = workflow.PendingBasisSeedWaits(ctx, r.records, tx, key, seed)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a step of %s waits on approval request %s: %w", key, seed.Ask, err)
	}
	return waits, nil
}

// readBasis is Dispatch's state now of what seed's step waits on, closed (intake.BasisRead): the
// approval of the ancestor's document the seed names, and the issue Dispatch names the document
// on, read as register_gate reads it. Where that approval shows the request the step waits on no
// longer open with no approval of the version (workflow.RequestClosed), and there alone, it reads
// that request by its id as well (dispatch.Client.Ask), for who closed it and how
// (intake.BasisRead.Closed): every other read makes two calls of Dispatch and this one three. A
// request the third call shows still open is no close Dispatch shows: its approval and its ask
// were read either side of a reopen that restored it, so that read is an error, and the seed's
// next run reads all three again.
//
// Only a person's approval, or Dispatch's carry of one, opens the step. An approval the read shows
// that is no person's (intake.RefusedApproval) is logged with log right after the approval read,
// before the next read (intake.NotAPersonsApprovalLine), so the line is written whatever follows:
// a later read that fails, or a fact the workflow drops. Where the approval is a person's standing
// carry at a version above the basis version that carries a version below it
// (dispatch.CarryReadsReviews), it reads the document's reviews once (intake.BasisRead.Reviews),
// for dispatch.CarryOpens to find whether Dispatch carried the same approval onto the basis
// version. The two reads are two requests, so a review committed between them can stand before
// the carry: where the list's newest review is not the approval read's carry
// (dispatch.Approval.Shows), that newest review is logged where it is an approval that is no
// person's, and the read is an error, so the seed applies nothing and its next run reads again.
// Otherwise each approval that is no person's which the scan passes over is logged, naming that
// review. It answers, beside the read, whether the carry opens the step (dispatch.CarryOpens,
// asked once of the read), for the fact's id (carryFound).
func readBasis(ctx context.Context, client dispatch.Client, seed record.PendingBasisSeed, log *slog.Logger) (intake.BasisRead, bool, error) {
	approval, err := client.Approval(ctx, seed.BasisArtifactID)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch approval %s: %w", seed.BasisArtifactID, err)
	}
	intake.LogRefusedApproval(log, seed.BasisArtifactID, approval)
	var reviews []dispatch.Review
	if dispatch.CarryReadsReviews(approval, seed.BasisVersion) {
		if reviews, err = client.Reviews(ctx, seed.BasisArtifactID); err != nil {
			return intake.BasisRead{}, false, fmt.Errorf("read Dispatch reviews of %s, below its carry to version %d: %w", seed.BasisArtifactID, *approval.Version, err)
		}
		if len(reviews) == 0 || !approval.Shows(reviews[0]) {
			if len(reviews) > 0 {
				intake.LogRefusedReview(log, approval.IssueKey, seed.BasisArtifactID, reviews[0])
			}
			return intake.BasisRead{}, false, fmt.Errorf("Dispatch's reviews of %s moved since its approval read: the newest review is not the carry to version %d that read showed",
				seed.BasisArtifactID, *approval.Version)
		}
	}
	// A read with no reviews is decided by the approval alone, and its scan passes over nothing.
	opens, passed := dispatch.CarryOpens(approval, reviews, seed.BasisVersion)
	for _, review := range passed {
		intake.LogRefusedReview(log, approval.IssueKey, seed.BasisArtifactID, review)
	}
	ancestor, err := client.IssueRow(ctx, approval.IssueKey)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch issue %s, the ancestor whose document %s is: %w", approval.IssueKey, seed.BasisArtifactID, err)
	}
	read := intake.BasisRead{Approval: approval, Ancestor: intake.AncestorRead{Status: ancestor.Status, HandedOver: ancestor.HandedOver}, Reviews: reviews}
	if !workflow.RequestClosed(approval, seed.BasisVersion, seed.Ask) {
		return read, opens, nil
	}
	ask, err := client.Ask(ctx, seed.Ask)
	if err != nil {
		return intake.BasisRead{}, false, fmt.Errorf("read Dispatch ask %s, the approval request of version %d of %s that its approval shows closed: %w",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID, err)
	}
	if ask.State == "open" {
		return intake.BasisRead{}, false, fmt.Errorf("Dispatch shows approval request %s of version %d of %s open, though the document's approval shows it closed",
			seed.Ask, seed.BasisVersion, seed.BasisArtifactID)
	}
	read.Closed = &intake.BasisClose{Actor: ask.ClosedBy, State: ask.State}
	return read, opens, nil
}

// basisReadFound names what read found, for the id of the fact that carries it: the document's
// approval state, its latest version, the version and the place of its latest review and who gave
// it, the request open on it, the ancestor's status and label, for a read of the request's close,
// who closed it and its state, and what the read found of Dispatch's hash gate where Dispatch
// sends it (dispatch.Approval.DigestFound). Two reads that name the same found the same, which the
// workflow judges alike.
func basisReadFound(read intake.BasisRead) string {
	approval := read.Approval
	version := 0
	if approval.Version != nil {
		version = *approval.Version
	}
	closer, closed := "", ""
	if read.Closed != nil {
		closer, closed = read.Closed.Actor.Name(), read.Closed.State
	}
	return fmt.Sprintf("%s:%d:%d:%d:%s:%s:%s:%t:%s:%s", approval.State, approval.LatestVersion, version, record.EventMark{Seq: approval.Seq, At: approval.At}.ID(),
		approval.By.Name(), approval.AskID, read.Ancestor.Status, read.Ancestor.HandedOver, closer, closed) + approval.DigestFound()
}

// carryFound names, for the id of the fact that carries a read, the version Dispatch's carry of a
// person's approval opens: `:carry-opens:<version>` where the read's carry opens the step waiting
// on version (opens, readBasis's dispatch.CarryOpens), and nothing where it does not, so two reads
// that agree in everything basisReadFound names and decide differently on the carry are two facts,
// and a read that shows no such carry keeps the id it always had.
func carryFound(opens bool, version int) string {
	if opens {
		return fmt.Sprintf(":carry-opens:%d", version)
	}
	return ""
}

// seedReparent reads, for the row's issue, a root that ran as a tree of its own and that a person
// made a child of a live tree (record.ReparentSeed), whether R1's path is open on its new parent
// (dispatch://INFRA-3320, R1 and R2; reparentBasisVersion), and applies what it read as a fact
// (intake.ReparentRead), whose workflow handler posts the message on the root and tells the
// architect of the parent's tree. The read decides only the words: a parent R1's path is closed
// on gets today's words. The fact's id is the row's, so a run of the same row again is a
// duplicate, and the seed of a later move is a fact of its own.
func (r *outbox) seedReparent(ctx context.Context, row record.OutboxRow, payload record.ReparentSeed) error {
	if r.dispatch == nil {
		return errors.New("re-parent seed executor has no Dispatch client")
	}
	version, err := r.reparentBasisVersion(ctx, payload.Parent)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("reparent-seed:%s:%d", row.Issue, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.ReparentRead{Issue: row.Issue, Parent: payload.Parent, Tree: payload.Tree,
		Ran: payload.Ran, BasisVersion: version}, r.handlers...); err != nil {
		return fmt.Errorf("apply the re-parent seed of %s: %w", row.Issue, err)
	}
	return nil
}

// reparentBasisVersion is the version of parent's primary document that R1's path can rest a
// child root on, 0 where the path is closed: parent carries the legion label, Dispatch shows it
// not accepted (record.AcceptedStatus), a person's approval of its primary document
// (dispatch.Approval.ByPerson) stands for its latest version (dispatch.Approval.Stands), whatever
// version that person approved, and that latest version marks a requirement block in Dispatch's
// block read of it (dispatch.Client.VersionBlocks), which register_gate reads too. The version is
// that latest one, the version a basis names (api's registrationBasis). An approval that is no
// person's closes the path, and is logged (intake.NotAPersonsApprovalLine) before the read answers
// 0. A version Dispatch gives without its blocks fails the read (dispatch.ErrNoBlocks), never one
// read as marking none.
func (r *outbox) reparentBasisVersion(ctx context.Context, parent string) (int, error) {
	issue, err := r.dispatch.IssueRow(ctx, parent)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch issue %s, a new parent: %w", parent, err)
	}
	if !dispatch.CarriesLegionLabel(issue.Labels) || record.AcceptedStatus(issue.Status) || issue.PrimaryArtifactID == "" {
		return 0, nil
	}
	approval, err := r.dispatch.Approval(ctx, issue.PrimaryArtifactID)
	if err != nil {
		return 0, fmt.Errorf("read Dispatch approval %s, the primary document of %s: %w", issue.PrimaryArtifactID, parent, err)
	}
	if intake.LogRefusedApproval(r.log, issue.PrimaryArtifactID, approval) {
		return 0, nil
	}
	// An approval that stands is approved, in either mode (dispatch.Approval.Stands), and an
	// approved one that is no person's returned above, so one that stands here is a person's.
	if !approval.Stands() {
		return 0, nil
	}
	version := approval.LatestVersion
	blocks, err := r.dispatch.VersionBlocks(ctx, issue.PrimaryArtifactID, version)
	if err != nil {
		return 0, fmt.Errorf("read version %d of %s, the primary document of %s: %w", version, issue.PrimaryArtifactID, parent, err)
	}
	if len(dispatch.RequirementIDs(blocks)) == 0 {
		return 0, nil
	}
	return version, nil
}

// linger is a tree's linger coming due (record.LingerClose): the expiry is applied once, under the
// event workflow.LingerEventID names, which the end of the last retro after a close of a tree past
// its linger reads to tell an expiry that already closed the tree from one still to come. A row
// that names RetrosEnded is the hour after such an end coming due — the stop of the root architect
// a retro's wake brought back while the linger runs, or past it the close that end left — applied
// under an event of that end's own (workflow.LingerAfterRetrosEventID) and never the linger's, so
// the linger's end still applies after such a stop, and a retro that reopens the tree after one is
// stopped or closed again by its own.
func (r *outbox) linger(ctx context.Context, row record.OutboxRow, payload record.LingerClose) error {
	id := workflow.LingerEventID(row.Issue, payload.Generation)
	if payload.RetrosEnded != nil {
		id = workflow.LingerAfterRetrosEventID(row.Issue, payload.Generation, *payload.RetrosEnded)
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.LingerExpired{
		Issue: row.Issue, Generation: payload.Generation, RetrosEnded: payload.RetrosEnded,
	}, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply linger expiration for %s: %w", row.Issue, err)
	}
	return nil
}

// gateSnapshot is the design gate of an issue's tree as one read of the record holds it
// (readGateSnapshot): the tree root's rows by step (gates), whether they hold the gate closed
// (closed), and, where the read was asked for it and the rows hold the gate open, the tree's root
// (root), nil where the record holds no issue of the tree. The read of Dispatch that follows an
// open gate reads its steps and the root's generation from it (designGateStandsInDispatch).
type gateSnapshot struct {
	gates  map[record.DesignStep]record.DesignGate
	closed bool
	root   *record.Issue
}

// readGateSnapshot reads the design gate of the issue's tree in one read-only transaction. The
// gate holds the merger's start (supervise): the gate is the tree root's, so every member of the
// tree reads the same rows, and it is closed when a step the tree is gated on holds a row no
// approval has opened (classify.StandingGate, the first such step in the configured order). The
// steps are the deployment's and a criteria row the root's architect registered beside a
// deployment of spec alone (record.TreeSteps), so a new version of that Verification document
// holds the merger as a new spec version does. A tree with no row for a step — nothing registered
// one, or the project's design gate is off, which registers it approved — holds nothing on that
// step: nobody can be waiting on a document the record does not know. It is read just before the
// row acts, as every other fence of a row is. withRoot reads the tree's root in the same
// transaction where the rows hold the gate open, for a caller that reads Dispatch next.
func (r *outbox) readGateSnapshot(ctx context.Context, issue record.Issue, withRoot bool) (gateSnapshot, error) {
	var snapshot gateSnapshot
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if snapshot.gates, err = r.records.GatesOf(ctx, tx, issue.Tree); err != nil {
			return err
		}
		_, snapshot.closed = classify.StandingGate(r.gatedSteps, snapshot.gates)
		if snapshot.closed || !withRoot {
			return nil
		}
		snapshot.root, err = r.records.Issue(ctx, tx, issue.Tree)
		return err
	}); err != nil {
		return gateSnapshot{}, fmt.Errorf("read the design gate of %s: %w", issue.Tree, err)
	}
	return snapshot, nil
}

// designGateClosed says whether the record shows the design gate of the issue's tree closed
// (readGateSnapshot), for a caller that reads no Dispatch after it: a held message's wake of a
// released role that is no merger (deliverHeld).
func (r *outbox) designGateClosed(ctx context.Context, issue record.Issue) (bool, error) {
	snapshot, err := r.readGateSnapshot(ctx, issue, false)
	return snapshot.closed, err
}

// releaseStoppedStart is what a fence of supervise does with a start row it would finish, a row
// that serves what serves names ("serves a phase the issue has left", "serves an entry its role
// has left", "serves an earlier generation", "serves a look that does not hold"), of the claim
// token supervise read once (record.SuperviseRequest.ClaimOf): for a start of a claim stored
// suspended by the project release (startsReleaseStopped) it answers that claim's start
// (record.ReleaseStoppedStart) and true, and for every other row the row's own payload and false,
// which the fence finishes without acting. It logs which of the two it answered at Info, with
// fields. The start it answers names issue's tree and the generation a start of the role serves
// now (record.Issue.GenerationOf), not the row's: the generation fence and the look fence hand it a
// row of a run the issue has left. The phase and the entry fences call it for every row they would
// finish; the generation and the look fences call it through releaseStoppedInRun.
func (r *outbox) releaseStoppedStart(token claim.Token, payload record.SuperviseRequest, issue record.Issue, serves string,
	fields ...any) (record.SuperviseRequest, bool) {
	if !r.startsReleaseStopped(token, payload) {
		r.log.Info("outbox start "+serves+"; finished without acting", fields...)
		return payload, false
	}
	r.log.Info("outbox start "+serves+"; it starts the claim the project release stopped with no task", fields...)
	return record.ReleaseStoppedStart(issue.Tree, payload.Role, payload.Claim, issue.GenerationOf("start", payload.Role)), true
}

// startsReleaseStopped is whether payload, a row of token's claim, starts work of a claim stored
// suspended by the project release (supervise.Claim.ProjectReleased). A start queued for news alone
// (record.SuperviseRequest.News) does not: it never counts as the claim's start (workflow.StartsWork,
// which the boot's StartFor reads as well), so the boot writes the released claim's own start
// beside it, and a start in its place would start that claim a second time.
func (r *outbox) startsReleaseStopped(token claim.Token, payload record.SuperviseRequest) bool {
	if !workflow.StartsWork(payload) {
		return false
	}
	machine, found := r.supervisor.Machine(token)
	return found && machine.Claim().ProjectReleased()
}

// releaseStoppedInRun is releaseStoppedStart for the generation fence and the look fence
// (supervise), whose row may serve a run or a look the issue has left: a next change of an issue in
// verifying raises its generation and closes its production check as not run. It hands the row on
// only where the daemon's boot would start the claim, by the boot's own rule (workflow's
// startReleaseStopped): the row starts work of a claim the project release stopped
// (startsReleaseStopped), of an issue in the workflow whose tree runs (inRunningTree, which a
// delivery for such a claim reads too). The boot leaves a claim of a tree that lingers or waits in
// the line to its re-admission or its promotion, and so does this. A claim of an issue out of the
// workflow is left too: the boot gives such a claim only a start of what that issue still runs
// (workflow.OutOfWorkflowStartOf), and a look that has ended runs nothing.
// For every other row it logs finished at Info, with fields, and answers false, and the fence
// finishes the row without acting.
func (r *outbox) releaseStoppedInRun(ctx context.Context, token claim.Token, payload record.SuperviseRequest, issue record.Issue,
	finished, serves string, fields ...any) (record.SuperviseRequest, bool, error) {
	runs := false
	// The workflow test reads nothing, and an issue out of the workflow is finished whatever its
	// claim, so it comes before the claim's read under its machine's lock (startsReleaseStopped).
	if record.InWorkflow(issue) && r.startsReleaseStopped(token, payload) {
		var err error
		if runs, err = r.inRunningTree(ctx, issue); err != nil {
			return payload, false, fmt.Errorf("outbox start of the %s: %w", payload.Role, err)
		}
	}
	if !runs {
		r.log.Info(finished, fields...)
		return payload, false, nil
	}
	started, run := r.releaseStoppedStart(token, payload, issue, serves, fields...)
	return started, run, nil
}

// outboxStartStands applies the run fence to an outbox operation. Only a start with no work may
// bring back a joined worker that has already reported; a start carrying work must not replay it.
func outboxStartStands(ctx context.Context, tx pgx.Tx, records record.Store, issue string, token claim.Token, payload record.SuperviseRequest) (bool, error) {
	stands, err := stepStandsIn(ctx, tx, records, issue, payload.Generation, token, payload.Phase)
	if err != nil || stands || payload.Op != "start" || payload.Task != "" ||
		payload.Entry != 0 || payload.News || payload.ResumeTask {
		return stands, err
	}
	current, err := records.Issue(ctx, tx, issue)
	if err != nil || current == nil || current.Generation != payload.Generation {
		return false, err
	}
	return reportedJoinedStartStands(ctx, tx, records, *current, payload.Generation,
		supervise.Claim{Issue: issue, Role: payload.Role, Token: token},
		supervise.Delivery{Phase: payload.Phase, Generation: payload.Generation, PlanTask: payload.PlanTask})
}

// startNewsOf is what a start carries of news of the approved design, or that the start finishes
// without acting (finished), in the order the start executor asks it (supervise):
//
//  1. A start queued for news alone (record.SuperviseRequest.News) reaches only a claim such a
//     start may reach as the claim stands now (newsOnlyRefusal): one that exists and was given the
//     entry the start's claim stands on (startEntry), has not ended, and that no suspension that
//     holds (the operator's or the controller's) is over. A phase worker's entry is that of the
//     run the start's claim runs at the issue's generation (record.Store.RunOfClaim), as the
//     reconcile weighed the claim against its own run's entry (record.ReadOwedHolders), so another
//     task's run of the role at a later entry is never read. A root's architect is read from its
//     phases row (record.ArchitectRow), since that row states the work it is owed, as a phase
//     worker's run does: an architect behind its row's entry is owed that
//     entry's start, which carries its summary. It never creates a claim, revives one or resumes an
//     agent such a suspension holds, and one it may not reach finishes it, since the start that
//     brings that agent back carries the news. The generation, the phase, the workflow and the
//     linger have fenced it before this, as they fence any start.
//  2. A start the design gate holds waits while the gate reads closed, on the record or in a read
//     of Dispatch (designGateHoldsStart), after the refusal, so a news-only start that reaches no
//     claim finishes rather than waits: a merger's start waits too while its news is not recorded
//     (mergerWaitsForTheDesignGate).
//  3. Every phase start (an entry's work, the held phase's retry among them) and every news-only
//     start carries the news its role is owed, read from the record as it stands now
//     (newsForStart), with no Dispatch read: an item whose change set is not recorded is left
//     owed. A news-only start the record owes nothing now finishes. Any other start carries its
//     own text alone.
func (r *outbox) startNewsOf(ctx context.Context, row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest,
	roleRun record.Run, machine *supervise.Machine, found bool, token claim.Token) (news startNews, finished bool, err error) {
	if payload.News {
		entry, _, err := r.startEntry(ctx, issue, payload.Role, token)
		if err != nil {
			return startNews{}, false, err
		}
		if why := newsOnlyRefusal(machine, found, payload.Role, entry); why != "" {
			r.log.Info("outbox news-only start reaches no claim; finished without acting", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "why", why)
			return startNews{}, true, nil
		}
	}
	if err := r.designGateHoldsStart(ctx, issue, payload, roleRun); err != nil {
		return startNews{}, false, err
	}
	if !payload.News && (payload.Entry == 0 || payload.LevelResume()) {
		return startNews{task: payload.Task, roundNamed: payload.RoundNamed}, false, nil
	}
	if news, err = r.newsForStart(ctx, issue, payload, token); err != nil {
		return startNews{}, false, err
	}
	if payload.News && !news.says {
		r.log.Info("outbox news-only start finds nothing owed; finished without acting", "row", row.ID, "issue", issue.Key,
			"role", payload.Role)
		return startNews{}, true, nil
	}
	return news, false, nil
}

// designGateHoldsStart is the fence of a start the design gate holds (R4 of dispatch://INFRA-6065):
// nil for every other start, and for one the gate lets act. Those starts are a merger's start,
// which waits while its tree's gate is closed or its news unrecorded and then on Dispatch's
// approval (mergerWaitsForTheDesignGate), and each member's first phase (firstPhaseStart, over
// roleRun, the run of the start's claim the executor read), which the waiting line gives only while the
// gate is open (record.Waiting), and which waits here while the record reads it closed
// (readGateSnapshot) and then on Dispatch's approval (designGateStandsInDispatch). A merger's
// start queued for news alone (record.SuperviseRequest.News) is a merger already at work, which
// reads no Dispatch again (R3): it waits on the record alone (mergerHeldOnTheRecord). Of the work
// in progress only the merge waits on a closed gate, so no other start reads the gate here.
func (r *outbox) designGateHoldsStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, roleRun record.Run) error {
	switch {
	case payload.Role == claim.RoleMerger && payload.News:
		_, err := r.mergerHeldOnTheRecord(ctx, issue, false)
		return err
	case payload.Role == claim.RoleMerger:
		return r.mergerWaitsForTheDesignGate(ctx, issue, payload.Role)
	}
	if !firstPhaseStart(payload, roleRun) {
		return nil
	}
	snapshot, err := r.readGateSnapshot(ctx, issue, true)
	if err != nil {
		return err
	}
	if snapshot.closed {
		return wait.Errorf("the first phase of %s waits for the design gate of %s to open", issue.Key, issue.Tree)
	}
	return r.designGateStandsInDispatch(ctx, issue, snapshot, "the first phase of "+issue.Key)
}

// firstPhaseStart says whether payload, a start of a role, is the start of its issue's first
// phase, by a rule over run, the run the start's claim runs or last ran at the issue's generation
// (startEntry), rather than a field of the start: a start that names
// a phase and the entry its task is of, that hands the role no entry it already stood on
// (record.SuperviseRequest.ResendEntry, the held phase's retry), and whose claim's run stands on
// that entry, raised by the move out of admitted
// (record.RunEntry.From), which StartFirstPhase's transition (workflow's TriggerGateOpened) alone
// makes. A later phase's start was raised from the phase before it, the return out of
// awaiting_children from that wait, a re-admitted mid-phase member's start from no phase, and a
// start of no entry raises none, so none of them is a first phase. The executor reads run for
// every start that names a phase and an entry (its entry fence), so this reads nothing.
func firstPhaseStart(payload record.SuperviseRequest, run record.Run) bool {
	if payload.Phase == "" || payload.Entry == 0 || payload.ResendEntry {
		return false
	}
	return run.Entry.Entry == payload.Entry && run.Entry.From == phase.Admitted
}

// mergerWaitsForTheDesignGate is the one role fence a start carries: the merger merges nothing
// while its tree's design gate is closed, because a new version of the spec is with its reviewer
// and what may merge is what that review decides (dispatch://INFRA-714/spec R5). It answers a
// wait error for a merger start the gate holds, which leaves the start on the row's backoff as a
// check start waits on its look (checkLookHolds), and nil for every other role and an open gate.
// The gate opening releases the row's next try, and tells every phase worker of the tree and the
// root's architect as well (workflow's tellGateMoved). The record is read first
// (mergerHeldOnTheRecord), and only a gate the record shows open is read in Dispatch too
// (designGateStandsInDispatch): the merge is the merger's own act, so its start is the last moment
// the daemon can hold it while Dispatch does not show the approval standing.
//
// Every held message to a released merger (deliverHeld: a merge-queue removal, and a merge
// forward's hold and landed) reads this same rule before it wakes it, so no such message brings
// back a merger that its own start would hold.
func (r *outbox) mergerWaitsForTheDesignGate(ctx context.Context, issue record.Issue, role claim.Role) error {
	if role != claim.RoleMerger {
		return nil
	}
	snapshot, err := r.mergerHeldOnTheRecord(ctx, issue, true)
	if err != nil {
		return err
	}
	return r.designGateStandsInDispatch(ctx, issue, snapshot, "the merger of "+issue.Key)
}

// mergerHeldOnTheRecord is the merger's fence as the record reads it: a wait while its tree's
// design gate is closed (readGateSnapshot), and while the merger's member is owed news of the
// approved design that no start can carry yet, its change set not recorded, read or unavailable,
// or its earlier version neither read nor recorded unread with no reconcile of the tree pending
// (mergerNewsUnrecorded): a merger released without the change list could merge before it reads
// what changed. That wait ends within the design_changes row's bounded attempts, since a pair
// Dispatch cannot read is recorded unavailable, and a review history it cannot read is recorded
// unread (designChangesAttempts), and the start then carries the news (newsForStart). It returns
// the gate it read, with the tree's root where withRoot asks for it, for the read of Dispatch
// that follows.
func (r *outbox) mergerHeldOnTheRecord(ctx context.Context, issue record.Issue, withRoot bool) (gateSnapshot, error) {
	snapshot, err := r.readGateSnapshot(ctx, issue, withRoot)
	if err != nil {
		return gateSnapshot{}, err
	}
	if snapshot.closed {
		return gateSnapshot{}, wait.Errorf("the merger of %s waits for the design gate of %s to open", issue.Key, issue.Tree)
	}
	unrecorded, err := r.mergerNewsUnrecorded(ctx, issue)
	if err != nil {
		return gateSnapshot{}, err
	}
	if unrecorded {
		return gateSnapshot{}, wait.Errorf("the merger of %s waits for what changed in the approved design of %s to be recorded", issue.Key, issue.Tree)
	}
	return snapshot, nil
}

// designGateStandsInDispatch is the read of Dispatch a start the design gate holds makes once the
// record shows the gate open, just before the row acts, as each other fence of a start row is
// read (R4 of dispatch://INFRA-6065); what names the start in its wait and its errors. For each
// step the tree is gated on (record.TreeSteps) that the tree's root registered, it reads the
// document's approval (dispatch.Client.Approval, under the client's own bound), and the start
// acts only where each read shows the approval standing (dispatch.Approval.Stands). A read that
// shows it not standing holds the start (a wait, on the row's backoff) and queues the gate seed of
// that step, whose read closes the record and tells the tree, unless that seed is still pending
// (record.EnqueueGateSeed), so a start held try after try queues one. A read that fails, does not
// answer in time, or answers anything but the document — a 5xx, a 404, a body that does not
// decode — is the row's error, so the start is held on its backoff and the row's failure is
// logged with the reason, and it never starts.
//
// A step that stands open on an ancestor's approval (record.DesignGate.OnBasis) is not read: R5
// decides it, on the ancestor's own document. Neither is a carried copy (record.DesignGate.Carried):
// its document belongs to the old tree, and nothing on it closes the copy (workflow's copyTakes).
// A copy a daemon from before that column carried is known by Dispatch naming its document on
// another issue than the row's, the test the workflow makes of a copy (Departure D3): the step is
// logged and passed over, neither held nor seeded. A tree with no registered row of a gated step,
// and a deployment that gates no step, read nothing. The read only holds a start: it never opens
// a gate the record holds closed, which its callers read first, in the snapshot they pass, whose
// rows name the steps read and whose root names the generation of each seed.
func (r *outbox) designGateStandsInDispatch(ctx context.Context, issue record.Issue, snapshot gateSnapshot, what string) error {
	var read []record.DesignGate
	for _, step := range record.TreeSteps(r.gatedSteps, snapshot.gates) {
		if gate, registered := snapshot.gates[step]; registered && !gate.OnBasis() && !gate.Carried {
			read = append(read, gate)
		}
	}
	if len(read) == 0 {
		return nil
	}
	if r.dispatch == nil {
		return fmt.Errorf("%s waits on a read of Dispatch's approval of the design gate of %s, and the outbox has no Dispatch client", what, issue.Tree)
	}
	root := snapshot.root
	if root == nil {
		return fmt.Errorf("%s waits on the design gate of %s, which the record holds no issue of", what, issue.Tree)
	}
	var held []string
	for _, gate := range read {
		step := gate.Step.OrSpec()
		approval, err := r.dispatch.Approval(ctx, gate.ArtifactID)
		if err != nil {
			return fmt.Errorf("%s waits on Dispatch's approval of %s, the %s document of %s, which it could not read: %w", what, gate.ArtifactID, step, gate.Issue, err)
		}
		if approval.IssueKey != "" && approval.IssueKey != gate.Issue {
			r.log.Info("outbox start passes over a gated step whose document Dispatch names on another issue, as a carried copy's", "issue", issue.Key,
				"tree", issue.Tree, "step", step, "artifact", gate.ArtifactID, "document_issue", approval.IssueKey)
			continue
		}
		if approval.Stands() {
			continue
		}
		var queued bool
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = record.EnqueueGateSeed(ctx, tx, r.records, gate.Issue,
				record.GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: root.Generation}, r.now().UTC())
			return err
		}); err != nil {
			return fmt.Errorf("queue the gate seed of the %s step of %s: %w", step, gate.Issue, err)
		}
		owed := approval.OwesDigest()
		r.log.Info("outbox start waits: Dispatch does not show the approval of a gated step standing", "issue", issue.Key, "tree", issue.Tree,
			"step", step, "artifact", gate.ArtifactID, "state", approval.State, "latest_version", approval.LatestVersion, "digest_owed", owed, "seed_queued", queued)
		why := fmt.Sprintf("Dispatch shows the approval of %s, the %s document of %s, %s at its latest version %d", gate.ArtifactID, step, gate.Issue, approval.State, approval.LatestVersion)
		if owed {
			why += ", and owes that version's digest"
		}
		held = append(held, why)
	}
	if len(held) == 0 {
		return nil
	}
	return wait.Errorf("%s waits for Dispatch to show the approval of each gated document standing: %s", what, strings.Join(held, "; "))
}

// roleWaitsForItsPod is the fence a start carries where the issue's live pod was built without
// slot, the slot the start's claim runs in (claim.Token.Slot): its agent's name, a role's own, or a
// name no role has that the issue's plan gave a second agent of one role (`implementer-2`); or
// before the issue's plan named role, the role of the start's step (runtime.PodLacks, read in one
// IssuePodRoles.PodLacks of the pod for both, since the pod's launcher of a name serves the slot
// of that name). A launch needs the slot's launcher, Secret and volumes and the role's own pod
// resources, and a launch into a pod that lacks either would replace it, ending every agent in it
// and taking the issue's disk with everything they did not push. A slot is named by its agent, not
// by its step's role, so the two can differ, and the plan names a keyed agent's slot. It answers a
// wait, which is runtime.ErrAwaitsPodUpdate too. The row's retry records the wait
// in the row itself (retryAt, record.Store.RetryOutbox's awaitsPodAt), which is what every reader of
// the wait tests, never the text. The row tries again on its own backoff; once the pod is gone —
// released, or replaced by its update round, which a pod without a slot of its plan opens by its
// drift — the start creates the claim, whose launch builds the new pod with every slot. A runtime
// with no pods answers nothing, and the start goes on as before. The pod's other roles keep
// working in it: the slot or role added is drift of the kind runtime.DriftRoles, which drains.
//
// A plan role takes no overlays the deployment keys by a role's name, so a start judges only its
// effective slot. New starts use its own or numbered own-role claim (record.PlaceAgents);
// legacy/injected aliases also judge the slot they actually name. The plan is read
// (planRoleReader.of) only where slot and role differ. runtime.JudgedRole is shared with the
// pod-update walk (podPlanRoles.judged, startPodLack) and Sandbox launches into kept pods. A read
// that fails decides nothing: a start whose row waits on its pod (record.OutboxRow.AwaitsPodSince)
// answers the wait its last try left, in that try's text and as runtime.ErrAwaitsPodUpdate
// (heldPodWait), so the row's retry keeps its wait and its date (retryAt), by which the walk lists
// it (pods.StartWaitsForPodSQL), and its next try reads the plan again; a start that does not wait
// yet fails with the read's error.
//
// Whether the walk owns the issue's pod is one answer, walkOwnsPod, which the walk switches on
// (reconcileIssuePodUpdate). Where the walk owns the pod, the walk decides what becomes of the
// wait, by its own clock and rules, and tells the controller what holds its round back where
// anything is told, so the fence tells nothing: no wait is told twice, and no notice of the fence
// can say what the walk does not do. A later try that finds the walk no longer owns the pod tells
// what holds the wait then.
//
// Where the walk does not own the pod, no update round can open over it (podlessWaitNotice).
// Under a deployment with no idle release (idleReleases false) the idle release of a pod no claim
// holds (releaseUnownedPod) never ends the wait either: nothing ends it until an operator acts.
// With the release on, the decline on record can hold the pod against that release too, by that
// release's own rule (workflow.NoRoleDiskHold). Each such wait is told to the controller once, as
// one pod-wait-held notice in a transaction of its own, and the wait's text then begins with
// startWaitToldPrefix. That text is the record that the notice was written, and it is read only
// while the row's own wait stands (record.OutboxRow.AwaitsPodSince): a try that ends another way
// clears the wait, and so does a start written over the row (record.Store.EnqueueStart), which
// carries the row's last error but not its wait, whichever role it starts, so the next wait is
// told again. A read the telling makes, or the write of its notice, that fails is logged and
// leaves the wait untold: the try still answers the wait, in the untold form, so the row stays a
// start that waits for its pod, its wait keeps the date of its first try (awaits_pod_since), and
// its next try asks again. Where the release is on and no decline holds the pod, the idle release
// of a pod no claim holds ends the wait, and its pass tells a suspension that holds the pod
// (releaseUnownedPod).
// A check on an issue that has left the workflow needs no row retry when replacing its pod
// requires an operator: the check's bound supplies its last chance to run.
func (r *outbox) roleWaitsForItsPod(ctx context.Context, row record.OutboxRow, issue record.Issue, slot claim.Agent, role claim.Role, check *record.ProductionCheck) (bool, error) {
	pod, made, err := r.missingStartPodRole(ctx, issue, slot, role)
	if err != nil {
		if row.AwaitsPodSince == nil {
			return false, err
		}
		r.log.Warn("outbox start that waits for its pod could not read whether its plan defines the role of its step; it keeps its wait, and its next try reads the plan again",
			"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "error", err)
		return false, wait.Errorf("%w", heldPodWait(row.LastError))
	}
	if made == "" {
		return false, nil
	}
	told := row.AwaitsPodSince != nil && strings.HasPrefix(row.LastError, startWaitToldPrefix)
	mayHoldCheck := check != nil && !record.InWorkflow(issue)
	if !told || mayHoldCheck {
		notice, holdCheck, err := r.podlessWaitNotice(ctx, issue.Key, role, pod, made, mayHoldCheck)
		if err == nil && notice.Kind != "" {
			if holdCheck {
				return true, r.endUnreportedCheckLook(ctx, row, *check, notice.Reason, true)
			}
			if !told {
				err = r.enqueueNotice(ctx, issue.Key, notice.Kind, notice)
				told = err == nil
			}
		}
		if err != nil {
			r.log.Warn("outbox could not handle the pod wait; the next start attempt tries again",
				"row", row.ID, "issue", issue.Key, "role", role, "slot", slot, "pod", pod, "made", made, "error", err)
		}
	}
	prefix := pods.StartWaitsForPodPrefix
	if told {
		prefix = startWaitToldPrefix
	}
	return false, wait.Errorf("%s%s of %s, in the pod %s built %s: %w", prefix, role, issue.Key, pod, made, runtime.ErrAwaitsPodUpdate)
}

// A check's probe and a real start use the same slot and role test. This read starts nothing.
func (r *outbox) missingStartPodRole(ctx context.Context, issue record.Issue, slot claim.Agent, role claim.Role) (pod, made string, err error) {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return "", "", nil
	}
	judged := role
	if runtime.OtherSlot(slot, role) {
		_, defined, err := planRoleOnPool(r.pool).of(ctx, issue.Key, role)
		if err != nil {
			return "", "", fmt.Errorf("start %s of %s: read whether its plan defines the role %s: %w", role, issue.Key, role, err)
		}
		judged = runtime.JudgedRole(defined, slot, role)
	}
	pod, lack := podRoles.PodLacks(issue.Key, slot, judged)
	if !lack.Any() {
		return "", "", nil
	}
	return pod, podMade(runtime.JudgedLack(lack, judged, role), slot, role), nil
}

// heldPodWait is the wait for its pod a start's last try left (record.OutboxRow.LastError), which
// a try that cannot judge the pod answers again (roleWaitsForItsPod): its text is that wait's, and
// it is runtime.ErrAwaitsPodUpdate, so the row's retry keeps the wait (retryAt).
type heldPodWait string

func (w heldPodWait) Error() string { return string(w) }

func (heldPodWait) Unwrap() error { return runtime.ErrAwaitsPodUpdate }

// podMade is how a wait on an issue's pod says the pod was made, from what runtime.PodLacks found
// it was built without (lack): "without " its names where the pod lacks the slot of the claim's
// agent, a name no role has that the plan gave a second agent of one role (`implementer-2`); and
// "before the issue's plan named " the role of the step where it lacks that role alone (a claim
// named for its role among them).
func podMade(lack runtime.PodLack, slot claim.Agent, role claim.Role) string {
	if lack.Slot {
		return "without " + lack.Names(slot, role)
	}
	return "before the issue's plan named " + string(role)
}

type podStartWait struct {
	idleReleaseOff bool
	decline        workflow.IdleHold
}

// holdsCheck distinguishes the waits that need operator action from ordinary pod waits.
func (w podStartWait) holdsCheck(mayHoldCheck bool) bool {
	return mayHoldCheck && (w.idleReleaseOff ||
		w.decline == workflow.IdleHoldUnownedUnpushedWork || w.decline == workflow.IdleHoldUnownedWorkspaceNoReader)
}

func (r *outbox) podlessWaitNotice(ctx context.Context, issue string, role claim.Role, pod, made string, mayHoldCheck bool) (
	record.ControllerNotice, bool, error,
) {
	w, err := r.readPodStartWait(ctx, issue, role, pod)
	if err != nil || !w.idleReleaseOff && w.decline == workflow.IdleHoldNone {
		return record.ControllerNotice{}, false, err
	}
	holdCheck := w.holdsCheck(mayHoldCheck)
	var reason string
	if w.idleReleaseOff {
		reason = podWaitWithNoReleaseWords(issue, pod, role, made, holdCheck)
	} else {
		reason = podWaitDeclinedWords(issue, pod, role, made, w.decline, holdCheck)
	}
	return record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: role, Reason: reason}, holdCheck, nil
}

// readPodStartWait leaves a walk-owned pod to the walk. Otherwise the same
// decline that protects the workspace controls both a start and a held check's probe.
func (r *outbox) readPodStartWait(ctx context.Context, issue string, role claim.Role, pod string) (podStartWait, error) {
	claims, err := r.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the claims of %s for the wait of its %s: %w", issue, role, err)
	}
	_, byIssue := r.supervisor.podUpdateGroups(claims)
	group := byIssue[issue]
	hold, stands, err := r.supervisor.store.PausePodHoldOf(ctx, r.dispatchProject, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the pause's hold of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	var holds podHolds
	if stands {
		holds = podHolds{hold}.lacked(issue, r.supervisor.deps.Runtime)
	}
	if ownership, _ := walkOwnsPod(group, holds.held()); ownership != walkOwnsNoPod {
		return podStartWait{}, nil
	}
	if !r.idleReleases {
		return podStartWait{idleReleaseOff: true}, nil
	}
	declined, err := r.supervisor.store.IdleDeclineOf(ctx, r.project, issue)
	if err != nil {
		return podStartWait{}, fmt.Errorf("read the decline of the pod of %s for the wait of its %s: %w", issue, role, err)
	}
	return podStartWait{decline: r.podlessDeclineHold(issue, pod, claims, declined)}, nil
}

// podlessDeclineHold is the hold that declined, the decline on record of issue's pod, puts on pod
// against the idle release of a pod no claim holds, decided by that release's own rule
// (workflow.NoRoleDiskHold) over the facts that release reads: the pod; every claim of the issue in
// claims, the retired among them, as the release's view holds them (store's readIdleView), where
// podUpdateGroups leaves the retired out; and, only where the hold turns on it
// (workflow.IdleDecision.TurnsOnKeptVolume), whether the issue's Sandbox keeps a volume the
// issue's next pod mounts (runtime.IssueVolumeReader), which the release keeps, so a read that
// failed holds nothing there. So the fence names a hold only where the release holds the pod: a read
// that found work holds it until a claim of the issue starts or runs a turn after the read, a
// stopped claim's turn included, whatever read failed after it; a read that failed holds it for
// pods.DeclineUnreadRetry, and only over a disk the release would delete.
func (r *outbox) podlessDeclineHold(issue, pod string, claims []supervise.Claim, declined pods.IdleDecline) workflow.IdleHold {
	var ofIssue []supervise.Claim
	for _, c := range claims {
		if c.Issue == issue {
			ofIssue = append(ofIssue, c)
		}
	}
	now := r.now().UTC()
	view := declineView(issue, pod, ofIssue)
	view.Declined = declined
	hold := workflow.NoRoleDiskHold(view, now)
	if (workflow.IdleDecision{Hold: hold}).TurnsOnKeptVolume() {
		volumes, ok := r.supervisor.deps.Runtime.(runtime.IssueVolumeReader)
		view.KeptVolume = ok && volumes.IssueKeepsVolume(issue, now)
		hold = workflow.NoRoleDiskHold(view, now)
	}
	return hold
}

// startWaitToldPrefix begins the last error of a start that waits for its pod once the controller
// has been told of that wait (roleWaitsForItsPod says when that record is read). It begins with
// pods.StartWaitsForPodPrefix, so an operator reads the row as every other such wait.
const startWaitToldPrefix = pods.StartWaitsForPodPrefix + "the controller is told: "

// podWaitWithNoReleaseWords is what the controller is told of a start of role that waits for the
// pod of issue under a deployment with no idle release: the pod, the waiting role, what it was
// built without (made, runtime.PodLacks' answer, naming the slot of the claim's agent where that
// is what it lacks), what is true now, and that the pod's disk can hold work a role did not push.
// It tells nobody to take the pod away.
func podWaitWithNoReleaseWords(issue, pod string, role claim.Role, made string, holdCheck bool) string {
	wait := ""
	if !holdCheck {
		wait = fmt.Sprintf("The start of %s waits until an operator acts. ", role)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s, and no role runs in that pod now. "+
		"The idle release of this deployment is off (idle_minutes: 0), so the daemon keeps that pod. %s"+
		"The disk of that pod can hold work that a role did not push.", role, issue, pod, issue, made, wait)
}

// podWaitDeclinedWords is what the controller is told of role of issue that waits on pod, the
// issue's pod made as made says (podMade), while the decline on record holds the pod (hold,
// workflow.NoRoleDiskHold's answer). For a read that found work, or for a last read that failed
// (workflow.IdleHoldUnownedWorkspaceUnread), it says what the read found and what ends the wait.
// For a pod no path can read (workflow.IdleHoldUnownedWorkspaceNoReader), it gives the read's
// facts and points to the steps that the controller's copy of the notice of that pod gives
// (record.WorkspaceNoReaderNotice, noReaderControllerSteps) and to the full rules
// (noReaderRules). The words are for a wait of an issue whose claims record no process in the pod
// and none waits on it, so no update round opens, and the idle release, which reads the same
// decline by the same rule, holds the pod. The controller agent reads it in its session and people
// read it in its history, so it follows ASD-STE100.
func podWaitDeclinedWords(issue, pod string, role claim.Role, made string, hold workflow.IdleHold, holdCheck bool) string {
	if hold == workflow.IdleHoldUnownedWorkspaceNoReader {
		return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. "+
			"No path in the pod can read its workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds. "+
			"No role runs in the pod, so the daemon keeps the pod and opens no update round for it. "+
			"The workspace-no-reader notice of this pod says what the read found. Follow the steps of that notice. %s",
			role, issue, pod, issue, made, noReaderRules)
	}
	found := "The last read of its workspace that did not fail found work that no branch or tag on origin holds."
	ends := "Have a role push that work first."
	if !holdCheck {
		ends = fmt.Sprintf("The wait ends when a role of %s starts or runs a turn, or when the pod goes. %s", issue, ends)
	}
	then := "Then the idle release reads the workspace again before it releases the pod. " +
		fmt.Sprintf("If no role of %s runs, start one in this pod, for example with `legion claims resume`.", issue)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		found = "The last read of its workspace failed."
		ends = fmt.Sprintf("The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", issue)
	}
	return fmt.Sprintf("%s of %s cannot start. The pod %s of %s was made %s. %s "+
		"No role runs in the pod, so the daemon keeps the pod and opens no update round for it. %s %s You are told this once.",
		role, issue, pod, issue, made, found, ends, then)
}

// enqueueNotice writes payload, a notice of issue whose kind is kind (record.Notice or
// record.ControllerNotice), as one row in a transaction of its own on the pool, due at the
// outbox's clock (now), and wakes its lane: the daemon's records wake it as that transaction
// commits (projectRecords.Enqueue), and wake wakes it again after, for a store that wakes nothing.
func (r *outbox) enqueueNotice(ctx context.Context, issue string, kind record.NoticeKind, payload record.OutboxPayload) error {
	row, err := record.NewOutboxRow(issue, payload, r.now().UTC())
	if err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", kind, issue, err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, row) }); err != nil {
		return fmt.Errorf("queue the %s notice of %s: %w", kind, issue, err)
	}
	r.wake(issue, payload.OutboxKind())
	return nil
}

// checkLookHolds fences the look before choosing which claim to start. Its retained-merge
// reassessment must wait for the selected checker, not for work held by a past recipient.
func (r *outbox) checkLookHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (
	check *record.ProductionCheck, worker claim.Token, why string, err error,
) {
	look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		check, err = r.records.ProductionCheckAt(ctx, tx, row.Issue, payload.CheckOpenedAt)
		if err != nil {
			return err
		}
		role := payload.Role
		if check != nil {
			role = check.Role
		}
		why = record.WhyLookDoesNotHold(&issue, check, role, look, payload.LookID)
		if why != "" {
			return nil
		}
		worker, err = record.CheckWorker(ctx, r.records, tx, issue.Key, issue.Project, *check)
		if err != nil || !record.OnNextChange(issue) {
			return err
		}
		run, found, err := r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, worker)
		if err != nil {
			return err
		}
		if found && run.Mark == record.RunOpen {
			return fmt.Errorf("production assessment of %s waits for %s's phase work: %w", issue.Key, worker, supervise.ErrDeliveryPending)
		}
		return nil
	})
	if err != nil {
		return nil, "", "", fmt.Errorf("resolve the reporting claim for %s's production check: %w", issue.Key, err)
	}
	if why != "" {
		return nil, "", why, nil
	}
	return check, worker, "", nil
}

// retroHolds is whether a start of the retro Legion runs as a task of no phase (record.
// SuperviseRequest.RetroRun) still has that retro to start: the run's record (record.RunRetro)
// holds a retro open, opened after the close or beside the merge, its agent is agent, the claim
// the row starts (the claim the row names, else the role's own, record.SuperviseRequest.ClaimOf),
// and the issue takes the retro's task (record.RetroTaskHolds). It fences the start of the
// retro's task, which the close or the move into merging queues, and the wake of the retro's agent
// an idle release released, which carries the run too. A run with no record (an earlier run's row,
// whose record the later run's replaced), a retro its report, its bound, a todo, the merger's
// return or a next change's start ended, an issue that does not take the retro's task, or a start
// of a claim that is not the retro's agent leave the row nothing to start, and it finishes without
// acting, logged with why, as a check start whose look is gone does (checkLookHolds).
func (r *outbox) retroHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, agent claim.Token) (bool, error) {
	retro, err := r.runRetro(ctx, row.Issue, payload.RetroRun)
	if err != nil {
		return false, err
	}
	var why string
	switch {
	case retro == nil:
		why = "the issue has no record of the run"
	case !record.RetroTaskHolds(issue, payload.RetroRun):
		why = fmt.Sprintf("the issue stands in %s (%s) at generation %d, where the retro of run %d takes no task", issue.Phase, issue.Status,
			issue.Generation, payload.RetroRun)
	case !retro.AfterClose():
		why = "no retro of no phase, after a close or beside the merge, was opened on the run"
	case !retro.Open():
		why = fmt.Sprintf("the retro ended %s (%s)", retro.Outcome, retro.EndedHow())
	case retro.Agent != agent:
		why = fmt.Sprintf("the retro is %s's", retro.Agent)
	default:
		return true, nil
	}
	r.log.Info("retro start finishes without acting", "row", row.ID, "issue", row.Issue, "run", payload.RetroRun, "role", payload.Role,
		"claim", agent, "wake", payload.WakeKind, "why", why)
	return false, nil
}

// retroWakeHolds is whether the wake of a tree root's architect for a finding of a retro after a
// close (record.SuperviseRequest.RetroWake) still has that finding to be woken for: the row names
// the run the architect's start serves on the issue (record.Issue.GenerationOf), which for a tree
// root's architect is the tree's run, so a root's next change, which raises the root's own
// generation alone, leaves the wake standing; and the wake stands (workflow.RetroWakeStands): the
// issue is its tree's root, the tree has left the workflow or lingers (record.Stopped), and it
// takes such a wake, a retro after the close of an issue of the tree open or the last one ended
// within the hour Envoy keeps the finding's message (pods.RetroWakeWindow). That hour is what
// keeps the wake standing behind the retro's own report, which can end the tree's last open retro
// the moment after its agent published the finding, in a tree past its linger too, whose close
// waits that hour out. A tree re-admitted since (its root running again, at a later run of its
// tree) starts its architect itself, and a tree past that hour has nothing more for it to hear:
// either leaves the row nothing to start, and it finishes without acting, logged with why.
func (r *outbox) retroWakeHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) (bool, error) {
	why := ""
	if current := issue.GenerationOf(payload.Op, payload.Role); payload.Generation != current {
		why = fmt.Sprintf("the root's architect serves run %d", current)
	} else if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		why, err = workflow.RetroWakeStands(ctx, r.records, tx, issue, r.now())
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the wake of row %d of %s stands: %w", row.ID, issue.Key, err)
	}
	if why == "" {
		return true, nil
	}
	r.log.Info("retro wake of the root architect finishes without acting", "row", row.ID, "issue", row.Issue, "wake", payload.WakeKind,
		"why", why)
	return false, nil
}

// reopenTreeForRetro reopens the lifecycle of issue's tree for a start of a retro after a close
// that a fence let through (retroHolds, retroWakeHolds), where the tree is past its linger and its
// cleanup confirmed: that linger's end retired every claim of the tree, so no claim launches there
// until a lifecycle is open again (store.Store.ReopenTreeForRetro). A tree still open changes
// nothing — one whose linger has not ended, and one whose linger ended while a retro after a close
// of it was open, which reserves no cleanup — and a cleanup reserved and not yet confirmed is a
// wait (treelifecycle.ErrCleanupReserved): the row runs again once the release confirms, and
// reopens then. The workflow closes the tree again the hour after the last retro after a close of
// it ends.
func (r *outbox) reopenTreeForRetro(ctx context.Context, row record.OutboxRow, issue record.Issue) error {
	lifecycle, reopened, err := r.trees.ReopenTreeForRetro(ctx, r.project, issue.Tree)
	if err != nil {
		return fmt.Errorf("reopen the lifecycle of tree %s for the retro start of row %d: %w", issue.Tree, row.ID, err)
	}
	if reopened {
		r.log.Info("outbox retro start reopened the lifecycle of a tree past its linger", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "epoch", lifecycle.Epoch)
	}
	return nil
}

// retroBound is the bound of a retro after a close coming due (record.RetroBound): the retro of the
// run the row names ends as one nobody reported (intake.RetroBoundEnded), which the workflow applies
// only while that retro is open and its bound has come, so a retro reported in time changes
// nothing. The record is read first, as a look's bound reads its check (checkLook): a row of a run
// whose retro after its close is not open — its report ended it, or the run is one a later run's
// record replaced — finishes without acting. The event is the issue and the run, so the row run
// again is a duplicate of the fact it applied.
func (r *outbox) retroBound(ctx context.Context, row record.OutboxRow, payload record.RetroBound) error {
	retro, err := r.runRetro(ctx, row.Issue, payload.Generation)
	if err != nil {
		return err
	}
	if retro == nil || !retro.Open() {
		r.log.Info("retro bound finishes without acting: the retro of no phase of the run is not open", "row", row.ID, "issue", row.Issue,
			"run", payload.Generation)
		return nil
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("retro-bound:%s:%d", row.Issue, payload.Generation),
		intake.RetroBoundEnded{Issue: row.Issue, Generation: payload.Generation}, r.handlers...); err != nil {
		return fmt.Errorf("end the retro of no phase of %s run %d at its bound: %w", row.Issue, payload.Generation, err)
	}
	return nil
}

// runRetro is issue's record of run (record.RunRetro), nil for none, read in a transaction of its
// own just before the executor acts on a row, as productionCheck reads a check.
func (r *outbox) runRetro(ctx context.Context, issue string, run uint64) (*record.RunRetro, error) {
	var retro *record.RunRetro
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retro, err = r.records.RunRetro(ctx, tx, issue, run)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the record of run %d of %s: %w", run, issue, err)
	}
	return retro, nil
}

// checkLookHeld is the start of a new look that met a hold of the check's own role: a suspension
// of the operator's or the controller's (supervise.Claim.RuleHolds), holds naming whose
// (supervise.Claim.Holder). A phase start waits for the resume that lifts it, but a look cannot
// run while the role is held, and its bound would end it anyway, so the look ends now as one
// nobody reported (intake.CheckLookEnded, of check, the one checkLookHolds read) and the row
// finishes without acting. Its cause names the holder — `operator hold` or `controller hold` —
// so the retry the look names says whose resume it waited on. The event is the
// issue, the check (record.ProductionCheck.ID) and the look: the same look held twice is one
// fact, and look 1 of another check is a different fact. A boot's reissued task for an
// open look (record.SuperviseRequest.LookReissue) waits for the resume like a phase start.
func (r *outbox) checkLookHeld(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, check record.ProductionCheck,
	holds supervise.SuspendSource) error {
	r.log.Info("production check start finishes without acting", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook,
		"why", fmt.Sprintf("the %s suspended the check's role; the look ends", holds))
	return r.endUnreportedCheckLook(ctx, row, check, string(holds)+" hold", false)
}

func (r *outbox) checkLookStartError(ctx context.Context, row record.OutboxRow, issue record.Issue, check *record.ProductionCheck, err error) error {
	if check == nil || record.InWorkflow(issue) ||
		!errors.Is(err, treelifecycle.ErrLifecycleAbsent) && !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		return err
	}
	cause := fmt.Sprintf("Legion cannot start %s because the issue's tree has no open lifecycle.", check.Role)
	return r.endUnreportedCheckLook(ctx, row, *check, cause, true)
}

func (r *outbox) endUnreportedCheckLook(ctx context.Context, row record.OutboxRow, check record.ProductionCheck, cause string, startHeld bool) error {
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-look-hold:%s:%s:%d", row.Issue, check.ID(), check.Looks),
		intake.CheckLookEnded{Issue: row.Issue, Look: check.Looks, Cause: cause, OpenedAt: check.OpenedAt, StartHeld: startHeld}, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check (%s): %w", check.Looks, row.Issue, cause, err)
	}
	return nil
}

// checkLook is a look's bound coming due (record.CheckLook): the look it names ends as one nobody
// reported (intake.CheckLookEnded, cause `look bound`), which the workflow applies only while the
// named check and look are still open, so a look reported in time changes nothing. The
// executor reads the named check first and finishes without acting if it is unknown or closed.
// The event includes the issue, the check (record.ProductionCheck.ID), and the look. The same
// row run again is a duplicate, while look 1 of another check is a different fact. A look
// that began before the end of the project's latest pause counts its bound from the time
// its role could take a turn again, and the row waits
// until then (lookBoundAfterPause).
func (r *outbox) checkLook(ctx context.Context, row record.OutboxRow, payload record.CheckLook) error {
	check, err := r.productionCheck(ctx, row.Issue, payload.OpenedAt)
	if err != nil {
		return err
	}
	var why string
	switch {
	case check == nil:
		why = "the row names no recorded production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	}
	if why != "" {
		r.log.Info("outbox check look bound finished without acting", "row", row.ID, "issue", row.Issue, "look", payload.Look, "why", why)
		return nil
	}
	if err := r.lookBoundAfterPause(ctx, row, payload.Look, *check); err != nil {
		return err
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-look:%s:%s:%d", row.Issue, check.ID(), payload.Look),
		intake.CheckLookEnded{Issue: row.Issue, Look: payload.Look, Cause: "look bound", OpenedAt: check.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("end look %d of %s's production check at its bound: %w", payload.Look, row.Issue, err)
	}
	return nil
}

// lookBoundAfterPause is the wait (wait.Until) of a check_look row whose look is the check's open
// one, began before the end of the project's latest pause, and has not yet had its bound
// (workflow.CheckLookBound) since its role could take a turn again; nil for every other row. The
// pause stopped the check's role and held the look's rows, and the resume let the role's launch
// out through the wake pacing, so the bound is counted from the later of the pause's end and the
// role's last ready where that ready is after the end (record.RoleClaim.LastReady), and, while the
// role's claim is still coming up — queued, launch_uncertain, launching, shim_connected or
// registered — from no earlier than now, since its ready is still ahead. A look that began after
// the latest pause ended, or in a project no pause has ended, keeps the bound its row was due at.
// The pause is read as admit's readStallFloor reads it (store.OpenOrLastPauseTx), with the claim
// of the look, in one read-only transaction: the claim the look's start reaches, the worker on the
// check role's step of the check's task (record.CheckWorker, the rule the workflow's acts on a check
// read), since two claims of one issue can hold one role (a numbered agent `<role>-<n>` of it beside
// the role's own claim, or the steps of two tasks), and the other's ready
// says nothing of when the look's claim could take a turn. While the project is paused the row is
// held and does not run, so a pause read open here began after the row was claimed, and the row
// ends the look as it would have.
func (r *outbox) lookBoundAfterPause(ctx context.Context, row record.OutboxRow, look int, check record.ProductionCheck) error {
	if !check.LookOpen || check.Looks != look || check.LookWakeAt == nil {
		return nil
	}
	var latest store.Pause
	var held *record.RoleClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		latest, found, err = store.OpenOrLastPauseTx(ctx, tx, r.dispatchProject)
		if err != nil || !found || !latest.Ended() || !check.LookWakeAt.Before(latest.EndedAt) {
			latest = store.Pause{}
			return err
		}
		token, err := record.CheckWorker(ctx, r.records, tx, row.Issue, r.dispatchProject, check)
		if err != nil || token == "" {
			return err
		}
		claims, err := r.records.RoleClaims(ctx, tx, []claim.Token{token})
		held = claims[token]
		return err
	}); err != nil {
		return fmt.Errorf("read the latest pause of %s and the role of %s's production check: %w", r.dispatchProject, row.Issue, err)
	}
	if latest.ID == 0 {
		return nil
	}
	from, now := latest.EndedAt, r.now().UTC()
	if held != nil {
		if held.LastReady.After(from) {
			from = held.LastReady
		}
		comingUp := !supervise.SaidReady(held.State) && !supervise.IsGone(held.State)
		if comingUp && now.After(from) {
			from = now
		}
	}
	due := from.Add(workflow.CheckLookBound)
	if !now.Before(due) {
		return nil
	}
	return wait.Until(due, fmt.Sprintf("look %d of %s's production check began before pause %d ended at %s, so its bound is counted from %s, when its %s could take a turn again",
		look, row.Issue, latest.ID, latest.EndedAt.UTC().Format(time.RFC3339), from.UTC().Format(time.RFC3339), check.Role))
}

// checkWake is a check's named wake coming due (record.CheckWakeDue): the look the check stands
// at is woken (intake.CheckWakeDue), which starts the next look where the check is still open at
// the look and the instance the row names, with no look open and its issue out of the workflow,
// and otherwise changes nothing or queues the row again, as the workflow decides
// (workflow.checkWakeDue). A held check's wake reads whether the role can start before sending
// the fact. The workflow checks the opening and look again in the fact's transaction. The event
// is keyed by issue and row because a deferred wake has a new row and must apply again.
func (r *outbox) checkWake(ctx context.Context, row record.OutboxRow, payload record.CheckWakeDue) error {
	if payload.RecheckHold {
		start, err := r.checkHoldCleared(ctx, row.Issue, payload)
		if err != nil || !start {
			return err
		}
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-wake:%s:%d", row.Issue, row.ID),
		intake.CheckWakeOf(row.Issue, payload), r.handlers...); err != nil {
		return fmt.Errorf("wake %s's production check at look %d: %w", row.Issue, payload.Look, err)
	}
	return nil
}

// checkHoldCleared retries the probe on the same row while the start would still be held.
// It lets the normal start arrange automatic pod replacement once that hold clears.
func (r *outbox) checkHoldCleared(ctx context.Context, key string, payload record.CheckWakeDue) (bool, error) {
	if r.supervisor == nil {
		return false, errors.New("cannot recheck the production check without a claim supervisor")
	}
	now := r.now().UTC()
	var check *record.ProductionCheck
	var issue *record.Issue
	var worker claim.Token
	var blocked bool
	_, checksPods := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheckAt(ctx, tx, key, payload.OpenedAt)
		if err != nil || !check.CanRecheckHold(payload.Look, now) {
			return err
		}
		issue, err = r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		if record.RunsAgain(*issue) && !check.Reassesses(*issue) {
			blocked = true
			return nil
		}
		life, found, err := r.records.TreeLifecycle(ctx, tx, r.project, issue.Tree)
		if err != nil {
			return err
		}
		blocked = !found || life.CleanupStarted
		if !blocked && checksPods {
			worker, err = record.CheckWorker(ctx, r.records, tx, key, issue.Project, *check)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("recheck the start hold of %s's production check: %w", key, err)
	}
	if issue == nil {
		return false, nil
	}
	if !blocked && checksPods {
		_, slot, err := claim.ResolveSlot(r.project, key, check.Role, worker)
		if err != nil {
			return false, err
		}
		pod, made, err := r.missingStartPodRole(ctx, *issue, slot, check.Role)
		if err != nil {
			return false, err
		}
		if made != "" {
			w, err := r.readPodStartWait(ctx, key, check.Role, pod)
			if err != nil {
				return false, err
			}
			blocked = w.holdsCheck(!record.InWorkflow(*issue))
		}
	}
	if !blocked {
		return true, nil
	}
	next := now.Add(workflow.CheckLookBound)
	if !next.Before(check.BoundAt) {
		return false, nil
	}
	return false, wait.Until(next, "the production check's recorded role still cannot start")
}

// checkBound is the whole check's bound coming due (record.CheckBound): intake.CheckBound, under
// an event of this row's own rather than the check's, since a bound the workflow defers — a look
// open at the bound, an earlier check's bound — is queued again as a new row, whose apply must be
// fresh rather than a duplicate of this one's.
func (r *outbox) checkBound(ctx context.Context, row record.OutboxRow, payload record.CheckBound) error {
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-bound:%s:%d", row.Issue, row.ID),
		intake.CheckBound{Issue: row.Issue, OpenedAt: payload.OpenedAt}, r.handlers...); err != nil {
		return fmt.Errorf("apply the bound of %s's production check: %w", row.Issue, err)
	}
	return nil
}

// productionCheck reads the check named by the row just before the executor acts.
func (r *outbox) productionCheck(ctx context.Context, issue string, openedAt time.Time) (*record.ProductionCheck, error) {
	var check *record.ProductionCheck
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheckAt(ctx, tx, issue, openedAt)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the production check of %s: %w", issue, err)
	}
	return check, nil
}

// startEntry reads the entry of the start's actual claim, not another task's latest role entry.
func (r *outbox) startEntry(ctx context.Context, issue record.Issue, role claim.Role, token claim.Token) (int64, record.Run, error) {
	var entry int64
	var run record.Run
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if role == claim.RoleArchitect {
			var err error
			entry, run, err = roleEntryTx(ctx, tx, r.records, issue.Key, role)
			return err
		}
		var err error
		run, _, err = r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
		entry = run.Entry.Entry
		return err
	}); err != nil {
		return 0, record.Run{}, fmt.Errorf("read the entry of %s's claim %s: %w", issue.Key, token, err)
	}
	return entry, run, nil
}

// roleEntryTx reads an issue-wide role entry for the architect or the unique merger.
func roleEntryTx(ctx context.Context, tx pgx.Tx, records record.Store, issue string, role claim.Role) (int64, record.Run, error) {
	if role == claim.RoleArchitect {
		rows, err := records.Phases(ctx, tx, issue)
		if err != nil {
			return 0, record.Run{}, err
		}
		return record.ArchitectRow(rows).Entry, record.Run{}, nil
	}
	runs, err := records.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return 0, record.Run{}, err
	}
	run, _ := record.RoleEntryRun(runs, issue, role)
	return run.Entry.Entry, run, nil
}

// markSignOff writes the mark of a start row that carries the owner's sign-off
// (record.SuperviseRequest.AfterSignOff) on claim token, held being the claim before the mark, and
// is whether row is a pause's start that carries the merging work of the marked start it carries
// on (signOffCarriedOn). The caller marks before its state switch, in every state, a retired claim
// among them: a free token launches within the decision that brings the claim back, so a later mark
// would miss the launch's place. The machine is told the mark the store holds, an ended one too,
// since its own record of the row can be ahead of the store's. A pause's start keeps the mark only
// while the work of the start it carries on stands, and ends it otherwise; where that work stands,
// the caller brings the claim back for it, so the machine judges it again at admission and where
// the park ends (workflowRuntime.stepStands).
func (r *outbox) markSignOff(ctx context.Context, machine *supervise.Machine, token claim.Token, row record.OutboxRow,
	payload record.SuperviseRequest, issue string, held supervise.Claim) (bool, error) {
	if !payload.AfterSignOff {
		return false, nil
	}
	entry, carried := payload.Entry, false
	if payload.WakeKind == pods.WakePause {
		entry = held.SignOffMarkEntry
		var err error
		if carried, err = r.signOffCarriedOn(ctx, issue, payload.Generation, held); err != nil {
			return false, err
		}
		if !carried {
			if err := machine.EndSignOffMark(ctx, row.ID); err != nil {
				return false, fmt.Errorf("end the sign-off mark of claim %s for a pause's start of work the issue left: %w", token, err)
			}
			r.log.Info("outbox pause start of the merger carries no sign-off mark: the issue left the work of the start it carries on",
				"row", row.ID, "issue", issue, "entry", entry)
			return false, nil
		}
	}
	mark, err := store.MarkClaimSignOff(ctx, r.pool, token, row.ID, row.CreatedAt.UTC(), entry)
	if err != nil {
		return false, err
	}
	if mark.Row != 0 {
		if err := machine.Handle(ctx, mark); err != nil {
			return false, fmt.Errorf("mark claim %s for the merger's start after the owner's sign-off: %w", token, err)
		}
	}
	return carried, nil
}

// signOffCarriedOn is whether a pause's start of the merger carries on the launch of the marked
// start the pause stopped (workflow.PauseWakeRow), read on held, the merger's claim before this row
// marks it: the claim's mark has not ended, and its open merge run still stands at generation
// with the merger on the entry that start was of (signOffEntryHolds). The machine judges the same
// work at launch admission and when its park ends (workflowRuntime.stepStands).
func (r *outbox) signOffCarriedOn(ctx context.Context, key string, generation uint64, held supervise.Claim) (bool, error) {
	if held.SignOffMarkAt.IsZero() {
		return false, nil
	}
	var carried bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || generation != 0 && generation != issue.Generation {
			return err
		}
		stands, err := stepStandsIn(ctx, tx, r.records, key, issue.Generation, held.Token, phase.Merging)
		if err != nil || !stands {
			return err
		}
		carried, err = signOffEntryHolds(ctx, r.records, tx, *issue, held.SignOffMarkEntry)
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the work of the merger's start a pause carries on: %w", key, err)
	}
	return carried, nil
}

// issueBranch creates the issue's branch, legion/<KEY>, on GitHub at the repository's default
// branch, so no role's push is the one that creates it: GitHub can refuse such a push on a large
// repository (its check for changed workflow files, which it runs for an App without the workflows
// permission, times out on a new ref), where it takes one that moves the branch. A branch GitHub
// already has is left where it is. A start of the issue waits for this row (the lifecycle lane's
// ordering rule, record.Store.DueRows and ClaimRow), so a create GitHub fails holds back the
// issue's roles, each attempt logged with GitHub's answer, until one passes. A refusal the same
// write meets again ends the row instead, and tells its architect once (permanentRefusal,
// finishRefused), so the roles start without the write. A create that ends with no error clears
// the issue's refusals (record.Store.ClearBranchRefusals), the branch made or found standing
// ("Reference already exists"): GitHub then holds the branch under the issue's name. A row of a
// generation the issue has left, or of a tree that lingers, finishes without acting: the starts it
// held back act on neither. So does a row of a generation that is no next change
// (record.OnNextChange) while the record holds the issue's own merge: a merged pull request of the
// issue's own branch (claim.IssueBranch) in the issue's own repository, the branch the row makes
// (recordedOwnMerge, record.IssueMerged). The merged pull request's branch is no branch any role
// pushes to, and GitHub may have deleted it at the merge. Made again at the default branch, it
// would make the implementer's completion refuse the merged head, since the plugin takes the
// merged head as the round's commit only while the branch is on origin at no commit
// (`packages/pi-shared/src/handoff-record.ts`, findHandoffReport). That row calls GitHub for
// nothing and writes nothing, so a refusal of the branch's write stands, as for any branch nobody
// wrote. A pull request merged into another issue's branch is no merge of the issue, and a pull
// request of another repository than the issue's, as a correction of the issue's repository
// leaves one, is no merge of the branch the row makes: the row of either creates the branch as
// any other does. The row of a next change carries where its branch starts
// (record.IssueBranch.From), and moves the branch there instead (startBranchAtBase), where only a
// move or create GitHub took clears the refusals. A next change is new work on the branch after
// the merge, so its row makes or moves the branch whatever merge the record holds.
func (r *outbox) issueBranch(ctx context.Context, row record.OutboxRow, payload record.IssueBranch) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox issue branch serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox issue branch of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key, "tree", issue.Tree)
		return nil
	}
	if !record.OnNextChange(issue) {
		merged, err := r.recordedOwnMerge(ctx, issue.Key)
		if err != nil {
			return err
		}
		if merged != nil {
			r.log.Info("outbox issue branch of a run whose own pull request merged; finished without acting", "row", row.ID, "issue", issue.Key,
				"generation", payload.Generation, "pullRequest", merged.Number, "head", merged.HeadSHA)
			return nil
		}
	}
	if payload.From != nil {
		return r.startBranchAtBase(ctx, row, issue, *payload.From)
	}
	if err := r.createBranch(ctx, issue); err != nil {
		return fmt.Errorf("create the branch of %s, which its roles' starts wait for: %w", issue.Key, err)
	}
	return r.branchWritten(ctx, issue.Key)
}

// recordedOwnMerge is the row of the issue key's own pull request on the issue's own branch
// (claim.IssueBranch) in the issue's own repository, the branch the issue's branch row makes
// (record.Store.PullRequestRowOnBranch), where it records the issue's own merge
// (record.IssueMerged), nil where it does not, read in a transaction of its own just before the
// branch row acts. A pull request of another repository is no merge of that branch, so the read
// takes no row of another repository where the issue's own repository has none on the branch.
func (r *outbox) recordedOwnMerge(ctx context.Context, key string) (*record.PullRequest, error) {
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestRowOnBranch(ctx, tx, key, claim.IssueBranch(key))
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the pull request of %s before its branch is made: %w", key, err)
	}
	if !record.IssueMerged(pr) {
		return nil, nil
	}
	return pr, nil
}

// branchWritten clears every refusal of issue's branch the record holds, in a transaction of its
// own, once a create of that branch ended with no error (GitHub holds the branch under the issue's
// name) or a move's write GitHub took: the state names no refusal of it.
func (r *outbox) branchWritten(ctx context.Context, issue string) error {
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ClearBranchRefusals(ctx, tx, issue)
	}); err != nil {
		return fmt.Errorf("the branch of %s was written, and its refusals were not cleared: %w", issue, err)
	}
	return nil
}

// createBranch creates issue's branch on GitHub, at the default branch the record names, unless
// GitHub already has it, as branchClient makes each write of a branch. The ref name passes the
// deployment's private-name rules first, the ones boot compiled (privateNameRules), so the create
// runs the same file every role runs.
func (r *outbox) createBranch(ctx context.Context, issue record.Issue) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	return ghbranch.Create(ctx, github, repo, workspace.Bookmark(issue.Key), issue.DefaultBranch, r.privateNameRules)
}

// startBranchAtBase moves the branch of issue's next change to the head of the base the merge it
// starts from merged into (record.BranchFrom, from the issue's start merge, Issue.NextChangeStart)
// (ghbranch.Reset), as the implement App: from the merged head or a commit it holds, a missing
// branch made there, a tip that already holds the base left. GitHub's GraphQL updateRefs moves
// only the tip read by the row, so a concurrent push stays. A missing base falls back to the
// recorded default branch. Any other tip is left as someone's work. The architect is told once
// per generation (branchLeftSource), and the task is told to merge the base forward. Only a
// write GitHub took (Moved, Made) clears refusals. An unknown outcome is an error.
func (r *outbox) startBranchAtBase(ctx context.Context, row record.OutboxRow, issue record.Issue, from record.BranchFrom) error {
	base := from.Base
	if base == "" {
		base = issue.DefaultBranch
	}
	moving, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(moving, issue)
	if err != nil {
		return err
	}
	graphql := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(r.githubAPI)}
	result, err := ghbranch.Reset(moving, github, graphql, repo, workspace.Bookmark(issue.Key), base, issue.DefaultBranch, from.MergedHead, r.privateNameRules)
	if err != nil {
		return fmt.Errorf("move the branch of %s to %s for its next change, which its roles' starts wait for: %w", issue.Key, base, err)
	}
	r.log.Info("outbox issue branch of a next change", "row", row.ID, "issue", issue.Key, "outcome", string(result.Outcome),
		"base", result.Base, "head", result.Head, "tip", result.Tip, "mergedHead", from.MergedHead)
	switch result.Outcome {
	case ghbranch.Moved, ghbranch.Made:
		return r.branchWritten(ctx, issue.Key)
	case ghbranch.Stands:
		return nil
	case ghbranch.Left:
		notice, err := record.NewOutboxRow(issue.Key, branchLeftNotice(issue.Key, from, result), r.now().UTC())
		if err != nil {
			return err
		}
		return store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			fresh, err := r.records.MarkProcessed(ctx, tx, branchLeftSource, fmt.Sprintf("%s:%d", issue.Key, issue.Generation))
			if err != nil || !fresh {
				return err
			}
			return r.records.Enqueue(ctx, tx, notice)
		})
	}
	return fmt.Errorf("move the branch of %s to %s for its next change: the move answered the outcome %q, which the row does not handle",
		issue.Key, result.Base, result.Outcome)
}

// branchLeftSource is the processed-events source of an issue generation whose next change's
// branch a branch row left where it stands and told the owning architect of (startBranchAtBase),
// keyed by the issue and that generation: the admission's branch row and the gate opening's both
// find the branch left, and the architect is told once.
const branchLeftSource = "branch-left"

// startMergedHead is the final head of the merge a next change's branch starts from, for that
// change's start (supervise), from the first of three places that names one: the head the start
// was written with (record.StartAt.MergedHead, rule 1); the head the issue's start merge names at
// this attempt (record.Issue.NextChangeStart.Head, rule 2), which the start of the change read
// before its clear; and that pull request's head read from GitHub (mergedHeadFromGitHub, rule 3).
// When GitHub answers a head, startMergedHead writes it onto the start merge in a transaction of
// its own (record.Store.FillNextChangeStartHead) before answering it, so the record names the
// head from then on: every later role start of the change reads it from the record without
// reading GitHub again, and the state's `why` reads `waiting` only while no place has given one
// (projection's nextChangeStartWaitReason). A failed write returns its error so the row runs again
// on its backoff, as a failed GitHub read does. It is "" where none of the three places gives a
// head, and the caller's start then waits (noStartMergedHead, mergedHeadWait).
func (r *outbox) startMergedHead(ctx context.Context, issue record.Issue, at record.StartAt) (string, error) {
	if at.MergedHead != "" {
		return at.MergedHead, nil
	}
	if issue.NextChangeStart.Head != "" {
		return issue.NextChangeStart.Head, nil
	}
	head, err := r.mergedHeadFromGitHub(ctx, issue)
	if err != nil || head == "" {
		return head, err
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.FillNextChangeStartHead(ctx, tx, issue.Key, issue.NextChangeStart.Number, head)
		return err
	}); err != nil {
		return "", fmt.Errorf("the start of %s's next change: %w", issue.Key, err)
	}
	return head, nil
}

// mergedHeadFromGitHub reads the final head of the merge a next change's branch starts from, for
// that change's start whose record carries none (supervise, rule 3): the head GitHub answers for
// the pull request the issue's start merge names (record.Issue.NextChangeStart.Number), of the
// issue's own repository, where the branch stands, read as the implement App as the branch move
// reads (pullRequestOnGitHub). The merge snapshot can be a linked merge of another repository, so
// this never reads it. It returns "" with no error where the start merge names no pull request,
// and the caller's start then waits (noStartMergedHead, mergedHeadWait).
func (r *outbox) mergedHeadFromGitHub(ctx context.Context, issue record.Issue) (string, error) {
	number := issue.NextChangeStart.Number
	if number == 0 {
		return "", nil
	}
	pull, _, err := r.pullRequestOnGitHub(ctx, issue, number)
	if err != nil {
		return "", fmt.Errorf("read the merged head of %s's pull request #%d for its next change's start: %w", issue.Key, number, err)
	}
	return pull.Head.SHA, nil
}

// pullRequestOnGitHub reads pull request number of issue's repository from GitHub, the
// repository the issue's record names (pullRequestOnGitHubIn): the pull request the issue's start
// merge names, whose merged head a next change's start reads (mergedHeadFromGitHub), and the pull
// request a merge snapshot that names no repository names (snapshotPullRequestOnGitHub), whose
// fields an incomplete snapshot lacks the close read reads (closeRead's
// completeSnapshotFromGitHub).
func (r *outbox) pullRequestOnGitHub(ctx context.Context, issue record.Issue, number int) (githubPullRequest, ghrepo.Repository, error) {
	recorded, err := issue.Repository()
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return r.pullRequestOnGitHubIn(ctx, recorded, number)
}

// pullRequestOnGitHubIn reads pull request number of recorded, a repository the record names,
// from GitHub (GET /pulls/{number}), as the implement App on the repository GitHub holds recorded
// under now (repositories.serving), as the branch move reads an issue's own repository
// (branchClient) and the read of a link a linked pull request's (servedClient, readLink), and
// answers it with that repository. The token's mint and the call are bounded by branchRowTimeout,
// so a GitHub that never answers holds the caller's lane no longer than a branch row's call, and
// an outbox with no token manager answers an error rather than a read.
func (r *outbox) pullRequestOnGitHubIn(ctx context.Context, recorded ghrepo.Repository, number int) (githubPullRequest, ghrepo.Repository, error) {
	if r.tokens == nil {
		return githubPullRequest{}, ghrepo.Repository{}, errors.New("the outbox has no GitHub App token manager")
	}
	reading, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	repo := r.repositories.serving(recorded)
	github, err := implementClient(reading, r.tokens, r.githubAPI, repo)
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, fmt.Errorf("mint the implement App token for %s: %w", repo, err)
	}
	var pull githubPullRequest
	if err := github.Get(reading, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return pull, repo, nil
}

// noStartMergedHead tells the owning architect that the daemon starts no role of issue's next
// change at branch, because it knows no head of the merge the change's branch starts from, from
// the record or from GitHub (supervise): the task's line that starts the working copy at the
// branch (`legion working-copy --merged-head`) needs that head, so no task is sent, and each
// role's start waits (mergedHeadWait) until a head is recorded on the issue's start merge or
// read from GitHub. It tells once per issue generation (noStartMergedHeadSource), so the starts of
// the change's several roles, and each attempt of each, tell it once. The branch row tells the
// architect of the same want in its own words (branchLeftNotice); this names the start.
func (r *outbox) noStartMergedHead(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, branch string) error {
	row, err := record.NewOutboxRow(issue.Key, noStartMergedHeadNotice(issue, payload, branch), r.now().UTC())
	if err != nil {
		return err
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, noStartMergedHeadSource, noStartMergedHeadKey(issue, payload))
		if err != nil || !fresh {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("queue the notice that %s's next change starts no role at %s for want of a merged head: %w", issue.Key, branch, err)
	}
	return nil
}

// mergedHeadWait is the wait of a next change's start that knows no head of the merge the change's
// branch starts from (supervise): the row is kept and runs again on its backoff, with no claim
// created, no role started and no task queued, until an attempt finds a head (startMergedHead).
// The wait is routine (wait.Routine), since the owning architect is told once which head is
// missing (noStartMergedHead), and GitHub's answer, which startMergedHead writes onto the issue's
// start merge, ends it rather than an operator, so its row stays at debug after its first attempt
// however long it waits.
func mergedHeadWait(issue record.Issue, payload record.SuperviseRequest, branch string) error {
	return wait.Routine(wait.Errorf("the start of %s's %s at %s for its next change waits for the head of the merge the change's branch starts from, which neither the record nor GitHub names",
		issue.Key, payload.Role, branch))
}

// noStartMergedHeadSource is the processed-events source of an issue generation whose next change's
// start found no merged head and told the owning architect (noStartMergedHead), keyed by
// noStartMergedHeadKey.
const noStartMergedHeadSource = "start-no-merged-head"

// noStartMergedHeadKey names the issue generation a next change's start found no merged head for, so
// the starts of the change's several roles tell the architect once.
func noStartMergedHeadKey(issue record.Issue, payload record.SuperviseRequest) string {
	return fmt.Sprintf("%s:%d", issue.Key, payload.Generation)
}

// noStartMergedHeadNotice is the owning architect's notice that the daemon starts no role of
// issue's next change at branch, for want of the head of the merge the change's branch starts
// from, and that each role's start waits until that head is recorded or read.
func noStartMergedHeadNotice(issue record.Issue, payload record.SuperviseRequest, branch string) record.Notice {
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: payload.Phase,
		Reason: fmt.Sprintf("Legion starts no role of the next change of %s at %s: it knows no head of the merge the change's branch starts from, from the record or from GitHub. Each role's start waits, and runs at %s once that head is recorded on the issue or read from GitHub.", issue.Key, branch, branch)}
}

// branchLeftNotice is the owning architect's notice of a next change's branch left where it
// stands (startBranchAtBase): where its tip is, why Legion did not move it, and that the task of
// the next change that starts the working copy at the branch is told to merge the base forward.
// A start merge that names only its pull request gives no merged head (record.BranchFrom,
// Issue.NextChangeStart), and then the notice says Legion does not know it rather than print an
// empty commit.
func branchLeftNotice(issue string, from record.BranchFrom, result ghbranch.Result) record.Notice {
	branch := workspace.Bookmark(issue)
	why := fmt.Sprintf("Its tip is neither the merged head %s nor a commit that head holds, and does not hold the head %s of %s, so Legion did not move it.",
		from.MergedHead, result.Head, result.Base)
	if from.MergedHead == "" {
		why = fmt.Sprintf("Legion does not know the head of the merge the next change's branch starts from. The tip does not hold the head %s of %s, so Legion did not move it.",
			result.Head, result.Base)
	}
	return record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("Legion left branch %s where it stands, at %s. %s The next change's task that starts the working copy at the branch is told to merge %s into %s.",
			branch, result.Tip, why, result.Base, branch)}
}

// branchRefusedNotice is the owning architect's notice of a branch row GitHub refused for good
// (finishRefused): the branch, whether the row created or moved it, the refusal's kind and the
// row's error, that this write is not retried, and that the issue's roles start without the write
// (for a create, the issue's next branch row — its first phase's start or a re-admission — tries
// the create again, and until one passes a role's first push must create the branch). A person is
// who grants the App what it lacks, so the notice asks the architect to ask one. The row's error
// carries GitHub's answer, which GitHub wrote, bounded as the row kept it
// (storetext.FarSideError), and the notice reaches the architect as text, so the error goes in as
// data, as readError keeps a far side's text in a notice: one quoted string, labelled as the
// write's error, which no line or word of it can leave.
func branchRefusedNotice(refusal record.BranchRefusal) record.Notice {
	branch := workspace.Bookmark(refusal.Issue)
	wrote := fmt.Sprintf("Legion could not create branch %s on GitHub, and this create is not retried.", branch)
	start := "The issue's next branch row — its first phase's start or a re-admission — tries the create again, and until one passes a role's first push must create the branch."
	if refusal.Write == record.BranchWriteMove {
		wrote = fmt.Sprintf("Legion could not move branch %s to the head of its base for the next change of %s, and this move is not retried.",
			branch, refusal.Issue)
		start = "The next change starts on the branch as it stands."
	}
	return record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s The refusal is %s. The error of the write, in quotes, is: %s. %s Ask a person to fix the refusal.",
			wrote, refusal.Kind, strconv.Quote(refusal.Reason), start)}
}

// removeWorkspace removes each task's working copy (workspace.TaskCopies), whichever generation
// made it, then the issue's own and any legacy review clone, after the close has retired every
// claim. The removal belongs to the tree whose linger queued it and to that linger's root
// generation: adoption or re-admission since leaves the workspaces alone. An older row naming no
// tree is fenced by its linger alone against the issue's current tree.
func (r *outbox) removeWorkspace(ctx context.Context, row record.OutboxRow, payload record.WorkspaceRemove) error {
	if r.supervisor == nil {
		return errors.New("workspace removal has no claim supervisor")
	}
	if r.podsProvision() {
		return nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Tree != "" && payload.Tree != issue.Tree {
		r.log.Info("outbox workspace removal of a tree the issue left; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", payload.Tree, "current", issue.Tree, "linger", payload.Linger)
		return nil
	}
	// The removal belongs to the linger it expired, the root generation it names. Once
	// re-admission ends that linger, the tree's new run may already work in the workspace again,
	// even in a later linger of the tree, so a removal still backing off finishes without acting.
	// Past the fence above, the tree the row names is the issue's own.
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root == nil || !root.LingersAt(payload.Linger) {
		r.log.Info("outbox workspace removal of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "linger", payload.Linger)
		return nil
	}
	// The workspace goes only once the close has retired every claim of the issue: a claim whose
	// release the runtime refused still runs there, and one that is re-admitted before its close
	// lands goes on in it. A retired claim's relaunch provisions the workspace again. The claims are
	// every claim of the issue the daemon supervises (claimsOfIssue), a role of the issue's plan's
	// among them.
	for _, machine := range r.claimsOfIssue(row.Issue) {
		if held := machine.Claim(); held.State != supervise.StateRetired {
			return wait.Errorf("workspace removal of %s waits for the tree's close to retire claim %s (%s)", row.Issue, held.Token, held.State)
		}
	}
	repo, err := issue.Repository()
	if err != nil {
		return fmt.Errorf("locate workspace for %s: %w", row.Issue, err)
	}
	working, err := workspace.Location(r.stateDir, repo, row.Issue)
	if err != nil {
		return fmt.Errorf("locate workspace for %s: %w", row.Issue, err)
	}
	// The removal forgets the workspace in the same shared clone a provision adds to: it takes its
	// issue's turn, so it never runs under that issue's provision, then hands workspace.Remove the
	// clone's store lock, the order a provision takes them in. Remove holds the lock for every step
	// on the clone and the rename aside, and lets it go before it deletes the workspace's files, so
	// nothing of another issue's provision waits for that delete.
	issueTurn, releaseIssue := r.provisions.issues.take(working.Dir)
	defer releaseIssue()
	issueTurn.Lock()
	defer issueTurn.Unlock()
	store, releaseStore := r.provisions.stores.take(working.Clone, r.acts.CloneLockAcross)
	defer releaseStore()
	if err := r.acts.RemoveIssue(ctx, working, store, r.removalLines(row.Issue)); err != nil {
		return fmt.Errorf("remove workspace for %s: %w", row.Issue, err)
	}
	// Remove a retired review clone under the same lock as the issue workspace. Such a clone is
	// the daemon's own under either mode, so its removal runs in this process: a daemon of an
	// earlier build made it as its own user, with no pane user, under `reviews`, which no row of
	// the state directory's table hands to the pane user (tmux.StateDirLayout). The pane user
	// writes nothing there, so no pane can have left an entry of its own for this removal to
	// follow. A directory that is not there is nothing to remove.
	review, err := workspace.ReviewLocation(r.stateDir, repo, row.Issue)
	if err != nil {
		return fmt.Errorf("locate the review clone of %s: %w", row.Issue, err)
	}
	if err := workspace.RemoveReviewClone(review); err != nil {
		return fmt.Errorf("remove the review clone of %s: %w", row.Issue, err)
	}
	return nil
}

// removalLines is the logger a removal of key's workspace hands its act (paneActs.Remove): what
// the act logs — under a pane user, its wait for the shared clone's lock, which a pane may hold —
// is a warning, relayed within the bound every act's lines are held to (paneuser.Relay).
func (r *outbox) removalLines(key string) paneuser.Lines {
	return paneuser.Lines{Log: r.log, Level: slog.LevelWarn, Message: "workspace removal: ", Attrs: []any{"issue", key}}
}

// recordedIssue is key's issue as the record holds it, nil when the daemon keeps none: the one
// read every rule and executor of this package asks the record through, so there is one
// transaction shape and one failure message for it.
func (r *outbox) recordedIssue(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read workflow issue %s: %w", key, err)
	}
	return issue, nil
}

// issue is recordedIssue where the caller's work has no meaning without the record: an issue the
// daemon keeps none of is that caller's failure, not an answer.
func (r *outbox) issue(ctx context.Context, key string) (record.Issue, error) {
	issue, err := r.recordedIssue(ctx, key)
	if err != nil {
		return record.Issue{}, err
	}
	if issue == nil {
		return record.Issue{}, fmt.Errorf("workflow issue %s is not recorded", key)
	}
	return *issue, nil
}
