package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
	prompts                 *prompts.Composer
	gitBase                 string
	models                  []string
	planRole                planRoleReader
	variants                func(ctx context.Context, tree, issue string, role claim.Role) (experiment.Arms, error)
	designSteps             []record.DesignStep
	productionCheck         claim.Role
	slackChannels           []string
	commitIssueTrailerRepos []ghrepo.Repository
	same                    func(a, b string) bool
	identity                func(ctx context.Context, app appauth.AppRole, role claim.Role, repository ghrepo.Repository) (runtime.GitIdentity, error)
	knownIdentity           func(app appauth.AppRole) (runtime.GitIdentity, bool)
	log                     *slog.Logger
	repository              func(ctx context.Context, issue string) (launchRepository, error)
	appOwners               func(appauth.AppRole) []string
	owner                   func(ctx context.Context, project string, c supervise.Claim) (claim.Token, error)
	runtimeName             string
	plugins                 *runtime.PluginInstall
	backendFor              func(claim.Role) runtime.Backend
	hostWorkspaces          bool
	ensureWorkspace         func(ctx context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error
	prepareReview           func(ctx context.Context, issue string, repo ghrepo.Repository, git, base, head string) error
	reviewGit               string
	reviewCommits           func(ctx context.Context, issue string, role claim.Role, token claim.Token, raised time.Time) (head, base string, err error)
	roleFile                func(ctx context.Context, repo ghrepo.Repository, branch string, role claim.Role) (prompts.RepositoryRole, error)
	controllerRoleFile      func(ctx context.Context) (prompts.RepositoryRole, error)
	repositoryRoles         func(ctx context.Context, repo ghrepo.Repository, branch string) ([]stepplan.PlanRole, error)
	mergedHeads             func(ctx context.Context, issue string) ([]string, error)
	issueClaims             func(context.Context, string) ([]supervise.Claim, error)
	issuePod                func(string) (string, bool)
}

func (s specs) ownersOf(app appauth.AppRole) []string {
	if s.appOwners == nil {
		return nil
	}
	return s.appOwners(app)
}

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
		return runtime.SpawnSpec{}, appauth.LaunchFailure(err)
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

func (s specs) resolveRole(ctx context.Context, c supervise.Claim) (claimRole, error) {
	resolved, err := resolveClaimRole(ctx, s.planRole, s.backendFor, c.Issue, c.Role)
	if err != nil {
		return claimRole{}, fmt.Errorf("the role of %s: %w", c.Token, err)
	}
	return resolved, nil
}

func OwnsPlan(c supervise.Claim) bool {
	return claim.OwnsPlan(c.Role)
}

