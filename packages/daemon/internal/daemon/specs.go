package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var _ supervise.Specs = specs{}

// specs builds the part of every launch the claim does not carry. An operator may retain a
// one-off prompt under the state directory for the Stage 2 proof; otherwise the Go daemon
// composes the shipped role parts for one of Legion's roles, and for a role of the deployment or
// of the issue's plan its own prompt between the headless mechanics and Legion's worker part,
// plus its own role-specific instructions. The repository is the
// one the claim's issue's record names, at the default branch the record names; a runtime that
// provisions workspaces itself (a Sandbox pod's init containers) provisions the issue's workspace
// from them, and under any other the daemon makes sure the workspace is on its own host first.
type specs struct {
	stateDir string
	project  string
	// instructions is the path of the daemon's copy of the deployment's instructions, "" when the
	// configuration names none, and copies every copy of an instructions file, which SpawnSpec
	// reads again before it builds a launch (instructionsCopies.refresh), so an edited file
	// reaches the next launch. Boot always sets copies; it is nil only in a test whose specs
	// literal leaves it out, and such a specs launches on whatever the copies hold.
	instructions string
	copies       *instructionsCopies
	secrets      map[string]string
	prompts      *prompts.Composer
	// roles are the roles the deployment defines (config.Config.Roles), in the file's order:
	// each launches with its own prompt file (prompts.ComposeStep) and its model, and the owner's
	// addressing lists them in this order. Nil is a deployment that defines none.
	roles []config.Role
	// models are the models a role of an owner's plan can name (config.Config.ListedModels), in
	// their order, which every architect's addressing lists after the roles (ModelsFragment).
	// Nil is a deployment that lists none.
	models []string
	// planRole is the daemon's one reader of a role an issue's plan in force defines (planRoleOf),
	// which resolveClaimRole reads once for a launch: a role the plan defines that is none of
	// Legion's launches with the plan's prompt and model, where the deployment defines a role of
	// its name too. Nil in a test whose specs literal leaves it out, and such a specs launches no
	// role of a plan.
	planRole planRoleReader
	// variants is every arm of a declared experiment the claim's unit was drawn into and that
	// reaches the claim's role, in the order the project's file declares the experiments, and
	// the daemon's own copies of the instructions those arms name (launchVariants, over the
	// daemon's own store). Boot always sets it; it is nil only in a test whose specs literal
	// leaves it out, and such a specs launches every role in no experiment.
	variants func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error)
	// designSteps is the design-gate steps the project gates (gates.design), in the order it
	// gates them, which a tree's root architect is told after its addressing
	// (DesignGateFragment); empty for a deployment that gates no step.
	designSteps []record.DesignStep
	// productionCheck is the project's `production_check` (config.Project.ProductionCheck): every
	// architect is told it after its addressing (ProductionCheckFragment). The empty role, a
	// test's zero value, reads `off`.
	productionCheck claim.Role
	// slackChannels is the project's slack_channels, which the controller is told after the
	// design gate steps (SlackChannelsFragment); its LEGION_SLACK_CHANNELS is the runtime's to set.
	slackChannels []string
	// watchedWorkflows is the project's watched_workflows, which the controller is told after its
	// Slack channels (WatchedWorkflowsFragment); its plugin reads the list from its registration's
	// answer, and no variable carries it.
	watchedWorkflows []config.WatchedWorkflow
	// commitIssueTrailerRepos is the project's commit_issue_trailer_repos, the repositories whose
	// commits a pane stamps with its issue key (runtime.SpawnSpec.IssueTrailer); nil for a
	// project that names none, whose panes stamp nothing.
	commitIssueTrailerRepos []ghrepo.Repository
	// same is whether two repository names name one repository: the daemon's one equivalence
	// (repositories.same) — the same name compared without case, or the
	// two names of a configured rename (repository_renames) — which issueTrailer compares
	// commit_issue_trailer_repos against, so a launch on the name a transfer moved a repository
	// away from stamps exactly as one on the name the project wrote. Boot always sets it; it is
	// nil only in a test whose specs literal leaves it out, and such a specs stamps no issue key
	// at all, as variants' nil leaves every launch in no experiment.
	same func(a, b string) bool
	// identity is the App bot identity every pane commits as, for the App the claim's role acts as
	// on its issue (the launch's resolution of the role, resolveClaimRole), minted for the owner
	// whose installation holds the repository the launch works — the record's name over a
	// transfer, the mint's owner its serving one (workflowRuntime.identityAs). A worker's launch
	// asks it for its own App, and for the other App when knownIdentity knows none of that App's,
	// so one call per App, its own first (roleIdentities). nil for a daemon with no GitHub Apps.
	identity func(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	// knownIdentity is the bot identity of app that the daemon already holds, read with no mint
	// (workflowRuntime.knownIdentity), which a worker's launch reads for the other App's roles
	// before it asks identity; nil for a daemon with no workflow and in a test whose specs literal
	// leaves it out, whose launches read every identity through identity.
	knownIdentity func(app appauth.AppRole) (runtime.GitIdentity, bool)
	// log is where a launch says what it carries less of than it would (roleIdentities); nil logs
	// to slog.Default, as a test's specs literal does.
	log *slog.Logger
	// repository is what one read of an issue's record tells its launch
	// (workflowRuntime.issueLaunchRepository, over launchRepository): the repository it works,
	// that repository's default branch, and what a correction of its repository left on the
	// record. For an issue the workflow does not record it is the repository Dispatch resolves the
	// issue to, read and prepared at its first launch and kept while the issue holds its
	// workspace, and no correction. It is a function, and one function rather than two, because
	// the specs hold no record reader: threading the workflow's record store into every launch
	// would tie the launch to the workflow, and two readers would read one row twice, so that a
	// correction landing between the reads would tell the launch it left the repository it works.
	// Nil for a daemon with no workflow, whose launches work no repository and are told of no
	// correction.
	repository func(ctx context.Context, issue string) (launchRepository, error)
	// appOwners is the owner accounts the role's own GitHub App is installed on AND the role's gh
	// bundle holds a directory for, lowercased and sorted: the reach a worker's addressing names
	// beside its own issue's repository, and the controller's after its design gate steps
	// (RepositoriesClause). The two conditions are one rule, GitHubDirs': an installed owner the
	// last bundle left out — not installed, suspended, granted none, permissions refused, or a
	// login that is no directory name — holds no token this role could use, so naming it would
	// promise a reach the role does not have. Under runtime: kubernetes the Apps read are the
	// POD's (sandbox.PodAppRoles): an issue pod projects only the directories both Apps' bundles
	// hold, so an owner one App alone reaches is in no container of that pod and `legion gh`
	// refuses it there, while a tmux pane holds one App's bundle and reads that App alone: the
	// role's own, or the App of the role the architect acts as (ownerActsAs): the implementer's
	// while a merge forward asked of it has not ended, whatever step it does then, else the step's
	// at a step of its plan whose key is owner or at the retro of one.
	// The daemon answers it from what GitHub last answered of that App's installations
	// (appauth.Installed, plan.appOwners): the boot's proof of the App's key first, then the last
	// gh bundle of it, which costs no read of its own on a launch. It is asked for the App the
	// launch's resolution of the claim's role names (resolveClaimRole), since a role of the issue's
	// plan acts as the App of its type there, and for the claim's role, whose pod's Apps it reads
	// under Kubernetes. The daemon sets it at boot whether or not a workflow is configured; a nil
	// one, and a daemon with no GitHub Apps, names no owner, as an App installed nowhere does.
	appOwners func(ctx context.Context, app appauth.AppRole, role claim.Role) []string
	// owner is the architect that owns a claim on an issue that is not its tree's root, as the
	// store records the architect claims of the issue's tree at the launch
	// (workflowRuntime.owningArchitect): what the claim's addressing names (ownerOf). It is nil
	// for a daemon with no workflow, which records no issue to walk, and in a test whose specs
	// literal leaves it out; every claim of such a specs is addressed to its tree's architect.
	owner func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
	// stepWorkers is the agent of each step of the plan of c's issue as the store records it at
	// the launch (workflowRuntime.stepWorkers), which the claim's addressing names
	// (addressingFragment). It is nil for a daemon with no workflow and in a test whose specs
	// literal leaves it out; the addressing of such a specs names no step.
	stepWorkers func(ctx context.Context, project string, c supervise.Claim) ([]stepWorker, error)
	// runtimeName is cfg.Runtime.Name: a stale-plugin install (stalePluginInstall) is Kubernetes'
	// alone, since a tmux pane always resumes on the plugin installed on the daemon's host.
	runtimeName string
	// plugins is this daemon's resolved plugin pair under Kubernetes — the file's
	// `runtime.kubernetes.plugins`, or the binary's linked pair when the file names none — with
	// Contract already set to api.DaemonAPIVersion; nil when the daemon knows none
	// (LEGION-164's degraded mode). Never read under any other runtime.
	plugins *runtime.PluginInstall
	// backendFor is the harness worker_backends puts a role's name on (config.Config.BackendFor),
	// which a launch of every role but one of the issue's plan runs on (resolveClaimRole); nil runs
	// every role on Oh My Pi.
	backendFor func(claim.Role) runtime.Backend
	// hostWorkspaces is the runtime leaving each claim's workspace to the daemon's own host
	// (runtime.Runtime.ProvisionsWorkspaces false: tmux). ensureWorkspace then provisions an
	// issue's workspace a launch finds missing or not checked out there (outbox.ensureWorkspace,
	// through the workflow); nil for a daemon with no workflow, whose launches work no repository.
	hostWorkspaces  bool
	ensureWorkspace func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
}

