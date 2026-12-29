package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func prepareTmux(cfg config.Config, log *slog.Logger, o overrides, paneDispatchToken string, reads tmuxReads, p *plan) error {
	path, _ := environLookup(o.environment())("PATH")
	p.paneActs = newPaneActs(reads.pane, p.tools, path)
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
	if paneDispatchToken != "" && !(cfg.DispatchTokenBroker && runtime.TmuxDispatchUsesOnlyBroker(slices.Collect(maps.Keys(launchers)))) {
		var err error
		if dispatchTokenFile, err = runtime.WriteDispatchTokenFile(cfg.StateDir, paneDispatchToken, p.paneModes); err != nil {
			return fmt.Errorf("write the pane Dispatch token file: %w", err)
		}
	}
	providerEnvDir, err := config.MaterializeProviderKeys(cfg.ProviderKeys, cfg.StateDir, o.environment(), p.paneModes, log)
	if err != nil {
		return err
	}
	if p.newRuntime == nil {
		env, err := gateEnvironment(os.Environ(), providerEnvDir, cfg.Runtime.Tmux, reads.pane.Account())
		if err != nil {
			return err
		}
		probesIn := cfg.StateDir
		if reads.pane != nil {
			probesIn = paneuser.PaneStateDir(cfg.StateDir)
		}
		gate := pluginGate{
			env:            env,
			workDir:        probesIn,
			invocation:     invocation,
			prefix:         cfg.OmpLaunchPrefix,
			timeout:        cfg.SlowCommandTimeout,
			retry:          bootprobe.Daemon,
			contract:       api.DaemonAPIVersion(),
			roleReferences: p.roleReferences,
			pane:           reads.pane,
			log:            log,
		}
		image := capabilities.Image{Launch: omplaunch.WithPrefix(cfg.OmpLaunchPrefix, invocation), Shown: omplaunch.WithPrefixShown(cfg.OmpLaunchPrefix, invocation),
			Prefix: cfg.OmpLaunchPrefix, Env: environPairs(env), WorkDir: probesIn, PaneUser: reads.pane}
		verify := gate.verify
		if reads.pane != nil {
			verify = gate.verifyBeforeLaunch
		}
		p.gate = func(ctx context.Context) error {
			if err := checkPaneRoleOverlays(ctx, cfg, image, log); err != nil {
				return err
			}
			if err := verify(ctx); err != nil {
				return err
			}
			return checkPaneResumeInCWD(ctx, cfg, image)
		}
		if reads.pane != nil {
			launches, unproven := &sharedGate{gate: p.gate}, reads.unproven
			p.launchGate = func(ctx context.Context) error {
				if unproven != nil {
					if err := unproven.beforeLaunch(ctx); err != nil {
						return err
					}
				}
				if err := launches.run(ctx); err != nil {
					return fmt.Errorf("the boot gate, run again as the pane user before this launch, refused it: %w", err)
				}
				return nil
			}
		}
		p.modelFallback = func(ctx context.Context) string {
			state, err := capabilities.ReadModelFallback(ctx, image)
			if err != nil {
				log.Warn("the daemon could not read whether the host's Oh My Pi falls back to another model; the model-fallback capability is reported as not read", "error", err)
				return ""
			}
			return state
		}
		broker, binary, keepLogin, err := tmuxGitHubBroker(cfg, reads, log)
		if err != nil {
			return err
		}
		var githubSession *tmux.GitHubSession
		if broker != nil {
			githubSession = &tmux.GitHubSession{
				Enroll: broker.EnrollTmux, Revoke: broker.Revoke, BrokerURL: broker.URL, Binary: binary,
			}
			p.secretsEnroller = brokerEnroller{client: broker}
		}
		p.newRuntime = tmuxRuntime(cfg, p, launchers, providerEnvDir, dispatchTokenFile, reads, githubSession, keepLogin, log, o.paneLegion)
	}
	if reads.pane != nil && p.gate != nil {
		gate := p.gate
		p.gate = func(ctx context.Context) error {
			err := gate(ctx)
			if err == nil || ctx.Err() != nil {
				return err
			}
			log.Warn("legion daemon: the boot gate as the pane user refused, and the boot goes on; each launch runs the gate again as that user before its pane starts, and fails with this reason until the pane user's Oh My Pi profile is put right (docs/deployment.md, \"Running panes as their own user\")",
				"error", err.Error())
			return nil
		}
	}
	return nil
}

