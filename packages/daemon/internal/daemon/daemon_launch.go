package daemon

import (
	"cmp"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (p plan) appOwners(app appauth.AppRole) []string {
	if app == "" {
		return nil
	}
	owners, read := p.installed.Owners(app)
	if !read {
		return nil
	}
	held := appauth.AddressingDirs(p.repositories.servesRepository, p.repositories.renames, p.installed, p.left, app, ghrepo.Repository{})
	return slices.DeleteFunc(owners, func(owner string) bool { return !slices.Contains(held, owner) })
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
		commandPrompts:  p.commandPrompts,
		modelKeyCommand: cfg.ModelKeyCommand,
		models:          cfg.ListedModels(), planRole: planRole,
		identity: p.identityAs, knownIdentity: p.knownIdentity, repository: p.launchRepository, currentRepository: p.currentRepository,
		owner: p.owner, log: log,
		appOwners:   p.appOwners,
		designSteps: cfg.Gates.Steps(),
		runtimeName: cfg.Runtime.Name, runsLaunchers: cfg.Runtime.RunsLaunchers(), plugins: p.plugins,
		commitIssueTrailerRepos: cfg.Projects[cfg.Project].CommitIssueTrailerRepos, same: p.repositories.same,
		backendFor: cfg.BackendFor, agentRole: cfg.ACPRole, hostWorkspaces: hostWorkspaces, ensureWorkspace: p.ensureWorkspace,
		agentRun:      p.agentRuns.ordered,
		codexIssues:   p.codexIssues,
		prepareReview: p.prepareReview, reviewGit: reviewGit,
		reviewFetchRepo: p.repositories.serving,
		roleFile:        p.roleFile, controllerRoleFile: p.controllerRoleFile, repositoryRoles: p.repositoryRoles,
		variants: variants, mergedHeads: mergedHeads,
		gitBase: cfg.GitOrigin.Base, paneModes: p.paneModes,
	}
}

// configuredBackend is the setting for the role that c runs as.
func configuredBackend(cfg config.Config, c supervise.Claim) runtime.Backend {
	return cfg.BackendFor(cmp.Or(c.ServedRole(), c.Role))
}

func plantedVetMisuse() string { return fmt.Sprintf("%d", "not a number") }

func noPluginInstall(cfg config.Config) func(supervise.Claim) bool {
	return func(c supervise.Claim) bool {
		return stagedNoInstall(c) || cfg.Runtime.RunsLaunchers() && runtime.Of(configuredBackend(cfg, c)) != runtime.BackendOmp
	}
}

// noPluginInstallWithAdmission is noPluginInstall, and also true for the implementer of an issue
// admitted for codex_issues: its launch runs Codex, which takes no Oh My Pi plugin, where the
// configured implementer is Oh My Pi. It reads the admission under every runtime whose roles run
// under a launcher, Kubernetes and actors, as noPluginInstall reads the configured backend there.
func noPluginInstallWithAdmission(cfg config.Config, policy *codexIssuePolicy) func(supervise.Claim) bool {
	configured := noPluginInstall(cfg)
	if !cfg.Runtime.RunsLaunchers() || policy == nil {
		return configured
	}
	return func(c supervise.Claim) bool {
		return configured(c) || c.Role == claim.RoleImplementer && policy.knowsAdmission(c.Issue)
	}
}

func paneDataDirs(rt runtime.Runtime, cfg config.Config) func(supervise.Claim) []string {
	namer, names := rt.(runtime.PaneDataDirsNamer)
	if !names {
		return nil
	}
	return func(c supervise.Claim) []string {
		return namer.PaneDataDirs(c.Token, cmp.Or(c.RecordedSessionBackend(), configuredBackend(cfg, c)))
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
