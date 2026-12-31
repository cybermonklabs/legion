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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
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
	roleRuntimeVolume           = "role-runtime"
	roleSecretsVolume           = "role-secrets"
	roleProbeVolume             = "role-probe"
	testPGVolume                = "testpg"
	workloadIdentityTokenVolume = "workload-identity-token"
	sessionWriterTokenVolume    = "session-writer-token"
)

const (
	agentSecretsTokenVolume    = "agent-secrets-token"
	agentSecretsExchangeVolume = "agent-secrets-exchange"
	roleBrokerKeysVolume       = "role-broker-keys"
)

const (
	poolKey = "legion.dev/pool"
	gvisor  = "gvisor"
)

const computeClassKey = "cloud.google.com/compute-class"

const kataDefaultMemoryAnnotation = "io.katacontainers.config.hypervisor.default_memory"

const (
	doNotDisruptAnnotation = "karpenter.sh/do-not-disrupt"
	safeToEvictAnnotation  = "cluster-autoscaler.kubernetes.io/safe-to-evict"
)

const podUser = 1000

var runtimeOwned = func() map[string]bool {
	owned := map[string]bool{
		"LEGION_TREE": true, "LEGION_ISSUE": true, "LEGION_ISSUE_TRAILER": true, "LEGION_ROLE": true, "LEGION_CONTROLLER": true,
		"LEGION_GENERATION": true, "LEGION_PROJECT": true, "LEGION_DAEMON_URL": true,
		"LEGION_STATE_DIR": true, "LEGION_WORKSPACE": true, "ENVOY_NATS_URL": true, "ENVOY_URL": true,
		"DISPATCH_URL": true, "GH_CONFIG_DIR": true, "GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_HOST": true,
		"LEGION_GH_OWNERS_DIR": true, "LEGION_GH_PATH": true,
		"PATH": true, "PI_SHELL_PREFIX": true, "GIT_TERMINAL_PROMPT": true, leakguard.CheckVar: true, leakguard.CheckerVar: true,
		"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true,
		"TMPDIR": true, "GOCACHE": true, "GOMODCACHE": true, "BUN_INSTALL_CACHE_DIR": true,
		"POD_UID": true, bootTokenKey + "_FILE": true, dispatchTokenKey + "_FILE": true,
		"AGENT_SECRETS_URL": true, "AGENT_SECRETS_KEY_DIR": true,
		"UV_PYTHON_INSTALL_DIR": true, "UV_CACHE_DIR": true, "UV_LINK_MODE": true,
		"CLAUDE_CONFIG_DIR": true, "CLAUDE_CODE_DISABLE_CRON": true, claudeRuntimeVariable: true,
		claudelaunch.SessionVariable: true, ompsessions.StorageVariable: true, ompsessions.DSNFileVariable: true,
		launcher.TestPGVariable:          true,
		runtime.SessionExclusiveVariable: true,
		runtime.SystemPromptArmsVariable: true,
	}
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
	owned[workspace.ReviewBaseRefEnv] = true
	owned[workspace.ReviewComparisonEnv] = true
	owned[workspace.ReviewCheckoutOnlyEnv] = true
	owned[workspace.ReviewGitExecEnv] = true
	owned[workspace.TaskRepositoryVariable] = true
	owned[workspace.TaskDefaultBranchVariable] = true
	return owned
}()

// latticeOwned is what the runtime sets in an issue pod whose workspace uses Lattice. A launch spec
// sets none of it. The operator's runtime.kubernetes.pod.env may set it for a pod that uses no
// Lattice (CheckPod with lattice false), as before Lattice.
var latticeOwned = map[string]bool{latticeServerVariable: true}

var composed = map[string]string{
	settingsOverlays:                "the runtime composes in every pod from the operator's own overlays and the role's own (role_config_files)",
	runtime.SpendAttributesVariable: "the runtime composes in every pod from the operator's own attributes and the launch's issue and role",
}

var runtimeOwnedOrComposed = func() map[string]bool {
	names := maps.Clone(runtimeOwned)
	maps.Copy(names, latticeOwned)
	for name := range composed {
		names[name] = true
	}
	return names
}()

var exchangeOwned = map[string]bool{machineIdentityVariable: true, machineTokenFileVariable: true}

var runtimeOwnedComposedOrExchange = func() map[string]bool {
	names := maps.Clone(runtimeOwnedOrComposed)
	maps.Copy(names, exchangeOwned)
	return names
}()

