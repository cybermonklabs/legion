package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// readHeaderTimeout bounds how long a client may take to send its request headers; without it a
// slow-header client holds a listener slot for as long as it likes.
const readHeaderTimeout = 10 * time.Second

// stateReadBound is how long the state route gives its whole read — its repeatable-read
// transaction and the statements inside it — before it answers a failure and ends that
// transaction (stateRoute, Options.StateReadBound). Until INFRA-3169 the route's only bound was
// whether its client was still waiting, so a read that never finished held its connection for as
// long as the client held the socket, and 32 of those are the whole pool.
//
// Sixty seconds, because the healthy read is already slow and grows with the project: it measured
// 8.34 s and 4,055,424 bytes on the production deployment on 2026-11-12, so a bound under about
// 30 seconds would cut a legitimate read of the very deployment this fixes, and 60 is seven times
// today's healthy read.
const stateReadBound = 60 * time.Second

// Options are what the routes answer from.
type Options struct {
	// State answers GET /legion/v1/state.
	State StateSource
	// StateTransactions opens the repeatable-read, read-only snapshot the state projection uses:
	// the daemon's store pool, which the daemon's serve sets. A test sets a fake that opens no
	// database transaction. Unset, the state route answers a failure.
	StateTransactions store.TxPool
	// StateReadBound is how long the state route's read may take before it answers a failure and
	// gives its connection back; zero is stateReadBound, which is the value the daemon runs. A
	// test sets a smaller one so it need not wait out a minute.
	StateReadBound time.Duration
	// ConsumerLag reads the lag of the daemon's durable consumers from NATS (the daemon's
	// intake.Consumers.Lag), which the state route reads after its transaction commits and serves as
	// `consumers`. Nil, a daemon with no workflow and so no consumers, serves none.
	ConsumerLag func(ctx context.Context) []intake.ConsumerLag
	// Intake is the replay and the discard of the project's give-ups (intake.GiveUps), which the
	// four give-up routes run. Nil, a daemon with no workflow and so no intake, answers those
	// routes 503.
	Intake GiveUps
	// Supervisor is the claims the claim and operator routes post their requests to.
	Supervisor Supervisor
	// AwaitStream waits, bounded, until the claim's machine has handled every worker-stream event
	// the daemon had read when it was called (the daemon's awaitStream). apply calls it before a
	// fact of an agent's own request where the record names that agent the agent of a run the fact
	// may end, so the record of that step names the model whose answer the stream read ahead of
	// the request. Nil waits for nothing.
	AwaitStream func(ctx context.Context, token claim.Token)
	// StreamPoint reads the notification stream's position (the daemon's streamAt), which the
	// completion route's read of a task's open pull requests reads just before it lists GitHub: the
	// point at which each opened it applies records its pull request
	// (intake.PullRequestOpened.StreamAt). A failed read is a failed read of GitHub. Nil, a test's
	// server, records at no known point.
	StreamPoint func(ctx context.Context) (intake.StreamPoint, error)
	// PodUpdateRounds answers what the daemon's last pod-update sweep decided, which the claim
	// listing carries beside the claims (the daemon's podUpdateRoundsView). Nil answers the zero
	// record, which says the daemon has not swept yet: a deployment that serves the route with no
	// sweep behind it says so rather than read as a sweep that held no issue back.
	PodUpdateRounds func() PodUpdateRounds
	// RequestPodUpdate opens the update round over one issue's pod on the project's controller's
	// request (POST /legion/v1/issues/pod-update; the daemon's requestPodUpdate), through the
	// opening the sweep makes of a drift's round and under the same project limits. It answers the
	// round, a *PodUpdateRefused for a request it refused, or another error for a read that failed.
	// Nil refuses every such request: a deployment with no sweep replaces no pod.
	RequestPodUpdate func(ctx context.Context, issue string) (PodUpdateResponse, error)
	// BootTokens resolves a registration's boot token.
	BootTokens *BootTokens
	// Project and DispatchProject are the two names this one project answers to, and the daemon
	// holds both because a row written under one is invisible to a read with the other. Project is
	// the claim project token (`claim.ProjectToken`): lowercased and alphanumeric, the form every
	// claim token, tree lifecycle and controller record is keyed by. DispatchProject is the
	// project key Dispatch itself files the issues under (config.Config.Project, which Dispatch
	// constrains to `^[A-Z][A-Z0-9]{1,9}$`), and so the key of the issue records and of the
	// blockers mirror the release routes read. The two can never be equal in a deployment, since
	// the token is the lowercase of a key that must start uppercase.
	Project         string
	DispatchProject string
	// OperatorToken is the bearer every operator route compares against; empty admits no one.
	OperatorToken string
	// StateToken is the read-only bearer GET /legion/v1/state, an issue's record and its pod
	// release records (GET /legion/v1/issues/pod-release-records) admit beside the operator's and a
	// registered session's (stateReader): Dispatch's whole read presents it. It opens no other
	// route; empty admits no service reader.
	StateToken string
	// Controller is the project's controller record, which the controller secret route mints,
	// the claim registration route registers a session on, and the grants route authenticates
	// the registered session against.
	Controller ControllerStore
	// Steps are the design-gate steps the deployment gates (config.Gates.Steps), in the order it
	// named them: what register_gate resolves a registration's step against, and what the
	// controller secret route answers `legion controller start`. The empty list gates no step.
	Steps []record.DesignStep
	// Deployment is the roles a step of this deployment names, each with its type, its model and its
	// harness (config.Config.Deployment): Legion's own and each role the deployment defines, and the
	// models the deployment lists. register_plan judges a plan against it. A server given none takes
	// Legion's own (plan.BuiltinRoles).
	Deployment plan.Deployment
	// ControllerRepository is what the daemon reads for the controller of the project's default
	// repository at its default branch: the text of `.legion/roles/controller.md`, front matter
	// included, "" where that repository holds none or the project names no default repository,
	// and the files of the repository's skill directories at the same commit (the daemon's
	// repositoryRoles.controllerRepository, which answers a failed read from the copy it last
	// read). The controller secret route reads it before it mints, and answers it as
	// repositoryRole and repositorySkills. Nil reads none.
	ControllerRepository func(ctx context.Context) (ControllerRepository, error)
	// ControllerSkills are the skill files of ControllerRepository's last read, the read a launch
	// of the daemon's own controller made for its prompt (the daemon's
	// repositoryRoles.controllerSkills), which that controller's registration answers with no
	// read of its own. Nil answers none.
	ControllerSkills func() []RepositorySkillFile
	// ControllerLaunched is the daemon launching the project's controller itself (`controller:
	// daemon`): one controller runs per project, so the controller secret route refuses the operator
	// and a registration registers the controller only from a launch of the controller's claim.
	// Unset (`controller: operator`), only the operator's capability registers it.
	ControllerLaunched bool
	// PluginRelaunchable is supervise.Deps.PluginRelaunchable as the API sees it: whether this
	// daemon can relaunch a stale process onto a plugin at all. False is Kubernetes's degraded
	// mode, where a stale registration is recorded and the process is left running: nothing here
	// refuses it either, since refusing calls with no relaunch under way would stall agents that
	// work today.
	PluginRelaunchable bool
	// NoPluginInstall is supervise.Deps.NoPluginInstall as the API sees it: whether this claim's
	// launch installs no plugin at all, which only the daemon knows, since a role's backend and
	// the runtime it launches into are its own (internal/daemon's noPluginInstall: the plan of the
	// claim's issue decides the backend of a role it defines, Oh My Pi, and `worker_backends` every
	// other role's — a Claude Code role's plugin in a pod is its image's own claude-envoy). Nothing of this
	// daemon relaunches such a claim for its contract and its registration stands, so the routes
	// serve it on the contract it speaks (staleClaim). Nil is a daemon whose every claim a
	// relaunch can carry. ctx is the request's own: under Kubernetes the answer reads the plan of
	// the claim's issue from the daemon's store, and a read that fails is the error, which says
	// nothing of the claim (staleClaim logs it and refuses nothing on it).
	NoPluginInstall func(ctx context.Context, c supervise.Claim) (bool, error)
	// Backend is the harness a role's claim of an issue runs on (the daemon's roleBackends: a role
	// the issue's plan defines runs on Oh My Pi, every other role on what `worker_backends` names
	// against runtime.Backends). A role's harness is the daemon's configuration and the issue's
	// plan, nothing the claim itself records, so the one route that has to know is handed it here:
	// a compaction is an Oh My Pi command, and a Claude Code claim has no Oh My Pi session to
	// compact (compactEffect). Nil answers Oh My Pi for every role, which is what a deployment that
	// configures no `worker_backends` runs.
	Backend func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)
	// CallerPod is the runtime's pod at a request's address: the project's pod that holds addr,
	// with its uid and the issue or the controller whose claims can name it, and false for an
	// address no pod of the project holds (the Sandbox runtime's PodAt). It chooses the shape of
	// the state a caller that states no contract is served, never whether it is served
	// (stateReader): it is how the state knows which claims' plugin asked (contractsFor), and the
	// issue is what a writer with no snapshot of its own reads those claims by (placingClaims). Nil
	// is a runtime that runs no pods, whose every such caller is served the state as this contract
	// writes it.
	CallerPod func(addr netip.Addr) (runtime.CallerPod, bool)
	// Ready reads the daemon's readiness latch, which GET /readyz answers from: false until the
	// daemon has built its runtime, installed its launcher acceptor and begun serving this API,
	// true from that moment on, and never again false of itself (the daemon's servingLatch). It
	// reads no database, no pool and nothing of the daemon's load, so the probe answers while
	// every connection is busy. Nil is a server that is ready: a caller that sets no readiness
	// option is serving by the time anything can ask it.
	Ready func() bool
	// Stopping is done once the daemon's stop begins, before the stop closes the worker stream
	// connections no route holds (RouteDecisions): an operator's request that would change a claim
	// is refused from then on (stopped), and a route whose decision fails logs it at Info
	// (logFailure), since the stop is what cut it short. A route reading on the request's own
	// context reports through logRequestFailure instead, which answers to the request's own ending
	// first and reaches this for every other failure: while the request is live, and once it has
	// ended when the call failed with something that is not that ending. Nil is never.
	Stopping context.Context
	// Drained is done once the daemon's stop has drained the API, or the drain ran out, and ends
	// every decision a route asked of a machine (decision). A decision in flight at the stop's
	// start gets the drain to finish, so an operator's suspension whose process is already exiting
	// is recorded. Nil is never.
	Drained context.Context
	// Decisions is where the routes record the claims whose decisions they are running, for the
	// daemon's stop to read (RouteDecisions). Nil is a set nothing reads.
	Decisions *RouteDecisions
	// Log receives what the routes decide; nil is slog.Default().
	Log *slog.Logger
	// Tokens mints the GitHub App leases credential routes return after redeeming a grant, and
	// answers the owners each App is installed on, which the controller's gh bundle holds one
	// directory per owner of a project repository of (appauth.Source, appauth.ControllerCredential).
	Tokens appauth.Source
	// ProjectRepositories is the repositories of the project's live issue records (daemon's
	// repositories.liveRepositories), the repositories the controller's gh bundle names
	// (appauth.ControllerCredential). Nil names none, which leaves the controller no GitHub owner.
	ProjectRepositories func() []ghrepo.Repository
	// Served is whether both role Apps answered installed on a repository (daemon's
	// repositories.servesRepository), the one question the rename rule asks of a repository: the
	// controller's gh bundle holds a directory for each owner a configured rename moved a served
	// repository away from (appauth.ControllerCredential). Nil serves no repository, which leaves
	// every configured rename unresolved.
	Served               func(ghrepo.Repository) bool
	RepositoryVisibility RepositoryVisibilityReader
	// RepositoryRenames is the deployment's repository equivalence
	// (config.Config.RepositoryRenames): the controller's gh bundle holds one entry for a
	// configured rename's two owners (appauth.ControllerCredential). The zero value configures none.
	RepositoryRenames ghrepo.Renames
	// Serving is the repository GitHub holds a recorded one under now, which every GitHub call
	// this server makes is minted for and addressed to (serving): the daemon's one rule
	// (daemon's repositories.serving, which the Sandbox runtime's own token source is handed
	// too), so the installation answers and the configured renames are read in one place and no
	// caller here writes a second copy of it. Nil serves a recorded repository under its own name,
	// which a test that configures no rename and a daemon with no GitHub Apps both want.
	Serving func(recorded ghrepo.Repository) ghrepo.Repository
	// Releaser releases what the runtime holds for a tree whose operator close reserved and
	// finished its cleanup: the daemon's runtime.
	Releaser store.TreeReleaser
	// Trees is the store's durable tree barrier, which the operator routes open a root's tree
	// through and reserve and finish a closed tree's cleanup through.
	Trees TreeLifecycles
	// Experiments are the project's declared experiments (config.Project.ExperimentsDeclared),
	// of which the operator's spawn draws every tree-unit one for a tree it opens for the first
	// time (drawExperiments). Every project the loader reads declares the memory experiment, at
	// mode off where the file writes no `memory` block, and a draw at mode off records the tree
	// at no variant; the empty list, which draws nothing, is a caller that declared none.
	// ExperimentSource is the random source a `random` mode is drawn with; nil is
	// experiment.CryptoSource, and a test pins it. Now is the clock a draw's instant is read
	// from, and the clock that spaces the state route's warning for a `view` other than exactly
	// one `observed` (otherViewWarnings); nil is time.Now, and a test pins it.
	Experiments      []config.Experiment
	ExperimentSource func(uint64) (uint64, error)
	Now              func() time.Time
	// GitHubAPI is GitHub's REST root, which the daemon's own reads of a pull request and its
	// compares go under; empty, in production, is https://api.github.com, and a
	// test points it at a stand-in.
	GitHubAPI string
	// Grants mints and redeems the daemon-local one-command credential handles.
	Grants *credential.Grants
	// Pool is the daemon's guarded pool: the routes open their transactions on it, and a route
	// that asks it for a second connection while it holds one is refused at that call
	// (poolguard.ErrNestedAcquire), which is why every route's context is marked where the mux is
	// built (NewServer). It also carries this daemon's in-flight own writes, shared by the API,
	// outbox and fact handling.
	Pool     *store.Pool
	Handlers []intake.Handler
	// PrepareRepository readies what the workflow reads in memory of a Dispatch issue's repository
	// before release_children applies its view of a child (the daemon's prepareObserved, handed the
	// child as Dispatch's row of it shows it, intake.ObservedIssue). Nil prepares nothing.
	PrepareRepository func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	// RepositoryUnread says whether a repository is left out for now because GitHub did not answer
	// its read of it, its GitHub App installation read or its default-branch read past GitHub's
	// rate limit (the daemon's repositoryUnread): the daemon recovers the issues on
	// it from Dispatch's listing once GitHub answers. release_children never ends a wave on a todo
	// child it leaves unrecorded for one: it answers the child released and goes on, telling the
	// architect at once when the recovery will not record it (enterTodoChild). Nil leaves none out.
	RepositoryUnread func(resolved string) bool
	// AwaitRecovery leaves a child release_children left unrecorded on an unread repository to that
	// repository's recovery (the daemon's awaitRecovery), which tells the architect of each such
	// child it did not record — the one that owns the child's parent when the record holds that
	// parent in tree, else the tree's — and answers whether it did. False means the daemon no longer
	// holds that repository unread — its recovery stopped waiting on GitHub for it between the
	// route's RepositoryUnread read and this call — so no recovery will come for the child and none
	// will tell its architect: the route must then schedule the child-release retry
	// (scheduleChildReleaseRetry), exactly as for a child on no unread repository, rather than
	// answer it released and wait. Nil leaves none, and holds every child released as before.
	AwaitRecovery func(repo, tree, child, parent string) bool
	// Record is the issue record the routes read and write (record.NewStore()). Nil is defaulted
	// to one: the Postgres implementation is stateless, so a server given none still draws an
	// operator tree's memory group. A route that needs a database as well tests Pool.
	Record   record.Store
	Dispatch dispatch.Client
	// ClaimReady is told of each claim whose agent's ready the claim took, on the session it
	// registered: a launched or relaunched agent once it has booted and can be prompted, or a
	// live one that took its Envoy role back. A boot's ready comes before the role, which its
	// session claims at its first turn (supervise.SaidReady). A ready the claim refuses tells
	// no one. Nil tells no one. It is called before the route answers the agent, so it returns
	// at once.
	ClaimReady func(c supervise.Claim)
	// HandoffCompleted is told of the issue of each phase completion the workflow recorded, and of
	// the task of the issue's plan whose step completed (api's completingTask; "" for an issue with
	// no plan rows), once the fact has committed: the daemon reads that task's pull request from
	// GitHub then, the issue's own for an issue with no plan rows, as the backstop for a webhook
	// that never arrived (the daemon's readIssuePullRequest). A completion the route or the
	// workflow refused, and a production check report, tell no one. Nil tells no one. It is called
	// before the route answers the agent, so it returns at once, and this package reads no GitHub
	// for it.
	HandoffCompleted func(issue, task string)
	// WorkingCopyArg is the working copy, quoted for the shell, that the jj commands of a
	// completion's HANDOFF_NO_PULL_REQUEST remedy name after -R for the implementer of issue's task
	// on branch (workflow.Engine.WorkingCopyArg): the directory the working copy line of that task's
	// text names for a task on a branch of its own, and "$LEGION_WORKSPACE", the issue's working
	// copy, for the issue's own branch. Nil, a server built with no workflow, names
	// "$LEGION_WORKSPACE" for every branch.
	WorkingCopyArg func(issue record.Issue, branch string) string
	// PromptAgents is the sorted names of every task agent the role prompts dispatch
	// (prompts.RoleReferences), which the registration answers so a session's capability report
	// measures the agents its role is told to run (LEGION-663). Nil or empty answers an empty list.
	PromptAgents []string
	// CapabilityReported is told, after a ready the claim took, of the capability report that ready
	// carried, normalised (capabilities.Normalize), with the claim as the ready left it. A ready that
	// carries no report — the controller's — tells no one, and so does a ready the claim refuses.
	// Nil tells no one. It may persist the report before it returns — the daemon's writes the
	// store — on a context that outlives the agent's connection, and the route answers the agent
	// once it has returned.
	CapabilityReported func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	// RoleHoldersChanged is told, before the claim takes a ready that carries no capability report
	// — a boot's ready, or a role-regain's — of the claim as it stands, when it has an issue and is
	// not the controller: for an issue of the daemon's own project, the daemon queues the
	// publication of that issue's role sessions to Dispatch, which reads the set of sessions whose
	// claims hold their roles from the store when it runs. The ready is what sends the claim its
	// first task, so the publication is queued before any task goes. An error refuses the ready
	// with 503: the machine has not taken it, no task goes, and the plugin tries the ready again.
	// Nil queues nothing.
	RoleHoldersChanged func(ctx context.Context, c supervise.Claim) error
	// ReleaseRecords is the store's record of what the idle release has done (store.Store), which
	// the claim route `POST /legion/v1/claims/release-records` serves a pod. Nil answers that route
	// 500 and changes nothing else.
	ReleaseRecords ReleaseRecordStore
	// ClaimActivity records what a claim's session reports it is doing (store.Store), which the
	// claim route `POST /legion/v1/claims/activity` writes. Nil answers that route 500 and
	// changes nothing else.
	ClaimActivity ClaimActivityStore
	// GateRegistrationRead is told of each register_gate call once every Dispatch read it makes
	// is made and before its fact is applied: the issue it registers, on the route's own context
	// and goroutine, so the registration waits for it to return. It is a test's seam alone, to act
	// on Dispatch between a registration's reads and its commit; nil, the daemon's, tells no one.
	GateRegistrationRead func(ctx context.Context, issue string)
	// AfterSignOffStatusWrite is told of each sign_off once its status write in Dispatch has
	// landed and before its fact is applied: the issue it signs off, on the route's own context and
	// goroutine, so the sign-off waits for it to return, and holding the issue's lock
	// (Options.IssueLocks), so a second sign_off or close_root of the issue and each of its status
	// rows on this daemon wait for it too. It is a test's seam alone, to act on Dispatch and on
	// another daemon while Dispatch shows the issue accepted and this daemon does not record it so
	// yet; nil, the daemon's, tells no one.
	AfterSignOffStatusWrite func(ctx context.Context, issue string)
	// AcceptanceRetryWait is how long sign_off and close_root wait before they send their keyed
	// Dispatch write again under the same key, while Dispatch's answer settles nothing
	// (dispatch.Unsettled): a key still in flight, whose 409 asks for a second, an outage or a lost
	// answer. Zero is a second, the daemon's; a test sets less.
	AcceptanceRetryWait time.Duration
	// Acceptance judges sign_off and close_root as the workflow records the issue (workflow.Engine),
	// in a read-only transaction before either route writes its status in Dispatch, so a sign-off
	// or a close the workflow refuses writes nothing there. Nil, a server built with no workflow,
	// judges nothing before the write, and the fact's own handlers decide.
	Acceptance AcceptanceJudge
	// Completions is the workflow core's runner, which decides what a phase worker's completion
	// advances (workflowcore.Completion): the completion route applies the completion through it
	// ahead of Handlers. Nil, a server built with no workflow, applies the completion through
	// Handlers alone.
	Completions workflowcore.CompletionRunner
	// IssueLocks is the daemon's one coordination of the writers of an issue's Dispatch status
	// (issuelock.Locks), which the outbox's status rows and the status repair share: sign_off and
	// close_root hold their issue's lock from their read of Dispatch until their fact commits and
	// any write back is made (acceptStatus). Nil, a test's server, takes a set of its own, which
	// serializes this server's acceptances alone.
	IssueLocks *issuelock.Locks
	// StatusWriteRead is told of each status write a route makes for its caller (set_status,
	// release_children, rerun_child: setDispatchStatus) once the route holds the reading it writes
	// at and before the write goes to Dispatch: the route's name and the issue, on the route's own
	// context and goroutine, so the write waits for it to return. set_status's reading is the
	// request's own expectedSequence; each architect route's is its own read of the issue in the
	// request. It is a test's seam alone, to act on Dispatch between a route's reading and its
	// write; nil, the daemon's, tells no one.
	StatusWriteRead func(ctx context.Context, route, issue string)
	// Pause is the project's pause service (internal/pause's Service), which the four pause and
	// resume routes act through and whose flag the claim routes read to refuse a turn while the
	// project is paused (refusedWhilePaused). Nil is a daemon with no workflow, which has no pause:
	// it answers every pause and resume PAUSE_UNAVAILABLE and refuses no turn for one.
	Pause PauseService
	// P0BoundConfigured is legion.yaml's P0 bound (config.Config.AdmissionP0Bound), nil where the
	// file gives none: the bound in force while no value set while the daemon runs stands, which
	// the P0 bound routes answer beside the bound they leave in force (p0_bound.go).
	P0BoundConfigured *int
	// PodReleases is the store's record of a person's confirmation that the workspace of an issue
	// pod no path can read may go (store.Store), which the two confirmation routes record through,
	// in a transaction on Pool that also reads the issue's records (pod_release.go). Nil, or no
	// Pool, answers both routes 503 POD_RELEASE_UNAVAILABLE.
	PodReleases PodReleaseConfirmer
	// IssuePods is the runtime's read of which pod an issue's Sandbox holds now
	// (runtime.IssuePodReader), which the confirmation routes hold the requested pod to before
	// anything is recorded: a confirmation is for the issue's pod as it stands. Nil is a runtime that
	// runs no issue pods, which refuses every confirmation POD_UID_MISMATCH.
	IssuePods runtime.IssuePodReader
}