// rolePromptPath is where a claim's role prompt is kept for every launch of it.
func rolePromptPath(stateDir string, token claim.Token) string {
	return filepath.Join(stateDir, "prompts", string(token)+".md")
}

// ownersOf is the owner accounts app, the GitHub App role acts as, is installed on (appOwners),
// and none for a specs built without that function, which is a test's literal: a launch is told
// its App reaches nothing rather than told nothing at all.
func (s specs) ownersOf(ctx context.Context, app appauth.AppRole, role claim.Role) []string {
	if s.appOwners == nil {
		return nil
	}
	return s.appOwners(ctx, app, role)
}

// SpawnSpec is the launch's secrets (launchSecrets: the Envoy bearer, the deployment's private-name
// rule file and the NATS nkey seed, each when the daemon has one), its prompt — the role prompt
// parts, the addressing sentence, the deployment instructions and the instructions of each arm the
// claim's unit was drawn into, each file read again first (copies), so a launch carries what the
// operator's files hold now — and its repository with that repository's default branch, whose
// workspace is on the daemon's host by then when the runtime leaves workspaces to the daemon
// (ensureWorkspace). The controller's launch (controllerSpawnSpec) is its own. Both resolve the
// claim's role once (resolveClaimRole), which names the backend the role runs on and the App it
// acts as, and both are told the backend's prompt part after the role's parts (backendPart).
// Plugins carries the plugin pair a stale-plugin relaunch installs (stalePluginInstall), set the
// same way for both — the controller the daemon launches (`controller: daemon`) is covered like
// any claim.
// Env carries the stall limits the daemon's own environment holds, merged after the fork
// (stallLimitVariables), so the controller's launch is told them exactly as a worker's is.
func (s specs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	s.copies.refresh(ctx)
	var spec runtime.SpawnSpec
	var err error
	if c.Role == claim.RoleController {
		spec, err = s.controllerSpawnSpec(ctx, c)
	} else {
		spec, err = s.workerSpawnSpec(ctx, c)
	}
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	// After the fork, so every launch is served by one seam, and after the git identity, which
	// replaces a worker's spec.Env rather than merging into it: the stall limits are merged into
	// whatever map the launch holds by then (stallLimitVariables).
	passthrough(spec.Env, stallLimitVariables...)
	part, err := s.backendPart(c, spec.Backend)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	if part != "" {
		spec.Prompt.RolePromptPaths = append(spec.Prompt.RolePromptPaths, part)
	}
	spec.Plugins = s.stalePluginInstall(c, spec.Backend)
	return spec, nil
}

// backendPart is the path of the daemon prompt part the entry of backend, the harness c's launch
// runs on, names (runtime.Backends), "" when it names none.
func (s specs) backendPart(c supervise.Claim, backend runtime.Backend) (string, error) {
	info, err := runtime.LookupBackend(backend)
	if err != nil {
		return "", fmt.Errorf("the %s's backend: %w", c.Role, err)
	}
	if info.PromptPart == "" {
		return "", nil
	}
	if s.prompts == nil {
		return "", errors.New("the daemon prompt bundle was not constructed at boot")
	}
	return s.prompts.Part(info.PromptPart), nil
}

// resolveRole is c's role resolved on its issue (resolveClaimRole) over this specs' reader of a
// plan's role, the deployment's roles and the harness worker_backends names, a refusal naming c.
func (s specs) resolveRole(ctx context.Context, c supervise.Claim) (claimRole, error) {
	resolved, err := resolveClaimRole(ctx, s.planRole, s.roles, s.backendFor, c.Issue, c.Role)
	if err != nil {
		return claimRole{}, fmt.Errorf("the role of %s: %w", c.Token, err)
	}
	return resolved, nil
}

// roleDefinition is the definition of a plan's role a launch of c would run now (the fingerprint
// of resolveClaimRole's answer, runtime.SpawnSpec.RoleDefinition), "" for a role the plan of c's
// issue does not define: what the daemon outbox's start compares with the definition the claim's
// process was launched with (supervise.Claim.LaunchedDefinition).
func (s specs) roleDefinition(ctx context.Context, c supervise.Claim) (string, error) {
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return "", err
	}
	return resolved.fingerprint(), nil
}

