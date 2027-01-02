package tmux

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const maxWindowNameLength = 160

func treeName(issue string) string {
	full := strings.ToLower(issue)
	if len(full) <= maxWindowNameLength {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	suffix := hex.EncodeToString(sum[:])[:16]
	return full[:maxWindowNameLength-len(suffix)-1] + "-" + suffix
}

const controllerWindow = "controller"

func windowKey(spec runtime.SpawnSpec) string {
	if spec.Role == claim.RoleController {
		return controllerWindow
	}
	return spec.Issue
}

var runtimeOwned = map[string]bool{
	"LEGION_TREE": true, "LEGION_ISSUE": true, "LEGION_ISSUE_TRAILER": true, "LEGION_ROLE": true,
	"LEGION_GENERATION": true, "LEGION_PROJECT": true, "LEGION_DAEMON_URL": true,
	"LEGION_STATE_DIR": true, "LEGION_WORKSPACE": true, "ENVOY_NATS_URL": true, "ENVOY_NATIVE_NATS_URL": true, "ENVOY_URL": true,
	"GIT_TERMINAL_PROMPT": true, "LEGION_BOOT_TOKEN_FILE": true,
	"DISPATCH_URL": true, "DISPATCH_TOKEN_FILE": true,
	"GH_CONFIG_DIR": true, "GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_HOST": true,
	"LEGION_GH_OWNERS_DIR": true, "LEGION_GH_PATH": true,
	"PI_SHELL_PREFIX": true, "PI_CONFIG_FILES": true,
	ompsessions.StorageVariable: true, ompsessions.DSNFileVariable: true,
	runtime.PersonTradeVariable: true,
	leakguard.CheckerVar:        true,
}

var EmptiedGHVariables = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"}

var controllerOwned = map[string]bool{"LEGION_CONTROLLER": true}

var composed = map[string]bool{runtime.SpendAttributesVariable: true}

var launcherOwned = map[string]bool{leakguard.BytecodeCheckerVar: true, shimwire.ProcessKeyFileVariable: true}

var githubSessionOwned = map[string]bool{
	shimwire.GitHubCipherDir: true, shimwire.GitHubCipherLaunchFile: true, shimwire.GitHubCipherEnabled: true,
}

var ownedNames = func() map[string]bool {
	owned := map[string]bool{"PATH": true, runtime.SystemPromptArmsVariable: true}
	for _, set := range []map[string]bool{runtimeOwned, controllerOwned, composed, launcherOwned, githubSessionOwned} {
		for name := range set {
			owned[name] = true
		}
	}
	return owned
}()

func validateSpawnSpec(spec runtime.SpawnSpec, providerKeys []string, operatorEnv map[string]string) error {
	if err := runtime.ValidateSpawnSpec(spec, ownedNames); err != nil {
		return err
	}
	token := string(spec.Claim)
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("spawn %s: "+format, append([]any{token}, args...)...)
	}

	for _, key := range providerKeys {
		if runtime.Of(spec.Backend) == runtime.BackendCodex && codexPaneCredential(key) {
			return refuse("provider key %s would supply a credential the Codex pane gets from its broker", key)
		}
		_, inEnv := spec.Env[key]
		_, isSecret := spec.Secrets[key]
		_, pointerInEnv := spec.Env[key+"_FILE"]
		switch {
		case inEnv:
			return refuse("provider key %s is also set in Env", key)
		case isSecret || pointerInEnv:
			return refuse("provider key %s would not reach OMP: the pane carries %s_FILE", key, key)
		}
	}
	for _, name := range sortedKeys(spec.Env) {
		if _, set := operatorEnv[name]; set {
			return refuse("Env sets %s, which runtime.tmux.pane_env sets on every pane", name)
		}
	}
	for _, name := range sortedKeys(spec.Secrets) {
		if _, set := operatorEnv[name+"_FILE"]; set {
			return refuse("secret %s's pointer %s_FILE is set on every pane by runtime.tmux.pane_env", name, name)
		}
	}
	return nil
}

func (r *Runtime) workspaceDir(spec runtime.SpawnSpec) (string, error) {
	if spec.Role == claim.RoleController {
		dir := filepath.Join(r.stateDir, controllerWindow)
		if err := r.pane.Modes().MakeDirForPaneUser(dir, r.pane.Modes().SharedDir()); err != nil {
			return "", fmt.Errorf("the workspace: %w", err)
		}
		return dir, nil
	}
	dir, err := WorkspaceDir(r.stateDir, spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	if spec.Repository.IsZero() {
		if err := r.pane.Modes().MakeDirForPaneUser(dir, r.pane.Modes().SharedDir()); err != nil {
			return "", fmt.Errorf("the workspace: %w", err)
		}
		return dir, nil
	}
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("workspace %s does not exist: the issue's workspace was never provisioned", dir)
	case err != nil:
		return "", fmt.Errorf("the workspace: %w", err)
	case !info.IsDir():
		return "", fmt.Errorf("workspace %s is not a directory", dir)
	}
	return dir, nil
}

