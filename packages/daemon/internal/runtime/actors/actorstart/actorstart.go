// Package actorstart builds the launcher start frame of a role that runs in an Agent Substrate actor:
// the generation's files, the agent's argv and environment, and its order. The actor's PID 1, `legion launcher --actor`, runs the frame as a pod's launcher does. The
// rules that a pod's start shares are in package rolestart. The package names no Kubernetes object,
// and it imports neither runtime/sandbox nor runtime/actors, which calls it.
package actorstart

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/omprules"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Input is everything one role's start frame in an actor is built from. The actors runtime fills it
// for each start; nothing in it is read from Kubernetes.
//
//   - Spec is the role's spawn spec. It must pass runtime.ValidateSpawnSpec, and its Env may set no
//     variable that the start sets itself. A task pod's start (Spec.TaskPodUID) is refused: an actor
//     runs no task pod. A task's own worktree (Spec.TaskWorktree) is opened by the actor's launcher,
//     as a pod's launcher opens it.
//   - Project is the project key, LEGION_PROJECT. A spec that names its project must name this one.
//   - ActorUID is the UID of the actor the role runs in, the role's POD_UID.
//   - Workspace is the issue's working directory on the actor's volume: LEGION_WORKSPACE, and the
//     agent order's directory or the parent of the task's own worktree. The controller has none.
//   - Session is the Claude Code session ID that a start which resumes nothing gives its agent
//     (claudelaunch.NewSessionID).
//   - Legion is the legion executable in the image, and GH the gh executable, LEGION_GH_PATH.
//   - Setup is the operator's setup command that runs before the agent, or empty.
//   - BootTimeout and RegistrationIntervals bound how long an install in the start script waits for
//     the shared cache's lock (rolestart.InstallLockWait).
//   - DaemonURL, EnvoyURL, NATSURLs, NativeNATSURLs and DispatchURL are the addresses a role is told:
//     the daemon's API, Envoy's API, its NATS servers and the native path's own servers, and Dispatch.
//   - ProviderEnvDir is the directory of the providers' variables, one file each, that the
//     launcher reads, or empty. ProviderSecrets are the providers' secrets in it: the role
//     reads each by NAME_FILE there, and the generation's files leave out a spec's secret of the same
//     name, as a pod's do.
//   - GitHubOwner is the GitHub owner whose gh configuration GH_CONFIG_DIR names, under the gh
//     directory that the actor's launcher fills from the adoption, or empty for that directory.
//   - LeakCheck is the operator's leak check: when it is configured, the role runs the installed
//     public leak check with the checker of its manifest, as a pod's role does.
//   - SessionDSNFile is the file of the session store's DSN. Claude Code keeps its sessions in the store,
//     and the actor's launcher resumes a session only from there.
//   - Operator are the operator's own variables for every role, NAME=value, in order.
//     PI_CONFIG_FILES names the operator's overlays, then the role's own from RoleConfigFiles
//     (config role_config_files), then each experiment arm's, and OTEL_RESOURCE_ATTRIBUTES reports
//     the arms that the start carries (rolestart.StartOverlays), as in a pod.
type Input struct {
	Spec                  runtime.SpawnSpec
	Project               string
	ActorUID              string
	Workspace             string
	Session               string
	Legion                string
	GH                    string
	Setup                 []string
	BootTimeout           time.Duration
	RegistrationIntervals int
	DaemonURL             string
	EnvoyURL              string
	NATSURLs              []string
	NativeNATSURLs        []string
	DispatchURL           string
	ProviderEnvDir        string
	ProviderSecrets       []string
	GitHubOwner           string
	LeakCheck             leakguard.Setting
	SessionDSNFile        string
	Operator              []string
	RoleConfigFiles       map[claim.Role][]string
}

const (
	imagePath         = "/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin"
	claudeBun         = "/usr/local/bin/bun"
	claudePluginDir   = "/opt/legion/claude-envoy"
	skillInstaller    = "/opt/legion/bin/activate-role"
	settingsOverlays  = rolestart.SettingsOverlaysVariable
	claudeRuntimeVar  = "XDG_RUNTIME_DIR"
	bootTokenKey      = "LEGION_BOOT_TOKEN"
	podUIDVariable    = "POD_UID"
	workspaceVariable = "LEGION_WORKSPACE"
	gitHubDir         = launcher.FixedRoot + "/" + launcher.RoleGHDir
	uvPythonRoot      = launcher.VolumeRoot + "/uv/python"
	uvCacheDir        = launcher.VolumeRoot + "/uv/cache"
)

