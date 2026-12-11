package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// prepareTmux is what panes on this host need beyond readBoot's: the plugin gate on the OMP
// invocation readBoot resolved, the Dispatch bearer written where every pane reads it, and the
// provider keys resolved from secretsd into the files every pane's shim reads. The worker stream is
// a unix socket under the state directory (decision 2 — no configuration key). The runtime gets a
// Launcher for each backend readBoot resolved (tmuxReads.launches); the gate and the model-fallback
// read are Oh My Pi's, since the architect runs on it alone (runtime.Backends).
func prepareTmux(cfg config.Config, log *slog.Logger, o overrides, dispatchToken string, reads tmuxReads, p *plan) error {
	invocation := reads.launches[runtime.BackendOmp].invocation
	p.newRuntime, p.gate = o.runtime, o.gate
	p.stream = "unix://" + filepath.Join(cfg.StateDir, streamSocket)
	launchers := map[runtime.Backend]tmux.Launcher{}
	for _, backend := range cfg.Backends() {
		read, ok := reads.launches[backend]
		if !ok {
			continue
		}
		launchers[backend] = read.launcher
		if p.newRuntime == nil {
			read.log(log)
		}
	}
	dispatchTokenFile := ""
	if dispatchToken != "" {
		var err error
		if dispatchTokenFile, err = runtime.WriteDispatchTokenFile(cfg.StateDir, dispatchToken); err != nil {
			return fmt.Errorf("write the pane Dispatch token file: %w", err)
		}
	}
	// Last of the refusals: resolving a human-tier key may cost a YubiKey tap, which a
	// configuration refused a line earlier should never have asked for.
	providerEnvDir, err := config.MaterializeProviderKeys(cfg.ProviderKeys, cfg.StateDir, o.environment(), log)
	if err != nil {
		return err
	}
	if p.newRuntime == nil {
		env, err := gateEnvironment(os.Environ(), cfg.StateDir, providerEnvDir, cfg.Runtime.Tmux)
		if err != nil {
			return err
		}
		gate := pluginGate{
			env:            env,
			workDir:        cfg.StateDir,
			invocation:     invocation,
			prefix:         cfg.OmpLaunchPrefix,
			timeout:        cfg.SlowCommandTimeout,
			retry:          bootprobe.Daemon,
			contract:       api.DaemonAPIVersion(),
			roleReferences: p.roleReferences,
			log:            log,
		}
		image := capabilities.Image{Launch: omplaunch.WithPrefix(cfg.OmpLaunchPrefix, invocation), Shown: omplaunch.WithPrefixShown(cfg.OmpLaunchPrefix, invocation),
			Prefix: cfg.OmpLaunchPrefix, Env: environPairs(env), WorkDir: cfg.StateDir}
		// The role overlays first: a cheap read whose refusal names the operator's file, before the
		// plugin gate's slower load probes.
		p.gate = func(ctx context.Context) error {
			if err := checkPaneRoleOverlays(ctx, cfg, image, log); err != nil {
				return err
			}
			return gate.verify(ctx)
		}
		p.modelFallback = func(ctx context.Context) string {
			state, err := capabilities.ReadModelFallback(ctx, image)
			if err != nil {
				log.Warn("the daemon could not read whether the host's Oh My Pi falls back to another model; the model-fallback capability is reported as not read", "error", err)
				return ""
			}
			return state
		}
		p.newRuntime = tmuxRuntime(cfg, p.project, launchers, providerEnvDir, dispatchTokenFile, p.tools["gh"], p.repositories.servesRepository, p.installed, p.left,
			p.deploymentApps, log)
	}
	return nil
}