func WorkspaceDir(stateDir string, repository ghrepo.Repository, issue string) (string, error) {
	if repository.IsZero() {
		return filepath.Join(workspace.WorkspaceRoot(stateDir), issue), nil
	}
	working, err := workspace.Location(stateDir, repository, issue)
	if err != nil {
		return "", err
	}
	return working.Dir, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func secretFiles(stateDir string, spec runtime.SpawnSpec) []runtime.SecretFile {
	dir := runtime.SecretsDir(stateDir)
	files := []runtime.SecretFile{{Variable: "LEGION_BOOT_TOKEN", Path: filepath.Join(dir, string(spec.Claim)), Value: spec.BootToken}}
	for _, name := range sortedKeys(spec.Secrets) {
		if runtime.Of(spec.Backend) == runtime.BackendCodex && codexPaneCredential(name) {
			continue
		}
		files = append(files, runtime.SecretFile{
			Variable: name,
			Path:     filepath.Join(dir, runtime.ClaimFile(spec.Claim, strings.ToLower(name))),
			Value:    spec.Secrets[name],
		})
	}
	return files
}

type PaneInputs struct {
	StateDir, Workspace, DaemonURL, EnvoyURL, DispatchURL, DispatchTokenFile string
	NATSURLs, NativeNATSURLs                                                 []string
	PaneStateDir                                                             string
	GHOwnersDir, GHDefault, GH                                               string
	SessionDSNFile                                                           string
	OperatorEnv                                                              map[string]string
	PiConfigFiles                                                            []string
	RoleConfigFiles                                                          []string
	Variants                                                                 []runtime.Variant
	LeakCheck, LeakCheckManifestSHA256                                       string
	DispatchBroker                                                           []string
	OMPSettingsFile                                                          string
}

func (r *Runtime) paneStateDir() string {
	if r.pane == nil {
		return ""
	}
	return paneuser.PaneStateDir(r.stateDir)
}

var codexPaneSharedCredentials = []string{
	"DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "CIPHER_TOKEN", "CIPHER_TOKEN_FILE",
	"ENVOY_TOKEN", "ENVOY_TOKEN_FILE",
	"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_DAEMON_NKEY_SEED", "NATS_DAEMON_NKEY_SEED_FILE",
}

func codexPaneCredential(name string) bool {
	switch name {
	case shimwire.DispatchTokenBrokerVariable, codexPaneReceiptVar:
		return true
	default:
		return strings.HasPrefix(name, "AGENT_SECRETS_") || slices.Contains(codexPaneSharedCredentials, name)
	}
}

func (r *Runtime) codexPaneUnsets(broker []string) []string {
	names := map[string]bool{
		"AGENT_SECRETS_TOKEN": true, "AGENT_SECRETS_TOKEN_FILE": true,
		"AGENT_SECRETS_MACHINE_TOKEN": true, "AGENT_SECRETS_MACHINE_TOKEN_FILE": true,
		"AGENT_SECRETS_SIGNIN_DIR": true, "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE": true,
		"AGENT_SECRETS_PERSON": true, "AGENT_SECRETS_SESSION": true,
	}
	for _, set := range [][]string{paneBrokerNames, machineIdentityNames, codexPaneSharedCredentials} {
		for _, name := range set {
			names[name] = true
		}
	}
	for _, entry := range r.ownEnviron {
		name, _, _ := strings.Cut(entry, "=")
		if runtime.IsEnvName(name) && codexPaneCredential(name) {
			names[name] = true
		}
	}
	for _, pair := range broker {
		name, _, _ := strings.Cut(pair, "=")
		delete(names, name)
	}
	return slices.Sorted(maps.Keys(names))
}

func panePairs(spec runtime.SpawnSpec, in PaneInputs, files []runtime.SecretFile) []string {
	var pairs []string
	add := func(name, value string) { pairs = append(pairs, "-e", name+"="+value) }
	codex := runtime.Of(spec.Backend) == runtime.BackendCodex
	controller := spec.Role == claim.RoleController
	kind, role := rolestart.AgentEnvironment(spec)
	for _, pair := range slices.Concat(kind, role) {
		pairs = append(pairs, "-e", pair)
	}
	add("LEGION_DAEMON_URL", in.DaemonURL)
	add("LEGION_STATE_DIR", cmp.Or(in.PaneStateDir, in.StateDir))
	if !controller {
		add("LEGION_WORKSPACE", in.Workspace)
	}
	if len(in.NATSURLs) > 0 {
		add("ENVOY_NATS_URL", strings.Join(in.NATSURLs, ","))
	}
	if len(in.NativeNATSURLs) > 0 {
		add("ENVOY_NATIVE_NATS_URL", strings.Join(in.NativeNATSURLs, ","))
	}
	add("ENVOY_URL", in.EnvoyURL)
	if in.DispatchURL != "" {
		add("DISPATCH_URL", in.DispatchURL)
		if in.DispatchBroker == nil && !codex {
			add("DISPATCH_TOKEN_FILE", in.DispatchTokenFile)
		}
		for _, pair := range in.DispatchBroker {
			pairs = append(pairs, "-e", pair)
		}
	}
	if in.GHOwnersDir != "" {
		add("GH_CONFIG_DIR", ghconfig.Dir(in.GHOwnersDir, in.GHDefault))
		for _, name := range EmptiedGHVariables {
			add(name, "")
		}
		add("LEGION_GH_OWNERS_DIR", in.GHOwnersDir)
		add("LEGION_GH_PATH", in.GH)
	}
	if in.SessionDSNFile != "" && !codex {
		add(ompsessions.StorageVariable, ompsessions.SQLStorage)
		add(ompsessions.DSNFileVariable, in.SessionDSNFile)
	}
	add("PI_SHELL_PREFIX", shellprefix.For(workerbin.LauncherDir(in.StateDir)))
	var overlays []string
	if in.OMPSettingsFile != "" {
		overlays = append(overlays, in.OMPSettingsFile)
	}
	overlays = slices.Concat(overlays, in.PiConfigFiles, in.RoleConfigFiles, runtime.VariantOverlays(in.Variants))
	add("PI_CONFIG_FILES", strings.Join(overlays, ":"))
	add("GIT_TERMINAL_PROMPT", "0")
	add(runtime.PersonTradeVariable, runtime.PersonTradeOff)
	if in.LeakCheck != "" {
		add(leakguard.CheckVar, in.LeakCheck)
	}
	if in.LeakCheckManifestSHA256 != "" {
		add(leakguard.CheckerVar, in.LeakCheckManifestSHA256)
	}
	for _, name := range sortedKeys(in.OperatorEnv) {
		if !composed[name] && name != "PATH" && !(codex && (runtime.ReplacedByCodex(name) || codexPaneCredential(name))) {
			add(name, in.OperatorEnv[name])
		}
	}
	add(runtime.SpendAttributesVariable, runtime.SpendResourceAttributes(in.OperatorEnv[runtime.SpendAttributesVariable], spec))
	for _, name := range sortedKeys(spec.Env) {
		if codex && (runtime.ReplacedByCodex(name) || codexPaneCredential(name)) {
			continue
		}
		add(name, spec.Env[name])
	}
	for _, file := range files {
		if codex && (codexPaneCredential(file.Variable) || codexPaneCredential(file.Variable+"_FILE")) {
			continue
		}
		add(file.Variable+"_FILE", file.Path)
	}
	return pairs
}

func PaneVariables(spec runtime.SpawnSpec, in PaneInputs, files []runtime.SecretFile) ([]string, error) {
	pairs := panePairs(spec, in, files)
	variables := make([]string, 0, len(pairs)/2)
	for i := 1; i < len(pairs); i += 2 {
		variables = append(variables, pairs[i])
	}
	return variables, nil
}

type paneReport struct {
	window, pane string
	pid          int
}

var (
	windowID = regexp.MustCompile(`^@\d+$`)
	paneID   = regexp.MustCompile(`^%\d+$`)
)

func readPaneReport(command string, res result, expectWindow bool) (paneReport, error) {
	if res.exitCode != 0 {
		return paneReport{}, fmt.Errorf("tmux %s%s", command, failed(res))
	}
	tokens := strings.Fields(res.stdout)
	var report paneReport
	if expectWindow {
		if len(tokens) == 0 || !windowID.MatchString(tokens[0]) {
			return paneReport{}, fmt.Errorf("tmux %s did not report a window id%s", command, failure(res))
		}
		report.window, tokens = tokens[0], tokens[1:]
	}
	if len(tokens) == 0 || !paneID.MatchString(tokens[0]) {
		return paneReport{}, fmt.Errorf("tmux %s did not report a pane id%s", command, failure(res))
	}
	report.pane = tokens[0]
	if len(tokens) > 1 {
		report.pid, _ = strconv.Atoi(tokens[1])
	}
	if report.pid <= 0 {
		return paneReport{}, fmt.Errorf("tmux %s did not report a pane pid%s", command, failure(res))
	}
	return report, nil
}

func (r *Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	switch {
	case spec.ResumeSessionFile != "":
		return runtime.Locator{}, fmt.Errorf("spawn %s: a ResumeSessionFile is Resume's to set", spec.Claim)
	case spec.ResumeSession != "":
		return runtime.Locator{}, fmt.Errorf("spawn %s: a ResumeSession is Resume's to set", spec.Claim)
	case spec.ResumeByAgent:
		return runtime.Locator{}, fmt.Errorf("spawn %s: ResumeByAgent asks the agent to resolve a session, and a fresh agent continues none", spec.Claim)
	}
	return r.launch(ctx, spec)
}

func (r *Runtime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	switch {
	case spec.ResumeByAgent:
		return runtime.Locator{}, fmt.Errorf("resume %s: ResumeByAgent asks the agent's own command to resolve a session id, and the tmux runtime looks a session up by its id itself", spec.Claim)
	case spec.ResumeSessionFile == "" && spec.ResumeSession == "":
		return runtime.Locator{}, fmt.Errorf("resume %s: no session file or session id to resume from", spec.Claim)
	case spec.ResumeSessionFile != "" && spec.ResumeSession != "":
		return runtime.Locator{}, fmt.Errorf("resume %s: the spec names both session file %s and session id %s; a resume continues one session",
			spec.Claim, spec.ResumeSessionFile, spec.ResumeSession)
	}
	if err := (runtime.Known{Claim: spec.Claim, Locator: prev}).Validate(); err != nil {
		return runtime.Locator{}, fmt.Errorf("resume: %w", err)
	}
	if prev != nil && prev.Tmux != nil && spec.AgentProgram != "" && r.knewNoConversation(*prev) {
		if runtime.Of(spec.Backend) == runtime.BackendOmp {
			return runtime.Locator{}, fmt.Errorf("resume %s: Oh My Pi does not have its conversation %s, and Legion opens no other one in its place; `legion claims retry --claim %s --fresh-session` starts a new one",
				spec.Claim, cmp.Or(spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile), spec.Claim)
		}
		return runtime.Locator{}, runtime.ErrSessionFileMissing
	}
	takenOver := prev != nil && r.foreign(*prev)
	if prev != nil && !takenOver {
		if err := r.awaitGone(ctx, *prev); err != nil {
			return runtime.Locator{}, err
		}
	}
	return r.launch(ctx, spec)
}

func (r *Runtime) awaitGone(ctx context.Context, loc runtime.Locator) error {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return fmt.Errorf("resume %s: %w", loc.Claim, err)
	}
	v, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return fmt.Errorf("resume %s: %w", loc.Claim, err)
	}
	if v.verified() || v.reason == reasonListingFailed {
		if v, err = r.awaitNotRunning(ctx, pane, inc, r.stopGrace); err != nil {
			return fmt.Errorf("resume %s: %w", loc.Claim, err)
		}
	}
	switch v.reason {
	case reasonVerified:
		return fmt.Errorf("resume %s: its previous incarnation %s is still running in pane %s", loc.Claim, loc.Incarnation, pane)
	case reasonListingFailed:
		return fmt.Errorf("resume %s: cannot confirm its previous incarnation is gone: %s", loc.Claim, describeVerdict(pane, inc, v))
	}
	r.untrack(loc)
	return nil
}