func (s specs) workerSpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	task, exact := taskLaunchFrom(ctx)
	if exact {
		if err := s.checkTaskWorkspace(task.Task, task.Placement.Workspace); err != nil {
			return runtime.SpawnSpec{}, err
		}
	}
	spec := runtime.SpawnSpec{Env: map[string]string{}, Secrets: maps.Clone(s.secrets)}
	var resolved claimRole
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
		spec.Repository, spec.DefaultBranch, corrected = read.Repo, read.DefaultBranch, read.Corrected
	}
	if exact {
		if task.Placement.Repository != "" {
			repo, err := ghrepo.Parse("task placement repository", task.Placement.Repository)
			if err != nil {
				return runtime.SpawnSpec{}, err
			}
			spec.Repository = repo
		}
		spec.TaskScope = task.Outside
		spec.TaskPodUID = task.PodUID
		if task.Outside {
			spec.DefaultBranch = task.DefaultBranch
		}
		var err error
		resolved, err = s.resolveTaskRole(ctx, c, task, spec.Repository, spec.DefaultBranch)
		if err != nil {
			return runtime.SpawnSpec{}, err
		}
		if spec.Place, err = taskPlace(task.Placement, task.Task, c.Issue); err != nil {
			return runtime.SpawnSpec{}, err
		}
		if !claim.IsBuiltin(c.Role) && task.Definition.RolePrompt == nil {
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
	commits := resolved.commits
	reviews := stepplan.ReviewWorker(c.Role, commits)
	requiresReviewObjects := reviews || exact && (task.Placement.PullRequest > 0 || len(task.Definition.Attests) != 0)
	spec.Model, spec.Backend = resolved.def.Model, runtime.Backend(resolved.def.Backend)
	spec.PlanRole = resolved.source == stepplan.SourcePlan
	spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: commits}
	repositoryRole, err := s.repositoryRole(ctx, c, spec.Repository, spec.DefaultBranch)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	promptPaths, err := s.rolePromptPaths(c, resolved, repositoryRole.Mode)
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
		for _, pull := range task.Snapshot.PullRequests {
			if pull.Number == task.Placement.PullRequest && strings.EqualFold(pull.Repository, task.Placement.Repository) &&
				commitid.Valid(pull.Base) {
				spec.ReviewBase = pull.Base
				break
			}
		}
		if task.CheckoutRequestID != "" && !spec.Repository.IsZero() {
			spec.Checkout = runtime.TaskCheckout{
				RequestID: task.CheckoutRequestID, Base: spec.ReviewBase, DefaultBranch: spec.DefaultBranch,
			}
			if requiresReviewObjects {
				spec.Checkout.ReviewHead, spec.Checkout.ReviewGit = spec.ReviewHead, s.reviewGit
			}
		}
	} else if !exact && reviews && s.reviewCommits != nil && !spec.Repository.IsZero() {
		spec.ReviewHead, spec.ReviewBase, err = s.reviewCommits(ctx, c.Issue, c.Role, c.Token, c.OwedStartSince())
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("the commits %s reviews: %w", c.Token, err)
		}
	}
	var reviewerEnv map[string]string
	if s.hostWorkspaces && s.ensureWorkspace != nil && !spec.Repository.IsZero() {
		if spec.Checkout.RequestID == "" {
			if err := s.ensureWorkspace(ctx, c.Issue, spec.Repository, spec.DefaultBranch); err != nil {
				return runtime.SpawnSpec{}, fmt.Errorf("the workspace of %s: %w", c.Token, err)
			}
		}
		if reviews || requiresReviewObjects && spec.ReviewHead != "" {
			if reviewerEnv, err = s.reviewerEnvironment(ctx, c, spec); err != nil {
				return runtime.SpawnSpec{}, err
			}
		}
	}
	architect, err := s.ownerOf(ctx, c)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	reach := ""
	if s.runtimeName != "kubernetes" {
		reach = RepositoriesClause(s.ownersOf(resolved.app))
	}
	addressing := addressingFragment(s.project, c, architect, spec.Repository, spec.DefaultBranch, reach, corrected)
	if OwnsPlan(c) {
		addressing += " " + DeploymentRolesFragment(s.ownersRepositoryRoles(ctx, c, spec.Repository, spec.DefaultBranch))
		addressing += " " + ModelsFragment(s.models)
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
	if !spec.Place.OwnCopy() {
		spec.SkipCodegraphWarmup = s.issuePodMayBeInUse(ctx, c.Issue, c.Token)
	}
	return spec, nil
}

func (s *specs) issuePodMayBeInUse(ctx context.Context, issue string, token claim.Token) bool {
	if s.issuePod == nil {
		return false
	}
	pod, read := s.issuePod(issue)
	if !read {
		return true
	}
	if pod == "" {
		return false
	}
	if s.issueClaims == nil {
		return true
	}
	claims, err := s.issueClaims(ctx, issue)
	if err != nil {
		return true
	}
	for i := range claims {
		peer := &claims[i]
		if peer.Token != token && peer.Locator != nil && peer.Locator.Sandbox != nil &&
			peer.Locator.Sandbox.PodUID == pod && peer.ProcessEndedAt().IsZero() {
			return true
		}
	}
	return false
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
		if spec.Checkout.RequestID == "" {
			if err := s.prepareReview(ctx, c.Issue, spec.Repository, executable, spec.ReviewBase, spec.ReviewHead); err != nil {
				return nil, fmt.Errorf("prepare review of %s: %w", c.Token, err)
			}
		}
	}
	return map[string]string{
		workspace.ReviewHeadEnv:    spec.ReviewHead,
		workspace.ReviewBaseEnv:    spec.ReviewBase,
		workspace.ReviewGitExecEnv: executable,
	}, nil
}

