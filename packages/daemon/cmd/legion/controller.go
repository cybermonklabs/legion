package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

// controllerSecretVariable names the controller capability's secret: its file is written under it,
// and the session finds that file through the variable with "_FILE" appended, as every pane finds
// a secret file.
const controllerSecretVariable = "LEGION_CONTROLLER_SECRET"

// controllerPersonTradeVar is the TypeScript broker client's setting that turns its person trade
// off (PERSON_TRADE_VAR, packages/cipher-client/src/signins.ts), which controllerEnvironment sets
// to "off" under every configuration. That client trades the controller's own Dispatch credential
// under `dispatch_token_broker`, and its Envoy credential wherever no bearer names one, and on a
// machine where the operator ran `agent-secrets login` it would trade that person's sign-in, which
// the controller finds under the operator's HOME, the HOME it keeps: the controller would write
// Dispatch and speak on Envoy in its operator's name. agent-secrets neither reads this variable
// nor strips it (its name lies outside the AGENT_SECRETS_ prefix that the exec form drops from
// its child: sessionIdentityVars and buildChildEnv, packages/envoy/cmd/cipher/main.go), so
// the controller's own agent-secrets reads are signed exactly as they are without it, and a
// `dispatch` command it runs under `agent-secrets NAME --` keeps the setting.
const controllerPersonTradeVar = "PERSON_SIGNIN_TRADE"

// stdinIsTerminal says whether this process's stdin is a terminal; a test replaces it.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// newControllerStartCommand is `legion controller start` (controllerStart). stderr takes the
// command's own lines, through the URL rule (newRoot), and attempts is the process's stderr as it
// is, which the Oh My Pi probe hands each foreground attempt as that child's own.
func newControllerStartCommand(stderr, attempts io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "start --config <controller.yaml>",
		Short: "start the operator's controller from controller.yaml",
		Args:  noArguments,
	}
	configPath := cmd.Flags().String("config", "", "path to the operator-side controller.yaml (required)")
	daemonURL := cmd.Flags().String("daemon-url", "", "the daemon's API address, overriding the file's daemon_url")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		if *configPath == "" {
			return refuse(cmd, "--config is required")
		}
		code, err := controllerStart(ctx, *configPath, *daemonURL, stderr, attempts)
		if err != nil {
			// Through the URL rule (printRefusal): a refusal that names the daemon names daemon_url
			// as written, and a *url.Error masks only its password.
			printRefusal(stderr, "legion controller start", err)
			return 1
		}
		return code
	})
	return cmd
}

