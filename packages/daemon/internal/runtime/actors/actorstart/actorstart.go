// Package actorstart builds the launcher start frame of a role that runs in an Agent Substrate actor:
// the worker shim's argv, the generation's files, the agent's argv and environment, and the resume
// fields. The actor's PID 1, `legion launcher --actor`, runs the frame as a pod's launcher does. The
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// ModelToken is how an agent's model client in the actor gets the model gateway's actor token: it
// GETs `<Route>/v1/actor-token` with no credential, and the egress gateway, which inspects the
// route, puts the actor token for the model gateway's audience into the request. Route is
// `runtime.actors.token_routes.model_gateway`, an https origin. CAFile is the egress gateway's trust
// bundle that the request trusts, or empty for the system's roots.
type ModelToken struct {
	Route  string
	CAFile string
}

// Codex is what a Codex role needs beside the spec: the Codex install in the image (the image's own
// when zero), the base URL of the Responses gateway, and the model that a spec naming none runs.
type Codex struct {
	Install runtime.CodexInstall
	BaseURL string
	Model   string
}

// Input is everything one role's start frame in an actor is built from. The actors runtime fills it
// for each start; nothing in it is read from Kubernetes.
//
//   - Spec is the role's spawn spec. It must pass runtime.ValidateSpawnSpec, and its Env may set no
//     variable that the start sets itself. A task's start in a selected pod (Spec.TaskPodUID) must
//     name the actor the role runs in (ActorUID). A task's own worktree (Spec.TaskWorktree) is opened by the actor's launcher,
//     as a pod's launcher opens it.
//   - Project is the project key, LEGION_PROJECT. A spec that names its project must name this one.
//   - ActorUID is the UID of the actor the role runs in, the role's POD_UID.
//   - StopGrace is the worker shim's --stop-grace: config worker_stop_timeout_seconds, the same value
//     the actor template gives the launcher.
//   - Connect is the project's worker stream, which the worker shim dials:
//     wss://<host>:<port>/stream, the address the launcher's own stream takes
//     (transport.ValidateAddress). StreamCAFile is the CA file that the shim trusts for it,
//     LEGION_WORKER_STREAM_CA_FILE.
//   - Workspace is the issue's working directory on the actor's volume: LEGION_WORKSPACE, and the
//     agent order's directory or the parent of the task's own worktree. The controller has none.
//   - Session is the session ID that a start which resumes nothing gives its agent: a Claude Code
//     session ID (claudelaunch.NewSessionID), or an Oh My Pi session ID. Oh My Pi may start without
//     one; Claude Code may not.
//   - Legion is the legion executable in the image, and GH the gh executable, LEGION_GH_PATH.
//   - Agent is the Oh My Pi argv before its flags: [/opt/omp/bin/omp] when empty.
//   - Setup is the operator's setup command that runs before the agent, or empty.
//   - BootTimeout and RegistrationIntervals bound how long an install in the start script waits for
//     the shared cache's lock (rolestart.InstallLockWait).
//   - DaemonURL, EnvoyURL, NATSURLs, NativeNATSURLs and DispatchURL are the addresses a role is told:
//     the daemon's API, Envoy's API, its NATS servers and the native path's own servers, and Dispatch.
//   - ProviderEnvDir is the directory of the providers' variables, one file each, that the shim and
//     the agent program read, or empty. ProviderSecrets are the providers' secrets in it: the role
//     reads each by NAME_FILE there, and the generation's files leave out a spec's secret of the same
//     name, as a pod's do.
//   - GitHubOwner is the GitHub owner whose gh configuration GH_CONFIG_DIR names, under the gh
//     directory that the actor's launcher fills from the adoption, or empty for that directory.
//   - LeakCheck is the operator's leak check: when it is configured, the role runs the installed
//     public leak check with the checker of its manifest, as a pod's role does.
//   - AgentSecretsURL is the secrets broker that the role enrolls with, AGENT_SECRETS_URL, and
//     AgentSecretsKeyDir the directory that keeps the role's broker key, AGENT_SECRETS_KEY_DIR, as
//     a pod's enrolled role is told them. Both are set or neither is.
//   - DispatchBroker is config dispatch_token_broker. An enrolled role's clients trade the actor
//     token for Cipher's audience, which the actor's launcher keeps at PodTokenFile from the cipher
//     token route, at Cipher's token exchange (AGENT_SECRETS_MACHINE_IDENTITY=oidc and
//     AGENT_SECRETS_MACHINE_TOKEN_FILE, as a pod's role trades its projected token); with
//     DispatchBroker they get their Dispatch token there too (DISPATCH_TOKEN_BROKER=1).
//   - SessionDSNFile is the file of the session store's DSN. Oh My Pi and Claude Code keep their
//     sessions in the store, and the actor's launcher resumes a session only from there, so each of
//     their starts needs it.
//   - Operator are the operator's own variables for every role, NAME=value, in order.
//     PI_CONFIG_FILES names the operator's overlays, then the role's own from RoleConfigFiles
//     (config role_config_files), then each experiment arm's, and OTEL_RESOURCE_ATTRIBUTES reports
//     the arms that the start carries (rolestart.StartOverlays), as in a pod.
//   - OMPRules says that the actor's launcher writes a start's nested files (its session's
//     NestedFiles), so that an Oh My Pi role gets the rules of package omprules, as in a pod.
//   - Codex and ModelToken are a Codex role's. Codex.BaseURL is an https URL, since the actor's model
//     token goes to it.
//   - OMPModels is the operator's Oh My Pi model-routes file (config
//     runtime.actors.model_routes_file). An Oh My Pi start with it writes its own models.yml from it
//     at OMPModelsFile before Oh My Pi starts, with the ModelToken command as each provider's key;
//     one with none writes no models.yml.
type Input struct {
	Spec                  runtime.SpawnSpec
	Project               string
	ActorUID              string
	StopGrace             time.Duration
	Connect               string
	StreamCAFile          string
	Workspace             string
	Session               string
	Legion                string
	GH                    string
	Agent                 []string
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
	AgentSecretsURL       string
	AgentSecretsKeyDir    string
	DispatchBroker        bool
	SessionDSNFile        string
	Operator              []string
	RoleConfigFiles       map[claim.Role][]string
	OMPRules              bool
	Codex                 Codex
	ModelToken            ModelToken
	OMPModels             OMPModels
}