func (w *workflowRuntime) recordedReviewPR(ctx context.Context, issue string, role claim.Role, token claim.Token) (pr *record.PullRequest, reviews, assigned bool, err error) {
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, reviews, assigned = nil, false, false
		if pr, reviews, err = w.runReviewPR(ctx, tx, issue, role, token); err != nil || role != claim.RoleReviewer || !reviews {
			return err
		}
		pr, assigned, err = w.assignedReviewPR(ctx, tx, issue, pr)
		return err
	})
	if err != nil {
		return nil, false, false, fmt.Errorf("read the pull request head of %s: %w", issue, err)
	}
	return pr, reviews, assigned, nil
}

func (w *workflowRuntime) runReviewPR(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, token claim.Token) (pr *record.PullRequest, reviews bool, err error) {
	held, err := w.records.Issue(ctx, tx, issue)
	if err != nil {
		return nil, false, err
	}
	var run record.Run
	ran := false
	if held != nil {
		if run, ran, err = w.records.RunOfClaim(ctx, tx, issue, held.Generation, token); err != nil {
			return nil, false, err
		}
	}
	if !ran {
		if held != nil {
			if pr, err = w.records.MergePullRequestRow(ctx, tx, issue); err != nil {
				return nil, false, err
			}
		}
		return pr, pr != nil || !claim.IsPlanRoleName(role), nil
	}
	if run.Role != role {
		return nil, false, nil
	}
	if pr, err = w.records.PullRequestRowOfRun(ctx, tx, run.Ref); err != nil {
		return nil, false, err
	}
	if pr == nil && run.Mark == record.RunEnded && claim.IsPlanRoleName(role) && run.Ref.Kind() == record.PlaceStep {
		before, err := w.precedesItsImplementer(ctx, tx, issue, run.Ref.Generation(), run.Ref.Task().String(), run.Ref.Position())
		if err != nil {
			return nil, false, err
		}
		if before {
			if pr, err = w.records.PullRequestRowOfTask(ctx, tx, run.Ref.Task()); err != nil {
				return nil, false, err
			}
		}
	}
	reviews = pr != nil || !claim.IsPlanRoleName(role)
	if !reviews && run.Ref.Kind() == record.PlaceStep {
		reviews, err = w.followsItsImplementer(ctx, tx, issue, run.Ref.Generation(), run.Ref.Place().Task, run.Ref.Position())
	}
	return pr, reviews, err
}

func (w *workflowRuntime) assignedReviewPR(ctx context.Context, tx pgx.Tx, issue string, selected *record.PullRequest) (pr *record.PullRequest, assigned bool, err error) {
	assignment, err := record.ActiveReviewAssignment(ctx, w.records, tx, issue)
	if err != nil || assignment == nil {
		return selected, false, err
	}
	if selected == nil || selected.Number != assignment.Number || !strings.EqualFold(selected.Repo, assignment.Repo) {
		held, err := w.records.Issue(ctx, tx, issue)
		if err != nil || held == nil {
			return selected, false, err
		}
		planned, err := w.records.Plan(ctx, tx, issue, held.Generation)
		if err != nil || len(planned.MergingTasks()) > 1 {
			return selected, false, err
		}
	}
	assignedPR := assignment.PullRequest()
	return &assignedPR, true, nil
}

func (w *workflowRuntime) followsItsImplementer(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, position int) (bool, error) {
	planned, err := w.records.Plan(ctx, tx, issue, generation)
	if err != nil || planned == nil {
		return false, err
	}
	steps := planned.Steps[task]
	at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Role == string(claim.RoleImplementer) })
	return at >= 0 && position > steps[at].Position, nil
}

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

func (w *workflowRuntime) reviewHead(ctx context.Context, issue string, role claim.Role, token claim.Token) (string, error) {
	pr, _, _, err := w.recordedReviewPR(ctx, issue, role, token)
	if err != nil || pr == nil {
		return "", err
	}
	return pr.HeadSHA, nil
}