// controllerStart is `legion controller start`, the operator's side of the controller under
// `controller: operator`, where the daemon launches none. In order, and nothing is kept, and nothing
// but the probe is launched, until the daemon has answered: read the strict operator-side file;
// refuse an operator token file others can read, then a stdin that is no terminal (stdinIsTerminal:
// given a positional word there, Oh My Pi runs headless print mode, which would run the start
// command after the mint revoked the running controller), a blank or unreadable Envoy token file,
// a NATS nkey seed file that is blank, unreadable, or holds no nkey user seed, a configured
// `dispatch_url` whose file names neither of the two Dispatch credentials, a secrets broker that
// refuses this machine's identity under `dispatch_token_broker` (controllerDispatchBroker) and a
// blank or unreadable Dispatch token file under `dispatch_token_file`, an instructions file that
// is missing or blank, and an Oh My Pi invocation that does not resolve;
// then probe the launch prefix and the resolved Oh My Pi invocation with the controller's
// credentials and legacy placeholder profile and start message, in
// `<state_dir>/controller`, created for it, at the operator's terminal — and refuse a
// pi-legion it does not load, loads without pi-envoy or beside the pre-split package, or loads
// speaking another daemon API contract than this binary's, each of which would refuse the
// controller at session start (daemon.ProbeController). The probe
// runs `omp models`, which starts no session, so it neither registers, takes the controller role,
// nor reads a controller secret. Then fetch the controller secret with the operator token as a
// bearer, naming the contract the probe held the plugin to, which the daemon refuses before it
// mints when it is not its own (the daemon mints a fresh capability and revokes the previous
// controller's); write it 0600 under the local state directory beside the `legion` launcher and
// the deployment instructions; then fetch the controller's GitHub credential
// (fetchControllerCredential) and write it under `<state_dir>/gh` for `gh` to read, or, on a
// daemon with no GitHub App for this project, an empty 0700 directory and nothing else; any other
// refusal of that fetch is a failure like every other here, before Oh My Pi runs. A fetch that
// found a credential starts a goroutine that re-fetches and rewrites that directory every
// controllerGitHubRefreshInterval while Oh My Pi runs, logging to
// `<state_dir>/github-credential.log` rather than this process's streams, and stopping when Oh My
// Pi exits or the daemon says the capability is no longer current
// (controllerCredentialSuperseded); then run Oh My Pi interactive — the launch prefix and the
// resolved invocation with one `--append-system-prompt` naming the file the joined controller
// prompt is written to (`<state_dir>/secrets/<controller claim>-<run>-system-prompt.md`, this
// run's own, removed when Oh My Pi exits), and the one
// positional word daemon.ControllerStartCommand, no `--resume`, no `--mode rpc`, and
// daemon.ControllerStartForProfile's selected message as LEGION_CONTROLLER_START_MESSAGE for that
// pi-legion command to send as the first turn — in the foreground with that environment, and
// answer its exit code. A refusal before the secret is written removes the directories made for
// the probe, so the state directory is as it was. attempts is the stderr each foreground attempt
// of the probe writes to as its own (newControllerStartCommand).
func controllerStart(ctx context.Context, configPath, daemonURL string, stderr, attempts io.Writer) (int, error) {
	absolute, err := filepath.EvalSymlinks(configPath)
	if err == nil {
		absolute, err = filepath.Abs(absolute)
	}
	if err != nil {
		return 0, fmt.Errorf("controller configuration %s could not be read: %w", configPath, err)
	}
	cfg, err := config.LoadController(absolute, daemonURL)
	if err != nil {
		return 0, err
	}
	operatorToken, err := config.ReadPrivateSecretPointer("operator_token_file", cfg.OperatorTokenFile)
	if err != nil {
		return 0, err
	}
	// Before every other check, but after the operator token file's own, which a script with no
	// terminal relies on reaching: with a positional word and a stdin that is no terminal, Oh My Pi
	// runs print mode, headless, and would run the start command only after the mint had revoked the
	// running controller.
	if !stdinIsTerminal() {
		return 0, errors.New("stdin is not a terminal: Oh My Pi would run headless print mode, running the controller start command after the daemon's mint had revoked the running controller; run `legion controller start` at a terminal")
	}
	// Every check this machine can make on its own comes before the fetch, and none of them writes
	// under the state directory but the probe's own directory, removed again on a refusal: the
	// daemon mints a fresh capability on every request and revokes the incumbent controller's, so
	// a failure found here never cuts the running controller off for nothing.
	if cfg.EnvoyTokenFile != "" {
		if _, err := config.ReadSecretPointer("envoy_token_file", cfg.EnvoyTokenFile); err != nil {
			return 0, err
		}
	}
	if cfg.NatsNkeySeedFile != "" {
		if _, err := natsauth.SeedFile(cfg.NatsNkeySeedFile); err != nil {
			return 0, err
		}
	}
	// Exactly one credential writes the configured Dispatch, and the file says which: the bearer
	// `dispatch_token_file` points at, read here as every other pointer is, or this machine's own
	// identity (`dispatch_token_broker`), traded at the secrets broker once here to prove the
	// controller can hold a credential at all (controllerDispatchBroker). The loader takes a
	// `dispatch_url` with neither, since it reads no environment and the broker route is proved
	// only by trading; naming neither here is a controller that could write nothing, so the start
	// refuses it by name.
	switch {
	case cfg.DispatchURL == "":
	case cfg.DispatchTokenBroker:
		if err := controllerDispatchBroker(ctx, stderr); err != nil {
			return 0, err
		}
	case cfg.DispatchTokenFile != "":
		if _, err := config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile); err != nil {
			return 0, err
		}
	default:
		return 0, errors.New("dispatch_url is configured with no Dispatch credential: set dispatch_token_file to the bearer's file, or dispatch_token_broker: true where this machine proves an identity of its own and the controller's session trades it at the secrets broker")
	}
	if cfg.InstructionsPath != "" {
		if _, err := cfg.ReadInstructions(); err != nil {
			return 0, err
		}
	}
	invocation, err := omplaunch.ResolveInvocation(cfg.OmpInvocation, os.Getenv)
	if err != nil {
		return 0, err
	}
	stateDir := cfg.StateDir
	if stateDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return 0, fmt.Errorf("find the home directory the controller's state lives under: %w", err)
		}
		stateDir = filepath.Join(filepath.Dir(registry.Path(nil, home)), cfg.Project+"-controller")
	}
	controllerDir := filepath.Join(stateDir, "controller")
	token := string(legionclaim.ControllerToken(cfg.Project))
	gh, err := controllerRealGH(stateDir)
	if err != nil {
		return 0, err
	}
	// One environment, probed and then launched: the operator's own with the controller's set on
	// top, later pairs replacing inherited values of the same name. The controller is pane-side, so
	// the daemon's own NATS seed, which an operator shell that also runs a daemon may export, is
	// dropped by value and by pointer, and so is the pointer to the daemon's own NATS service token
	// (NATS_DAEMON_SERVICE_TOKEN_FILE), the daemon's credential and never a pane's; its pane seed
	// pointer is the controller's set's. A pane's boot token, which a start from inside a Legion
	// pane inherits, is dropped too: the plugin takes a controller carrying one for a controller the
	// daemon launched (`controller: daemon`). So is the
	// table of every role's identity such a start inherits (runtime.RoleIdentitiesVariable): a
	// controller pushes nothing, and its process has no table, as the daemon's controller has none.
	// So are the Slack channels the daemon tells its own controller (LEGION_SLACK_CHANNELS): only that
	// controller hears a project's mentions, and an inherited list is no project's word for this
	// one. So is OMP_SESSION_EXCLUSIVE (runtime.SessionExclusiveVariable), which a resumed pane is
	// told: this controller resumes no recorded session, and an inherited value would stop it where
	// Oh My Pi would otherwise move a held session to a new id.
	// A session REST budget inherited from a role is dropped too: an operator-run controller
	// takes the built-in default, not that role's daemon setting.
	// A machine that holds its Dispatch credential at the broker drops the operator's own
	// Dispatch bearer and pointer as well: either
	// would be presented in place of the traded token as a bearer Dispatch refuses
	// (controllerDispatchBroker). The drop is not the whole of it — the
	// operator's HOME is the controller's, and the envoy.json there holds that person's
	// `dispatch.token`, which no delete here reaches — so the controller's set carries
	// DISPATCH_TOKEN_BROKER, the session's word that its Dispatch credential is this machine's
	// own identity and nothing else, under which the client reads no bearer from any source and
	// turns Dispatch off saying so when it can trade none (dispatch-config.ts, dispatchTarget).
	// The same HOME holds the operator's `agent-secrets login` sign-in, which the client would
	// trade for the controller's own Dispatch and Envoy credentials, so the set also carries
	// PERSON_SIGNIN_TRADE=off under every configuration (controllerPersonTradeVar).
	// After probing, the daemon's answer selects LEGION_ROLE_PROFILE and
	// LEGION_CONTROLLER_START_MESSAGE, and rebuilt adds its agent extension to the invocation.
	// The pre-mint probe does not load that rebuilt-only catalog. GH_CONFIG_DIR changes too:
	// it names the default owner's directory only once the credential fetch names that owner.
	env := processEnvironment()
	delete(env, natsauth.DaemonSeedVariable)
	delete(env, natsauth.DaemonSeedFileVariable)
	delete(env, natsauth.ServiceTokenFileVariable)
	delete(env, "LEGION_BOOT_TOKEN")
	delete(env, "LEGION_BOOT_TOKEN_FILE")
	delete(env, runtime.RoleIdentitiesVariable)
	delete(env, "LEGION_SLACK_CHANNELS")
	delete(env, runtime.SessionExclusiveVariable)
	delete(env, ghconfig.SessionRESTBudgetVariable)
	if cfg.DispatchTokenBroker {
		delete(env, "DISPATCH_TOKEN")
		delete(env, "DISPATCH_TOKEN_FILE")
	}
	for _, pair := range controllerEnvironment(cfg, stateDir, runtime.SecretFilePath(stateDir, token), gh) {
		env[pair[0]] = pair[1]
	}
	created, err := makeDirs(controllerDir)
	if err != nil {
		return 0, err
	}
	// The state's repositories block (GET /legion/v1/state, unauthenticated) is read and
	// validated before the capability mint: the mint revokes the incumbent controller's
	// registration and grants (api.controllerSecret), so an unusable block found here must never
	// cut a running controller off for a replacement that will not start.
	if err := checkControllerRepositories(ctx, cfg.DaemonURL); err != nil {
		removeDirs(created)
		return 0, err
	}
	fmt.Fprintf(stderr, "[legion] checking the controller's Oh My Pi (%s) in %s before the daemon mints a capability\n",
		omplaunch.WithPrefixShown(cfg.OmpLaunchPrefix, invocation), controllerDir)
	answer, err := probeAndMint(ctx, cfg.DaemonURL, daemon.ControllerProbe{
		Omp: invocation, Prefix: cfg.OmpLaunchPrefix, Env: env, WorkDir: controllerDir, Stdin: os.Stdin, Stderr: attempts,
		Contract: api.DaemonAPIVersion(), Log: slog.New(slog.NewTextHandler(stderr, redact.HandlerOptions(nil))),
	}, operatorToken)
	if err != nil {
		removeDirs(created)
		return 0, err
	}

	profile := config.RoleProfile(answer.RoleProfile)
	if !profile.Known() {
		removeDirs(created)
		return 0, fmt.Errorf("controller secret answered an unsupported role profile")
	}
	env[config.RoleProfileVariable] = profile.Word()
	env["LEGION_CONTROLLER_START_MESSAGE"] = daemon.ControllerStartForProfile(profile)
	agentCatalog, err := omplaunch.InstalledAgentCatalog(env, controllerDir, profile.Word())
	if err != nil {
		removeDirs(created)
		return 0, fmt.Errorf("select the controller's agent catalog: %w", err)
	}
	if agentCatalog != "" {
		invocation += " --extension " + shellprefix.Word(agentCatalog)
	}
	if _, err := runtime.WriteSecretFile(stateDir, token, controllerSecretVariable, answer.Secret); err != nil {
		return 0, fmt.Errorf("write the controller secret: %w", err)
	}
	stopGitHubRefresh, defaultOwner, reach, err := controllerStartGitHubCredential(ctx, cfg.DaemonURL, answer.Secret, stateDir, stderr)
	if err != nil {
		return 0, err
	}
	defer stopGitHubRefresh()
	if defaultOwner != "" {
		env["GH_CONFIG_DIR"] = ghconfig.Dir(controllerGHDir(stateDir), defaultOwner)
	}
	composer, err := prompts.New(stateDir, profile)
	if err != nil {
		return 0, fmt.Errorf("snapshot controller role prompts: %w", err)
	}
	// The repository role file is read as the daemon read it (prompts.ParseRepositoryRole): its
	// mode decides which of Legion's controller text the controller keeps, and its text comes after
	// that. Its repository's skills go where the controller's Oh My Pi finds a repository's skills
	// (writeRepositorySkills).
	repositoryRole, err := prompts.ParseRepositoryRole(answer.RepositoryRole)
	if err != nil {
		return 0, fmt.Errorf("read the controller's repository role file the daemon answered: %w", err)
	}
	controllerPrompts, err := daemon.ControllerPromptPaths(composer, false, repositoryRole.Mode)
	if err != nil {
		return 0, err
	}
	if err := writeRepositorySkills(controllerDir, answer.RepositorySkills); err != nil {
		return 0, err
	}
	executable, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("resolve the legion executable the controller's launcher runs: %w", err)
	}
	// The controller inherits the operator's PATH (controllerEnvironment), so Install reads its
	// first git there to decide whether the launcher directory holds a git wrapper.
	if err := workerbin.Install(stateDir, executable, os.Getenv("PATH")); err != nil {
		return 0, err
	}
	instructionsFile := ""
	if cfg.InstructionsPath != "" {
		if instructionsFile, err = cfg.MaterializeInstructions(stateDir); err != nil {
			return 0, err
		}
	}
	// The design-gate steps the daemon gates, then the owner accounts the controller's GitHub App
	// is installed on, is the controller's addressing. The owners are the ones the
	// daemon has just answered with the controller's gh bundle (controllerStartGitHubCredential,
	// controllerReach): the accounts it read the review App installed on, less any whose
	// directory the bundle does not hold, and none where the daemon has no GitHub App to act as.
	// They are not the owners of the repositories the state lists (api.RepositoriesView.Live):
	// the repositories the live records name bound no token's reach (INFRA-2543), so those name
	// too few owners where the review App is installed on an account no live record names a
	// repository of, and no owner at all where no record is live while the controller's gh still
	// holds its directories (daemon.RepositoriesClause). It is the sentence
	// a daemon that launches its own controller writes from its own read of the installations
	// (daemon.RepositoriesSentence), so the one controller prompt quotes one sentence.
	// The project's watched workflows follow, when it names any, in the line the daemon tells its
	// own controller (daemon.WatchedWorkflowsFragment), from the secret's answer: the system prompt
	// is what a turn an Envoy card starts still reads after a compaction. The list this process
	// starts with is the one its prompt names; a list changed since reaches the controller at its
	// next start.
	// The repository role file the daemon answered (api.ControllerSecretResponse.RepositoryRole:
	// its project's default repository's `.legion/roles/controller.md` under `role_profile:
	// rebuilt`), its front matter left out, comes after the role text its mode kept and before the
	// addressing, as in the prompt of the controller the daemon launches; an answer without it, an
	// older daemon's among them, adds none.
	// The start message travels as LEGION_CONTROLLER_START_MESSAGE (controllerEnvironment) and the
	// command line ends with the word daemon.ControllerStartCommand, whose doc says why.
	addressing := daemon.DesignGateFragment(answer.DesignGateSteps) + " " + daemon.RepositoriesSentence(reach)
	if len(answer.WatchedWorkflows) > 0 {
		addressing += " " + daemon.WatchedWorkflowsFragment(answer.WatchedWorkflows)
	}
	prompt, err := runtime.ComposePrompt(runtime.PromptParts{
		RolePromptPaths:            controllerPrompts,
		RepositoryRole:             repositoryRole.Text,
		Addressing:                 addressing,
		DeploymentInstructionsPath: instructionsFile,
	})
	if err != nil {
		return 0, fmt.Errorf("compose the controller's system prompt: %w", err)
	}
	// The prompt rides a file (runtime.SystemPromptFile), written before Oh My Pi starts. Oh My Pi
	// reads it once, at startup, so the file goes when this command ends. It is this run's own,
	// named for the run: the command is run again while an earlier controller still runs (the new
	// capability revokes the old), and a file both runs shared would be removed by the earlier
	// run's exit, maybe before the later run's Oh My Pi had read it, which would then start with
	// the path as its prompt and say nothing.
	promptFile, err := runtime.WriteSystemPrompt(stateDir, token+"-"+rand.Text(), prompt)
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(promptFile) }()
	command := omplaunch.WithPrefix(cfg.OmpLaunchPrefix, invocation) + " " + omplaunch.SystemPromptArgument(promptFile) +
		" " + shellprefix.Word(daemon.ControllerStartCommand)
	// daemon_url without its userinfo (redact.URL, which reads it as a URL, so a "'" in a password
	// does not end it early): the line is the operator's terminal's, and the scrollback outlives
	// the run.
	fmt.Fprintf(stderr, "[legion] starting the controller for %s against %s; state in %s\n", cfg.Project, redact.URL(cfg.DaemonURL), stateDir)
	// Interactive and in the foreground: the operator's terminal is Oh My Pi's. The child is not
	// bound to ctx — a Ctrl-C reaches Oh My Pi through the terminal's process group and is its to
	// handle, while this process, whose signals main has already caught, waits for its exit.
	omp := exec.Command("sh", "-c", command)
	omp.Dir = controllerDir
	for _, name := range slices.Sorted(maps.Keys(env)) {
		omp.Env = append(omp.Env, name+"="+env[name])
	}
	omp.Stdin, omp.Stdout, omp.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := omp.Run(); err != nil {
		switch end := procgroup.Ended(err); {
		case end.Exited != nil:
			return end.Exited.ExitCode(), nil
		case end.Signal != "":
			return 1, nil
		}
		return 0, fmt.Errorf("run Oh My Pi: %w", err)
	}
	return 0, nil
}