func checkPaneResumeInCWD(ctx context.Context, cfg config.Config, image capabilities.Image) error {
	if !slices.Contains(cfg.Backends(), runtime.BackendOmp) {
		return nil
	}
	flags, err := capabilities.ReadOmpSessionFlags(ctx, image)
	if err == nil && flags.ResumeInCWD == bootprobe.OmpFlagTaken {
		return nil
	}
	shown := image.Shown
	if shown == "" {
		shown = image.Launch
	}
	version, versionErr := capabilities.ReadOmpVersion(ctx, image)
	if versionErr != nil {
		version = "whose version could not be read"
	} else {
		version = "version " + version
	}
	const why = "every Oh My Pi resume a pane makes carries --resume-in-cwd, so the session runs in the pane's launch directory rather than in the directory it was saved in, " +
		"and an Oh My Pi without the flag stops at it, so no resumed role would start: install an Oh My Pi that takes --resume-in-cwd " +
		"(the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261203-024609; the release's .omp-pin names one) and point omp_invocation or LEGION_OMP_PATH at it"
	if err != nil {
		return fmt.Errorf("boot gate: the daemon could not read whether the configured Oh My Pi invocation %s, %s, takes --resume-in-cwd: %v; %s", shown, version, err, why)
	}
	return fmt.Errorf("boot gate: the configured Oh My Pi invocation %s, %s, does not take --resume-in-cwd (its help lists no such flag); %s", shown, version, why)
}

func checkPaneRoleOverlays(ctx context.Context, cfg config.Config, image capabilities.Image, log *slog.Logger) error {
	var every []string
	if block := cfg.Runtime.Tmux; block != nil {
		every = block.PiConfigFiles
	}
	declared := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	reads := capabilities.OverlayReads{}
	for _, role := range config.RoleConfigRoles {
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

func tmuxRuntime(cfg config.Config, p *plan, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads,
	githubSession *tmux.GitHubSession, keepLogin func(context.Context), log *slog.Logger, paneLegion string) runtimeFactory {
	project, served, installed, left, launchGate := p.project, p.repositories.servesRepository, p.installed, p.left, p.launchGate
	return func(ctx context.Context, listener *stream.Listener, streamAddress string, tokens appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		_ func() bool) (runtime.Runtime, error) {
		opts := tmuxOptions(cfg, project, launchers, providerEnvDir, dispatchTokenFile, reads, log, paneLegion)
		opts.StreamAddress, opts.Conns, opts.LaunchGate = streamAddress, listener, launchGate
		opts.GitHubSession = githubSession
		if tokens != nil {
			opts.GitHubBundles, opts.GH = appauth.GitHubBundles(tokens, served, cfg.RepositoryRenames, installed, left, roleApps, log), reads.tools["gh"]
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
		if keepLogin != nil {
			go keepLogin(ctx)
		}
		return rt, nil
	}
}

const tmuxGitHubBrokerURLVar = "LEGION_TMUX_GITHUB_BROKER_URL"

func tmuxGitHubBroker(cfg config.Config, reads tmuxReads, log *slog.Logger) (*cipher.Client, string, func(context.Context), error) {
	getenv := func(name string) string {
		value, _ := envValue(reads.environ, name)
		return value
	}
	origin := strings.TrimSpace(getenv(tmuxGitHubBrokerURLVar))
	if origin == "" {
		return nil, "", nil, nil
	}
	broker := cipheraddr.New(strings.TrimSuffix(origin, "/"))
	address, err := url.Parse(broker.Raw())
	if err != nil || !broker.Clean() || address.Scheme != "https" || address.Hostname() == "" ||
		address.Path != "" || strings.ContainsAny(origin, "?#") {
		return nil, "", nil, errors.New(tmuxGitHubBrokerURLVar + " must be an HTTPS origin without credentials")
	}
	switch getenv(cipherclient.IdentityVar) {
	case cipherclient.IdentityMetadata, cipherclient.IdentityPool:
	default:
		return nil, "", nil, errors.New("tmux GitHub enrollment requires the daemon's machine identity")
	}
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, "", nil, err
	}
	if identity == nil {
		return nil, "", nil, errors.New("tmux GitHub enrollment found no daemon machine identity")
	}
	binary, err := ToolPastLauncher(getenv("PATH"), cfg.StateDir, "agent-secrets")
	if err != nil {
		return nil, "", nil, err
	}
	if binary == "" {
		return nil, "", nil, errors.New("tmux GitHub enrollment requires agent-secrets on the daemon PATH")
	}
	key, err := tmuxLauncherKey(filepath.Join(cfg.StateDir, "tmux-github-launcher.pem"))
	if err != nil {
		return nil, "", nil, err
	}
	pin, err := cipher.PublicKeyThumbprint(&key.PublicKey)
	if err != nil {
		return nil, "", nil, err
	}
	log.Info("legion daemon: pin the tmux launcher key in Cipher", "BROKER_TMUX_LAUNCHER_THUMBPRINT", pin)
	httpClient := secretsBrokerClient()
	trade, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: dispatch.DaemonSession(cfg.Project),
		HTTP: httpClient, Log: log,
	})
	if err != nil {
		return nil, "", nil, err
	}
	client := &cipher.Client{URL: broker.Raw(), HTTP: httpClient, Log: log}
	client.MachineLauncher = func(ctx context.Context) (string, *ecdsa.PrivateKey, error) {
		token, err := trade.Token(ctx)
		if err != nil {
			return "", nil, err
		}
		return token.CredentialID, key, nil
	}
	keepLogin := func(ctx context.Context) {
		if err := trade.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil }); err != nil && ctx.Err() == nil {
			log.Error("tmux GitHub launcher login stopped", "error", err)
		}
	}
	return client, binary, keepLogin, nil
}