func (w *workflowRuntime) reviewCommits(ctx context.Context, issue string, role claim.Role, token claim.Token, raised time.Time) (head, base string, err error) {
	pr, reviews, assigned, err := w.recordedReviewPR(ctx, issue, role, token)
	if err != nil || !reviews {
		return "", "", err
	}
	if pr == nil {
		return "", "", fmt.Errorf("no pull request is recorded for %s, and no review of a pull request is assigned to it: %w", issue, supervise.ErrNoReviewPullRequest)
	}
	base, err = w.readReviewBase(ctx, *pr, assigned, raised)
	return pr.HeadSHA, base, err
}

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

func (s specs) ownerOf(ctx context.Context, c supervise.Claim) (claim.Token, error) {
	if s.owner == nil || claim.IsTreeRoot(c.Issue, c.Tree) {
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
	if runtime.Of(backend) == runtime.BackendClaude || s.runtimeName != "kubernetes" || s.plugins == nil {
		return nil
	}
	if (c.Session == "" || c.PluginContract == api.DaemonAPIVersion()) && c.SessionLost != supervise.SessionLossResumeDirectoryUnknown {
		return nil
	}
	install := *s.plugins
	return &install
}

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
	addressing := DesignGateFragment(s.designSteps) + " " + RepositoriesSentence(s.ownersOf(resolved.app))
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

func ControllerPromptPaths(composer *prompts.Composer, headless bool, mode prompts.RepositoryRoleMode) ([]string, error) {
	if mode == prompts.Replace {
		return composer.ControllerWorkingWithLegion(headless)
	}
	return composer.ControllerPromptPaths(headless)
}

func (s specs) rolePromptPaths(c supervise.Claim, resolved claimRole, mode prompts.RepositoryRoleMode) ([]string, error) {
	if s.prompts == nil {
		return nil, errors.New("the daemon prompt bundle was not constructed at boot")
	}
	switch resolved.source {
	case stepplan.SourceLegion:
		compose := s.prompts.Compose
		if mode == prompts.Replace {
			compose = s.prompts.WorkingWithLegion
		}
		parts, err := compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
		return parts.RolePromptPaths, err
	case stepplan.SourcePlan:
		file, err := writePlanRolePrompt(s.stateDir, c.Token, resolved.prompt, s.paneModes)
		if err != nil {
			return nil, err
		}
		return s.prompts.ComposeStep(file).RolePromptPaths, nil
	}
	return nil, fmt.Errorf("the role prompt of %s: the plan of %s does not define the role %s", c.Token, c.Issue, c.Role)
}

func AddressingFragment(project string, c supervise.Claim, repo ghrepo.Repository, defaultBranch string, owners []string) (string, error) {
	architect, err := claim.NewToken(project, c.Tree, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the addressing of %s: %w", c.Token, err)
	}
	return addressingFragment(project, c, architect, repo, defaultBranch, RepositoriesClause(owners), nil), nil
}

func addressingFragment(project string, c supervise.Claim, architect claim.Token, repo ghrepo.Repository, defaultBranch string, reach string,
	corrected *RepositoryCorrection) string {
	owner := "the architect that owns your issue is"
	if c.Role == claim.RoleArchitect && !claim.IsTreeRoot(c.Issue, c.Tree) {
		owner = "the architect above you is"
	}
	fragment := fmt.Sprintf("Legion addressing: your role topic is `%s%s`; %s `%s%s`; "+
		"the project's controller is `%s%s`; a sibling role on your issue is your topic with the trailing `-<role>` replaced.",
		notify.RoleTopicPrefix, c.Token, owner, notify.RoleTopicPrefix, architect, notify.RoleTopicPrefix, claim.ControllerToken(project))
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

func ProductionCheckFragment(check claim.Role) string {
	return "Production check: " + config.Project{ProductionCheck: check}.ProductionCheckWord() + "."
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

func SlackChannelsFragment(channels []string) string {
	named := make([]string, 0, len(channels))
	for _, channel := range channels {
		named = append(named, "`"+channel+"`")
	}
	return "Slack channels: " + strings.Join(named, ", ") +
		": your session hears each one's app mentions while it holds the controller role; answer each in its thread, " +
		"and nothing from any other channel."
}