// TreeLifecycles is the store's durable tree barrier (store.Store) as the operator routes use it:
// an operator root opens its tree's lifecycle before its claim is stored, and the tree's close
// reserves the tree's cleanup, then finishes it once every claim of the tree has retired. The
// open's created runs in the open's own transaction where it created the tree's row, and is where
// the tree's experiments are drawn (store.Store.OpenOperatorTreeLifecycle).
type TreeLifecycles interface {
	OpenOperatorTreeLifecycle(ctx context.Context, project, tree string,
		created func(ctx context.Context, tx pgx.Tx) error) (treelifecycle.Lifecycle, error)
	ReserveOperatorTreeCleanup(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error)
	CleanupReservedTree(ctx context.Context, project, tree string, epoch uint64, releaser store.TreeReleaser) error
}

// ReleaseRecordStore is the store's idle-release records (store.Store) as the claim route reads
// them: every release, resume and hold of the project recorded at or after a time.
type ReleaseRecordStore interface {
	PodReleaseRecords(ctx context.Context, project string, since time.Time) (store.PodReleaseRecords, error)
}

// ClaimActivityStore is the store's write of a session's activity report (store.Store) as the
// claim route makes it: the report lives on the claim's row and nowhere in the claim's machine,
// so the route reaches it here rather than through the daemon's pool. It writes only onto the
// launch generation names and answers whether the store holds the claim at that launch at all;
// a report older than the one recorded is dropped and still answers true.
type ClaimActivityStore interface {
	PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error)
}

