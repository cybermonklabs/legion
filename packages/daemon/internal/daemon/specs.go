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
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ supervise.Specs = specs{}

// specs builds the part of every launch the claim does not carry. An operator may retain a
// one-off prompt under the state directory as a test override; otherwise the Go daemon
// composes the shipped role parts for one of Legion's roles, and for a role of the deployment or
// of the issue's plan its own prompt between the shared pod and common guidance,
// plus its own role-specific instructions. The repository is the
// one the claim's issue's record names, at the default branch the record names; a runtime that
// provisions workspaces itself (a Sandbox pod's init containers) provisions the issue's workspace
// from them, and under any other the daemon makes sure the workspace is on its own host first.
type specs struct {
	stateDir string
	project  string
	// paneModes is the mode and the group the deployment's pane user gives what a pane reads
	// (plan.paneModes): a launch of a role of a plan writes its copy of the role's prompt in the
	// secrets directory the panes read their own secret files in, and keeps that directory at the
	// mode they read it by (writePlanRolePrompt). The zero Modes is a deployment with no pane user,
	// and a test whose specs literal leaves it out.
	paneModes paneuser.Modes
	// instructions is the path of the daemon's copy of the deployment's instructions, "" when the
	// configuration names none, and copies every copy of an instructions file and of a role's
	// prompt file, which SpawnSpec reads again before it builds a launch
	// (instructionsCopies.refresh), so an edited file reaches the next launch. Boot always sets
	// copies; it is nil only in a test whose specs literal leaves it out, and such a specs launches
	// on whatever the copies hold.
	instructions string
	copies       *instructionsCopies
	// planGuidance is the path of the daemon's copy of the deployment's plan guidance, which copies
	// refreshes before each launch and an owner's launch reads after its addressing (OwnsPlan); ""
	// when the deployment sets none.
	planGuidance string
	secrets      map[string]string
	prompts      *prompts.Composer
	// gitBase is the deployment's git base URL (config.Config.GitOrigin's Base), which every launch
	// is told as workspace.GitBaseURLVariable beside the CA bundle its secrets carry
	// (workspace.GitOriginCASecret): a role's leak guard reads the two, and a pod reviewer's
	// role-init the origin it fetches the review commits from. "" is GitHub, and a launch is then
	// told nothing.
	gitBase string
	// roleOf is the role of the deployment named name, and whether `roles` defines one
	// (config.Config.RoleOf): a launch of such a role runs its prompt's copy
	// (rolePromptPaths) and its model, unless the plan of the claim's issue defines a role of its
	// name (resolveClaimRole). Boot always sets it; it is nil only in a test whose specs literal
	// leaves it out, and such a specs knows no role of the deployment.
	roleOf func(name claim.Role) (config.Role, bool)
	// roles are the roles the deployment defines (config.Config.Roles), in the file's order, which
	// the owner's addressing lists in this order (DeploymentRolesFragment). Nil is a deployment that
	// defines none.
	roles []config.Role
	// rolePromptFiles names the built-in step roles whose launches read a configured prompt copy.
	rolePromptFiles map[claim.Role]config.RolePromptFile
	// models are the models a role of an owner's plan can name (config.Config.ListedModels), in
	// their order, which every architect's addressing lists (ModelsFragment). Nil is a deployment
	// that lists none.
	models []string
	// planRole is the reader of a role an issue's plan in force defines (run's planRole, planRoleOf),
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
	// deployed is plan.deploymentApps, the App of each role the deployment defines, which a
	// launch's role identities read beside the claim's issue's plan (roleIdentities, roleApps).
	deployed appauth.DeploymentApps
	// log is where a launch says what it carries less of than it would (roleIdentities); nil logs
	// to slog.Default, as a test's specs literal does (logger).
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
	// refuses it there, while a tmux pane holds the role's own bundle and reads that App alone.
	// The daemon answers it from what GitHub last answered of that App's installations
	// (appauth.Installed, plan.appOwners): the boot's proof of the App's key first, then the last
	// gh bundle of it, which costs no read of its own on a launch. It is asked for the App the
	// launch's resolution of the claim's role names (resolveClaimRole), since a role of the issue's
	// plan acts as the App of its type there, and for the claim's role, whose pod's Apps it reads
	// under Kubernetes. The daemon sets it at boot whether or not a workflow is configured; a nil
	// one, and a daemon with no GitHub Apps, names no owner, as an App installed nowhere does.
	appOwners func(app appauth.AppRole, role claim.Role) []string
	// owner is the architect that owns a claim on an issue that is not its tree's root, as the
	// store records the architect claims of the issue's tree at the launch
	// (workflowRuntime.owningArchitect): what the claim's addressing names (ownerOf). It is nil
	// for a daemon with no workflow, which records no issue to walk, and in a test whose specs
	// literal leaves it out; every claim of such a specs is addressed to its tree's architect.
	owner func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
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
	// issue's workspace a launch finds missing, not checked out, or still carrying a checkout
	// marker there (outbox.ensureWorkspace, through the workflow); nil for a daemon with no
	// workflow, whose launches work no repository.
	hostWorkspaces  bool
	ensureWorkspace func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
	// prepareReview fills the issue workspace's shared object store with the two commits a tmux
	// review role's launch reads, base and head, where it lacks them, fetching them from reviewed,
	// the repository of the pull request under review (outbox.ensureReviewObjects, through the
	// workflow); nil for a daemon with no workflow. reviewGit is the compiled Git used for both
	// preparation and the review role's reads.
	prepareReview func(ctx context.Context, issue string, repo, reviewed ghrepo.Repository, git, base, head string) error
	reviewGit     string
	// reviewCommits binds the head selected for a review claim's run, the forge's base tip and the
	// repository of the pull request they are of to one launch (workflowRuntime.recordedReviewPR),
	// including its preliminary-review and no-run cases; "" for a claim that reviews no head.
	// raised is when the launch was raised (supervise.Claim.OwedStartSince), which bounds that
	// launch's wait for a new assignment (readReviewBase).
	reviewCommits func(ctx context.Context, issue string, role claim.Role, token claim.Token, raised time.Time) (reviewed ghrepo.Repository, head, base string, err error)
	// roleFile is the role a launch composes of repo's role file for role,
	// `.legion/roles/<role>.md`, at branch, with no text where repo holds none
	// (workflowRuntime.roleFiles.read), and controllerRoleFile the controller's, from the project's
	// default repository at its default branch, with no text for a project with no default
	// repository (repositoryRoles.controller). Each launch composes it with Legion's role text
	// as the file's mode says (repositoryRole). Each answers a
	// read that fails from the copy it last read, and fails only when it holds none, which fails
	// the launch. Both nil for a daemon with no workflow, whose launches read none.
	roleFile           func(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error)
	controllerRoleFile func(ctx context.Context) (prompts.RepositoryRole, error)
	// mergedHeads is the merged heads an issue's record names at the launch, read from the
	// daemon's own store (launchMergedHeads, over store.Store.MergedHeads): what a worker's launch
	// carries (runtime.SpawnSpec.MergedHeads) for the read the Sandbox runtime makes before a
	// launch's own replacement of the issue's pod (its launchTaken), which leaves each head and its
	// ancestors out. Boot sets it only under a runtime that makes that read
	// (runtime.PodWorkspaceReader); under any other, tmux's among them, and in a test whose specs
	// literal leaves it out, it is nil, and a launch reads and carries no head.
	mergedHeads func(ctx context.Context, issue string) ([]string, error)
}