func tmuxLauncherKey(path string) (*ecdsa.PrivateKey, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		writeErr := pem.Encode(file, &pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
		if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
			return nil, err
		}
		return key, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, errors.New("unsafe tmux GitHub launcher key file")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(encoded)
	if block == nil || block.Type != "EC PRIVATE KEY" || len(rest) != 0 {
		return nil, errors.New("invalid tmux GitHub launcher key file")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil || key.Curve != elliptic.P256() {
		return nil, errors.New("invalid tmux GitHub launcher key")
	}
	return key, nil
}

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

func tmuxOptions(cfg config.Config, project string, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads, log *slog.Logger, paneLegion string) tmux.Options {
	opts := tmux.Options{
		Project:                 project,
		StateDir:                cfg.StateDir,
		DaemonURL:               cfg.DaemonURL,
		EnvoyURL:                cfg.EnvoyURL,
		NatsURLs:                cfg.NatsURLs,
		DispatchURL:             cfg.DispatchURL,
		DispatchTokenFile:       dispatchTokenFile,
		DispatchTokenBroker:     cfg.DispatchTokenBroker,
		Launchers:               launchers,
		StopGrace:               cfg.WorkerStopTimeout,
		ProbeInterval:           cfg.ProbeInterval,
		ProviderEnvDir:          providerEnvDir,
		RoleConfigFiles:         cfg.RoleConfigFiles,
		LeakCheckManifestSHA256: cfg.LeakCheck.ManifestSHA256,
		PaneUser:                reads.pane,
		TmuxPath:                reads.tmuxPath,
		Environ:                 reads.environ,
		Log:                     log,
		Executable:              func() (string, error) { return paneLegion, nil },
	}
	if block := cfg.Runtime.Tmux; block != nil {
		opts.PaneEnv, opts.PiConfigFiles, opts.TakeOver = block.PaneEnv, block.PiConfigFiles, block.TakeOver
	}
	opts.ExperimentVariants = experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	return opts
}

func reconfigureCloneCredential(ctx context.Context, cfg config.Config, tools map[string]string, acts paneActs, log *slog.Logger) error {
	if tools == nil {
		return nil
	}
	ctx, done := paneuser.WithBoundOf(ctx, paneuser.OpConfigureCredential, programbound.Of(&cloneCredentialFixUpBound))
	defer done()
	err := acts.ConfigureCloneCredential(ctx, cfg.StateDir, paneuser.Entries{
		Log: log, Level: slog.LevelInfo,
		Message: "legion daemon set the shared clone's git credential helper",
		Summary: "legion daemon set the git credential helper of more shared clones than it names with a line each, and counts the rest here",
		Attrs:   []any{"helper", workspace.GitHubCredentialHelper},
	}, paneuser.Entries{
		Log: log, Level: slog.LevelWarn,
		Message: "legion daemon: the boot's credential fix-up passed over an entry below the shared clones that it could not configure, and the boot goes on; a clone passed keeps the helper it had until its repository's next provision writes it again. Look at it, and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
		Summary: "legion daemon: the boot's credential fix-up passed over more entries below the shared clones than it names with a line each, and counts the rest here; it passed over every one of them, and the boot goes on. Look below the shared clones, and remove what a pane left there (docs/deployment.md, \"Running panes as their own user\")",
	}, log)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return err
}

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

func paneUsersSharedClones(stateDir string, passed func(path, why string)) []workspace.Workspace {
	var clones []workspace.Workspace
	for _, path := range paneuser.SharedClones(workspace.CloneRoot(stateDir), passed) {
		repo, err := ghrepo.Parse("the shared clone "+path, filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path))
		if err != nil {
			passed(path, err.Error())
			continue
		}
		clones = append(clones, workspace.Workspace{Clone: path, Repo: repo})
	}
	return clones
}

func refuseWhatThePaneUserDoesNotOwn(stateDir string, pane *paneuser.Deployment, log *slog.Logger) error {
	if pane == nil {
		return nil
	}
	account := pane.Account()
	clones, workspaces := workspace.CloneRoot(stateDir), workspace.WorkspaceRoot(stateDir)
	below := func(row string) string { return filepath.Join(row, "*") }
	for _, found := range []struct {
		what  string
		row   string
		depth int
	}{
		{"shared clone", clones, 2},
		{"workspace", workspaces, 3},
	} {
		path, owner := paneuser.EarlierClone(found.row, found.depth, account, log)
		if path == "" {
			continue
		}
		return fmt.Errorf("runtime.tmux.pane_user is %s (uid %d), and the %s %s belongs to uid %d: under a pane user every clone and workspace on this host is that user's, made and written by its own helper, and this daemon writes none of them. Stop the daemon and run, as root, `chown -R %s: %s %s`, then start it again (docs/deployment.md). This daemon re-owns nothing itself: a walk of every clone at each boot costs a walk of the whole volume, and one stopped partway leaves a tree half of each user's",
			account.Name, account.UID, found.what, path, owner, account.Name, below(clones), below(workspaces))
	}
	return nil
}