// workerSpawnSpec is SpawnSpec's own build for every claim but the controller's. It resolves the
// claim's role once (resolveClaimRole) and derives from that one answer the role prompt, the
// model, the harness, the App its git identity and its addressing name, and the definition the
// supervisor keeps (runtime.SpawnSpec.RoleDefinition). It is the one launch that may run in an
// experiment: the arms the claim's unit was drawn into (variants), which decide both the overlays
// each runtime names last in PI_CONFIG_FILES (runtime.SpawnSpec.Variants) and the instructions its
// prompt ends with. It is the one launch that may stamp an issue key into its commits too
// (issueTrailer), since it is the one that works a repository.
func (s specs) workerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	promptPaths, err := s.rolePromptPaths(c, resolved)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	spec := runtime.SpawnSpec{
		Env:     map[string]string{},
		Secrets: maps.Clone(s.secrets),
	}
	// One read of the record, for the repository the launch works, its default branch and the
	// correction the next task names beside it (addressingFragment): the three are of one row,
	// and a second read for the correction would let one that commits between the two tell the
	// launch it left the repository it is working.
	var launch launchRepository
	if s.repository != nil {
		if launch, err = s.repository(ctx, c.Issue); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the repository of %s: %w", c.Token, err)
		}
		spec.Repository, spec.DefaultBranch = launch.Repo, launch.DefaultBranch
	}
	spec.IssueTrailer = s.issueTrailer(spec.Repository, c.Issue)
	// Every launch, not only a claim's first: a claim resumed, relaunched or recovered on this host
	// may have no workspace here — its issue ran in another runtime's pods before, or its tree's
	// linger removed it — and a pane cannot start without one. Provisioning checks out the issue's
	// branch legion/<KEY> when GitHub has it, so whatever the claim pushed is there.
	if s.hostWorkspaces && s.ensureWorkspace != nil && !spec.Repository.IsZero() {
		if err := s.ensureWorkspace(ctx, c.Issue, spec.Repository, spec.DefaultBranch); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the workspace of %s: %w", c.Token, err)
		}
	}
	architect, err := s.ownerOf(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	var workers []stepWorker
	if s.stepWorkers != nil {
		if workers, err = s.stepWorkers(ctx, s.project, c); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the addressing of %s: %w", c.Token, err)
		}
	}
	addressing := addressingFragment(s.project, c, architect, workers, launch, s.ownersOf(ctx, resolved.app, c.Role)) +
		ArchitectAddressing(c, s.roles, s.models, s.designSteps, s.productionCheck)
	spec.Prompt = runtime.PromptParts{
		RolePromptPaths:            promptPaths,
		Addressing:                 addressing,
		DeploymentInstructionsPath: s.instructions,
	}
	// The arms are read from the record alone: a unit the daemon drew into an arm keeps that
	// arm's overlays and its instructions while the project's file names them, whatever the
	// experiment's mode is now — the mode decides which new units are drawn, and only taking the
	// arm out of the file takes the files away. An experiment whose `roles` leaves this claim's
	// role out gives this launch none of its arms, while the unit keeps the arm it drew
	// (config.Experiment.Reaches). A specs with no reader (variants nil, a test's) asks
	// nothing, so each of its launches runs in no experiment, and an arm that names no
	// instructions file appends nothing, its roles getting the overlays alone.
	if s.variants != nil {
		arms, err := s.variants(ctx, c.Tree, c.Issue, c.Role)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the experiment variants of %s: %w", c.Token, err)
		}
		spec.Variants, spec.Prompt.VariantInstructionsPaths = arms.Variants, arms.Instructions
	}
	// The claim's own identity is the six variables its commits carry (GitIdentity.Env), and a
	// failed mint of it fails the launch. The identity of each role of claim.Roles and of each role
	// the deployment defines is the table the push step of `legion jj` reads to set the author of a
	// commit a push sends from the role its Legion-Role trailer names, where the step's rules let it
	// (runtime.RoleIdentitiesVariable): an issue's roles share one working copy, so a commit's author
	// may be another role's App. The table is built with the claim's own identity for its own App's
	// roles and with one resolution of the other App's (roleIdentities); when the other App's
	// identity cannot be resolved, the launch goes on with a table of its own App's roles alone, and
	// a commit whose trailer names a role left out keeps its author. A launch whose context ended
	// during that resolution fails, as one whose context ended during the claim's own mint does:
	// that is no failure of the other App.
	// The controller's launch (controllerSpawnSpec) asks for no identity and carries no table.
	if s.identity != nil {
		id, err := s.identity(ctx, resolved.app, c.Role, spec.Repository)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the git identity of %s: %w", c.Token, err)
		}
		identities, err := s.roleIdentities(ctx, c, spec.Repository, resolved.app, id)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the role identities of %s: %w", c.Token, err)
		}
		spec.Env = id.Env()
		spec.Env[runtime.RoleIdentitiesVariable] = runtime.RoleIdentities(identities)
	}
	// After the git identity, which replaces spec.Env rather than merging into it: the refusal
	// cooldowns are merged into whatever map the launch holds by then. The stall limits are
	// merged after the fork, onto every launch (SpawnSpec).
	passthrough(spec.Env, refusalCooldownVariables...)
	// A role the deployment or the claim's issue's plan defines runs the model its definition
	// gives it; Legion's roles name none and run the profile's own (runtime.SpawnSpec.Model). A
	// role the plan defines takes none of the settings the deployment keys by its name
	// (runtime.SpawnSpec.PlanRole), and runs on Oh My Pi.
	spec.Model, spec.Backend = resolved.def.Model, runtime.Backend(resolved.def.Backend)
	spec.PlanRole, spec.RoleDefinition = resolved.source == stepplan.SourcePlan, resolved.fingerprint()
	return spec, nil
}

// roleIdentities is the table of every role's identity a launch of c carries
// (runtime.RoleIdentitiesVariable), given app and own, the App c's role acts as on its issue and
// c's own identity: Legion's roles, each role the deployment defines and c's own role, by the App
// each acts as on c's issue (appauth.RoleApps.Of, which reads the issue's plan for a role that is
// none of Legion's, since the plan wins over the deployment for a name it defines). A role of the
// plan that names no role of the deployment and is not c's own is left out. A role of c's own App
// takes own, since one App commits as one identity, and asks nothing more. The other App's roles
// take that App's identity, resolved once for all of them (otherAppIdentity). When it cannot be
// resolved, the table leaves them out and the daemon logs one warning naming c, that App and the
// error, so a failed mint of one App's lease fails no launch of the other App's role, and the push
// step leaves the author of a commit whose trailer names a role left out as it is. A resolution
// that failed once ctx had ended is the launch's own end rather than the other App's failure: it
// is the error, and nothing is logged. A read of the plan that fails is the error too, as it is
// for the launch's own resolution of c's role (resolveClaimRole).
func (s specs) roleIdentities(ctx context.Context, c supervise.Claim, repository ghrepo.Repository, app appauth.AppRole, own runtime.GitIdentity) (map[claim.Role]runtime.GitIdentity, error) {
	apps := roleApps(deploymentApps(s.roles), s.planRole)
	roles := slices.Clone(claim.Roles)
	for _, role := range s.roles {
		roles = append(roles, role.Name)
	}
	identities := make(map[claim.Role]runtime.GitIdentity, len(roles)+1)
	identities[c.Role] = own
	var others []claim.Role
	otherApp := appauth.Implement
	if app == appauth.Implement {
		otherApp = appauth.Review
	}
	for _, role := range roles {
		if role == c.Role {
			continue
		}
		roleApp, err := apps.Of(ctx, c.Issue, role)
		switch {
		case errors.Is(err, appauth.ErrRoleNotDefined):
			continue
		case err != nil:
			return nil, err
		case roleApp == app:
			identities[role] = own
		default:
			others = append(others, role)
		}
	}
	if len(others) == 0 {
		return identities, nil
	}
	other, err := s.otherAppIdentity(ctx, otherApp, others[0], repository)
	switch {
	case err == nil:
		for _, role := range others {
			identities[role] = other
		}
	case ctx.Err() != nil:
		return nil, fmt.Errorf("the git identity of the %s App: %w", otherApp, err)
	default:
		log := s.log
		if log == nil {
			log = slog.Default()
		}
		log.Warn("legion launch carries no identity of the other App's roles: its role identities hold its own App's roles alone",
			"claim", c.Token, "app", otherApp, "error", err)
	}
	return identities, nil
}

// otherAppIdentity is the identity of app, the App other than the claim's own, which role acts as:
// first the one the daemon already holds (knownIdentity), which costs no mint, and only when it
// holds none a lease's (identity, which reuses that App's cached lease: workflowRuntime.identityAs).
func (s specs) otherAppIdentity(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error) {
	if s.knownIdentity != nil {
		if id, known := s.knownIdentity(app); known {
			return id, nil
		}
	}
	return s.identity(ctx, app, role, repository)
}