const (
	imagePath         = "/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin"
	defaultAgent      = "/opt/omp/bin/omp"
	claudeBun         = "/usr/local/bin/bun"
	claudePluginDir   = "/opt/legion/claude-envoy"
	envoyPlugin       = "/opt/legion/pi-envoy"
	skillInstaller    = "/opt/legion/bin/activate-role"
	tokenCommand      = "/usr/bin/curl"
	agentSecretsBin   = "/opt/legion/bin/agent-secrets"
	tokenCommandBound = "10"
	settingsOverlays  = rolestart.SettingsOverlaysVariable
	claudeRuntimeVar  = "XDG_RUNTIME_DIR"
	bootTokenKey      = "LEGION_BOOT_TOKEN"
	claudeMCPFile     = "claude-mcp.json"
	connectFlag       = "--connect"
	podUIDVariable    = "POD_UID"
	workspaceVariable = "LEGION_WORKSPACE"
	gitHubDir         = launcher.FixedRoot + "/" + launcher.RoleGHDir
	uvPythonRoot      = launcher.VolumeRoot + "/uv/python"
	uvCacheDir        = launcher.VolumeRoot + "/uv/cache"
	// machineIdentityVariable and machineTokenFileVariable are cipher-client's IDENTITY_VAR and
	// MACHINE_TOKEN_FILE_VAR; oidcIdentity is its IDENTITY_OIDC, whose subject is a JWT.
	machineIdentityVariable  = "AGENT_SECRETS_MACHINE_IDENTITY"
	machineTokenFileVariable = "AGENT_SECRETS_MACHINE_TOKEN_FILE"
	oidcIdentity             = "oidc"
)