// checkPaneRoleOverlays is the boot gate's read of the overlays each role names beyond the
// operator's own (config.Config.OverlayRoles: Legion's, then each role the deployment defines),
// as that role's pane will start Oh My Pi: its PI_CONFIG_FILES,
// runtime.tmux.pi_config_files then the role's own files (role_config_files) and, for a workflow
// role of a project that declares an arm naming overlays, that arm's files after them
// (runtime.RoleOverlayValues, which the image probe's manifest builds its values with too), each
// file read and each read alone by image's Oh My Pi (capabilities.CheckOverlays), so a file a
// pane's Oh My Pi would refuse refuses the boot, naming the key and the file, rather than every
// launch that names it. Legion names no overlay of its own, so those lists are the whole of a
// pane's PI_CONFIG_FILES.
//
// Each distinct file is read alone once and each distinct whole value is read once, over every
// role and every arm (capabilities.OverlayReads, which the image probe's own read holds too).
// The refusal still names the first role and the first value that holds what Oh My Pi refuses,
// since the loops reach them before any other.
//
// No mode is read here, since a unit already drawn into an arm names that arm's overlays
// whatever the mode is now. A run that never reached an exit of its own is logged, not refused,
// as the model-fallback read is.
func checkPaneRoleOverlays(ctx context.Context, cfg config.Config, image capabilities.Image, log *slog.Logger) error {
	var every []string
	if block := cfg.Runtime.Tmux; block != nil {
		every = block.PiConfigFiles
	}
	declared := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	reads := capabilities.OverlayReads{}
	for _, role := range cfg.OverlayRoles() {
		own := cfg.RoleConfigFiles[role]
		ownField := "role_config_files." + string(role)
		for _, value := range runtime.RoleOverlayValues(role, own, declared) {
			unread, first := reads.Unread(value.Files)
			if !first {
				continue
			}
			field := ownField
			if value.Variant != nil {
				field = value.Variant.ConfigFilesField
				if len(own) > 0 {
					field = ownField + " with " + field
				}
			}
			why, err := capabilities.CheckOverlays(ctx, image, slices.Concat(every, value.Files), unread)
			if err != nil {
				log.Warn("boot gate: Oh My Pi did not answer on some of a role's overlays; its files were read", "role", role, "error", err)
			}
			if why != "" {
				return fmt.Errorf("boot gate: %s: the %s's Oh My Pi would not start: %s", field, role, why)
			}
		}
	}
	return nil
}

// tmuxRuntime builds the tmux runtime over the worker stream: the listener is its connection
// directory, and the listener's address is the `--connect` every pane's shim is started with;
// providerEnvDir, when set, is the `--provider-env-dir` beside it. The workflow's App tokens, when
// the daemon has them, are every tree pane's gh bundle (appauth.GitHubBundles) and the
// controller pane's own (appauth.ControllerCredential), which its refresh asks by the default
// owner its launch recorded, both built over the owner accounts each App is installed on, which
// the bundle reads at every build (appauth.Manager.InstalledOwners: from GitHub each time under
// the App's JWT; in token mode the App's token_command's release of every installation, which may
// be that of a run that finished up to appauth's finishedRunKeep before) and no repository list
// bounds, and over served, the rename rule's answer of whether a repository is served
// (repositories.servesRepository), with gh, the real gh boot resolved
// (daemonTools), the one each pane's `legion gh` runs, and the repository each claim's issue
// works (claimRepository over the workflow's repository), which an adopted pane's gh bundle is
// built for, whose directory (ghconfig.RouteDir) is the bundle's default; a daemon with no GitHub
// Apps hands the runtime none, and its panes hold no gh files. deployed is plan.deploymentApps.
// The private server's environment is scrubbed before anything is launched on it.
func tmuxRuntime(cfg config.Config, project string, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile, gh string, served func(ghrepo.Repository) bool, installed *appauth.Installed, left *appauth.LeftOut,
	deployed appauth.DeploymentApps, log *slog.Logger) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, streamAddress string, tokens appauth.Source,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		opts := tmuxOptions(cfg, project, launchers, providerEnvDir, dispatchTokenFile, log)
		opts.StreamAddress, opts.Conns = streamAddress, listener
		if tokens != nil {
			// The two records the credentials write, shared by both as the Kubernetes runtime's
			// three share them (appauth.Installed and appauth.LeftOut, kubernetes.go's
			// sandboxRuntime). Both are the daemon's own (plan.installed, plan.left), since
			// every launch's addressing reads the owners its App reaches out of them. A pane
			// projects nothing and nothing compares one against left — a directory left out
			// of one pane's bundle is left out of the next pane's by the mint, not by a
			// record — so the addressing is this runtime's one reader of it.
			opts.GitHubBundles, opts.GH = appauth.GitHubBundles(tokens, served, cfg.RepositoryRenames, installed, left, deployed, log), gh
			opts.ControllerCredential = appauth.ControllerCredential(tokens, served, cfg.RepositoryRenames, installed, left, log)
			opts.ClaimRepository = claimRepository(st.ClaimIssue, repository)
			opts.ClaimRole = st.ClaimRole
		}
		rt, err := tmux.New(opts)
		if err != nil {
			return nil, err
		}
		removed, err := rt.ScrubServerEnvironment(ctx)
		if err != nil {
			return nil, fmt.Errorf("scrub the private tmux server's environment: %w", err)
		}
		if len(removed) > 0 {
			log.Info("tmux runtime: removed variables the pane environment does not carry", "removed", removed)
		}
		return rt, nil
	}
}

