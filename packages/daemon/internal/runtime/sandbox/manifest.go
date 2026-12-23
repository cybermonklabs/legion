package sandbox

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const initContainer = "workspace-init"

const (
	provisionVolume             = "provision"
	tempVolume                  = "tmp"
	configVolume                = "config"
	providersVolume             = "providers"
	roleHomesVolume             = "role-homes"
	roleProbeVolume             = "role-probe"
	testPGVolume                = "testpg"
	workloadIdentityTokenVolume = "workload-identity-token"
	sessionWriterTokenVolume    = "session-writer-token"
)

const (
	agentSecretsTokenVolume    = "agent-secrets-token"
	agentSecretsExchangeVolume = "agent-secrets-exchange"
)

const (
	// Legion's pods share the general nodes, so the runtime gives no pod a selector or toleration
	// of poolKey, and configure refuses a configured selector that names it.
	poolKey = "legion.dev/pool"
	gvisor  = "gvisor"
)

// GKE puts a `cloud.google.com/compute-class=<class>:NoSchedule` taint on a custom ComputeClass's
// nodes, which a microVM pod tolerates itself: the RuntimeClass the microvm block names adds the
// sandbox's own toleration, not the class's.
const computeClassKey = "cloud.google.com/compute-class"

// Guest memory, in MiB, that a Kata microVM guest boots with before its container's limit is added.
const kataDefaultMemoryAnnotation = "io.katacontainers.config.hypervisor.default_memory"

// safeToEvictAnnotation is the Cluster Autoscaler key; GKE Autopilot honours it set to "false" as a
// request for extended-duration protection. An issue pod whose cpu or memory request is below its
// limit carries it not at all, so Autopilot gives it no node of its own: it shares a node
// and bursts.
const (
	doNotDisruptAnnotation = "karpenter.sh/do-not-disrupt"
	safeToEvictAnnotation  = "cluster-autoscaler.kubernetes.io/safe-to-evict"
)

const podUser = 1000

// runtimeOwned are the variables reserved for the runtime, which a launch spec and the operator's
// pod may not set. DISPATCH_TOKEN_FILE stays owned under dispatch_token_broker, since a launch into
// a kept pod without an exchange identity carries the transition token behind it. Claude Code's
// configuration-directory and cron variables and claudelaunch.SessionVariable are owned in every
// pod: an operator that could place a Claude Code worker's configuration directory, let the clock
// prompt it or name another session for its launcher to keep would be undoing the launch. The rest
// of Claude Code's own variables stay the operator's to set. runtime.SessionExclusiveVariable is
// owned in every pod: an operator that could set it could turn off what holds a resumed role to the
// session the daemon recorded.
var runtimeOwned = func() map[string]bool {
	owned := map[string]bool{
		workspace.CheckoutLaunchEnv:    true,
		runtime.SessionRequestVariable: true, runtime.SessionAttemptVariable: true,
		runtime.IssueModeVariable: true, runtime.RunEpochVariable: true, runtime.ModeEpochVariable: true,
		"LEGION_TREE": true, "LEGION_ISSUE": true, "LEGION_ISSUE_TRAILER": true, "LEGION_ROLE": true, "LEGION_CONTROLLER": true,
		"LEGION_GENERATION": true, "LEGION_PROJECT": true, "LEGION_DAEMON_URL": true,
		"LEGION_STATE_DIR": true, "LEGION_WORKSPACE": true, "ENVOY_NATS_URL": true, "ENVOY_URL": true,
		"DISPATCH_URL": true, "GH_CONFIG_DIR": true, "GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_HOST": true,
		"LEGION_GH_OWNERS_DIR": true, "LEGION_GH_PATH": true,
		"PATH": true, "PI_SHELL_PREFIX": true, "GIT_TERMINAL_PROMPT": true, leakguard.CheckVar: true, leakguard.CheckerVar: true,
		"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true,
		"TMPDIR": true, "GOCACHE": true, "GOMODCACHE": true, "BUN_INSTALL_CACHE_DIR": true,
		"POD_UID": true, bootTokenKey + "_FILE": true, dispatchTokenKey + "_FILE": true,
		"AGENT_SECRETS_URL": true, "AGENT_SECRETS_KEY_DIR": true, slackChannelsVariable: true,
		"UV_PYTHON_INSTALL_DIR": true, "UV_CACHE_DIR": true, "UV_LINK_MODE": true,
		"CLAUDE_CONFIG_DIR": true, "CLAUDE_CODE_DISABLE_CRON": true,
		claudelaunch.SessionVariable: true, ompsessions.StorageVariable: true, ompsessions.DSNFileVariable: true,
		// Owned in every pod so a spec or operator pod env cannot point tests at another server.
		launcher.TestPGVariable:          true,
		runtime.SessionExclusiveVariable: true,
		runtime.SystemPromptArmsVariable: true,
	}
	// Keep the published Git environment names reserved even when a launch no longer emits them.
	// The shared configuration and the optional recorded-object reader own their inputs.
	for _, name := range []string{
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_KEY_9", "GIT_CONFIG_VALUE_9", "GIT_CONFIG_KEY_10", "GIT_CONFIG_VALUE_10",
		"GIT_CONFIG_KEY_11", "GIT_CONFIG_VALUE_11", "GIT_CONFIG_KEY_12", "GIT_CONFIG_VALUE_12",
	} {
		owned[name] = true
	}
	for _, entry := range GitConfigEnv() {
		owned[entry.Name] = true
	}
	owned[workspace.ReviewHeadEnv] = true
	owned[workspace.ReviewBaseEnv] = true
	owned[workspace.ReviewGitExecEnv] = true
	return owned
}()

// composed are the variables the operator's pod env may set and the runtime composes for each role,
// while a launch spec may not set them. A spec's own pair would be a second pair of that name in
// the process's environment, where the C library's lookup answers with the first, so the value the
// runtime composed could go unread — and for the spend attributes the runtime's pairs are written
// last on purpose. Oh My Pi refuses to start on a settings overlay whose file is not there, so a
// spec's own value could start a role on a file its pod lacks.
var composed = map[string]string{
	settingsOverlays:                "the runtime composes in every pod from the operator's own overlays and the role's own (role_config_files)",
	runtime.SpendAttributesVariable: "the runtime composes in every pod from the operator's own attributes and the launch's issue and role",
}

// runtimeOwned, composed, exchangeOwned and brokerOwned never change after init, so each union
// specOwned returns is built once at init rather than per launch.
var runtimeOwnedOrComposed = func() map[string]bool {
	names := maps.Clone(runtimeOwned)
	for name := range composed {
		names[name] = true
	}
	return names
}()

// Kept out of runtimeOwned so deployments that name no exchange audience leave these variables to
// the operator's pod env and launch specs.
var exchangeOwned = map[string]bool{machineIdentityVariable: true, machineTokenFileVariable: true}

var runtimeOwnedComposedOrExchange = func() map[string]bool {
	names := maps.Clone(runtimeOwnedOrComposed)
	maps.Copy(names, exchangeOwned)
	return names
}()

// Kept out of runtimeOwned so a deployment that does not set dispatch_token_broker leaves the
// variable to the operator's pod env and launch specs. It is no handed address: a role started
// under another value holds its credential for its life and is never relaunched for it.
var brokerOwned = map[string]bool{shimwire.DispatchTokenBrokerVariable: true}

var runtimeOwnedComposedExchangeOrBroker = func() map[string]bool {
	names := maps.Clone(runtimeOwnedComposedOrExchange)
	maps.Copy(names, brokerOwned)
	return names
}()

// launcherOwned are the variables the pod's launcher sets itself on every role it starts, and no
// runtime does: leakguard.BytecodeCheckerVar, the bytecode pair of the shared leak check its
// install built (internal/launcher's bytecodeCheckerEnv), which it sets over whatever a start
// command or the container carried, and takes out where it built none. podVariables names each, so
// CheckPod refuses it in runtime.kubernetes.pod.env and as a provider key, which the shim exports
// into the agent's environment after the launcher's own and so would replace the launcher's
// value. It stays out of runtimeOwned and specOwned, as probeOwned does, since no worker container
// carries it as the runtime builds it; a spec's own value is taken out by the launcher before the
// role starts.
var launcherOwned = map[string]bool{leakguard.BytecodeCheckerVar: true}

func (r *Runtime) specOwned() map[string]bool {
	switch exchangeOf(r.agentSecrets, r.dispatch.Broker) {
	case ExchangeAndBroker:
		return runtimeOwnedComposedExchangeOrBroker
	case ExchangeIdentity:
		return runtimeOwnedComposedOrExchange
	}
	return runtimeOwnedOrComposed
}

// Told the controller alone, comma-joined and set even when empty, so no other value stands in for
// the project's channels.
const slackChannelsVariable = "LEGION_SLACK_CHANNELS"

const (
	machineIdentityVariable  = "AGENT_SECRETS_MACHINE_IDENTITY"
	machineTokenFileVariable = "AGENT_SECRETS_MACHINE_TOKEN_FILE"
	kubernetesIdentity       = "kubernetes"
)

// Deliberately not the launcher package's DSN constant: the deployment pins the daemon and the
// worker image apart, so the daemon cannot know which database the image's server holds.
// `postgres` is the one database every image's server leaves standing; a launcher that creates a
// database of its own replaces this value in every generation it starts.
const testPGStartDSN = "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable"

// The runtime sets both under either database store and the pod baseline sets the first to file
// otherwise, so neither is ever the operator's or a provider key's to set.
var sessionStoreVariables = []string{ompsessions.StorageVariable, ompsessions.DSNFileVariable}

// Mounted under ompsessions.DSNFileName, the variable whose `_FILE` pointer names it,
// OMP_SESSION_SQL_DSN_FILE, so the shim, which skips a file whose pointer its environment carries,
// never exports the URL into Oh My Pi's environment whatever the Secret's key is called.
const providersDSNFile = ProvidersDir + "/" + ompsessions.DSNFileName

// All three flags are required, so a launcher carrying them marks a pod as created under
// cloudsql-iam.
var sessionProxyFlagNames = [3]string{"--session-instance", "--session-database", "--session-user"}

// Optional and omitted rather than passed empty so pods that sign in as themselves do not drift.
const sessionProxyAccountFlag = "--session-impersonate-service-account"

// Optional and omitted rather than passed empty so pods without a writer audience do not drift.
const sessionWriterAudienceFlag = "--session-writer-audience"