var brokerOwned = map[string]bool{shimwire.DispatchTokenBrokerVariable: true}

var runtimeOwnedComposedExchangeOrBroker = func() map[string]bool {
	names := maps.Clone(runtimeOwnedComposedOrExchange)
	maps.Copy(names, brokerOwned)
	return names
}()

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

const (
	machineIdentityVariable  = "AGENT_SECRETS_MACHINE_IDENTITY"
	machineTokenFileVariable = "AGENT_SECRETS_MACHINE_TOKEN_FILE"
	kubernetesIdentity       = "kubernetes"
)

const testPGStartDSN = "postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable"

var sessionStoreVariables = []string{ompsessions.StorageVariable, ompsessions.DSNFileVariable}

const providersDSNFile = ProvidersDir + "/" + ompsessions.DSNFileName

var sessionProxyFlagNames = [3]string{"--session-instance", "--session-database", "--session-user"}

const sessionProxyAccountFlag = "--session-impersonate-service-account"

const sessionWriterAudienceFlag = "--session-writer-audience"

func legionVolumeNames(roles []claim.Role, exchange, blockWork, lattice bool) []string {
	names := []string{
		issueVolume, provisionVolume, tempVolume, configVolume, providersVolume, agentSecretsTokenVolume, workloadIdentityTokenVolume,
		sessionWriterTokenVolume, roleHomesVolume, roleProbeVolume, testPGVolume, vwsVolume, vwsDiskVolume, vwsGitCacheVolume,
		poolTokenVolume, storeTokenVolume,
		roleRuntimeVolume, roleSecretsVolume, roleBrokerKeysVolume,
	}
	if exchange {
		names = append(names, agentSecretsExchangeVolume)
	}
	if blockWork {
		names = append(names, workDiskMountVolume, workDiskStateVolume)
	}
	if lattice {
		names = append(names, latticeTokenVolume, latticeCAVolume)
	}
	for _, role := range roles {
		for _, prefix := range claim.SlotVolumePrefixes {
			names = append(names, roleVolume(prefix, role))
		}
	}
	slices.Sort(names)
	return names
}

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

func legionMountPaths(exchange, blockWork, lattice bool) []string {
	paths := []string{
		TreeRoot, LauncherDir, LauncherPrivateDir, StateDir, xdgConfigHome, ProvidersDir,
		AgentSecretsKeyDir, AgentSecretsTokenDir, GHConfigDir, RolesDir, HomeMountsDir, RoleProbeDir,
		ControllerWorkloadIdentityDir, TestPGLogFile, VWSRoot,
	}
	if exchange {
		paths = append(paths, AgentSecretsExchangeDir)
	}
	if blockWork {
		paths = append(paths, workDiskPath)
	}
	slices.Sort(paths)
	if lattice {
		paths = append(paths, latticeTokenDir, latticeCADir)
	}
	return paths
}

var roleNamespacePaths = []string{"/dev/shm", "/run/lock", "/tmp", "/var/tmp"}

var roleReplacedPaths = []string{"/dev/mqueue", "/dev/ptmx", "/dev/pts", "/proc"}

type launch struct {
	spec             runtime.SpawnSpec
	name             string
	kind             podKind
	microVM          *MicroVM
	virtual          *Virtual
	lattice          *Lattice
	roles            []claim.Role
	agentRoles       map[claim.Agent]claim.Role
	workspace        string
	taskBranches     []string
	secrets          map[string]string
	prompt           string
	promptArms       string
	cacheURL         string
	gitCacheURL      string
	gitHubDirs       map[claim.Role][]string
	gitHubOwners     []string
	gitHubDefault    string
	gitHubCredential *shimwire.LauncherGitHubCredential
	gh               string
	claude           claudeInputs
	codex            codexInputs
	codexArms        codexArmExposure
	omp              ompInputs
	kept             *keptPod
	gatewayMark      gatewayMark
	pool             bool
	workDiskNonce    string
}

type gatewayMark struct {
	high bool
	seq  int64
}

func (l launch) workingDir() string {
	if l.virtual != nil {
		return TreeRoot
	}
	return l.workspace
}

func (l *launch) keepWorkspace(repo ghrepo.Repository) error {
	if _, issue := l.kind.(issuePod); !issue || l.spec.TaskPodUID != "" && l.spec.TaskRepositoryCredential != nil {
		return nil
	}
	if l.kept.virtual == (l.virtual != nil) && repo == l.spec.Repository {
		return nil
	}
	root := TreeRoot
	if l.kept.virtual {
		root = VWSRoot
	}
	located, err := workspace.Location(root, repo, l.spec.Issue)
	if err != nil {
		return err
	}
	l.workspace = located.Dir
	if l.runsCodex() && !l.kept.virtual {
		l.codex.writableRoots = codexCheckoutRoots(located, l.codex.work)
	}
	return nil
}

