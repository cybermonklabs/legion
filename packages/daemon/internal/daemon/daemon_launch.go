package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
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
		held := appauth.AddressingDirs(p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, roles, ghrepo.Repository{})
		return slices.DeleteFunc(owners, func(owner string) bool { return !slices.Contains(held, owner) })
	}
}

type runtimeFactory func(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
	repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
	held func() bool) (runtime.Runtime, error)

func (p plan) writeOnIssue(ctx context.Context, issue string, post record.MessagePost) (bool, error) {
	if p.enqueue == nil {
		return false, fmt.Errorf("write on %s: this deployment has no workflow to write through", issue)
	}
	return p.enqueue(ctx, issue, post)
}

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

func launchMergedHeads(rt runtime.Runtime, st *store.Store, project string) func(ctx context.Context, issue string) ([]string, error) {
	if _, ok := rt.(runtime.PodWorkspaceReader); !ok {
		return nil
	}
	return func(ctx context.Context, issue string) ([]string, error) {
		return st.MergedHeads(ctx, project, issue)
	}
}

func promptAgents(references promptrefs.Names) []string {
	return slices.Sorted(maps.Keys(references[promptrefs.TaskAgents]))
}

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

func stateNoPluginInstall(cfg config.Config) func(context.Context, pgx.Tx, supervise.Claim) (bool, error) {
	return func(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
		return noPluginInstall(ctx, cfg, roleBackends(cfg.BackendFor, planRoleIn(tx)), c)
	}
}

func paneDataDirs(rt runtime.Runtime, cfg config.Config) func(supervise.Claim) []string {
	namer, names := rt.(runtime.PaneDataDirsNamer)
	if !names {
		return nil
	}
	return func(c supervise.Claim) []string {
		return namer.PaneDataDirs(c.Token, cfg.BackendFor(c.Role))
	}
}

func podStarts(cfg config.Config, clock supervise.Clock, settle time.Duration) *supervise.PodStarts {
	if cfg.Runtime.Name != "kubernetes" {
		return nil
	}
	if settle != 0 {
		return supervise.NewPodStartsSettling(clock, settle)
	}
	return supervise.NewPodStarts(clock)
}

func gatewayClassWriter(cfg config.Config, rt runtime.Runtime) (runtime.GatewayClassWriter, bool) {
	if cfg.Runtime.Name != "kubernetes" {
		return nil, false
	}
	marks, ok := rt.(runtime.GatewayClassWriter)
	return marks, ok
}