// Volumes the operator may not claim. agentSecretsExchangeVolume is reserved only when exchange is
// set so deployments without an exchange audience keep that name for the operator; the other
// optional features' volumes stay reserved unconditionally.
func legionVolumeNames(roles []claim.Role, exchange bool) []string {
	names := []string{
		issueVolume, provisionVolume, tempVolume, configVolume, providersVolume, agentSecretsTokenVolume, workloadIdentityTokenVolume,
		sessionWriterTokenVolume, roleHomesVolume, roleProbeVolume, testPGVolume, vwsVolume, vwsDiskVolume, vwsGitCacheVolume,
	}
	if exchange {
		names = append(names, agentSecretsExchangeVolume)
	}
	for _, role := range roles {
		for _, prefix := range claim.SlotVolumePrefixes {
			names = append(names, roleVolume(prefix, role))
		}
	}
	slices.Sort(names)
	return names
}

// Boot checks cannot know future plans' numbered agents, so operator volumes matching
// `<prefix>-<agent>` could collide with a slot volume when a pod is built.
func agentSlotVolumeForm(name string, roles []claim.Role) (string, claim.Agent) {
	for _, prefix := range claim.SlotVolumePrefixes {
		agent, ok := strings.CutPrefix(name, prefix+"-")
		if !ok {
			continue
		}
		if _, numbered := claim.NumberedAgentRole(agent, roles); numbered {
			return prefix, claim.Agent(agent)
		}
	}
	return "", ""
}

// Operator mounts may be neither at, under, nor above any of these paths. AgentSecretsExchangeDir is
// reserved only when exchange is set so deployments without an exchange audience keep it.
func legionMountPaths(exchange bool) []string {
	paths := []string{
		TreeRoot, LauncherDir, LauncherPrivateDir, StateDir, xdgConfigHome, ProvidersDir,
		AgentSecretsKeyDir, AgentSecretsTokenDir, GHConfigDir, RolesDir, HomeMountsDir, RoleProbeDir,
		ControllerWorkloadIdentityDir, TestPGLogFile, VWSRoot,
	}
	if exchange {
		paths = append(paths, AgentSecretsExchangeDir)
	}
	slices.Sort(paths)
	return paths
}

// Directories each role's namespace covers with its own filesystems while carrying back mounts
// underneath them: operator mounts may sit under one, not at or above it. role-init resolves
// symlinks before covering, so CheckPod compares through the worker image's symlinks too.
var roleNamespacePaths = []string{"/dev/shm", "/run/lock", "/tmp", "/var/tmp"}

// Paths each role's namespace replaces without carrying mounts back, /proc in a gVisor pod alone (a
// microVM pod's role keeps the container's /proc): an operator mount at, under or above one would
// vanish from every role, so CheckPod refuses a mount in any of those places.
var roleReplacedPaths = []string{"/dev/mqueue", "/dev/ptmx", "/dev/pts", "/proc"}

// launch is one relaunch's inputs, checked and resolved before anything touches the cluster.
type launch struct {
	spec     runtime.SpawnSpec
	checkout workspace.Checkout
	podKey   string
	name     string
	kind     podKind
	// Nil for a gVisor pod; ignored when starting a role in a kept pod.
	microVM *MicroVM
	// Nil for a checkout pod: an issue pod that runs in a microVM where the virtual block names its
	// issue or repository (SandboxConfig.VirtualWorkspace) is built to mount a virtual workspace.
	virtual *Virtual
	// The kind's roles and, for an issue pod, the slots issueSlots adds.
	roles []claim.Role
	// The role of each plan agent that gets a slot, by its name: it picks the App the slot holds
	// until a claim of that agent runs there.
	agentRoles map[claim.Agent]claim.Role
	// workspace is the launchers' working directory (podKind.prepare): an issue pod's workspace,
	// which workspace-init provisions on the issue's volume (WorkspaceDir) and which every role of
	// the pod is told as LEGION_WORKSPACE, or the root of the controller's own volume, TreeRoot.
	workspace string
	// secrets are the claim's launch credentials, each reaching the agent as a `<NAME>_FILE`
	// pointer into its generation's private directory: the boot token, the spec's but the providers
	// Secret's own (Options.ProvidersSecrets, which the runtime points at the providers mount
	// whatever the spec carries), and any Dispatch token the launch carries, which prepare and
	// relaunch's dispatchCredential decide.
	secrets map[string]string
	// prompt is the launch's composed system prompt (runtime.ComposeLaunchPrompt), which reaches the agent
	// as a file and never as an argv string: launcherCommand carries it in the start command's Files
	// (systemPromptPath says where the launcher writes it and who can read it).
	prompt     string
	promptArms string
	// cacheURL is the address of the issue's repository's cache (cacheURL, set by prepare for every
	// pod but the controller's and a virtual workspace's), which workspace-init is told.
	cacheURL string
	// gitCacheURL is the issue's repository's address on the git cache (gitCacheRepository), set by
	// prepare for a pod that mounts a virtual workspace alone, which reads no repository cache: its
	// vws sidecar and workspace-init read the repository from it.
	gitCacheURL string
	// Each role's own sorted owner directories of its gh bundle, which its gh volume projects;
	// gitHubDefault is the owner whose directory every role holds and is every agent's
	// GH_CONFIG_DIR.
	gitHubDirs    map[claim.Role][]string
	gitHubDefault string
	// gitHubCredential tells a capable launcher in a kept pod what its gh projection must hold.
	gitHubCredential *shimwire.LauncherGitHubCredential
	gh               string
	claude           claudeInputs
	// Zero for Claude Code launches and any launch that trades nothing.
	omp ompInputs
	// Nil when this launch builds the pod itself.
	kept *keptPod
	// gatewayMark is the gateway-class mark and fencing counter the launch decided for its pod
	// template: the create of its Sandbox's from a read of its target (readGatewayMark), and its
	// own template's by decideMark's rule over a read of the Sandbox (writeLaunchTemplate),
	// rendered by podTemplate on the template's metadata alone.
	gatewayMark gatewayMark
}

// gatewayMark is the gateway-class label and fencing counter rendered on a pod template
// (podTemplate): high adds labelGatewayClass=gatewayClassHigh, and seq is the decimal value of
// gatewayClassSeqAnnotation (0 for an issue key with no record, 1 or more for a recorded issue, and
// the running daemon's boot id for the project controller's pod).
type gatewayMark struct {
	high bool
	seq  int64
}

// reviewRole is whether the launch's role is a review role on its issue: the reviewer, or a role of
// type review the deployment or the issue's plan defines (the plan's type decides for a name both
// define), by the spec's one answer of whether the role commits in its phase
// (runtime.SpawnSpec.PhaseCommits), which prepare refuses a spec without. Such a role is told the
// recorded commits it reviews (issuePod.agentEnv) and starts only in a pod whose role-init prepares
// them (reviewRoleAwaitsCommits).
func (l launch) reviewRole() bool {
	return l.spec.PhaseCommits.Known && plan.ReviewWorker(l.spec.Role, l.spec.PhaseCommits.Commits)
}

// workingDir is the launchers' container's working directory: the workspace, but TreeRoot for a
// pod that mounts a virtual workspace, where a launcher working in the overlay would hold it busy
// for the pod's life.
func (l launch) workingDir() string {
	if l.virtual != nil {
		return TreeRoot
	}
	return l.workspace
}

// keepWorkspace points a launch that keeps an issue pod at the workspace that pod was built with,
// virtual or a checkout, which a change of the virtual block since then does not move.
func (l *launch) keepWorkspace() error {
	if _, issue := l.kind.(issuePod); !issue || l.kept.virtual == (l.virtual != nil) {
		return nil
	}
	dir, err := issueWorkspaceDir(l.spec.Repository, l.spec.Issue, l.kept.virtual)
	if err != nil {
		return err
	}
	l.workspace = dir
	return nil
}

// keptPod is what a live pod a launch keeps was built with, for the one role that launch starts in
// it. A pod that has drifted from the configuration is not replaced by the launch that finds it but
// by an update round or a release, so the launch starts its role as that pod was built: the role
// runs degraded until the pod is replaced, and can still answer a round, which a process that
// refused to start could not.
type keptPod struct {
	enrolled bool
	trades   bool
	// Whole PI_CONFIG_FILES for this role in order, filtered to files the pod holds because Oh My Pi
	// refuses to start on missing entries.
	told []string
	// Unit arms whose every file is in told, in unit order, for spend attributes.
	carried []runtime.Variant
	leftOut []string
	// Unit arms missing from carried; the role is still told the arm's files that the pod holds.
	notCarried     []string
	overlaysRecord overlayRecordState
	checker        string
	// recorded is whether the pod records a checker at all; a pod that records none was built
	// under no setting, or by a daemon before the record.
	recorded bool
	// virtual is whether the pod mounts a virtual workspace, as its template's labelWorkspace says.
	virtual bool
}

// Records the leak-check manifest digest a pod was built under. A pod's install is made once at
// its image's pin, so a kept pod after a pin update still holds the old install; telling its role
// the new digest would prevent any agent from starting until the pod is replaced.
const leakCheckerAnnotation = "legion.dev/leak-checker-manifest-sha256"

func (l launch) leakChecker(r *Runtime) string {
	if l.kept != nil {
		return l.kept.checker
	}
	return r.leakCheck.ManifestSHA256
}

// Records the PI_CONFIG_FILES entries a pod was built with so kept-pod launches use them rather
// than newer config entries the pod may lack. Excluded from pod shape and drift checks so overlay
// changes alone do not replace pods.
const settingsOverlaysAnnotation = "legion.dev/settings-overlays"

// Roles has a key for each role of the pod's kind, so a role that is told nothing reads apart from
// a role the record does not know. Arms stand under no role, because the arms a launch runs in are
// its unit's. Every list is written, an empty one as `[]`, so equal configurations encode alike.
type overlayRecord struct {
	Roles map[claim.Role]roleOverlayRecord `json:"roles"`
	Arms  []string                         `json:"arms"`
}

type roleOverlayRecord struct {
	Operator []string `json:"operator"`
	Own      []string `json:"own"`
}

type overlayRecordState string

const (
	overlaysRecorded   overlayRecordState = "recorded"
	overlaysUnrecorded overlayRecordState = "none"
	// Treated as a pod with no record.
	overlaysUnreadable overlayRecordState = "unreadable"
)