type keptPod struct {
	enrolled       bool
	trades         bool
	told           []string
	carried        []runtime.Variant
	leftOut        []string
	notCarried     []string
	overlaysRecord overlayRecordState
	checker        string
	recorded       bool
	virtual        bool
	lattice        bool
}

// usesLattice says whether the role starts in a pod whose workspace uses Lattice: a kept pod's own
// workspace mode, whatever the configuration now selects, or else the mode of the pod the launch
// renders.
func (l launch) usesLattice() bool {
	if l.kept != nil {
		return l.kept.lattice
	}
	return l.lattice != nil
}

const leakCheckerAnnotation = "legion.dev/leak-checker-manifest-sha256"

func (l launch) leakChecker(r *Runtime) string {
	if l.kept != nil {
		return l.kept.checker
	}
	return r.leakCheck.ManifestSHA256
}

const settingsOverlaysAnnotation = "legion.dev/settings-overlays"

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
	overlaysUnreadable overlayRecordState = "unreadable"
)

func (r *Runtime) settingsOverlaysRecord(roles []claim.Role) string {
	operator := recordList(r.operatorOverlays())
	record := overlayRecord{Roles: make(map[claim.Role]roleOverlayRecord, len(roles)), Arms: recordList(r.variantFiles)}
	for _, role := range roles {
		record.Roles[role] = roleOverlayRecord{Operator: operator, Own: recordList(r.roleConfigFiles[role])}
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		r.log.Error("sandbox runtime: the settings overlays record cannot be encoded; the pod is built with none", "error", err)
		return ""
	}
	return string(encoded)
}

func recordList(files []string) []string {
	if files == nil {
		return []string{}
	}
	return files
}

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

func (r *Runtime) enrollsIn(pod *corev1.PodSpec, role claim.Role) bool {
	return r.agentSecrets != nil && (pod == nil || carriesEnrollment(*pod, role))
}

func (l launch) enrolls(r *Runtime) bool {
	if l.kept != nil {
		return l.kept.enrolled
	}
	return r.enrollsIn(nil, l.spec.Role)
}

func (r *Runtime) exchangeIn() bool {
	return r.agentSecrets != nil && r.agentSecrets.ExchangeAudience != ""
}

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

func (l launch) overlays(r *Runtime) (files []string, carried []runtime.Variant) {
	if l.kept != nil {
		return l.kept.told, l.kept.carried
	}
	return withVariantOverlays(l.spec.OwnConfigFiles(r.roleConfigFiles), runtime.VariantOverlays(l.spec.Variants)), l.spec.Variants
}

type codexArmExposure struct {
	carried    []runtime.Variant
	leftOut    []string
	notCarried []string
}

func codexExperimentArms(variants []runtime.Variant) codexArmExposure {
	var exposure codexArmExposure
	var excludedFiles []string
	for _, arm := range variants {
		if len(arm.ConfigFiles) == 0 {
			exposure.carried = append(exposure.carried, arm)
			continue
		}
		exposure.notCarried = append(exposure.notCarried, arm.Experiment+"/"+arm.Name)
		field := armOverlaysField(arm)
		for _, file := range arm.ConfigFiles {
			if slices.Contains(excludedFiles, file) {
				continue
			}
			excludedFiles = append(excludedFiles, file)
			exposure.leftOut = append(exposure.leftOut, field+" "+file+": Codex does not read "+settingsOverlays)
		}
	}
	return exposure
}

func withVariantOverlays(own, variants []string) []string {
	if len(variants) == 0 {
		return own
	}
	return slices.Concat(own, variants)
}

type claudeInputs struct {
	legion  string
	session string
	resume  bool
	mcp     string
	servers map[string]claudelaunch.Server
}

type ompInputs struct {
	session string
	resume  bool
}

