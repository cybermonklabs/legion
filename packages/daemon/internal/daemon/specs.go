package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ supervise.Specs = specs{}

type specs struct {
	stateDir                string
	project                 string
	paneModes               paneuser.Modes
	instructions            string
	copies                  *instructionsCopies
	planGuidance            string
	secrets                 map[string]string
	modelKeyCommand         string
	prompts                 *prompts.Composer
	commandPrompts          *prompts.Composer
	gitBase                 string
	models                  []string
	planRole                planRoleReader
	variants                func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error)
	designSteps             []record.DesignStep
	commitIssueTrailerRepos []ghrepo.Repository
	same                    func(a, b string) bool
	identity                func(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	knownIdentity           func(app appauth.AppRole) (runtime.GitIdentity, bool)
	log                     *slog.Logger
	repository              func(ctx context.Context, issue string) (launchRepository, error)
	currentRepository       func(ctx context.Context, repo ghrepo.Repository) ghrepo.Repository
	appOwners               func(appauth.AppRole) []string
	owner                   func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
	runtimeName             string
	plugins                 *runtime.PluginInstall
	backendFor              func(claim.Role) runtime.Backend
	agentRole               func(claim.Role) bool
	agentRun                func(claim.Token, uint64) bool
	runtime                 runtime.Runtime
	way                     agentWay
	oldPods                 *sync.Map
	codexIssues             *codexIssuePolicy
	hostWorkspaces          bool
	ensureWorkspace         func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
	prepareReview           func(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error
	reviewGit               string
	reviewFetchRepo         func(ghrepo.Repository) ghrepo.Repository
	roleFile                func(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error)
	controllerRoleFile      func(ctx context.Context) (prompts.RepositoryRole, error)
	repositoryRoles         func(ctx context.Context, repo ghrepo.Repository, branch string) ([]stepplan.PlanRole, error)
	mergedHeads             func(ctx context.Context, issue string) ([]string, error)
}

func (s specs) ownersOf(app appauth.AppRole) []string {
	if s.appOwners == nil {
		return nil
	}
	return s.appOwners(app)
}

func (s specs) currentRepositoryOf(ctx context.Context, repo ghrepo.Repository) ghrepo.Repository {
	if s.currentRepository == nil {
		return ghrepo.Repository{}
	}
	return s.currentRepository(ctx, repo)
}

func (s specs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	kept, err := s.codexIssues.checkClaim(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	if kept {
		cfg := s.codexIssues.cfg
		s.backendFor = func(role claim.Role) runtime.Backend {
			return cfg.BackendForIssue(c.Issue, role)
		}
	}
	s.copies.refresh(ctx)
	s.way = s.wayOfStart(ctx, c)
	var spec runtime.SpawnSpec
	if c.Role == claim.RoleController {
		spec, err = s.controllerSpawnSpec(ctx, c)
	} else {
		spec, err = s.workerSpawnSpec(ctx, c)
	}
	if err != nil {
		return runtime.SpawnSpec{}, appauth.LaunchFailure(err)
	}
	spec.KeepIssueVolume = kept
	runsProgram := s.runsAgentProgram(c, spec.Backend)
	if s.modelKeyCommand != "" && (spec.Backend == runtime.BackendClaude || spec.Backend == runtime.BackendCodex && runsProgram) {
		if spec.Secrets == nil {
			spec.Secrets = make(map[string]string)
		}
		spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = s.modelKeyCommand
	}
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
	if runsProgram {
		spec.AgentProgram = runtime.Backends[runtime.Of(spec.Backend)].AgentProgram
	}
	return spec, nil
}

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

func (s specs) wayOfStart(ctx context.Context, c supervise.Claim) agentWay {
	programOf := agentPrograms(s.agentRole, s.backendFor)
	var way agentWay
	if task, exact := taskLaunchFrom(ctx); exact && task.Way != nil {
		way = *task.Way
	} else {
		way = nextAgentWay(programOf, s.runtime, c.Token, c.ServedRole())
	}
	if way.oldPod != "" && s.oldPods != nil {
		if told, _ := s.oldPods.Swap(c.Token, way.oldPod); told != way.oldPod {
			s.log.Info("taskway: the launcher of this pod is too old to run the role's program; this start goes the old way, and the role moves with its next start in a new pod",
				"claim", c.Token, "issue", c.Issue, "pod", way.oldPod, "program", programOf(c.ServedRole()))
		}
	}
	return way
}

func (s specs) runsAgentProgram(c supervise.Claim, backend runtime.Backend) bool {
	configured := s.way.program != "" && s.way.program == runtime.Backends[runtime.Of(backend)].AgentProgram
	ordered := s.agentRun != nil && s.agentRun(c.Token, c.Generation)
	return supervise.TaskByCommand(c, configured, ordered)
}

func (s specs) roleComposer(c supervise.Claim, backend runtime.Backend) (*prompts.Composer, error) {
	composer := s.prompts
	if s.runsAgentProgram(c, backend) {
		composer = s.commandPrompts
	}
	if composer == nil {
		return nil, errors.New("the daemon prompt bundle was not constructed at boot")
	}
	return composer, nil
}

func (s specs) backendPart(c supervise.Claim, backend runtime.Backend) (string, error) {
	info, err := runtime.LookupBackend(backend)
	if err != nil {
		return "", fmt.Errorf("the %s's backend: %w", c.Role, err)
	}
	if info.PromptPart == "" {
		return "", nil
	}
	composer, err := s.roleComposer(c, backend)
	if err != nil {
		return "", err
	}
	return composer.Part(info.PromptPart), nil
}

func (s specs) resolveRole(ctx context.Context, c supervise.Claim) (claimRole, error) {
	resolved, err := resolveClaimRole(ctx, s.planRole, s.backendFor, c.Issue, c.Role)
	if err != nil {
		return claimRole{}, fmt.Errorf("the role of %s: %w", c.Token, err)
	}
	// A start that carries no task keeps the program that the last start of this role had.
	s.serveByCommand(c, c.SessionRun.ServesAs, &resolved)
	return resolved, nil
}

func OwnsPlan(c supervise.Claim) bool {
	return claim.OwnsPlan(c.Role)
}

func (s specs) workerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	task, exact := taskLaunchFrom(ctx)
	spec := runtime.SpawnSpec{Env: map[string]string{}, Secrets: maps.Clone(s.secrets)}
	var resolved claimRole
	attests := exact && len(task.Definition.Attests) != 0
	if !exact {
		var err error
		resolved, err = s.resolveRole(ctx, c)
		if err != nil {
			return runtime.SpawnSpec{}, err
		}
	}
	var corrected *RepositoryCorrection
	if s.repository != nil && (!exact || !task.Outside) {
		read, err := s.repository(ctx, c.Issue)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the repository of %s: %w", c.Token, err)
		}
		spec.Repository, spec.DefaultBranch, corrected, spec.CurrentRepository = read.Repo, read.DefaultBranch, read.Corrected, read.Current
	}
	if exact {
		if task.Placement.Repository != "" {
			repo, err := ghrepo.Parse("task placement repository", task.Placement.Repository)
			if err != nil {
				return runtime.SpawnSpec{}, err
			}
			spec.Repository, spec.CurrentRepository = repo, s.currentRepositoryOf(ctx, repo)
		}
		if task.Worker == "" {
			task.Worker = c.Token
		}
		if task.usesTaskWorktree() {
			worktree := task.taskWorktree(c.Issue)
			spec.TaskWorktree = &worktree
		}
		if task.Placement.Workspace == "pod" && task.PodUID == "" {
			return runtime.SpawnSpec{}, fmt.Errorf("task workspace pod is unavailable: this runtime gives no task of %s a pod of its own, so the task would share the issue's working copy", c.Issue)
		}
		spec.TaskScope = task.Outside
		spec.TaskPodUID = task.PodUID
		spec.WaitForPodRound = task.Definition.Type == "production"
		if task.Outside {
			spec.DefaultBranch = task.DefaultBranch
		}
		var err error
		resolved, err = s.resolveTaskRole(ctx, c, task, spec.Repository, spec.DefaultBranch)
		if err != nil {
			return runtime.SpawnSpec{}, err
		}
		if attests || !claim.IsBuiltin(c.Role) && task.Definition.RolePrompt == nil {
			spec.RoleType = string(resolved.def.Type)
		}
		if task.PreparePod != nil {
			roleType := spec.RoleType
			spec.PrepareTaskPodStart = func(ctx context.Context, loc runtime.Locator) error {
				return task.PreparePod(ctx, loc, roleType)
			}
		}
	}
	if exact && task.Outside {
		scoped, err := s.scopesTaskRepository(ctx, c.Issue, spec.Repository)
		if err != nil {
			return runtime.SpawnSpec{}, err
		}
		if scoped {
			planned := appauth.Planned{Defines: resolved.source == stepplan.SourcePlan, Type: resolved.def.Type}
			profile, err := appauth.LeaseRoleFor(c.Role, planned)
			if err != nil {
				return runtime.SpawnSpec{}, err
			}
			spec.TaskRepositoryCredential = &runtime.TaskGitHubRole{App: string(resolved.app), Profile: profile}
		}
	}
	spec.ServesAs = resolved.servesAs
	commits := resolved.commits && !attests
	reviews := stepplan.ReviewWorker(c.Role, commits)
	spec.Model, spec.Backend = resolved.def.Model, runtime.Backend(resolved.def.Backend)
	spec.PlanRole = resolved.source == stepplan.SourcePlan
	spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: commits}
	repositoryRole, err := s.repositoryRole(ctx, c, spec.Repository, spec.DefaultBranch)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	attestingProducerRole := attests && resolved.commits
	promptPaths, err := s.rolePromptPaths(c, resolved, repositoryRole.Mode, attestingProducerRole)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	if !exact && s.mergedHeads != nil {
		if spec.MergedHeads, err = s.mergedHeads(ctx, c.Issue); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the merged heads of %s: %w", c.Token, err)
		}
	}
	issue := c.Issue
	if exact && task.Outside {
		issue = task.Snapshot.Issue
	}
	spec.IssueTrailer = s.issueTrailer(spec.Repository, issue)
	if exact {
		spec.ReviewHead = task.Placement.Revision
		reviewTask := taskUsesReviewRange(task.Definition)
		spec.ReviewTask = &reviewTask
		baseCommit := ""
		if reviewTask || !s.hostWorkspaces {
			for _, pull := range task.Snapshot.PullRequests {
				if pull.Number != task.Placement.PullRequest || !strings.EqualFold(pull.Repository, task.Placement.Repository) ||
					reviewTask && pull.Head != spec.ReviewHead {
					continue
				}
				baseCommit = pull.BaseCommit
				if reviewTask {
					spec.ReviewBaseRef = pull.Base
				}
				break
			}
		}
		if reviewTask && task.ConfirmedReviewBase != nil {
			baseCommit = *task.ConfirmedReviewBase
		}
		if reviewTask && task.ReviewComparison != nil {
			evidence, err := json.Marshal(task.ReviewComparison)
			if err != nil {
				return runtime.SpawnSpec{}, fmt.Errorf("encode the recorded review comparison: %w", err)
			}
			spec.ReviewComparison = string(evidence)
		}
		if len(baseCommit) == len(spec.ReviewHead) && commitid.Valid(baseCommit) {
			spec.ReviewBase = baseCommit
			spec.ReviewCheckoutOnly = !reviewTask
		}
	}
	var reviewerEnv map[string]string
	if s.hostWorkspaces && s.ensureWorkspace != nil && !spec.Repository.IsZero() {
		if err := s.ensureWorkspace(ctx, c.Issue, spec.Repository, spec.DefaultBranch); err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the workspace of %s: %w", c.Token, err)
		}
		if reviews || exact && spec.ReviewHead != "" {
			if reviewerEnv, err = s.reviewerEnvironment(ctx, c, spec); err != nil {
				return runtime.SpawnSpec{}, err
			}
		}
	}
	retro := exact && task.generatedRetro(c.Role)
	architect, err := s.ownerOf(ctx, c, retro)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	reach := ""
	if s.runtimeName != "kubernetes" {
		reach = RepositoriesClause(s.ownersOf(resolved.app))
	}
	addressing := addressingFragment(s.project, c, architect, retro, spec.Repository, spec.DefaultBranch, reach, corrected)
	if attestingProducerRole {
		addressing += " Check the assigned work at the revision in your task. Report the full revision and a pass or fail verdict."
		if !attestsWithImplementationRole(task.Definition, task.Definition.Type) &&
			attestsWithImplementationRole(task.Definition, string(resolved.def.Type)) &&
			task.Definition.Merges != nil && *task.Definition.Merges && !s.runsAgentProgram(c, spec.Backend) {
			addressing += " " + nativeResultPullInstruction
		}
	}
	if attests {
		addressing += " Run the applicable manual checks at the assigned revision. Do not pass work you wrote. For text-only cleanup that leaves behavior unchanged, get an independent subagent review of the edit before approval. If you rerun a check solely for cleanup, keep the tested revision. Return behavior changes or uncertain or disputed edits to the implementer."
	}
	if OwnsPlan(c) {
		addressing += " " + DeploymentRolesFragment(s.ownersRepositoryRoles(ctx, c, spec.Repository, spec.DefaultBranch))
		addressing += " " + ModelsFragment(s.models)
	}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		addressing += " " + DesignGateFragment(s.designSteps)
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
	if s.variants != nil {
		arms, err := s.variants(ctx, c.Tree, c.Issue, c.Role)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the experiment variants of %s: %w", c.Token, err)
		}
		spec.Variants, spec.Prompt.VariantInstructions = arms.Variants, arms.Instructions
	}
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
	maps.Copy(spec.Env, reviewerEnv)
	if resolved.source == stepplan.SourcePlan && resolved.def.Type != "" {
		spec.Env[runtime.RoleTypeVariable] = string(resolved.def.Type)
	}
	if retro {
		spec.Env[runtime.GeneratedRetroVariable] = "1"
	}
	return spec, nil
}