func (r *Runtime) settingsOverlaysRecord(roles []claim.Role) string {
	operator := recordList(r.operatorOverlays())
	record := overlayRecord{Roles: make(map[claim.Role]roleOverlayRecord, len(roles)), Arms: recordList(r.variantFiles)}
	for _, role := range roles {
		record.Roles[role] = roleOverlayRecord{Operator: operator, Own: recordList(r.roleConfigFiles[role])}
	}
	// Unreachable, since every field is a string; were it to happen, the pod is built with no
	// record, which a launch that keeps it reads as one made before the record existed.
	encoded, err := json.Marshal(record)
	if err != nil {
		r.log.Error("sandbox runtime: the settings overlays record cannot be encoded; the pod is built with none", "error", err)
		return ""
	}
	return string(encoded)
}

// Ensures encoding/json writes [] instead of null so equal configurations encode alike.
func recordList(files []string) []string {
	if files == nil {
		return []string{}
	}
	return files
}

// A launch reads a missing or an unreadable record as a pod with no record, not as a template it
// cannot read, since no pod is replaced for its record.
func recordedOverlays(annotations map[string]string, role claim.Role) (entries roleOverlayRecord, arms []string, state overlayRecordState, err error) {
	raw, written := annotations[settingsOverlaysAnnotation]
	if !written {
		return roleOverlayRecord{}, nil, overlaysUnrecorded, nil
	}
	var record overlayRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return roleOverlayRecord{}, nil, overlaysUnreadable, err
	}
	entries, named := record.Roles[role]
	if !named {
		return roleOverlayRecord{}, nil, overlaysUnreadable, fmt.Errorf("the record holds no key for the role %s", role)
	}
	return entries, record.Arms, overlaysRecorded, nil
}

// enrollsIn is the one decision whether a generation of role holds the secrets broker, which its
// argv, its environment, the record of what it was handed and an observation all read, so they
// cannot disagree. A nil pod is a launch that builds the pod itself. A role in a kept pod that
// carries no enrollment is told of none, so moving the broker's URL never repoints that role
// mid-turn. Neither a kubelet nor an admission webhook takes a volume off a pod, so the stored
// template and the live pod read the same enrollment.
func (r *Runtime) enrollsIn(pod *corev1.PodSpec, role claim.Role) bool {
	return r.agentSecrets != nil && (pod == nil || carriesEnrollment(*pod, role))
}

func (l launch) enrolls(r *Runtime) bool {
	if l.kept != nil {
		return l.kept.enrolled
	}
	return r.enrollsIn(nil, l.spec.Role)
}

// One selection drives projections, mounts, launch credentials and drift detection: every
// enrolled pod carries the exchange identity where the deployment names an exchange audience.
func (r *Runtime) exchangeIn() bool {
	return r.agentSecrets != nil && r.agentSecrets.ExchangeAudience != ""
}

// A nil pod means a new pod built from current config. A kept pod without the exchange token is
// told no identity so broker clients keep their existing credential rather than failing on a
// missing token file until the update round replaces the pod.
func (r *Runtime) tradesIn(pod *corev1.PodSpec, role claim.Role) bool {
	return r.enrollsIn(pod, role) && r.exchangeIn() && (pod == nil || carriesExchangeIdentity(*pod, r.agentSecrets))
}

func (l launch) trades(r *Runtime) bool {
	if l.kept != nil {
		return l.kept.trades
	}
	return r.tradesIn(nil, l.spec.Role)
}

func (r *Runtime) dispatchBrokered() bool {
	return r.dispatch.Broker && r.exchangeIn()
}

func (l launch) brokersDispatch(r *Runtime) bool {
	return r.dispatchBrokered() && l.trades(r)
}

// For a kept pod, files is the whole PI_CONFIG_FILES including operator entries; for a new pod, it
// is the role and variant overlays appended after the operator's. carried names the arms whose
// every file is present, used in spend attributes so model calls record which arms actually ran.
// A role the plan of the launch's issue defines takes none of the settings the deployment keys by
// its name (runtime.SpawnSpec.OwnConfigFiles), so it names none of the overlays role_config_files
// names for a deployment role of that name, whether the launch keeps a pod (keptOverlays) or builds
// one.
func (l launch) overlays(r *Runtime) (files []string, carried []runtime.Variant) {
	if l.kept != nil {
		return l.kept.told, l.kept.carried
	}
	return withVariantOverlays(l.spec.OwnConfigFiles(r.roleConfigFiles), runtime.VariantOverlays(l.spec.Variants)), l.spec.Variants
}

// Variant overlays follow own because later entries outrank earlier ones.
func withVariantOverlays(own, variants []string) []string {
	if len(variants) == 0 {
		return own
	}
	return slices.Concat(own, variants)
}

// claudeInputs are resolved once in prepare so the agent command and launcher files name the same
// session and MCP document however often either is rebuilt.
type claudeInputs struct {
	legion  string
	session string
	resume  bool
	mcp     string
}

// ompInputs holds the session ID chosen once in prepare (and cleared for kept pods that do not
// trade) so agent argv and daemon session registration agree. Kept zero when not trading because
// older worker images lack --session-id and refuse unknown flags.
type ompInputs struct {
	session string
	// False for spec.ResumeSession resumes, which agentArgv passes as --resume=<id> directly.
	resume bool
}

func reservedFreshSession(spec runtime.SpawnSpec) string {
	if spec.ResumeSession != "" || spec.ResumeSessionFile != "" {
		return ""
	}
	return spec.Session.SessionID
}

// Uses supervise.RecordedHolds so the resumed ID matches the hold already recorded on the claim.
// Invalid IDs are refused later in ompResumeRefusal once relaunch knows whether the kept pod
// trades.
func ompSessionOf(spec runtime.SpawnSpec) (ompInputs, error) {
	if spec.ResumeSession != "" {
		return ompInputs{session: spec.ResumeSession}, nil
	}
	if spec.ResumeSessionFile == "" {
		if reserved := reservedFreshSession(spec); reserved != "" {
			return ompInputs{session: reserved}, nil
		}
		id, err := uuid.NewV7()
		if err != nil {
			return ompInputs{}, fmt.Errorf("choose its Oh My Pi session id: %w", err)
		}
		return ompInputs{session: id.String()}, nil
	}
	if spec.ResumeSessionID != "" {
		return ompInputs{session: spec.ResumeSessionID, resume: true}, nil
	}
	for _, hold := range supervise.RecordedHolds("", spec.ResumeSessionFile) {
		if hold.Kind == supervise.HoldFileID {
			return ompInputs{session: hold.Name, resume: true}, nil
		}
	}
	return ompInputs{resume: true}, nil
}

// Called once relaunch knows the kept pod and before touching it. Does not cover spec.ResumeSession
// resumes, which agentArgv passes as a single --resume=<id> word that tolerates a leading `-`.
func (l launch) ompResumeRefusal() error {
	if !l.omp.resume {
		return nil
	}
	if l.omp.session == "" {
		return fmt.Errorf("the recorded session %s gives no session id to resume by: its name is not an Oh My Pi session file's, <timestamp>_<id>.jsonl",
			l.spec.ResumeSessionFile)
	}
	fault := sessionIDFault(l.omp.session)
	if fault == "" {
		return nil
	}
	source := "the session id its claim recorded"
	if l.spec.ResumeSessionID == "" {
		source = "the session id the name of " + l.spec.ResumeSessionFile + " gives"
	}
	return fmt.Errorf("%s, %+q, %s: no `--resume <id>` can pass it", source, l.omp.session, fault)
}

// Length is bounded earlier by claim.MaxSessionNameBytes before a resume reaches here.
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

func (l launch) runsClaude() bool { return runtime.Of(l.spec.Backend) == runtime.BackendClaude }

// Spawn validation admits only claims that have a slot.
func (l launch) slot() claim.Agent {
	slot, _ := l.spec.Claim.Slot()
	return slot
}

// A secret named for the provisioning token is refused here: it is the one key the runtime writes
// whose pointer the worker container is never told, so the shared refusal does not cover it.
// Whether the role is a review role is the spec's one answer of whether it commits in its phase
// (runtime.SpawnSpec.PhaseCommits), which every spec a claim's machine builds carries
// (supervise.Machine.spawnSpec), taken before the frame check, so that check counts the review
// variables. The runtime holds no reader of its own, so a spec that carries no answer is refused:
// read as a role that commits it would leave a review role untold its recorded commits, and read
// as one that does not it would make every role but the architect and the controller a review role.
// An issue pod reads its repository's repository cache, or, where it mounts a virtual workspace,
// the git cache at its virtual block's base URL (Virtual.GitCache, gitCacheRepository) and no
// repository cache.
func (r *Runtime) prepare(spec runtime.SpawnSpec) (launch, error) {
	return r.prepareCheckout(spec, workspace.Checkout{}, "")
}