func ompSessionOf(spec runtime.SpawnSpec) (ompInputs, error) {
	if spec.ResumeSession != "" {
		return ompInputs{session: spec.ResumeSession}, nil
	}
	if spec.ResumeSessionFile == "" {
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

func (l launch) runsOMP() bool { return runtime.Of(l.spec.Backend) == runtime.BackendOmp }

func (l launch) resumesOMP() bool {
	return l.runsOMP() && (l.spec.ResumeSessionFile != "" || l.spec.ResumeSession != "")
}

func (l launch) slot() claim.Agent {
	slot, _ := l.spec.Claim.Slot()
	return slot
}

func (r *Runtime) prepare(spec runtime.SpawnSpec) (launch, error) {
	if err := runtime.ValidateSpawnSpec(spec, r.specOwned()); err != nil {
		return launch{}, err
	}
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("sandbox launch %s: "+format, append([]any{spec.Claim}, args...)...)
	}
	if _, ok := spec.Secrets[provisionTokenKey]; ok {
		return launch{}, refuse("secret %s is a key the runtime writes itself", provisionTokenKey)
	}
	if !spec.PhaseCommits.Known {
		return launch{}, refuse("the spec does not say whether %s commits in its phase (PhaseCommits), so the runtime cannot tell whether it is a review role", spec.Role)
	}
	if spec.AgentProgram != "" && spec.Role != claim.RoleImplementer {
		return launch{}, refuse("the %s reads no task of its own from Dispatch, and only the %s runs its program through the launcher: order the %s without an agent program",
			spec.Role, claim.RoleImplementer, spec.Role)
	}
	slot, _ := spec.Claim.Slot()
	l := launch{spec: spec, name: r.sandboxOf(spec.Claim), kind: podKindFor(spec.Role), gh: r.tools.GH}
	where := r.sandboxConfig.Controller()
	if _, issue := l.kind.(issuePod); issue {
		where = r.sandboxConfig.Of(spec.Issue)
		virtualRepository := spec.Repository.String()
		if spec.KeepIssueVolume {
			virtualRepository = ""
		}
		if r.sandboxConfig.VirtualWorkspace(spec.Issue, virtualRepository) {
			l.virtual = r.sandboxConfig.Virtual
		} else {
			l.lattice = r.sandboxConfig.latticeWorkspace(spec.Issue, spec.Repository.String(), spec.KeepIssueVolume)
		}
	}
	r.workspaceCache(&l)
	if where == SandboxMicroVM {
		l.microVM = r.sandboxConfig.MicroVM
		if l.microVM != nil && l.microVM.BlockWork.selectsIssue(spec.Issue) {
			switch {
			case l.virtual != nil:
				return launch{}, refuse("runtime.kubernetes.sandbox.microvm.block_work selects this issue, which already uses a virtual workspace")
			case l.lattice != nil:
				return launch{}, refuse("runtime.kubernetes.sandbox.microvm.block_work selects this issue, which already uses a Lattice workspace")
			}
		}
	}
	if spec.KeepIssueVolume {
		if l.microVM == nil {
			return launch{}, refuse("a kept issue volume requires a non-virtual microVM")
		}
		l.microVM = l.microVM.retainingVolume()
	}
	if l.lattice != nil && !l.runsOMP() && !l.runsClaude() {
		return launch{}, refuse("runtime.kubernetes.sandbox.lattice selects this issue, and the %s backend has no save hook: it cannot send the Lattice save request that a Lattice workspace needs after each tool that can write; run the role on Oh My Pi or Claude Code, or leave the issue out of the Lattice selection",
			runtime.Of(spec.Backend))
	}
	if l.runsCodex() {
		codex, err := r.codexInputs(l)
		if err != nil {
			return launch{}, refuse("%v", err)
		}
		l.codex = codex
		l.codexArms = codexExperimentArms(spec.Variants)
	}
	if l.runsClaude() {
		if spec.ResumeSession != "" && spec.AgentProgram == "" {
			return launch{}, refuse("a Claude Code claim resumes its session from its recorded transcript, never by the session id %s alone", spec.ResumeSession)
		}
		mcp, err := claudelaunch.MCPConfig(claudeBun, claudePluginDir, claudeConfigDir(slot))
		if err != nil {
			return launch{}, refuse("its Claude Code MCP configuration: %v", err)
		}
		l.claude = claudeInputs{legion: r.tools.Legion, session: claudelaunch.NewSessionID(), mcp: string(mcp),
			servers: claudelaunch.MCPServers(claudeBun, claudePluginDir, claudeConfigDir(slot))}
		if spec.ResumeSessionFile != "" {
			session, err := claudelaunch.ResumeSession(claudeConfigDir(slot), spec.ResumeSessionFile)
			if err != nil {
				return launch{}, refuse("%v", err)
			}
			l.claude.session, l.claude.resume = session, true
		} else if spec.ResumeSession != "" {
			l.claude.session, l.claude.resume = spec.ResumeSession, true
		}
	}
	if l.runsOMP() && l.trades(r) {
		omp, err := ompSessionOf(spec)
		if err != nil {
			return launch{}, refuse("%v", err)
		}
		l.omp = omp
	}
	if r.captureSessionEvidence && l.runsOMP() && l.omp.session == "" {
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
	for _, name := range r.providersSecrets {
		delete(secrets, name)
	}
	l.secrets, l.prompt, l.promptArms = secrets, prompt, promptArms
	if err := l.checkStartFrame(launcherCommand(l, r)); err != nil {
		return launch{}, refuse("%w", err)
	}
	return l, nil
}

// latticeRenderRefusal refuses a pod that the launch renders with a Lattice workspace when the
// operator's pod collides with the Lattice credential volumes and mounts that such a pod carries
// (CheckPod). It applies where a launch writes a pod of its own: a new Sandbox, a relabel that ends
// the previous tree's pod, and a replacement. A launch that keeps a live pod renders none, so a live
// Git pod keeps its Git workspace after its issue joins the Lattice selection.
func (r *Runtime) latticeRenderRefusal(l launch) error {
	if l.lattice == nil || r.latticePodRefusal == nil {
		return nil
	}
	return fmt.Errorf("sandbox launch %s: runtime.kubernetes.sandbox.lattice selects this issue, so its pod carries the Lattice credentials: %v", l.spec.Claim, r.latticePodRefusal)
}

func (r *Runtime) workspaceCache(l *launch) {
	if _, issue := l.kind.(issuePod); !issue {
		return
	}
	l.cacheURL, l.gitCacheURL = "", ""
	if l.virtual != nil {
		l.gitCacheURL = gitCacheRepository(l.virtual.GitCache, l.spec.Repository)
	} else if l.lattice == nil {
		l.cacheURL = r.cacheURL(CacheSandboxName(r.project, l.spec.Repository))
	}
}

func SessionOnVolume(file, root string) (string, error) {
	rest, ok := strings.CutPrefix(file, ompSessionsDir+"/")
	if !ok || rest == "" || filepath.Clean(rest) != rest || strings.HasPrefix(rest, "../") {
		return "", fmt.Errorf("recorded OMP session file %s is not under %s, the only directory a pod kept sessions in; it names no place on a tree volume",
			file, ompSessionsDir)
	}
	return filepath.Join(root, SessionsSubPath, rest), nil
}

func SessionFromVolume(file, root string) (string, error) {
	sessions := filepath.Join(root, SessionsSubPath)
	relative, err := filepath.Rel(sessions, filepath.Clean(file))
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("session file %s is not under %s", file, sessions)
	}
	return filepath.Join(ompSessionsDir, relative), nil
}

func (l launch) agentArgv(agent []string) []string {
	if l.runsClaude() {
		return l.claudeArgv()
	}
	if l.runsCodex() {
		return codexInstall.Argv(l.codex.legion, l.codex.base, l.codex.model, systemPromptPath(l.spec.Generation), runtime.CodexPodTokenFile, l.codex.writableRoots...)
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
		Lattice:    l.usesLattice(),
	}
	current, legacy := claudelaunch.Layouts(paths, args)
	argv := make([]string, 0, 8+len(current.Argv)+len(legacy.Argv))
	argv = append(argv, "/bin/sh", "-c", claudePluginSelector, "legion-claude-plugins",
		claudePluginDir, current.Manifest, legacy.Manifest, strconv.Itoa(len(current.Argv)))
	argv = append(argv, current.Argv...)
	return append(argv, legacy.Argv...)
}

func (r *Runtime) labels(l launch) map[string]string { return l.kind.labels(r.project, l) }

func (r *Runtime) diskSpec(l launch) corev1.PersistentVolumeClaimSpec {
	return claimSpec(r.storageClass, r.volumeSize, l.kind, l.microVM)
}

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

func microVMDiskClass(kind podKind, microVM *MicroVM) string {
	if _, issue := kind.(issuePod); issue && microVM != nil {
		return microVM.StorageClass
	}
	return ""
}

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

func (r *Runtime) podTemplate(l launch) podTemplate {
	_, providersMounts := r.providers()
	runtimeClass, selector, tolerations := r.placement(l)
	spec := corev1.PodSpec{
		RestartPolicy:                 corev1.RestartPolicyAlways,
		TerminationGracePeriodSeconds: new(int64(math.Ceil(r.terminationGrace.Seconds()))),
		AutomountServiceAccountToken:  new(false),
		ServiceAccountName:            l.kind.serviceAccount(r),
		EnableServiceLinks:            new(false),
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
	if work := l.blockWork(); work != nil {
		r.withIssueBlockWork(l, work, &spec)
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
	if l.blockWork() != nil && l.workDiskNonce != "" {
		annotations[workDiskFormat] = l.workDiskNonce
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
		labels[l.virtual.MetadataDenialLabel] = metadataDenied
	} else if l.lattice != nil {
		labels[labelWorkspace] = workspaceLattice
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

func (r *Runtime) launcherContainer(l launch, providersMounts []corev1.VolumeMount) corev1.Container {
	resolved, _ := r.launchEnvironment(l)
	if l.microVM != nil && l.microVM.Metadata != nil {
		resolved = r.appendLauncherMetadataEnv(resolved)
	}
	return l.kind.launcherContainer(r, l, resolved, providersMounts)
}

func (r *Runtime) appendLauncherMetadataEnv(env []corev1.EnvVar) []corev1.EnvVar {
	for _, name := range [...]string{
		launcher.MetadataProjectNumberVariable,
		launcher.MetadataInstanceIDVariable,
		launcher.MetadataInstanceZoneVariable,
	} {
		if value := r.pod.Env[name]; value != "" {
			env = append(env, corev1.EnvVar{Name: name, Value: value})
		}
	}
	return env
}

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

func (r *Runtime) volumes(l launch) []corev1.Volume {
	providers, _ := r.providers()
	memory := corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}
	var roleVolumes []corev1.Volume
	if _, issue := l.kind.(issuePod); !issue {
		role := claim.RoleController
		token := corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: roleSecretName(l.name, role), Items: []corev1.KeyToPath{{Key: LauncherTokenFile, Path: LauncherTokenFile}},
			DefaultMode: new(int32(0o440)),
		}}
		roleVolumes = append(roleVolumes,
			corev1.Volume{Name: roleVolume(claim.SlotVolumeLauncher, role), VolumeSource: token},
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

func issueRoleSecrets(l launch) corev1.Volume {
	sources := make([]corev1.VolumeProjection, 0, len(l.roles))
	for _, role := range l.roles {
		dir := string(role)
		dirs := l.gitHubDirs[role]
		items := make([]corev1.KeyToPath, 1, 1+2*len(dirs)+2)
		items[0] = corev1.KeyToPath{Key: LauncherTokenFile, Path: dir + "/" + launcher.RoleLauncherDir + "/" + LauncherTokenFile}
		items = appendGhItems(items, dirs, dir+"/"+launcher.RoleGHDir+"/")
		sources = append(sources, corev1.VolumeProjection{Secret: &corev1.SecretProjection{
			LocalObjectReference: corev1.LocalObjectReference{Name: roleSecretName(l.name, role)}, Items: items,
		}})
	}
	return corev1.Volume{Name: roleSecretsVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)), Sources: sources,
	}}}
}

func ghItemsOf(dirs []string) []corev1.KeyToPath {
	return appendGhItems(nil, dirs, "")
}

func appendGhItems(items []corev1.KeyToPath, dirs []string, prefix string) []corev1.KeyToPath {
	if len(dirs) == 0 {
		return items
	}
	items = slices.Grow(items, 2*len(dirs)+2)
	for _, dir := range dirs {
		items = append(items,
			corev1.KeyToPath{Key: GitHubHostsKey(dir), Path: prefix + dir + "/" + ghconfig.HostsFile},
			corev1.KeyToPath{Key: GitHubConfigKey(dir), Path: prefix + dir + "/" + ghconfig.ConfigFile},
		)
	}
	return append(items, corev1.KeyToPath{Key: GitHubPairsKey, Path: prefix + ghconfig.PairsFile},
		corev1.KeyToPath{Key: PrepushRepositoriesKey, Path: prefix + ghconfig.PrepushRepositoriesFile})
}

func (r *Runtime) agentSecretsVolumes(kind podKind, roles []claim.Role) []corev1.Volume {
	broker := r.agentSecrets
	if broker == nil {
		return nil
	}
	volumes := []corev1.Volume{{Name: agentSecretsTokenVolume, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)),
		Sources:     []corev1.VolumeProjection{{ServiceAccountToken: brokerTokenProjection(broker)}},
	}}}}
	if _, issue := kind.(issuePod); issue {
		volumes = append(volumes, corev1.Volume{Name: roleBrokerKeysVolume, VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(int64(len(roles))<<20, resource.BinarySI)},
		}})
	} else {
		for _, role := range roles {
			volumes = append(volumes, corev1.Volume{Name: roleVolume(claim.SlotVolumeAgentSecretsKey, role), VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(1<<20, resource.BinarySI)},
			}})
		}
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