// ownerOf is the architect c's addressing names (addressingFragment), read again at each launch:
// for a claim on its tree's root, whatever its role, the tree's architect, which is the root's
// own; for a claim on any other issue, the end of the owner walk over the claims the store
// records now (owner), so a planner launched while its child's own architect holds its role is
// told that architect, and one launched while that architect does not hold its role (it failed,
// for example) is told the architect above it. A specs with no owner reader addresses every claim
// to its tree's architect. A read that fails fails the launch, as a repository read does.
func (s specs) ownerOf(ctx context.Context, c supervise.Claim) (claim.Token, error) {
	if s.owner == nil || claim.IsTreeRoot(c.Issue, c.Tree) {
		return claim.NewToken(s.project, c.Tree, claim.RoleArchitect)
	}
	return s.owner(ctx, s.project, c)
}

// owningArchitect is specs.owner: the architect that owns c, a claim on an issue that is not its
// tree's root, as the store records the architect claims of the issue's tree now
// (record.ReadOwnerWalk). It is where a worker-died about c's role goes, so the architect the
// daemon tells when this claim fails is the one it answers to. For a phase worker the walk starts
// at its issue, so it is the issue's own architect while that claim holds its role, else the
// nearest one above it that does, else the tree root's; for the issue's own architect it starts
// at the issue's parent (record.NoticeStartsAtParent), which is the architect above it. An issue
// the workflow does not record, such as an operator's claim, has no tree to walk, so its claim is
// its tree's architect's. project is the claim project token every token of the launch is spelled
// in. It reads in a read-only transaction of its own, as the supervisor's predicates read a
// record.
func (w *workflowRuntime) owningArchitect(ctx context.Context, project string, c supervise.Claim) (claim.Token, error) {
	owner, err := claim.NewToken(project, c.Tree, claim.RoleArchitect)
	if err != nil {
		return "", err
	}
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		walk, err := record.ReadOwnerWalk(ctx, w.records, tx, project, issue.Tree)
		if err != nil {
			return err
		}
		owner, err = walk.Architect(*issue, c.Role == claim.RoleArchitect)
		return err
	}); err != nil {
		return "", fmt.Errorf("read the architect that owns %s: %w", c.Token, err)
	}
	return owner, nil
}

// stepWorker is one step of an issue's plan, at its task and its place from 1, its role, and the
// claim of the agent that works it: what a launch's addressing names (addressingFragment).
type stepWorker struct {
	task     string
	position int
	role     string
	token    claim.Token
}

// stepWorkersOf is each step of p, by task and place, with the claim of its agent
// (record.StepToken): the token of the name of the step's agent, which every step of a task with
// stored plan rows holds, its default steps included, and for a step of the key owner, whose agent
// has no name on the issue, the token of the issue's own architect, the owner by rule. A nil plan
// has no step.
func stepWorkersOf(project, issue string, p *record.StoredPlan) ([]stepWorker, error) {
	if p == nil {
		return nil, nil
	}
	var workers []stepWorker
	for _, task := range slices.Sorted(maps.Keys(p.Steps)) {
		for _, step := range p.Steps[task] {
			token, err := record.StepToken(project, issue, step)
			if err != nil {
				return nil, fmt.Errorf("the agent of step %d of task %s of %s: %w", step.Position, task, issue, err)
			}
			workers = append(workers, stepWorker{task: task, position: step.Position, role: step.Role, token: token})
		}
	}
	return workers, nil
}

// stepWorkers is specs.stepWorkers: the agent of each step of the plan c's issue runs now, at the
// issue's current generation (stepWorkersOf), read in a read-only transaction of its own as
// owningArchitect reads. An issue the workflow does not record, or one with no plan rows, has no
// step to name.
func (w *workflowRuntime) stepWorkers(ctx context.Context, project string, c supervise.Claim) ([]stepWorker, error) {
	var workers []stepWorker
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		p, err := w.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		workers, err = stepWorkersOf(project, issue.Key, p)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the step agents of %s: %w", c.Token, err)
	}
	return workers, nil
}

// passthrough merges into env each of names the daemon's own environment holds, and no other: a
// role told none of a group runs on the defaults its plugin holds. Both runtimes forward spec.Env
// verbatim — a pane's -e pairs (runtime/tmux's panePairs) and a pod launcher's start command
// (runtime/sandbox's mainEnvironment) — so these two calls are the whole seam.
func passthrough(env map[string]string, names ...string) {
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			env[name] = value
		}
	}
}

// issueTrailer is the issue key a launch on repository stamps into its commits
// (runtime.SpawnSpec.IssueTrailer, which each runtime tells its agent as LEGION_ISSUE_TRAILER):
// the claim's own issue when the project names that repository in commit_issue_trailer_repos, and
// "" for every other repository and for a launch that works none. The two names are compared as
// every repository comparison of the daemon is, by the daemon's one equivalence (s.same): without
// case and through the deployment's configured renames, so a claim on the name a transfer moved
// a repository away from stamps exactly as one on the name the project wrote. A specs with no
// equivalence stamps nothing.
func (s specs) issueTrailer(repository ghrepo.Repository, issue string) string {
	if repository.IsZero() || s.same == nil {
		return ""
	}
	name := repository.String()
	if slices.ContainsFunc(s.commitIssueTrailerRepos, func(named ghrepo.Repository) bool { return s.same(named.String(), name) }) {
		return issue
	}
	return ""
}

// stallLimitVariables are the seven numbers a Legion session's turn runs on, in name order: how
// many delivered reminders in a row change nothing before the architect is told, the bound for a
// tool call no deadline judges, the grace over the deadline a call itself declared, how long the
// worker waits for a reminder after a settle, how long after a resume on an open phase, the gap
// between the recovery ladder's steps, and how long a reply that said what it waits on buys. A
// session told none of them runs on the defaults its plugin holds
// (packages/pi-shared/src/stall-limits.ts), so the daemon passes exactly the ones its own
// environment holds and no more. Both runtimes forward spec.Env verbatim — a pane's -e pairs
// (runtime/tmux's panePairs) and a pod launcher's start command (runtime/sandbox's
// mainEnvironment) — so SpawnSpec, after its fork, is the one seam that serves them all, the
// controller's launch among them.
var stallLimitVariables = []string{
	"LEGION_STALL_ARCHITECT_AFTER",
	"LEGION_STALL_CALL_BOUND_MS",
	"LEGION_STALL_CALL_GRACE_MS",
	"LEGION_STALL_REMINDER_MS",
	"LEGION_STALL_RESUME_MS",
	"LEGION_STALL_STEP_MS",
	"LEGION_STALL_WAITING_MS",
}

// refusalCooldownVariables are the two numbers a Legion role's model fallback runs on
// (INFRA-956 R1), in name order: the longest the session stays on the weaker model after a
// provider's content filter refused a turn, and how long the first such wait is. They ride the
// same seam as the stall limits, which SpawnSpec merges after the fork, and reach a worker's
// launch from workerSpawnSpec, which is why they are a list of their own: these are no stall
// limit, and a list whose name said so would lie. A worker told neither runs on the defaults its
// plugin holds (packages/pi-shared/src/fallback-cooldown.ts); a live proof sets both to a few
// seconds.
//
// They reach the daemon's own controller as well (controllerSpawnSpec). The controller is a
// Legion role whose session the same model fallback serves — one chain, one cooldown machine, in
// the plugin every Oh My Pi role loads (packages/pi-legion/extensions/legion.ts) — so a
// deployment that shortens the wait for its workers and not for its controller would leave the
// controller on the weaker model for the default hour.
var refusalCooldownVariables = []string{
	"LEGION_REFUSAL_COOLDOWN_MAX_MS",
	"LEGION_REFUSAL_COOLDOWN_MS",
}