func (r *Runtime) prepareCheckout(spec runtime.SpawnSpec, checkout workspace.Checkout, podKey string) (launch, error) {
	if err := runtime.ValidateSpawnSpec(spec, r.specOwned()); err != nil {
		return launch{}, err
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("sandbox launch %s: "+format, append([]any{spec.Claim}, args...)...)
	}
	if _, ok := spec.Secrets[provisionTokenKey]; ok {
		return launch{}, refuse("secret %s is a key the runtime writes itself", provisionTokenKey)
	}
	if spec.Session.Mode != "a2" && !spec.PhaseCommits.Known {
		return launch{}, refuse("the spec does not say whether %s commits in its phase (PhaseCommits), so the runtime cannot tell whether it is a review role", spec.Role)
	}
	slot, _ := spec.Claim.Slot()
	l := launch{spec: spec, checkout: checkout, podKey: podKey, name: SandboxName(spec.Claim), kind: podKindFor(spec.Role), gh: r.tools.GH}
	where := r.sandboxConfig.Controller()
	if _, issue := l.kind.(issuePod); issue {
		where = r.sandboxConfig.Of(spec.Issue)
		keptDisk := where == SandboxMicroVM && r.sandboxConfig.MicroVM != nil && r.sandboxConfig.MicroVM.KeepVolume
		if podKey != "" && !keptDisk && !r.sandboxConfig.VirtualWorkspace(spec.Issue, spec.Repository.String()) {
			l.name = keyedPodName(spec.Claim, podKey)
		}
		if checkout.Ref == "" && r.sandboxConfig.VirtualWorkspace(spec.Issue, spec.Repository.String()) {
			l.virtual = r.sandboxConfig.Virtual
		}
	}
	switch {
	case spec.Role == claim.RoleController:
	case l.virtual != nil:
		l.gitCacheURL = gitCacheRepository(l.virtual.GitCache, spec.Repository)
	default:
		l.cacheURL = r.cacheURL(CacheSandboxName(r.project, spec.Repository))
	}
	if where == SandboxMicroVM {
		l.microVM = r.sandboxConfig.MicroVM
	}
	if l.runsClaude() {
		if spec.ResumeSession != "" {
			return launch{}, refuse("a Claude Code claim resumes its session from its recorded transcript, never by the session id %s alone", spec.ResumeSession)
		}
		mcp, err := claudelaunch.MCPConfig(claudeBun, claudePluginDir, claudeConfigDir(slot))
		if err != nil {
			return launch{}, refuse("its Claude Code MCP configuration: %v", err)
		}
		l.claude = claudeInputs{legion: r.tools.Legion, session: claudelaunch.NewSessionID(), mcp: string(mcp)}
		if spec.ResumeSessionFile != "" {
			session, err := claudelaunch.ResumeSession(claudeConfigDir(slot), spec.ResumeSessionFile)
			if err != nil {
				return launch{}, refuse("%v", err)
			}
			l.claude.session, l.claude.resume = session, true
		}
	}
	// A reserved session ID is part of the engine launch, independent of how the pod authenticates.
	if !l.runsClaude() && (l.trades(r) || reservedFreshSession(spec) != "") {
		omp, err := ompSessionOf(spec)
		if err != nil {
			return launch{}, refuse("%v", err)
		}
		l.omp = omp
	}
	if r.captureSessionEvidence && !l.runsClaude() && l.omp.session == "" {
		return launch{}, refuse("session evidence requires a named Oh My Pi session")
	}
	if err := l.kind.prepare(&l); err != nil {
		return launch{}, refuse("%v", err)
	}
	named, err := podKindOf(r.labels(l))
	switch {
	case err != nil:
		return launch{}, refuse("its pod: %v", err)
	case named != l.kind:
		return launch{}, refuse("its pod's labels %v name another kind of pod than the one it builds", r.labels(l))
	}
	l.roles = named.roles(r.issueRoles)
	prompt, promptArms, err := runtime.ComposeLaunchPrompt(&spec)
	if err != nil {
		return launch{}, refuse("%w", err)
	}
	secrets := maps.Clone(spec.Secrets)
	if secrets == nil {
		secrets = map[string]string{}
	}
	// A providers secret is the providers mount's file, which providersPointers points its _FILE at
	// whatever the spec carries, so the spec's own value is not a launch secret.
	for _, name := range r.providersSecrets {
		delete(secrets, name)
	}
	// A launch carries no shared bearer: its role trades its pod's exchange identity at the secrets
	// broker, and relaunch supplies the transition token to a launch that keeps a pod without one.
	l.secrets, l.prompt, l.promptArms = secrets, prompt, promptArms
	// Fail before touching the pod if the prompt overruns a launcher start frame; relaunch rechecks
	// the final command.
	if err := l.checkStartFrame(launcherCommand(l, r)); err != nil {
		return launch{}, refuse("%w", err)
	}
	return l, nil
}

// SessionOnVolume maps a recorded pod session path onto a tree or controller volume mounted at root.
func SessionOnVolume(file, root string) (string, error) {
	rest, ok := strings.CutPrefix(file, ompSessionsDir+"/")
	if !ok || rest == "" || filepath.Clean(rest) != rest || strings.HasPrefix(rest, "../") {
		return "", fmt.Errorf("recorded OMP session file %s is not under %s, the only directory a pod kept sessions in; it names no place on a tree volume",
			file, ompSessionsDir)
	}
	return filepath.Join(root, SessionsSubPath, rest), nil
}

// SessionFromVolume maps a session file on a tree or controller volume back to its recorded pod
// session path.
func SessionFromVolume(file, root string) (string, error) {
	sessions := filepath.Join(root, SessionsSubPath)
	relative, err := filepath.Rel(sessions, filepath.Clean(file))
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("session file %s is not under %s", file, sessions)
	}
	return filepath.Join(ompSessionsDir, relative), nil
}

// agentArgv is the command the shim runs, the launch's own harness: the Claude Code command for a
// Claude role (claudeArgv), and otherwise the image's Oh My Pi with its two explicit extensions,
// the Envoy plugin first, `--model` on the spec's model (runtime.SpawnSpec.OhMyPiModel, which says
// why every launch names one), the session, then RPC mode and `--append-system-prompt` naming the
// file the launcher writes the launch's system prompt to (systemPromptPath), never the text.
//
// The session: a launch that resumes a claim's session that records no file names the session's
// id as one `--resume=<id>` (ResumeSession), which the launcher replaces with the file it looks up
// where it was told the id (launcherCommand) and which Oh My Pi resolves itself where the launch
// has the agent resolve it (ResumeByAgent); a launch that trades runs under that same id
// (ompSessionOf). A fresh engine launch passes its reserved ID whether or not the pod trades.
// Other launches that trade pass their selected ID as `--session-id <id>` for a fresh start or
// `--resume <id>` for a resume. The start command still names the recorded file for a resume.
// A legacy launch that does not trade uses `--resume=<file>` on a resume and no ID on a fresh start.
//
// Each of the three resume forms is followed by `--resume-in-cwd`, so the resumed session runs in
// the directory the launcher starts it in, an issue pod role's issue workspace, and not in the
// directory it was saved in while that directory still exists: Oh My Pi enters a resumed
// session's saved directory otherwise, by file and by id alike. Nothing reaches this argv for a
// resume into a pod whose Oh My Pi is not known to take the flag (relaunch's
// resumeDirectoryUnknown): the pod a launch makes runs the image the boot probe held to the flag.
// `--session-id <id>` starts a session under an id prepare chose just now (ompSessionOf), which no
// stored session holds, so it resumes nothing and carries no such flag. The flag picks the
// directory alone, and grants or withholds nothing.
//
// Oh My Pi 18.16.0 reads an `--append-system-prompt` value with no newline as a path and appends
// that file's contents, so the prompt meets no argv bound however long the deployment's
// instructions grow (TestOhMyPiAppendsTheWholePromptFileItIsNamed). Were the file missing, Oh My
// Pi would silently take the path itself as the prompt's text, which is why the launcher writes
// every Files entry before it starts the child (launcherCommand). For a plain
// launch the two roots are the image's own (envoyPlugin, legionPlugin); for an installing launch
// (l.spec.Plugins set) they are the pair launcherCommand's install wrapper lands under
// this generation's own directory (pluginRoots), installed before Oh My Pi starts rather than the
// image's. Extension discovery stays on. Roles start in the issue workspace and use its project
// configuration. The operator overlay outranks project settings, and the operator route's
// `enabledModels` bounds the session's model. The two plugins are roots the worker
// image leaves unlinked from its profile: Oh My Pi loads a plugin that is both installed and named
// by --extension twice, which the boot gate's pod lane refuses an image for.
func (l launch) agentArgv(agent []string) []string {
	if l.runsClaude() {
		return l.claudeArgv()
	}
	envoy, legion := envoyPlugin, legionPlugin
	if l.spec.Plugins != nil {
		slot := l.slot()
		envoy, legion = pluginRoots(pluginGenDir(roleStateHome(slot), l.spec.Generation))
	}
	argv := append(slices.Clone(agent), "--extension", envoy, "--extension", legion, "--model", l.spec.OhMyPiModel())
	resumed := true
	switch {
	case l.spec.ResumeSession != "":
		argv = append(argv, "--resume="+l.spec.ResumeSession)
	case l.omp.resume:
		argv = append(argv, "--resume", l.omp.session)
	case l.omp.session != "":
		argv = append(argv, "--session-id", l.omp.session)
		resumed = false
	case l.spec.ResumeSessionFile != "":
		argv = append(argv, "--resume="+l.spec.ResumeSessionFile)
	default:
		resumed = false
	}
	if resumed {
		argv = append(argv, "--resume-in-cwd")
	}
	return append(argv, "--mode", "rpc", "--append-system-prompt", systemPromptPath(l.spec.Generation))
}

// claudeArgv selects the plugin layout in the worker after the start script's install and setup,
// then execs the bridge. The daemon cannot inspect the image a kept pod still runs.
// The image carries no Claude Code, so both layouts name this generation's installed copy.
// A pod cannot read the daemon's prompt files, so the start command carries their composed text;
// Claude Code sends the whole file and refuses a missing one. It resumes by id, never by the
// recorded file's path. Options.Agent overrides Oh My Pi alone, not this runtime-owned command.
func (l launch) claudeArgv() []string {
	slot := l.slot()
	claude := claudeCodeBinary(roleStateHome(slot), l.spec.Generation)
	paths := claudelaunch.Paths{Legion: l.claude.legion, Claude: claude, PluginDir: claudePluginDir}
	args := claudelaunch.Args{
		Role:       l.spec.Role,
		MCPConfig:  generationDir(l.spec.Generation) + "/" + claudeMCPFile,
		Session:    l.claude.session,
		Resume:     l.claude.resume,
		PromptFile: systemPromptPath(l.spec.Generation),
		Model:      l.spec.Model,
	}
	current, legacy := claudelaunch.Layouts(paths, args)
	argv := make([]string, 0, 8+len(current.Argv)+len(legacy.Argv))
	argv = append(argv, "/bin/sh", "-c", claudePluginSelector, "legion-claude-plugins",
		claudePluginDir, current.Manifest, legacy.Manifest, strconv.Itoa(len(current.Argv)))
	argv = append(argv, current.Argv...)
	return append(argv, legacy.Argv...)
}

func (r *Runtime) labels(l launch) map[string]string { return l.kind.labels(r.project, l) }

// One claim wherever the disk is declared, so the disks are provisioned alike and differ only in
// who deletes them.
func (r *Runtime) diskSpec(l launch) corev1.PersistentVolumeClaimSpec {
	return claimSpec(r.storageClass, r.volumeSize, l.kind, l.microVM)
}

// Whatever declares a pod's disk takes its class from here, the boot census included, which runs
// before any runtime is built. An issue pod's test database disk is claimed here too, so the test
// database's disk is always on the class of the issue's own.
func claimSpec(storageClass string, size resource.Quantity, kind podKind, microVM *MicroVM) corev1.PersistentVolumeClaimSpec {
	if class := microVMDiskClass(kind, microVM); class != "" {
		storageClass = class
	}
	return corev1.PersistentVolumeClaimSpec{
		AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		StorageClassName: &storageClass,
		Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: size},
		},
	}
}