// controllerEnvironment is what the controller's Oh My Pi is told on top of the operator's own
// environment: the controller marker and role, the daemon, project and state directory, the Envoy,
// GitHub and Dispatch settings every pane carries, PI_SHELL_PREFIX, which keeps this state
// directory's bin (the legion launcher, the gh wrapper and, where Install writes one, the git
// wrapper) first in the agent's bash tool as on every pane, and
// LEGION_ROLE_PROFILE and LEGION_CONTROLLER_START_MESSAGE, legacy placeholders for the pre-mint
// probe. controllerStart replaces both with the daemon's answered profile and
// daemon.ControllerStartForProfile's message, which the pi-legion extension's
// daemon.ControllerStartCommand sends as the session's first turn. LEGION_GH_OWNERS_DIR names
// `<state_dir>/gh`, the gh bundle controllerStartGitHubCredential writes and keeps fresh, and
// LEGION_GH_PATH gh, the real gh the wrapper runs; GH_CONFIG_DIR names the bundle's root here, an
// empty directory when the daemon has no GitHub App, and controllerStart points it at the default
// owner's directory once the fetch names one; GH_TOKEN, GITHUB_TOKEN and GH_HOST are blanked so gh
// and git read the bundle's hosts.yml rather than an inherited pointer of the operator's own.
// Secrets travel as `<NAME>_FILE` pointers only, and under `dispatch_token_broker` — this machine
// holding its Dispatch credential at the secrets broker (controllerDispatchBroker) — DISPATCH_URL
// travels with DISPATCH_TOKEN_BROKER=1 and no bearer beside it at all: the client trades for a
// DPoP-bound token of its own, and that variable is what keeps it on that route. Without it the
// client takes the broker route only where no bearer resolves, and the operator's own envoy.json,
// which the controller reads because it keeps the operator's HOME, names a `dispatch.token` that
// resolves first — the controller would write Dispatch as the operator, which is the whole of
// what this setting exists to stop. Set, no bearer of any source is read, and a machine that can
// trade nothing turns Dispatch off saying so rather than falling back to a person's token. Under
// every configuration PERSON_SIGNIN_TRADE=off (controllerPersonTradeVar) keeps every credential
// the TypeScript client trades for the controller on this machine's identity and off the sign-in
// the operator made, which the controller finds under the HOME it keeps. Later
// pairs replace any inherited value of the same name.
func controllerEnvironment(cfg config.ControllerConfig, stateDir, secretFile, gh string) [][2]string {
	bin := workerbin.LauncherDir(stateDir)
	env := [][2]string{
		{"LEGION_CONTROLLER", "1"},
		{"LEGION_ROLE", "controller"},
		{config.RoleProfileVariable, config.RoleProfileLegacy.Word()},
		{"LEGION_DAEMON_URL", cfg.DaemonURL},
		{"LEGION_PROJECT", cfg.Project},
		{"LEGION_STATE_DIR", stateDir},
		{"ENVOY_NATS_URL", strings.Join(cfg.NatsURLs, ",")},
		{"ENVOY_URL", cfg.EnvoyURL},
		// The launcher directory leads exactly once, so a start from inside a Legion pane never
		// puts that pane's legion ahead of this one.
		{"PATH", workerbin.Path(os.Getenv("PATH"), stateDir)},
		{"PI_SHELL_PREFIX", shellprefix.For(bin)},
		{"GH_CONFIG_DIR", controllerGHDir(stateDir)},
		{"GH_TOKEN", ""},
		{"GITHUB_TOKEN", ""},
		{"GH_HOST", ""},
		{"LEGION_GH_OWNERS_DIR", controllerGHDir(stateDir)},
		{"LEGION_GH_PATH", gh},
		{"LEGION_CONTROLLER_START_MESSAGE", daemon.ControllerStartMessage},
		{controllerPersonTradeVar, "off"},
	}
	if cfg.DispatchURL != "" {
		env = append(env, [2]string{"DISPATCH_URL", cfg.DispatchURL})
		if cfg.DispatchTokenBroker {
			env = append(env, [2]string{"DISPATCH_TOKEN_BROKER", "1"})
		} else {
			env = append(env, [2]string{"DISPATCH_TOKEN_FILE", cfg.DispatchTokenFile})
		}
	}
	env = append(env, [2]string{controllerSecretVariable + "_FILE", secretFile})
	if cfg.EnvoyTokenFile != "" {
		env = append(env, [2]string{"ENVOY_TOKEN_FILE", cfg.EnvoyTokenFile})
	}
	if cfg.NatsNkeySeedFile != "" {
		env = append(env, [2]string{natsauth.SeedFileVariable, cfg.NatsNkeySeedFile})
	}
	return env
}