// PrivateDir is where the launcher writes each generation's files, as the role sees it.
const PrivateDir = launcher.FixedRoot + "/" + launcher.RolePrivateDir

var agentAdapterArgv = []string{"/usr/local/bin/node",
	"/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"}

// GenerationDir is the directory of the generation's files, as the role sees it.
func GenerationDir(generation uint64) string {
	return PrivateDir + "/" + shimwire.GenerationDir(generation)
}

// BootTokenFile is the file of the generation's boot token, by which the agent's commands know
// its run. The launcher writes it from the frame's files: it is not an input, so that it cannot name another
// place than the one the launcher writes.
func BootTokenFile(generation uint64) string {
	return GenerationDir(generation) + "/" + bootTokenKey
}

var runtimeOwned = func() map[string]bool {
	owned := rolestart.RuntimeOwned()
	for _, name := range []string{settingsOverlays, runtime.SpendAttributesVariable, transport.CAFileEnv, shimwire.WarmCodegraphEnv,
		runtime.CodexHomeVariable} {
		owned[name] = true
	}
	return owned
}()

// Frame builds the role's launcher start frame, as a pod's is built. The launcher warms the CodeGraph index of the
// agent's workspace. Claude Code's plugin delivers Envoy's messages, as in a pod: Envoy's own program beside an agent
// program (shimwire.LauncherAgentOrder.Beside) waits for legion #17681.
func Frame(in Input) (shimwire.LauncherStart, error) {
	frame, err := in.frame()
	if err != nil {
		return shimwire.LauncherStart{}, fmt.Errorf("actor start of %s: %w", in.Spec.Claim, err)
	}
	return frame, nil
}

type start struct {
	in        Input
	spec      runtime.SpawnSpec
	slot      claim.Agent
	stateHome string
	dir       string
	prompt    string
	secrets   map[string]string
	files     map[string]string
	env       []string
}

func (in Input) frame() (shimwire.LauncherStart, error) {
	spec, err := in.checked()
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	prompt, arms, err := runtime.ComposeLaunchPrompt(&spec)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	slot, _ := spec.Claim.Slot()
	spec.ResumeSessionFile = claudelaunch.RecordedTranscript(spec.ResumeSessionFile, spec.ResumeSessionID)
	s := &start{in: in, spec: spec, slot: slot, stateHome: launcher.RoleStateHome(string(slot)), dir: GenerationDir(spec.Generation),
		prompt: prompt, secrets: maps.Clone(spec.Secrets)}
	if s.secrets == nil {
		s.secrets = map[string]string{}
	}
	if in.ProviderEnvDir != "" {
		for _, name := range in.ProviderSecrets {
			delete(s.secrets, name)
		}
	}
	s.files = maps.Clone(s.secrets)
	s.files[bootTokenKey] = spec.BootToken
	s.files[runtime.SystemPromptFile] = prompt
	s.env = s.environment()

	frame := shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation,
		Claim: string(spec.Claim), TaskScope: spec.TaskScope}
	claude, err := s.claude()
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	s.env = append(s.env, bootTokenKey+"_FILE="+BootTokenFile(spec.Generation))
	if task := spec.TaskWorktree; task != nil {
		s.env = append(s.env, workspace.TaskDefaultBranchVariable+"="+spec.DefaultBranch,
			workspace.TaskWorktreeNameVariable+"="+task.Name, workspace.TaskWorktreeHeadVariable+"="+task.Revision)
	}
	if arms != "" {
		name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
		s.files[name] = arms
		s.env = append(s.env, runtime.SystemPromptArmsVariable+"="+s.dir+"/"+name)
	}
	frame.Files = s.files
	frame.Argv = rolestart.StartArgv(s.stateHome, spec.Generation, spec.Plugins, rolestart.ClaudeConfigDir(slot), in.Setup,
		slices.Clone(agentAdapterArgv), rolestart.InstallLockWait(in.BootTimeout, in.RegistrationIntervals))
	if frame.Agent, err = s.agentOrder(claude); err != nil {
		return shimwire.LauncherStart{}, err
	}
	frame.Env = append(s.env, shimwire.WarmCodegraphEnv+"=1")
	return s.finished(frame)
}

func (s *start) finished(frame shimwire.LauncherStart) (shimwire.LauncherStart, error) {
	size, err := shimwire.FrameLen(frame)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	if size > shimwire.MaxFrameBytes {
		return shimwire.LauncherStart{}, &runtime.PromptTooLarge{Role: s.spec.Role, Bytes: len(s.prompt), Frame: size}
	}
	if err := frame.Validate(); err != nil {
		return shimwire.LauncherStart{}, err
	}
	return frame, nil
}