// AcceptanceJudge is the workflow's judgement of the two acts that accept or close an issue
// (workflow.Engine's SignOffRefusal and CloseRootRefusal), each read in the transaction it is
// handed and never written: the refusal the act's fact meets as the daemon records the issue now,
// nil where it is taken, the fences of the architect's request (its claim, generation and run)
// among it. SignOffRefusal also says whether the sign-off accepts the issue: only such a sign-off
// writes retro in Dispatch ahead of its fact.
type AcceptanceJudge interface {
	SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (refusal *intake.Refusal, accepts bool, err error)
	CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error)
}

type server struct {
	state             StateSource
	stateTransactions store.TxPool
	// stateBound is Options.StateReadBound, resolved: stateReadBound where the caller set none.
	stateBound  time.Duration
	consumerLag func(ctx context.Context) []intake.ConsumerLag
	giveUps     GiveUps
	callerPod   func(addr netip.Addr) (runtime.CallerPod, bool)
	supervisor  Supervisor
	// awaitStream is Options.AwaitStream (apply).
	awaitStream func(ctx context.Context, token claim.Token)
	// streamPoint is Options.StreamPoint (implementationPullRequest).
	streamPoint func(ctx context.Context) (intake.StreamPoint, error)
	// podUpdateRounds is Options.PodUpdateRounds.
	podUpdateRounds func() PodUpdateRounds
	// requestPodUpdate is Options.RequestPodUpdate.
	requestPodUpdate func(ctx context.Context, issue string) (PodUpdateResponse, error)
	bootTokens       *BootTokens
	// project and dispatchProject are Options.Project and Options.DispatchProject.
	project         string
	dispatchProject string
	operatorSet     bool
	operatorHash    [sha256.Size]byte
	// stateTokenSet and stateTokenHash are Options.StateToken's, as the operator's are.
	stateTokenSet  bool
	stateTokenHash [sha256.Size]byte
	controller     ControllerStore
	// steps is Options.Steps, resolved: the deployment's design-gate steps, nil never.
	steps []record.DesignStep
	// deployment is Options.Deployment, resolved: Legion's own roles where none was given.
	deployment plan.Deployment
	// roleCatalogue is the claim-role catalogue of deployment (pods.ClaimRolesOf), which every
	// request and both recovery effects carry, so a read reserves the same role names whoever calls.
	roleCatalogue []claim.Role
	// controllerRepository is Options.ControllerRepository, controllerSkills Options.ControllerSkills.
	controllerRepository func(ctx context.Context) (ControllerRepository, error)
	controllerSkills     func() []RepositorySkillFile
	// controllerLaunched is Options.ControllerLaunched.
	controllerLaunched bool
	// pluginRelaunchable is Options.PluginRelaunchable, noPluginInstall Options.NoPluginInstall.
	pluginRelaunchable bool
	noPluginInstall    func(ctx context.Context, c supervise.Claim) (bool, error)
	// backend is Options.Backend: the harness a claim of one role on one issue runs on.
	backend func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)
	// controllerMu orders a capability mint against a registration and a controller grant, so a
	// grant the replaced registration authorised is never recorded after the mint revoked them.
	controllerMu sync.Mutex
	tokens       appauth.Source
	// projectRepositories is Options.ProjectRepositories.
	projectRepositories func() []ghrepo.Repository
	// served is Options.Served, never nil here: NewServer serves no repository where the caller
	// hands none.
	served func(ghrepo.Repository) bool
	// renames is the deployment's repository equivalence (Options.RepositoryRenames): the rule
	// that says which owner's installation holds a repository recorded under the name a transfer
	// moved it away from, which the controller's gh bundle reads (appauth.ControllerCredential).
	// The zero value configures none.
	renames ghrepo.Renames
	// serving is Options.Serving, the daemon's one rule for the repository GitHub holds a
	// recorded one under now, never nil here: NewServer serves a recorded repository under its
	// own name where the caller hands none.
	serving                  func(recorded ghrepo.Repository) ghrepo.Repository
	repositoryVisibilityRead RepositoryVisibilityReader
	githubAPI                string
	grants                   *credential.Grants
	releaser                 store.TreeReleaser
	trees                    TreeLifecycles
	// experiments, source and now are Options.Experiments, Options.ExperimentSource and
	// Options.Now: what the spawn's own draw for a tree it opens for the first time reads
	// (drawExperiments).
	experiments []config.Experiment
	source      func(uint64) (uint64, error)
	now         func() time.Time
	pool        *store.Pool
	handlers    []intake.Handler
	prepare     func(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error)
	unread      func(resolved string) bool
	await       func(repo, tree, child, parent string) bool
	records     record.Store
	dispatch    dispatch.Client
	claimReady  func(c supervise.Claim)
	// handoffCompleted is Options.HandoffCompleted.
	handoffCompleted func(issue, task string)
	// workingCopyArg is Options.WorkingCopyArg, never nil here: NewServer names
	// "$LEGION_WORKSPACE" for every branch where the caller hands none.
	workingCopyArg func(issue record.Issue, branch string) string
	// promptAgents and capabilityReported are Options.PromptAgents and Options.CapabilityReported,
	// releaseRecordStore Options.ReleaseRecords and claimActivity Options.ClaimActivity.
	promptAgents       []string
	capabilityReported func(ctx context.Context, c supervise.Claim, report capabilities.Report)
	// roleHoldersChanged is Options.RoleHoldersChanged.
	roleHoldersChanged func(ctx context.Context, c supervise.Claim) error
	releaseRecordStore ReleaseRecordStore
	claimActivity      ClaimActivityStore
	// gateRead is Options.GateRegistrationRead, statusWriteRead Options.StatusWriteRead, and
	// signOffWritten Options.AfterSignOffStatusWrite.
	gateRead        func(ctx context.Context, issue string)
	signOffWritten  func(ctx context.Context, issue string)
	statusWriteRead func(ctx context.Context, route, issue string)
	// acceptanceRetryWait is Options.AcceptanceRetryWait, a second where it is zero.
	acceptanceRetryWait time.Duration
	// acceptance is Options.Acceptance, nil for a server built with no workflow.
	acceptance AcceptanceJudge
	// completions is Options.Completions, nil for a server built with no workflow.
	completions workflowcore.CompletionRunner
	// issueLocks is Options.IssueLocks, or a set of the server's own where none was given.
	issueLocks *issuelock.Locks
	// reviewSubmissions serializes all submissions to one repository and pull request. Requests
	// with different keys must not race while identifying a lost create.
	reviewSubmissions issuelock.Locks
	// pause is Options.Pause, nil for a daemon with no workflow.
	pause PauseService
	// p0BoundConfigured is Options.P0BoundConfigured.
	p0BoundConfigured *int
	// podReleases and issuePods are Options.PodReleases and Options.IssuePods.
	podReleases PodReleaseConfirmer
	issuePods   runtime.IssuePodReader
	// readiness is Options.Ready: the daemon's readiness latch, which /readyz answers from. nil is
	// a server that is ready, since a caller that sets no latch is serving already.
	readiness func() bool
	// stopping and drained are Options.Stopping and Options.Drained, decisions Options.Decisions.
	stopping  context.Context
	drained   context.Context
	decisions *RouteDecisions
	log       *slog.Logger
	// otherViews spaces the warning for a state request whose `view` is other than exactly one
	// `observed` (otherViewWarnings).
	otherViews otherViewWarnings
	// beforeForgetSessionHandle is a seam a test runs code in just before a forget's decision of
	// the machine — the concurrency regression tests post a suspension there — on the operator's
	// forget-session route (after its preflight) and in the fresh session's forget
	// (forgetRecordedSession, after the suspension it ran). Nil outside those tests.
	beforeForgetSessionHandle func()
	// beforeFreshSessionResume pauses a fresh session after its forget dropped the recorded
	// session and before its resume, in the regression test of a suspension above the caller
	// that takes the agent over in that window (freshSessionEffect, sessionLeftBehind).
	beforeFreshSessionResume func()
}