func (s specs) scopesTaskRepository(ctx context.Context, teamIssue string, repo ghrepo.Repository) (bool, error) {
	if s.runtimeName != "kubernetes" || s.repository == nil {
		return false, nil
	}
	team, err := s.repository(ctx, teamIssue)
	if err != nil {
		return false, fmt.Errorf("read the repository of the executing team %s: %w", teamIssue, err)
	}
	if s.same != nil {
		return !s.same(team.Repo.String(), repo.String()), nil
	}
	return !strings.EqualFold(team.Repo.String(), repo.String()), nil
}

func (s specs) reviewerEnvironment(ctx context.Context, c supervise.Claim, spec runtime.SpawnSpec) (map[string]string, error) {
	var executable string
	if s.prepareReview != nil && spec.ReviewHead != "" {
		executable = s.reviewGit
		if executable == "" {
			return nil, fmt.Errorf("prepare review of %s: review requires a compiled Git executable; set LEGION_GIT_PATH to its absolute path", c.Token)
		}
		if spec.TaskWorktree == nil || spec.ReviewsRecordedCommits() {
			if err := s.prepareReview(ctx, c.Issue, spec.Repository, executable, spec.ReviewBase, spec.ReviewHead); err != nil {
				return nil, fmt.Errorf("prepare review of %s: %w", c.Token, err)
			}
		}
	}
	env := map[string]string{
		workspace.ReviewHeadEnv:    spec.ReviewHead,
		workspace.ReviewBaseEnv:    spec.ReviewBase,
		workspace.ReviewGitExecEnv: executable,
	}
	if spec.ReviewBaseRef != "" {
		env[workspace.ReviewBaseRefEnv] = spec.ReviewBaseRef
	}
	if spec.ReviewComparison != "" {
		env[workspace.ReviewComparisonEnv] = spec.ReviewComparison
	}
	if spec.ReviewHead != "" && s.reviewFetchRepo != nil {
		env[workspace.ReviewFetchRepoEnv] = s.reviewFetchRepo(spec.Repository).String()
	}
	return env, nil
}