// stalePluginInstall is spec.Plugins for c's launch (LEGION-164): the daemon's resolved pair,
// with Contract already api.DaemonAPIVersion, iff the launch runs on Oh My Pi, the runtime is
// Kubernetes, c has registered a session, and its recorded contract differs from this daemon's —
// never for a launch that is not replacing a process on another plugin contract, and never when
// the daemon knows no pair (s.plugins nil, the degraded mode). A fresh copy, so a caller mutating
// one launch's spec never reaches another's.
//
// backend is the launch's, as its resolution of the claim's role named it (resolveClaimRole). A
// Claude Code launch gets nothing: that install is `@sjawhar/pi-legion` and `@sjawhar/pi-envoy`
// from npm (runtime/sandbox's plugins.go), no npm install reaches the image's own claude-envoy,
// and a Claude worker's plugin is the image's — so a plugin-contract change for such a role is
// answered by a new image, not by an install. The stale-plugin lane relaunches no such claim under
// Kubernetes (noPluginInstall): its registration stands, and the update round over its pod brings
// the new image, whose plugin the image probe holds to the contract. The daemon-launched
// controller runs on Oh My Pi (runtime.Backends runs Claude Code for phase workers alone), so its
// launch is covered here exactly as before.
func (s specs) stalePluginInstall(c supervise.Claim, backend runtime.Backend) *runtime.PluginInstall {
	if runtime.Of(backend) == runtime.BackendClaude {
		return nil
	}
	if s.runtimeName != "kubernetes" || c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || s.plugins == nil {
		return nil
	}
	install := *s.plugins
	return &install
}

// controllerSpawnSpec is the daemon's controller's launch (`controller: daemon`): its role part and
// the headless part; as its addressing the design-gate steps the project gates, then the reach
// its GitHub App gives it as a sentence of its own (RepositoriesSentence, which also says when
// its App is installed on no owner, so that it has no GitHub owner) and, when it names any, its
// Slack channels and then its watched workflows; then the deployment instructions and the launch
// secrets. The operator's controller (`legion controller start`) is told the steps, the reach and
// the watched workflows the same way, never channels, since only the daemon's may have channels
// (config.checkSlackChannels). The channels reach its environment as LEGION_SLACK_CHANNELS from
// the runtime (sandbox.Options.ControllerSlackChannels), which compares them with the list a
// running controller was launched under and relaunches it when they change; a spec cannot set that
// variable. The watched workflows reach its plugin in its registration's answer alone, and no
// variable carries them; the sandbox runtime records them beside the channels
// (sandbox.Options.ControllerWatchedWorkflows) and relaunches the controller when they change.
// It has no repository and no git identity, nor the table of every role's identity
// (runtime.RoleIdentitiesVariable): the controller works Dispatch, never a checkout, and commits
// and pushes nothing, so it stamps no issue key into a commit either (runtime.SpawnSpec.IssueTrailer,
// which validateControllerShape refuses on a controller's spec). It runs in no experiment and is
// told no variant instructions whatever the modes are: an experiment's unit is a tree or an
// issue of one, and the controller runs in neither. Its harness and the App whose reach its
// addressing names are its role's resolution, as every launch's are (resolveClaimRole): the
// harness worker_backends names for the controller, and the App appauth.AppRoleFor names for it.
//
// Of the passthrough variables it carries the two refusal cooldowns itself: the model fallback
// those two bound serves every Legion role, the controller's session among them
// (refusalCooldownVariables). The stall limits reach it from SpawnSpec, after the fork, as they
// reach a worker's launch (stallLimitVariables).
func (s specs) controllerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if s.prompts == nil {
		return runtime.SpawnSpec{}, errors.New("the daemon prompt bundle was not constructed at boot")
	}
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	paths, err := s.prompts.ControllerPromptPaths(true)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	addressing := DesignGateFragment(s.designSteps) + " " + RepositoriesSentence(s.ownersOf(ctx, resolved.app, c.Role))
	if len(s.slackChannels) > 0 {
		addressing += " " + SlackChannelsFragment(s.slackChannels)
	}
	if len(s.watchedWorkflows) > 0 {
		addressing += " " + WatchedWorkflowsFragment(api.WatchedWorkflowsOf(s.watchedWorkflows))
	}
	env := map[string]string{}
	passthrough(env, refusalCooldownVariables...)
	return runtime.SpawnSpec{
		Env:     env,
		Secrets: maps.Clone(s.secrets),
		Backend: runtime.Backend(resolved.def.Backend),
		Prompt: runtime.PromptParts{
			RolePromptPaths:            paths,
			Addressing:                 addressing,
			DeploymentInstructionsPath: s.instructions,
		},
	}, nil
}

// rolePromptPaths is the role prompt of c, whose role resolved to resolved (resolveClaimRole). It
// keeps an explicit operator prompt as a narrow test override, which replaces the prompt alone.
// Every ordinary claim uses the role prompts daemon boot snapshotted below its state directory
// (prompts.New): Legion's roles their composed parts (prompts.Composer.Compose) — the six roles of a
// claim, and acceptance, Legion's role of a step that is no claim role, whose fresh agent a plan
// step `acceptance` with no key asks for (plan.IsLegionName) — a role the plan of c's issue defines
// the claim's own copy of the plan's prompt (writePlanRolePrompt) between the headless mechanics and
// Legion's worker part (prompts.Composer.ComposeStep), and a role the deployment defines its own
// prompt file in that same place. Whose definition the name takes is the resolution's: a deployment
// that took the name of a role a plan in force defines leaves that issue the plan's role, until a
// version of the plan changes it. A role nobody defines is refused, naming the issue and the role,
// with no prompt.
func (s specs) rolePromptPaths(c supervise.Claim, resolved claimRole) ([]string, error) {
	switch resolved.source {
	case stepplan.SourceLegion:
		return s.overridden(c, func() ([]string, error) {
			parts, err := s.prompts.Compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
			return parts.RolePromptPaths, err
		})
	case stepplan.SourcePlan:
		return s.overridden(c, func() ([]string, error) {
			file, err := writePlanRolePrompt(s.stateDir, c.Token, resolved.prompt)
			if err != nil {
				return nil, err
			}
			return s.prompts.ComposeStep(file).RolePromptPaths, nil
		})
	case stepplan.SourceDeployment:
		return s.overridden(c, func() ([]string, error) {
			return s.prompts.ComposeStep(resolved.promptFile).RolePromptPaths, nil
		})
	}
	return nil, fmt.Errorf("the role prompt of %s: neither the deployment nor the plan of %s defines the role %s", c.Token, c.Issue, c.Role)
}

// overridden is the operator's prompt kept for c under the state directory (rolePromptPath),
// where one is, and compose's answer otherwise, which needs the prompt bundle boot constructed.
func (s specs) overridden(c supervise.Claim, compose func() ([]string, error)) ([]string, error) {
	override := rolePromptPath(s.stateDir, c.Token)
	if _, err := os.Stat(override); err == nil {
		return []string{override}, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("the role prompt of %s: %w", c.Token, err)
	}
	if s.prompts == nil {
		return nil, errors.New("the daemon prompt bundle was not constructed at boot")
	}
	return compose()
}