func (in Input) checked() (runtime.SpawnSpec, error) {
	spec := in.Spec
	switch {
	case spec.Generation == 0:
		return spec, errors.New("its spec names no generation")
	case spec.Claim == "":
		return spec, errors.New("its spec names no claim")
	case spec.BootToken == "":
		return spec, errors.New("its spec carries no boot token")
	case in.Project == "":
		return spec, errors.New("the input names no project")
	case spec.Project != "" && spec.Project != in.Project:
		return spec, fmt.Errorf("its spec names the project %q, and the actor serves the project %q", spec.Project, in.Project)
	case in.ActorUID == "":
		return spec, errors.New("the input names no actor UID")
	case !filepath.IsAbs(in.Legion):
		return spec, fmt.Errorf("the legion executable %q is not an absolute path", in.Legion)
	case !filepath.IsAbs(in.GH):
		return spec, fmt.Errorf("the gh executable %q is not an absolute path", in.GH)
	case spec.Role != claim.RoleController && in.Workspace == "":
		return spec, fmt.Errorf("the %s of %s has no workspace", spec.Role, spec.Issue)
	case spec.TaskPodUID != "":
		return spec, fmt.Errorf("its spec starts it in the task pod %s, and an actor runs no task pod", spec.TaskPodUID)
	case !filepath.IsAbs(in.SessionDSNFile):
		return spec, fmt.Errorf("the session store's DSN file %q is not an absolute path: Claude Code keeps its sessions in the store, and the actor's launcher resumes a session only from there",
			in.SessionDSNFile)
	case runtime.Of(spec.Backend) != runtime.BackendClaude:
		return spec, fmt.Errorf("an actor runs Claude Code, and its backend is %q", runtime.Of(spec.Backend))
	}
	if _, ok := spec.Claim.Slot(); !ok {
		return spec, fmt.Errorf("its claim %s names no slot", spec.Claim)
	}
	for _, name := range []string{bootTokenKey, runtime.SystemPromptFile,
		runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix} {
		if _, taken := spec.Secrets[name]; taken {
			return spec, fmt.Errorf("its secret %s is a file the start writes itself", name)
		}
	}
	spec.Project = in.Project
	if err := runtime.ValidateSpawnSpec(spec, runtimeOwned); err != nil {
		return spec, err
	}
	return spec, nil
}

func (s *start) environment() []string {
	spec := s.spec
	kind, role := rolestart.AgentEnvironment(spec)
	env := slices.Clone(kind)
	if spec.Role != claim.RoleController {
		env = append(env, workspaceVariable+"="+s.in.Workspace)
		env = append(env, reviewEnvironment(spec)...)
	}
	env = append(env, s.gitHubEnvironment()...)
	if spec.Role != claim.RoleController {
		env = append(env, "UV_PYTHON_INSTALL_DIR="+uvPythonRoot+"/"+strings.ToLower(spec.Issue), "UV_CACHE_DIR="+uvCacheDir,
			"UV_LINK_MODE=copy")
	}
	env = append(env, role...)
	add := func(name, value string) {
		if value != "" {
			env = append(env, name+"="+value)
		}
	}
	add("LEGION_DAEMON_URL", s.in.DaemonURL)
	add("LEGION_STATE_DIR", launcher.FixedRoot+"/"+launcher.RoleStateDir)
	add("ENVOY_NATS_URL", strings.Join(s.in.NATSURLs, ","))
	add("ENVOY_NATIVE_NATS_URL", strings.Join(s.in.NativeNATSURLs, ","))
	add("ENVOY_URL", s.in.EnvoyURL)
	add("DISPATCH_URL", s.in.DispatchURL)
	legionDir := filepath.Dir(s.in.Legion)
	add("PATH", pathWith(legionDir))
	add("PI_SHELL_PREFIX", shellprefix.For(legionDir))
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	env = append(env, rolestart.GitConfigEnvironment()...)
	if s.in.LeakCheck.Configured() {
		add(leakguard.CheckVar, leakguard.InstalledCheck)
		add(leakguard.CheckerVar, s.in.LeakCheck.ManifestSHA256)
	}
	env = append(env, rolestart.RoleEnvironment(s.slot)...)
	env = append(env, podUIDVariable+"="+s.in.ActorUID)
	env = append(env, rolestart.StartOverlays(spec, s.in.RoleConfigFiles).OperatorEnvironment(s.in.Operator, spec)...)
	for _, name := range slices.Sorted(maps.Keys(spec.Env)) {
		env = append(env, name+"="+spec.Env[name])
	}
	for _, name := range slices.Sorted(maps.Keys(s.secrets)) {
		env = append(env, name+"_FILE="+s.dir+"/"+name)
	}
	if s.in.ProviderEnvDir != "" {
		for _, name := range s.in.ProviderSecrets {
			env = append(env, name+"_FILE="+s.in.ProviderEnvDir+"/"+name)
		}
	}
	return append(env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+s.in.SessionDSNFile)
}