// rolePromptPath is where a claim's role prompt is kept for every launch of it.
func rolePromptPath(stateDir string, token claim.Token) string {
	return filepath.Join(stateDir, "prompts", string(token)+".md")
}

// ownersOf is the owner accounts app, the GitHub App role acts as, is installed on (appOwners),
// and none for a specs built without that function, which is a test's literal: a launch is told
// its App reaches nothing rather than told nothing at all.
func (s specs) ownersOf(app appauth.AppRole, role claim.Role) []string {
	if s.appOwners == nil {
		return nil
	}
	return s.appOwners(app, role)
}

// SpawnSpec is the launch's secrets (launchSecrets: the Envoy bearer, the deployment's private-name
// rule file and the NATS nkey seed, each when the daemon has one), its prompt — the role prompt
// parts, the addressing sentence, an owner's plan guidance (OwnsPlan), the deployment instructions
// and the instructions of each arm the claim's unit was drawn into, each file read again first
// (copies), so a launch carries what the operator's files hold now — and its repository with that
// repository's default branch, whose workspace is on the daemon's host by then when the runtime
// leaves workspaces to the daemon (ensureWorkspace). The controller's launch (controllerSpawnSpec)
// is its own. Both resolve the claim's role once (resolveClaimRole), which names the backend the
// role runs on and the App it acts as. Each then reads its repository's role file
// (repositoryRole), whose mode decides which of Legion's role text the launch keeps
// (rolePromptPaths, ControllerPromptPaths), and composes its text after that. Both are told the
// backend's prompt part after the role's parts (backendPart).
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
	spec.Env[runtime.RoleProfileVariable] = runtime.RebuiltRoleProfile
	if s.gitBase != "" {
		spec.Env[workspace.GitBaseURLVariable] = s.gitBase
	}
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

// repositoryRole is the role file of c's repository as c's launch composes it, with no text for
// none: read for Legion's six roles (claim.IsBuiltin; an architect's file is
// `architect.md` for a tree's root and a child alike) and the controller. A role the deployment
// defines and the sub-owner read none. A worker reads its issue's repository at the default branch
// the issue's record names (repo and branch, the launch's own), never the issue's branch, so a
// change cannot set the rules it is reviewed by, and a launch that works no repository reads none;
// the controller reads its project's default repository (controllerRoleFile). A read that fails
// with no copy kept fails the launch, naming its claim.
func (s specs) repositoryRole(ctx context.Context, c supervise.Claim, repo ghrepo.Repository, branch string) (prompts.RepositoryRole, error) {
	var role prompts.RepositoryRole
	var err error
	switch {
	case c.Role == claim.RoleController && s.controllerRoleFile != nil:
		role, err = s.controllerRoleFile(ctx)
	case claim.IsBuiltin(c.Role) && s.roleFile != nil && !repo.IsZero():
		role, err = s.roleFile(ctx, repo, branch, c.Role)
	}
	if err != nil {
		return prompts.RepositoryRole{}, fmt.Errorf("the repository role file of %s: %w", c.Token, err)
	}
	return role, nil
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
	resolved, err := resolveClaimRole(ctx, s.planRole, s.roleOf, s.backendFor, c.Issue, c.Role)
	if err != nil {
		return claimRole{}, fmt.Errorf("the role of %s: %w", c.Token, err)
	}
	return resolved, nil
}

// OwnsPlan is whether the claim's launch is an owner's, which claim.OwnsPlan decides from its
// role. It is the one test of an owner's launch: three things reach an owner's prompt and no
// other, the roles a step of its plan may name (DeploymentRolesFragment), the models a role of its
// plan may name (ModelsFragment) and the deployment's plan guidance. A release whose owner is no
// longer told by its role alone (an owner that takes a step
// of its own plan keeps its owner's claim) changes this body; a release that changes which role
// owns a plan changes claim.OwnsPlan, whose comment names everything that reads it.
func OwnsPlan(c supervise.Claim) bool {
	return claim.OwnsPlan(c.Role)
}