func (s specs) roleIdentities(ctx context.Context, c supervise.Claim, repository ghrepo.Repository, app appauth.AppRole, own runtime.GitIdentity) (map[claim.Role]runtime.GitIdentity, error) {
	apps := roleApps(s.planRole)
	identities := make(map[claim.Role]runtime.GitIdentity, len(claim.Roles)+1)
	identities[c.Role] = own
	var others []claim.Role
	otherApp := appauth.Implement
	if app == appauth.Implement {
		otherApp = appauth.Review
	}
	for _, role := range claim.Roles {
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

func (s specs) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

func (s specs) otherAppIdentity(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error) {
	if s.knownIdentity != nil {
		if id, known := s.knownIdentity(app); known {
			return id, nil
		}
	}
	return s.identity(ctx, app, role, repository)
}

func (s specs) ownerOf(ctx context.Context, c supervise.Claim, rootArchitect bool) (claim.Token, error) {
	if rootArchitect || s.owner == nil || claim.IsTreeRoot(c.Issue, c.Tree) {
		return claim.NewToken(s.project, c.Tree, claim.RoleArchitect)
	}
	return s.owner(ctx, s.project, c)
}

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

func passthrough(env map[string]string, names ...string) {
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			env[name] = value
		}
	}
}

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

var stallLimitVariables = []string{
	"LEGION_STALL_ARCHITECT_AFTER",
	"LEGION_STALL_CALL_BOUND_MS",
	"LEGION_STALL_CALL_GRACE_MS",
	"LEGION_STALL_REMINDER_MS",
	"LEGION_STALL_RESUME_MS",
	"LEGION_STALL_STEP_MS",
}