// controllerRealGH is the real gh the controller's `legion gh` runs, its LEGION_GH_PATH: the
// operator's own LEGION_GH_PATH when set, which a start from inside a Legion pane inherits from
// that pane, and otherwise the first gh on the operator's PATH that is not this state directory's
// own wrapper (workerbin.LauncherDir), which would run itself, and that is no script
// (daemon.RefuseScriptGH): a gh wrapper of the operator's machine there would answer in place of
// the review App's token. Either is an executable file; a LEGION_GH_PATH that is relative, absent
// or not executable, a script first on PATH, and no gh at all, are refused before the daemon is
// asked for anything, since the mint that follows replaces the running controller's capability.
func controllerRealGH(stateDir string) (string, error) {
	if gh := os.Getenv("LEGION_GH_PATH"); gh != "" {
		if !filepath.IsAbs(gh) {
			return "", fmt.Errorf("LEGION_GH_PATH %q is not an absolute path: the controller's gh wrapper (legion gh) runs it", gh)
		}
		info, err := os.Stat(gh)
		if err != nil {
			return "", fmt.Errorf("LEGION_GH_PATH %q: %w; the controller's gh wrapper (legion gh) runs it", gh, err)
		}
		if !executableFile(info) {
			return "", fmt.Errorf("LEGION_GH_PATH %q is not an executable file: the controller's gh wrapper (legion gh) runs it", gh)
		}
		return gh, nil
	}
	wrapper := workerbin.LauncherDir(stateDir)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) == wrapper {
			continue
		}
		gh := filepath.Join(dir, "gh")
		if info, err := os.Stat(gh); err == nil && executableFile(info) {
			if err := daemon.RefuseScriptGH(gh); err != nil {
				return "", err
			}
			return gh, nil
		}
	}
	return "", errors.New("gh is not on PATH: the controller's gh wrapper (legion gh) runs it; install gh or set LEGION_GH_PATH to an absolute executable path")
}