// workerSpawnSpec is SpawnSpec's own build for every claim but the controller's. It resolves the
// claim's role once (resolveClaimRole) and derives from that one answer the role prompt, the
// model, the harness, and the App its git identity and its addressing name: a role the plan of
// the claim's issue defines runs the plan's prompt and model, a role the deployment defines its
// prompt's copy and its model, and one of Legion's roles the parts boot snapshotted, with the
// model "" that is the profile's own (runtime.SpawnSpec.Model). Its repository's role file is
// read once the record names the repository, before its role text is chosen, which the file's
// mode decides (rolePromptPaths). It is the one launch that may run in an experiment: the arms
// the claim's unit was drawn into (variants), which decide both the overlays each runtime names
// last in PI_CONFIG_FILES (runtime.SpawnSpec.Variants) and the instructions its prompt ends with.
// It is the one launch that may stamp an issue key into its commits too (issueTrailer), since it
// is the one that works a repository.
func (s specs) workerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	// Whether the role commits in its phase, and so whether it reviews a recorded head, is that one
	// resolution's answer (claimRole.commits), and the spec carries it to every later reader of this
	// launch (runtime.SpawnSpec.PhaseCommits).
	commits := resolved.commits
	reviews := stepplan.ReviewWorker(c.Role, commits)
	// A role the deployment or the claim's issue's plan defines runs the model its definition gives
	// it; Legion's roles name none and run the profile's own (runtime.SpawnSpec.Model). A role the
	// plan defines runs on Oh My Pi and takes none of the settings the deployment keys by its name
	// (runtime.SpawnSpec.PlanRole).
	spec := runtime.SpawnSpec{
		Env:          map[string]string{},
		Secrets:      maps.Clone(s.secrets),
		Model:        resolved.def.Model,
		Backend:      runtime.Backend(resolved.def.Backend),
		PlanRole:     resolved.source == stepplan.SourcePlan,
		PhaseCommits: runtime.PhaseCommits{Known: true, Commits: commits},
	}
	// One read of the record, for the repository the launch works, its default branch and the
	// correction the next task names beside it (addressingFragment): the three are of one row,
	// and a second read for the correction would let one that commits between the two tell the
	// launch it left the repository it is working.
	var corrected *RepositoryCorrection
	if s.repository != nil {
		read, err := s.repository(ctx, c.Issue)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the repository of %s: %w", c.Token, err)
		}
		spec.Repository, spec.DefaultBranch, corrected = read.Repo, read.DefaultBranch, read.Corrected
	}
	repositoryRole, err := s.repositoryRole(ctx, c, spec.Repository, spec.DefaultBranch)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	promptPaths, err := s.rolePromptPaths(c, resolved, repositoryRole.Mode)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	// The merged heads are read right before the launch, as every other read of the issue's
	// workspace reads them: a launch that cannot read them fails, as one whose repository cannot be
	// read does, rather than have its pod's read count a merged pull request's final head as work
	// the replacement took.
	if s.mergedHeads != nil {
		if spec.MergedHeads, err = s.mergedHeads(ctx, c.Issue); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the merged heads of %s: %w", c.Token, err)
		}
	}
	spec.IssueTrailer = s.issueTrailer(spec.Repository, c.Issue)
	if reviews && s.reviewCommits != nil && !spec.Repository.IsZero() {
		spec.ReviewRepository, spec.ReviewHead, spec.ReviewBase, err = s.reviewCommits(ctx, c.Issue, c.Role, c.Token, c.OwedStartSince())
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the commits %s reviews: %w", c.Token, err)
		}
	}
	// Every launch, not only a claim's first: a claim resumed, relaunched or recovered on this host
	// may have no workspace here — its issue ran in another runtime's pods before, or its tree's
	// linger removed it — and a pane cannot start without one. Provisioning checks out the issue's
	// branch legion/<KEY> when GitHub has it, so whatever the claim pushed is there.
	var reviewerEnv map[string]string
	if s.hostWorkspaces && s.ensureWorkspace != nil && !spec.Repository.IsZero() {
		if err := s.ensureWorkspace(ctx, c.Issue, spec.Repository, spec.DefaultBranch); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the workspace of %s: %w", c.Token, err)
		}
		if reviews {
			if reviewerEnv, err = s.reviewerEnvironment(ctx, c, spec); err != nil {
				return runtime.SpawnSpec{}, err
			}
		}
	}
	architect, err := s.ownerOf(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	addressing := addressingFragment(s.project, c, architect, spec.Repository, spec.DefaultBranch, s.ownersOf(resolved.app, c.Role), corrected)
	// An owner writes a plan, whose steps name the roles this sentence lists (OwnsPlan), and whose
	// own roles name the listed models the next sentence gives; both stand before the tree
	// architect's design-gate line, and the production check line ends every architect's
	// addressing.
	if OwnsPlan(c) {
		addressing += " " + DeploymentRolesFragment(s.roles) + " " + ModelsFragment(s.models)
	}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		addressing += " " + DesignGateFragment(s.designSteps)
	}
	if c.Role == claim.RoleArchitect {
		addressing += " " + ProductionCheckFragment(s.productionCheck)
	}
	spec.Prompt = runtime.PromptParts{
		RolePromptPaths:            promptPaths,
		RepositoryRole:             repositoryRole.Text,
		Addressing:                 addressing,
		DeploymentInstructionsPath: s.instructions,
	}
	if OwnsPlan(c) {
		spec.Prompt.PlanGuidancePath = s.planGuidance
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
	// failed mint of it fails the launch. Every role's — Legion's six and each role the deployment
	// defines — is the table the push step of `legion jj` reads to set the author of a commit a push
	// sends from the role its Legion-Role trailer names, where the step's rules let it
	// (runtime.RoleIdentitiesVariable): an issue's roles share one working copy, so a commit's author
	// may be another role's App. The table is built with the claim's own identity for its own App's
	// roles and with one resolution of the other App's (roleIdentities); when the other App's
	// identity cannot be resolved, the launch goes on with a table of its own App's roles alone, and
	// a commit whose trailer names a role left out keeps its author. A launch whose context ended
	// during that resolution fails, as one whose context ended during the claim's own mint does:
	// that is no failure of the other App. The controller's launch (controllerSpawnSpec) asks for no
	// identity and carries no table.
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
	// After the git identity, which replaces spec.Env rather than merging into it: the review
	// role's launch inputs are merged into whatever map the launch holds by then. The stall limits
	// are merged after the fork, onto every launch (SpawnSpec).
	maps.Copy(spec.Env, reviewerEnv)
	return spec, nil
}

// reviewerEnvironment prepares the recorded objects and supplies the optional verified reader's
// launch inputs. Ordinary Git keeps the runtime's normal PATH and configuration.
func (s specs) reviewerEnvironment(ctx context.Context, c supervise.Claim, spec runtime.SpawnSpec) (map[string]string, error) {
	var executable string
	if s.prepareReview != nil && spec.ReviewHead != "" {
		executable = s.reviewGit
		if executable == "" {
			return nil, fmt.Errorf("prepare review of %s: review requires a compiled Git executable; set LEGION_GIT_PATH to its absolute path", c.Token)
		}
		if err := s.prepareReview(ctx, c.Issue, spec.Repository, spec.ReviewRepository, executable, spec.ReviewBase, spec.ReviewHead); err != nil {
			return nil, fmt.Errorf("prepare review of %s: %w", c.Token, err)
		}
	}
	return map[string]string{
		workspace.ReviewHeadEnv:    spec.ReviewHead,
		workspace.ReviewBaseEnv:    spec.ReviewBase,
		workspace.ReviewGitExecEnv: executable,
	}, nil
}