const workloadIdentityTokenSeconds = 3600

func workloadIdentityVolumes(l launch) []corev1.Volume {
	if l.microVM == nil || l.microVM.Metadata == nil {
		return nil
	}
	return []corev1.Volume{projectedTokenVolume(workloadIdentityTokenVolume, l.microVM.Metadata.WorkloadPool, launcher.WorkloadIdentityTokenFile)}
}

func projectedTokenVolume(name, audience, path string) corev1.Volume {
	expiry := int64(workloadIdentityTokenSeconds)
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		DefaultMode: new(int32(0o440)),
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
			Audience: audience, ExpirationSeconds: &expiry, Path: path,
		}}},
	}}}
}

func (r *Runtime) sessionWriterAudience() string {
	if r.sessionStore.Kind != ompsessions.StoreCloudSQLIAM {
		return ""
	}
	return r.sessionStore.Database.WriterAudience
}

func (r *Runtime) sessionWriterVolumes() []corev1.Volume {
	audience := r.sessionWriterAudience()
	if audience == "" {
		return nil
	}
	return []corev1.Volume{projectedTokenVolume(sessionWriterTokenVolume, audience, launcher.SessionWriterTokenFile)}
}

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

func providerEntry(variable string) string {
	if redact.TokenShaped(variable) {
		return "a provider_keys variable that holds a token's run"
	}
	return "provider_keys." + variable
}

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

