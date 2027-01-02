package admincmd

import (
	"bytes"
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

	"github.com/sjawhar/envoy/programfile"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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

const controllerSecretVariable = "LEGION_CONTROLLER_SECRET"
const controllerStartMessage = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

var controllerLegionExecutable = func() (string, error) { return clikit.Sibling("legion") }

func newControllerStartCommand(stderr, attempts io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "start --config <controller.yaml>",
		Short: clicmd.ControllerStartShort,
		Args:  clicmd.NoArguments,
	}
	configPath := cmd.Flags().String("config", "", "path to the operator-side controller.yaml (required)")
	daemonURL := cmd.Flags().String("daemon-url", "", "the daemon's API address, overriding the file's daemon_url")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		if *configPath == "" {
			return clicmd.Refuse(cmd, "--config is required")
		}
		code, err := controllerStart(ctx, *configPath, *daemonURL, stderr, attempts)
		if err != nil {
			redact.PrintRefusal(stderr, "legion controller start", err)
			return 1
		}
		return code
	})
	return cmd
}

func newControllerPromptCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: clicmd.ControllerPromptShort,
		Long:  clicmd.ControllerPromptLong,
		Args:  clicmd.NoArguments,
	}
	terminal, repositoryRole := clicmd.ControllerPromptFlags(cmd)
	cmd.RunE = clicmd.Runs(func(_ context.Context, _ []string) int {
		if err := printControllerPrompt(stdout, !*terminal, *repositoryRole); err != nil {
			redact.PrintRefusal(stderr, "legion controller prompt", err)
			return 1
		}
		return 0
	})
	return cmd
}

func printControllerPrompt(stdout io.Writer, headless bool, rolePath string) error {
	var role prompts.RepositoryRole
	if rolePath != "" {
		text, err := os.ReadFile(rolePath)
		if err != nil {
			return fmt.Errorf("read repository role: %w", err)
		}
		role, err = prompts.ParseRepositoryRole(string(text))
		if err != nil {
			return fmt.Errorf("parse repository role %q: %w", rolePath, err)
		}
	}

	dir, err := os.MkdirTemp("", "legion-controller-prompt-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	composer, err := prompts.New(dir)
	if err != nil {
		return fmt.Errorf("snapshot controller role prompts: %w", err)
	}
	paths, err := daemon.ControllerPromptPaths(composer, headless, role.Mode)
	if err != nil {
		return err
	}
	prompt, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths, RepositoryRole: role.Text})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, prompt)
	return err
}