// recordedReviewPR reads the pull request whose head a claim of role reviews: that of the claim's
// stored run, the run token runs, or last ran, at the issue's generation (record.Store.RunOfClaim),
// provided that run's step runs as role. A run of another role reviews no head (reviews false). A
// task with a run never borrows a sibling's pull request. An ended run keeps the pull request it
// held while open, except that a custom review step before its task's implementer may follow that
// task's own later pull request after its headless run ends. A claim with no run at that generation
// reads the issue's merge pull request (record.Store.MergePullRequestRow). pr is nil where the store
// records no pull request. While no pull request is recorded, a role of type review that the
// deployment or the issue's plan defines (the plan's type decides for a name both define) reviews
// no head at its own step before its task's implementer step, where its claim runs no run, and for
// an issue with no record. Its own step after that implementer step reviews the pull request that
// the implementer opened (followsItsImplementer), so it is refused a launch with none, as the
// built-in reviewer is in every state. Where neither the built-in reviewer's run nor its issue
// records a pull request, it reviews the one the review round of its task judges, a pull request
// the issue links, on whatever branch (workflow's Engine.ReviewedPullRequest). Where the pull
// request so read is not open, the built-in reviewer reviews the one its tree's architect assigned
// it instead (assignedReviewPR), and assigned says so. Its reads are of one snapshot of the
// record, at repeatable read. Both reviewHead and reviewCommits read it, so the head that fences
// delivery is the head the launch reviews.
func (w *workflowRuntime) recordedReviewPR(ctx context.Context, issue string, role claim.Role, token claim.Token) (pr *record.PullRequest, reviews, assigned bool, err error) {
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		pr, reviews, assigned = nil, false, false
		read, err := w.runReviewPR(ctx, tx, issue, role, token)
		if err != nil {
			return err
		}
		pr, reviews = read.pr, read.reviews
		if role != claim.RoleReviewer || !reviews {
			return nil
		}
		if pr == nil && read.held != nil {
			if pr, err = w.engine.ReviewedPullRequest(ctx, tx, *read.held, read.run, read.ran); err != nil {
				return err
			}
		}
		if pr != nil && pr.State == record.PullRequestOpen {
			return nil
		}
		pr, assigned, err = w.assignedReviewPR(ctx, tx, issue, pr)
		return err
	})
	if err != nil {
		return nil, false, false, fmt.Errorf("read the pull request head of %s: %w", issue, err)
	}
	return pr, reviews, assigned, nil
}

// runRead is runReviewPR's answer: the pull request of the claim's run, or of the issue's merge
// where the claim ran no run (ran), and whether the claim reviews a head, with the issue and the
// run it read them from, so the linked fallback (workflow's Engine.ReviewedPullRequest) reads
// neither again.
type runRead struct {
	pr      *record.PullRequest
	reviews bool
	held    *record.Issue
	run     record.Run
	ran     bool
}

// runReviewPR is recordedReviewPR's read of the pull request of the claim's run, in tx.
func (w *workflowRuntime) runReviewPR(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, token claim.Token) (runRead, error) {
	held, err := w.records.Issue(ctx, tx, issue)
	if err != nil {
		return runRead{}, err
	}
	read := runRead{held: held}
	if held != nil {
		if read.run, read.ran, err = w.records.RunOfClaim(ctx, tx, issue, held.Generation, token); err != nil {
			return runRead{}, err
		}
	}
	if !read.ran {
		if held != nil {
			if read.pr, err = w.records.MergePullRequestRow(ctx, tx, issue); err != nil {
				return runRead{}, err
			}
		}
		read.reviews = read.pr != nil || !claim.IsDeploymentRole(role)
		return read, nil
	}
	run := read.run
	if run.Role != role {
		return runRead{held: held, run: run, ran: true}, nil
	}
	if read.pr, err = w.records.PullRequestRowOfRun(ctx, tx, run.Ref); err != nil {
		return runRead{}, err
	}
	// A custom review before implementation can finish before any pull request exists. Once
	// its task advances, its idle launch can follow that task's subsequently opened pull request.
	// Later review runs retain their own binding, including an ended run that named none.
	if read.pr == nil && run.Mark == record.RunEnded && claim.IsDeploymentRole(role) && run.Ref.Kind() == record.PlaceStep {
		before, err := w.precedesItsImplementer(ctx, tx, issue, run.Ref.Generation(), run.Ref.Task().String(), run.Ref.Position())
		if err != nil {
			return runRead{}, err
		}
		if before {
			if read.pr, err = w.records.PullRequestRowOfTask(ctx, tx, run.Ref.Task()); err != nil {
				return runRead{}, err
			}
		}
	}
	read.reviews = read.pr != nil || !claim.IsDeploymentRole(role)
	if !read.reviews && run.Ref.Kind() == record.PlaceStep {
		read.reviews, err = w.followsItsImplementer(ctx, tx, issue, run.Ref.Generation(), run.Ref.Place().Task, run.Ref.Position())
	}
	return read, err
}

// assignedReviewPR is the pull request the built-in reviewer of issue reviews where the one its
// run selects, selected, is not open: the pull request its tree's architect assigned it
// (record.ReviewAssignment) while issue's merge pull request is not open and is still the one that
// assignment was written beside (its OwnPullRequest, 0 for none), else selected. assigned says
// whether it is the assignment. The assignment comes before a merged or closed row because an
// issue keeps that row until a clear of its generation, while the assignment route refuses an
// issue whose merge pull request is open (api's reviewAssign); an assignment written while issue
// had none is not read once that pull request opens and merges.
func (w *workflowRuntime) assignedReviewPR(ctx context.Context, tx pgx.Tx, issue string, selected *record.PullRequest) (pr *record.PullRequest, assigned bool, err error) {
	own, err := w.records.MergePullRequestRow(ctx, tx, issue)
	if err != nil || (own != nil && own.State == record.PullRequestOpen) {
		return selected, false, err
	}
	assignment, err := w.records.ReviewAssignmentOf(ctx, tx, issue)
	if err != nil || assignment == nil {
		return selected, false, err
	}
	ownNumber := 0
	if own != nil {
		ownNumber = own.Number
	}
	if assignment.OwnPullRequest != ownNumber {
		return selected, false, nil
	}
	assignedPR := assignment.PullRequest()
	return &assignedPR, true, nil
}