// PrivateDir is where the launcher writes each generation's files, as the role sees it.
const PrivateDir = launcher.FixedRoot + "/" + launcher.RolePrivateDir

// PodTokenFile is where an enrolled role's shim reads the actor token for Cipher's audience, the
// path a pod's role reads its projected token at: the actor's launcher keeps it fresh there.
const PodTokenFile = launcher.AgentSecretsTokenDir + "/" + launcher.AgentSecretsTokenFile

var agentAdapterArgv = []string{"/usr/local/bin/node",
	"/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"}

// ImageCodex is the Codex install in the worker image.
var ImageCodex = runtime.CodexInstall{
	Binary: "/opt/legion/codex/bin/codex", Bun: "/usr/local/bin/bun", Plugin: "/opt/legion/codex-envoy",
	RoleEntry: "/opt/legion/claude-envoy/" + runtime.CodexRoleEntry,
}

// GenerationDir is the directory of the generation's files, as the role sees it.
func GenerationDir(generation uint64) string {
	return PrivateDir + "/" + shimwire.GenerationDir(generation)
}

// BootTokenFile is the file of the generation's boot token, the worker shim's --boot-token-file.
// The launcher writes it from the frame's files: it is not an input, so that it cannot name another
// place than the one the launcher writes.
func BootTokenFile(generation uint64) string {
	return GenerationDir(generation) + "/" + bootTokenKey
}

var runtimeOwned = func() map[string]bool {
	owned := rolestart.RuntimeOwned()
	for _, name := range []string{settingsOverlays, runtime.SpendAttributesVariable, transport.CAFileEnv, shimwire.WarmCodegraphEnv,
		runtime.CodexHomeVariable, machineIdentityVariable, machineTokenFileVariable, shimwire.DispatchTokenBrokerVariable} {
		owned[name] = true
	}
	for _, name := range ompPlacing {
		owned[name] = true
	}
	return owned
}()