func (r *Runtime) operatorOverlays() []string {
	return capabilities.OverlayEntries(r.pod.Env[settingsOverlays])
}

const settingsOverlays = "PI_CONFIG_FILES"

func (r *Runtime) roleOperatorEnv(l launch) []corev1.EnvVar {
	env := r.operatorEnv()
	spec := l.spec
	if l.runsCodex() {
		env = slices.DeleteFunc(env, func(entry corev1.EnvVar) bool { return entry.Name == settingsOverlays })
		spec.Variants = l.codexArms.carried
	} else {
		overlays, carried := l.overlays(r)
		told := strings.Join(overlays, ":")
		env = composeEntry(env, settingsOverlays, func(operator string) string {
			switch {
			case l.kept != nil, operator == "":
				return told
			case told == "":
				return operator
			default:
				return operator + ":" + told
			}
		})
		spec.Variants = carried
	}
	return composeEntry(env, runtime.SpendAttributesVariable, func(operator string) string {
		return runtime.SpendResourceAttributes(operator, spec)
	})
}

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

func roleStateHome(slot claim.Agent) string {
	return scratchRoot + "/state/" + string(slot)
}

func claudeConfigDir(slot claim.Agent) string {
	return roleStateHome(slot) + "/claude"
}

const claudeRuntimeDir = StateDir + "/claude-run"