// NewServer builds the daemon's HTTP server on bind:port, the configured address: every interface
// only when bind is 0.0.0.0 or ::, as a daemon that runs as a pod binds. The caller owns its
// lifecycle (ListenAndServe, Shutdown).
//
// Three audiences, three kinds of route: the state, which the operator, a registered session and
// Dispatch's read-only bearer read (stateReader); the claim lifecycle an agent's plugin drives
// (register, ready, exit), authenticated by its pane's boot token and then by the secret its
// registration was issued; and the operator's spawn surface, authenticated by the operator bearer.
func NewServer(bind string, port int, opts Options) *http.Server {
	s := newServer(opts)
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.pattern, route.handler)
	}
	handler := trackTransactions(noteRequesters(mux))
	// Served requests derive from base, so the handler finds the catalogue already there and keeps
	// the request as it is; a caller of Handler.ServeHTTP with a context of its own still gets it.
	roles := s.roleCatalogue
	base := pods.WithClaimRoles(context.Background(), roles)
	return &http.Server{
		Addr:        net.JoinHostPort(bind, strconv.Itoa(port)),
		BaseContext: func(net.Listener) context.Context { return base },
		Handler: statingContract{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ctx := pods.WithClaimRoles(r.Context(), roles); ctx != r.Context() {
				r = r.WithContext(ctx)
			}
			handler.ServeHTTP(w, r)
		})},
		ReadHeaderTimeout: readHeaderTimeout,
	}
}