func (r *Runtime) launch(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	var start shimwire.LauncherStart
	loc, err := r.launchPane(ctx, spec, &start)
	if err != nil || start.Agent == nil {
		return loc, err
	}
	if err := r.startInPane(ctx, loc, start); err != nil {
		return runtime.Locator{}, errors.Join(fmt.Errorf("spawn %s: %w", spec.Claim, err), r.stop(context.WithoutCancel(ctx), loc))
	}
	return loc, nil
}

// launchPane opens the pane of a launch. For a pane that runs a launcher it also gives the order
// that starts the agent, which waits for the launcher's connection and so holds no launch turn.
func (r *Runtime) launchPane(ctx context.Context, spec runtime.SpawnSpec, start *shimwire.LauncherStart) (runtime.Locator, error) {
	backend := runtime.Of(spec.Backend)
	if backend == runtime.BackendCodex {
		spec.Env, spec.Secrets = maps.Clone(spec.Env), maps.Clone(spec.Secrets)
		maps.DeleteFunc(spec.Env, func(name, _ string) bool { return codexPaneCredential(name) })
		maps.DeleteFunc(spec.Secrets, func(name, _ string) bool { return codexPaneCredential(name) || codexPaneCredential(name+"_FILE") })
	}
	if err := validateSpawnSpec(spec, r.providerKeys, r.operatorEnv); err != nil {
		return runtime.Locator{}, err
	}
	prompt, promptArms, err := runtime.ComposeLaunchPrompt(&spec)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	launcher, ok := r.launchers[backend]
	if !ok {
		return runtime.Locator{}, fmt.Errorf("spawn %s: its role runs on %s, and the daemon resolved no %s launch (worker_backends)",
			spec.Claim, backend, runtime.Backends[backend].Name)
	}
	if r.launchGate != nil {
		if err := r.launchGate(ctx); err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
	}
	issueDir, err := r.workspaceDir(spec)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	workDir := issueDir
	if spec.TaskWorktree != nil {
		if r.provisionTask == nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: the tmux runtime has no task workspace provisioner", spec.Claim)
		}
		workDir, err = r.provisionTask(ctx, spec.Issue, spec.Repository, spec.DefaultBranch, *spec.TaskWorktree)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: provision the task workspace: %w", spec.Claim, err)
		}
	}
	resumedByID := spec.ResumeSession
	if backend == runtime.BackendCodex {
		root, err := launcher.SessionsDir(spec, Host{StateDir: r.stateDir}, nil, "")
		if err != nil {
			return runtime.Locator{}, err
		}
		if _, err := runtime.CodexHome(root, spec); err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
	} else if spec.ResumeSessionFile != "" || spec.AgentProgram == "" && spec.ResumeSession != "" {
		if backend == runtime.BackendClaude {
			spec.ResumeSessionFile = claudelaunch.RecordedTranscript(spec.ResumeSessionFile, spec.ResumeSessionID)
		}
		var found string
		if r.sessionInDatabase(backend) {
			found, err = r.resumedRow(ctx, spec)
		} else {
			found, err = r.resumedSession(ctx, spec, launcher, workDir)
		}
		if err != nil {
			return runtime.Locator{}, err
		}
		spec.ResumeSessionFile, spec.ResumeSession = found, ""
	}
	var identity *paneIdentity
	if r.paneBroker != nil && backend == runtime.BackendOmp && spec.AgentProgram == "" {
		made, err := newPaneIdentity(spec, resumedByID)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		identity = &made
	}
	credential, mintErr := r.mintGitHubCredential(ctx, spec)
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if err := r.refuseLiveIncarnation(ctx, spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
	if mintErr != nil {
		return runtime.Locator{}, runtime.NoProcessStarted(mintErr)
	}
	var broker []string
	if backend == runtime.BackendCodex {
		broker, err = r.codexPaneBrokerPairs(spec.Claim, spec.Generation)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
	}
	files := secretFiles(r.stateDir, spec)
	if err := runtime.WriteSecretFiles(r.stateDir, files, r.pane.Modes()); err != nil {
		return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("spawn %s: %w", spec.Claim, err))
	}
	settingsFile, err := runtime.WriteOMPWorkerSettings(r.stateDir, spec, r.pane.Modes())
	if err != nil {
		return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("spawn %s: %w", spec.Claim, err))
	}
	promptFile, err := runtime.WriteSystemPrompt(r.stateDir, string(spec.Claim), prompt, r.pane.Modes())
	if err != nil {
		return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("spawn %s: %w", spec.Claim, err))
	}
	ghDefault, err := r.writeGitHubCredential(spec, credential)
	if err != nil {
		return runtime.Locator{}, runtime.NoProcessStarted(err)
	}
	host := Host{StateDir: r.stateDir, Legion: r.legion, Modes: r.pane.Modes()}
	if identity != nil {
		r.endPaneSession(spec.Claim, "")
		keyDir, registrar, err := r.registerPane(ctx, spec.Claim, *identity)
		if err != nil {
			return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("spawn %s: %w", spec.Claim, err))
		}
		broker = r.paneBroker.pairs(registrar, keyDir)
		if identity.fresh {
			host.Session = identity.registration.Session
		}
	}
	path := r.paneLaunchPath()
	var inner string
	var backendPairs []string
	if spec.AgentProgram == "" {
		inner, backendPairs, err = launcher.Launch(spec, host, promptFile)
	} else if runner, ok := launcher.(agentRunner); ok {
		*start, err = runner.agentRun(spec, host, paneRun{promptFile: promptFile, workDir: workDir, providerEnvDir: r.providerEnvDir,
			stateHome: r.paneEnvironment()["XDG_STATE_HOME"], sessionDatabase: r.sessionInDatabase(backend)})
	} else {
		err = fmt.Errorf("spawn %s: its launcher runs no agent program on %s", spec.Claim, backend)
	}
	if err != nil {
		r.releaseUnopened(spec.Claim, identity)
		return runtime.Locator{}, err
	}
	if promptArms != "" {
		name := runtime.ClaimFile(spec.Claim, runtime.SystemPromptFile+runtime.SystemPromptArmsSuffix)
		path, err := runtime.WriteSecretFile(r.stateDir, name, "system prompt arm manifest", promptArms, r.pane.Modes())
		if err != nil {
			r.releaseUnopened(spec.Claim, identity)
			return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("spawn %s: %w", spec.Claim, err))
		}
		backendPairs = append(backendPairs, "-e", runtime.SystemPromptArmsVariable+"="+path)
	}
	resumedSession := ""
	if backend == runtime.BackendOmp && spec.ResumeSessionFile != "" {
		resumedSession = cmp.Or(resumedByID, spec.ResumeSessionID)
	}
	shim := shimCommand{
		tmux: r.tmuxPath, socket: r.socket, path: path, workspace: workDir, legion: r.legion,
		streamAddress: r.streamAddress, bootTokenFile: files[0].Path, providerEnvDir: r.providerEnvDir, resumedSession: resumedSession,
		sudo: r.pane.Sudo(), paneUser: r.pane.Account().Name, inner: inner, taskScope: spec.TaskScope,
	}
	command, own := shimShellCommand(shim), runtime.TmuxLocator{}
	if start.Agent != nil {
		own.Generation = spec.Generation
		command = launcherShellCommand(shim, runtime.Locator{Claim: spec.Claim, Tmux: &own}, spec.Role, r.stopGrace)
	}
	leakCheck, err := resolveLeakCheck(r.ownEnviron)
	if err != nil {
		if broken, ok := leakguard.BrokenAt(err); ok {
			leakCheck = broken
		}
		if r.leakCheckManifestSHA256 != "" || !leakguard.NoneNamed(err) {
			r.log.Warn("tmux runtime: the shared public leak check could not be resolved on this machine, so this pane's writes to a public GitHub repository will be refused; install it with the check's own installer",
				"claim", spec.Claim, "why", err)
		}
	}
	pairs := panePairs(spec, PaneInputs{
		StateDir: r.stateDir, PaneStateDir: r.paneStateDir(), Workspace: issueDir, DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL, NATSURLs: r.natsURLs, NativeNATSURLs: r.nativeNatsURLs,
		DispatchURL: r.dispatchURL, DispatchTokenFile: r.dispatchToken, GHOwnersDir: credential.root, GHDefault: ghDefault, GH: r.gh,
		SessionDSNFile: r.sessionDSNFile,
		OperatorEnv:    r.operatorEnv, PiConfigFiles: r.piConfigFiles, RoleConfigFiles: spec.OwnConfigFiles(r.roleConfigFiles),
		Variants: spec.Variants, LeakCheck: leakCheck, LeakCheckManifestSHA256: r.leakCheckManifestSHA256,
		DispatchBroker:  broker,
		OMPSettingsFile: settingsFile,
	}, files)
	githubThumbprint, launchFile, err := r.prepareGitHubLaunch(spec)
	if err != nil {
		r.releaseUnopened(spec.Claim, identity)
		return runtime.Locator{}, err
	}
	if launchFile != "" {
		backendPairs = append(backendPairs, "-e", shimwire.GitHubCipherLaunchFile+"="+launchFile)
		command = githubLaunchStamp + shellprefix.Word(githubThumbprint) + " && " + command
	}
	command = "export LEGION_GENERATION=" + strconv.FormatUint(spec.Generation, 10) + " && " + command
	if backend == runtime.BackendCodex {
		command = "unset " + strings.Join(r.codexPaneUnsets(broker), " ") + " && " + command
	}
	loc, err := r.openPane(ctx, spec, ghDefault, githubThumbprint, paneCommand(append(pairs, backendPairs...), command), own)
	if err != nil {
		r.releaseUnopened(spec.Claim, identity)
		if launchFile != "" {
			_ = os.Remove(launchFile)
		}
		return runtime.Locator{}, err
	}
	if identity != nil {
		r.keepPaneSession(spec.Claim, loc.Incarnation, identity.registration, false)
	}
	return loc, nil
}

// GitHubSession configures the worker's separate launch key and Cipher helper.
type GitHubSession struct {
	BrokerURL, Binary string
}

// prepareGitHubLaunch writes the launch file of the pane's Cipher GitHub key. An agent program
// runs under the launcher with no worker shim, so nothing can take its Cipher role step; its pane
// gets no key and keeps the owner credential route.
func (r *Runtime) prepareGitHubLaunch(spec runtime.SpawnSpec) (string, string, error) {
	session := r.githubSession
	if session == nil || spec.AgentProgram != "" {
		return "", "", nil
	}
	key, thumbprint, err := cipher.NewPaneKey()
	if err != nil {
		return "", "", fmt.Errorf("prepare the Cipher GitHub key for %s: %w", spec.Claim, err)
	}
	data, err := json.Marshal(shimwire.TmuxGitHubLaunch{
		Key: key, BrokerURL: session.BrokerURL, Binary: session.Binary,
	})
	if err != nil {
		return "", "", err
	}
	name := runtime.ClaimFile(spec.Claim, runtime.GitHubLaunchFile)
	path, err := runtime.WriteSecretFile(r.stateDir, name, "Cipher GitHub enrollment", string(data), r.pane.Modes())
	if err != nil {
		return "", "", err
	}
	return thumbprint, path, nil
}

type launchGitHubCredential struct {
	root    string
	bundle  ghconfig.Bundle
	noOwner bool
}

func (r *Runtime) mintGitHubCredential(ctx context.Context, spec runtime.SpawnSpec) (launchGitHubCredential, error) {
	if r.newGitHubBundles == nil {
		return launchGitHubCredential{}, nil
	}
	var bundle ghconfig.Bundle
	var err error
	if spec.Role == claim.RoleController {
		bundle, err = r.controllerCredential(ctx, "")
	} else {
		bundle, err = r.newGitHubBundles().Bundle(ctx, spec.Issue, spec.Role, spec.Repository)
	}
	noOwner := spec.Role == claim.RoleController && errors.Is(err, runtime.ErrNoGitHubOwner)
	if err != nil && !noOwner {
		return launchGitHubCredential{}, fmt.Errorf("spawn %s: write the github credential: %w", spec.Claim, appauth.LaunchFailure(err))
	}
	return launchGitHubCredential{root: runtime.GHConfigDir(r.stateDir, spec.Claim), bundle: bundle, noOwner: noOwner}, nil
}

func (r *Runtime) writeGitHubCredential(spec runtime.SpawnSpec, credential launchGitHubCredential) (string, error) {
	switch {
	case credential.root == "":
		return "", nil
	case credential.noOwner:
		if err := ghconfig.EmptyBundle(credential.root, r.pane.Modes()); err != nil {
			return "", fmt.Errorf("spawn %s: empty the github credential: %w", spec.Claim, err)
		}
		r.log.Info("tmux runtime: no GitHub owner to act for; the controller's gh acts as nobody", "claim", spec.Claim)
		return "", nil
	}
	bundle := credential.bundle
	if _, err := ghconfig.WriteBundle(credential.root, bundle, r.pane.Modes()); err != nil {
		return "", fmt.Errorf("spawn %s: write the github credential: %w", spec.Claim, err)
	}
	written := bundle.Dirs[bundle.Default]
	r.log.Info("tmux runtime: github credential written", "claim", spec.Claim, "role", spec.Role, "app", written.App,
		"expiresAt", written.ExpiresAt, "dirs", bundle.DirNames())
	return bundle.Default, nil
}

func (r *Runtime) openPane(ctx context.Context, spec runtime.SpawnSpec, ghDefault, githubThumbprint string, pane []string, own runtime.TmuxLocator) (runtime.Locator, error) {
	key := windowKey(spec)
	window, err := r.issueWindow(ctx, key)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	var report paneReport
	if window != "" {
		if spec.CheckProcessStart != nil {
			if err := spec.CheckProcessStart(ctx); err != nil {
				return runtime.Locator{}, err
			}
		}
		report, err = r.splitWindow(ctx, window, pane, spec)
	} else {
		report, err = r.openWindow(ctx, treeName(key), pane, spec)
	}
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	if err := r.awaitPaneCommand(ctx, report); err != nil {
		return runtime.Locator{}, errors.Join(fmt.Errorf("spawn %s: %w", spec.Claim, err), r.killUnrecorded(ctx, report))
	}
	ticks, alive, err := r.startTicks(report.pid)
	if err != nil {
		return runtime.Locator{}, errors.Join(fmt.Errorf("spawn %s: %w", spec.Claim, err), r.killUnrecorded(ctx, report))
	}
	if !alive {
		return runtime.Locator{}, fmt.Errorf("spawn %s: pane %s exited before its process identity could be recorded (/proc/%d/stat unreadable)",
			spec.Claim, report.pane, report.pid)
	}
	own.Window, own.Pane = report.window, report.pane
	loc := runtime.Locator{
		Runtime:                    runtime.RuntimeTmux,
		Claim:                      spec.Claim,
		Incarnation:                incarnation{pid: report.pid, ticks: ticks}.String(),
		OutsideTask:                spec.TaskScope,
		Tmux:                       &own,
		GitHubEnrollmentThumbprint: githubThumbprint,
	}
	if own.Generation != 0 {
		if err := r.recordLauncher(loc); err != nil {
			return runtime.Locator{}, errors.Join(fmt.Errorf("spawn %s: %w", spec.Claim, err), r.killUnrecorded(ctx, report))
		}
	}
	r.track(loc, key, spec.Repository, ghDefault, spec.Role)
	return loc, nil
}

func (r *Runtime) awaitPaneCommand(ctx context.Context, report paneReport) error {
	deadline := r.clock.Now().Add(r.commandTimeout)
	for {
		fork, err := r.serverFork(report.pid)
		if err != nil || !fork {
			return err
		}
		if r.clock.Now().After(deadline) {
			return fmt.Errorf("pane %s pid %d did not start its command within %s", report.pane, report.pid, r.commandTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (r *Runtime) killUnrecorded(ctx context.Context, report paneReport) error {
	if err := r.killLaunched(ctx, killPaneArgv(r.socket, report.pane), paneGoneStderr); err != nil {
		return fmt.Errorf("kill pane %s, whose process pid %d was never recorded: %w", report.pane, report.pid, err)
	}
	return nil
}

func (r *Runtime) refuseLiveIncarnation(ctx context.Context, token claim.Token) error {
	for _, entry := range r.trackedProcesses() {
		if entry.locator.Claim != token {
			continue
		}
		pane, inc, err := r.paneOf(entry.locator)
		if err != nil {
			return err
		}
		v, err := r.verifyPane(ctx, pane, inc)
		if err != nil {
			return fmt.Errorf("spawn %s: %w", token, err)
		}
		switch v.reason {
		case reasonVerified:
			return fmt.Errorf("spawn %s: the claim's process %s is still running in pane %s; stop or resume it", token, entry.locator.Incarnation, pane)
		case reasonListingFailed:
			return fmt.Errorf("spawn %s: cannot tell whether the claim's process %s still runs: %s", token, entry.locator.Incarnation, describeVerdict(pane, inc, v))
		}
		r.untrack(entry.locator)
	}
	loc, runs, err := r.recordedLauncher(token)
	if err != nil {
		return fmt.Errorf("spawn %s: %w", token, err)
	}
	if runs {
		return fmt.Errorf("spawn %s: the launcher %s of its last run still runs, so something of that run may be left", token, loc.Incarnation)
	}
	return nil
}

func (r *Runtime) issueWindow(ctx context.Context, issue string) (string, error) {
	for _, entry := range r.trackedProcesses() {
		if entry.issue != issue {
			continue
		}
		pane, inc, err := r.paneOf(entry.locator)
		if err != nil {
			return "", err
		}
		v, err := r.verifyPane(ctx, pane, inc)
		if err != nil {
			return "", err
		}
		if v.verified() {
			return entry.locator.Tmux.Window, nil
		}
	}
	return "", nil
}

func (r *Runtime) ensureSession(ctx context.Context) (bool, error) {
	res, err := r.run(ctx, hasSessionArgv(r.socket, r.socket))
	if err != nil {
		return false, err
	}
	if res.exitCode == 0 {
		return false, nil
	}
	res, err = r.run(ctx, newSessionArgv(r.socket, r.socket))
	if err != nil {
		return false, err
	}
	if res.exitCode != 0 {
		return false, fmt.Errorf("tmux new-session%s", failed(res))
	}
	return true, nil
}

func (r *Runtime) openWindow(ctx context.Context, name string, pane []string, spec runtime.SpawnSpec) (paneReport, error) {
	created, err := r.ensureSession(ctx)
	if err != nil {
		return paneReport{}, err
	}
	if err := r.checkWindowStart(ctx, created, spec.CheckProcessStart); err != nil {
		return paneReport{}, err
	}
	report, first := r.openWindowIn(ctx, name, pane, created, spec)
	if first == nil {
		return report, nil
	}
	if ctx.Err() != nil || errors.Is(first, runtime.ErrProcessStartStopped) || created && !noServerStderr.MatchString(first.Error()) {
		return paneReport{}, first
	}
	recreated, err := r.ensureSession(ctx)
	if err != nil {
		return paneReport{}, errors.Join(first, err)
	}
	if !recreated {
		return paneReport{}, first
	}
	if err := r.checkWindowStart(ctx, recreated, spec.CheckProcessStart); err != nil {
		return paneReport{}, err
	}
	report, err = r.openWindowIn(ctx, name, pane, true, spec)
	if err != nil {
		return paneReport{}, fmt.Errorf("%w on the second attempt, after the session vanished and was recreated (first attempt: %v)", err, first)
	}
	r.log.Warn("tmux runtime: the session vanished as a window opened; recreated it and opened the window on a second attempt",
		"window", name, "first", first.Error())
	return report, nil
}

func (r *Runtime) checkWindowStart(ctx context.Context, createdSession bool, check func(context.Context) error) error {
	if check == nil {
		return nil
	}
	err := check(ctx)
	if err == nil || !createdSession {
		return err
	}
	result, cleanup := r.run(context.WithoutCancel(ctx), killBootstrapWindowArgv(r.socket, r.socket))
	if cleanup == nil && result.exitCode != 0 {
		cleanup = fmt.Errorf("tmux could not remove the new bootstrap window%s", failed(result))
	}
	return errors.Join(err, cleanup)
}

func (r *Runtime) openWindowIn(ctx context.Context, name string, pane []string, createdSession bool, spec runtime.SpawnSpec) (paneReport, error) {
	report, unopened := r.createPane(ctx, spec, newWindowArgv(r.socket, r.socket, name, pane), true)
	if createdSession {
		cleanup, err := r.run(context.WithoutCancel(ctx), killBootstrapWindowArgv(r.socket, r.socket))
		if err == nil && cleanup.exitCode != 0 {
			err = fmt.Errorf("tmux bootstrap window cleanup%s", failed(cleanup))
		}
		if err != nil {
			if unopened == nil {
				return paneReport{}, r.killOpened(ctx, report.window, err)
			}
			return paneReport{}, errors.Join(unopened, err)
		}
	}
	if unopened != nil {
		return paneReport{}, unopened
	}
	marker, err := r.run(ctx, markWindowOwnerArgv(r.socket, report.window, r.socket))
	if err == nil && marker.exitCode != 0 {
		err = fmt.Errorf("tmux window ownership marker%s", failed(marker))
	}
	if err != nil {
		return paneReport{}, r.killOpened(ctx, report.window, err)
	}
	return report, nil
}

func (r *Runtime) killOpened(ctx context.Context, window string, err error) error {
	if killErr := r.killLaunched(ctx, killWindowArgv(r.socket, window), windowGoneStderr); killErr != nil {
		return errors.Join(err, fmt.Errorf("kill window %s, which the failed launch opened: %w", window, killErr))
	}
	return err
}

func (r *Runtime) killLaunched(ctx context.Context, argv []string, gone *regexp.Regexp) error {
	res, err := r.run(context.WithoutCancel(ctx), argv)
	switch {
	case err != nil:
		return err
	case res.exitCode == 0 || gone.MatchString(res.stderr):
		return nil
	}
	return fmt.Errorf("tmux%s", exited(res))
}

func (r *Runtime) splitWindow(ctx context.Context, window string, pane []string, spec runtime.SpawnSpec) (paneReport, error) {
	report, err := r.createPane(ctx, spec, splitWindowArgv(r.socket, window, pane), false)
	if err != nil {
		return paneReport{}, err
	}
	report.window = window
	if res, err := r.run(ctx, selectLayoutArgv(r.socket, window)); err != nil {
		r.log.Warn("tmux runtime: select-layout failed after a split", "window", window, "detail", err.Error())
	} else if res.exitCode != 0 {
		r.log.Warn("tmux runtime: select-layout failed after a split", "window", window, "detail", strings.TrimSpace(failed(res)))
	}
	return report, nil
}

func (r *Runtime) createPane(ctx context.Context, spec runtime.SpawnSpec, argv []string, window bool) (paneReport, error) {
	if spec.OrderProcessStart == nil {
		res, err := r.run(ctx, argv)
		if err != nil {
			return paneReport{}, err
		}
		return readPaneReport(verb(argv), res, window)
	}
	permit := "@legion_start_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	armed, err := r.run(ctx, tmuxArgv(r.socket, "set-option", "-t", r.socket, permit, "1"))
	if err != nil {
		return paneReport{}, err
	}
	if armed.exitCode != 0 {
		return paneReport{}, fmt.Errorf("tmux could not authorize %s%s", verb(argv), failed(armed))
	}
	creating, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	finish, err := spec.OrderProcessStart(ctx, spec.Issue, func(ctx context.Context) (bool, error) {
		revoked, err := r.revokePane(ctx, permit)
		if revoked {
			cancel(runtime.ErrProcessStartStopped)
		}
		return revoked, err
	})
	if err != nil {
		_, cleanup := r.revokePane(context.WithoutCancel(ctx), permit)
		return paneReport{}, errors.Join(err, cleanup)
	}
	var unresolved func(context.Context) error
	defer func() { finish(unresolved) }()
	res, err := r.run(creating, r.conditionalPane(argv, permit))
	if errors.Is(context.Cause(creating), runtime.ErrProcessStartStopped) ||
		err == nil && res.exitCode == 0 && strings.TrimSpace(res.stdout) == "legion-start-refused" {
		return paneReport{}, runtime.NoProcessStarted(runtime.ErrProcessStartStopped)
	}
	if err == nil {
		var report paneReport
		report, err = readPaneReport(verb(argv), res, window)
		if err == nil {
			return report, nil
		}
		if res.exitCode > 0 && targetAbsent(res) {
			return paneReport{}, err
		}
	}
	recoverPane := func(ctx context.Context) error { return r.recoverPane(ctx, permit) }
	if cleanup := recoverPane(context.WithoutCancel(ctx)); cleanup != nil {
		unresolved = recoverPane
		return paneReport{}, errors.Join(err, cleanup)
	}
	return paneReport{}, err
}

func (r *Runtime) conditionalPane(argv []string, permit string) []string {
	words := slices.Clone(argv[3:])
	for i, word := range words {
		if strings.HasSuffix(word, `\;`) {
			word = strings.TrimSuffix(word, `\;`) + ";"
		}
		words[i] = strings.ReplaceAll(shellprefix.Literal(word), "\n", `'\n'`)
	}
	command := "set-option -u -t " + shellprefix.Literal(r.socket) + " " + permit + " ; " + strings.Join(words, " ") + " " + permit
	return tmuxArgv(r.socket, "if-shell", "-F", "-t", r.socket, "#{"+permit+"}", command, "display-message -p legion-start-refused")
}

func (r *Runtime) revokePane(ctx context.Context, permit string) (bool, error) {
	unset := "set-option -u -t " + shellprefix.Literal(r.socket) + " " + permit + " ; display-message -p revoked"
	res, err := r.run(ctx, tmuxArgv(r.socket, "if-shell", "-F", "-t", r.socket, "#{"+permit+"}", unset, "display-message -p consumed"))
	if err != nil {
		return false, err
	}
	if res.exitCode > 0 && targetAbsent(res) {
		return false, nil
	}
	if res.exitCode != 0 {
		return false, fmt.Errorf("tmux could not revoke the pane start%s", failed(res))
	}
	switch strings.TrimSpace(res.stdout) {
	case "revoked":
		return true, nil
	case "consumed":
		return false, nil
	}
	return false, errors.New("tmux did not acknowledge the pane start revocation")
}

func (r *Runtime) recoverPane(ctx context.Context, permit string) error {
	if revoked, err := r.revokePane(ctx, permit); err != nil || revoked {
		return err
	}
	matched := "#{m:*" + permit + "*,#{pane_start_command}}"
	res, err := r.run(ctx, tmuxArgv(r.socket, "list-panes", "-a", "-f", matched, "-F", "#{pane_id}",
		";", "display-message", "-p", "listed"))
	if err != nil {
		return err
	}
	if res.exitCode > 0 && targetAbsent(res) {
		return nil
	}
	fields := strings.Fields(res.stdout)
	if res.exitCode != 0 || len(fields) == 0 || fields[len(fields)-1] != "listed" {
		return fmt.Errorf("tmux did not account for the unanswered pane start%s", failure(res))
	}
	for _, pane := range fields[:len(fields)-1] {
		if !paneID.MatchString(pane) {
			return fmt.Errorf("tmux returned an invalid pane id %q", pane)
		}
		kill := tmuxArgv(r.socket, "if-shell", "-F", "-t", pane, matched, "kill-pane -t "+pane)
		if err := r.killLaunched(ctx, kill, paneGoneStderr); err != nil {
			return err
		}
	}
	return nil
}