func controllerStart(ctx context.Context, configPath, daemonURL string, stderr, attempts io.Writer) (int, error) {
	cfg, err := clicmd.LoadControllerConfig(configPath, daemonURL)
	if err != nil {
		return 0, err
	}
	operatorToken, err := config.ReadPrivateSecretPointer("operator_token_file", cfg.OperatorTokenFile)
	if err != nil {
		return 0, err
	}
	if !stdinIsTerminal() {
		return 0, errors.New("stdin is not a terminal: Oh My Pi would run headless print mode, running the controller start command after the daemon's mint had revoked the running controller; run `legion controller start` at a terminal")
	}
	executable, err := controllerLegionExecutable()
	if err != nil {
		return 0, fmt.Errorf("resolve the legion executable the controller's launcher runs: %w", err)
	}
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
	// Each run has files of its own: a later run replaces this controller, and its secret is not this one's.
	run := string(legionclaim.ControllerToken(cfg.Project)) + "-" + rand.Text()
	gh, err := controllerRealGH(stateDir)
	if err != nil {
		return 0, err
	}
	env := clicmd.ProcessEnvironment()
	delete(env, natsauth.DaemonSeedVariable)
	delete(env, natsauth.DaemonSeedFileVariable)
	delete(env, natsauth.ServiceTokenFileVariable)
	delete(env, "LEGION_BOOT_TOKEN")
	delete(env, "LEGION_BOOT_TOKEN_FILE")
	delete(env, runtime.RoleIdentitiesVariable)
	delete(env, runtime.SessionExclusiveVariable)
	delete(env, "ENVOY_NATIVE_NATS_URL")
	if cfg.DispatchTokenBroker {
		delete(env, "DISPATCH_TOKEN")
		delete(env, "DISPATCH_TOKEN_FILE")
	}
	for _, pair := range controllerEnvironment(cfg, stateDir, runtime.SecretFilePath(stateDir, run), gh) {
		env[pair[0]] = pair[1]
	}
	created, err := makeDirs(controllerDir)
	if err != nil {
		return 0, err
	}
	if err := checkControllerRepositories(ctx, cfg.DaemonURL, operatorToken); err != nil {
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

	secretFile, err := runtime.WriteSecretFile(stateDir, run, controllerSecretVariable, answer.Secret, paneuser.Modes{})
	if err != nil {
		return 0, fmt.Errorf("write the controller secret: %w", err)
	}
	defer func() { _ = os.Remove(secretFile) }()
	stopGitHubRefresh, defaultOwner, reach, err := controllerStartGitHubCredential(ctx, cfg.DaemonURL, answer.Secret, stateDir, stderr)
	if err != nil {
		return 0, err
	}
	defer stopGitHubRefresh()
	if defaultOwner != "" {
		env["GH_CONFIG_DIR"] = ghconfig.Dir(controllerGHDir(stateDir), defaultOwner)
	}
	composer, err := prompts.New(stateDir)
	if err != nil {
		return 0, fmt.Errorf("snapshot controller role prompts: %w", err)
	}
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
	if err := workerbin.Install(stateDir, executable, os.Getenv("PATH"), paneuser.Modes{}); err != nil {
		return 0, err
	}
	instructionsFile := ""
	if cfg.InstructionsPath != "" {
		if instructionsFile, err = cfg.MaterializeInstructions(stateDir); err != nil {
			return 0, err
		}
	}
	addressing := daemon.DesignGateFragment(answer.DesignGateSteps) + " " + daemon.RepositoriesSentence(reach)
	prompt, err := runtime.ComposePrompt(runtime.PromptParts{
		RolePromptPaths:            controllerPrompts,
		RepositoryRole:             repositoryRole.Text,
		Addressing:                 addressing,
		DeploymentInstructionsPath: instructionsFile,
	})
	if err != nil {
		return 0, fmt.Errorf("compose the controller's system prompt: %w", err)
	}
	promptFile, err := runtime.WriteSystemPrompt(stateDir, run, prompt, paneuser.Modes{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(promptFile) }()
	command := omplaunch.WithPrefix(cfg.OmpLaunchPrefix, invocation) + " " + omplaunch.SystemPromptArgument(promptFile) +
		" " + shellprefix.Word(daemon.ControllerStartCommand)
	fmt.Fprintf(stderr, "[legion] starting the controller for %s against %s; state in %s\n", cfg.Project, redact.URL(cfg.DaemonURL), stateDir)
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

func controllerEnvironment(cfg config.ControllerConfig, stateDir, secretFile, gh string) [][2]string {
	bin := workerbin.LauncherDir(stateDir)
	env := [][2]string{
		{"LEGION_CONTROLLER", "1"},
		{"LEGION_ROLE", "controller"},
		{runtime.RoleProfileVariable, runtime.RebuiltRoleProfile},
		{"LEGION_DAEMON_URL", cfg.DaemonURL},
		{"LEGION_PROJECT", cfg.Project},
		{"LEGION_STATE_DIR", stateDir},
		{"ENVOY_NATS_URL", strings.Join(cfg.NatsURLs, ",")},
		{"ENVOY_URL", cfg.EnvoyURL},
		{"PATH", workerbin.Path(os.Getenv("PATH"), stateDir)},
		{"PI_SHELL_PREFIX", shellprefix.For(bin)},
		{"GH_CONFIG_DIR", controllerGHDir(stateDir)},
		{"GH_TOKEN", ""},
		{"GITHUB_TOKEN", ""},
		{"GH_HOST", ""},
		{"LEGION_GH_OWNERS_DIR", controllerGHDir(stateDir)},
		{"LEGION_GH_PATH", gh},
		// The released pi-legion versions v8.3.0 through v50.0.0 refuse to claim an operator-launched controller
		// when this variable is unset; the plugin at this head does not read it.
		{"LEGION_CONTROLLER_START_MESSAGE", controllerStartMessage},
		{runtime.PersonTradeVariable, runtime.PersonTradeOff},
	}
	if len(cfg.NativeNatsURLs) > 0 {
		env = append(env, [2]string{"ENVOY_NATIVE_NATS_URL", strings.Join(cfg.NativeNatsURLs, ",")})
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
	gh, err := daemon.ToolPastLauncher(os.Getenv("PATH"), stateDir, "gh")
	if err != nil {
		return "", err
	}
	if gh == "" {
		return "", errors.New("gh is not on PATH: the controller's gh wrapper (legion gh) runs it; install gh or set LEGION_GH_PATH to an absolute executable path")
	}
	return gh, nil
}

func executableFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func probeAndMint(ctx context.Context, daemonURL string, probe daemon.ControllerProbe, operatorToken string) (api.ControllerSecretResponse, error) {
	if err := daemon.ProbeController(ctx, probe); err != nil {
		return api.ControllerSecretResponse{}, err
	}
	return fetchControllerSecret(ctx, daemonURL, operatorToken, probe.Contract)
}

func checkControllerRepositories(ctx context.Context, daemonURL, operatorToken string) error {
	timed, cancel := context.WithTimeout(ctx, programbound.Of(&clicmd.RequestTimeout))
	defer cancel()
	status, body, err := clicmd.Operator{Base: daemonURL, Bearer: operatorToken}.Do(timed, http.MethodGet, "/legion/v1/state", nil)
	if err != nil {
		return fmt.Errorf("could not reach the Legion daemon at %s: %v; is the port-forward running? (never falls back to another address)", redact.URL(daemonURL), err)
	}
	if status/100 != 2 {
		return fmt.Errorf("%s/legion/v1/state: the daemon answered %d: %s%s", redact.URL(daemonURL), status, strings.TrimSpace(string(body)), operatorTokenHint(status))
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

func removeDirs(created []string) {
	for i := len(created) - 1; i >= 0; i-- {
		_ = os.Remove(created[i])
	}
}

func writeRepositorySkills(dir string, files []api.RepositorySkillFile) error {
	for _, skills := range api.RepositorySkillDirs {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(skills))); err != nil {
			return fmt.Errorf("remove the skills an earlier controller start wrote under %s: %w", skills, err)
		}
	}
	for _, file := range files {
		under := slices.ContainsFunc(api.RepositorySkillDirs[:], func(skills string) bool { return strings.HasPrefix(file.Path, skills+"/") })
		if !under || path.Clean(file.Path) != file.Path {
			return fmt.Errorf("the daemon answered a repository skill file at %q, which is no clean path under %s", file.Path, strings.Join(api.RepositorySkillDirs[:], " or "))
		}
		target := filepath.Join(dir, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("create the directory of the repository skill file %s: %w", file.Path, err)
		}
		mode := os.FileMode(0o600)
		if file.Executable {
			mode = 0o700
		}
		if err := programfile.Write(target, os.O_TRUNC, mode, bytes.NewReader(file.Content)); err != nil {
			return fmt.Errorf("write the repository skill file %s: %w", file.Path, err)
		}
	}
	return nil
}

func fetchControllerSecret(ctx context.Context, daemonURL, operatorToken string, contract int) (api.ControllerSecretResponse, error) {
	const route = "/legion/v1/controller/secret"
	status, body, err := clicmd.Operator{Base: daemonURL, Bearer: operatorToken}.Do(ctx, http.MethodPost, route, api.ControllerSecretRequest{PluginContract: contract})
	if err != nil {
		return api.ControllerSecretResponse{}, fmt.Errorf("could not reach the Legion daemon at %s: %v; is the port-forward running? (never falls back to another address)", redact.URL(daemonURL), err)
	}
	if status/100 != 2 {
		return api.ControllerSecretResponse{}, fmt.Errorf("%s%s: %s%s", daemonURL, route, clicmd.Refusal(status, body), operatorTokenHint(status))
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
	return answer, nil
}

func operatorTokenHint(status int) string {
	if status == http.StatusForbidden {
		return " — the operator token does not match the daemon's operator_token_file"
	}
	return ""
}