// followsItsImplementer says whether the step at position of task, in the plan of issue at
// generation, stands after that task's implementer step.
func (w *workflowRuntime) followsItsImplementer(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, position int) (bool, error) {
	planned, err := w.records.Plan(ctx, tx, issue, generation)
	if err != nil || planned == nil {
		return false, err
	}
	steps := planned.Steps[task]
	at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Role == string(claim.RoleImplementer) })
	return at >= 0 && position > steps[at].Position, nil
}

// precedesItsImplementer distinguishes a headless preliminary review whose task has advanced from
// a review of code after implementation. A plan with no implementer gives neither relation.
func (w *workflowRuntime) precedesItsImplementer(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, position int) (bool, error) {
	planned, err := w.records.Plan(ctx, tx, issue, generation)
	if err != nil || planned == nil {
		return false, err
	}
	current, found := planned.TaskOf(task)
	if !found || current.Place.Rank() <= (record.TaskPlace{Kind: record.PlaceStep, Position: position}).Rank() {
		return false, nil
	}
	steps := planned.Steps[task]
	at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Role == string(claim.RoleImplementer) })
	return at >= 0 && position < steps[at].Position, nil
}

// reviewHead reads the local record to fence delivery to a review claim (supervise's
// Deps.ReviewHead): the head selected by recordedReviewPR, including its preliminary-review
// exception. It answers "" for a run of another role or a missing pull request, and does not call
// GitHub.
func (w *workflowRuntime) reviewHead(ctx context.Context, issue string, role claim.Role, token claim.Token) (string, error) {
	pr, _, _, err := w.recordedReviewPR(ctx, issue, role, token)
	if err != nil || pr == nil {
		return "", err
	}
	return pr.HeadSHA, nil
}

// reviewCommits is the head selected by recordedReviewPR, the base tip GitHub answers for it
// (readReviewBase) and the repository of that pull request, which holds both, for a launch raised
// at raised (supervise.Claim.OwedStartSince), the zero time where the claim records none. It
// answers "" and "" for a run of another role, and for a custom review role with no recorded pull
// request except at its own step after its task's implementer step. Every other missing pull
// request is refused.
func (w *workflowRuntime) reviewCommits(ctx context.Context, issue string, role claim.Role, token claim.Token, raised time.Time) (reviewed ghrepo.Repository, head, base string, err error) {
	pr, reviews, assigned, err := w.recordedReviewPR(ctx, issue, role, token)
	if err != nil || !reviews {
		return ghrepo.Repository{}, "", "", err
	}
	if pr == nil {
		return ghrepo.Repository{}, "", "", fmt.Errorf("no pull request is recorded for %s, and no review of a pull request is assigned to it: %w", issue, supervise.ErrNoReviewPullRequest)
	}
	if reviewed, err = ghrepo.Parse("the reviewed pull request's repository", pr.Repo); err != nil {
		return ghrepo.Repository{}, "", "", err
	}
	base, err = w.readReviewBase(ctx, *pr, assigned, raised)
	return reviewed, pr.HeadSHA, base, err
}

// firstMessageKeepEnds is when the keep of the first message that gave c its claim ends
// (supervise.Deps.FirstMessageKeepEnds): firstMessageKeepBound after the first-message start
// (record.SuperviseRequest.FirstMessage) was queued, where that start is c's newest
// (supervise.Claim.LastStartRow), of the run c's issue stands in, and still queued: the outbox holds
// it until its message starts a turn of the claim or the keep ends (awaitFirstMessageTurn), so
// while it is queued the claim's launch is that start's, before the role's step, whose start runs
// behind it (record's outboxInOrder). The zero time answers every other claim: one no start gave,
// one whose newest start is a step's, a production check's look or any other start, one whose
// first-message start has finished, and one whose issue has left that start's run, a next change
// among them (record.RunKey). The bound is measured from the row's created_at, as the outbox
// measures it.
func (w *workflowRuntime) firstMessageKeepEnds(ctx context.Context, c supervise.Claim) (time.Time, error) {
	var ends time.Time
	if c.LastStartRow == 0 {
		return ends, nil
	}
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		run, err := w.records.RoleRun(ctx, tx, c.Token, *issue, c.Role)
		if err != nil {
			return err
		}
		for _, queued := range run.Queued {
			if queued.ID == c.LastStartRow && queued.Request.Op == "start" && queued.Request.FirstMessage {
				ends = queued.QueuedAt.Add(firstMessageKeepBound)
			}
		}
		return nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("read the first-message start of %s: %w", c.Token, err)
	}
	return ends, nil
}

// roleIdentities is the table of every role's identity a launch of c carries
// (runtime.RoleIdentitiesVariable), given app and own, the App c's role acts as on its issue and
// c's own identity: Legion's roles, each role the deployment defines (s.deployed) and c's own
// role, by the App each acts as on c's issue (appauth.RoleApps.Of, which reads the issue's plan for
// a role that is none of Legion's, since the plan wins over the deployment for a name it defines).
// A role of the plan that names no role of the deployment and is not c's own is left out. A role
// of c's own App takes own, since one App commits as one identity, and asks nothing more. The
// other App's roles take that App's identity, resolved once for all of them (otherAppIdentity).
// When it cannot be resolved, the table leaves them out and the daemon logs one warning naming c,
// that App and the error, so a failed mint of one App's lease fails no launch of the other App's
// role, and the push step leaves the author of a commit whose trailer names a role left out as it
// is. A resolution that failed once ctx had ended is the launch's own end rather than the other
// App's failure: it is the error, and nothing is logged. A read of the plan that fails is the
// error too, as it is for the launch's own resolution of c's role (resolveClaimRole).
func (s specs) roleIdentities(ctx context.Context, c supervise.Claim, repository ghrepo.Repository, app appauth.AppRole, own runtime.GitIdentity) (map[claim.Role]runtime.GitIdentity, error) {
	apps := roleApps(s.deployed, s.planRole)
	roles := claim.InRoleOrder(slices.AppendSeq(slices.Clone(claim.Roles), maps.Keys(s.deployed)))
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
		s.logger().Warn("legion launch carries no identity of the other App's roles: its role identities hold its own App's roles alone",
			"claim", c.Token, "app", otherApp, "error", err)
	}
	return identities, nil
}

// logger is log, or the default logger where it is nil.
func (s specs) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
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