func (s *start) gitHubEnvironment() []string {
	return []string{
		"GH_CONFIG_DIR=" + filepath.Join(gitHubDir, s.in.GitHubOwner), "GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=",
		"LEGION_GH_OWNERS_DIR=" + gitHubDir, "LEGION_GH_PATH=" + s.in.GH,
	}
}

func reviewEnvironment(spec runtime.SpawnSpec) []string {
	if spec.ReviewHead == "" || spec.TaskWorktree != nil && !spec.ReviewsRecordedCommits() {
		return nil
	}
	env := []string{workspace.ReviewHeadEnv + "=" + spec.ReviewHead, workspace.ReviewBaseEnv + "=" + spec.ReviewBase}
	if spec.ReviewBaseRef != "" {
		env = append(env, workspace.ReviewBaseRefEnv+"="+spec.ReviewBaseRef)
	}
	if spec.ReviewComparison != "" && spec.ReviewsRecordedCommits() {
		env = append(env, workspace.ReviewComparisonEnv+"="+spec.ReviewComparison)
	}
	if spec.ReviewCheckoutOnly {
		env = append(env, workspace.ReviewCheckoutOnlyEnv+"=1")
	}
	return env
}

func pathWith(legionDir string) string {
	entries := []string{legionDir}
	for _, entry := range strings.Split(imagePath, ":") {
		if entry != legionDir {
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, ":")
}

func (s *start) promptPath() string { return s.dir + "/" + runtime.SystemPromptFile }

type claudeStart struct {
	session string
	resume  bool
	servers map[string]claudelaunch.Server
}

func (s *start) claude() (claudeStart, error) {
	spec := s.spec
	configDir := rolestart.ClaudeConfigDir(s.slot)
	c := claudeStart{session: s.in.Session, servers: claudelaunch.MCPServers(claudeBun, claudePluginDir, configDir)}
	switch {
	case spec.ResumeSessionFile != "":
		session, err := claudelaunch.ResumeSession(configDir, spec.ResumeSessionFile)
		if err != nil {
			return claudeStart{}, err
		}
		c.session, c.resume = session, true
	case spec.ResumeSession != "":
		c.session, c.resume = spec.ResumeSession, true
	}
	if !claudelaunch.IsSessionID(c.session) {
		return claudeStart{}, fmt.Errorf("its Claude Code session id %q is not one: a fresh start needs the input's Session", c.session)
	}
	s.env = append(s.env, claudelaunch.Environment(configDir)...)
	s.env = append(s.env, claudelaunch.SessionVariable+"="+c.session, claudeRuntimeVar+"="+rolestart.ClaudeRuntimeDir)
	return c, nil
}

func (s *start) agentOrder(c claudeStart) (*shimwire.LauncherAgentOrder, error) {
	spec := s.spec
	directory := s.in.Workspace
	if task := spec.TaskWorktree; task != nil {
		dir, err := workspace.TaskDir(s.in.Workspace, task.Name)
		if err != nil {
			return nil, fmt.Errorf("its task's worktree %s: %w", task.Name, err)
		}
		directory = dir
	}
	order := shimwire.LauncherAgentOrder{
		Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: cmp.Or(spec.RoleType, string(spec.Role)),
		Directory:  directory,
		Executable: rolestart.ClaudeCodeBinary(s.stateHome, spec.Generation), Model: spec.Model,
		RoleTextFile: s.promptPath(), PluginDirs: []string{claudePluginDir},
		SkillInstaller: skillInstaller, NewTries: launcherconn.AgentNewTries, ProviderEnvDir: s.in.ProviderEnvDir,
	}
	if c.resume {
		order.Conversation = c.session
	}
	for _, name := range slices.Sorted(maps.Keys(c.servers)) {
		server := c.servers[name]
		order.ToolServers = append(order.ToolServers,
			shimwire.LauncherToolServer{Name: name, Command: server.Command, Args: server.Args, Env: maps.Clone(server.Env)})
	}
	return &order, nil
}