// AddressingFragment is addressingFragment for a claim whose owner is its tree's architect, a pane
// on its tree's root: it names the tree's architect, spelled from project and c.Tree. It is
// exported for the rigs under packages/pi-legion/scripts, which tell a worker what a pane is told.
// Its last parameter became the owners the role's App reaches with INFRA-2543, where it was a view
// of the project's repositories before, so a label checked out before that change does not build
// against a rig that passes owners. It names no correction of the issue's repository: a
// correction is read from the record, and it reaches only a launch the daemon builds
// (workerSpawnSpec), which calls addressingFragment with what its one read of the record found.
func AddressingFragment(project string, c supervise.Claim, repo ghrepo.Repository, defaultBranch string, owners []string) (string, error) {
	architect, err := claim.NewToken(project, c.Tree, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	return addressingFragment(project, c, architect, nil, launchRepository{Repo: repo, DefaultBranch: defaultBranch}, owners), nil
}

// addressingFragment is the sentence that tells an agent where it and its peers are reached: its
// own role topic, the topic of architect, and the project controller's, spelled from the tokens so
// the model never hand-encodes one; then, when launch names a repository (launchRepository.Repo is
// not the zero repository), the issue's own repository and default branch and the reach its role's
// own App gives it (RepositoriesClause) — left off entirely for a daemon that runs no workflow,
// whose claims name no repository.
//
// architect is the architect that owns c (specs.ownerOf): its tree's architect for a claim on the
// tree root, and for a claim on any other issue the end of the owner walk read at the launch. The
// architect of such an issue, a sub-architect, owns that issue itself, so its architect is the one
// above it, and the sentence names it that way.
//
// workers is the agent of each step of the plan c's issue runs (specs.stepWorkers). Two claims of
// one issue can hold one role (record.WorkerClaim), and a role can stand at two steps, so a topic
// spelled from a role reaches the agent named for that role, which need not be the one that works
// the step of that role the reader means: the sentence names the topic of each step's agent, and
// says what a
// role's own topic reaches. An issue with no plan rows names no step, and keeps the rule that
// spells a sibling's topic from its role, saying the case it holds in: with no plan rows, each role
// of the issue is its own agent. The line is written at the launch, and the issue can run a plan
// later, so it bounds the rule to the time before one and names `dispatch steps`, which gives the
// agent of each step of that plan.
//
// The copy of the claim a launch is built from (supervise's spawnSpec) can carry two marks, and
// each adds a sentence. A launch that follows a forget (c.SessionLost) starts a fresh session on a
// claim that had one, and is told so in words the forget's cause chooses, which name the session
// forgotten (c.Abandoned.Session) where the cause is not that no store holds it. A launch that has
// Oh My Pi resume the session by its id itself, through a pod launcher older than the lookup
// (c.AgentResumeGeneration equal to c.Generation, which only that launch's copy has), is told that
// its workspace may have been recreated: that launcher reads no row of the session, so its word
// that the workspace was not recreated was not checked (dispatch://INFRA-4108 R3). The guidance is
// that of the plugin's own notice of a recreated workspace
// (packages/pi-shared/src/workspace-recreated.ts). Each sentence that names a session quotes its id
// as a Go string (%q), as the workflow's message of a forgotten session does: the id is what an
// agent's registration chose, and the quotes bound it in a text the agent reads.
//
// launch.Corrected is what a correction of the issue's repository left on its record, and nil for
// an issue no correction has reached. Where there is one, the issue's own repository sentence is
// followed by the correction's three: that the daemon changed the repository, and when; that the
// issue's branch and its pull request stay on the repository the issue left; and that the work
// is on the new repository now. They are rendered at every launch of the issue from then on, so
// the correction stays in the system prompt for the life of the issue, and no claim turns them
// off: the branch and the pull request of that issue are on the old repository for ever.
//
// A correction that left an open pull request behind (RepositoryCorrection.PullRequest) adds two
// more sentences, which name that pull request and the repository it is open on. They are the
// whole of what a role is told about it: no notice is sent, and the record is where a role reads
// the same thing (api.Issue.PullRequest, whose repository is that pull request's own).
func addressingFragment(project string, c supervise.Claim, architect claim.Token, workers []stepWorker, launch launchRepository, owners []string) string {
	owner := "the architect that owns your issue is"
	if c.Role == claim.RoleArchitect && !claim.IsTreeRoot(c.Issue, c.Tree) {
		owner = "the architect above you is"
	}
	siblings := "your issue had no plan rows when you were started, so each of its roles is its own agent until it runs a plan: " +
		"a sibling role on your issue is your topic with the trailing `-<role>` replaced, " +
		"and once your issue runs a plan, `dispatch steps --issue " + c.Issue + "` gives the agent of each of its steps."
	if len(workers) > 0 {
		steps := make([]string, len(workers))
		for i, w := range workers {
			steps[i] = fmt.Sprintf("step %d of task %s (%s) `%s%s`", w.position, w.task, w.role, notify.RoleTopicPrefix, w.token)
		}
		siblings = "the agent of each step of your issue's plan is on its topic: " + strings.Join(steps, ", ") +
			"; your topic with its last part, your agent's name, replaced by a role reaches the agent named for that role, which need not be the one that works the step of that role you mean: write to that step's agent on its topic above."
	}
	fragment := fmt.Sprintf("Legion addressing: your role topic is `%s%s`; %s `%s%s`; the project's controller is `%s%s`; %s",
		notify.RoleTopicPrefix, c.Token, owner, notify.RoleTopicPrefix, architect, notify.RoleTopicPrefix, claim.ControllerToken(project), siblings)
	// The agent a launch after a forget starts is a fresh session on a claim that had one: nothing in
	// it says an earlier session existed, so it would read an empty transcript as a fresh start and
	// redo work that is already pushed (dispatch://INFRA-714 R8). A session the launcher could not
	// look up was not deleted, and a store may hold it still, so its words say neither that it was
	// lost nor that no store holds it.
	const readFirst = "Read your issue and the handoffs recorded on it before you continue. " +
		"Then tell the architect named above what you found, unless you are your tree's root architect."
	switch c.SessionLost {
	case "":
	case supervise.SessionLossNotResumedByID:
		fragment += fmt.Sprintf(" The pod's launcher, which is older than this release, could not look the session %q this claim recorded up by its id, "+
			"and Oh My Pi did not resume it by that id, so this is a new session: the turns, tool calls and subagents of your earlier work are not in it, "+
			"and only what you pushed and committed reaches you. ", c.Abandoned.Session) + readFirst
	case supervise.SessionLossClaudeNoFile:
		fragment += fmt.Sprintf(" This Claude Code claim recorded the session %q with no transcript file, so the launch could not resume it and this is a new session: "+
			"the turns, tool calls and subagents of your earlier work are not in it, and only what you pushed and committed survives. ", c.Abandoned.Session) + readFirst
	default:
		fragment += " The session this claim recorded was found in no session store, so this is a new session: " +
			"the turns, tool calls and subagents of your earlier work are gone, and only what you pushed and committed survives. " + readFirst
	}
	if c.AgentResumeGeneration != 0 && c.AgentResumeGeneration == c.Generation {
		fragment += fmt.Sprintf(" This launch has Oh My Pi resume the session %q by its id itself. The pod's launcher is older than this release and did not read "+
			"when that session was last written, so its word that your workspace was not recreated was not checked: your workspace may have been recreated "+
			"since the session last ran. If it was, it holds what was pushed to %s (the repository's default branch if nothing was), and anything you had not "+
			"pushed is gone. Before you continue, check the workspace against what you remember doing, and read the last handoff recorded on %s again with "+
			"`dispatch handoff-read --issue %s --phase <word>`; Dispatch keeps it, whatever the workspace holds.",
			c.Session, claim.IssueBranch(c.Issue), c.Issue, c.Issue)
	}
	repo, corrected := launch.Repo, launch.Corrected
	if repo.IsZero() {
		return fragment
	}
	fragment += " " + fmt.Sprintf("Your issue's repository is %s (default branch %s); %s",
		repo.String(), launch.DefaultBranch, workerRepositoriesClause(owners))
	// The pair is read from one row (workflowRuntime.issueLaunchRepository), so a correction
	// never names the repository the launch works: the record writes the repository it left and
	// the moment of the correction together, and it writes them only where the two names differ
	// (workflow.Engine.ApplyRepositoryChange).
	if corrected == nil {
		return fragment
	}
	fragment += " " + fmt.Sprintf("The daemon changed your issue's repository from %s at %s. "+
		"Your issue's branch and your issue's pull request are on %s. "+
		"Your work on this issue is on %s now.",
		corrected.Before, corrected.At.UTC().Format(time.RFC3339), corrected.Before, repo.String())
	if corrected.PullRequest == nil {
		return fragment
	}
	return fragment + " " + fmt.Sprintf("The pull request %s#%d is open on %s. "+
		"The daemon does not apply GitHub events of that pull request to this issue.",
		corrected.PullRequest.Repo, corrected.PullRequest.Number, corrected.PullRequest.Repo)
}

// workerRepositoriesClause is a worker's RepositoriesClause, exact for each owner it names in an
// issue pod as on a tmux pane: the owners are its role's App's that appOwners kept, and its token
// reaches every repository of those whose directory its gh holds. A pane holds its own role's
// whole bundle, so there that is each of them. An issue pod holds the directories every role's
// bundle held when the pod was created (the sandbox runtime's ghDirsShared), and appOwners keeps
// only the owners every App of the pod's roles is installed on now (appauth.AddressingDirs), so
// the one owner it names that the pod lacks is one those Apps were installed on after the pod was
// created, which the update round the install opens closes by replacing the pod
// (docs/kubernetes.md, the owners a pod projects). The clause says so in words rather than
// naming the pod's own directories: the runtime fixes those when it makes the pod, after this
// text is composed and on a path that hands the composition nothing, so naming them would need a
// read of the pod this launch does not have. A role App installed on no owner is told so, as
// RepositoriesClause tells it.
func workerRepositoriesClause(owners []string) string {
	const pod = ": in an issue pod, an owner the Apps of your pod's roles were installed on after the pod was created has none until the update round that install opens replaces the pod."
	switch len(owners) {
	case 0:
		return RepositoriesClause(owners)
	case 1:
		return "your role's GitHub App is installed on the owner " + owners[0] + ", and its token reaches every repository of that owner once your gh holds its directory" + pod
	}
	return "your role's GitHub App is installed on the owners " + strings.Join(owners, ", ") + ", and its token reaches every repository of those owners whose directory your gh holds" + pod
}

// RepositoryCorrection is what a correction of an issue's repository left on its record
// (record.Issue.RepoCorrection: the repository the issue left and the moment the daemon applied
// that correction) and the pull request that correction left open on a repository the issue has
// left (PullRequest), where the record holds one. A caller holds a correction or nil, and nil is
// an issue no correction has reached.
type RepositoryCorrection struct {
	record.RepositoryCorrection
	// PullRequest is the issue's recorded pull request while it is open on a repository the
	// issue no longer works, and nil otherwise: no pull request recorded, one that is merged or
	// closed, or one on the repository the issue works now.
	PullRequest *LeftPullRequest
}

// LeftPullRequest is an issue's open pull request on a repository the issue has left: the
// repository the record holds for it (record.PullRequest.Repo) and its number. A correction
// moves the issue's record alone, so the pull request's row keeps the repository it was opened
// on, and the daemon matches every GitHub fact to an issue by the repository the record names
// now (workflow's ownPullRequest and issueForBranch): no fact of this pull request reaches the
// issue any more. That is a state a role reads — from the next task (addressingFragment) and
// from the record (api.Issue.PullRequest beside api.Issue.RepoBefore) — rather than a loss
// nobody sees.
type LeftPullRequest struct {
	Repo   string
	Number int
}

// launchRepository is what one read of an issue's record tells a launch of its claims
// (workflowRuntime.issueLaunchRepository): the repository it works, that repository's default
// branch, and the correction of its repository the record holds, nil for an issue no correction
// has reached. The three are one value because one row answers all three and a launch names
// them together (specs.repository, workerSpawnSpec).
type launchRepository struct {
	Repo          ghrepo.Repository
	DefaultBranch string
	Corrected     *RepositoryCorrection
}

// RepositoriesClause tells an agent how far its GitHub token reaches, as a clause that ends in a
// full stop and starts in lower case, to follow a worker's `; `: "your role's GitHub App is
// installed on the owners a, b, and its token reaches every repository of those owners." owners
// are the owner accounts of the role's own App, lowercased and sorted (specs.appOwners), and not
// the owners of any list of the project's repositories: since INFRA-2543 a role's reach is its
// App's installations and no repository list bounds any of it, so naming such a list's owners
// told an agent its reach was smaller than it is wherever the App reaches an owner the list held
// nothing of — the case cmd/legion's own gh tests pin, where a repository of such an owner is
// answered from that owner's directory.
//
// It names no repository list: a role's token is an App's own (its role's App, or, while the owner
// does a step of the key owner, the App of that step's role), with no repository narrowing,
// so the project's repositories are no bound on the work and the list would be a whole
// installation's worth of names — 216 of them for this deployment's largest owner when that
// spec was written. What the agent needs is the account its token acts on and that it reaches
// every repository there; its own issue's repository is named before this clause, and its gh
// bundle holds a directory per owner.
//
// An App installed on no owner, which a deployment with no installation has, is told so
// plainly, with the GitHub owner the role has, none: a clause that named nothing would read as one
// the daemon failed to fill, and a controller whose review App is installed on no account is
// launched on an empty gh bundle (runtime.ErrNoGitHubOwner), so this clause is what tells it that
// its gh acts as nobody (dispatch://INFRA-4401 A3).
func RepositoriesClause(owners []string) string {
	if len(owners) == 0 {
		return "your role's GitHub App is installed on no owner, so you have no GitHub owner and its token reaches no repository."
	}
	if len(owners) == 1 {
		return "your role's GitHub App is installed on the owner " + owners[0] + ", and its token reaches every repository of that owner."
	}
	return "your role's GitHub App is installed on the owners " + strings.Join(owners, ", ") + ", and its token reaches every repository of those owners."
}

// RepositoriesSentence is RepositoriesClause as a sentence of its own, for the controller's
// addressing, which follows the design gate steps' sentence. The controller works Dispatch and
// no checkout, so it is told the reach without an issue's repository before it.
func RepositoriesSentence(owners []string) string {
	clause := RepositoriesClause(owners)
	return strings.ToUpper(clause[:1]) + clause[1:]
}

// ArchitectAddressing is what an architect's addressing says after the sentence every launch's
// says (addressingFragment). Every architect owns a plan, whose steps name the roles of the
// deployment and whose roles name its listed models, so it is told both (DeploymentRolesFragment
// over roles, then ModelsFragment over models); the architect of its tree's root is then told the
// design-gate steps the deployment gates (DesignGateFragment over designSteps), and every
// architect's addressing ends with the project's production check (ProductionCheckFragment over
// productionCheck). Each sentence follows a space, so the answer is appended to that first
// sentence as it stands; a claim of any other role is told none of them, "". It is
// workerSpawnSpec's own composition of that part, exported for the skill-scenario rig
// (packages/pi-legion/scripts/skill-scenarios/daemon-pane-architect.go), which composes an
// architect's prompt by calling it rather than restating it.
func ArchitectAddressing(c supervise.Claim, roles []config.Role, models []string, designSteps []record.DesignStep, productionCheck claim.Role) string {
	if c.Role != claim.RoleArchitect {
		return ""
	}
	addressing := " " + DeploymentRolesFragment(roles) + " " + ModelsFragment(models)
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		addressing += " " + DesignGateFragment(designSteps)
	}
	return addressing + " " + ProductionCheckFragment(productionCheck)
}