func newServer(opts Options) *server {
	serving := opts.Serving
	if serving == nil {
		serving = func(recorded ghrepo.Repository) ghrepo.Repository { return recorded }
	}
	if opts.Deployment.Roles == nil {
		opts.Deployment.Roles = plan.BuiltinRoles()
	}
	roles := pods.ClaimRolesOf(opts.Deployment)
	served := opts.Served
	if served == nil {
		served = func(ghrepo.Repository) bool { return false }
	}
	workingCopyArg := opts.WorkingCopyArg
	if workingCopyArg == nil {
		workingCopyArg = func(record.Issue, string) string { return `"$LEGION_WORKSPACE"` }
	}
	s := &server{
		state:                    opts.State,
		stateTransactions:        opts.StateTransactions,
		stateBound:               opts.StateReadBound,
		consumerLag:              opts.ConsumerLag,
		giveUps:                  opts.Intake,
		callerPod:                opts.CallerPod,
		supervisor:               opts.Supervisor,
		awaitStream:              opts.AwaitStream,
		streamPoint:              opts.StreamPoint,
		podUpdateRounds:          opts.PodUpdateRounds,
		requestPodUpdate:         opts.RequestPodUpdate,
		bootTokens:               opts.BootTokens,
		project:                  opts.Project,
		dispatchProject:          opts.DispatchProject,
		controller:               opts.Controller,
		steps:                    opts.Steps,
		deployment:               opts.Deployment,
		roleCatalogue:            roles,
		controllerRepository:     opts.ControllerRepository,
		controllerSkills:         opts.ControllerSkills,
		controllerLaunched:       opts.ControllerLaunched,
		pluginRelaunchable:       opts.PluginRelaunchable,
		noPluginInstall:          opts.NoPluginInstall,
		backend:                  opts.Backend,
		tokens:                   opts.Tokens,
		projectRepositories:      opts.ProjectRepositories,
		served:                   served,
		renames:                  opts.RepositoryRenames,
		serving:                  serving,
		repositoryVisibilityRead: opts.RepositoryVisibility,
		githubAPI:                opts.GitHubAPI,
		releaser:                 opts.Releaser,
		trees:                    opts.Trees,
		experiments:              opts.Experiments,
		source:                   opts.ExperimentSource,
		now:                      opts.Now,
		grants:                   opts.Grants,
		pool:                     opts.Pool,
		handlers:                 opts.Handlers,
		prepare:                  opts.PrepareRepository,
		unread:                   opts.RepositoryUnread,
		await:                    opts.AwaitRecovery,
		records:                  opts.Record,
		dispatch:                 opts.Dispatch,
		claimReady:               opts.ClaimReady,
		handoffCompleted:         opts.HandoffCompleted,
		workingCopyArg:           workingCopyArg,
		promptAgents:             opts.PromptAgents,
		capabilityReported:       opts.CapabilityReported,
		roleHoldersChanged:       opts.RoleHoldersChanged,
		releaseRecordStore:       opts.ReleaseRecords,
		claimActivity:            opts.ClaimActivity,
		gateRead:                 opts.GateRegistrationRead,
		signOffWritten:           opts.AfterSignOffStatusWrite,
		statusWriteRead:          opts.StatusWriteRead,
		acceptanceRetryWait:      cmp.Or(opts.AcceptanceRetryWait, time.Second),
		acceptance:               opts.Acceptance,
		completions:              opts.Completions,
		issueLocks:               cmp.Or(opts.IssueLocks, &issuelock.Locks{}),
		pause:                    opts.Pause,
		p0BoundConfigured:        opts.P0BoundConfigured,
		podReleases:              opts.PodReleases,
		issuePods:                opts.IssuePods,
		readiness:                opts.Ready,
		log:                      opts.Log,
		stopping:                 opts.Stopping,
		drained:                  opts.Drained,
		decisions:                opts.Decisions,
	}
	if opts.OperatorToken != "" {
		s.operatorSet, s.operatorHash = true, sha256.Sum256([]byte(opts.OperatorToken))
	}
	if opts.StateToken != "" {
		s.stateTokenSet, s.stateTokenHash = true, sha256.Sum256([]byte(opts.StateToken))
	}
	if s.stateBound == 0 {
		s.stateBound = stateReadBound
	}
	if s.source == nil {
		s.source = experiment.CryptoSource
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.records == nil {
		s.records = record.NewStore()
	}
	if s.grants == nil {
		s.grants = credential.New(nil)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.stopping == nil {
		s.stopping = context.Background()
	}
	s.stopping = pods.WithClaimRoles(s.stopping, roles)
	if s.drained == nil {
		s.drained = context.Background()
	}
	s.drained = pods.WithClaimRoles(s.drained, roles)
	if s.decisions == nil {
		s.decisions = NewRouteDecisions()
	}

	return s
}

// daemonContractHeader is the response header this daemon states its own contract in
// (DaemonAPIVersion), so a caller reads the number the body it just received was written at
// rather than inferring it from the body's keys.
const daemonContractHeader = "Legion-Daemon-Contract"

// statingContract is the one handler every request of this daemon passes through: it states the
// daemon's contract and hands the request on to handler, the handler NewServer wraps. It is a
// handler around the whole mux and not a line in a writer, because the header rides on every
// answer — the catch-all's 404 and `GET /healthz` as much as a `/legion/v1` route, a refusal as
// much as a success, and the four routes that answer 204 with no body at all, which write no body
// for a writer to add it to.
//
// It is a type of its own rather than a closure so that a test can read the server's Handler and
// see that the mux is wrapped, which is what makes a route that misses the header impossible.
type statingContract struct {
	handler http.Handler
}

func (s statingContract) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(daemonContractHeader, strconv.Itoa(DaemonAPIVersion()))
	s.handler.ServeHTTP(w, r)
}

// route is one route the API serves: the pattern http.ServeMux matches a request against, and the
// handler that answers it.
type route struct {
	pattern string
	handler http.HandlerFunc
}

// routes is every route the API serves, the one table NewServer registers.
func (s *server) routes() []route {
	return []route{
		{"GET /legion/v1/state", s.stateReader(s.stateRoute)},
		{"GET /legion/v1/issues/{key}/record", s.stateReader(s.issueRecordRoute)},
		{"GET /healthz", s.healthRoute},
		{"GET /readyz", s.readyz},

		{"POST /legion/v1/claims/register", s.register},
		{"POST /legion/v1/claims/ready", s.ready},
		{"POST /legion/v1/claims/ready-for-update", s.readyForUpdate},
		{"POST /legion/v1/claims/exit", s.exit},
		{"POST /legion/v1/claims/turn-outcome", s.turnOutcome},
		{"POST /legion/v1/claims/activity", s.activity},
		{"POST /legion/v1/claims/owed", s.claimOwed},
		{"POST /legion/v1/claims/wait", s.wait},
		{"POST /legion/v1/claims/wait-news", s.waitNews},
		{"POST /legion/v1/claims/release-records", s.releaseRecords},
		{"POST /legion/v1/repositories/visibility", s.repositoryVisibility},
		{"POST /legion/v1/grants", s.grant},
		{"POST /legion/v1/controller/secret", s.controllerSecret},
		{"POST /legion/v1/controller/github-credential", s.controllerGitHubCredential},
		{"POST /legion/v1/controller/notice", s.controllerNoticeRead},
		{"POST /legion/v1/handoff/complete", s.handoffComplete},
		{"POST /legion/v1/reviews/submit", s.submitReview},
		{"POST /legion/v1/issues/status", s.issueStatus},
		{"POST /legion/v1/issues/pod-update", s.issuePodUpdate},
		{"POST /legion/v1/claims/fresh-session", s.claimFreshSession},
		{"POST /legion/v1/claims/compact", s.claimCompact},
		{"POST /legion/v1/agents/stop", s.stopAgent},
		{"POST /legion/v1/agents/retry", s.retryAgent},
		{"POST /legion/v1/agents/suspend", s.suspendAgent},
		{"POST /legion/v1/agents/resume", s.resumeAgent},
		{"POST /legion/v1/gates/register", s.gateRegister},
		{"POST /legion/v1/plans/register", s.registerPlan},
		{"POST /legion/v1/tasks/stop", s.stopTask},
		{"POST /legion/v1/waves/release", s.waveRelease},
		{"POST /legion/v1/phase/backward", s.phaseBackward},
		{"POST /legion/v1/phase/retry", s.phaseRetry},
		{"POST /legion/v1/escalations", s.escalate},
		{"POST /legion/v1/stall/stopped", s.stallStopped},
		{"POST /legion/v1/signoff", s.signOff},
		{"POST /legion/v1/roots/close", s.closeRoot},
		{"POST /legion/v1/defects/report", s.reportDefect},
		{"POST /legion/v1/defects/withdraw", s.withdrawDefect},
		{"POST /legion/v1/children/park", s.removedChildRoute},
		{"POST /legion/v1/children/rerun", s.rerunChild},
		{"POST /legion/v1/reviews/assign", s.reviewAssign},
		{"POST /legion/v1/intake/replay", s.intakeReplay},
		{"POST /legion/v1/intake/discard", s.intakeDiscard},
		{"POST /legion/v1/project/pause", s.projectPause},
		{"POST /legion/v1/project/resume", s.projectResume},
		{"POST /legion/v1/project/p0-bound", s.projectP0Bound},
		{"POST /legion/v1/project/p0-bound/clear", s.projectP0BoundClear},
		{"POST /legion/v1/issues/pod-release-confirmation", s.issuePodReleaseConfirmation},
		{"GET /legion/v1/issues/pod-release-records", s.stateReader(s.podReleaseRecords)},

		{"POST /legion/v1/operator/claims", s.operator(s.spawn)},
		{"GET /legion/v1/operator/claims", s.operator(s.list)},
		{"POST /legion/v1/operator/claims/{token}/deliver", s.operator(s.claimRequest("deliver", s.deliverEvent, s.startedStatus))},
		{"POST /legion/v1/operator/claims/{token}/suspend", s.operator(s.claimRequest("suspend", suspendEvent, s.answeredStatus))},
		{"POST /legion/v1/operator/claims/{token}/resume", s.operator(s.claimRequest("resume", s.resumeEvent, s.startedStatus))},
		{"POST /legion/v1/operator/claims/{token}/stop", s.operator(s.claimRequest("stop", stopEvent, s.answeredStatus))},
		{"POST /legion/v1/operator/claims/{token}/retry", s.operator(s.retryClaim)},
		{"POST /legion/v1/operator/claims/{token}/compact", s.operator(s.compactClaim)},
		{"POST /legion/v1/operator/claims/{token}/forget-session", s.operator(s.forgetSession)},
		{"POST /legion/v1/operator/claims/{token}/release-names", s.operator(s.releaseNames)},
		{"POST /legion/v1/operator/claims/{token}/close", s.operator(s.closeTree)},
		{"POST /legion/v1/operator/intake/replay", s.operator(s.operatorIntakeReplay)},
		{"POST /legion/v1/operator/intake/discard", s.operator(s.operatorIntakeDiscard)},
		{"POST /legion/v1/operator/project/pause", s.operator(s.operatorProjectPause)},
		{"POST /legion/v1/operator/project/resume", s.operator(s.operatorProjectResume)},
		{"POST /legion/v1/operator/project/p0-bound", s.operator(s.operatorProjectP0Bound)},
		{"POST /legion/v1/operator/project/p0-bound/clear", s.operator(s.operatorProjectP0BoundClear)},
		{"POST /legion/v1/operator/issues/pod-release-confirmation", s.operator(s.operatorIssuePodReleaseConfirmation)},
		{"GET /legion/v1/operator/issues/pod-release-records", s.operator(s.podReleaseRecords)},

		// The catch-all answers every unrouted request, including a known path asked for with the
		// wrong method: "no route" is the whole story the plugin, the operator's CLI, or a proof
		// script needs.
		{"/", s.noRoute},
	}
}

// noRoute is the catch-all's answer, the daemon's refusal shape like every other refusal.
func (s *server) noRoute(w http.ResponseWriter, r *http.Request) {
	s.refuse(w, r, http.StatusNotFound, "no route")
}

// trackTransactions marks every request's context for the daemon's pool, in this one place
// because every route is a caller of it: a route that asks the pool for a second connection
// while it holds one — the state route's projection reading past its own transaction, say — is
// refused at that call (poolguard.ErrNestedAcquire) instead of waiting for a connection only its own
// transaction can give back. A request handled on a goroutine of its own, outliving the request
// or running beside it, takes a mark of its own (pg.Worker) rather than this one.
func trackTransactions(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(pg.Track(r.Context(), pg.ClassAPI)))
	})
}