// The controller's disk stays on runtime.kubernetes.storage_class in either sandbox: the CRD holds
// its Sandbox's claim template immutable, so a class that followed the sandbox would take a new
// Sandbox, and a new volume, at every change of the project's type.
func microVMDiskClass(kind podKind, microVM *MicroVM) string {
	if _, issue := kind.(issuePod); issue && microVM != nil {
		return microVM.StorageClass
	}
	return ""
}

// Suspended, so no pod starts before the claim's Secret is written. An issue's Sandbox owns no
// volume, so nothing of an issue survives the pod that did it, unless its microVM pod keeps its
// volume, whose claim outlives the issue's pods until the Sandbox goes; the controller's owns one,
// so the working root its launcher runs in outlives the pod that left it. Its pod template never
// runs: the relaunch's Running patch replaces it with the template the launch computes before the
// controller creates a pod.
func (r *Runtime) sandboxManifest(l launch) sandbox {
	templates, _ := l.kind.disk(r, l)
	return sandbox{
		TypeMeta:   metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{Name: l.name, Namespace: r.namespace, Labels: r.labels(l)},
		Spec: sandboxSpec{
			PodTemplate: r.podTemplate(l), OperatingMode: modeSuspended,
			VolumeClaimTemplates: templates,
		},
	}
}

// Beyond the operator's scheduling and a microVM pod's ComputeClass, the pod asks nothing of its
// placement: an ephemeral disk is made where the pod is scheduled, so the scheduler puts such a pod
// wherever a node has room. A claim that outlives its pods binds each later pod to the zones of its
// volume. The controller applies a template only to the next pod it creates, so the template is
// rebuilt for every relaunch.
//
// The shape annotation is written here alone, so that a later sweep can read what a pod was built
// from without rebuilding the launch that built it. Neither stop-eviction annotation is in the
// shape: the only thing that moves safeToEvictAnnotation is the pod's reservation, which the shape
// already holds, and putting it in the shape would change the shape string of every pod and open a
// fleet-wide update round for a value that did not change. The settings overlays record is written
// here alone too, and no launch that keeps a pod writes it. A microVM pod's labels carry
// labelSandbox on the template alone, so the Sandbox and its Secrets carry exactly the labels a
// gVisor pod's do.
//
// Every issue pod and controller pod also carries gatewayClassSeqAnnotation with the fencing
// counter the launch read (launch.gatewayMark), and labelGatewayClass=gatewayClassHigh when
// high, on the pod template alone: never through podKind.labels, which also reach the Sandbox, its
// Secrets and the controller's volume claim template.
func (r *Runtime) podTemplate(l launch) podTemplate {
	_, providersMounts := r.providers()
	runtimeClass, selector, tolerations := r.placement(l)
	spec := corev1.PodSpec{
		RestartPolicy:                 corev1.RestartPolicyAlways,
		TerminationGracePeriodSeconds: new(int64(math.Ceil(r.terminationGrace.Seconds()))),
		AutomountServiceAccountToken:  new(false),
		ServiceAccountName:            l.kind.serviceAccount(r),
		EnableServiceLinks:            new(false),
		// OnRootMismatch: every file on the pod's disk is already the pod user's, so the kubelet
		// skips re-owning the whole volume at each mount; on a full volume that walk takes about
		// 35 s.
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: new(true), RunAsUser: new(int64(podUser)), RunAsGroup: new(int64(podUser)), FSGroup: new(int64(podUser)),
			FSGroupChangePolicy: new(corev1.FSGroupChangeOnRootMismatch),
		},
		RuntimeClassName:  new(runtimeClass),
		NodeSelector:      selector,
		Tolerations:       tolerations,
		PriorityClassName: r.scheduling.PriorityClass,
		Volumes:           r.volumes(l),
		InitContainers:    l.kind.initContainers(r, l),
		Containers:        []corev1.Container{r.launcherContainer(l, providersMounts)},
	}
	if l.virtual != nil {
		spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	}
	for i := range spec.InitContainers {
		kubeletLiteral(&spec.InitContainers[i])
	}
	for i := range spec.Containers {
		kubeletLiteral(&spec.Containers[i])
	}
	annotations := map[string]string{
		doNotDisruptAnnotation:    "true",
		podShapeAnnotation:        r.podShapes[l.shapeKey()],
		contractAnnotation:        strconv.Itoa(r.contracts.Daemon),
		gatewayClassSeqAnnotation: strconv.FormatInt(l.gatewayMark.seq, 10),
	}
	if l.kind.asksExtendedRunTime(r) {
		annotations[safeToEvictAnnotation] = "false"
	}
	labels := r.labels(l)
	if l.gatewayMark.high {
		labels[labelGatewayClass] = gatewayClassHigh
	}
	if l.microVM != nil {
		labels[labelSandbox] = string(SandboxMicroVM)
		annotations[kataDefaultMemoryAnnotation] = strconv.Itoa(l.microVM.DefaultMemory)
	}
	if l.virtual != nil {
		labels[labelWorkspace] = workspaceVirtual
		labels["theorem.dev/metadata"] = "denied"
	}
	if r.leakCheck.Configured() {
		annotations[leakCheckerAnnotation] = r.leakCheck.ManifestSHA256
	}
	if record := r.settingsOverlaysRecord(l.roles); record != "" {
		annotations[settingsOverlaysAnnotation] = record
	}
	return podTemplate{
		Metadata: podMetadata{Labels: labels, Annotations: annotations},
		Spec:     spec,
	}
}

// The per-generation worker-shim argv and plain environment arrive in the launcher's start
// command; only a value the kubelet must resolve, the downward API's, is set on the container.
func (r *Runtime) launcherContainer(l launch, providersMounts []corev1.VolumeMount) corev1.Container {
	resolved, _ := r.launchEnvironment(l)
	return l.kind.launcherContainer(r, l, resolved, providersMounts)
}

// The kubelet's expansion reads `$(NAME)` as another variable's value and `$$` as a literal `$`:
// every `$` is doubled, so the process receives the text as written, an operator's own values
// included. The system prompt never meets the kubelet at all: it rides the launcher's start
// command.
func kubeletLiteral(c *corev1.Container) {
	for i := range c.Command {
		c.Command[i] = kubeletEscape(c.Command[i])
	}
	for i := range c.Env {
		c.Env[i].Value = kubeletEscape(c.Env[i].Value)
	}
}

func kubeletEscape(text string) string {
	return strings.ReplaceAll(text, "$", "$$")
}

// The gh volumes come from the same Secret as the launcher token, so the refresher's one Update
// reaches the role's gh directory. Each role's volume projects the directories of its own bundle
// (gitHubBundles), which its own Secret holds, so no role loses an owner another role of the pod
// lacks. A projection's items are fixed for the pod's life, so a pod holds the directories of its
// creation. Beside the directories every projection holds the bundle's pairs file and the
// deployment's trusted list in its root (ghconfig.PairsFile, ghconfig.PrepushRepositoriesFile), at
// the volume's mode 0440, like every file of it. A role with no directory gets an empty directory
// instead, the pairs file and the list included: a Secret projection with no items would project
// every key of the Secret, the launcher token among them.
func (r *Runtime) volumes(l launch) []corev1.Volume {
	providers, _ := r.providers()
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	roleVolumes := make([]corev1.Volume, 0, len(l.roles)*4)
	for _, role := range l.roles {
		roleVolumes = append(roleVolumes,
			corev1.Volume{Name: roleVolume(claim.SlotVolumeLauncher, role), VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: roleSecretName(l.name, role), Items: []corev1.KeyToPath{{Key: LauncherTokenFile, Path: LauncherTokenFile}},
				DefaultMode: new(int32(0o440)),
			}}},
			corev1.Volume{Name: roleVolume(claim.SlotVolumePrivate, role), VolumeSource: memory},
			corev1.Volume{Name: roleVolume(claim.SlotVolumeState, role), VolumeSource: memory},
		)
		gh := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
		if items := ghItemsOf(l.gitHubDirs[role]); len(items) > 0 {
			gh = corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName:  roleSecretName(l.name, role),
				Items:       items,
				DefaultMode: new(int32(0o440)),
			}}
		}
		roleVolumes = append(roleVolumes, corev1.Volume{Name: roleVolume(claim.SlotVolumeGH, role), VolumeSource: gh})
	}
	_, disk := l.kind.disk(r, l)
	volume := corev1.Volume{Name: issueVolume, VolumeSource: disk}
	config := corev1.Volume{Name: configVolume, VolumeSource: memory}
	return slices.Concat([]corev1.Volume{volume}, l.kind.initVolumes(r, l), []corev1.Volume{config}, roleVolumes,
		l.kind.mainVolumes(r, l), r.agentSecretsVolumes(l.kind, l.roles), workloadIdentityVolumes(l), r.sessionWriterVolumes(), providers, r.pod.Volumes)
}

// ghItemsOf is the gh volume's items for dirs: each directory's two files, and beside them the
// pairs file and the trusted list; none for no directory.
func ghItemsOf(dirs []string) []corev1.KeyToPath {
	if len(dirs) == 0 {
		return nil
	}
	items := make([]corev1.KeyToPath, 0, 2*len(dirs)+2)
	for _, dir := range dirs {
		items = append(items,
			corev1.KeyToPath{Key: GitHubHostsKey(dir), Path: dir + "/" + ghconfig.HostsFile},
			corev1.KeyToPath{Key: GitHubConfigKey(dir), Path: dir + "/" + ghconfig.ConfigFile},
		)
	}
	return append(items, corev1.KeyToPath{Key: GitHubPairsKey, Path: ghconfig.PairsFile},
		corev1.KeyToPath{Key: PrepushRepositoriesKey, Path: ghconfig.PrepushRepositoriesFile})
}