// DesignGateFragment is the sentence a tree's root architect is told after its addressing, and
// the controller as its launch addressing: the design-gate steps this deployment gates, in the
// order it gates them, each in backticks, which is the "Design gate steps" line the shared role
// prompts read. A deployment that gates no step is told so by name, since a line that named
// nothing would read as a line the daemon failed to fill. What each step asks of the architect,
// and which document each records, is in its role parts (prompts/roles/architect-root.md and
// prompts/go/architect-root.md).
//
// The steps the line names are the ones every root must register. A deployment that gates spec
// and not criteria holds a root on criteria too once its architect registers the Verification
// document as that step (record.TreeSteps), so its line says that as a sentence of its own: a
// step no root must register, and that holds the root that registers it.
func DesignGateFragment(steps []record.DesignStep) string {
	if len(steps) == 0 {
		return "Design gate steps: none."
	}
	quoted := make([]string, len(steps))
	for i, step := range steps {
		quoted[i] = "`" + string(step) + "`"
	}
	line := fmt.Sprintf("Design gate steps: %s.", strings.Join(quoted, ", "))
	if record.JoinsByRegistration(steps, record.DesignStepCriteria) {
		line += " A root that registers its Verification document as `criteria` is held on that step too."
	}
	return line
}

// ProductionCheckFragment is the sentence every architect, the root's and a sub-architect's alike,
// is told last in its addressing: the project's `production_check` (check) as the file writes it
// (config.Project.ProductionCheckWord), the role that works the production check a merge closing
// one of the project's issues opens, or `off` for the empty role. It is the "Production check" line
// the architect prompts read (prompts/roles/architect-root.md, prompts/roles/architect.md and
// prompts/go/architect-common.md): where it names a role, the architect writes one `after_merge`
// check for that check in each Verification document it writes, while the issue is open, since a
// closed issue takes no new document; where it reads `off`, it writes none (dispatch://INFRA-175
// R7). A root architect is told it after the design gate steps, and a sub-architect, which is
// told no steps, after its addressing. The controller writes no Verification document and is
// told nothing of it.
func ProductionCheckFragment(check claim.Role) string {
	return "Production check: " + config.Project{ProductionCheck: check}.ProductionCheckWord() + "."
}