// readyz answers the kubelet's readiness probe, which carries no token, from the daemon's
// readiness latch alone (Options.Ready): 503 `stopping` from the moment the daemon's stop begins
// (Options.Stopping), to a request on a connection the server still holds through its drain (a new
// connection gets no answer at all, since the drain closes the listener, which a probe reads as a
// failure too); 503 `starting` while the daemon has not reached serving, naming what it waits for,
// which only a request reaching the instant between the server starting and the latch being set
// sees, since the server serves nothing before that; and 200 once it has. The stop is read first,
// because a stop that begins before the daemon ever served is draining and not starting.
// It reads no database, no pool and nothing of the daemon's load, so it answers while every
// connection of the pool is busy. No plugin reads its body, so the body is written as one no
// contract shapes (writeUnparsedAnswer), which reads no claims either.
//
// It is a readiness probe and never a liveness probe. The daemon's Kubernetes Service carries
// this API's port and the worker stream's port under one selector, so a probe that failed while
// the daemon was busy would take the worker stream out of the Service while every pod's launcher
// was dialling it, and the deployment runs one replica under the Recreate strategy, so no second
// pod answers in its place.
func (s *server) readyz(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.stopping.Err() != nil:
		s.writeUnparsedAnswer(w, r, http.StatusServiceUnavailable, map[string]string{"status": "stopping"})
	case s.readiness != nil && !s.readiness():
		s.writeUnparsedAnswer(w, r, http.StatusServiceUnavailable,
			map[string]string{"status": "starting", "waitingFor": "the daemon to serve"})
	default:
		s.writeUnparsedAnswer(w, r, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// decision is the context a route runs a decision of token's claim on. It outlives the request,
// so a caller that hangs up mid-request does not leave a registration or a stop half done, and it
// ends once the daemon's stop has drained the API (Options.Drained). Until the caller calls the
// returned function, which it does once the decision is made, the claim is recorded as decided by
// a route (RouteDecisions). A route that decides other claims too records each of them (begin).
func (s *server) decision(r *http.Request, token claim.Token) (context.Context, context.CancelFunc) {
	return s.decisionContext(r.Context(), token)
}

func (s *server) decisionContext(parent context.Context, token claim.Token) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(s.drained, cancel)
	ended := s.decisions.begin([]claim.Token{token})
	return ctx, func() {
		ended()
		stop()
		cancel()
	}
}

// RouteDecisions is the claims whose decisions an API route is running now (server.decision).
// The daemon's stop keeps the worker stream connections of these claims open through the API's
// drain and closes every other one: a route's suspension or stop sends its process the shutdown
// frame over that connection.
type RouteDecisions struct {
	mu     sync.Mutex
	claims map[claim.Token]int
}

// NewRouteDecisions is a set no route has recorded a claim in yet.
func NewRouteDecisions() *RouteDecisions {
	return &RouteDecisions{claims: map[claim.Token]int{}}
}

// Holds is whether a route is running a decision of token's claim now.
func (d *RouteDecisions) Holds(token claim.Token) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.claims[token] > 0
}