// stalePluginInstall is spec.Plugins for c's launch (LEGION-164): the daemon's resolved pair,
// with Contract already api.DaemonAPIVersion, iff the launch runs on Oh My Pi, the runtime is
// Kubernetes, and either c has registered a session whose recorded contract differs from this
// daemon's, or c's launch follows a forget whose resume the runtime refused in a kept pod that
// cannot show its Oh My Pi takes --resume-in-cwd (supervise.SessionLossResumeDirectoryUnknown) —
// never for another launch that is not replacing a process on another plugin contract, and never
// when the daemon knows no pair (s.plugins nil, the degraded mode). A fresh copy, so a caller
// mutating one launch's spec never reaches another's.
//
// The fresh agent of that forget records no session yet, and the kept pod's image carries an
// older plugin: its launch installs the pair (runtime.SpawnSpec.InPlaceOfResume), so it registers
// on this daemon's contract and no stale-plugin relaunch, a Resume the runtime would refuse again,
// follows it.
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
	if runtime.Of(backend) == runtime.BackendClaude || s.runtimeName != "kubernetes" || s.plugins == nil {
		return nil
	}
	if (c.Session == "" || c.PluginContract == api.DaemonAPIVersion()) && c.SessionLost != supervise.SessionLossResumeDirectoryUnknown {
		return nil
	}
	install := *s.plugins
	return &install
}

// controllerSpawnSpec is the daemon's controller's launch (`controller: daemon`): its role part and
// the headless part; as its addressing the design-gate steps the project gates, then the reach
// its GitHub App gives it as a sentence of its own (RepositoriesSentence, which also says when
// its App is installed on no owner, so that it has no GitHub owner) and, when it names any, its
// Slack channels; then the deployment instructions and the launch secrets. It names no watched
// workflow: the daemon sends each failed run of one to its alert route itself, so the controller
// hears none. The operator's controller (`legion controller start`) is told the steps and the
// reach the daemon answers the same way, and never channels, since only the daemon's may have
// channels (config.checkSlackChannels). The channels reach its environment as
// LEGION_SLACK_CHANNELS from the runtime (sandbox.Options.ControllerSlackChannels), which compares
// them with the list a running controller was launched under and relaunches it when they change; a
// spec cannot set that variable.
// It has no repository and no git identity, nor the table of every role's identity
// (runtime.RoleIdentitiesVariable): the controller works Dispatch, never a checkout, and commits
// and pushes nothing, so it stamps no issue key into a commit either (runtime.SpawnSpec.IssueTrailer,
// which validateControllerShape refuses on a controller's spec). It runs in no experiment and is
// told no variant instructions whatever the modes are: an experiment's unit is a tree or an
// issue of one, and the controller runs in neither. Its harness and the App whose reach its
// addressing names are its role's resolution, as every launch's are (resolveClaimRole): Oh My Pi,
// since worker_backends cannot name the controller (config refuses the entry), and the App
// appauth.AppRoleFor names for it.
//
// The stall limits reach it from SpawnSpec, after the fork, as they reach a worker's launch
// (stallLimitVariables). Once it has resolved its role, it reads its project's default
// repository's role file (repositoryRole), whose mode decides which of Legion's controller text
// it keeps (ControllerPromptPaths) and whose text follows that.
func (s specs) controllerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if s.prompts == nil {
		return runtime.SpawnSpec{}, errors.New("the daemon prompt bundle was not constructed at boot")
	}
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	repositoryRole, err := s.repositoryRole(ctx, c, ghrepo.Repository{}, "")
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	paths, err := ControllerPromptPaths(s.prompts, true, repositoryRole.Mode)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	addressing := DesignGateFragment(s.designSteps) + " " + RepositoriesSentence(s.ownersOf(resolved.app, c.Role))
	if len(s.slackChannels) > 0 {
		addressing += " " + SlackChannelsFragment(s.slackChannels)
	}
	return runtime.SpawnSpec{
		Env:     map[string]string{},
		Secrets: maps.Clone(s.secrets),
		Backend: runtime.Backend(resolved.def.Backend),
		Prompt: runtime.PromptParts{
			RolePromptPaths:            paths,
			RepositoryRole:             repositoryRole.Text,
			Addressing:                 addressing,
			DeploymentInstructionsPath: s.instructions,
		},
	}, nil
}

// ControllerPromptPaths is the controller's role text for its launch, headless the daemon's own
// and otherwise the operator's in a terminal, as its repository role file's mode says: Legion's
// whole text under prompts.Overlay, and under prompts.Replace only its Working with Legion
// section, which the file takes the rest's place of. `legion controller start` reads it too.
func ControllerPromptPaths(composer *prompts.Composer, headless bool, mode prompts.RepositoryRoleMode) ([]string, error) {
	if mode == prompts.Replace {
		return composer.ControllerWorkingWithLegion(headless)
	}
	return composer.ControllerPromptPaths(headless)
}