// The token volume is shared, since the admission policy permits one volume per audience. Every
// role of every pod enrolls, so the broker can grant a pod's agents the secrets the Legion daemon's
// service owns and the shared ones, such as the controller's Slack bot token. This builds the pod,
// so it reads r.agentSecrets whole; what a generation is handed reads the enrollment and exchange
// decisions instead, since the pod a launch keeps is never rebuilt.
func (r *Runtime) agentSecretsVolumes(kind podKind, roles []claim.Role) []corev1.Volume {
	broker := r.agentSecrets
	if broker == nil {
		return nil
	}
	volumes := []corev1.Volume{{Name: agentSecretsTokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)),
		Sources:     []corev1.VolumeProjection{{ServiceAccountToken: brokerTokenProjection(broker)}},
	}}}}
	for _, role := range roles {
		volumes = append(volumes, corev1.Volume{Name: roleVolume(claim.SlotVolumeAgentSecretsKey, role), VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(1<<20, resource.BinarySI)},
		}})
	}
	if r.exchangeIn() {
		volumes = append(volumes, corev1.Volume{Name: agentSecretsExchangeVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			DefaultMode: new(int32(0o440)),
			Sources:     []corev1.VolumeProjection{{ServiceAccountToken: exchangeTokenProjection(broker)}},
		}}})
	}
	return volumes
}

func brokerTokenProjection(broker *AgentSecrets) *corev1.ServiceAccountTokenProjection {
	expiry := int64(math.Ceil(broker.TokenExpiry.Seconds()))
	return &corev1.ServiceAccountTokenProjection{Audience: broker.Audience, ExpirationSeconds: &expiry, Path: AgentSecretsTokenFile}
}

// The cluster admission policy's cap on a projected token. The kubelet writes a fresh one before it
// expires, and the launcher and its session proxy read the file at every exchange.
const workloadIdentityTokenSeconds = 3600

func workloadIdentityVolumes(l launch) []corev1.Volume {
	if l.microVM == nil || l.microVM.Metadata == nil {
		return nil
	}
	return []corev1.Volume{projectedTokenVolume(workloadIdentityTokenVolume, l.microVM.Metadata.WorkloadPool, launcher.WorkloadIdentityTokenFile)}
}

// Readable by the pod's group, which is the fsGroup every file of the pod's volumes carries.
func projectedTokenVolume(name, audience, path string) corev1.Volume {
	expiry := int64(workloadIdentityTokenSeconds)
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)),
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: audience, ExpirationSeconds: &expiry, Path: path,
		}}},
	}}}
}

// The one reading of whether a pod carries the session writer token, whether its launcher is told
// the audience, and whether the controller's pod runs the roles-dir form, so they never disagree.
func (r *Runtime) sessionWriterAudience() string {
	if r.sessionStore.Kind != ompsessions.StoreCloudSQLIAM {
		return ""
	}
	return r.sessionStore.Database.WriterAudience
}

// The proxy exchanges this token at Google's security token service and impersonates the session
// database's service account with the federated token, never with the pod's own credentials.
func (r *Runtime) sessionWriterVolumes() []corev1.Volume {
	audience := r.sessionWriterAudience()
	if audience == "" {
		return nil
	}
	return []corev1.Volume{projectedTokenVolume(sessionWriterTokenVolume, audience, launcher.SessionWriterTokenFile)}
}

// The most the cluster's admission policy admits for a Legion worker token; the kubelet rewrites
// it once four fifths of it have passed.
const exchangeTokenExpirySeconds = 3600

func exchangeTokenProjection(broker *AgentSecrets) *corev1.ServiceAccountTokenProjection {
	return &corev1.ServiceAccountTokenProjection{Audience: broker.ExchangeAudience, ExpirationSeconds: new(int64(exchangeTokenExpirySeconds)), Path: AgentSecretsExchangeFile}
}

func exchangeTokenMounts(carries bool) []corev1.VolumeMount {
	if !carries {
		return nil
	}
	return []corev1.VolumeMount{{Name: agentSecretsExchangeVolume, MountPath: AgentSecretsExchangeDir, ReadOnly: true}}
}

func agentSecretsMounts(broker *AgentSecrets, role claim.Role, exchange bool) []corev1.VolumeMount {
	if broker == nil {
		return nil
	}
	return append([]corev1.VolumeMount{
		{Name: agentSecretsTokenVolume, MountPath: AgentSecretsTokenDir, ReadOnly: true},
		{Name: roleVolume(claim.SlotVolumeAgentSecretsKey, role), MountPath: AgentSecretsKeyDir},
	}, exchangeTokenMounts(exchange)...)
}

// The session writer token is under RolesDir, which no role's namespace shows. No init container
// mounts any of these tokens.
func (r *Runtime) podTokenMounts() []corev1.VolumeMount {
	var mounts []corev1.VolumeMount
	if r.sessionWriterAudience() != "" {
		mounts = append(mounts, corev1.VolumeMount{Name: sessionWriterTokenVolume, MountPath: SessionWriterDir, ReadOnly: true})
	}
	if r.agentSecrets != nil {
		mounts = append(mounts, corev1.VolumeMount{Name: agentSecretsTokenVolume, MountPath: AgentSecretsTokenDir, ReadOnly: true})
		mounts = append(mounts, exchangeTokenMounts(r.exchangeIn())...)
	}
	return mounts
}

// Each provider key is a file named for the variable Oh My Pi reads, which is what the shim
// exports into Oh My Pi's environment; each providers secret and the postgres store's URL key is a
// file the shim skips, since the container's `<NAME>_FILE` points at it. Neither the providers
// Secret's volume nor its mount exists without any of the three, so a deployment with none needs
// no such Secret.
func (r *Runtime) providers() ([]corev1.Volume, []corev1.VolumeMount) {
	if !r.mountsProviders() {
		return nil, nil
	}
	var items []corev1.KeyToPath
	for _, variable := range sortedKeys(r.providerKeys) {
		items = append(items, corev1.KeyToPath{Key: r.providerKeys[variable], Path: variable})
	}
	for _, name := range r.providersSecrets {
		items = append(items, corev1.KeyToPath{Key: name, Path: name})
	}
	if key := r.sessionStore.DSNSecretKey(); key != "" {
		items = append(items, corev1.KeyToPath{Key: key, Path: ompsessions.DSNFileName})
	}
	return []corev1.Volume{{Name: providersVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: ProvidersSecretName(r.project), Items: items, DefaultMode: new(int32(0o440)),
		}}}},
		[]corev1.VolumeMount{{Name: providersVolume, MountPath: ProvidersDir, ReadOnly: true}}
}

func (r *Runtime) mountsProviders() bool {
	return len(r.providerKeys) > 0 || len(r.providersSecrets) > 0 || r.sessionStore.DSNSecretKey() != ""
}

// The image probe names these entries when the kubelet cannot mount one. A provider key is named by
// its variable and the session database's URL by its setting, never by the key of the Secret that
// holds it: a provider_keys value can be the provider's key itself, pasted where its name goes, and
// that refusal is printed as it is.
func (r *Runtime) providersEntries() []string {
	entries := slices.Concat(slices.Collect(maps.Keys(r.providerKeys)), r.providersSecrets)
	for i, entry := range entries[:len(r.providerKeys)] {
		entries[i] = providerEntry(entry)
	}
	if r.sessionStore.DSNSecretKey() != "" {
		entries = append(entries, "runtime.kubernetes.session_dsn_secret")
	}
	slices.Sort(entries)
	return entries
}

// Sorted, so two provider_keys variables that read one key are both named the same way each run.
func (r *Runtime) providersEntryOf(key string) string {
	var entries []string
	for variable, secretKey := range r.providerKeys {
		if secretKey == key {
			entries = append(entries, providerEntry(variable))
		}
	}
	if slices.Contains(r.providersSecrets, key) {
		entries = append(entries, key)
	}
	if dsn := r.sessionStore.DSNSecretKey(); dsn != "" && dsn == key {
		entries = append(entries, "runtime.kubernetes.session_dsn_secret")
	}
	slices.Sort(entries)
	return strings.Join(entries, " and ")
}

// providerVarName takes capitals, so an upper-case token pasted where the variable goes, such as
// an access key's id, passes the loader.
func providerEntry(variable string) string {
	if redact.TokenShaped(variable) {
		return "a provider_keys variable that holds a token's run"
	}
	return "provider_keys." + variable
}

// In the image probe's container this pointer is what keeps `legion probe-image`, which reads the
// providers directory as the shim does, from exporting the URL into Oh My Pi's environment.
func (r *Runtime) sessionDSNPointer() []corev1.EnvVar {
	if r.sessionStore.DSNSecretKey() == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: ompsessions.DSNFileVariable, Value: providersDSNFile}}
}

func (r *Runtime) sessionDSNFile(l launch) string {
	if r.sessionStore.Kind == ompsessions.StoreCloudSQLIAM {
		return generationDir(l.spec.Generation) + "/" + ompsessions.DSNFileName
	}
	return providersDSNFile
}

// No flag names an address: the launcher binds the socket in the generation's own private
// directory.
func (r *Runtime) sessionProxyFlags() []string {
	if r.sessionStore.Kind != ompsessions.StoreCloudSQLIAM {
		return nil
	}
	database := r.sessionStore.Database
	values := [len(sessionProxyFlagNames)]string{database.Instance, database.Name, database.User}
	flags := make([]string, 0, 2*len(values)+4)
	for i, value := range values {
		flags = append(flags, sessionProxyFlagNames[i], value)
	}
	if database.ImpersonateServiceAccount != "" {
		flags = append(flags, sessionProxyAccountFlag, database.ImpersonateServiceAccount)
	}
	if audience := r.sessionWriterAudience(); audience != "" {
		flags = append(flags, sessionWriterAudienceFlag, audience)
	}
	return flags
}

// Set for every pod that mounts the Secret, whatever a spec carries, so the shim never exports the
// secret.
func (r *Runtime) providersPointers() []corev1.EnvVar {
	var env []corev1.EnvVar
	for _, name := range r.providersSecrets {
		env = append(env, corev1.EnvVar{Name: name + "_FILE", Value: ProvidersDir + "/" + name})
	}
	return env
}

func (r *Runtime) operatorEnv() []corev1.EnvVar {
	var env []corev1.EnvVar
	for _, name := range sortedKeys(r.pod.Env) {
		env = append(env, corev1.EnvVar{Name: name, Value: r.pod.Env[name]})
	}
	return env
}

// Empty entries are left out as Oh My Pi leaves them out.
func (r *Runtime) operatorOverlays() []string {
	return capabilities.OverlayEntries(r.pod.Env[settingsOverlays])
}

const settingsOverlays = "PI_CONFIG_FILES"

