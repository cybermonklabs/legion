package config

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

type Kubernetes struct {
	Namespace              string
	Image                  string
	StorageClass           string
	IssueVolume            string
	Kubeconfig             string
	Context                string
	Scheduling             Scheduling
	Sandbox                SandboxConfig
	Resources              PodResources
	controllerNamed        bool
	Pod                    PodConfig
	AgentSecrets           *AgentSecretsConfig
	SessionStore           ompsessions.Store
	CaptureSessionEvidence bool
	Plugins                *PluginsConfig
	PluginsFromBinary      bool
	Setup                  []string
	RepositoryCache        RepositoryCacheConfig
	TestPostgres           bool
	TestPostgresDisk       string
	MemoryGuard            MemoryGuardConfig
	VolumeTrim             VolumeTrimConfig
}

type RepositoryCacheConfig struct {
	Volume         string
	RefreshMinutes int
	RetainHours    int
	Resources      Reservation
	Bucket         string
	ServiceAccount string
}

var defaultRepositoryCache = RepositoryCacheConfig{
	Volume: "20Gi", RefreshMinutes: 10, RetainHours: 168,
	Resources: Reservation{CPU: "1", CPURequest: "1", Memory: "4Gi", MemoryRequest: "4Gi", EphemeralStorage: "2Gi", EphemeralStorageRequest: "1Gi"},
}

func DefaultRepositoryCache() RepositoryCacheConfig { return defaultRepositoryCache }

type MemoryGuardConfig struct {
	IssuePods              MemoryGuardPodConfig
	ControllerPod          MemoryGuardPodConfig
	IssuePodsActPercentSet bool
}

type MemoryGuardPodConfig struct {
	Enabled              bool
	ActPercent           int
	FloorPercent         int
	WaitSeconds          int
	IntervalMilliseconds int
}

func DefaultMemoryGuard() MemoryGuardConfig {
	issue := MemoryGuardPodConfig{
		Enabled:              true,
		ActPercent:           shimwire.MemoryGuardIssueActDefault,
		FloorPercent:         shimwire.MemoryGuardFloorDefault,
		WaitSeconds:          shimwire.MemoryGuardWaitDefault,
		IntervalMilliseconds: shimwire.MemoryGuardIntervalDefault,
	}
	controller := issue
	controller.ActPercent = shimwire.MemoryGuardControllerActDefault
	controller.WaitSeconds = shimwire.MemoryGuardControllerWaitDefault
	return MemoryGuardConfig{IssuePods: issue, ControllerPod: controller}
}

type VolumeTrimConfig struct {
	Enabled         bool
	HighPercent     int
	LowPercent      int
	MinAgeMinutes   int
	IntervalSeconds int
}

var defaultVolumeTrim = VolumeTrimConfig{Enabled: true, HighPercent: 85, LowPercent: 70, MinAgeMinutes: 15, IntervalSeconds: 60}

func DefaultVolumeTrim() VolumeTrimConfig { return defaultVolumeTrim }

type PluginsConfig struct {
	PiLegion, PiEnvoy string
}

type Scheduling struct {
	NodeSelector  map[string]string
	Tolerations   []Toleration
	PriorityClass string
}

type Toleration struct{ Key, Operator, Value, Effect string }

type SandboxType string

const (
	SandboxGVisor  SandboxType = "gvisor"
	SandboxMicroVM SandboxType = "microvm"
)

type SandboxConfig struct {
	Type         SandboxType
	CanaryIssues []string
	MicroVM      *MicroVMConfig
	Virtual      *VirtualConfig
	Lattice      *LatticeConfig
}

type MicroVMConfig struct {
	ComputeClass    string
	RuntimeClass    string
	DefaultMemory   int
	StorageClass    string
	KeepVolume      bool
	KeepVolumeLimit *int
	BlockWork       *BlockWorkConfig
	Metadata        *MetadataConfig
}

type BlockWorkConfig struct {
	Image, WorkerImage string
	Issues             []string
}

type MetadataConfig struct {
	WorkloadPool     string
	IdentityProvider string
	ServiceAccount   string
}

type LatticeConfig struct {
	Server       string
	Repositories []string
	Issues       []string
	UseSystemCA  bool
}

type VirtualConfig struct {
	Issues       []string
	Repositories []string
	DiskSize     string
	Listing      VirtualListing
	GitCache     string
	WarmPool     map[string]int
}

type VirtualListing string

const (
	VirtualListingWhole VirtualListing = "whole"
	VirtualListingLazy  VirtualListing = "lazy"
)

func (c SandboxConfig) VirtualWorkspace(issue, repo string) bool {
	v := c.Virtual
	if v == nil || !c.runsInMicroVM(issue) {
		return false
	}
	return slices.Contains(v.Issues, issue) ||
		slices.ContainsFunc(v.Repositories, func(named string) bool { return strings.EqualFold(named, repo) })
}

func (c SandboxConfig) runsInMicroVM(issue string) bool {
	return (c.Type == SandboxMicroVM) != slices.Contains(c.CanaryIssues, issue)
}

func (c SandboxConfig) AnyMicroVM() bool {
	return c.Type == SandboxMicroVM || len(c.CanaryIssues) > 0
}

type PodResources struct {
	Issue, Controller Reservation
}

type Reservation struct {
	CPU, CPURequest, Memory, MemoryRequest, EphemeralStorage, EphemeralStorageRequest string
}

func (r Reservation) Reserved() bool {
	return r.CPU != "" && r.Memory != ""
}

func (r Reservation) Burstable() bool {
	return below(r.CPURequest, r.CPU) || below(r.MemoryRequest, r.Memory)
}

func below(request, limit string) bool {
	requested, limited := resource.MustParse(request), resource.MustParse(limit)
	return requested.Cmp(limited) < 0
}

var defaultResources = PodResources{
	Issue:      Reservation{CPU: "2", CPURequest: "2", Memory: "8Gi", MemoryRequest: "8Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi"},
	Controller: Reservation{CPU: "1", CPURequest: "1", Memory: "4Gi", MemoryRequest: "4Gi", EphemeralStorage: "10Gi", EphemeralStorageRequest: "1Gi"},
}

func DefaultResources() PodResources {
	return defaultResources
}

type PodConfig struct {
	Env                      map[string]string
	Volumes                  []corev1.Volume
	VolumeMounts             []corev1.VolumeMount
	ServiceAccount           string
	ControllerServiceAccount string
}

const (
	kubernetesKey      = "runtime.kubernetes"
	podKey             = kubernetesKey + ".pod"
	defaultIssueVolume = "50Gi"
	poolLabel          = "legion.dev/pool"
)

var imageDigestRef = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

type AgentSecretsConfig struct {
	URL                string
	TokenFile          string
	Audience           string
	TokenExpirySeconds int
	ExchangeAudience   string
	LauncherService    string
}

const DefaultAgentSecretsAudience = "cipher"

const DefaultLauncherService = "legion-daemon"

var launcherServiceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

const (
	agentSecretsKey           = kubernetesKey + ".agent_secrets"
	defaultTokenExpirySeconds = 3600
	minTokenExpirySeconds     = 600
	maxTokenExpirySeconds     = 3600
)

func readAgentSecrets(value *yaml.Node) (*AgentSecretsConfig, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", agentSecretsKey)
	}
	fields, err := describedMembers(value, agentSecretsKey, agentSecretsKey)
	if err != nil {
		return nil, err
	}
	if fields["operator"] != nil {
		return nil, fmt.Errorf("%s.operator was removed (LEGION-664): the daemon logs in with its own ServiceAccount token (token_file), which no person approves, so it names no approver; delete the key", agentSecretsKey)
	}
	block := &AgentSecretsConfig{Audience: DefaultAgentSecretsAudience, TokenExpirySeconds: defaultTokenExpirySeconds, LauncherService: DefaultLauncherService}
	if block.URL, err = requiredString(fields["url"], agentSecretsKey+".url", ""); err != nil {
		return nil, err
	}
	u, err := url.Parse(block.URL)
	if err != nil || !u.IsAbs() || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("%s.url must be an absolute URL with no path, query, fragment or user (not echoed)", agentSecretsKey)
	}
	if err := refuseNonASCIIHost(agentSecretsKey+".url host", u); err != nil {
		return nil, err
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !ProxylessLoopback(u.Hostname())) {
		return nil, fmt.Errorf("%s.url must use https unless the host is a loopback address", agentSecretsKey)
	}
	block.URL = strings.TrimSuffix(block.URL, "/")
	if block.TokenFile, err = requiredString(fields["token_file"], agentSecretsKey+".token_file", ""); err != nil {
		return nil, err
	}
	if !path.IsAbs(block.TokenFile) {
		return nil, fmt.Errorf("%s.token_file must be an absolute path", agentSecretsKey)
	}
	if audience, err := optionalString(fields["audience"], agentSecretsKey+".audience"); err != nil {
		return nil, err
	} else if audience != "" {
		block.Audience = audience
	}
	if fields["token_expiry_seconds"] != nil {
		expiry, err := readInt(fields["token_expiry_seconds"], agentSecretsKey+".token_expiry_seconds")
		if err != nil {
			return nil, err
		}
		if expiry == nil || *expiry < minTokenExpirySeconds || *expiry > maxTokenExpirySeconds {
			return nil, fmt.Errorf("%s.token_expiry_seconds must be between %d and %d", agentSecretsKey, minTokenExpirySeconds, maxTokenExpirySeconds)
		}
		block.TokenExpirySeconds = *expiry
	}
	if service, err := optionalString(fields["launcher_service"], agentSecretsKey+".launcher_service"); err != nil {
		return nil, err
	} else if service != "" {
		if !launcherServiceName.MatchString(service) {
			return nil, fmt.Errorf("%s.launcher_service must be a broker service name: 1 to 64 lowercase letters, digits and hyphens, starting and ending with a letter or digit, since the login also sends it as a host name", agentSecretsKey)
		}
		block.LauncherService = service
	}
	exchange, err := optionalString(fields["exchange_audience"], agentSecretsKey+".exchange_audience")
	if err != nil {
		return nil, err
	}
	if exchange == block.Audience {
		if !audienceShape(exchange) {
			return nil, fmt.Errorf("%s.exchange_audience must differ from %s.audience (the two are one value)", agentSecretsKey, agentSecretsKey)
		}
		return nil, fmt.Errorf("%s.exchange_audience must differ from %s.audience (both %s)", agentSecretsKey, agentSecretsKey, exchange)
	}
	block.ExchangeAudience = exchange
	return block, nil
}

func audienceShape(audience string) bool {
	project, pool := strings.CutSuffix(audience, ".svc.id.goog")
	return keyShape(audience) || (pool && gcpProjectID.MatchString(project) && !tokenShaped(project)) || writerAudienceNamed(audience)
}

func writerAudienceNamed(audience string) bool {
	pool, provider, writer := ompsessions.WriterAudienceIDs(audience)
	return writer && !tokenShaped(pool) && !tokenShaped(provider)
}

var gcpProjectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

const pluginsKey = kubernetesKey + ".plugins"

var pluginVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func readPlugins(value *yaml.Node) (*PluginsConfig, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", pluginsKey)
	}
	fields, err := describedMembers(value, pluginsKey, pluginsKey)
	if err != nil {
		return nil, err
	}
	block := &PluginsConfig{}
	if block.PiLegion, err = readPluginSource(fields["pi_legion"], pluginsKey+".pi_legion"); err != nil {
		return nil, err
	}
	if block.PiEnvoy, err = readPluginSource(fields["pi_envoy"], pluginsKey+".pi_envoy"); err != nil {
		return nil, err
	}
	return block, nil
}