// begin records tokens as decided by a route until the returned function runs.
func (d *RouteDecisions) begin(tokens []claim.Token) func() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, token := range tokens {
		d.claims[token]++
	}
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, token := range tokens {
			if d.claims[token]--; d.claims[token] == 0 {
				delete(d.claims, token)
			}
		}
	}
}

// logFailure logs a route's failure at Error, or at Info once the daemon's stop has begun
// (Options.Stopping): the stop is what cut it short, and the next boot takes the claim up.
func (s *server) logFailure(msg string, args ...any) {
	if s.stopping.Err() != nil {
		s.log.Info(msg, args...)
		return
	}
	s.log.Error(msg, args...)
}

// logRequestFailure logs the failure of a call a route made on the request's own context: at Error
// while the request is live, and at Warn once the request's own context has ended and the call
// failed with that very error. Warn, because the daemon cannot tell a client that merely went away
// from its own sickness arriving as that same cancellation - a full connection pool, a hung
// connect and a held fact lock all reach a route as the request's context ending - so the line is
// not an error for an operator to act on, and not something to hide at the quietest level either:
// Warn leaves it where a reader can filter it on their own terms. The daemon's own stop is the
// other way such a call is cut short, and logFailure owns that branch.
func (s *server) logRequestFailure(r *http.Request, err error, msg string, args ...any) {
	s.logContextFailure(r.Context(), err, msg, args...)
}

func (s *server) logContextFailure(ctx context.Context, err error, msg string, args ...any) {
	args = append(args, "error", err)
	// The request's own error, not any context error: an inner deadline that passes as the client
	// hangs up is the daemon's own, and stays an error however the request itself ended.
	if ended := ctx.Err(); ended != nil && errors.Is(err, ended) {
		s.log.Warn(msg, args...)
		return
	}
	s.logFailure(msg, args...)
}

// stopped answers 503 and reports true once the daemon's stop has begun (Options.Stopping): an
// operator's request that would change a claim is refused then, rather than decided without the
// claim's worker stream connection, which the stop closes for every claim no route holds. The
// caller asks only after it has recorded its claims (decision, RouteDecisions.begin), so a request
// recorded too late for the stop to keep its connections always finds the stop begun; closeTree's
// second record, after the root's close, is the one exception, and says why. A request reaches
// this once the stop has begun only if the server accepted it before the stop began, or while the
// halt waits on the supervisor's lock before the daemon's serve shuts the server down, which closes
// its listener.
func (s *server) stopped(w http.ResponseWriter, r *http.Request, request string) bool {
	refusal := s.stopRefusal(request)
	if refusal == "" {
		return false
	}
	s.refuse(w, r, http.StatusServiceUnavailable, refusal)
	return true
}

// stopRefusal is that refusal's sentence, and empty while the daemon runs. stopped writes it as its
// own 503 answer, and every other caller hands it back up, where it is answered as a 503 as well
// (the callers of startUnderWayContext, and the recovery effects' Refusal: compactEffect,
// suspendFreshEffect, retryStartEffect), except where a fresh session has already changed the
// claim: one that left the claim's session behind names it in its 200's note
// (startRefusedAfterForget), and one that started the claim names it as why nothing restarted the
// claim's phase (restartWorkedPhase). The log line is written here, so a request refused by the
// stop is logged once whichever caller gives it.
func (s *server) stopRefusal(request string) string {
	if s.stopping.Err() == nil {
		return ""
	}
	s.log.Info("api: refused an operator request: the daemon is stopping", "request", request)
	return request + " refused: the daemon is stopping; ask again once it is back"
}

// refusedWhilePaused refuses request for c's agent, answering PROJECT_PAUSED, while the project is
// paused and c is not the controller's claim (decision 20): a turn a paused project's role would
// start — a resume or a retry the controller asks for, the operator's resume, retry, spawn or
// delivery — waits for the resume, and nothing of the claim changes. The compaction and the fresh
// session meet the same refusal in the recovery effects (compactEffect, freshSessionEffect, through
// pauseRefusal). The pause flag decides (pause.Service.Paused), as it decides every launch the
// machines hold; the refusal names the standing pause when the store's read finds it. A stop, a
// suspension, an issue's status and the daemon's own status are not turns, and no caller of this
// asks of them. A claim of another project's issue, which the operator's spawn makes under the
// daemon's own project token, is refused as every other claim is, its spawn included: the daemon
// runs it.
func (s *server) refusedWhilePaused(w http.ResponseWriter, r *http.Request, request string, c supervise.Claim) bool {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return false
	}
	return s.refusedForPause(w, r, request, string(c.Token), "a paused project starts no turn of a role but the controller's", "claim", c.Token)
}

