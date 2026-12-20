package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// appOwners is, for a daemon of runtimeName, the owner accounts the addressing of every launch
// of a role names as the ones its own GitHub App is installed on and its token reaches the
// repositories of its work on (specs.appOwners, daemon.RepositoriesClause): the owners that App
// was last read installed on (appauth.Installed: the last gh bundle of it, or, while none has been
// built, the boot's proof of its key), which costs the launch no read of its own, less every one
// no repository of the project's live issue records is of, and every one a mint of the pod's Apps
// left out.
//
// These are not the role's own directories. A role's bundle names its claim's repositories
// (appauth.ClaimRepositories), which can hold a linked pull request's repository of an owner no
// live issue record is of, and need not hold every live issue's repository; this set is read over
// the project's live repositories (repositories.liveRepositories) instead, so it can name an owner
// the role holds no directory for, and leave out one it holds. A mint GitHub answers
// definitively about the owner's installation — not installed there after all, suspended, granted
// none of the role's permissions, the narrowing refused — leaves that owner out (appauth's
// mintBundle, recorded in left), and so does a login that is no directory's name (appauth's
// bundleDirs). Under the Kubernetes runtime the owners are read for both Apps of the role's pod
// together (sandbox.PodAppRoles), as the drift check reads the pod, so an owner the other App is
// not installed on, or whose directory the other App's mint left out, is not named either, though
// each role projects its own bundle (sandbox's gitHubBundles). A tmux pane holds its own role's
// bundle and no other, so there the role's own App is the whole answer. The rule is asked of the
// one place that holds it and not written a second time: appauth.AddressingDirs, over the zero
// repository and the project's live repositories, is GitHubDirs' set for the zero repository, but
// read from the boot's proof of an App's key while no bundle of it has been built, and the owners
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
		held := appauth.AddressingDirs(p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, p.repositories.liveRepositories, roles, ghrepo.Repository{})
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
// adoption. The holding claim need not own the phase or be owed a prompt. A background notice
// names when the holder's session first reported the work running in the stretch of reports that
// have each said it runs (AdoptionBackgroundHold.Since), and its identity carries that moment, so
// one stretch is one notice for the held task, however many reports it holds and whatever
// restarts come between.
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
		// The kinds are the newest report's, which need not be what ran when the stretch began.
		kinds := "Its newest report names no kind of work."
		if len(stall.Kinds) > 0 {
			kinds = "Its newest report names " + strings.Join(stall.Kinds, ", ") + "."
		}
		id = fmt.Sprintf("adoption-background:%s:%d:%s:%s:%s", stall.Holder, stall.HolderGeneration,
			stall.Since.UTC().Format(time.RFC3339Nano), waiting.Token, stall.DeliveryID)
		reason = fmt.Sprintf("Phase task %s for %s cannot adopt. %s has reported background work running since %s, %s ago, and no report since has said that nothing runs. %s End the job in that session, or ask the controller to stop or retry the claim.",
			stall.DeliveryID, waiting.Token, stall.Holder, stall.Since.UTC().Format(time.RFC3339), stall.Age.Round(time.Second), kinds)
	}
	return p.enqueueOnce(ctx, waiting.Issue, id, record.Notice{
		Kind: record.WorkerBackgroundStalledNotice, Role: waiting.Role, Phase: stall.Phase,
		Reason: reason,
	})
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

// promptAgents is the sorted names of every task agent the role prompts dispatch
// (prompts.RoleReferences), which the registration answers (api.Options.PromptAgents, whose
// register writes an empty list for none).
func promptAgents(references promptrefs.Names) []string {
	return slices.Sorted(maps.Keys(references[promptrefs.TaskAgents]))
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
// (poolguard.ErrNestedAcquire).
//
// A read of the issue's plan that fails is the error, and the answer beside it says nothing of
// the claim: no reader takes it as a claim an install moves or as one no install moves. Each logs
// the error once, or returns it, and decides nothing on it — no call refused, no relaunch posted,
// no registration charged, no count made — and asks again at its next call or pass
// (staleForTheLane, supervise.RelaunchReplacesStalePlugin, supervise's staleRegistration).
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
// to meet in, so it gets none and no start waits. settle, where it is not zero, is how long after
// its agent's registration a load holds the pod (overrides.podLoadSettle).
func podStarts(cfg config.Config, clock supervise.Clock, settle time.Duration) *supervise.PodStarts {
	if cfg.Runtime.Name != "kubernetes" {
		return nil
	}
	if settle != 0 {
		return supervise.NewPodStartsSettling(clock, settle)
	}
	return supervise.NewPodStarts(clock)
}

// gatewayClassWriter is the runtime's write of the gateway-class mark: rt itself under
// `runtime: kubernetes`, where rt writes it (runtime.GatewayClassWriter, the Sandbox runtime), and
// none otherwise. tmux runs every role in a pane of the host's, with no pod template to mark, so
// under it the boot queues no row for the mark, no launch tells of one, no runner of the
// gateway-class lane of its own starts, and a gateway_class row that PutStanding queued finishes
// with no act (outbox.gatewayClass). Every part of the daemon that writes or queues the mark reads
// this one rule, as the idle release reads idleRelease, so none decides otherwise.
func gatewayClassWriter(cfg config.Config, rt runtime.Runtime) (runtime.GatewayClassWriter, bool) {
	if cfg.Runtime.Name != "kubernetes" {
		return nil, false
	}
	marks, ok := rt.(runtime.GatewayClassWriter)
	return marks, ok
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