// rolePromptPaths is the role prompt of c, whose role resolved to resolved (resolveClaimRole), as
// mode, the mode of its repository's role file (repositoryRole), says. It keeps an explicit
// operator prompt as a narrow test override, which replaces the prompt alone. Every ordinary claim
// uses role prompts below the daemon's state directory: Legion's roles the parts boot snapshotted
// (prompts.New), composed for it (prompts.Composer.Compose), and a built-in step role that
// `role_prompt_files` configures the daemon's copy of that file in place of its job text
// (prompts.Composer.ComposeStepWithPrompt); a role the plan of c's issue defines the claim's own
// copy of the plan's prompt (writePlanRolePrompt) between the shared pod and common guidance
// (prompts.Composer.ComposeStep); and a role the deployment defines the daemon's copy of its
// prompt file (config.RolePromptCopy, which boot writes and each launch reads again first:
// instructionsCopies) in that same place. A role of Legion's whose repository role file says
// `mode: replace` keeps only its composition's Working with Legion section
// (prompts.Composer.WorkingWithLegion), configured or not: the file takes the place of the job
// text, `role_prompt_files`' included. Whose definition the name takes is the resolution's: a
// deployment that took the name of a role a plan in force defines leaves that issue the plan's
// role, until a version of the plan changes it. A role nobody defines is refused, naming the issue
// and the role, with no prompt.
func (s specs) rolePromptPaths(c supervise.Claim, resolved claimRole, mode prompts.RepositoryRoleMode) ([]string, error) {
	switch resolved.source {
	case stepplan.SourceLegion:
		return s.overridden(c, func() ([]string, error) {
			compose := s.prompts.Compose
			if mode == prompts.Replace {
				compose = s.prompts.WorkingWithLegion
			} else if _, configured := s.rolePromptFiles[c.Role]; configured {
				return s.prompts.ComposeStepWithPrompt(c.Role, config.RolePromptCopy(s.stateDir, c.Role)).RolePromptPaths, nil
			}
			parts, err := compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
			return parts.RolePromptPaths, err
		})
	case stepplan.SourcePlan:
		return s.overridden(c, func() ([]string, error) {
			file, err := writePlanRolePrompt(s.stateDir, c.Token, resolved.prompt, s.paneModes)
			if err != nil {
				return nil, err
			}
			return s.prompts.ComposeStep(file).RolePromptPaths, nil
		})
	case stepplan.SourceDeployment:
		return s.overridden(c, func() ([]string, error) {
			return s.prompts.ComposeStep(config.RolePromptCopy(s.stateDir, c.Role)).RolePromptPaths, nil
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
	return addressingFragment(project, c, architect, repo, defaultBranch, owners, nil), nil
}

// addressingFragment is the sentence that tells an agent where it and its peers are reached: its
// own role topic, the topic of architect, and the project controller's, spelled from the tokens so
// the model never hand-encodes one; then, when repo is not the zero repository, the issue's own
// repository and default branch and the reach its role's own App gives it (RepositoriesClause) —
// left off entirely for a daemon that runs no workflow, whose claims name no repository.
//
// architect is the architect that owns c (specs.ownerOf): its tree's architect for a claim on the
// tree root, and for a claim on any other issue the end of the owner walk read at the launch. The
// architect of such an issue, a sub-architect, owns that issue itself, so its architect is the one
// above it, and the sentence names it that way.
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
// corrected is what a correction of the issue's repository left on its record, and nil for an
// issue no correction has reached. Where there is one, the issue's own repository sentence is
// followed by the correction's three: that the daemon changed the repository, and when; that the
// issue's branch and its pull request stay on the repository the issue left; and that the work
// is on the new repository now. They are rendered at every launch of the issue from then on, so
// the correction stays in the system prompt for the life of the issue, and no claim turns them
// off: the branch and the pull request of that issue are on the old repository for ever.
//
// A correction that left open pull requests behind (RepositoryCorrection.PullRequests) adds, for
// each of them, a sentence that names it and the repository it is open on, and then one that says
// the daemon applies none of their GitHub events to the issue. They are the whole of what a role
// is told about them: no notice is sent, and the state serves none of them, since a pull request a
// correction left is in neither the issue's set nor its merge (record.Store.LeftPullRequests); it
// shows the correction itself (api.Issue.RepoBefore).
func addressingFragment(project string, c supervise.Claim, architect claim.Token, repo ghrepo.Repository, defaultBranch string, owners []string,
	corrected *RepositoryCorrection) string {
	owner := "the architect that owns your issue is"
	if c.Role == claim.RoleArchitect && !claim.IsTreeRoot(c.Issue, c.Tree) {
		owner = "the architect above you is"
	}
	fragment := fmt.Sprintf("Legion addressing: your role topic is `%s%s`; %s `%s%s`; "+
		"the project's controller is `%s%s`; a sibling role on your issue is your topic with the trailing `-<role>` replaced.",
		notify.RoleTopicPrefix, c.Token, owner, notify.RoleTopicPrefix, architect, notify.RoleTopicPrefix, claim.ControllerToken(project))
	// The agent a launch after a forget starts is a fresh session on a claim that had one: nothing in
	// it says an earlier session existed, so it would read an empty transcript as a fresh start and
	// redo work that is already pushed (dispatch://INFRA-714 R8). A session the launcher could not
	// look up was not deleted, and a store may hold it still, so its words say neither that it was
	// lost nor that no store holds it.
	const readFirst = "Read your issue and the committed handoffs in your workspace before you continue. " +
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
	case supervise.SessionLossProfileChanged:
		fragment += fmt.Sprintf(" Legion's role instructions changed since this Claude Code claim's last launch, and a resumed Claude Code session keeps the system prompt "+
			"of its earlier launch, so the launch left the session %q behind and this is a new session on your role's current instructions: "+
			"the turns, tool calls and subagents of your earlier work are not in it, and only what you pushed and committed survives. ", c.Abandoned.Session) + readFirst
	case supervise.SessionLossResumeDirectoryUnknown:
		fragment += fmt.Sprintf(" The pod you run in, which an earlier release made on another worker image, cannot show that its Oh My Pi resumes a session in its launch directory, "+
			"so the session %q this claim recorded was not resumed: it could have run in the directory it was saved in rather than this workspace. "+
			"The session and the workspace's files are kept, but this is a new session: the turns, tool calls and subagents of your earlier work are not in it, "+
			"and you know only what the workspace, your pushes and Dispatch hold. ", c.Abandoned.Session) + readFirst
	default:
		fragment += " The session this claim recorded was found in no session store, so this is a new session: " +
			"the turns, tool calls and subagents of your earlier work are gone, and only what you pushed and committed survives. " + readFirst
	}
	if c.AgentResumeGeneration != 0 && c.AgentResumeGeneration == c.Generation {
		branch := c.Pending.BranchOf(c.Issue)
		fragment += fmt.Sprintf(" This launch has Oh My Pi resume the session %q by its id itself. The pod's launcher is older than this release and did not read "+
			"when that session was last written, so its word that your workspace was not recreated was not checked: your workspace may have been recreated "+
			"since the session last ran. If it was, it holds what was pushed to %s (the repository's default branch if nothing was), and anything you had not "+
			"pushed is gone. Before you continue, check the workspace against what you remember doing, and read the last handoff recorded on %s again with "+
			"`dispatch handoff-read --issue %s --phase <word>`; Dispatch keeps it, whatever the workspace holds.",
			c.Session, branch, c.Issue, c.Issue)
	}
	if repo.IsZero() {
		return fragment
	}
	fragment += " " + fmt.Sprintf("Your issue's repository is %s (default branch %s); %s",
		repo.String(), defaultBranch, RepositoriesClause(owners))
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
	switch len(corrected.PullRequests) {
	case 0:
		return fragment
	case 1:
		left := corrected.PullRequests[0]
		return fragment + " " + fmt.Sprintf("The pull request %s#%d is open on %s. "+
			"The daemon does not apply GitHub events of that pull request to this issue.", left.Repo, left.Number, left.Repo)
	}
	for _, left := range corrected.PullRequests {
		fragment += " " + fmt.Sprintf("The pull request %s#%d is open on %s.", left.Repo, left.Number, left.Repo)
	}
	return fragment + " The daemon does not apply GitHub events of those pull requests to this issue."
}

// RepositoryCorrection is what a correction of an issue's repository left on its record
// (record.Issue.RepoCorrection: the repository the issue left and the moment the daemon applied
// that correction) and the pull requests that correction left open on a repository the issue has
// left (PullRequests), where the record holds any. A caller holds a correction or nil, and nil is
// an issue no correction has reached.
type RepositoryCorrection struct {
	record.RepositoryCorrection
	// PullRequests is each of the issue's recorded pull requests that is open on a repository the
	// issue no longer works (record.Store.LeftPullRequests), in the order of their repositories and
	// numbers, and none otherwise: no pull request recorded there, or each merged or closed.
	PullRequests []LeftPullRequest
}

// LeftPullRequest is an issue's open pull request on a repository the issue has left: the
// repository the record holds for it (record.PullRequest.Repo) and its number. A correction
// moves the issue's record alone, so the pull request's row keeps the repository it was opened
// on, and the daemon matches every GitHub fact to an issue by the repository the record names
// now (workflow's ownPullRequest and issueForBranch): no fact of this pull request reaches the
// issue any more. It is in neither the issue's set nor its merge, so the state serves none of it
// (it shows the correction, api.Issue.RepoBefore), and a role reads it from the next task
// (addressingFragment) rather than losing it unseen.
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
// installed on the owners a, b, and its token reaches only the repositories of your work there."
// owners are the owner accounts of the role's own App that a repository of the project's live
// records is of, lowercased and sorted (specs.appOwners). Every token the daemon mints names the
// repositories of the task it serves — a role's, its issue's and those of its issue's pull
// requests, an architect's those of its tree, the controller's the project's — so the clause
// tells the agent the accounts it acts on and that nothing else of them is reached; its own
// issue's repository is named before this clause.
//
// It names no repository list: the repositories of a role's work move as its issue's pull
// requests do, and its gh bundle holds a directory per owner of one of them.
//
// An App installed on no such owner is told so plainly, with the GitHub owner the role has, none:
// a clause that named nothing would read as one the daemon failed to fill, and a controller whose
// review App reaches no repository of the project is launched on an empty gh bundle
// (runtime.ErrNoGitHubOwner), so this clause is what tells it that its gh acts as nobody.
func RepositoriesClause(owners []string) string {
	if len(owners) == 0 {
		return "your role's GitHub App is installed on no owner, so you have no GitHub owner and its token reaches no repository."
	}
	if len(owners) == 1 {
		return "your role's GitHub App is installed on the owner " + owners[0] + ", and its token reaches only the repositories of your work there."
	}
	return "your role's GitHub App is installed on the owners " + strings.Join(owners, ", ") + ", and its token reaches only the repositories of your work there."
}

// RepositoriesSentence is RepositoriesClause as a sentence of its own, for the controller's
// addressing, which follows the design gate steps' sentence. The controller works Dispatch and
// no checkout, so it is told the reach without an issue's repository before it.
func RepositoriesSentence(owners []string) string {
	clause := RepositoriesClause(owners)
	return strings.ToUpper(clause[:1]) + clause[1:]
}

// DesignGateFragment is the sentence a tree's root architect is told after its addressing, and
// the controller as its launch addressing: the design-gate steps this deployment gates, in the
// order it gates them, each in backticks, which is the "Design gate steps" line the shared role
// prompts read. A deployment that gates no step is told so by name, since a line that named
// nothing would read as a line the daemon failed to fill. What each step asks of the architect,
// and which document each records, is in the root architect's role prompt.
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
// the architect prompt reads: where it names a role, the architect writes one `after_merge`
// check for that check in each Verification document it writes, while the issue is open, since a
// closed issue takes no new document; where it reads `off`, it writes none (dispatch://INFRA-175
// R7). A root architect is told it after the design gate steps, and a sub-architect, which is
// told no steps, after its addressing. The controller writes no Verification document and is
// told nothing of it.
func ProductionCheckFragment(check claim.Role) string {
	return "Production check: " + config.Project{ProductionCheck: check}.ProductionCheckWord() + "."
}

// DeploymentRolesFragment is the sentence an owner is told after its addressing (OwnsPlan): the roles
// a step of its plan may name, each with the type of its step — Legion's five in the order of the
// line (BuiltinRolesInOrder), then each role the deployment defines (roles, config.Config.Roles) in
// the file's order, `<name> (<type>)`, with ` with the model <model>` where the role's settings give
// one, the model its agent starts with. It is exported for the rigs under packages/pi-legion,
// which restate it, as AddressingFragment is.
func DeploymentRolesFragment(roles []config.Role) string {
	builtin := stepplan.BuiltinRolesInOrder()
	entries := make([]string, 0, len(builtin)+len(roles))
	for _, role := range builtin {
		entries = append(entries, fmt.Sprintf("%s (%s)", role.Name, role.Type))
	}
	for _, role := range roles {
		entry := fmt.Sprintf("%s (%s)", role.Name, role.Type)
		if role.Model != "" {
			entry += " with the model " + role.Model
		}
		entries = append(entries, entry)
	}
	return "The roles of this deployment, each with the type of its step: " + strings.Join(entries, ", ") + "."
}

// ModelsFragment is the sentence an owner is told after the roles of its deployment
// (DeploymentRolesFragment), before the design gate's line and the production check's
// (workerSpawnSpec): the models a role of its plan can name, the deployment's listed models
// (config.Config.ListedModels) in their order, or, where it lists none, that a role of its plan
// names none and starts on the default model.
func ModelsFragment(models []string) string {
	if len(models) == 0 {
		return "This deployment lists no model, so a role of your plan names none and starts on the default model."
	}
	return "The models of this deployment, which a role of your plan can name: " + strings.Join(models, ", ") + "."
}

// SlackChannelsFragment names the project's Slack channels, the list the controller answers
// mentions from: its plugin subscribes to each one's mention topic itself, while the session holds
// the controller role, so the model subscribes to nothing. The controller prompt says which
// requests to act on.
func SlackChannelsFragment(channels []string) string {
	named := make([]string, 0, len(channels))
	for _, channel := range channels {
		named = append(named, "`"+channel+"`")
	}
	return "Slack channels: " + strings.Join(named, ", ") +
		": your session hears each one's app mentions while it holds the controller role; answer each in its thread, " +
		"and nothing from any other channel."
}