// claimRepository is the repository a claim's issue works: the claim's issue (issueOf, the
// daemon's own claims; a token spells its issue lowercased), then the repository it works
// (repository, the workflow's issueRepository: its record's, or, for an issue the workflow does
// not record, the one kept for it at its first launch). It is the repository the gh bundle of a
// tmux pane adopted after a restart is built for (tmux.Options.ClaimRepository), whose directory
// (ghconfig.RouteDir) is the bundle's default as at its launch, read from the daemon's own state
// and nothing a pane can write.
func claimRepository(issueOf func(context.Context, claim.Token) (string, error),
	repository func(context.Context, string) (ghrepo.Repository, string, error)) func(context.Context, claim.Token) (ghrepo.Repository, error) {
	return func(ctx context.Context, token claim.Token) (ghrepo.Repository, error) {
		issue, err := issueOf(ctx, token)
		if err != nil {
			return ghrepo.Repository{}, err
		}
		repo, _, err := repository(ctx, issue)
		if err != nil {
			return ghrepo.Repository{}, err
		}
		return repo, nil
	}
}

// tmuxOptions translates the configuration into the tmux runtime's Options, all but the worker
// stream and the GitHub credential function, which boot hands the factory: the `runtime.tmux`
// block's pane variables, Oh My Pi overlays and take_over among them, each role's own overlays
// (role_config_files), every declared experiment's arms (experiment.DeclaredVariants), and the
// checker of the deployment's shared leak check (leak_check), which every pane is told.
func tmuxOptions(cfg config.Config, project string, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, log *slog.Logger) tmux.Options {
	opts := tmux.Options{
		Project:                 project,
		StateDir:                cfg.StateDir,
		DaemonURL:               cfg.DaemonURL,
		EnvoyURL:                cfg.EnvoyURL,
		NatsURLs:                cfg.NatsURLs,
		DispatchURL:             cfg.DispatchURL,
		DispatchTokenFile:       dispatchTokenFile,
		Launchers:               launchers,
		StopGrace:               cfg.WorkerStopTimeout,
		ProbeInterval:           cfg.ProbeInterval,
		AdoptTimeout:            cfg.SlowCommandTimeout,
		ProviderEnvDir:          providerEnvDir,
		RoleConfigFiles:         cfg.RoleConfigFiles,
		LeakCheckManifestSHA256: cfg.LeakCheck.ManifestSHA256,
		GitHubSessionRESTBudget: cfg.GitHubSessionRESTBudget,
		Log:                     log,
	}
	if block := cfg.Runtime.Tmux; block != nil {
		opts.PaneEnv, opts.PiConfigFiles, opts.TakeOver = block.PaneEnv, block.PiConfigFiles, block.TakeOver
	}
	opts.ExperimentVariants = experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	return opts
}

// reconfigureCloneCredential brings every shared clone an earlier daemon provisioned under the state
// directory, one per repository, to the helper every clone gets now
// (workspace.ConfigureRepositoryCredential): a clone provisioned before each pane read GitHub from
// its own gh files names that daemon's `legion credential` by the pane launcher's path, which
// answers no pane now, so its first push would fail. It runs the git boot resolved (tools), as the
// outbox's provisioning does, and logs each clone it rewrote. A state directory with no clone yet
// is nothing to do: provisioning writes the helper into a clone it makes.
func reconfigureCloneCredential(ctx context.Context, cfg config.Config, tools map[string]string, log *slog.Logger) error {
	if tools == nil {
		return nil
	}
	clones, err := sharedClones(cfg.StateDir)
	if err != nil {
		return err
	}
	for _, clone := range clones {
		changed, err := workspace.ConfigureRepositoryCredential(ctx, workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, tools), clone.Clone)
		if err != nil {
			return fmt.Errorf("set the shared clone %s's git credential helper: %w", clone.Clone, err)
		}
		if changed {
			log.Info("legion daemon set the shared clone's git credential helper", "clone", clone.Clone, "helper", workspace.GitHubCredentialHelper)
		}
	}
	return nil
}

// sharedClones is every shared clone a daemon provisioned under stateDir, one per repository,
// with the repository as the clone's path spells it, in path order. A directory of the layout that
// holds no git checkout is not one. Directory links are followed, and a directory that cannot be
// listed contributes no clone.
func sharedClones(stateDir string) ([]workspace.Workspace, error) {
	root := workspace.CloneRoot(stateDir)
	owners, _ := os.ReadDir(root)
	var clones []workspace.Workspace
	for _, owner := range owners {
		ownerDir := filepath.Join(root, owner.Name())
		repos, _ := os.ReadDir(ownerDir)
		for _, entry := range repos {
			path := filepath.Join(ownerDir, entry.Name())
			if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, fmt.Errorf("read the shared clone %s: %w", path, err)
			}
			repo, err := ghrepo.Parse("the shared clone "+path, owner.Name()+"/"+entry.Name())
			if err != nil {
				return nil, err
			}
			clones = append(clones, workspace.Workspace{Clone: path, Repo: repo})
		}
	}
	return clones, nil
}