func readPluginSource(value *yaml.Node, key string) (string, error) {
	source, err := requiredString(value, key, "")
	if err != nil {
		return "", err
	}
	noHost := fmt.Errorf("%s names no host bun can fetch a tarball from", key)
	if strings.HasPrefix(source, "//") {
		return "", noHost
	}
	if path.IsAbs(source) {
		return source, nil
	}
	if u, err := url.Parse(source); err == nil && u.IsAbs() && (u.Scheme == "http" || u.Scheme == "https") {
		if u.Host == "" {
			return "", noHost
		}
		if why := pluginUserinfoPastHost(u); why != "" {
			return "", fmt.Errorf("%s cannot be read: %s", key, why)
		}
		return u.String(), nil
	}
	if !pluginVersion.MatchString(source) {
		return "", fmt.Errorf("%s must be an exact version (N.N.N), an absolute tarball path, or an http(s) URL — never an npm dist-tag or a range: the pair must be one release's exact versions", key)
	}
	return source, nil
}

func pluginUserinfoPastHost(u *url.URL) string {
	if strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
		return `an "@" stands in its query or its fragment, as it does where a credential in its userinfo holds a "?" or "#": write such a credential percent-encoded (%3F, %23), or name a source whose query and fragment hold no "@"`
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if strings.Contains(segment, "@") && segment != runtime.PluginScope {
			return `an "@" (or "%40") stands in its path other than as the plugins' scope ` + runtime.PluginScope + `, as it does where a credential in its userinfo holds a "/": write such a credential's "/" percent-encoded (%2F), and remove an "@" the path itself holds`
		}
	}
	return ""
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ProxylessLoopback reports whether net/http sends a plain http request for host to this machine itself.
// It sends one for a localhost not in lower case, or with a trailing dot, to HTTP_PROXY.
func ProxylessLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func refuseNonASCIIHost(key string, u *url.URL) error {
	if isASCII(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("%s must be an IP address or an ASCII DNS name; it holds a character that is not ASCII", key)
}

func refuseNonASCIIValue(key, value string) error {
	if !isASCII(value) {
		return fmt.Errorf("%s must be an IP address or an ASCII DNS name; it holds a character that is not ASCII", key)
	}
	return nil
}

func isUnspecifiedHost(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

func readAdvertiseHost(value *yaml.Node, key string) (*string, error) {
	read, err := readNonEmptyString(value, key)
	if err != nil || read == nil {
		return read, err
	}
	if err := refuseNonASCIIValue(key, *read); err != nil {
		return nil, err
	}
	if host := *read; net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(strings.ToLower(host))) != 0 {
		return nil, fmt.Errorf("%s must be an IP address or a DNS name, with no scheme, port, path or brackets: the daemon adds worker_stream_port itself", key)
	}
	return read, nil
}

func readKubernetes(value *yaml.Node) (*Kubernetes, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New("runtime.kubernetes must be a mapping")
	}
	fields, err := describedMembers(value, kubernetesKey, kubernetesKey)
	if err != nil {
		return nil, err
	}
	if fields["tree_volume"] != nil {
		return nil, errors.New("runtime.kubernetes.tree_volume is now issue_volume: one volume per issue")
	}
	if fields["role_profiles"] != nil {
		return nil, errors.New("unknown key runtime.kubernetes.role_profiles: an issue pod's reservation is runtime.kubernetes.resources.issue, its cpu and memory limits with optional lower cpu_request and memory_request, and a field absent there takes the daemon's default")
	}
	if fields["gateway"] != nil {
		return nil, errors.New("runtime.kubernetes.gateway was removed (LEGION-270): configure pods with runtime.kubernetes.pod (docs/kubernetes/operator-configuration.md, Operator configuration)")
	}
	if namesKey(value, "skills_repository") {
		return nil, errors.New("runtime.kubernetes.skills_repository was removed: a role installs its skills with Oh My Pi's own commands in runtime.kubernetes.setup (docs/kubernetes/configuration.md, Configuration); delete the key")
	}
	block := &Kubernetes{IssueVolume: defaultIssueVolume}
	if block.Namespace, err = requiredString(fields["namespace"], kubernetesKey+".namespace", ""); err != nil {
		return nil, err
	}
	if block.Image, err = requiredString(fields["image"], kubernetesKey+".image", ""); err != nil {
		return nil, err
	}
	if !imageDigestRef.MatchString(block.Image) {
		return nil, errors.New("runtime.kubernetes.image must be pinned by digest (@sha256:…)")
	}
	if block.StorageClass, err = requiredString(fields["storage_class"], kubernetesKey+".storage_class",
		": the cluster has no default storage class for the issue volumes"); err != nil {
		return nil, err
	}
	issueVolume, err := readQuantity(fields["issue_volume"], kubernetesKey+".issue_volume")
	if err != nil {
		return nil, err
	}
	if issueVolume != "" {
		block.IssueVolume = issueVolume
	}
	if block.Kubeconfig, err = optionalString(fields["kubeconfig"], kubernetesKey+".kubeconfig"); err != nil {
		return nil, err
	}
	if block.Context, err = optionalString(fields["context"], kubernetesKey+".context"); err != nil {
		return nil, err
	}
	if block.Context != "" && block.Kubeconfig == "" {
		return nil, errors.New("runtime.kubernetes.context names a kubeconfig context, so it requires runtime.kubernetes.kubeconfig")
	}
	if block.SessionStore, err = readSessionStore(fields["session_store"], fields["session_dsn_secret"], fields["session_database"]); err != nil {
		return nil, err
	}
	if block.Scheduling, err = readScheduling(fields["scheduling"]); err != nil {
		return nil, err
	}
	if block.Resources, block.controllerNamed, err = readResources(fields["resources"]); err != nil {
		return nil, err
	}
	if block.Pod, err = readPod(fields["pod"]); err != nil {
		return nil, err
	}
	if block.AgentSecrets, err = readAgentSecrets(fields["agent_secrets"]); err != nil {
		return nil, err
	}
	if enabled, err := readBool(fields["capture_session_evidence"], kubernetesKey+".capture_session_evidence"); err != nil {
		return nil, err
	} else if enabled != nil && *enabled {
		if block.SessionStore.Kind != ompsessions.StorePostgres {
			return nil, errors.New("runtime.kubernetes.capture_session_evidence requires runtime.kubernetes.session_store: postgres")
		}
		if block.AgentSecrets == nil || block.AgentSecrets.ExchangeAudience == "" {
			return nil, errors.New("runtime.kubernetes.capture_session_evidence requires runtime.kubernetes.agent_secrets.exchange_audience")
		}
		block.CaptureSessionEvidence = true
	}
	if block.Plugins, err = readPlugins(fields["plugins"]); err != nil {
		return nil, err
	}
	if block.Setup, err = readSetup(fields["setup"]); err != nil {
		return nil, err
	}
	if block.TestPostgres, err = readTestPostgres(fields["test_postgres"]); err != nil {
		return nil, err
	}
	if block.TestPostgresDisk, err = readTestPostgresDisk(fields["test_postgres_disk"], block.TestPostgres); err != nil {
		return nil, err
	}
	if block.RepositoryCache, err = readRepositoryCache(fields["repository_cache"], block.Pod); err != nil {
		return nil, err
	}
	if block.MemoryGuard, err = readMemoryGuard(fields["memory_guard"]); err != nil {
		return nil, err
	}
	if block.VolumeTrim, err = readVolumeTrim(fields["volume_trim"]); err != nil {
		return nil, err
	}
	if block.Sandbox, err = readSandbox(fields["sandbox"], block.StorageClass); err != nil {
		return nil, err
	}
	if err := checkSandboxAgainstTheBlock(block); err != nil {
		return nil, err
	}
	if err := checkWriterAudienceAgainstRoleTokens(block); err != nil {
		return nil, err
	}
	if block.SessionStore.Kind == ompsessions.StoreRDSIAM {
		return nil, fmt.Errorf("%s: Agent Sandbox refuses %s, which requires the Agent Substrate runtime with a peer-admitted session proxy",
			sessionStoreKey, block.SessionStore.Kind)
	}
	return block, nil
}

func readTestPostgres(value *yaml.Node) (bool, error) {
	const key = kubernetesKey + ".test_postgres"
	if value == nil {
		return false, nil
	}
	var on bool
	if value.Tag != "!!bool" || value.Decode(&on) != nil {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return on, nil
}

const leastTestPostgresDisk = "4Gi"

func readTestPostgresDisk(value *yaml.Node, testPostgres bool) (string, error) {
	const key = kubernetesKey + ".test_postgres_disk"
	size, err := readQuantity(value, key)
	if err != nil || size == "" {
		return size, err
	}
	if below(size, leastTestPostgresDisk) {
		return "", fmt.Errorf("%s is %s, under the %s least size: the launcher resets the test database while its disk has under 2 GiB free, so a smaller disk would be reset at every check", key, size, leastTestPostgresDisk)
	}
	if testPostgres {
		return size, nil
	}
	return "", fmt.Errorf("%s is the disk of the pod's own test database, so it requires %s.test_postgres: true", key, kubernetesKey)
}

func readSetup(value *yaml.Node) ([]string, error) {
	const key = kubernetesKey + ".setup"
	if value == nil {
		return nil, nil
	}
	argv, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("%s must name a command: leave it out to run none", key)
	}
	return argv, nil
}

func readRepositoryCache(value *yaml.Node, pod PodConfig) (RepositoryCacheConfig, error) {
	const key = kubernetesKey + ".repository_cache"
	settled := defaultRepositoryCache
	if value == nil || value.Tag == "!!null" {
		return settled, nil
	}
	if value.Kind != yaml.MappingNode {
		return RepositoryCacheConfig{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, kubernetesKey+".repository_cache")
	if err != nil {
		return RepositoryCacheConfig{}, err
	}
	volume, err := readQuantity(fields["volume"], key+".volume")
	if err != nil {
		return RepositoryCacheConfig{}, err
	}
	settled.Volume = cmp.Or(volume, settled.Volume)
	for _, minutes := range []struct {
		field string
		into  *int
	}{{"refresh_minutes", &settled.RefreshMinutes}, {"retain_hours", &settled.RetainHours}} {
		read, err := readPositiveInteger(fields[minutes.field], key+"."+minutes.field, 0)
		if err != nil {
			return RepositoryCacheConfig{}, err
		}
		if read != nil {
			*minutes.into = *read
		}
	}
	if resources := fields["resources"]; resources != nil {
		field := key + ".resources"
		if resources.Kind != yaml.MappingNode {
			return RepositoryCacheConfig{}, fmt.Errorf("%s must be a mapping of cpu, memory and ephemeral storage", field)
		}
		parts, err := describedMembers(resources, field, kubernetesKey+".repository_cache.resources")
		if err != nil {
			return RepositoryCacheConfig{}, err
		}
		set, err := readReservation(parts, field)
		if err != nil {
			return RepositoryCacheConfig{}, err
		}
		settled.Resources = settleResources(set, settled.Resources)
	}
	if err := requestsUnderLimits(key+".resources", settled.Resources); err != nil {
		return RepositoryCacheConfig{}, err
	}
	if settled.Bucket, settled.ServiceAccount, err = readCacheBucket(fields, key, pod); err != nil {
		return RepositoryCacheConfig{}, err
	}
	return settled, nil
}

const defaultServiceAccount = "default"

func readCacheBucket(fields map[string]*yaml.Node, key string, pod PodConfig) (bucket, account string, err error) {
	podAccount := pod.ServiceAccount
	if bucket, err = optionalString(fields["bucket"], key+".bucket"); err != nil {
		return "", "", err
	}
	if account, err = optionalString(fields["service_account"], key+".service_account"); err != nil {
		return "", "", err
	}
	if err := unfilledPlaceholder(key+".bucket", bucket, "the Cloud Storage bucket's name"); err != nil {
		return "", "", err
	}
	if err := unfilledPlaceholder(key+".service_account", account, "the ServiceAccount the cache pods run as"); err != nil {
		return "", "", err
	}
	if err := serviceAccountName(key+".service_account", account); err != nil {
		return "", "", err
	}
	named := " " + strconv.Quote(account)
	if tokenShaped(account) {
		named = ""
	}
	s3Bucket, isS3 := strings.CutPrefix(bucket, "s3://")
	switch {
	case bucket == "" && account == "":
		return "", "", nil
	case account == "":
		return "", "", fmt.Errorf("%s.bucket needs %s.service_account: the cache pods alone write the bucket, and they run as a ServiceAccount no other pod runs as to hold its grant alone", key, key)
	case bucket == "":
		return "", "", fmt.Errorf("%s.service_account needs %s.bucket: the cache pods run as a ServiceAccount of their own only to write the bucket", key, key)
	case isS3 && !workspace.ValidS3BucketName(s3Bucket):
		return "", "", fmt.Errorf("%s must be an Amazon S3 bucket in the form s3://<bucket>", wordNamed(key+".bucket", bucket))
	case !isS3 && !workspace.ValidBucketName(bucket):
		return "", "", fmt.Errorf("%s must be a Cloud Storage bucket's name: 3 to 222 lowercase letters, digits, dashes, underscores and dots, beginning and ending with a letter or a digit, with 1 to 63 of them between two dots", wordNamed(key+".bucket", bucket))
	case podAccount != "" && account == podAccount:
		return "", "", fmt.Errorf("%s.service_account%s must differ from %s.service_account, the account the issue pods run as: the bucket's grant to it would reach every issue pod", key, named, podKey)
	case podAccount == "" && account == defaultServiceAccount:
		return "", "", fmt.Errorf("%s.service_account %q must differ from the account the issue pods run as, the namespace's %s while %s.service_account is unset: the bucket's grant to it would reach every issue pod",
			key, account, defaultServiceAccount, podKey)
	case pod.ControllerServiceAccount != "" && account == pod.ControllerServiceAccount:
		return "", "", fmt.Errorf("%s.service_account%s must differ from %s.controller_service_account, the account the controller's pod runs as: the bucket's grant to it would reach the controller's pod", key, named, podKey)
	}
	return bucket, account, nil
}

var retiredKubernetesKeys = map[string]string{
	"idle_release": "no pod is released for idle time, so an admitted issue keeps its pod until a person or the controller changes the issue's status; remove idle_release from runtime.kubernetes",
}

func retiredKubernetesWarnings(value *yaml.Node) []string {
	var warnings []string
	for i := 0; i+1 < len(value.Content); i += 2 {
		name := value.Content[i].Value
		if reason, retired := retiredKubernetesKeys[name]; retired {
			warnings = append(warnings, fmt.Sprintf("setting %s.%s changes nothing: %s", kubernetesKey, name, reason))
		}
	}
	return warnings
}

const (
	sandboxKey                 = kubernetesKey + ".sandbox"
	microVMKey                 = sandboxKey + ".microvm"
	metadataKey                = microVMKey + ".metadata"
	sandboxRuntimeLabel        = "sandbox.gke.io/runtime"
	defaultMicroVMRuntimeClass = "microvm"
	defaultMicroVMMemory       = 256
	workloadPoolForm           = "<PROJECT_ID>.svc.id.goog"
	identityProviderForm       = "https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>"
)

var (
	workloadPool      = regexp.MustCompile(`^[^/\s?#]+\.svc\.id\.goog$`)
	identityProvider  = regexp.MustCompile(`^https://container\.googleapis\.com/v1/projects/[^/\s?#]+/locations/[^/\s?#]+/clusters/[^/\s?#]+$`)
	metadataVariables = []string{"GCE_METADATA_HOST", "GCE_METADATA_IP", "GCE_METADATA_ROOT"}
)

func readSandbox(value *yaml.Node, storageClass string) (SandboxConfig, error) {
	settled := SandboxConfig{Type: SandboxGVisor}
	if value == nil {
		return settled, nil
	}
	if value.Kind != yaml.MappingNode {
		return SandboxConfig{}, fmt.Errorf("%s must be a mapping", sandboxKey)
	}
	fields, err := describedMembers(value, sandboxKey, sandboxKey)
	if err != nil {
		return SandboxConfig{}, err
	}
	kind, err := readString(fields["type"], sandboxKey+".type")
	if err != nil {
		return SandboxConfig{}, err
	}
	if kind != nil {
		switch SandboxType(*kind) {
		case SandboxGVisor, SandboxMicroVM:
			settled.Type = SandboxType(*kind)
		default:
			return SandboxConfig{}, fmt.Errorf("%s.type must be '%s' or '%s'", sandboxKey, SandboxGVisor, SandboxMicroVM)
		}
	}
	if issues := fields["canary_issues"]; issues != nil {
		if settled.CanaryIssues, err = readIssueKeys(issues, sandboxKey+".canary_issues"); err != nil {
			return SandboxConfig{}, err
		}
	}
	if block := fields["microvm"]; block != nil {
		if settled.MicroVM, err = readMicroVM(block, storageClass); err != nil {
			return SandboxConfig{}, err
		}
	}
	if settled.AnyMicroVM() && (settled.MicroVM == nil || settled.MicroVM.ComputeClass == "") {
		return SandboxConfig{}, fmt.Errorf("%s.compute_class is required while %s.type is microvm or %s.canary_issues names an issue: the ComputeClass whose nodes run the microVM pods",
			microVMKey, sandboxKey, sandboxKey)
	}
	if block := fields["virtual"]; block != nil {
		if settled.Virtual, err = readVirtual(block, settled); err != nil {
			return SandboxConfig{}, err
		}
	}
	if block := fields["lattice"]; block != nil {
		if settled.Lattice, err = readLattice(block, settled.Virtual); err != nil {
			return SandboxConfig{}, err
		}
	}
	if err := checkBlockWorkSelection(settled); err != nil {
		return SandboxConfig{}, err
	}
	return settled, nil
}

func checkBlockWorkSelection(sandbox SandboxConfig) error {
	if sandbox.MicroVM == nil || sandbox.MicroVM.BlockWork == nil {
		return nil
	}
	const key = microVMKey + ".block_work"
	if sandbox.MicroVM.KeepVolume {
		return fmt.Errorf("%s requires %s.keep_volume to be false: a Block workspace belongs to its Pod", key, microVMKey)
	}
	issues := sandbox.MicroVM.BlockWork.Issues
	for index, issue := range issues {
		if !sandbox.runsInMicroVM(issue) {
			return fmt.Errorf("%s names an issue whose pod runs in gVisor: a Block workspace requires a microVM", entryNamed(key+".issues", index, issue))
		}
	}
	if sandbox.Virtual != nil {
		if len(issues) == 0 && len(sandbox.Virtual.Repositories) != 0 {
			return fmt.Errorf("%s selects every microVM issue, which includes the issues of %s.repositories: name the selected issues in %s.issues", key, virtualKey, key)
		}
		for index, issue := range sandbox.Virtual.Issues {
			if len(issues) == 0 || slices.Contains(issues, issue) {
				return fmt.Errorf("%s selects %s, which already uses a virtual workspace", key, entryNamed(virtualKey+".issues", index, issue))
			}
		}
	}
	if lattice := sandbox.Lattice; lattice != nil && len(lattice.Repositories) != 0 {
		return checkBlockLatticeOverlap(key, sandbox, issues, lattice.Issues)
	}
	return nil
}

// checkBlockLatticeOverlap refuses a Block selection that can take an issue that the Lattice
// selection takes: an issue pod has one workspace. A Block selection with no issues takes every
// issue whose pod runs in a microVM. A Lattice selection with no issues takes every issue of its
// repositories, so a Block issue can be one of them. The virtual rule above stays the daemon's
// earlier rule, so a project with no Lattice block loads as it did before Lattice; agent-infra's
// project parser (legion/projectchecks.go checkBlockWorkOverlap) may refuse more.
func checkBlockLatticeOverlap(key string, sandbox SandboxConfig, issues, latticeIssues []string) error {
	byRepository := len(latticeIssues) == 0
	if len(issues) == 0 {
		if byRepository && sandbox.AnyMicroVM() {
			return fmt.Errorf("%s selects every microVM issue, which includes the issues of %s.repositories: name the selected issues in %s.issues", key, latticeKey, key)
		}
		var shared []string
		for index, issue := range latticeIssues {
			if sandbox.runsInMicroVM(issue) {
				shared = append(shared, entryNamed(latticeKey+".issues", index, issue))
			}
		}
		if len(shared) != 0 {
			return fmt.Errorf("%s selects every microVM issue, which includes %s, already in a Lattice workspace: name the selected issues in %s.issues", key, strings.Join(shared, ", "), key)
		}
		return nil
	}
	for index, issue := range issues {
		switch named := slices.Index(latticeIssues, issue); {
		case named >= 0:
			return fmt.Errorf("%s selects %s, which already uses a Lattice workspace", key, entryNamed(latticeKey+".issues", named, issue))
		case byRepository:
			return fmt.Errorf("%s names an issue that the Lattice workspace can also select through %s.repositories: an issue pod has one workspace", entryNamed(key+".issues", index, issue), latticeKey)
		}
	}
	return nil
}

func readIssueKeys(value *yaml.Node, key string) ([]string, error) {
	named, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	var issues []string
	for index, issue := range named {
		earlier := slices.Index(issues, issue)
		switch {
		case !claim.IsIssueKey(issue):
			return nil, fmt.Errorf("%s is not an issue key, such as LEGION-208", entryNamed(key, index, issue))
		case earlier >= 0 && tokenShaped(issue):
			return nil, fmt.Errorf("%s entry %d names the issue entry %d names: an issue is named once", key, index+1, earlier+1)
		case earlier >= 0:
			return nil, fmt.Errorf("%s names %s twice", key, issue)
		}
		issues = append(issues, issue)
	}
	return issues, nil
}

const latticeKey = sandboxKey + ".lattice"

func readLattice(value *yaml.Node, virtual *VirtualConfig) (*LatticeConfig, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", latticeKey)
	}
	fields, err := describedMembers(value, latticeKey, latticeKey)
	if err != nil {
		return nil, err
	}
	block := &LatticeConfig{}
	if ca := fields["ca"]; ca != nil {
		if ca.Kind != yaml.ScalarNode || ca.Tag != "!!str" || ca.Value != "system" {
			return nil, fmt.Errorf("%s.ca must be system", latticeKey)
		}
		block.UseSystemCA = true
	}
	server, err := readString(fields["server"], latticeKey+".server")
	if err != nil {
		return nil, err
	}
	if server != nil && *server != "" {
		if path, ok := GitCacheAddress(*server); !ok || path != "" {
			return nil, fmt.Errorf("%s.server must be https:// in lowercase followed by a host of letters, digits, . and -, with an optional :port from 1 to 65535", latticeKey)
		}
		block.Server = *server
	}
	if repositories := fields["repositories"]; repositories != nil {
		const key = latticeKey + ".repositories"
		block.Repositories, err = readStrings(repositories, key)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]int, len(block.Repositories))
		for index, written := range block.Repositories {
			if _, err := parseRepository(fmt.Sprintf("%s[%d]", key, index), written); err != nil {
				return nil, err
			}
			name := strings.ToLower(written)
			if first, duplicate := seen[name]; duplicate {
				return nil, fmt.Errorf("%s[%d] names the repository entry [%d] names: a repository is named once, compared without case", key, index, first)
			}
			seen[name] = index
		}
	}
	const issuesKey = latticeKey + ".issues"
	if issues := fields["issues"]; issues != nil {
		block.Issues, err = readIssueKeys(issues, issuesKey)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case len(block.Issues) == 0 && namesKey(value, "issues"):
		return nil, fmt.Errorf("%s must be omitted or name at least one issue", issuesKey)
	case len(block.Issues) > 0 && len(block.Repositories) == 0:
		return nil, fmt.Errorf("%s requires at least one repository in %s.repositories", issuesKey, latticeKey)
	}
	if len(block.Repositories) > 0 {
		if block.Server == "" {
			return nil, fmt.Errorf("%s.server is required when %s.repositories selects repositories", latticeKey, latticeKey)
		}
		if virtual != nil && len(virtual.Issues)+len(virtual.Repositories) > 0 {
			return nil, fmt.Errorf("%s.repositories cannot select repositories when %s selects issues or repositories: a project runs one workspace mode", latticeKey, virtualKey)
		}
	}
	return block, nil
}

const (
	virtualKey             = sandboxKey + ".virtual"
	defaultVirtualDiskSize = "64Gi"
)

func readVirtual(value *yaml.Node, sandbox SandboxConfig) (*VirtualConfig, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", virtualKey)
	}
	fields, err := describedMembers(value, virtualKey, virtualKey)
	if err != nil {
		return nil, err
	}
	block := &VirtualConfig{DiskSize: defaultVirtualDiskSize, Listing: VirtualListingWhole}
	if issues := fields["issues"]; issues != nil {
		if block.Issues, err = readIssueKeys(issues, virtualKey+".issues"); err != nil {
			return nil, err
		}
	}
	for index, issue := range block.Issues {
		if sandbox.runsInMicroVM(issue) {
			continue
		}
		const why = ", whose pod runs in gVisor: a virtual workspace runs only in a microVM (" + sandboxKey + ".type microvm, or canary_issues naming the issue on a gVisor project)"
		if tokenShaped(issue) {
			return nil, fmt.Errorf("%s.issues entry %d names an issue%s", virtualKey, index+1, why)
		}
		return nil, fmt.Errorf("%s.issues names %s%s", virtualKey, issue, why)
	}
	if repositories := fields["repositories"]; repositories != nil {
		const key = virtualKey + ".repositories"
		named, err := readStrings(repositories, key)
		if err != nil {
			return nil, err
		}
		for index, written := range named {
			if _, err := parseRepository(fmt.Sprintf("%s[%d]", key, index), written); err != nil {
				return nil, err
			}
			earlier := slices.IndexFunc(block.Repositories, func(repository string) bool { return strings.EqualFold(repository, written) })
			switch {
			case earlier >= 0 && !repositoryNamed(written):
				return nil, fmt.Errorf("%s[%d] names the repository entry [%d] names: a repository is named once", key, index, earlier)
			case earlier >= 0:
				return nil, fmt.Errorf("%s names %s twice", key, block.Repositories[earlier])
			}
			block.Repositories = append(block.Repositories, written)
		}
	}
	if len(block.Repositories) > 0 && sandbox.Type != SandboxMicroVM {
		return nil, fmt.Errorf("%s.repositories names a repository while %s.type is %s: a virtual workspace runs only in a microVM, and every issue of a named repository but a canary runs in gVisor",
			virtualKey, sandboxKey, sandbox.Type)
	}
	size, err := readQuantity(fields["disk_size"], virtualKey+".disk_size")
	if err != nil {
		return nil, err
	}
	block.DiskSize = cmp.Or(size, block.DiskSize)
	listing, err := readString(fields["listing"], virtualKey+".listing")
	if err != nil {
		return nil, err
	}
	if listing != nil {
		switch VirtualListing(*listing) {
		case VirtualListingWhole, VirtualListingLazy:
			block.Listing = VirtualListing(*listing)
		default:
			return nil, fmt.Errorf("%s.listing must be '%s' or '%s'", virtualKey, VirtualListingWhole, VirtualListingLazy)
		}
	}
	gitCache, err := readString(fields["git_cache"], virtualKey+".git_cache")
	if err != nil {
		return nil, err
	}
	if gitCache != nil {
		if _, ok := GitCacheAddress(*gitCache); !ok {
			return nil, fmt.Errorf("%s.git_cache must be https:// in lowercase, a host of letters, digits, . and - with an optional :port from 1 to 65535, and a path of /-separated segments of A-Z a-z 0-9 - . _ ~ alone, with no empty segment or trailing /", virtualKey)
		}
		block.GitCache = *gitCache
	}
	if pool := fields["warm_pool"]; pool != nil {
		if block.WarmPool, err = readWarmPool(pool, block.Repositories); err != nil {
			return nil, err
		}
	}
	if block.GitCache == "" && (len(block.Issues) > 0 || len(block.Repositories) > 0) {
		return nil, fmt.Errorf("%s.git_cache is required when issues or repositories are selected", virtualKey)
	}
	return block, nil
}

func GitCacheAddress(address string) (path string, ok bool) {
	rest, ok := strings.CutPrefix(address, "https://")
	if !ok {
		return "", false
	}
	authority, segments, hasPath := strings.Cut(rest, "/")
	host, port, hasPort := strings.Cut(authority, ":")
	if host == "" || !onlyOf(host, func(c rune) bool { return isASCIIAlnum(c) || c == '.' || c == '-' }) {
		return "", false
	}
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", false
		}
	}
	if !hasPath {
		return "", true
	}
	for _, segment := range strings.Split(segments, "/") {
		if segment == "" || !onlyOf(segment, func(c rune) bool { return isASCIIAlnum(c) || strings.ContainsRune("-._~", c) }) {
			return "", false
		}
	}
	return "/" + segments, true
}

func onlyOf(s string, allowed func(rune) bool) bool {
	for _, c := range s {
		if !allowed(c) {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// readWarmPool reads `runtime.kubernetes.sandbox.virtual.warm_pool`: a mapping of `owner/name` to
// a positive count, each repository one that repositories names, in any case, since a warm pod
// serves only an issue of its repository that mounts a virtual workspace, and named once. The map
// it answers is keyed by the repository as repositories writes it. A repository is named as
// written only where a refusal may name it (repositoryNamed).
func readWarmPool(value *yaml.Node, repositories []string) (map[string]int, error) {
	const key = virtualKey + ".warm_pool"
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of owner/name to a count", key)
	}
	pool := make(map[string]int, len(value.Content)/2)
	for index := 0; index+1 < len(value.Content); index += 2 {
		written, count := value.Content[index].Value, value.Content[index+1]
		entry := fmt.Sprintf("%s[%d]", key, index/2)
		if _, err := parseRepository(entry, written); err != nil {
			return nil, err
		}
		named := slices.IndexFunc(repositories, func(repository string) bool { return strings.EqualFold(repository, written) })
		switch {
		case named < 0 && !repositoryNamed(written):
			return nil, fmt.Errorf("%s names a repository that %s.repositories does not name: a warm pod serves only an issue of a repository whose issues mount a virtual workspace", entry, virtualKey)
		case named < 0:
			return nil, fmt.Errorf("%s names %s, which %s.repositories does not name: a warm pod serves only an issue of a repository whose issues mount a virtual workspace", key, written, virtualKey)
		}
		if _, twice := pool[repositories[named]]; twice {
			if !repositoryNamed(written) {
				return nil, fmt.Errorf("%s names a repository an earlier entry names: a repository is named once", entry)
			}
			return nil, fmt.Errorf("%s names %s twice", key, repositories[named])
		}
		read, err := readPositiveInteger(count, entry, 0)
		if err != nil {
			return nil, err
		}
		if read == nil {
			return nil, fmt.Errorf("%s must be a positive integer", entry)
		}
		pool[repositories[named]] = *read
	}
	return pool, nil
}

func readMicroVM(value *yaml.Node, storageClass string) (*MicroVMConfig, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", microVMKey)
	}
	fields, err := describedMembers(value, microVMKey, microVMKey)
	if err != nil {
		return nil, err
	}
	block := &MicroVMConfig{}
	if block.ComputeClass, err = optionalString(fields["compute_class"], microVMKey+".compute_class"); err != nil {
		return nil, err
	}
	if block.RuntimeClass, err = optionalString(fields["runtime_class"], microVMKey+".runtime_class"); err != nil {
		return nil, err
	}
	if err := dns1123SubdomainName(microVMKey+".runtime_class", block.RuntimeClass, "RuntimeClass", "a RuntimeClass"); err != nil {
		return nil, err
	}
	block.RuntimeClass = cmp.Or(block.RuntimeClass, defaultMicroVMRuntimeClass)
	memory, err := readPositiveInteger(fields["default_memory"], microVMKey+".default_memory", 0)
	if err != nil {
		return nil, err
	}
	block.DefaultMemory = defaultMicroVMMemory
	if memory != nil {
		block.DefaultMemory = *memory
	}
	if block.StorageClass, err = optionalString(fields["storage_class"], microVMKey+".storage_class"); err != nil {
		return nil, err
	}
	block.StorageClass = cmp.Or(block.StorageClass, storageClass)
	if keep := fields["keep_volume"]; keep != nil {
		if keep.Tag != "!!bool" || keep.Decode(&block.KeepVolume) != nil {
			return nil, fmt.Errorf("%s.keep_volume must be true or false", microVMKey)
		}
	}
	if block.KeepVolumeLimit, err = readKeepVolumeLimit(fields["keep_volume_limit"], block.KeepVolume); err != nil {
		return nil, err
	}
	if work := fields["block_work"]; work != nil {
		const key = microVMKey + ".block_work"
		if work.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", key)
		}
		members, err := describedMembers(work, key, key)
		if err != nil {
			return nil, err
		}
		image, err := requiredString(members["image"], key+".image", ": a workdisk image pinned by digest")
		if err != nil {
			return nil, err
		}
		if !imageDigestRef.MatchString(image) {
			return nil, fmt.Errorf("%s.image must be pinned by digest (@sha256:…)", key)
		}
		worker, err := optionalString(members["worker_image"], key+".worker_image")
		if err != nil {
			return nil, err
		}
		if worker != "" && !imageDigestRef.MatchString(worker) {
			return nil, fmt.Errorf("%s.worker_image must be pinned by digest (@sha256:…)", key)
		}
		var issues []string
		if selection := members["issues"]; selection != nil {
			issues, err = readIssueKeys(selection, key+".issues")
			if err != nil {
				return nil, err
			}
			if len(issues) == 0 {
				return nil, fmt.Errorf("%s.issues must be omitted or name at least one issue", key)
			}
		}
		block.BlockWork = &BlockWorkConfig{Image: image, WorkerImage: worker, Issues: issues}
	}
	if block.Metadata, err = readMetadata(fields["metadata"]); err != nil {
		return nil, err
	}
	return block, nil
}

func readKeepVolumeLimit(value *yaml.Node, keep bool) (*int, error) {
	const key = microVMKey + ".keep_volume_limit"
	limit, err := readInt(value, key)
	if err != nil || limit == nil {
		return nil, err
	}
	if *limit < 0 {
		return nil, fmt.Errorf("%s must be a non-negative integer", key)
	}
	if !keep {
		return nil, fmt.Errorf("%s limits kept volumes and needs %s.keep_volume: true", key, microVMKey)
	}
	return limit, nil
}

func readMetadata(value *yaml.Node) (*MetadataConfig, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", metadataKey)
	}
	fields, err := describedMembers(value, metadataKey, metadataKey)
	if err != nil {
		return nil, err
	}
	block := &MetadataConfig{}
	for _, member := range []struct {
		name, what, form string
		pattern          *regexp.Regexp
		into             *string
	}{
		{"workload_pool", "the cluster's Workload Identity pool", workloadPoolForm, workloadPool, &block.WorkloadPool},
		{"identity_provider", "the cluster's identity provider", identityProviderForm, identityProvider, &block.IdentityProvider},
	} {
		key := metadataKey + "." + member.name
		if *member.into, err = requiredString(fields[member.name], key, ": "+member.what+", "+member.form); err != nil {
			return nil, err
		}
		if !member.pattern.MatchString(*member.into) {
			return nil, fmt.Errorf("%s must be %s, %s", wordNamed(key, *member.into), member.what, member.form)
		}
	}
	if node := fields["service_account"]; node != nil {
		const key = metadataKey + ".service_account"
		block.ServiceAccount, err = requiredString(node, key, ": a Google service account email")
		if err != nil {
			return nil, err
		}
		if _, ok := ompsessions.ServiceAccountLogin(block.ServiceAccount); !ok {
			return nil, fmt.Errorf("%s must be a Google service account email", key)
		}
	}
	return block, nil
}

func checkSandboxAgainstTheBlock(block *Kubernetes) error {
	sandbox := block.Sandbox
	if !sandbox.AnyMicroVM() {
		return nil
	}
	const why = "while an issue pod runs in a microVM (" + sandboxKey + "): the RuntimeClass places the pod"
	if _, set := block.Scheduling.NodeSelector[sandboxRuntimeLabel]; set {
		return fmt.Errorf("%s.scheduling.node_selector must not set %s %s", kubernetesKey, sandboxRuntimeLabel, why)
	}
	for index, toleration := range block.Scheduling.Tolerations {
		if toleration.Key == sandboxRuntimeLabel {
			return fmt.Errorf("%s.scheduling.tolerations[%d].key must not be %s %s", kubernetesKey, index, sandboxRuntimeLabel, why)
		}
	}
	if sandbox.MicroVM == nil || sandbox.MicroVM.Metadata == nil {
		return nil
	}
	if sandbox.MicroVM.Metadata.ServiceAccount != "" && block.SessionStore.Kind == ompsessions.StoreCloudSQLIAM &&
		block.SessionStore.Database.WriterAudience == "" {
		return fmt.Errorf("%s.service_account requires %s.writer_audience when using a Cloud SQL session store", metadataKey, sessionDatabaseKey)
	}
	for _, name := range metadataVariables {
		if _, set := block.Pod.Env[name]; set {
			return fmt.Errorf("%s.env must not set %s while %s is set and an issue pod runs in a microVM: that pod's launcher sets it to the metadata endpoint it serves",
				podKey, name, metadataKey)
		}
	}
	pool := sandbox.MicroVM.Metadata.WorkloadPool
	if secrets := block.AgentSecrets; secrets != nil {
		for _, member := range []struct{ name, audience string }{
			{"audience", secrets.Audience}, {"exchange_audience", secrets.ExchangeAudience},
		} {
			if member.audience == pool {
				values := "the two are one value"
				if audienceShape(pool) {
					values = "both " + pool
				}
				return fmt.Errorf("%s.%s must differ from %s.workload_pool (%s) while an issue pod runs in a microVM: the cluster projects one volume per audience, so the two tokens would be one",
					agentSecretsKey, member.name, metadataKey, values)
			}
		}
	}
	return nil
}

func checkWriterAudienceAgainstRoleTokens(block *Kubernetes) error {
	writer := block.SessionStore.Database.WriterAudience
	if writer == "" {
		return nil
	}
	carries := func(audience string) bool { return strings.TrimPrefix(audience, "https:") == writer }
	refusal := func(key, audience, reason string) error {
		named := writerAudienceNamed(writer)
		switch {
		case audience == writer && named:
			return fmt.Errorf("%s.writer_audience must differ from %s (both %s): %s, and the writer token is the launcher's alone",
				sessionDatabaseKey, key, writer, reason)
		case audience == writer:
			return fmt.Errorf("%s.writer_audience must differ from %s (the two are one value): %s, and the writer token is the launcher's alone",
				sessionDatabaseKey, key, reason)
		}
		form := "its https: form"
		if named {
			form = audience
		}
		return fmt.Errorf("%s.writer_audience must differ from %s (%s), which a provider whose allowed audiences are empty takes as the same audience, its full resource name with the https: prefix: %s, and the writer token is the launcher's alone",
			sessionDatabaseKey, key, form, reason)
	}
	if secrets := block.AgentSecrets; secrets != nil {
		for _, member := range []struct{ key, audience string }{
			{agentSecretsKey + ".audience", secrets.Audience}, {agentSecretsKey + ".exchange_audience", secrets.ExchangeAudience},
		} {
			if carries(member.audience) {
				return refusal(member.key, member.audience, "the broker's tokens are mounted where every role of a pod reads them")
			}
		}
	}
	for i := range block.Pod.Volumes {
		projected := block.Pod.Volumes[i].Projected
		if projected == nil {
			continue
		}
		for j := range projected.Sources {
			if token := projected.Sources[j].ServiceAccountToken; token != nil && carries(token.Audience) {
				return refusal(fmt.Sprintf("%s.volumes[%d].projected.sources[%d].service_account_token.audience", podKey, i, j),
					token.Audience, "every pod carries the operator's pod volumes, and a volume_mounts entry shows one to every role of the pod")
			}
		}
	}
	return nil
}

func readMemoryGuard(value *yaml.Node) (MemoryGuardConfig, error) {
	const key = kubernetesKey + ".memory_guard"
	settled := DefaultMemoryGuard()
	if value == nil || value.Tag == "!!null" {
		return settled, nil
	}
	if value.Kind != yaml.MappingNode {
		return MemoryGuardConfig{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, kubernetesKey+".memory_guard")
	if err != nil {
		return MemoryGuardConfig{}, err
	}
	if settled.IssuePods, settled.IssuePodsActPercentSet, err = readMemoryGuardPod(fields["issue_pods"], key+".issue_pods", settled.IssuePods, issuePodsGuardMembers); err != nil {
		return MemoryGuardConfig{}, err
	}
	if settled.ControllerPod, _, err = readMemoryGuardPod(fields["controller_pod"], key+".controller_pod", settled.ControllerPod, controllerPodGuardMembers); err != nil {
		return MemoryGuardConfig{}, err
	}
	return settled, nil
}

func readMemoryGuardPod(value *yaml.Node, key string, settled MemoryGuardPodConfig, described func(*yaml.Node, string) (map[string]*yaml.Node, error)) (MemoryGuardPodConfig, bool, error) {
	if value == nil || value.Tag == "!!null" {
		return settled, false, nil
	}
	if value.Kind != yaml.MappingNode {
		return MemoryGuardPodConfig{}, false, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := described(value, key)
	if err != nil {
		return MemoryGuardPodConfig{}, false, err
	}
	if enabled := fields["enabled"]; enabled != nil {
		var on bool
		if enabled.Tag != "!!bool" || enabled.Decode(&on) != nil {
			return MemoryGuardPodConfig{}, false, fmt.Errorf("%s.enabled must be true or false", key)
		}
		settled.Enabled = on
	}
	setsAct := false
	for _, number := range []struct {
		field    string
		min, max int
		into     *int
	}{
		{"act_percent", shimwire.MemoryGuardActMin, shimwire.MemoryGuardConfigActMax, &settled.ActPercent},
		{"floor_percent", shimwire.MemoryGuardFloorMin, shimwire.MemoryGuardFloorMax, &settled.FloorPercent},
		{"wait_seconds", shimwire.MemoryGuardWaitMin, shimwire.MemoryGuardWaitMax, &settled.WaitSeconds},
		{"interval_milliseconds", shimwire.MemoryGuardIntervalMin, shimwire.MemoryGuardIntervalMax, &settled.IntervalMilliseconds},
	} {
		read, err := readInt(fields[number.field], key+"."+number.field)
		if err != nil {
			return MemoryGuardPodConfig{}, false, err
		}
		if read == nil {
			continue
		}
		if *read < number.min || *read > number.max {
			return MemoryGuardPodConfig{}, false, fmt.Errorf("%s.%s must be between %d and %d", key, number.field, number.min, number.max)
		}
		*number.into = *read
		setsAct = setsAct || number.field == "act_percent"
	}
	return settled, setsAct, nil
}

func issuePodsGuardMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, kubernetesKey+".memory_guard.issue_pods")
}

func controllerPodGuardMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, kubernetesKey+".memory_guard.controller_pod")
}

func readVolumeTrim(value *yaml.Node) (VolumeTrimConfig, error) {
	const key = kubernetesKey + ".volume_trim"
	settled := defaultVolumeTrim
	if value == nil || value.Tag == "!!null" {
		return settled, nil
	}
	if value.Kind != yaml.MappingNode {
		return VolumeTrimConfig{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, kubernetesKey+".volume_trim")
	if err != nil {
		return VolumeTrimConfig{}, err
	}
	if enabled := fields["enabled"]; enabled != nil {
		var on bool
		if enabled.Tag != "!!bool" || enabled.Decode(&on) != nil {
			return VolumeTrimConfig{}, fmt.Errorf("%s.enabled must be true or false", key)
		}
		settled.Enabled = on
	}
	for _, number := range []struct {
		field string
		max   int
		into  *int
	}{
		{"high_percent", shimwire.VolumeMarkMax, &settled.HighPercent},
		{"low_percent", shimwire.VolumeMarkMax, &settled.LowPercent},
		{"min_age_minutes", shimwire.VolumeMinAgeMax, &settled.MinAgeMinutes},
		{"interval_seconds", shimwire.VolumeIntervalMax, &settled.IntervalSeconds},
	} {
		read, err := readPositiveInteger(fields[number.field], key+"."+number.field, number.max)
		if err != nil {
			return VolumeTrimConfig{}, err
		}
		if read != nil {
			*number.into = *read
		}
	}
	if settled.LowPercent >= settled.HighPercent {
		return VolumeTrimConfig{}, fmt.Errorf("%s.low_percent (%d) is not below %s.high_percent (%d): the sweep stops at the low mark, so marks that meet leave it nothing to stop at",
			key, settled.LowPercent, key, settled.HighPercent)
	}
	return settled, nil
}

func ReadPodFile(path string) (PodConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return PodConfig{}, fmt.Errorf("read %s: %w", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return PodConfig{}, fmt.Errorf("parse %s: %s", path, yamlerr.Reason(err))
	}
	if len(document.Content) != 1 {
		return PodConfig{}, fmt.Errorf("%s holds no %s mapping", path, podKey)
	}
	pod, err := readPod(document.Content[0])
	if err != nil {
		return PodConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return pod, nil
}

func readPod(value *yaml.Node) (PodConfig, error) {
	if value == nil {
		return PodConfig{}, nil
	}
	if value.Kind != yaml.MappingNode {
		return PodConfig{}, fmt.Errorf("%s must be a mapping", podKey)
	}
	fields, err := describedMembers(value, podKey, podKey)
	if err != nil {
		return PodConfig{}, err
	}
	var pod PodConfig
	if pod.Env, err = readPodEnv(fields["env"]); err != nil {
		return PodConfig{}, err
	}
	if pod.Volumes, err = readPodVolumes(fields["volumes"]); err != nil {
		return PodConfig{}, err
	}
	if pod.VolumeMounts, err = readPodMounts(fields["volume_mounts"], pod.Volumes); err != nil {
		return PodConfig{}, err
	}
	readOnlyShares(pod.Volumes, pod.VolumeMounts)
	if pod.ServiceAccount, err = optionalString(fields["service_account"], podKey+".service_account"); err != nil {
		return PodConfig{}, err
	}
	if err := unfilledPlaceholder(podKey+".service_account", pod.ServiceAccount, "the ServiceAccount the pods run as"); err != nil {
		return PodConfig{}, err
	}
	if err := serviceAccountName(podKey+".service_account", pod.ServiceAccount); err != nil {
		return PodConfig{}, err
	}
	if pod.ControllerServiceAccount, err = optionalString(fields["controller_service_account"], podKey+".controller_service_account"); err != nil {
		return PodConfig{}, err
	}
	if err := unfilledPlaceholder(podKey+".controller_service_account", pod.ControllerServiceAccount, "the ServiceAccount the controller's pod runs as"); err != nil {
		return PodConfig{}, err
	}
	if err := serviceAccountName(podKey+".controller_service_account", pod.ControllerServiceAccount); err != nil {
		return PodConfig{}, err
	}
	return pod, nil
}

func unfilledPlaceholder(key, value, put string) error {
	if !strings.Contains(value, "${") {
		return nil
	}
	return fmt.Errorf("%s is an unfilled placeholder: put %s in its place", key, put)
}

func dns1123SubdomainName(key, value, kind, article string) error {
	if value == "" || len(validation.IsDNS1123Subdomain(value)) == 0 {
		return nil
	}
	return fmt.Errorf("%s is no %s's name: %s is named with lowercase letters, digits, '-' and '.', starting and ending with a letter or digit, in at most 253 characters",
		wordNamed(key, value), kind, article)
}

func serviceAccountName(key, value string) error {
	return dns1123SubdomainName(key, value, "ServiceAccount", "a ServiceAccount")
}

func readPodEnv(value *yaml.Node) (map[string]string, error) {
	const key = podKey + ".env"
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of variable to value", key)
	}
	env := map[string]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, entry := value.Content[i], value.Content[i+1]
		name := nameNode.Value
		if nameNode.Kind != yaml.ScalarNode || !envVarName.MatchString(name) {
			return nil, envNameRefusal(key, i/2+1)
		}
		var text string
		if entry.Kind != yaml.ScalarNode || entry.Tag == "!!null" || entry.Decode(&text) != nil {
			return nil, fmt.Errorf("%s entry %d: its value must be a string", key, i/2+1)
		}
		switch _, twice := env[name]; {
		case twice:
			return nil, fmt.Errorf("%s entry %d names a variable an earlier entry names", key, i/2+1)
		case runtime.HoldsSecretValue(name):
			return nil, fmt.Errorf("%s entry %d sets a credential-shaped variable: a credential comes from a Secret, so mount one with %s.volumes or name its key in provider_keys",
				key, i/2+1, podKey)
		}
		if name == runtime.SpendAttributesVariable {
			if why := spendAttributesRefusal(text); why != "" {
				return nil, fmt.Errorf("%s sets %s to %s: %s", key, name, spendAttributesRule, why)
			}
		}
		env[name] = text
	}
	return env, nil
}

func readOnlyShares(volumes []corev1.Volume, mounts []corev1.VolumeMount) {
	for i := range volumes {
		v := &volumes[i]
		if v.PersistentVolumeClaim == nil && v.NFS == nil {
			continue
		}
		writable := slices.ContainsFunc(mounts, func(m corev1.VolumeMount) bool { return m.Name == v.Name && !m.ReadOnly })
		if v.PersistentVolumeClaim != nil {
			v.PersistentVolumeClaim.ReadOnly = !writable
		} else {
			v.NFS.ReadOnly = !writable
		}
	}
}

func readPodVolumes(value *yaml.Node) ([]corev1.Volume, error) {
	const key = podKey + ".volumes"
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	named := map[string]int{}
	volumes := make([]corev1.Volume, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		fields, err := describedMembers(entry, field, podKey+".volumes[]")
		if err != nil {
			return nil, err
		}
		var volume corev1.Volume
		if volume.Name, err = requiredString(fields["name"], field+".name", ""); err != nil {
			return nil, err
		}
		earlier, twice := named[volume.Name]
		switch {
		case twice && !keyShape(volume.Name):
			return nil, fmt.Errorf("%s.name is the name %s[%d] carries too: each volume is named once", field, key, earlier)
		case twice:
			return nil, fmt.Errorf("%s names %s twice", key, volume.Name)
		case setCount(fields, volumeSources...) != 1:
			return nil, fmt.Errorf("%s must set exactly one of %s", field, strings.Join(volumeSources, ", "))
		}
		named[volume.Name] = index
		var source objectSource
		switch {
		case fields["secret"] != nil:
			if source, err = readObjectSource(fields["secret"], field+".secret", volumeSecretMembers); err == nil {
				volume.Secret = &corev1.SecretVolumeSource{SecretName: source.name, Items: source.items, DefaultMode: source.mode}
			}
		case fields["config_map"] != nil:
			if source, err = readObjectSource(fields["config_map"], field+".config_map", volumeConfigMapMembers); err == nil {
				volume.ConfigMap = &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: source.name}, Items: source.items, DefaultMode: source.mode,
				}
			}
		case fields["projected"] != nil:
			volume.Projected, err = readProjected(fields["projected"], field+".projected")
		case fields["persistent_volume_claim"] != nil:
			volume.PersistentVolumeClaim, err = readClaimSource(fields["persistent_volume_claim"], field+".persistent_volume_claim")
		default:
			volume.NFS, err = readNFSSource(fields["nfs"], field+".nfs")
		}
		if err != nil {
			return nil, err
		}
		if claim := volume.PersistentVolumeClaim; claim != nil {
			if other := slices.IndexFunc(volumes, func(v corev1.Volume) bool {
				return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim.ClaimName
			}); other >= 0 {
				claimNamed := " " + claim.ClaimName
				if tokenShaped(claim.ClaimName) {
					claimNamed = ""
				}
				return nil, fmt.Errorf("%s.persistent_volume_claim.name%s is the claim of %s[%d] too: mount the one volume at each path (volume_mounts takes sub_path) instead of naming the claim twice", field, claimNamed, key, other)
			}
		}
		volumes = append(volumes, volume)
	}
	return volumes, nil
}

var volumeSources = []string{"secret", "config_map", "projected", "persistent_volume_claim", "nfs"}

func readClaimSource(value *yaml.Node, key string) (*corev1.PersistentVolumeClaimVolumeSource, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, podKey+".volumes[].persistent_volume_claim")
	if err != nil {
		return nil, err
	}
	name, err := requiredString(fields["name"], key+".name", "")
	if err != nil {
		return nil, err
	}
	if err := dns1123SubdomainName(key+".name", name, "PersistentVolumeClaim", "a claim"); err != nil {
		return nil, err
	}
	return &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name}, nil
}

func readNFSSource(value *yaml.Node, key string) (*corev1.NFSVolumeSource, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, podKey+".volumes[].nfs")
	if err != nil {
		return nil, err
	}
	server, err := requiredString(fields["server"], key+".server", "")
	if err != nil {
		return nil, err
	}
	if err := refuseNonASCIIValue(key+".server", server); err != nil {
		return nil, err
	}
	if net.ParseIP(server) == nil && (len(validation.IsDNS1123Subdomain(strings.ToLower(server))) != 0 || numericLastLabel(server)) {
		return nil, fmt.Errorf("%s.server must be an IP address or a DNS name, with no scheme, port, path or brackets", key)
	}
	if ip := net.ParseIP(server); ip != nil && ip.To4() != nil && strings.Contains(server, ":") {
		return nil, fmt.Errorf("%s.server %q is an IPv4 address in IPv6 form, which the kubelet mounts unbracketed and mount.nfs cannot parse: write %s", key, server, ip.To4())
	}
	if isLoopbackHost(server) || isUnspecifiedHost(server) {
		return nil, fmt.Errorf("%s.server %s is the node itself or no address: the node's kubelet mounts the share, so name the server's own address", key, server)
	}
	exportPath, err := requiredString(fields["path"], key+".path", "")
	if err != nil {
		return nil, err
	}
	if !path.IsAbs(exportPath) || path.Clean(exportPath) != exportPath {
		return nil, fmt.Errorf("%s.path must be a clean absolute path", key)
	}
	return &corev1.NFSVolumeSource{Server: server, Path: exportPath}, nil
}

func numericLastLabel(host string) bool {
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	last := strings.ToLower(labels[len(labels)-1])
	if strings.HasPrefix(last, "0x") {
		return true
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

func setCount(fields map[string]*yaml.Node, names ...string) int {
	count := 0
	for _, name := range names {
		if fields[name] != nil {
			count++
		}
	}
	return count
}

type objectSource struct {
	name  string
	items []corev1.KeyToPath
	mode  *int32
}

func readObjectSource(value *yaml.Node, key string, described func(*yaml.Node, string) (map[string]*yaml.Node, error)) (objectSource, error) {
	if value.Kind != yaml.MappingNode {
		return objectSource{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := described(value, key)
	if err != nil {
		return objectSource{}, err
	}
	var source objectSource
	if source.name, err = requiredString(fields["name"], key+".name", ""); err != nil {
		return objectSource{}, err
	}
	if mode := fields["default_mode"]; mode != nil {
		if source.mode, err = readFileMode(mode, key+".default_mode"); err != nil {
			return objectSource{}, err
		}
	}
	items := fields["items"]
	if items == nil {
		return source, nil
	}
	if items.Kind != yaml.SequenceNode {
		return objectSource{}, fmt.Errorf("%s.items must be an array", key)
	}
	for index, entry := range items.Content {
		field := fmt.Sprintf("%s.items[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return objectSource{}, fmt.Errorf("%s must be a mapping", field)
		}
		item, err := describedMembers(entry, field, podKey+".volumes[].secret.items[]")
		if err != nil {
			return objectSource{}, err
		}
		var one corev1.KeyToPath
		if one.Key, err = requiredString(item["key"], field+".key", ""); err != nil {
			return objectSource{}, err
		}
		if one.Path, err = requiredString(item["path"], field+".path", ""); err != nil {
			return objectSource{}, err
		}
		source.items = append(source.items, one)
	}
	return source, nil
}

func volumeSecretMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, podKey+".volumes[].secret")
}

func volumeConfigMapMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, podKey+".volumes[].config_map")
}

func projectedSecretMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, podKey+".volumes[].projected.sources[].secret")
}

func projectedConfigMapMembers(value *yaml.Node, key string) (map[string]*yaml.Node, error) {
	return describedMembers(value, key, podKey+".volumes[].projected.sources[].config_map")
}

var modeWord = regexp.MustCompile(`^[-+]?[0-9][0-9A-Za-z_]{0,6}$`)

func readFileMode(value *yaml.Node, key string) (*int32, error) {
	digits, octal := strings.CutPrefix(value.Value, "0o")
	if !octal {
		if digits, octal = strings.CutPrefix(value.Value, "0"); octal && digits == "" {
			digits = "0"
		}
	}
	mode, err := strconv.ParseUint(digits, 8, 32)
	if value.Kind != yaml.ScalarNode || (value.Tag != "!!int" && value.Tag != "!!str") || !octal || err != nil || mode > 0o777 {
		got := "a value that is no number"
		switch {
		case value.Kind == yaml.MappingNode:
			got = "a mapping"
		case value.Kind == yaml.SequenceNode:
			got = "a sequence"
		case modeWord.MatchString(value.Value):
			got = strconv.Quote(value.Value)
		}
		return nil, fmt.Errorf(`%s must be a file mode in octal digits with a leading 0 or 0o, from 0 to 0777, such as 0440 or "0440"; got %s`, key, got)
	}
	bits := int32(mode)
	return &bits, nil
}

func readProjected(value *yaml.Node, key string) (*corev1.ProjectedVolumeSource, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, podKey+".volumes[].projected")
	if err != nil {
		return nil, err
	}
	sources := fields["sources"]
	switch {
	case sources != nil && sources.Kind != yaml.SequenceNode:
		return nil, fmt.Errorf("%s.sources must be an array", key)
	case sources == nil || len(sources.Content) == 0:
		return nil, fmt.Errorf("%s.sources must name at least one source", key)
	}
	projected := &corev1.ProjectedVolumeSource{}
	for index, entry := range sources.Content {
		field := fmt.Sprintf("%s.sources[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		kinds, err := describedMembers(entry, field, podKey+".volumes[].projected.sources[]")
		if err != nil {
			return nil, err
		}
		if setCount(kinds, "service_account_token", "secret", "config_map") != 1 {
			return nil, fmt.Errorf("%s must set exactly one of service_account_token, secret, config_map", field)
		}
		var source corev1.VolumeProjection
		var object objectSource
		switch {
		case kinds["service_account_token"] != nil:
			source.ServiceAccountToken, err = readTokenProjection(kinds["service_account_token"], field+".service_account_token")
		case kinds["secret"] != nil:
			if object, err = readObjectSource(kinds["secret"], field+".secret", projectedSecretMembers); err == nil {
				source.Secret = &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: object.name}, Items: object.items}
			}
		default:
			if object, err = readObjectSource(kinds["config_map"], field+".config_map", projectedConfigMapMembers); err == nil {
				source.ConfigMap = &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: object.name}, Items: object.items}
			}
		}
		if err != nil {
			return nil, err
		}
		projected.Sources = append(projected.Sources, source)
	}
	return projected, nil
}

const minTokenExpiry = 600

func readTokenProjection(value *yaml.Node, key string) (*corev1.ServiceAccountTokenProjection, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, podKey+".volumes[].projected.sources[].service_account_token")
	if err != nil {
		return nil, err
	}
	token := &corev1.ServiceAccountTokenProjection{}
	if token.Path, err = requiredString(fields["path"], key+".path", ""); err != nil {
		return nil, err
	}
	if token.Audience, err = optionalString(fields["audience"], key+".audience"); err != nil {
		return nil, err
	}
	if err := unfilledPlaceholder(key+".audience", token.Audience, "the audience the token is for"); err != nil {
		return nil, err
	}
	expiry, err := readInt(fields["expiration_seconds"], key+".expiration_seconds")
	switch {
	case err != nil:
		return nil, err
	case expiry != nil && *expiry <= 0:
		return nil, fmt.Errorf("%s.expiration_seconds must be a positive integer", key)
	case expiry != nil && *expiry < minTokenExpiry:
		return nil, fmt.Errorf("%s.expiration_seconds must be at least %d: the API server issues no projected token for less than 10 minutes", key, minTokenExpiry)
	case expiry != nil:
		seconds := int64(*expiry)
		token.ExpirationSeconds = &seconds
	}
	return token, nil
}

func readPodMounts(value *yaml.Node, volumes []corev1.Volume) ([]corev1.VolumeMount, error) {
	const key = podKey + ".volume_mounts"
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	declared := map[string]bool{}
	for _, volume := range volumes {
		declared[volume.Name] = true
	}
	mountedBy := map[string]string{}
	mounts := make([]corev1.VolumeMount, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		fields, err := describedMembers(entry, field, podKey+".volume_mounts[]")
		if err != nil {
			return nil, err
		}
		mount := corev1.VolumeMount{ReadOnly: true}
		if mount.Name, err = requiredString(fields["volume"], field+".volume", ""); err != nil {
			return nil, err
		}
		switch {
		case !declared[mount.Name] && !keyShape(mount.Name):
			return nil, fmt.Errorf("%s.volume names no volume of %s.volumes", field, podKey)
		case !declared[mount.Name]:
			return nil, fmt.Errorf("%s.volume %s names no volume of %s.volumes", field, mount.Name, podKey)
		}
		if mount.MountPath, err = requiredString(fields["mount_path"], field+".mount_path", ""); err != nil {
			return nil, err
		}
		if !path.IsAbs(mount.MountPath) || path.Clean(mount.MountPath) != mount.MountPath {
			return nil, fmt.Errorf("%s.mount_path must be a clean absolute path", field)
		}
		if earlier, taken := mountedBy[mount.MountPath]; taken {
			if !pathShape(mount.MountPath) {
				return nil, fmt.Errorf("%s.mount_path is also %s's", field, earlier)
			}
			return nil, fmt.Errorf("%s.mount_path %s is also %s's", field, mount.MountPath, earlier)
		}
		mountedBy[mount.MountPath] = field
		if mount.SubPath, err = optionalString(fields["sub_path"], field+".sub_path"); err != nil {
			return nil, err
		}
		if readOnly := fields["read_only"]; readOnly != nil {
			if readOnly.Tag != "!!bool" || readOnly.Decode(&mount.ReadOnly) != nil {
				return nil, fmt.Errorf("%s.read_only must be true or false", field)
			}
		}
		mounts = append(mounts, mount)
	}
	return mounts, nil
}

func resolveKubernetes(file fileConfig, configDir string, cfg *Config) error {
	if err := checkKubernetesKeys(file); err != nil {
		return err
	}
	block := *file.Kubernetes
	if block.Kubeconfig != "" {
		block.Kubeconfig = underConfig(block.Kubeconfig, configDir)
	}
	set, defaults := file.Kubernetes.Resources, DefaultResources()
	block.Resources = PodResources{
		Issue:      settleResources(set.Issue, defaults.Issue),
		Controller: settleResources(set.Controller, defaults.Controller),
	}
	for _, pod := range []struct {
		key     string
		settled Reservation
	}{{"issue", block.Resources.Issue}, {"controller", block.Resources.Controller}} {
		if err := requestsUnderLimits(kubernetesKey+".resources."+pod.key, pod.settled); err != nil {
			return err
		}
	}
	cfg.Runtime = Runtime{Name: "kubernetes", Kubernetes: &block}
	return nil
}

func settledRequest(request, limit, defaultRequest string) string {
	return cmp.Or(request, limit, defaultRequest)
}

func settleResources(set, defaults Reservation) Reservation {
	return Reservation{
		CPU: cmp.Or(set.CPU, defaults.CPU), CPURequest: settledRequest(set.CPURequest, set.CPU, defaults.CPURequest),
		Memory: cmp.Or(set.Memory, defaults.Memory), MemoryRequest: settledRequest(set.MemoryRequest, set.Memory, defaults.MemoryRequest),
		EphemeralStorage:        cmp.Or(set.EphemeralStorage, defaults.EphemeralStorage),
		EphemeralStorageRequest: cmp.Or(set.EphemeralStorageRequest, defaults.EphemeralStorageRequest),
	}
}

func requestsUnderLimits(prefix string, settled Reservation) error {
	for _, bound := range []struct{ requestKey, request, limitKey, limit string }{
		{"cpu_request", settled.CPURequest, "cpu", settled.CPU},
		{"memory_request", settled.MemoryRequest, "memory", settled.Memory},
		{"ephemeral_storage_request", settled.EphemeralStorageRequest, "ephemeral_storage", settled.EphemeralStorage},
	} {
		request, limit := resource.MustParse(bound.request), resource.MustParse(bound.limit)
		if request.Cmp(limit) > 0 {
			named := func(quantity string) string {
				if tokenShaped(quantity) {
					return ""
				}
				return " " + quantity
			}
			return fmt.Errorf("%s.%s%s exceeds %s%s", prefix, bound.requestKey, named(bound.request), bound.limitKey, named(bound.limit))
		}
	}
	return nil
}

var secretDataKey = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

const (
	sessionStoreKey    = kubernetesKey + ".session_store"
	sessionDSNKey      = kubernetesKey + ".session_dsn_secret"
	sessionDatabaseKey = kubernetesKey + ".session_database"
)

func readSessionStore(store, dsnSecret, database *yaml.Node) (ompsessions.Store, error) {
	name, err := readString(store, sessionStoreKey)
	if err != nil {
		return ompsessions.Store{}, err
	}
	kind := ompsessions.StoreVolume
	if name != nil {
		kind = ompsessions.StoreKind(*name)
	}
	switch kind {
	case ompsessions.StorePostgres, ompsessions.StoreCloudSQLIAM, ompsessions.StoreRDSIAM:
	case ompsessions.StoreVolume:
		return ompsessions.Store{}, errors.New(sessionStoreKey + " must name a store that keeps sessions in a database, and is required (INFRA-80):" +
			" an issue pod's disk is the pod's own ephemeral volume, deleted with the pod, so a session kept as a file on it ('pvc', also what an omitted session_store means) dies with it," +
			" and the next launch finds no session to resume, so the claim starts a fresh agent without that conversation (internal/supervise's startFresh)")
	default:
		return ompsessions.Store{}, fmt.Errorf("%s must name a supported database store: 'postgres' or 'cloudsql-iam'", wordNamed(sessionStoreKey, string(kind)))
	}
	if dsnSecret != nil && kind != ompsessions.StorePostgres {
		return ompsessions.Store{}, inertSessionKey(sessionDSNKey, kind)
	}
	if database != nil && kind == ompsessions.StorePostgres {
		return ompsessions.Store{}, inertSessionKey(sessionDatabaseKey, kind)
	}
	settled := ompsessions.Store{Kind: kind}
	switch kind {
	case ompsessions.StorePostgres:
		if settled.DSNSecret, err = requiredString(dsnSecret, sessionDSNKey,
			" with runtime.kubernetes.session_store postgres: the key of the providers Secret that holds the session database's postgres:// URL"); err != nil {
			return ompsessions.Store{}, err
		}
		if !secretDataKey.MatchString(settled.DSNSecret) {
			return ompsessions.Store{}, fmt.Errorf("%s is not a Secret data key ([-._a-zA-Z0-9]+)", sessionDSNKey)
		}
	case ompsessions.StoreCloudSQLIAM:
		if settled.Database, err = readSessionDatabase(database); err != nil {
			return ompsessions.Store{}, err
		}
	case ompsessions.StoreRDSIAM:
		if settled.Database, err = readRDSSessionDatabase(database); err != nil {
			return ompsessions.Store{}, err
		}
	}
	return settled, nil
}

func inertSessionKey(key string, kind ompsessions.StoreKind) error {
	return fmt.Errorf("%s is not used when %s is %s; remove it", key, sessionStoreKey, kind)
}

func readSessionDatabase(value *yaml.Node) (ompsessions.Database, error) {
	if value == nil {
		return ompsessions.Database{}, errors.New(sessionDatabaseKey +
			" is required with runtime.kubernetes.session_store cloudsql-iam: the Cloud SQL instance, the database in it, and the IAM login each pod signs in as")
	}
	if value.Kind != yaml.MappingNode {
		return ompsessions.Database{}, errors.New(sessionDatabaseKey + " must be a mapping")
	}
	fields, err := sessionDatabaseMembers(value, false)
	if err != nil {
		return ompsessions.Database{}, err
	}
	var database ompsessions.Database
	if database.Instance, err = requiredString(fields["instance"], sessionDatabaseKey+".instance",
		": the Cloud SQL instance the pod's session proxy dials"); err != nil {
		return ompsessions.Database{}, err
	}
	if database.Name, err = requiredString(fields["name"], sessionDatabaseKey+".name",
		": the database in that instance"); err != nil {
		return ompsessions.Database{}, err
	}
	if database.User, err = requiredString(fields["user"], sessionDatabaseKey+".user",
		": the IAM login each pod signs in as"); err != nil {
		return ompsessions.Database{}, err
	}
	if database.ImpersonateServiceAccount, err = optionalString(fields["impersonate_service_account"],
		sessionDatabaseKey+".impersonate_service_account"); err != nil {
		return ompsessions.Database{}, err
	}
	if database.WriterAudience, err = optionalString(fields["writer_audience"],
		sessionDatabaseKey+".writer_audience"); err != nil {
		return ompsessions.Database{}, err
	}
	if strings.ContainsAny(database.Instance, "@/?") || strings.Contains(database.Instance, "://") {
		return ompsessions.Database{}, fmt.Errorf("%s.instance must be the Cloud SQL instance's connection name, project:region:instance, or domain:project:region:instance for a domain-scoped project; it holds an \"@\", \"/\" or \"?\", as a DSN or a URL does", sessionDatabaseKey)
	}
	if !ompsessions.ValidInstance(database.Instance) {
		return ompsessions.Database{}, fmt.Errorf("%s.instance must be the Cloud SQL instance's connection name, project:region:instance, or domain:project:region:instance for a domain-scoped project", sessionDatabaseKey)
	}
	if database.WriterAudience != "" {
		if !ompsessions.ValidWriterAudience(database.WriterAudience) {
			return ompsessions.Database{}, fmt.Errorf("%s.writer_audience must be a workload identity provider's full resource name, %s",
				sessionDatabaseKey, ompsessions.WriterAudienceForm)
		}
		if database.ImpersonateServiceAccount == "" {
			return ompsessions.Database{}, fmt.Errorf("%s.writer_audience needs %s.impersonate_service_account:"+
				" the writer token signs in to Cloud SQL only by impersonating that service account", sessionDatabaseKey, sessionDatabaseKey)
		}
	}
	if database.ImpersonateServiceAccount == "" {
		return database, nil
	}
	login, ok := ompsessions.ServiceAccountLogin(database.ImpersonateServiceAccount)
	if !ok {
		return ompsessions.Database{}, fmt.Errorf("%s.impersonate_service_account must be a Google service account's email, such as <name>@<project>.iam.gserviceaccount.com", sessionDatabaseKey)
	}
	if database.User != login {
		if tokenShaped(login) {
			return ompsessions.Database{}, fmt.Errorf("%s.user must be Cloud SQL's IAM login for the service account impersonate_service_account names, its email without .gserviceaccount.com", sessionDatabaseKey)
		}
		return ompsessions.Database{}, fmt.Errorf("%s.user must be %q: Cloud SQL's IAM login for the service account impersonate_service_account names is its email without .gserviceaccount.com", sessionDatabaseKey, login)
	}
	return database, nil
}

func readRDSSessionDatabase(value *yaml.Node) (ompsessions.Database, error) {
	if value == nil {
		return ompsessions.Database{}, errors.New(sessionDatabaseKey +
			" is required with runtime.kubernetes.session_store rds-iam")
	}
	if value.Kind != yaml.MappingNode {
		return ompsessions.Database{}, errors.New(sessionDatabaseKey + " must be a mapping")
	}
	fields, err := sessionDatabaseMembers(value, true)
	if err != nil {
		return ompsessions.Database{}, err
	}
	var database ompsessions.Database
	for _, field := range []struct {
		name string
		dest *string
	}{
		{"host", &database.Host},
		{"region", &database.Region},
		{"name", &database.Name},
		{"user", &database.User},
		{"ca_file", &database.CAFile},
	} {
		if *field.dest, err = requiredString(fields[field.name], sessionDatabaseKey+"."+field.name, ""); err != nil {
			return ompsessions.Database{}, err
		}
	}
	port, err := readInt(fields["port"], sessionDatabaseKey+".port")
	if err != nil {
		return ompsessions.Database{}, err
	}
	if port != nil && *port > 0 && *port <= 65535 {
		database.Port = uint16(*port)
	}
	if err := database.ValidateRDS(); err != nil {
		return ompsessions.Database{}, fmt.Errorf("%s.%w", sessionDatabaseKey, err)
	}
	return database, nil
}

func sessionDatabaseMembers(value *yaml.Node, rds bool) (map[string]*yaml.Node, error) {
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := value.Content[i]
		switch key.Value {
		case "host", "port", "region", "ca_file":
			if !rds {
				return nil, unknownKeyError{sessionDatabaseKey, key}
			}
		case "instance", "impersonate_service_account", "writer_audience":
			if rds {
				return nil, unknownKeyError{sessionDatabaseKey, key}
			}
		}
	}
	return describedMembers(value, sessionDatabaseKey, sessionDatabaseKey)
}

func readQuantity(value *yaml.Node, key string) (string, error) {
	if value == nil || value.Tag == "!!null" {
		return "", nil
	}
	if value.Kind == yaml.ScalarNode {
		if quantity, err := resource.ParseQuantity(value.Value); err == nil && quantity.Sign() > 0 {
			return value.Value, nil
		}
	}
	return "", fmt.Errorf("%s must be a positive Kubernetes quantity (e.g. 20Gi or 500m)", key)
}

func readScheduling(value *yaml.Node) (Scheduling, error) {
	const key = kubernetesKey + ".scheduling"
	if value == nil {
		return Scheduling{}, nil
	}
	if value.Kind != yaml.MappingNode {
		return Scheduling{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, kubernetesKey+".scheduling")
	if err != nil {
		return Scheduling{}, err
	}
	var scheduling Scheduling
	if scheduling.NodeSelector, err = readNodeSelector(fields["node_selector"], key+".node_selector"); err != nil {
		return Scheduling{}, err
	}
	if scheduling.Tolerations, err = readTolerations(fields["tolerations"], key+".tolerations"); err != nil {
		return Scheduling{}, err
	}
	if scheduling.PriorityClass, err = optionalString(fields["priority_class"], key+".priority_class"); err != nil {
		return Scheduling{}, err
	}
	return scheduling, nil
}

func readNodeSelector(value *yaml.Node, key string) (map[string]string, error) {
	if value == nil {
		return nil, nil
	}
	refusal := fmt.Errorf("%s must be a mapping of strings", key)
	if value.Kind != yaml.MappingNode {
		return nil, refusal
	}
	var selector map[string]string
	for i := 0; i+1 < len(value.Content); i += 2 {
		label, entry := value.Content[i].Value, value.Content[i+1]
		var text string
		if entry.Kind != yaml.ScalarNode || entry.Tag == "!!null" || entry.Decode(&text) != nil {
			return nil, refusal
		}
		if label == poolLabel {
			return nil, fmt.Errorf("%s must not set %s: Legion's pods share the cluster's general nodes, and the retired Legion pool's label would set them apart on nodes of their own", key, poolLabel)
		}
		if _, exists := selector[label]; exists {
			if !keyShape(label) {
				return nil, fmt.Errorf("%s names the label at line %d twice", key, value.Content[i].Line)
			}
			return nil, fmt.Errorf("%s names %s twice", key, label)
		}
		if selector == nil {
			selector = map[string]string{}
		}
		selector[label] = text
	}
	return selector, nil
}

func readTolerations(value *yaml.Node, key string) ([]Toleration, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	tolerations := make([]Toleration, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		fields, err := describedMembers(entry, field, kubernetesKey+".scheduling.tolerations[]")
		if err != nil {
			return nil, err
		}
		var toleration Toleration
		for _, part := range []struct {
			name   string
			target *string
		}{
			{"key", &toleration.Key}, {"operator", &toleration.Operator},
			{"value", &toleration.Value}, {"effect", &toleration.Effect},
		} {
			read, err := readString(fields[part.name], field+"."+part.name)
			if err != nil {
				return nil, err
			}
			if read != nil {
				*part.target = *read
			}
		}
		switch {
		case strings.TrimSpace(toleration.Key) == "":
			return nil, fmt.Errorf("%s.key must not be empty", field)
		case toleration.Operator != "Equal" && toleration.Operator != "Exists":
			return nil, fmt.Errorf("%s.operator must be Equal or Exists", field)
		case toleration.Effect != "NoSchedule" && toleration.Effect != "NoExecute" && toleration.Effect != "PreferNoSchedule":
			return nil, fmt.Errorf("%s.effect must be NoSchedule, NoExecute, or PreferNoSchedule", field)
		case toleration.Operator == "Exists" && toleration.Value != "":
			return nil, fmt.Errorf("%s.value must be omitted with operator Exists", field)
		}
		tolerations = append(tolerations, toleration)
	}
	return tolerations, nil
}

func readResources(value *yaml.Node) (PodResources, bool, error) {
	const key = kubernetesKey + ".resources"
	var resources PodResources
	if value == nil {
		return resources, false, nil
	}
	if value.Kind != yaml.MappingNode {
		return resources, false, fmt.Errorf("%s must be a mapping of issue and controller to each pod's cpu and memory reservation", key)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		name, entry := value.Content[i].Value, value.Content[i+1]
		var into *Reservation
		switch {
		case name == "issue":
			into = &resources.Issue
		case name == string(claim.RoleController):
			into = &resources.Controller
		case claim.IsBuiltin(claim.Role(name)):
			return resources, false, fmt.Errorf("%s.%s is gone: an issue pod has one reservation, %s.issue", key, name, key)
		case !keyShape(name):
			return resources, false, fmt.Errorf("%s: it must be issue or controller", unknownKeyAt(value.Content[i], key))
		default:
			return resources, false, fmt.Errorf("%s key %q must be issue or controller", key, name)
		}
		if seen[name] {
			return resources, false, fmt.Errorf("%s names %s twice", key, name)
		}
		seen[name] = true
		field := key + "." + name
		if entry.Kind != yaml.MappingNode {
			return resources, false, fmt.Errorf("%s must be a mapping of cpu and memory", field)
		}
		fields, err := describedMembers(entry, field, kubernetesKey+".resources.<POD>")
		if err != nil {
			return resources, false, err
		}
		for _, gone := range []string{"requests", "limits"} {
			if fields[gone] != nil {
				return resources, false, fmt.Errorf("%s.%s is gone: a reservation is its cpu and memory limits, with cpu_request and memory_request below them where set", field, gone)
			}
		}
		if *into, err = readReservation(fields, field); err != nil {
			return resources, false, err
		}
	}
	return resources, seen[string(claim.RoleController)], nil
}

func readReservation(fields map[string]*yaml.Node, field string) (Reservation, error) {
	var read Reservation
	for _, quantity := range []struct {
		key    string
		target *string
	}{
		{"cpu", &read.CPU}, {"cpu_request", &read.CPURequest},
		{"memory", &read.Memory}, {"memory_request", &read.MemoryRequest},
		{"ephemeral_storage", &read.EphemeralStorage}, {"ephemeral_storage_request", &read.EphemeralStorageRequest},
	} {
		var err error
		if *quantity.target, err = readQuantity(fields[quantity.key], field+"."+quantity.key); err != nil {
			return Reservation{}, err
		}
	}
	return read, nil
}

func checkKubernetesKeys(file fileConfig) error {
	secrets := file.Kubernetes.AgentSecrets
	exchange := secrets != nil && secrets.ExchangeAudience != ""
	for _, rule := range []struct {
		key    string
		absent bool
		why    string
	}{
		{"daemon_url", file.DaemonURL == nil, "a pod cannot reach the daemon's loopback address"},
		{"envoy_url", file.EnvoyURL == nil, "a pod cannot reach the loopback listener it defaults to"},
		{"nats_urls", len(file.NatsURLs) == 0, "every pod's Envoy client connects to NATS"},
		{"envoy_token_file", file.EnvoyTokenFile == nil && !exchange, "every pod receives the Envoy bearer unless " +
			agentSecretsKey + ".exchange_audience is set, under which each pod's sessions trade their own broker token and the daemon presents its own"},
		{"operator_token_file", file.OperatorTokenFile == nil, "legion claims presents this token, as legion controller start does under controller: operator"},
		{"dispatch_url", file.DispatchURL == nil, "the workflow is what launches every pod"},
		{"github_apps", file.GitHubApps == nil, "every pod's workspace is cloned with the implement App's token"},
		{"projects", file.Projects == nil, "every pod works one issue of one of the projects it names"},
	} {
		if rule.absent {
			return fmt.Errorf("%s is required when runtime is kubernetes: %s", rule.key, rule.why)
		}
	}
	for _, rule := range []struct {
		key string
		set bool
		why string
	}{
		{"omp_invocation", file.OmpInvocation != nil, "every pod runs the worker image's Oh My Pi"},
		{"omp_launch_prefix", file.OmpLaunchPrefix != nil, "every pod runs the worker image's Oh My Pi"},
	} {
		if rule.set {
			return fmt.Errorf("%s is not used when runtime is kubernetes: %s; remove %s", rule.key, rule.why, rule.key)
		}
	}
	return nil
}

func (c Config) ListenerPresentsBrokerToken() bool {
	k := c.Runtime.Kubernetes
	return c.EnvoyTokenFile == "" && k != nil && k.AgentSecrets != nil && k.AgentSecrets.ExchangeAudience != ""
}

func checkPodReachable(cfg Config) error {
	key, host, why := "bind", cfg.Bind, "bind the daemon host's own address when runtime is kubernetes"
	if err := refuseNonASCIIValue("bind", cfg.Bind); err != nil {
		return err
	}
	if cfg.AdvertiseHost != "" {
		if isLoopbackHost(cfg.Bind) {
			return fmt.Errorf("bind %s is loopback, where no pod reaches the worker stream, whatever advertise_host names; bind 0.0.0.0 or the daemon host's own address when runtime is kubernetes", cfg.Bind)
		}
		key, host, why = "advertise_host", cfg.AdvertiseHost, "name the host pods reach it at when runtime is kubernetes"
	}
	if isLoopbackHost(host) || isUnspecifiedHost(host) {
		return fmt.Errorf("%s %s is not an address a pod can reach, and every pod's shim dials the worker stream at tcp://%s; %s",
			key, host, net.JoinHostPort(host, strconv.Itoa(cfg.WorkerStreamPort)), why)
	}
	addresses := []struct{ key, value string }{
		{"daemon_url", cfg.DaemonURL}, {"envoy_url", cfg.EnvoyURL}, {"dispatch_url", cfg.DispatchURL},
	}
	for _, raw := range cfg.NatsURLs {
		addresses = append(addresses, struct{ key, value string }{"nats_urls", raw})
	}
	for _, address := range addresses {
		parsed, err := url.Parse(address.value)
		if err != nil {
			return fmt.Errorf("%s must be a valid URL", address.key)
		}
		host := parsed.Hostname()
		if err := refuseNonASCIIHost(address.key+" host", parsed); err != nil {
			return err
		}
		var why string
		switch {
		case isLoopbackHost(host):
			why = "names a loopback host, which in a pod is the pod itself"
		case isUnspecifiedHost(host):
			why = "names the unspecified address, which is no host a pod can dial"
		default:
			continue
		}
		if !keyShape(parsed.Scheme) || tokenShaped(parsed.Port()) {
			return fmt.Errorf("%s %s; name the host pods reach it at when runtime is kubernetes", address.key, why)
		}
		named := (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host}).String()
		return fmt.Errorf("%s %s %s; name the host pods reach it at when runtime is kubernetes", address.key, named, why)
	}
	return nil
}