const claudeRuntimeVariable = "XDG_RUNTIME_DIR"

const (
	uvPythonRoot = TreeRoot + "/uv/python"
	uvCacheDir   = TreeRoot + "/uv/cache"
	uvLinkMode   = "copy"
)

func uvPythonDir(issue string) string {
	return uvPythonRoot + "/" + dnsName(issue, maxNameLength)
}

const (
	goBuildCache = TreeRoot + "/go/build"
	goModCache   = TreeRoot + "/go/mod"
)

func (r *Runtime) initEnvironment(l launch) []corev1.EnvVar {
	var cache []corev1.EnvVar
	switch {
	case l.gitCacheURL != "":
		cache = []corev1.EnvVar{
			{Name: workspace.GitCacheURLVariable, Value: l.gitCacheURL},
			{Name: workspace.GitCacheCAFileVariable, Value: ProvisionDir + "/" + gitCacheCASecretKey},
		}
	case l.lattice == nil:
		cache = []corev1.EnvVar{
			{Name: "LEGION_REPOSITORY_CACHE_URL", Value: l.cacheURL},
			{Name: repocache.CacheTokenFileEnv, Value: ProvisionDir + "/" + cacheTokenKey},
		}
	}
	var tasks []corev1.EnvVar
	if len(l.taskBranches) > 0 {
		tasks = []corev1.EnvVar{{Name: workspace.TaskBranchesEnv, Value: strings.Join(l.taskBranches, "\n")}}
	}
	return slices.Concat([]corev1.EnvVar{
		{Name: "PATH", Value: imagePath},
		{Name: "TMPDIR", Value: initTempDir},
		{Name: "LEGION_PROVISION_TOKEN_FILE", Value: ProvisionDir + "/" + provisionTokenKey},
	}, cache, tasks, xdgEnvironment(), r.gitOriginEnvironment())
}