// DeploymentRolesFragment is what every architect is told after its addressing: the roles a step
// of its plan may name beside its plan's own, each with the type of its step, in two sentences, so
// the owner can tell Legion's roles from the deployment's. The first is Legion's five
// (BuiltinRoles, whose types it reads). The second is each role the deployment defines (roles,
// config.Config.Roles) in the file's order, `<name> (<type>)`, with ` with the model <model>` where
// the role's settings give one, the model its agent starts with, or, where the deployment defines
// none, that it defines none. workerSpawnSpec and the skill-scenario rig both reach it through
// ArchitectAddressing.
func DeploymentRolesFragment(roles []config.Role) string {
	builtin := stepplan.BuiltinRoles()
	legion := make([]string, 0, len(stepRoleOrder))
	for _, name := range stepRoleOrder {
		legion = append(legion, fmt.Sprintf("%s (%s)", name, builtin[name].Type))
	}
	sentence := "Legion's roles, each with the type of its step: " + strings.Join(legion, ", ") + "."
	if len(roles) == 0 {
		return sentence + " This deployment defines no role of its own."
	}
	deployed := make([]string, 0, len(roles))
	for _, role := range roles {
		entry := fmt.Sprintf("%s (%s)", role.Name, role.Type)
		if role.Model != "" {
			entry += " with the model " + role.Model
		}
		deployed = append(deployed, entry)
	}
	return sentence + " The roles this deployment defines, each with the type of its step: " + strings.Join(deployed, ", ") + "."
}

// ModelsFragment is the sentence every architect is told right after the roles
// (DeploymentRolesFragment): the models a role of its plan can name, the deployment's listed
// models (config.Config.ListedModels) in their order, or, where it lists none, that a role of its
// plan names none and starts on the default model.
func ModelsFragment(models []string) string {
	if len(models) == 0 {
		return "This deployment lists no model, so a role of your plan names none and starts on the default model."
	}
	return "The models of this deployment, which a role of your plan can name: " + strings.Join(models, ", ") + "."
}

// stepRoleOrder is the order the owner is told Legion's five roles of a step in: the order of today's
// line and of the default steps, which binds no plan, since a plan's steps stand in any order.
var stepRoleOrder = []string{"planner", "implementer", "tester", "reviewer", "acceptance"}

// SlackChannelsFragment names the project's Slack channels, the list the controller answers
// mentions from: its plugin subscribes to each one's mention topic itself, while the session holds
// the controller role, so the model subscribes to nothing. What the controller does with a mention,
// and with a delivery from a channel the list does not name, is the skill's.
func SlackChannelsFragment(channels []string) string {
	named := make([]string, 0, len(channels))
	for _, channel := range channels {
		named = append(named, "`"+channel+"`")
	}
	return "Slack channels: " + strings.Join(named, ", ") +
		": your session hears each one's app mentions while it holds the controller role; answer each in its thread, " +
		"and nothing from any other channel (skill://legion-controller/references/slack-mentions.md)."
}

// WatchedWorkflowsFragment names the project's watched workflows, each as `<owner>/<repo>/<file>`
// with the events whose runs count, in the file's order: the runs the controller acts on. Its
// plugin subscribes each entry's default-branch topic for each event itself, while the session
// holds the controller role, so the model subscribes to nothing. It is the controller's system
// prompt that names them, the one text a turn an Envoy card starts still reads after a compaction.
// The line ends by telling the controller to read the skill's watched-workflows reference at every
// start and on each delivered run: which runs count, and what the controller does with one, is
// that reference's. Both launch forms write it with this one function: the daemon's from the
// project's configuration (controllerSpawnSpec), `legion controller start` from the controller
// secret's answer.
func WatchedWorkflowsFragment(entries []api.WatchedWorkflow) string {
	named := make([]string, 0, len(entries))
	for _, entry := range entries {
		events := make([]string, 0, len(entry.Events))
		for _, event := range entry.Events {
			events = append(events, "`"+event+"`")
		}
		named = append(named, "`"+entry.Owner+"/"+entry.Repo+"/"+entry.Workflow+"` ("+strings.Join(events, ", ")+")")
	}
	return "Watched workflows: " + strings.Join(named, ", ") +
		": your session hears each one's completed runs on its repository's default branch, of the events named, " +
		"while it holds the controller role. Read skill://legion-controller/references/watched-workflows.md at every start and on each delivered run."
}