// Frame builds the role's launcher start frame, as a pod's is built. The worker shim runs with
// --pod-safety, which puts Oh My Pi's sessions on the baseline and makes on the actor's fresh volume
// the scratch, the state home and the gh extensions directory that the role's environment names. An
// Oh My Pi role's first settings overlay is Oh My Pi's worker settings, so that the operator's, the
// role's and the arms' files win over them. The launcher warms the CodeGraph index of an agent
// program's workspace, as the shim's --warm-codegraph does for the agent it starts. Claude Code's
// plugin delivers Envoy's messages, as in a pod: Envoy's own program beside an agent program
// (shimwire.LauncherAgentOrder.Beside) waits for legion #17681.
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
	// ompExecutable is Oh My Pi's own file where the start runs it behind the install of its model
	// routes, or empty.
	ompExecutable string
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
	if runtime.Of(spec.Backend) == runtime.BackendClaude {
		spec.ResumeSessionFile = claudelaunch.RecordedTranscript(spec.ResumeSessionFile, spec.ResumeSessionID)
	}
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

	var agent []string
	claudeDir := ""
	frame := shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation,
		Claim: string(spec.Claim), TaskScope: spec.TaskScope}
	var claude claudeStart
	switch runtime.Of(spec.Backend) {
	case runtime.BackendOmp:
		if spec.AgentProgram != "" {
			agent = s.ompProgramArgv()
		} else {
			agent, err = s.ompArgv()
		}
	case runtime.BackendClaude:
		claude, err = s.claude()
		agent = claude.argv
		claudeDir = rolestart.ClaudeConfigDir(slot)
	case runtime.BackendCodex:
		agent, err = s.codexArgv()
	default:
		err = fmt.Errorf("its backend %q is not one an actor runs: Oh My Pi, Claude Code or Codex", spec.Backend)
	}
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	s.env = append(s.env, bootTokenKey+"_FILE="+BootTokenFile(spec.Generation))
	if task := spec.TaskWorktree; task != nil {
		s.env = append(s.env, workspace.TaskDefaultBranchVariable+"="+spec.DefaultBranch,
			workspace.TaskWorktreeNameVariable+"="+task.Name, workspace.TaskWorktreeHeadVariable+"="+task.Revision)
	}
	if runtime.Of(spec.Backend) == runtime.BackendOmp {
		name := runtime.OMPWorkerSettingsFile
		s.files[name] = runtime.OMPWorkerSettingsYAML
		overlays := s.dir + "/" + name
		if configured := shimwire.EnvValue(s.env, settingsOverlays); configured != "" {
			overlays += ":" + configured
		}
		s.env = append(shimwire.WithoutEnv(s.env, settingsOverlays), settingsOverlays+"="+overlays)
		s.env = append(shimwire.WithoutEnv(s.env, ompPlacing...), ompPlacement()...)
		if in.OMPRules {
			maps.Copy(s.files, omprules.Files())
		}
		if in.OMPModels.document != nil {
			if agent, err = s.withOMPModels(agent); err != nil {
				return shimwire.LauncherStart{}, err
			}
		}
	}
	if arms != "" {
		name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
		s.files[name] = arms
		s.env = append(s.env, runtime.SystemPromptArmsVariable+"="+s.dir+"/"+name)
	}
	if spec.AgentProgram != "" && runtime.Of(spec.Backend) == runtime.BackendClaude {
		agent = slices.Clone(agentAdapterArgv)
	}
	if spec.AgentProgram != "" && runtime.Of(spec.Backend) == runtime.BackendOmp {
		// A program's conversation is in the session store and only this run writes it, as a pod's is.
		s.env = append(s.env, runtime.SessionExclusiveVariable+"="+runtime.SessionExclusiveValue)
	}
	agentArgv := rolestart.StartArgv(s.stateHome, spec.Generation, spec.Plugins, claudeDir, in.Setup,
		agent, rolestart.InstallLockWait(in.BootTimeout, in.RegistrationIntervals))
	frame.Argv = append(s.shimArgv(), append([]string{"--"}, agentArgv...)...)
	frame.Files = s.files
	if spec.AgentProgram != "" {
		frame.Argv = agentArgv
		if frame.Agent, err = s.agentOrder(claude); err != nil {
			return shimwire.LauncherStart{}, err
		}
		frame.Env = s.env
		if spec.Role != claim.RoleController {
			// The controller has no workspace, so the launcher warms no CodeGraph index for it.
			frame.Env = append(frame.Env, shimwire.WarmCodegraphEnv+"=1")
		}
		return s.finished(frame)
	}
	frame.Env = append(s.env, transport.CAFileEnv+"="+in.StreamCAFile)
	if runtime.Of(spec.Backend) != runtime.BackendCodex {
		frame.ResumeFile = spec.ResumeSessionFile
		if !spec.ResumeByAgent {
			frame.ResumeSession = spec.ResumeSession
		}
	}
	if runtime.Of(spec.Backend) == runtime.BackendOmp {
		frame.AgentExecutable = cmp.Or(s.ompExecutable, agent[0])
		if frame.ResumeFile != "" {
			frame.ResumeSessionID = spec.ResumeSessionID
		}
	}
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
	case in.StopGrace <= 0:
		return spec, fmt.Errorf("its stop grace %s is not positive: it is config worker_stop_timeout_seconds", in.StopGrace)
	case in.Connect == "":
		return spec, errors.New("the input names no worker stream to connect to")
	case !filepath.IsAbs(in.StreamCAFile):
		return spec, fmt.Errorf("the worker stream's CA file %q is not an absolute path: the worker shim trusts only that file (%s)", in.StreamCAFile, transport.CAFileEnv)
	case !filepath.IsAbs(in.Legion):
		return spec, fmt.Errorf("the legion executable %q is not an absolute path", in.Legion)
	case !filepath.IsAbs(in.GH):
		return spec, fmt.Errorf("the gh executable %q is not an absolute path", in.GH)
	case spec.Role != claim.RoleController && in.Workspace == "":
		return spec, fmt.Errorf("the %s of %s has no workspace", spec.Role, spec.Issue)
	case spec.TaskPodUID != "" && spec.TaskPodUID != in.ActorUID:
		return spec, fmt.Errorf("its spec starts it in the selected pod %s, and it runs in actor %s", spec.TaskPodUID, in.ActorUID)
	case runtime.Of(spec.Backend) != runtime.BackendCodex && !filepath.IsAbs(in.SessionDSNFile):
		return spec, fmt.Errorf("the session store's DSN file %q is not an absolute path: Oh My Pi and Claude Code keep their sessions in the store, and the actor's launcher resumes a session only from there",
			in.SessionDSNFile)
	case (in.AgentSecretsURL == "") != (in.AgentSecretsKeyDir == ""):
		return spec, fmt.Errorf("the input names the secrets broker %q and the key directory %q: a role that enrolls needs both", in.AgentSecretsURL, in.AgentSecretsKeyDir)
	case in.AgentSecretsKeyDir != "" && (!filepath.IsAbs(in.AgentSecretsKeyDir) || filepath.Clean(in.AgentSecretsKeyDir) != in.AgentSecretsKeyDir):
		return spec, fmt.Errorf("the broker key directory %q is not a clean absolute path", in.AgentSecretsKeyDir)
	case spec.AgentProgram != "" && spec.AgentProgram != runtime.Backends[runtime.Of(spec.Backend)].AgentProgram:
		return spec, fmt.Errorf("its agent program %q is not the program that the launcher runs for its backend %q (%q)",
			spec.AgentProgram, runtime.Of(spec.Backend), runtime.Backends[runtime.Of(spec.Backend)].AgentProgram)
	case spec.AgentProgram != "" && spec.Role == claim.RoleController && runtime.Of(spec.Backend) != runtime.BackendOmp:
		return spec, fmt.Errorf("the %s's agent program runs on Oh My Pi only, and its backend is %q", spec.Role, runtime.Of(spec.Backend))
	case spec.AgentProgram != "" && !claim.ByCommand(spec.Role) && spec.Role != claim.RoleController:
		return spec, fmt.Errorf("the %s reads no task of its own from Dispatch, and the launcher runs only the program of these roles: %s, and the %s's",
			spec.Role, runtime.JoinRoles(claim.RolesByCommand), claim.RoleController)
	}
	if err := transport.ValidateAddress(in.Connect); err != nil {
		return spec, fmt.Errorf("its worker stream %q is not one the worker shim dials: %w", in.Connect, err)
	}
	if runtime.Of(spec.Backend) == runtime.BackendCodex {
		if u, err := url.Parse(in.Codex.BaseURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return spec, fmt.Errorf("the Responses gateway's base URL %q is not an https URL: the actor's model token goes to it", in.Codex.BaseURL)
		}
	}
	if _, ok := spec.Claim.Slot(); !ok {
		return spec, fmt.Errorf("its claim %s names no slot", spec.Claim)
	}
	for _, name := range []string{bootTokenKey, runtime.SystemPromptFile, claudeMCPFile, runtime.OMPWorkerSettingsFile,
		runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix, ompModelsStartFile} {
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

func (s *start) shimArgv() []string {
	shim := []string{s.in.Legion, "worker-shim", connectFlag, s.in.Connect, "--boot-token-file", BootTokenFile(s.spec.Generation),
		"--pod-safety", "--stop-grace", s.in.StopGrace.String()}
	if s.spec.Role != claim.RoleController {
		shim = append(shim, "--warm-codegraph")
	}
	if s.in.ProviderEnvDir != "" {
		shim = append(shim, "--provider-env-dir", s.in.ProviderEnvDir)
	}
	if s.in.AgentSecretsURL != "" {
		shim = append(shim, "--agent-secrets-key-dir", s.in.AgentSecretsKeyDir, "--pod-token-file", PodTokenFile,
			"--"+shimwire.AgentSecretsBinFlag, agentSecretsBin)
	}
	return shim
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
	add("AGENT_SECRETS_URL", s.in.AgentSecretsURL)
	add("AGENT_SECRETS_KEY_DIR", s.in.AgentSecretsKeyDir)
	if s.in.AgentSecretsURL != "" {
		env = append(env, machineIdentityVariable+"="+oidcIdentity, machineTokenFileVariable+"="+PodTokenFile)
		if s.in.DispatchBroker {
			env = append(env, shimwire.DispatchTokenBrokerVariable+"=1")
		}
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
	if runtime.Of(spec.Backend) != runtime.BackendCodex {
		env = append(env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+s.in.SessionDSNFile)
	}
	return env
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

// ompAgent is Oh My Pi's own argv: the input's, or the image's.
func (s *start) ompAgent() []string {
	if len(s.in.Agent) == 0 {
		return []string{defaultAgent}
	}
	return slices.Clone(s.in.Agent)
}

// ompExtensions are the extensions that an Oh My Pi role loads: Envoy's and Legion's plugins, from the generation's
// install where the spec names plugins, and the rules of package omprules where the actor's launcher writes them.
func (s *start) ompExtensions() []string {
	envoy, legion := envoyPlugin, launcher.PiLegionRoot
	if s.spec.Plugins != nil {
		generation := rolestart.PluginGenDir(s.stateHome, s.spec.Generation)
		envoy, legion = generation+"/node_modules/@sjawhar/pi-envoy", generation+"/node_modules/@sjawhar/pi-legion"
	}
	extensions := []string{"--extension", envoy, "--extension", legion}
	if s.in.OMPRules {
		extensions = append(extensions, "--extension", s.dir+"/"+omprules.Dir)
	}
	return extensions
}

// ompProgramArgv is Oh My Pi as the agent program of a role that acp_roles names, which the launcher speaks ACP to,
// as a pod's: Oh My Pi in its acp mode with the extensions of the old way. The launcher's order names the model, the
// role text and the conversation (agentOrder).
func (s *start) ompProgramArgv() []string {
	return slices.Concat(s.ompAgent(), []string{"acp"}, s.ompExtensions())
}

// ompConversation is the conversation that an Oh My Pi program opens, as a pod's does: none for a new start, where
// the program opens a new one; the conversation of a run of the new way (ResumeSession); and else the session that
// the claim recorded, by its ID or the ID that its file's name gives. A recorded session that gives no ID that an
// ACP load can take is refused.
func (s *start) ompConversation() (string, error) {
	spec := s.spec
	if spec.ResumeSession != "" {
		return spec.ResumeSession, nil
	}
	if spec.ResumeSessionFile == "" {
		return "", nil
	}
	id, source := spec.ResumeSessionID, "the session id its claim recorded"
	if id == "" {
		source = "the session id the name of " + spec.ResumeSessionFile + " gives"
		for _, hold := range supervise.RecordedHolds("", spec.ResumeSessionFile) {
			if hold.Kind == supervise.HoldFileID {
				id = hold.Name
			}
		}
	}
	if id == "" {
		return "", fmt.Errorf("the recorded session %s gives no session id to resume by: its name is not an Oh My Pi session file's, <timestamp>_<id>.jsonl",
			spec.ResumeSessionFile)
	}
	if fault := sessionIDFault(id); fault != "" {
		return "", fmt.Errorf("%s, %+q, %s: no load of the conversation can name it", source, id, fault)
	}
	return id, nil
}

func (s *start) ompArgv() ([]string, error) {
	spec := s.spec
	argv := append(s.ompAgent(), s.ompExtensions()...)
	argv = append(argv, "--model", spec.OhMyPiModel())
	resumed, named := true, true
	switch {
	case spec.ResumeSession != "":
		argv = append(argv, "--resume="+spec.ResumeSession)
	case spec.ResumeSessionFile != "" && spec.ResumeSessionID != "":
		if fault := sessionIDFault(spec.ResumeSessionID); fault != "" {
			return nil, fmt.Errorf("the session id its claim recorded, %+q, %s: no `--resume <id>` can pass it", spec.ResumeSessionID, fault)
		}
		argv = append(argv, "--resume", spec.ResumeSessionID)
	case spec.ResumeSessionFile != "":
		argv = append(argv, "--resume="+spec.ResumeSessionFile)
	case s.in.Session != "":
		if fault := sessionIDFault(s.in.Session); fault != "" {
			return nil, fmt.Errorf("the session id %+q chosen for it %s", s.in.Session, fault)
		}
		argv = append(argv, "--session-id", s.in.Session)
		resumed = false
	default:
		resumed, named = false, false
	}
	if resumed {
		argv = append(argv, "--resume-in-cwd")
	}
	if named {
		s.env = append(s.env, runtime.SessionExclusiveVariable+"="+runtime.SessionExclusiveValue)
	}
	return append(argv, "--mode", "rpc", "--append-system-prompt", s.promptPath()), nil
}

func sessionIDFault(id string) string {
	switch {
	case strings.HasPrefix(id, "-"):
		return "begins with -, which an argument parser reads as a flag"
	case strings.ContainsFunc(id, unicode.IsSpace):
		return "holds white space"
	case strings.ContainsFunc(id, unicode.IsControl):
		return "holds a control character"
	}
	return ""
}

type claudeStart struct {
	argv    []string
	session string
	resume  bool
	servers map[string]claudelaunch.Server
}

func (s *start) claude() (claudeStart, error) {
	spec := s.spec
	configDir := rolestart.ClaudeConfigDir(s.slot)
	mcp, err := claudelaunch.MCPConfig(claudeBun, claudePluginDir, configDir)
	if err != nil {
		return claudeStart{}, fmt.Errorf("its Claude Code MCP configuration: %w", err)
	}
	c := claudeStart{session: s.in.Session, servers: claudelaunch.MCPServers(claudeBun, claudePluginDir, configDir)}
	switch {
	case spec.ResumeSessionFile != "":
		if c.session, err = claudelaunch.ResumeSession(configDir, spec.ResumeSessionFile); err != nil {
			return claudeStart{}, err
		}
		c.resume = true
	case spec.ResumeSession != "" && spec.AgentProgram == "":
		return claudeStart{}, fmt.Errorf("a Claude Code claim resumes its session from its recorded transcript, never by the session id %s alone", spec.ResumeSession)
	case spec.ResumeSession != "":
		c.session, c.resume = spec.ResumeSession, true
	}
	if !claudelaunch.IsSessionID(c.session) {
		return claudeStart{}, fmt.Errorf("its Claude Code session id %q is not one: a fresh start needs the input's Session", c.session)
	}
	s.files[claudeMCPFile] = string(mcp)
	c.argv = claudelaunch.Argv(
		claudelaunch.Paths{Legion: s.in.Legion, Claude: rolestart.ClaudeCodeBinary(s.stateHome, spec.Generation), PluginDir: claudePluginDir},
		claudelaunch.Args{Role: spec.Role, MCPConfig: s.dir + "/" + claudeMCPFile, Session: c.session, Resume: c.resume,
			PromptFile: s.promptPath(), Model: spec.Model})
	s.env = append(s.env, claudelaunch.Environment(configDir)...)
	s.env = append(s.env, claudelaunch.SessionVariable+"="+c.session, claudeRuntimeVar+"="+rolestart.ClaudeRuntimeDir)
	return c, nil
}

// ModelTokenAuth is the model-gateway token command that Codex's model client runs: curl GETs the
// route's token path over HTTPS only, follows no redirect, trusts CAFile where it is set, and prints
// the route's answer as it is.
func ModelTokenAuth(token ModelToken) (runtime.CodexAuth, error) {
	u, err := url.Parse(token.Route)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawPath != "" ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(token.Route, "#") {
		return runtime.CodexAuth{}, fmt.Errorf("the model gateway's token route %q is not an https origin: https://<host>[:port], with no path, no query and no fragment", token.Route)
	}
	if token.CAFile != "" && !filepath.IsAbs(token.CAFile) {
		return runtime.CodexAuth{}, fmt.Errorf("the token route's CA file %q is not an absolute path", token.CAFile)
	}
	args := []string{"--fail", "--silent", "--show-error", "--proto", "=https", "--max-redirs", "0", "--max-time", tokenCommandBound}
	if token.CAFile != "" {
		args = append(args, "--cacert", token.CAFile)
	}
	return runtime.CodexAuth{Command: tokenCommand, Args: append(args, token.Route+launcher.ActorTokenPath)}, nil
}

func (s *start) codexArgv() ([]string, error) {
	spec := s.spec
	install := s.in.Codex.Install
	if install == (runtime.CodexInstall{}) {
		install = ImageCodex
	}
	auth, err := ModelTokenAuth(s.in.ModelToken)
	if err != nil {
		return nil, err
	}
	model, err := runtime.ResolveCodexModel(s.in.Codex.BaseURL, cmp.Or(spec.Model, s.in.Codex.Model))
	if err != nil {
		return nil, err
	}
	root := filepath.Join(s.stateHome, "codex", string(spec.Claim))
	home, err := runtime.CodexHome(root, spec)
	if err != nil {
		return nil, err
	}
	located, err := workspace.Location(rolestart.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return nil, err
	}
	work := filepath.Join(root, "work")
	roots := []string{filepath.Join(located.Clone, ".git"), filepath.Join(located.Clone, ".jj"), filepath.Dir(located.Dir), work}
	s.env = slices.DeleteFunc(s.env, func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return runtime.ReplacedByCodex(name)
	})
	s.env = append(s.env, install.Environment(home, s.promptPath(), spec)...)
	s.env = append(s.env, runtime.CodexWorkDirectoryVariable+"="+work)
	return install.ArgvWith(s.in.Legion, s.in.Codex.BaseURL, model, s.promptPath(), auth, roots...), nil
}

// agentOrder is the launcher's order to run the role's agent program: in the role's workspace, or its task's
// worktree, and for the controller, which has no workspace, in the tree root where its actor's adoption puts it.
// Claude Code runs behind its adapter with Legion's plugin, and Oh My Pi with the model and conversation that its
// order names.
func (s *start) agentOrder(c claudeStart) (*shimwire.LauncherAgentOrder, error) {
	spec := s.spec
	directory := s.in.Workspace
	if spec.Role == claim.RoleController {
		directory = rolestart.TreeRoot
	}
	if task := spec.TaskWorktree; task != nil {
		dir, err := workspace.TaskDir(s.in.Workspace, task.Name)
		if err != nil {
			return nil, fmt.Errorf("its task's worktree %s: %w", task.Name, err)
		}
		directory = dir
	}
	order := shimwire.LauncherAgentOrder{
		Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: cmp.Or(spec.RoleType, string(spec.Role)),
		Directory:      directory,
		RoleTextFile:   s.promptPath(),
		SkillInstaller: skillInstaller, NewTries: launcherconn.AgentNewTries, ProviderEnvDir: s.in.ProviderEnvDir,
	}
	if runtime.Of(spec.Backend) == runtime.BackendOmp {
		conversation, err := s.ompConversation()
		if err != nil {
			return nil, err
		}
		order.Executable, order.Model, order.Conversation = s.ompAgent()[0], spec.OhMyPiModel(), conversation
		return &order, nil
	}
	order.Executable, order.Model = rolestart.ClaudeCodeBinary(s.stateHome, spec.Generation), spec.Model
	order.PluginDirs = []string{claudePluginDir}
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