func (r *Runtime) ProvisionBound() time.Duration {
	return r.provisionBound
}

func (r *Runtime) LaunchBound() time.Duration {
	return r.launchBound
}

func (r *Runtime) mainEnvironment(l launch) []corev1.EnvVar {
	spec := l.spec
	slot := l.slot()
	env := l.kind.agentEnv(l)
	add := func(name, value string) { env = append(env, corev1.EnvVar{Name: name, Value: value}) }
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
	if r.leakCheck.Configured() {
		add(leakguard.CheckVar, leakguard.InstalledCheck)
		if checker := l.leakChecker(r); checker != "" {
			add(leakguard.CheckerVar, checker)
		}
	}
	if l.enrolls(r) {
		add("AGENT_SECRETS_URL", r.agentSecrets.URL)
		add("AGENT_SECRETS_KEY_DIR", AgentSecretsKeyDir)
	}
	if l.trades(r) {
		add(machineIdentityVariable, kubernetesIdentity)
		add(machineTokenFileVariable, AgentSecretsExchangeDir+"/"+AgentSecretsExchangeFile)
	}
	if l.brokersDispatch(r) {
		add(shimwire.DispatchTokenBrokerVariable, "1")
	}
	if _, issue := l.kind.(issuePod); issue && r.testPostgres {
		add(launcher.TestPGVariable, testPGStartDSN)
	}
	if l.runsClaude() {
		for _, pair := range claudelaunch.Environment(claudeConfigDir(slot)) {
			name, value, _ := strings.Cut(pair, "=")
			add(name, value)
		}
		add(claudelaunch.SessionVariable, l.claude.session)
		add(claudeRuntimeVariable, claudeRuntimeDir)
	}
	env = append(env, roleEnvironment(slot)...)
	env = append(env, corev1.EnvVar{Name: "POD_UID", ValueFrom: &corev1.EnvVarSource{
		FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.uid"},
	}})
	env = append(env, r.roleOperatorEnv(l)...)
	for _, name := range sortedKeys(spec.Env) {
		add(name, spec.Env[name])
	}
	for _, name := range sortedKeys(l.secrets) {
		add(name+"_FILE", generationDir(l.spec.Generation)+"/"+name)
	}
	env = append(env, r.providersPointers()...)
	if r.sessionStore.Kind.InDatabase() && !l.runsCodex() {
		add(ompsessions.StorageVariable, ompsessions.SQLStorage)
		add(ompsessions.DSNFileVariable, r.sessionDSNFile(l))
	}
	if l.runsCodex() {
		env = slices.DeleteFunc(env, func(v corev1.EnvVar) bool { return runtime.ReplacedByCodex(v.Name) })
		for _, pair := range codexInstall.Environment(l.codex.home, systemPromptPath(spec.Generation), spec) {
			name, value, _ := strings.Cut(pair, "=")
			add(name, value)
		}
		add(runtime.CodexWorkDirectoryVariable, l.codex.work)
	}
	if l.resumesOMP() || (l.runsOMP() && l.omp.session != "") {
		add(runtime.SessionExclusiveVariable, runtime.SessionExclusiveValue)
	}
	return env
}

var gitConfigPairs = slices.Concat(workspace.GitHubCredentialPairs(), [][2]string{
	{"core.fsmonitor", ""},
	{"core.hooksPath", "/dev/null"},
}, workspace.PackWindowConfig())

func GitConfigPairs() [][2]string { return slices.Clone(gitConfigPairs) }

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

func podPath(legionDir string) string {
	entries := []string{legionDir}
	for _, entry := range strings.Split(imagePath, ":") {
		if entry != legionDir {
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, ":")
}

func (r *Runtime) nodeSelector() map[string]string {
	return maps.Clone(r.scheduling.NodeSelector)
}

func (r *Runtime) tolerations() []corev1.Toleration {
	return slices.Clone(r.scheduling.Tolerations)
}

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