// For a launch that builds its pod, PI_CONFIG_FILES carries the launch's own overlays after the
// operator's own value, so each of them outranks the operator's. For a launch that keeps a pod, it
// replaces the operator's value: the configuration as it reads now may name a file the pod was
// made too early to hold, and Oh My Pi refuses to start on an entry that is not there, so a role
// told that value would never start in the pod its launch keeps.
//
// runtime.SpendAttributesVariable carries the launch's issue, its role and the arms it runs in
// after the operator's own attributes: the detector that reads the value assigns last-wins, which
// is why the daemon's pairs are written after the operator's rather than before. The arms are the
// ones launch.overlays carries, not every arm the unit was drawn into, so a launch that keeps a
// pod lacking an arm's overlays names no such arm. The entry is the launch's own, not the pod's:
// it travels in the generation's start command, so no pod is replaced for it.
func (r *Runtime) roleOperatorEnv(l launch) []corev1.EnvVar {
	overlays, carried := l.overlays(r)
	told := strings.Join(overlays, ":")
	env := composeEntry(r.operatorEnv(), settingsOverlays, func(operator string) string {
		switch {
		case l.kept != nil, operator == "":
			return told
		case told == "":
			return operator
		default:
			return operator + ":" + told
		}
	})
	spec := l.spec
	spec.Variants = carried
	return composeEntry(env, runtime.SpendAttributesVariable, func(operator string) string {
		return runtime.SpendResourceAttributes(operator, spec)
	})
}

// env is in name order. The entry is replaced, or inserted in name order where the operator has
// none, so one pair of that name reaches the launch's process and the entries stay sorted for the
// next search. A composition that answers "" where the operator set nothing leaves env as it is:
// a role that adds nothing to a name nobody set is told no empty entry invented for it.
func composeEntry(env []corev1.EnvVar, name string, compose func(operator string) string) []corev1.EnvVar {
	at, found := slices.BinarySearchFunc(env, name, func(v corev1.EnvVar, name string) int { return strings.Compare(v.Name, name) })
	operator := ""
	if found {
		operator = env[at].Value
	}
	switch value := compose(operator); {
	case found:
		env[at].Value = value
	case value != "":
		env = slices.Insert(env, at, corev1.EnvVar{Name: name, Value: value})
	}
	return env
}

const (
	// jj keeps a repository's `--repo` configuration under $XDG_CONFIG_HOME/jj/repos/, so an issue
	// pod's workspace-init writes Legion's settings of the issue's clone there, on the pod's shared
	// in-memory volume. In a container that runs the roles-dir form that volume is under
	// launcher.HomeMountsDir, which no role sees, and each slot's role-init binds the slot's own
	// copy of it at the path, so what an agent writes there never runs in another slot's git or jj.
	// The shared volume starts empty in every pod, and no role of such a container writes it, so
	// nothing an agent wrote reaches workspace-init's jj.
	xdgConfigHome = podHome + "/" + launcher.ConfigHomeDir
	xdgCacheHome  = podHome + "/.cache"
	xdgDataHome   = podHome + "/.local/share"
	xdgStateHome  = podHome + "/.local/state"
)

func xdgEnvironment() []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "XDG_CONFIG_HOME", Value: xdgConfigHome},
		{Name: "XDG_CACHE_HOME", Value: xdgCacheHome},
		{Name: "XDG_DATA_HOME", Value: xdgDataHome},
		{Name: "XDG_STATE_HOME", Value: xdgStateHome},
	}
}

const scratchRoot = TreeRoot + "/scratch"

// Every one of these but the config home is on the issue's volume, where neither the pod's
// ephemeral storage nor the pod's memory bounds it: a bun install cache alone is 1.4 GB for this
// repository, and charged to the container's filesystem it gets an issue pod evicted by GKE
// Autopilot. All but the state home and the config home are one directory every role of the issue
// is told the same: the roles of an issue already share the pod and the issue's disk whole, and
// each can read and write what the others write, so a cache per role would buy an isolation the pod
// does not have and cost a copy of every cache per role. Bun hardlinks out of its install cache
// into whatever it installs for, so a file edited in place inside node_modules is already in the
// packages every role runs from, whatever we do about caches.
func roleEnvironment(slot claim.Agent) []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "XDG_CONFIG_HOME", Value: xdgConfigHome},
		{Name: "XDG_CACHE_HOME", Value: scratchRoot + "/cache"},
		{Name: "XDG_DATA_HOME", Value: scratchRoot + "/data"},
		{Name: "XDG_STATE_HOME", Value: roleStateHome(slot)},
		{Name: "TMPDIR", Value: scratchRoot + "/tmp"},
		{Name: "GOCACHE", Value: goBuildCache},
		{Name: "GOMODCACHE", Value: goModCache},
		{Name: "BUN_INSTALL_CACHE_DIR", Value: scratchRoot + "/bun/install/cache"},
	}
}

// The slot is the agent's name, whatever role its step is on, so each generation finds the state
// its agent's earlier generations left. Oh My Pi keeps its browser broker's lock under its state
// root, taken as an abstract unix socket named from the lock path, and an abstract socket name is
// one name across every slot of the pod, whose namespaces share the pod's network namespace; with
// one state root the first agent's lock would block every other agent's broker. The per-slot homes
// hang under one `state` directory so that the shared and the per-slot halves of the scratch stay
// visibly apart and no agent's name can collide with a shared directory's. The shim makes Oh My
// Pi's profile directory under the slot's state home before Oh My Pi starts, since Oh My Pi reads
// XDG_STATE_HOME only where that directory exists.
func roleStateHome(slot claim.Agent) string {
	return scratchRoot + "/state/" + string(slot)
}

// The slot's own directory of the issue's scratch, so it is writable by the pod's uid and gid 1000
// and is no other agent's, and a generation of the agent on another role resumes the transcripts
// its earlier ones left. Nothing in the image makes it: the generation's start script does, before
// the agent execs.
func claudeConfigDir(slot claim.Agent) string {
	return roleStateHome(slot) + "/claude"
}

const (
	// A project's .venv, in an issue's workspace on the issue's volume, links to an interpreter in
	// the issue's own directory under uvPythonRoot, so every role of the issue's pod finds the
	// interpreter and the environment works there as it is; the cache lets every role of the pod
	// reuse what another downloaded.
	uvPythonRoot = TreeRoot + "/uv/python"
	uvCacheDir   = TreeRoot + "/uv/cache"
	// With the cache and the .venv on one filesystem uv would otherwise hardlink them, and an edit
	// made in place in one workspace's .venv would change the cache and every other .venv of the
	// tree that installed the package.
	uvLinkMode = "copy"
)

func uvPythonDir(issue string) string {
	return uvPythonRoot + "/" + dnsName(issue, maxNameLength)
}

const (
	// Shared by the issue's roles rather than split per role. Each holds content addressed by its
	// hash, and the roles of one issue may fill them at once: of the build cache `go help cache`
	// says "The cache is safe for concurrent invocations of the go command", and what reaches the
	// module cache is a module zip or go.mod the go command has verified against a known hash in a
	// directory it then makes read-only. With a pair each, the roles would hold a redundant copy of
	// both caches for each role but one.
	goBuildCache = TreeRoot + "/go/build"
	goModCache   = TreeRoot + "/go/mod"
)

// workspace-init's PATH names no directory on the issue's disk, so the git and jj it resolves are
// never ones an agent put there. Nothing here sizes a wait on another pod: each issue pod
// provisions its own clone on the issue's own disk, which no other pod mounts at the same time.
// A pod that mounts a virtual workspace reads the git cache and no repository cache: it is told
// the repository's address there (workspace.GitCacheURLVariable) and the file of the git cache's
// CA its provisioning Secret holds (issuePod.provision), and no repository cache's address or
// bearer. The git origin comes last, and only where the deployment configures one
// (gitOriginEnvironment).
func (r *Runtime) initEnvironment(l launch) []corev1.EnvVar {
	cache := []corev1.EnvVar{
		{Name: "LEGION_REPOSITORY_CACHE_URL", Value: l.cacheURL},
		{Name: repocache.CacheTokenFileEnv, Value: ProvisionDir + "/" + cacheTokenKey},
	}
	if l.gitCacheURL != "" {
		cache = []corev1.EnvVar{
			{Name: workspace.GitCacheURLVariable, Value: l.gitCacheURL},
			{Name: workspace.GitCacheCAFileVariable, Value: ProvisionDir + "/" + gitCacheCASecretKey},
		}
	}
	return slices.Concat([]corev1.EnvVar{
		{Name: "PATH", Value: imagePath},
		{Name: "TMPDIR", Value: initTempDir},
		{Name: "LEGION_PROVISION_TOKEN_FILE", Value: ProvisionDir + "/" + provisionTokenKey},
	}, cache, xdgEnvironment(), r.gitOriginEnvironment())
}

// ProvisionBound satisfies runtime.Runtime: the sum of the bounds of the provisioning steps whose
// duration follows the repository's size. The stream from the repository cache is the one part of
// the fill outside those bounds: it ends when it falls below the low-speed bound rather than on any
// clock, so a stream that keeps receiving runs on into the slack this bound holds over what its
// fill actually waited and checked. The sum counts no term for the commands that keep
// CommandTimeout: what covers them is the boot timeout past the sum, so the sum is no worst case.
func (r *Runtime) ProvisionBound() time.Duration {
	return r.provisionBound
}

// LaunchBound satisfies runtime.Runtime: the longest one launch try of a pod of its roles alone may
// run once it holds its pod's launch turn. The wait for the launch turn itself is outside it: that
// is another launch's time, bounded by that launch's own try, and counting it here would end a try
// that had not yet begun. A pod with more slots than its roles runs to tryBound instead.
func (r *Runtime) LaunchBound() time.Duration {
	return r.launchBound
}

