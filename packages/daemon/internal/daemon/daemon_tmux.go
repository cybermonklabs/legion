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

// prepareTmux is what panes on this host need beyond readBoot's: the plugin gate on the OMP
// invocation readBoot resolved, the panes' Dispatch bearer (bootReads.paneDispatchToken, never the
// daemon's traded token) written where every pane reads it, and the provider keys resolved from
// secretsd into the files every pane's shim reads. The worker stream is a unix socket under the
// state directory (decision 2 — no configuration key). The runtime gets a Launcher for each backend
// readBoot resolved (tmuxReads.launches); the gate and the model-fallback read are Oh My Pi's,
// since the architect runs on it alone (runtime.Backends).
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
	if paneDispatchToken != "" {
		var err error
		if dispatchTokenFile, err = runtime.WriteDispatchTokenFile(cfg.StateDir, paneDispatchToken, p.paneModes); err != nil {
			return fmt.Errorf("write the pane Dispatch token file: %w", err)
		}
	}
	// Last of the refusals: resolving a human-tier key may cost a YubiKey tap, which a
	// configuration refused a line earlier should never have asked for.
	providerEnvDir, err := config.MaterializeProviderKeys(cfg.ProviderKeys, cfg.StateDir, o.environment(), p.paneModes, log)
	if err != nil {
		return err
	}
	if p.newRuntime == nil {
		env, err := gateEnvironment(os.Environ(), providerEnvDir, cfg.Runtime.Tmux, reads.pane.Account())
		if err != nil {
			return err
		}
		// Every Oh My Pi below is a pane's own, so under a pane user it runs as that user, in a
		// helper of its own (the gate whole, the capability reads one run each), and it runs in
		// `<state_dir>/panes` rather than the state directory: that is the one directory below
		// the state directory the pane user writes, and the state directory itself it may pass
		// through and not list (paneuser.Modes.Root).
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
		// Under a pane user every run of the gate, the boot's as each launch's, makes one attempt
		// of the load probe under a deadline of its own (verifyBeforeLaunch): the profile it
		// reads is one a pane writes, so the boot logs a refusal and goes on (below), and a pane
		// whose probe hangs, or that stops the gate's helper, holds the boot no longer than that
		// one attempt. With no pane user the boot's gate waits a transient failure out
		// (bootprobe.Daemon) and its refusal stops the boot.
		verify := gate.verify
		if reads.pane != nil {
			verify = gate.verifyBeforeLaunch
		}
		// The role overlays first: a cheap read whose refusal names the operator's file, before the
		// plugin gate's slower load probes. Then whether the pane's Oh My Pi takes the
		// --resume-in-cwd every resume carries, once the plugin gate has seen it load.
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
			// Under a pane user the boot goes on past a gate that refuses (below), so each launch
			// runs the whole gate again as that user before its pane starts: the overlays' check,
			// each of its runs under the run op's own bound, then the one attempt of the load
			// probe, then the read of whether its Oh My Pi takes --resume-in-cwd. Launches that ask
			// while a run is in flight share the next run (sharedGate), so the boot that relaunches
			// every claim does not run the gate once per claim at once. A launch whose pane would
			// not load Legion's plugins, or whose Oh My Pi would stop at --resume-in-cwd, fails with
			// the gate's reason, and one after the profile or the install is put right starts, with
			// no restart.
			//
			// Where the boot's probe of the pane user proved nothing, because it ended before it
			// answered or finished or the daemon could not read its self-test helper's /proc
			// entry (readTmux), the launch first runs that probe again, and is refused with its
			// reason until a run of it answers with no fault, finishes and reads that entry
			// (launchProbe), so no pane starts on a setup no probe has proven.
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
		p.newRuntime = tmuxRuntime(cfg, p, launchers, providerEnvDir, dispatchTokenFile, reads, githubSession, keepLogin, log)
	}
	if reads.pane != nil && p.gate != nil {
		// Under a pane user the gate reads that user's Oh My Pi profile, which every pane loads
		// and can write, and a pane cannot stop a boot: the gate made one attempt under a
		// deadline of its own (verifyBeforeLaunch), its refusal or its end is one line, and each
		// launch runs the gate again before its pane starts, failing with the same reason until
		// the profile is put right (launchGate, which runs the gate as it was built above). The
		// refusal is the helper's, cut where the act read it (PaneAct), with the bytes it cut
		// named. A gate that a stop of the boot ended answers that end, which run reads.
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

// checkPaneResumeInCWD is the boot gate's read of whether the host's Oh My Pi, run as a pane runs
// it (image: the configured invocation behind omp_launch_prefix, under the pane's environment),
// takes --resume-in-cwd, which every Oh My Pi resume a pane makes carries (tmux's innerCommand), so
// the resumed session runs in the pane's launch directory and not in the directory it was saved
// in. One `--help` read answers it (capabilities.ReadOmpSessionFlags). Help that lists no such
// flag refuses the boot, and so does help that could not be read, since an Oh My Pi that does not
// take the flag stops at it and no resumed role would start: the refusal names the invocation as
// Image.Shown has it, never a launch-prefix argument, and its version, or that the version could
// not be read. A deployment that runs no role on Oh My Pi resumes none (config.Backends) and
// reads nothing; the architect runs on Oh My Pi alone, so every deployment reads it today.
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

// checkPaneRoleOverlays is the boot gate's read of the overlays each role names beyond the
// operator's own (config.Config.OverlayRoles: Legion's, then each role the deployment defines),
// as that role's pane will start Oh My Pi: its PI_CONFIG_FILES,
// runtime.tmux.pi_config_files then the role's own files (role_config_files) and, for a workflow
// role of a project that declares an arm naming overlays, that arm's files after them
// (runtime.RoleOverlayValues, which the image probe's manifest builds its values with too), each
// file read and each read alone by image's Oh My Pi (capabilities.CheckOverlays), so a file a
// pane's Oh My Pi would refuse refuses the boot, naming the key and the file, rather than every
// launch that names it; under a pane user, whose Oh My Pi profile a pane writes, the boot logs
// that refusal and goes on, and each launch runs this read again and fails with it (prepareTmux's
// gate and launchGate). Legion names no overlay of its own, so those lists are the whole of a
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
// the daemon has them, are every tree pane's gh bundle (appauth.GitHubBundles, minted as the App
// the pane's role acts as on its issue, as the boot's one reader of a claim's App answers it,
// roleApps: a role the plan in force of the issue defines as the App of its type, and any other
// role the deployment defines as the App its github_app names, plan.deploymentApps) and the
// controller pane's own (appauth.ControllerCredential), which its refresh asks by the default
// owner its launch recorded, both built over the owner accounts each App is installed on, which
// the bundle reads at every build (appauth.Manager.InstalledOwners: from GitHub each time under
// the App's JWT; in token mode the App's token_command's release of every installation, which may
// be that of a run that finished up to appauth's finishedRunKeep before) and no repository list
// bounds, and over the rename rule's answer of whether a repository is served
// (p.repositories.servesRepository), with gh, the real gh boot resolved
// (daemonTools, reads.tools), the one each pane's `legion gh` runs, and the repository each
// claim's issue works (claimRepository over the workflow's repository), which an adopted pane's
// gh bundle is built for, whose directory (ghconfig.RouteDir) is the bundle's default; a daemon
// with no GitHub Apps hands the runtime none, and its panes hold no gh files. The records the
// credentials write are p's (plan.installed, plan.left). p.launchGate, nil for none, is what the
// runtime runs first of every launch (tmux.Options.LaunchGate). Each of p's fields is read when
// tmuxRuntime is called, not when the factory runs. The private server's environment is
// scrubbed before anything is launched on it.
//
// reads is what boot read of this host for the runtime (readTmux): the daemon's own
// environment, the tmux every command of the runtime runs and every pane's marker command names
// (resolveTmux), and the pane user whole, nil for a deployment that names none. tmuxOptions
// hands all of them over in one place.
func tmuxRuntime(cfg config.Config, p *plan, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads, githubSession *tmux.GitHubSession, keepLogin func(context.Context), log *slog.Logger) runtimeFactory {
	project, served, installed, left, launchGate := p.project, p.repositories.servesRepository, p.installed, p.left, p.launchGate
	return func(ctx context.Context, listener *stream.Listener, streamAddress string, tokens appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		_ func() bool) (runtime.Runtime, error) {
		opts := tmuxOptions(cfg, project, launchers, providerEnvDir, dispatchTokenFile, reads, log)
		opts.StreamAddress, opts.Conns, opts.LaunchGate = streamAddress, listener, launchGate
		opts.GitHubSession = githubSession
		if githubSession != nil {
			opts.GH = reads.tools["gh"]
		}
		if tokens != nil {
			// The two records the credentials write, shared by both as the Kubernetes runtime's
			// three share them (appauth.Installed and appauth.LeftOut, kubernetes.go's
			// sandboxRuntime). Both are the daemon's own (plan.installed, plan.left), since
			// every launch's addressing reads the owners its App reaches out of them. A pane
			// projects nothing and nothing compares one against left — a directory left out
			// of one pane's bundle is left out of the next pane's by the mint, not by a
			// record — so the addressing is this runtime's one reader of it. Each memo reads
			// the role's App over roleApps, the boot's claim-App reader.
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
	if reads.pane == nil || reads.pane.Account().UID == os.Geteuid() {
		return nil, "", nil, errors.New("tmux GitHub enrollment requires a pane user distinct from the daemon")
	}
	switch getenv(cipherclient.IdentityVar) {
	case cipherclient.IdentityMetadata, cipherclient.IdentityPool:
	default:
		return nil, "", nil, errors.New("tmux GitHub enrollment requires a daemon machine identity (AGENT_SECRETS_MACHINE_IDENTITY)")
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

// Cipher binds a machine launcher to the thumbprint of its key. Keep that key
// in daemon-only state so a restarted daemon still owns its earlier claims.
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

// tmuxOptions translates the configuration and what boot read of this host into the tmux
// runtime's Options, all but the worker stream and the GitHub credential function, which boot
// hands the factory: the `runtime.tmux` block's pane variables, Oh My Pi overlays and take_over
// among them, each role's own overlays (role_config_files), every declared experiment's arms
// (experiment.DeclaredVariants), and the checker of the deployment's shared leak check
// (leak_check), which every pane is told.
//
// reads is what readTmux read, handed over whole here: the pane user (tmuxReads.pane, nil where
// the deployment names none), whose group and modes every file a launch writes is given and
// whose switch every act the daemon may no longer make in its own process runs through; the tmux
// the runtime runs, which boot resolved from the daemon's environment (resolveTmux); and that
// environment itself (overrides.environment()), which every pane inherits less the names Legion
// owns and, under a pane user, less the names of the daemon's own account
// (tmux.PaneUserEnvironment): the runtime reads the environment readBoot checked, never this
// process's own, so a test and a daemon are told the same thing.
func tmuxOptions(cfg config.Config, project string, launchers map[runtime.Backend]tmux.Launcher, providerEnvDir, dispatchTokenFile string, reads tmuxReads, log *slog.Logger) tmux.Options {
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
		ProviderEnvDir:          providerEnvDir,
		RoleConfigFiles:         cfg.RoleConfigFiles,
		LeakCheckManifestSHA256: cfg.LeakCheck.ManifestSHA256,
		PaneUser:                reads.pane,
		TmuxPath:                reads.tmuxPath,
		Environ:                 reads.environ,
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
// is nothing to do: provisioning writes the helper into a clone it makes, and a configuration with
// no repository resolved no git to run. It runs under its own bound, cloneCredentialFixUpBound,
// whose end names the configure-credential op and that bound (paneuser.BoundError) in either mode:
// under a pane user the switch answers the bound's end itself, and with no pane user, whose git
// runs in the daemon's own process and says of that end only that its command timed out, the
// bound's end is said before the fix-up's error here.
//
// Under a pane user the whole of it runs in that user's own helper (acts): the clones belong to
// it, and git answers nothing of a clone the daemon cannot enter. The daemon logs each clone the
// helper names, as it logs each one it rewrote itself, and each entry the helper passed over with
// why (ConfigurePaneUsersCloneCredentials). That user writes every directory the clones stand
// in, and owns the helper, so nothing of the fix-up stops such a boot: an act that fails whole —
// its helper refused, ended at its bound, or a line of its refused as untrusted — is one line
// with the reason, which names the clones the helper said it had not configured where it said so,
// and the boot goes on (paneUserActs.ConfigureCloneCredential). A clone left unconfigured keeps
// the helper it had until its repository's next provision writes it again (workspace.Provision),
// which fails that provision alone where git still cannot. With no pane user every clone is the
// daemon's own, and the fix-up's error stops the boot, as it always has
// (ownActs.ConfigureCloneCredential).
//
// The helper is the pane user's, so how many clones and entries it names, and how long each name
// and reason is, are that user's to choose: the clones rewritten and the entries passed are each
// one step's entries (paneuser.Entries), which the act names within that bound itself
// (paneuser.StepLog), the first paneuser.EntriesLogged of each named and the rest counted in one
// line, and every path and reason the helper wrote cut to paneuser.LineKept. The error the act
// answers was cut where the act read it (PaneAct), and names the bytes it cut itself, so its line
// logs it as it is.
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

// paneUsersSharedClones is every shared clone under stateDir as a deployment with a pane user
// reads them, in path order: each that paneuser.SharedClones finds, reached through no symlink
// and holding a `.git` directory, whose `<owner>/<repo>` names a repository (ghrepo.Parse), with
// the repository as its path spells it. The pane user writes every directory the clones stand in,
// so anything else there may be a pane's own: each such entry is handed to passed with its path
// and why, and the read goes on past it, so nothing a pane left there stops a boot.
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

// refuseWhatThePaneUserDoesNotOwn refuses a deployment whose state directory holds a shared
// clone or an issue's workspace that an earlier daemon made as its own user, naming the one
// command that puts it right. Under a pane user every one of them is made by that user's helper
// and belongs to it; one an earlier daemon made belongs to the daemon's own user, which that
// helper may not write, so its first provision would fail halfway through a repository's clone. A
// deployment that names no pane user is told nothing here: every clone is the daemon's own, as it
// always was. A retired review clone an earlier build kept under `reviews` is no part of it: the
// daemon removes it in its own process under either mode (outbox.removeWorkspace), and the pane
// user writes nothing there.
//
// readTmux makes it, so the boot and `legion config check` refuse the same state from the same
// read. The pane user writes the directories these stand in, so a pane may put a symlink, a file
// or a directory of its own, or one of the daemon's it moved, at any name there, and none of them
// may stop a boot. paneuser.EarlierClone walks each row with no symlink followed and takes for an
// earlier daemon's clone only what no pane can make: a directory of the daemon's user with no
// setgid bit, reached from its row through such directories alone, whose `.jj` or `.git` is a
// directory of the daemon's user. Every other entry is passed and the boot goes on; a symlink, a
// file or a directory of another user's that the walk meets is logged on log, one line each.
// Nothing is renamed aside, since the daemon itself writes at none of these names, so the check,
// whose logger drops every line (CheckStart), passes the same entries with no word and writes
// nothing either.
//
// The walk stops at a clone's own directory, and nothing is re-owned: the ownership of what is
// below it is the operator's `chown -R` to change while the daemon is stopped. A walk of every
// clone at each boot would cost a whole-tree walk of the volume, and one stopped partway would
// leave a tree half of each user's.
//
// The command names what lies below `repos/github.com` and `workspaces` and never one of those
// two itself. Each is a row of the state directory's own table, which the daemon makes and gives
// its mode and its group at every boot (paneuser.PrepareStateDir): a row handed to the pane user
// takes neither from a daemon that no longer owns it — fchown and fchmod answer EPERM — and a
// `repos/github.com` of that user's is an entry the next boot renames aside, stranding every
// clone under it. One level below each row is where the helper's own directories start: the
// owner of a shared clone (workspace.CloneRoot) and of an issue's workspace
// (workspace.WorkspaceRoot, workspace.Location). Each walk's depth is where those stand below
// their row: a shared clone at `<owner>/<repo>`, and a workspace at `<owner>/<repo>/<issue>`.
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