// executableFile says whether info is a regular file someone may execute.
func executableFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// probeAndMint is the controller probe and then the one daemon call, which mints the capability:
// the probe's refusal comes before the mint, never after it, and the call names the contract the
// probe held the plugin to, so a daemon of another contract refuses it before minting.
func probeAndMint(ctx context.Context, daemonURL string, probe daemon.ControllerProbe, operatorToken string) (api.ControllerSecretResponse, error) {
	if err := daemon.ProbeController(ctx, probe); err != nil {
		return api.ControllerSecretResponse{}, err
	}
	return fetchControllerSecret(ctx, daemonURL, operatorToken, probe.Contract)
}

// checkControllerRepositories refuses a daemon whose repositories block cannot be read, and
// answers nil for one that can: it reads the one unauthenticated route that serves the block
// (GET /legion/v1/state's `repositories` field, the bytes `legion state --json` prints), which
// this command, a caller the daemon places in no pod, is served in the shape this contract
// writes. controllerStart runs it before the capability mint, so a daemon that does not answer as
// a conforming one does is found before the mint revokes a running controller for a replacement
// that will not start. Bounded by requestTimeout, as every other CLI read of the daemon's API is
// (main.go's get).
//
// The block decides nothing of the controller's addressing, which names the owners of the gh
// bundle the daemon answers after the mint (controllerStartGitHubCredential): the review App's
// installation, and not the repositories the live records name, bounds what the controller's gh
// reaches (INFRA-2543).
//
// An empty `live`, or one whose every repository a role App is missing from, is never a refusal:
// this route cannot tell a daemon with no workflow (which always serves that shape) from a
// project with no live record, and refusing either would block the operator action that recovers
// the project (admitting work, docs/site/src/content/docs/legion/concepts.md, "Admission and the
// `legion` label"). It refuses only an unusable read: a body without a `repositories` object
// (absent or null, a shape no conforming daemon serves) and a `live` entry whose `repo` is not
// `owner/name`.
func checkControllerRepositories(ctx context.Context, daemonURL string) error {
	timed, cancel := context.WithTimeout(ctx, programbound.Of(&requestTimeout))
	defer cancel()
	status, body, err := operator{base: daemonURL}.do(timed, http.MethodGet, "/legion/v1/state", nil)
	if err != nil {
		return fmt.Errorf("could not reach the Legion daemon at %s: %v; is the port-forward running? (never falls back to another address)", redact.URL(daemonURL), err)
	}
	if status/100 != 2 {
		return fmt.Errorf("%s/legion/v1/state: the daemon answered %d: %s", redact.URL(daemonURL), status, strings.TrimSpace(string(body)))
	}
	var state struct {
		Repositories *api.RepositoriesView `json:"repositories"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return fmt.Errorf("%s/legion/v1/state answered with a body that is not a JSON object naming repositories: %w", daemonURL, err)
	}
	if state.Repositories == nil {
		return fmt.Errorf("%s/legion/v1/state's body names no repositories field (null or absent): not a shape a conforming daemon ever serves", daemonURL)
	}
	for _, live := range state.Repositories.Live {
		if _, err := ghrepo.Parse("repositories.live", live.Repo); err != nil {
			return fmt.Errorf("%s/legion/v1/state names an invalid live repository %q: %w", daemonURL, live.Repo, err)
		}
	}
	return nil
}

// makeDirs creates dir and its missing parents, 0700, and answers the ones it created, deepest
// last.
func makeDirs(dir string) ([]string, error) {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || filepath.Dir(d) == d {
			break
		}
		missing = append([]string{d}, missing...)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		removeDirs(missing)
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	return missing, nil
}

// removeDirs removes the directories makeDirs created, deepest first, each only while empty.
func removeDirs(created []string) {
	for i := len(created) - 1; i >= 0; i-- {
		_ = os.Remove(created[i])
	}
}

// repositorySkillDirs are the directories of a repository, each relative to its root with `/`
// between its elements, under which Oh My Pi finds the repository's skills: its own and Claude
// Code's.
var repositorySkillDirs = [...]string{".omp/skills", ".claude/skills"}

// writeRepositorySkills writes files, the skills of the controller's project's default repository
// the daemon answered (api.ControllerSecretResponse.RepositorySkills), into dir, the controller's
// working directory, at the paths they have in that repository, a file git holds executable 0700
// and any other 0600, once it has removed what an earlier start wrote under those two directories
// (repositorySkillDirs). So the controller's Oh My Pi, which works no checkout, finds in its own
// directory exactly the skills the repository holds, where it finds a checkout's, each with the
// reference files beside its SKILL.md. A path under neither directory, or one that is not in its
// clean form, is refused, naming it.
func writeRepositorySkills(dir string, files []api.RepositorySkillFile) error {
	for _, skills := range repositorySkillDirs {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(skills))); err != nil {
			return fmt.Errorf("remove the skills an earlier controller start wrote under %s: %w", skills, err)
		}
	}
	for _, file := range files {
		under := slices.ContainsFunc(repositorySkillDirs[:], func(skills string) bool { return strings.HasPrefix(file.Path, skills+"/") })
		if !under || path.Clean(file.Path) != file.Path {
			return fmt.Errorf("the daemon answered a repository skill file at %q, which is no clean path under %s", file.Path, strings.Join(repositorySkillDirs[:], " or "))
		}
		target := filepath.Join(dir, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("create the directory of the repository skill file %s: %w", file.Path, err)
		}
		mode := os.FileMode(0o600)
		if file.Executable {
			mode = 0o700
		}
		if err := os.WriteFile(target, file.Content, mode); err != nil {
			return fmt.Errorf("write the repository skill file %s: %w", file.Path, err)
		}
	}
	return nil
}

// fetchControllerSecret is `POST /legion/v1/controller/secret` with the operator token as a
// bearer and the plugin's daemon API contract in the body, answering the capability, the
// design-gate steps the deployment gates, the project's watched workflows and, where there are
// any, the controller's repository role file (`repositoryRole`) and its repository's skills
// (`repositorySkills`), each absent for none. A failed request
// names the daemon URL and never tries another address; a refusal quotes the daemon's `error`,
// except a daemon from before contract 12, which refuses the contract field itself as unknown, so
// the refusal names the side to upgrade instead.
//
// An answer that names no step list at all (`designGateSteps` absent or null) is a daemon from
// before contract 55, and one that names a step this release does not know is a daemon beyond
// it: both are refused rather than guessed at, since the controller would otherwise promise, or
// withhold, a design approval on an assumption. The empty list is not that case — it is a
// deployment that gates no step, which the daemon answers as `[]`. An answer that names no
// workflow list at all (`watchedWorkflows` absent or null) is a daemon from before the
// watched-workflows entry, and is refused the same way rather than read as a project that watches
// none, since the controller would then hear nothing the project names; `[]` is that project.
func fetchControllerSecret(ctx context.Context, daemonURL, operatorToken string, contract int) (api.ControllerSecretResponse, error) {
	const route = "/legion/v1/controller/secret"
	status, body, err := operator{base: daemonURL, bearer: operatorToken}.do(ctx, http.MethodPost, route, api.ControllerSecretRequest{PluginContract: contract})
	if err != nil {
		return api.ControllerSecretResponse{}, fmt.Errorf("could not reach the Legion daemon at %s: %v; is the port-forward running? (never falls back to another address)", redact.URL(daemonURL), err)
	}
	if status/100 != 2 {
		var refused legionclaim.Refusal
		if status == http.StatusBadRequest && json.Unmarshal(body, &refused) == nil &&
			strings.Contains(refused.Message, `unknown field "pluginContract"`) {
			return api.ControllerSecretResponse{}, fmt.Errorf("%s%s: the daemon speaks a daemon API contract older than 12, and this legion speaks %d; upgrade the daemon to this legion's release, or start the controller with the legion built with that daemon", daemonURL, route, contract)
		}
		hint := ""
		if status == http.StatusForbidden {
			hint = " — the operator token does not match the daemon's operator_token_file"
		}
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s: %s%s", daemonURL, route, refusal(status, body), hint)
	}
	var answer api.ControllerSecretResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s answered with a body that is not JSON", daemonURL, route)
	}
	if answer.Secret == "" {
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s answered with no secret", daemonURL, route)
	}
	if answer.DesignGateSteps == nil {
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s answered no design gate steps (designGateSteps); upgrade the daemon to this legion's release", daemonURL, route)
	}
	for _, step := range answer.DesignGateSteps {
		if !step.Valid() {
			return api.ControllerSecretResponse{}, fmt.Errorf("%s%s answered design gate step %q, not %s; upgrade the daemon to this legion's release", daemonURL, route, step, record.StepWords())
		}
	}
	if answer.WatchedWorkflows == nil {
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s answered no watched workflows (watchedWorkflows); upgrade the daemon to this legion's release", daemonURL, route)
	}
	return answer, nil
}