func (s specs) stalePluginInstall(c supervise.Claim, backend runtime.Backend) *runtime.PluginInstall {
	if runtime.Of(backend) != runtime.BackendOmp || s.runtimeName != "kubernetes" || s.plugins == nil {
		return nil
	}
	if (c.Session == "" || c.PluginContract == api.DaemonAPIVersion()) && c.SessionLost != supervise.SessionLossResumeDirectoryUnknown {
		return nil
	}
	install := *s.plugins
	return &install
}

func (s specs) controllerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	resolved, err := s.resolveRole(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	composer, err := s.roleComposer(c, runtime.Backend(resolved.def.Backend))
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	repositoryRole, err := s.repositoryRole(ctx, c, ghrepo.Repository{}, "")
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	paths, err := ControllerPromptPaths(composer, true, repositoryRole.Mode)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	addressing := DesignGateFragment(s.designSteps) + " " + RepositoriesSentence(s.ownersOf(resolved.app)) + leftSession(c, "")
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

func ControllerPromptPaths(composer *prompts.Composer, headless bool, mode prompts.RepositoryRoleMode) ([]string, error) {
	if mode == prompts.Replace {
		return composer.ControllerReplacedPromptPaths(headless)
	}
	return composer.ControllerPromptPaths(headless)
}

func (s specs) rolePromptPaths(c supervise.Claim, resolved claimRole, mode prompts.RepositoryRoleMode, attestingProducerRole bool) ([]string, error) {
	composer, err := s.roleComposer(c, runtime.Backend(resolved.def.Backend))
	if err != nil {
		return nil, err
	}
	switch resolved.source {
	case stepplan.SourceLegion:
		if mode == prompts.Replace {
			parts, err := composer.ComposeReplaced(c.Role)
			return parts.RolePromptPaths, err
		}
		if attestingProducerRole {
			return composer.ComposeChecker().RolePromptPaths, nil
		}
		parts, err := composer.Compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
		return parts.RolePromptPaths, err
	case stepplan.SourcePlan:
		if attestingProducerRole {
			resolved.def.Type = ""
		}
		file, err := writePlanRolePrompt(s.stateDir, c.Token, resolved.prompt, s.paneModes)
		if err != nil {
			return nil, err
		}
		parts, err := composer.ComposeStep(resolved.def.Type, file)
		if err != nil {
			return nil, fmt.Errorf("the role prompt of %s: %w", c.Token, err)
		}
		return parts.RolePromptPaths, nil
	}
	return nil, fmt.Errorf("the role prompt of %s: the plan of %s does not define the role %s", c.Token, c.Issue, c.Role)
}

func AddressingFragment(project string, c supervise.Claim, repo ghrepo.Repository, defaultBranch string, owners []string) (string, error) {
	architect, err := claim.NewToken(project, c.Tree, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	return addressingFragment(project, c, architect, false, repo, defaultBranch, RepositoriesClause(owners), nil), nil
}

func addressingFragment(project string, c supervise.Claim, architect claim.Token, rootArchitect bool,
	repo ghrepo.Repository, defaultBranch string, reach string, corrected *RepositoryCorrection) string {
	owner := "the architect that owns your issue is"
	if rootArchitect {
		owner = "the root architect of your tree is"
	} else if c.Role == claim.RoleArchitect && !claim.IsTreeRoot(c.Issue, c.Tree) {
		owner = "the architect above you is"
	}
	fragment := fmt.Sprintf("Legion addressing: your role topic is `%s%s`; %s `%s%s`; "+
		"the project's controller is `%s%s`; a sibling role on your issue is your topic with the trailing `-<role>` replaced.",
		notify.RoleTopicPrefix, c.Token, owner, notify.RoleTopicPrefix, architect, notify.RoleTopicPrefix, claim.ControllerToken(project))
	const readFirst = "Read your issue and the committed handoffs in your workspace before you continue. " +
		"Then tell the architect named above what you found, unless you are your tree's root architect."
	switch c.SessionLost {
	case "", supervise.SessionLossTaskModelChanged:
		fragment += leftSession(c, readFirst)
	case supervise.SessionLossNotResumedByID:
		fragment += fmt.Sprintf(" The pod's launcher, which is older than this release, could not look the session %q this claim recorded up by its id, "+
			"and Oh My Pi did not resume it by that id, so this is a new session: the turns, tool calls and subagents of your earlier work are not in it, "+
			"and only what you pushed and committed reaches you. ", c.Abandoned.Session) + readFirst
	case supervise.SessionLossProfileChanged:
		fragment += fmt.Sprintf(" Legion's role instructions changed since this Claude Code claim's last launch, and a resumed Claude Code session keeps the system prompt "+
			"of its earlier launch, so the launch left the session %q behind and this is a new session on your role's current instructions: "+
			"the turns, tool calls and subagents of your earlier work are not in it, and only what you pushed and committed survives. ", c.Abandoned.Session) + readFirst
	case supervise.SessionLossBackendChanged, supervise.SessionLossClaudeRoleChanged:
		fragment += fmt.Sprintf(" The previous session %q does not match this backend or Claude Code role. "+
			"This is a new session, and the old transcript was not deleted. ", c.Abandoned.Session) + readFirst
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
		issueBranch := claim.IssueBranch(c.Issue)
		copies := fmt.Sprintf("the issue's working copy starts from %s on origin, or from the repository's default branch if origin lacks that branch.", issueBranch)
		if branch := c.Pending.BranchOf(c.Issue); branch != issueBranch {
			copies += fmt.Sprintf(" Your working copy of %s comes back when you run your brief's command for it.", branch)
		}
		fragment += fmt.Sprintf(" This launch has Oh My Pi resume the session %q by its id itself. The pod's launcher is older than this release and did not read "+
			"when that session was last written, so its word that your workspace was not recreated was not checked: your workspace may have been recreated "+
			"since the session last ran. If it was, %s If the disk went with the pod, work stored only on it is gone. "+
			"If the volume was kept and the repository moved, check the old workspace for work you did not push. "+
			"Fetch any recovery branch separately using the repository, full ref and exact commit you recorded on the Dispatch task. "+
			"Before you continue, check the workspace against what you remember doing, and read the last handoff recorded on %s again with "+
			"`dispatch handoff-read --issue %s --phase <word>`; Dispatch keeps it, whatever the workspace holds.",
			c.Session, copies, c.Issue, c.Issue)
	}
	if repo.IsZero() {
		return fragment
	}
	fragment += " " + fmt.Sprintf("Your issue's repository is %s (default branch %s)", repo.String(), defaultBranch)
	if reach == "" {
		fragment += "."
	} else {
		fragment += "; " + reach
	}
	if corrected == nil {
		return fragment
	}
	fragment += " " + fmt.Sprintf("The daemon changed your issue's repository from %s at %s. "+
		"Your task's branch and your issue's pull request are on %s. "+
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

func leftSession(c supervise.Claim, readFirst string) string {
	left := c.Abandoned
	switch {
	case true || left.Session == "" || c.Session != "":
		return ""
	case c.Role == claim.RoleController:
		return fmt.Sprintf(" The session %q that this controller ran before was left behind: %q. This is a new session: "+
			"the turns, tool calls, subagents and background jobs of that session are gone, and Envoy messages to it may be lost. "+
			"Read the live state and the records that your start procedure names before you act on any of its work.", left.Session, left.Why)
	case left.OfAnotherAgent(c.SessionAgent):
		return fmt.Sprintf(" The session %q that this claim ran before was another agent's, of an earlier step, and was left behind: %q. "+
			"This is a new session, and nothing of that one is yours: what the earlier steps did is in what they pushed and committed and in what they reported. "+
			"Read your issue and the committed handoffs in your workspace before you begin.", left.Session, left.Why)
	}
	return fmt.Sprintf(" The session %q that this claim ran before was left behind: %q. This is a new session: "+
		"the turns, tool calls, subagents and background jobs of your earlier work are not in it, and only what you pushed and committed survives. ",
		left.Session, left.Why) + readFirst
}

type RepositoryCorrection struct {
	record.RepositoryCorrection
	PullRequests []LeftPullRequest
}

type LeftPullRequest struct {
	Repo   string
	Number int
}

type launchRepository struct {
	Repo          ghrepo.Repository
	DefaultBranch string
	Corrected     *RepositoryCorrection
	Current       ghrepo.Repository
}

func RepositoriesClause(owners []string) string {
	if len(owners) == 0 {
		return "your role's GitHub App is installed on no owner, so you have no GitHub owner and its token reaches no repository."
	}
	if len(owners) == 1 {
		return "your role's GitHub App is installed on the owner " + owners[0] + ", and its token reaches every repository its installation holds there."
	}
	return "your role's GitHub App is installed on the owners " + strings.Join(owners, ", ") + ", and its token reaches every repository its installation holds there."
}

func RepositoriesSentence(owners []string) string {
	clause := RepositoriesClause(owners)
	return strings.ToUpper(clause[:1]) + clause[1:]
}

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

func (s specs) ownersRepositoryRoles(ctx context.Context, c supervise.Claim, repo ghrepo.Repository, branch string) []stepplan.PlanRole {
	if s.repositoryRoles == nil || repo.IsZero() {
		return nil
	}
	roles, err := s.repositoryRoles(ctx, repo, branch)
	if err != nil {
		s.logger().Warn("legion launch tells an owner no role of its repository's role files, which it cannot read",
			"claim", c.Token, "repo", repo.String(), "branch", branch, "err", err)
		return nil
	}
	judged := stepplan.Deployment{Models: s.models}
	return slices.DeleteFunc(roles, func(role stepplan.PlanRole) bool { return !judged.Lists(role.Model) })
}

func DeploymentRolesFragment(repository []stepplan.PlanRole) string {
	builtin := stepplan.BuiltinRolesInOrder()
	entries := make([]string, 0, len(builtin))
	for _, role := range builtin {
		entries = append(entries, fmt.Sprintf("%s (%s)", role.Name, role.Type))
	}
	told := "Legion's built-in step roles and their types: " + strings.Join(entries, ", ") +
		"; and a file .legion/roles/<role>.md of the issue's repository defines a role of its own."
	if len(repository) == 0 {
		return told
	}
	defined := make([]string, 0, len(repository))
	for _, role := range repository {
		entry := fmt.Sprintf("%s (%s)", role.Name, role.Type)
		if role.Model != "" {
			entry += " with the model " + role.Model
		}
		defined = append(defined, entry)
	}
	return told + " The issue's repository defines: " + strings.Join(defined, ", ") + "."
}

func ModelsFragment(models []string) string {
	if len(models) == 0 {
		return "This deployment lists no model, so a role of your plan names none and starts on the default model."
	}
	return "The models of this deployment, which a role of your plan can name: " + strings.Join(models, ", ") + "."
}