// None of these variables repeats another: the runtime refuses a spec naming one of its own, and
// the daemon an operator's variable naming one of the runtime's or a spec's. PI_SHELL_PREFIX puts
// the `legion` directory first on PATH alone: a pod's gh is the image's, so no directory of the
// issue's disk leads PATH.
func (r *Runtime) mainEnvironment(l launch) []corev1.EnvVar {
	spec := l.spec
	slot := l.slot()
	env := l.kind.agentEnv(l)
	add := func(name, value string) { env = append(env, corev1.EnvVar{Name: name, Value: value}) }
	runtime.SessionVariables(spec.Session, add)
	if l.checkout.Ref != "" {
		wire, _ := json.Marshal(l.checkout)
		add(workspace.CheckoutLaunchEnv, string(wire))
	}
	add("LEGION_ROLE", string(spec.Role))
	add("LEGION_GENERATION", strconv.FormatUint(spec.Generation, 10))
	add("LEGION_PROJECT", spec.Project)
	if r.daemonURL != "" {
		add("LEGION_DAEMON_URL", r.daemonURL)
	}
	add("LEGION_STATE_DIR", StateDir)
	if len(r.natsURLs) > 0 {
		add("ENVOY_NATS_URL", strings.Join(r.natsURLs, ","))
	}
	if r.envoyURL != "" {
		add("ENVOY_URL", r.envoyURL)
	}
	if r.dispatchURL != "" {
		add("DISPATCH_URL", r.dispatchURL)
	}
	legionDir := filepath.Dir(r.tools.Legion)
	add("PATH", podPath(legionDir))
	add("PI_SHELL_PREFIX", shellprefix.For(legionDir))
	add("GIT_TERMINAL_PROMPT", "0")
	env = append(env, GitConfigEnv()...)
	// The check is not in the image: the daemon pushes it to the pod's launcher, which installs it
	// once for the pod before any role starts, so what is named here is the installed copy. The
	// path is the installer's own constant, so the path a role is told and the path the install
	// writes are one string and cannot drift. The digest is the sign, to the shim and the guard,
	// that the deployment runs a check at all; `legion gh` trusts its read rule under the program
	// that rule was proven against, whose digest it compiles in, and not under this digest. A
	// deployment that names none tells neither, and its roles refuse no write for its absence.
	if r.leakCheck.Configured() {
		add(leakguard.CheckVar, leakguard.InstalledCheck)
		if checker := l.leakChecker(r); checker != "" {
			add(leakguard.CheckerVar, checker)
		}
	}
	// Gated on the same one decision as the shim's agent-secrets flags: a generation in a kept pod
	// that carries no enrollment is started with neither the flags nor these, so its role reports a
	// resource it cannot reach rather than a secrets grant it never had.
	if l.enrolls(r) {
		add("AGENT_SECRETS_URL", r.agentSecrets.URL)
		add("AGENT_SECRETS_KEY_DIR", AgentSecretsKeyDir)
	}
	if l.trades(r) {
		add(machineIdentityVariable, kubernetesIdentity)
		add(machineTokenFileVariable, AgentSecretsExchangeDir+"/"+AgentSecretsExchangeFile)
	}
	// A brokered launch's role holds the token its exchange identity trades for as its Dispatch
	// credential: its launch carries no Dispatch token, so it is told no DISPATCH_TOKEN_FILE either.
	if l.brokersDispatch(r) {
		add(shimwire.DispatchTokenBrokerVariable, "1")
	}
	// An issue pod's launcher serves the test database before it accepts a role start. The
	// controller's pod runs no tests and serves none.
	if _, issue := l.kind.(issuePod); issue && r.testPostgres {
		add(launcher.TestPGVariable, testPGStartDSN)
	}
	if spec.Role == claim.RoleController {
		add(slackChannelsVariable, r.slackChannelsValue())
	}
	if l.runsClaude() {
		// Scheduled prompts are off, since a prompt of the clock's is a turn no task of the daemon's
		// asked for. Background tasks stay on: a task that finishes wakes Claude Code into a turn of
		// its own, which the bridge reports to the daemon as a turn, so the result is read in a turn
		// the daemon sees rather than after one it thinks has ended.
		for _, pair := range claudelaunch.Environment(claudeConfigDir(slot)) {
			name, value, _ := strings.Cut(pair, "=")
			add(name, value)
		}
		// Tells the role's launcher to keep its transcript and phase-reminder record in the session
		// table: an issue pod's disk dies with the pod unless its microVM pod keeps its volume, so
		// those files would otherwise die with it and the next pod's `--resume` would find nothing.
		// The contract number and the image probe hold the image to this daemon, so no launcher
		// that predates it runs this launch.
		add(claudelaunch.SessionVariable, l.claude.session)
	}
	env = append(env, roleEnvironment(slot)...)
	env = append(env, corev1.EnvVar{Name: "POD_UID", ValueFrom: &corev1.EnvVarSource{
		FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.uid"},
	}})
	env = append(env, r.roleOperatorEnv(l)...)
	for _, name := range sortedKeys(spec.Env) {
		add(name, spec.Env[name])
	}
	// The launcher writes each launch credential into its private directory before the child
	// starts: no kubelet Secret propagation stands in the way of a role started in a running pod.
	for _, name := range sortedKeys(l.secrets) {
		add(name+"_FILE", generationDir(l.spec.Generation)+"/"+name)
	}
	env = append(env, r.providersPointers()...)
	// A Claude role is told Oh My Pi's two session variables too: Claude Code ignores them, and its
	// launcher reaches the table through them to keep the Claude session's files. A launch cannot
	// keep a pod whose session store differs from the configuration.
	if r.sessionStore.Kind.InDatabase() {
		add(ompsessions.StorageVariable, ompsessions.SQLStorage)
		add(ompsessions.DSNFileVariable, r.sessionDSNFile(l))
	}
	// A resume of a session another live process still holds exits non-zero after the lease wait
	// rather than moving the role onto a session id the daemon never recorded. A resume of a
	// session named by its id alone resumes a recorded session too, so it is held the same way; a
	// Claude role's resume is Claude Code's.
	if !l.runsClaude() && (spec.ResumeSessionFile != "" || spec.ResumeSession != "") {
		add(runtime.SessionExclusiveVariable, runtime.SessionExclusiveValue)
	}
	return env
}

// The helper for https://github.com is reset, then set to `legion git-credential`, and
// credential.useHttpPath is on for github.com, so git hands the helper the path whose owner picks
// the token. The issue's roles share the clone, and each can write its `.git/config` and hooks, so
// without the fsmonitor and hooks entries a `git status` or `git commit` of one role would run a
// program another planted, with the first role's credentials. These are two of the settings that
// can do so, not all: a diff driver, a filter driver or a signing program a role plants in the
// shared clone still runs in a sibling's git, and the roles are no boundary against each other's
// code. The pack settings make every git a role runs, the git jj runs for a push or a fetch among
// them, map packs in small windows whatever image the deployment runs; a role's own `-c` still
// overrides one for its command.
var gitConfigPairs = slices.Concat(workspace.GitHubCredentialPairs(), [][2]string{
	{"core.fsmonitor", ""},
	{"core.hooksPath", "/dev/null"},
}, workspace.PackWindowConfig())

// GitConfigPairs is the git settings every role process of a pod gets, for `legion gh`, which hands
// the git gh runs a caller's GIT_CONFIG pair only where it is one of these, key and value alike.
func GitConfigPairs() [][2]string { return slices.Clone(gitConfigPairs) }

// GitConfigEnv is gitConfigPairs as git's GIT_CONFIG_* environment, which git reads after every
// configuration file, the repository's own `.git/config` among them, as it reads `-c`. The reset
// drops every helper a configuration file names for github.com, the image's or a repository's, and
// the helper it sets is the one the issue's clone already names, so git in the clone asks what it
// asked before. Any other host is left to the configuration files.
func GitConfigEnv() []corev1.EnvVar {
	env := []corev1.EnvVar{{Name: "GIT_CONFIG_COUNT", Value: strconv.Itoa(len(gitConfigPairs))}}
	for i, pair := range gitConfigPairs {
		env = append(env,
			corev1.EnvVar{Name: "GIT_CONFIG_KEY_" + strconv.Itoa(i), Value: pair[0]},
			corev1.EnvVar{Name: "GIT_CONFIG_VALUE_" + strconv.Itoa(i), Value: pair[1]})
	}
	return env
}

func (r *Runtime) launchEnvironment(l launch) ([]corev1.EnvVar, []string) {
	var resolved []corev1.EnvVar
	var plain []string
	for _, entry := range r.mainEnvironment(l) {
		if entry.ValueFrom != nil {
			resolved = append(resolved, entry)
		} else {
			plain = append(plain, entry.Name+"="+entry.Value)
		}
	}
	return resolved, plain
}

const connectFlag = "--connect"

type handedAddress struct{ name, value string }

// The broker is set only where enrolled, so the record of a generation in a pod that carries no
// enrollment says what it was handed, which is no broker at all. The stream is fixed for the pod's
// life, so a pod a daemon created under another stream dials it until the pod is replaced; the
// others are fixed for the generation's life, and the Sandbox records them per slot so a daemon
// restarted under other addresses can tell.
func (r *Runtime) handedAddresses(enrolled bool) []handedAddress {
	brokerURL := ""
	if enrolled {
		brokerURL = r.agentSecrets.URL
	}
	return []handedAddress{
		{connectFlag, r.streamURL},
		{"LEGION_DAEMON_URL", r.daemonURL},
		{"ENVOY_NATS_URL", strings.Join(r.natsURLs, ",")},
		{"ENVOY_URL", r.envoyURL},
		{"DISPATCH_URL", r.dispatchURL},
		{"AGENT_SECRETS_URL", brokerURL},
	}
}

// The image's PATH follows, since a container's env PATH replaces it. No directory of the tree
// volume: the gh, git and jj an agent runs are the image's.
func podPath(legionDir string) string {
	entries := []string{legionDir}
	for _, entry := range strings.Split(imagePath, ":") {
		if entry != legionDir {
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, ":")
}

// A copy so that a pod's own selector never writes the operator's.
func (r *Runtime) nodeSelector() map[string]string {
	return maps.Clone(r.scheduling.NodeSelector)
}

// A copy so that a pod's own list never writes the operator's.
func (r *Runtime) tolerations() []corev1.Toleration {
	return slices.Clone(r.scheduling.Tolerations)
}

// A microVM pod's tolerations drop any the operator gave of computeClassKey, which tolerates the
// class being replaced. The RuntimeClass adds the sandbox's own selector and toleration at
// admission.
func (r *Runtime) placement(l launch) (runtimeClass string, selector map[string]string, tolerations []corev1.Toleration) {
	selector, tolerations = r.nodeSelector(), r.tolerations()
	if l.microVM == nil {
		return gvisor, selector, tolerations
	}
	class := l.microVM.ComputeClass
	if selector == nil {
		selector = map[string]string{}
	}
	selector[computeClassKey] = class
	tolerations = slices.DeleteFunc(tolerations, func(t corev1.Toleration) bool { return t.Key == computeClassKey })
	tolerations = append(tolerations, corev1.Toleration{
		Key: computeClassKey, Operator: corev1.TolerationOpEqual, Value: class, Effect: corev1.TaintEffectNoSchedule,
	})
	return l.microVM.RuntimeClass, selector, tolerations
}

func restrictedContainer() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }
