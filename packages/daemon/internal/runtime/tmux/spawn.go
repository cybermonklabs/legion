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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	"LEGION_STATE_DIR": true, "LEGION_WORKSPACE": true, "ENVOY_NATS_URL": true, "ENVOY_URL": true,
	"GIT_TERMINAL_PROMPT": true, "LEGION_BOOT_TOKEN_FILE": true,
	"DISPATCH_URL": true, "DISPATCH_TOKEN_FILE": true,
	"GH_CONFIG_DIR": true, "GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_HOST": true,
	"LEGION_GH_OWNERS_DIR": true, "LEGION_GH_PATH": true,
	shimwire.GitCredentialConfigDir:  true,
	"LEGION_GITHUB_PROBE_REPOSITORY": true,
	"PI_SHELL_PREFIX":                true, "PI_CONFIG_FILES": true,
	ompsessions.StorageVariable: true, ompsessions.DSNFileVariable: true,
	runtime.PersonTradeVariable: true,
	leakguard.CheckerVar:        true,
}

var EmptiedGHVariables = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"}

var controllerOwned = map[string]bool{"LEGION_CONTROLLER": true, "LEGION_SLACK_CHANNELS": true}

var composed = map[string]bool{runtime.SpendAttributesVariable: true}

var launcherOwned = map[string]bool{leakguard.BytecodeCheckerVar: true}

var ownedNames = func() map[string]bool {
	owned := map[string]bool{"PATH": true, runtime.SystemPromptArmsVariable: true}
	for _, set := range []map[string]bool{runtimeOwned, controllerOwned, composed, launcherOwned} {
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
	NATSURLs                                                                 []string
	PaneStateDir                                                             string
	GHOwnersDir, GHDefault, GH                                               string
	GitHubSocket                                                             bool
	SessionDSNFile                                                           string
	OperatorEnv                                                              map[string]string
	PiConfigFiles                                                            []string
	RoleConfigFiles                                                          []string
	Variants                                                                 []runtime.Variant
	LeakCheck, LeakCheckManifestSHA256                                       string
	DispatchBroker                                                           []string
}

func (r *Runtime) paneStateDir() string {
	if r.pane == nil {
		return ""
	}
	return paneuser.PaneStateDir(r.stateDir)
}

func panePairs(spec runtime.SpawnSpec, in PaneInputs, files []runtime.SecretFile) []string {
	var pairs []string
	add := func(name, value string) { pairs = append(pairs, "-e", name+"="+value) }
	controller := spec.Role == claim.RoleController
	if controller {
		add("LEGION_CONTROLLER", "1")
	} else {
		add("LEGION_TREE", spec.Tree)
		if !spec.Repository.IsZero() {
			add("LEGION_GITHUB_PROBE_REPOSITORY", spec.Repository.String())
		}
		add("LEGION_ISSUE", spec.Issue)
		if spec.IssueTrailer != "" {
			add("LEGION_ISSUE_TRAILER", spec.IssueTrailer)
		}
	}
	add("LEGION_ROLE", string(spec.Role))
	add("LEGION_GENERATION", strconv.FormatUint(spec.Generation, 10))
	add("LEGION_PROJECT", spec.Project)
	add("LEGION_DAEMON_URL", in.DaemonURL)
	add("LEGION_STATE_DIR", cmp.Or(in.PaneStateDir, in.StateDir))
	if controller {
		add("LEGION_SLACK_CHANNELS", "")
	} else {
		add("LEGION_WORKSPACE", in.Workspace)
	}
	if len(in.NATSURLs) > 0 {
		add("ENVOY_NATS_URL", strings.Join(in.NATSURLs, ","))
	}
	add("ENVOY_URL", in.EnvoyURL)
	if in.DispatchURL != "" {
		add("DISPATCH_URL", in.DispatchURL)
		if in.DispatchBroker == nil {
			add("DISPATCH_TOKEN_FILE", in.DispatchTokenFile)
		}
		for _, pair := range in.DispatchBroker {
			pairs = append(pairs, "-e", pair)
		}
	}
	if in.GHOwnersDir != "" {
		config := "GH_CONFIG_DIR"
		if in.GitHubSocket {
			config = shimwire.GitCredentialConfigDir
		}
		add(config, ghconfig.Dir(in.GHOwnersDir, in.GHDefault))
		for _, name := range EmptiedGHVariables {
			add(name, "")
		}
		add("LEGION_GH_OWNERS_DIR", in.GHOwnersDir)
	}
	if in.GHOwnersDir != "" || (in.GitHubSocket && in.GH != "") {
		add("LEGION_GH_PATH", in.GH)
	}
	if in.SessionDSNFile != "" {
		add(ompsessions.StorageVariable, ompsessions.SQLStorage)
		add(ompsessions.DSNFileVariable, in.SessionDSNFile)
	}
	add("PI_SHELL_PREFIX", shellprefix.For(workerbin.LauncherDir(in.StateDir)))
	add("PI_CONFIG_FILES", strings.Join(slices.Concat(in.PiConfigFiles, in.RoleConfigFiles, runtime.VariantOverlays(in.Variants)), ":"))
	add("GIT_TERMINAL_PROMPT", "0")
	add(runtime.PersonTradeVariable, runtime.PersonTradeOff)
	if in.LeakCheck != "" {
		add(leakguard.CheckVar, in.LeakCheck)
	}
	if in.LeakCheckManifestSHA256 != "" {
		add(leakguard.CheckerVar, in.LeakCheckManifestSHA256)
	}
	for _, name := range sortedKeys(in.OperatorEnv) {
		if !composed[name] && name != "PATH" {
			add(name, in.OperatorEnv[name])
		}
	}
	add(runtime.SpendAttributesVariable, runtime.SpendResourceAttributes(in.OperatorEnv[runtime.SpendAttributesVariable], spec))
	for _, name := range sortedKeys(spec.Env) {
		add(name, spec.Env[name])
	}
	for _, file := range files {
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
	if err := r.forgetStopped(loc); err != nil {
		return fmt.Errorf("resume %s: %w", loc.Claim, err)
	}
	return nil
}

func (r *Runtime) launch(ctx context.Context, spec runtime.SpawnSpec) (_ runtime.Locator, launchErr error) {
	if err := validateSpawnSpec(spec, r.providerKeys, r.operatorEnv); err != nil {
		return runtime.Locator{}, err
	}
	prompt, promptArms, err := runtime.ComposeLaunchPrompt(&spec)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	backend := runtime.Of(spec.Backend)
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
	workDir, err := r.workspaceDir(spec)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	resumedByID := spec.ResumeSession
	if spec.ResumeSessionFile != "" || spec.ResumeSession != "" {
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
	if r.paneBroker != nil && backend == runtime.BackendOmp {
		made, err := newPaneIdentity(spec, resumedByID)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		identity = &made
	}
	credential, err := r.mintGitHubCredential(ctx, spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if err := r.refuseLiveIncarnation(ctx, spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
	files := secretFiles(r.stateDir, spec)
	if err := runtime.WriteSecretFiles(r.stateDir, files, r.pane.Modes()); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	promptFile, err := runtime.WriteSystemPrompt(r.stateDir, string(spec.Claim), prompt, r.pane.Modes())
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	ghDefault, err := r.writeGitHubCredential(spec, credential)
	if err != nil {
		return runtime.Locator{}, err
	}
	host := Host{StateDir: r.stateDir, Legion: r.legion, Modes: r.pane.Modes()}
	var broker []string
	if identity != nil {
		r.endPaneSession(spec.Claim, "")
		keyDir, registrar, err := r.registerPane(ctx, spec.Claim, *identity)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		defer func() {
			if launchErr != nil {
				r.releaseUnopened(spec.Claim, identity)
			}
		}()
		broker = r.paneBroker.pairs(registrar, keyDir)
		if identity.fresh {
			host.Session = identity.registration.Session
		}
	}
	path := r.paneLaunchPath()
	inner, backendPairs, err := launcher.Launch(spec, host, promptFile)
	if err != nil {
		return runtime.Locator{}, err
	}
	if promptArms != "" {
		name := runtime.ClaimFile(spec.Claim, runtime.SystemPromptFile+runtime.SystemPromptArmsSuffix)
		path, err := runtime.WriteSecretFile(r.stateDir, name, "system prompt arm manifest", promptArms, r.pane.Modes())
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		backendPairs = append(backendPairs, "-e", runtime.SystemPromptArmsVariable+"="+path)
	}
	enrollmentID, launchFile, err := r.enrollGitHubLaunch(ctx, spec)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	if enrollmentID != "" {
		defer func() {
			if launchErr != nil {
				launchErr = errors.Join(launchErr, r.endGitHubLaunch(ctx, enrollmentID))
			}
		}()
	}
	command := shimShellCommand(shimCommand{
		tmux: r.tmuxPath, socket: r.socket, path: path, workspace: workDir, legion: r.legion,
		streamAddress: r.streamAddress, bootTokenFile: files[0].Path, providerEnvDir: r.providerEnvDir,
		githubLaunchFile: launchFile,
		sudo:             r.pane.Sudo(), paneUser: r.pane.Account().Name, inner: inner,
	})
	leakCheck, err := resolveLeakCheck(r.ownEnviron)
	if err != nil {
		if broken, ok := leakguard.BrokenAt(err); ok {
			leakCheck = broken
		}
		if r.leakCheckManifestSHA256 != "" || !leakguard.NoneNamed(err) {
			r.log.Warn("tmux runtime: the shared public leak check could not be resolved on this machine, so this pane's writes to a public GitHub repository will be refused; install it with the check's own installer (docs/deployment.md, \"What a pane's gh, git and jj are\")",
				"claim", spec.Claim, "why", err)
		}
	}
	pairs := panePairs(spec, PaneInputs{
		StateDir: r.stateDir, PaneStateDir: r.paneStateDir(), Workspace: workDir, DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL, NATSURLs: r.natsURLs,
		DispatchURL: r.dispatchURL, DispatchTokenFile: r.dispatchToken, GHOwnersDir: credential.root, GHDefault: ghDefault, GH: r.gh,
		GitHubSocket:   enrollmentID != "",
		SessionDSNFile: r.sessionDSNFile,
		OperatorEnv:    r.operatorEnv, PiConfigFiles: r.piConfigFiles, RoleConfigFiles: spec.OwnConfigFiles(r.roleConfigFiles),
		Variants: spec.Variants, LeakCheck: leakCheck, LeakCheckManifestSHA256: r.leakCheckManifestSHA256,
		DispatchBroker: broker,
	}, files)
	loc, err := r.openPane(ctx, spec, ghDefault, enrollmentID, paneCommand(append(pairs, backendPairs...), command))
	if err != nil {
		return runtime.Locator{}, err
	}
	if identity != nil {
		r.keepPaneSession(spec.Claim, loc.Incarnation, identity.registration, false)
	}
	return loc, nil
}

// GitHubSession is the daemon's enrollment service. Its launcher credential
// does not go to the pane.
type GitHubSession struct {
	Enroll            func(context.Context, string, int64) (string, []byte, error)
	Revoke            func(context.Context, string) error
	BrokerURL, Binary string
}

func (r *Runtime) enrollGitHubLaunch(ctx context.Context, spec runtime.SpawnSpec) (id, path string, err error) {
	g := r.githubSession
	if g == nil {
		return "", "", nil
	}
	id, key, err := g.Enroll(ctx, string(spec.Claim), int64(spec.Generation))
	if err != nil {
		return "", "", err
	}
	if !paneuser.ValidGitHubEnrollmentID(id) {
		return "", "", errors.New("the secrets broker returned an invalid tmux enrollment id")
	}
	var registeredDir bool
	defer func() {
		if err == nil {
			return
		}
		if registeredDir {
			err = errors.Join(err, r.endGitHubLaunch(ctx, id))
		} else {
			err = errors.Join(err, r.revokeGitHubLaunch(context.WithoutCancel(ctx), id))
		}
	}()
	payload, err := json.Marshal(shimwire.TmuxGitHubLaunch{EnrollmentID: id, Key: key, BrokerURL: g.BrokerURL, Binary: g.Binary})
	if err != nil {
		return id, "", err
	}
	modes := r.pane.Modes()
	if err := modes.MakeDir(paneuser.GitHubLaunchRoot(r.stateDir), modes.Dir()); err != nil {
		return id, "", err
	}
	path = paneuser.GitHubLaunchKeyPath(r.stateDir, id)
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return id, "", err
	}
	registeredDir = true
	if err := modes.Apply(dir, modes.SharedDir()); err != nil {
		return id, "", err
	}
	daemonUID := os.Geteuid()
	paneUID := daemonUID
	if r.pane != nil {
		paneUID = r.pane.Account().UID
	}
	req := paneuser.WriteGitHubLaunchRequest{StateDir: r.stateDir, EnrollmentID: id, DaemonUID: daemonUID, PaneUID: paneUID, Payload: payload}
	if paneUID != daemonUID {
		err = r.pane.Switch().Host(ctx, paneuser.OpWriteGitHubLaunch, req, func([]byte) error {
			return errors.New("unexpected output from the GitHub launch key helper")
		})
	} else {
		err = paneuser.WriteGitHubLaunchKey(req)
	}
	if err != nil {
		return id, "", fmt.Errorf("write the GitHub launch key: %w", err)
	}
	return id, path, nil
}

func (r *Runtime) endGitHubLaunch(ctx context.Context, id string) error {
	if r.githubSession == nil || !paneuser.ValidGitHubEnrollmentID(id) {
		return errors.New("no secrets broker configured for this tmux enrollment")
	}
	return errors.Join(r.removeGitHubLaunchKey(id), r.revokeGitHubLaunch(context.WithoutCancel(ctx), id))
}

func (r *Runtime) finishStoppedGitHubLaunch(id string) error {
	if id == "" {
		return nil
	}
	if err := r.recordStoppedGitHubLaunch(id); err != nil {
		return fmt.Errorf("record pending GitHub enrollment revocation: %w", err)
	}
	return r.removeGitHubLaunchKey(id)
}

func (r *Runtime) removeGitHubLaunchKey(id string) error {
	path := paneuser.GitHubLaunchKeyPath(r.stateDir, id)
	return errors.Join(removeGitHubLaunchPath(path), removeGitHubLaunchPath(filepath.Dir(path)))
}

func removeGitHubLaunchPath(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

const gitHubRevokeTimeout = 10 * time.Second

func (r *Runtime) revokeGitHubLaunch(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, gitHubRevokeTimeout)
	defer cancel()
	return r.githubSession.Revoke(ctx, id)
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

func (r *Runtime) openPane(ctx context.Context, spec runtime.SpawnSpec, ghDefault, enrollmentID string, pane []string) (runtime.Locator, error) {
	key := windowKey(spec)
	window, err := r.issueWindow(ctx, key)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	var report paneReport
	if window != "" {
		report, err = r.splitWindow(ctx, window, pane)
	} else {
		report, err = r.openWindow(ctx, treeName(key), pane)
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
	loc := runtime.Locator{
		Runtime:            runtime.RuntimeTmux,
		Claim:              spec.Claim,
		Incarnation:        incarnation{pid: report.pid, ticks: ticks}.String(),
		Tmux:               &runtime.TmuxLocator{Window: report.window, Pane: report.pane},
		GitHubEnrollmentID: enrollmentID,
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
		if err := r.forgetStopped(entry.locator); err != nil {
			return fmt.Errorf("spawn %s: %w", token, err)
		}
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

func (r *Runtime) openWindow(ctx context.Context, name string, pane []string) (paneReport, error) {
	created, err := r.ensureSession(ctx)
	if err != nil {
		return paneReport{}, err
	}
	report, first := r.openWindowIn(ctx, name, pane, created)
	if first == nil {
		return report, nil
	}
	if ctx.Err() != nil || created && !noServerStderr.MatchString(first.Error()) {
		return paneReport{}, first
	}
	recreated, err := r.ensureSession(ctx)
	if err != nil {
		return paneReport{}, errors.Join(first, err)
	}
	if !recreated {
		return paneReport{}, first
	}
	report, err = r.openWindowIn(ctx, name, pane, true)
	if err != nil {
		return paneReport{}, fmt.Errorf("%w on the second attempt, after the session vanished and was recreated (first attempt: %v)", err, first)
	}
	r.log.Warn("tmux runtime: the session vanished as a window opened; recreated it and opened the window on a second attempt",
		"window", name, "first", first.Error())
	return report, nil
}

func (r *Runtime) openWindowIn(ctx context.Context, name string, pane []string, createdSession bool) (paneReport, error) {
	res, err := r.run(ctx, newWindowArgv(r.socket, r.socket, name, pane))
	if err != nil {
		return paneReport{}, err
	}
	report, unopened := readPaneReport("new-window", res, true)
	if createdSession {
		cleanup, err := r.run(ctx, killBootstrapWindowArgv(r.socket, r.socket))
		if err == nil && cleanup.exitCode != 0 {
			err = fmt.Errorf("tmux bootstrap window cleanup%s", failed(cleanup))
		}
		if err != nil {
			if unopened == nil {
				return paneReport{}, r.killOpened(ctx, report.window, err)
			}
			return paneReport{}, err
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

func (r *Runtime) splitWindow(ctx context.Context, window string, pane []string) (paneReport, error) {
	res, err := r.run(ctx, splitWindowArgv(r.socket, window, pane))
	if err != nil {
		return paneReport{}, err
	}
	report, err := readPaneReport("split-window", res, false)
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