// refusedForPause answers request with 409 PROJECT_PAUSED while the project is paused, why
// saying what of the request the pause holds, and reports whether it answered. It writes that
// refusal for refusedWhilePaused's claims and for the controller's request for an issue's pod
// update round (issuePodUpdate), whose round would ask each role of the pod for a turn and replace
// the pod under them; the recovery effects build the same body (pauseRefusal), which
// writeRecoveryRefusal writes. The sentence says the project is paused and what lifts the
// refusal: the project's resume, named as the controller's `resume` operation of its `legion`
// tool and the operator's `legion project resume` (pauseLifts), so a caller that asked for an
// agent's resume or retry meaning the project's learns which operation that is. logArgs name what
// the request was about in the log line.
func (s *server) refusedForPause(w http.ResponseWriter, r *http.Request, request, of, why string, logArgs ...any) bool {
	body := s.pauseRefusal(r.Context(), request, of, why, logArgs...)
	if body == nil {
		return false
	}
	s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, *body)
	return true
}

func (s *server) pauseRefusal(ctx context.Context, request, of, why string, logArgs ...any) *PauseFailure {
	if s.pause == nil {
		return nil
	}
	id, paused := s.pause.Paused()
	if !paused {
		return nil
	}
	body := PauseFailure{Failure: Failure{Code: projectPaused}}
	named := fmt.Sprintf("pause %d", id)
	standing, found, err := s.pause.OpenPause(ctx)
	switch {
	case err != nil:
		s.logContextFailure(ctx, err, "api: read the open pause for a refusal", "pause", id)
	case found:
		view := pauseViewOf(standing)
		body.Pause, named = &view, describePause(standing)
	}
	body.Error = fmt.Sprintf("%s of %s refused: the project is paused (%s), and %s; nothing of %s changed. %s",
		request, of, named, why, of, pauseLifts)
	s.log.Info("api: refused a request: the project is paused", append([]any{"request", request, "pause", id}, logArgs...)...)
	return &body
}

// pauseLifts is the sentence every PROJECT_PAUSED refusal ends with (refusedForPause): what lifts
// the pause, which is the project's resume and no action on one agent, named as each
// caller asks for it.
const pauseLifts = "The pause lifts only at the project's resume: the controller's resume operation of its legion tool, which names no issue, or the operator's legion project resume. Ask again once the project runs"

// recordNotFound is the code of the one refusal this route makes, and no other refusal of this
// daemon uses it: a caller that reads one issue's record tells "this daemon holds no record for
// the issue you named" from every other 404 by the code alone (`ISSUE_NOT_FOUND` is the
// workflow routes', api's handoff.go and architect.go).
const recordNotFound = "RECORD_NOT_FOUND"

// issueRecordRoute answers one issue's record, the value the whole-project body holds under
// `issues.<key>`, for any issue the caller names and not the caller's own alone. It admits the
// callers the state route admits (stateReader) and places its caller as that route does.
//
// It builds the record through the state's own projection (StateSource.Record) and answers
// `state.Issues[key]` out of it, because an unclaimed record must equal the record of that issue
// inside the whole-project body field for field: `waitingLine` and `slot` come from the project's
// admission, `check` from its open production checks, `gatedSteps` from the tree's steps
// (record.TreeSteps: the deployment's, and a criteria row its root registered beside them) and the
// three memory fields from the tree's draw. None of the six is a fact of the issue's own row.
// Building the answer through the projection the whole-project body is built through makes that
// equality hold by construction, and a test holds a later change to it. What it reads of the
// claims is only what that entry needs: the project's live claims, the issue's own and its live
// tree's members'.
//
// A caller that states no contract is placed by its pod, from the claims that can name the pod
// (placingClaims), read in the record's own snapshot; one that states its contract is placed by
// its header and reads none.
//
// A request naming a stored claim of this issue in the daemon's project (`?claim=<token>`) receives
// completion metadata (selectCompletion). completionPhase is the phase of the stored run that
// claim runs, or last ran, at the issue's generation, else for an architect claim the phase its
// task stands in, the phase the completion route reads that claim's completion against; it is
// absent for any other claim with no such run and for a claim of no task of the plan, since no
// phase is guessed. completionRetroReport says whether
// servedRetroRun identifies a no-phase retro, including a rated replay after its report while the
// claim keeps its ServingRetro marker. False is explicit for a valid claim serving none. Neither
// field authorizes completion. The claim (StateSource.Claim), issue, phase rows, plan, the claim's
// run and newest after-close retro (completionStanding) share the record's snapshot (recordState).
// Unknown, foreign and no-issue claims add neither field. The named claim places no caller. An
// unclaimed record still equals the issue in the whole-project body. The `legion` tool reads both
// before a handoff_complete, the claim its own. The route admits only a credential of this daemon
// (stateReader): the operator's bearer, the read-only bearer of state_token_file, or a registered
// session's secret as the bearer with its claim token in Legion-Claim, as a pane presents its own.
// The claim whose completion metadata is added is named by its token in the query rather than by a
// grant: the query admits no caller, a grant is minted by a write and a pane reads the record
// before it mints the grant of its completion, and a claim's token is no secret, which the
// whole-project body names for every claim.
//
// An issue the daemon holds no record for is a 404 carrying recordNotFound and the sentence the
// plugin's own `read_record` answers for an unknown issue today
// (`packages/pi-shared/src/legion-phase-ops.ts`), so a role reads the same words whichever side
// found the record missing. A key the store's text rule would change (a percent-encoded NUL, or
// bytes UTF-8 cannot read) names no issue the store can hold, and is answered that 404 with no
// read: the store's codec would send it as another key.
func (s *server) issueRecordRoute(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if storetext.Changes(key) {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	var caller *runtime.CallerPod
	if pod, inPod := s.podOfUnstatedCaller(r); inPod {
		caller = &pod
	}
	issue, recorded, claims, ok := s.recordState(w, r, key, caller, claim.Token(r.URL.Query().Get("claim")))
	if !ok {
		return
	}
	if !recorded {
		s.writeFailure(w, r, http.StatusNotFound, recordNotFound, "The daemon has no record for "+key)
		return
	}
	s.writeAnswerFrom(w, r, AnswerIssueRecord, http.StatusOK, issue, claims)
}

// describeCompletion sets issue's completion metadata (issueRecordRoute) for the claim named,
// read through tx, the record's own snapshot: the stored claim of named in this daemon's project
// (StateSource.Claim), and, only where that claim is of key in this project on an issue's role,
// key's issue record and its completion standing (completionStanding). A token the project holds
// no claim for, a claim of another issue or project, and a claim on no issue's role set nothing
// and are no failure. issue is the route's own copy of key's record, never the source's state.
func (s *server) describeCompletion(ctx context.Context, tx pgx.Tx, issue *Issue, key string, named claim.Token) error {
	c, found, err := s.state.Claim(ctx, tx, named)
	if err != nil || !found || c.Project != s.project || c.Issue != key || !claim.IsRole(c.Role) {
		return err
	}
	stored, err := s.records.Issue(ctx, tx, key)
	if err != nil || stored == nil {
		return err
	}
	position, err := s.completionStanding(ctx, tx, stored, c.Token)
	if err != nil {
		return err
	}
	// of is "" where selectCompletion names no phase, which the key's omitempty leaves off; the
	// descriptor is served either way.
	of, run := selectCompletion(position, &c, c.Token)
	retroReport := run > 0
	issue.CompletionRetroReport = &retroReport
	issue.CompletionPhase = of
	return nil
}

// Health is the body of `GET /healthz`: that the daemon answered, and the project it serves, so
// a caller that reached a daemon learns which project it reached rather than only that something
// is listening. The controller's boot check reads the project here, where it read
// `state.daemon.project` and paid for the whole state to learn one word.
type Health struct {
	Status  string `json:"status"`
	Project string `json:"project"`
}

// healthRoute answers that this daemon is serving, and the project it serves. It reads no store,
// so a daemon whose database is unreachable still answers it.
func (s *server) healthRoute(w http.ResponseWriter, r *http.Request) {
	s.writeAnswer(w, r, AnswerHealth, http.StatusOK, Health{Status: "ok", Project: s.project})
}
