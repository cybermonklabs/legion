package sandbox

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type Scheduling struct {
	NodeSelector  map[string]string
	Tolerations   []corev1.Toleration
	PriorityClass string
}

type SandboxType string

const (
	SandboxGVisor  SandboxType = "gvisor"
	SandboxMicroVM SandboxType = "microvm"
)

type SandboxConfig struct {
	Type         SandboxType
	CanaryIssues []string
	MicroVM      *MicroVM
	Virtual      *Virtual
	Lattice      *Lattice
}

type MicroVM struct {
	ComputeClass, StorageClass string
	RuntimeClass               string
	DefaultMemory              int
	KeepVolume                 bool
	KeepVolumeLimit            *int
	BlockWork                  *BlockWork
	Metadata                   *MetadataEndpoint
}

func (m MicroVM) retainingVolume() *MicroVM {
	m.KeepVolume = true
	return &m
}

func (m MicroVM) withoutKeptVolume() *MicroVM {
	m.KeepVolume = false
	return &m
}

type BlockWork struct {
	Image, WorkerImage string
	Issues             []string
}

type MetadataEndpoint struct {
	WorkloadPool, IdentityProvider, ServiceAccount string
}

type Lattice struct {
	Server       string
	Repositories []string
	Issues       []string
	UseSystemCA  bool
	systemCAFile string
}

func (l *Lattice) selectsRepository(repo string) bool {
	return l != nil && slices.ContainsFunc(l.Repositories, func(named string) bool { return strings.EqualFold(named, repo) })
}

func (c SandboxConfig) latticeWorkspace(issue, repo string, scoped bool) *Lattice {
	lattice := c.Lattice
	kept := c.Of(issue) == SandboxMicroVM && c.MicroVM != nil && c.MicroVM.KeepVolume
	if scoped || kept || !lattice.selectsRepository(repo) ||
		(len(lattice.Issues) > 0 && !slices.Contains(lattice.Issues, issue)) {
		return nil
	}
	return lattice
}

type Virtual struct {
	Issues, Repositories []string
	DiskSize             resource.Quantity
	LazyListing          bool
	GitCache             string
	WarmPool             map[string]int
	MetadataDenialLabel  string
}

const MetadataDenialLabelVariable = "LEGION_VIRTUAL_METADATA_DENIAL_LABEL"

const metadataDenied = "denied"

func (c SandboxConfig) VirtualWorkspace(issue, repo string) bool {
	v := c.Virtual
	if v == nil || c.Of(issue) != SandboxMicroVM {
		return false
	}
	return slices.Contains(v.Issues, issue) ||
		slices.ContainsFunc(v.Repositories, func(named string) bool { return strings.EqualFold(named, repo) })
}

func (c SandboxConfig) Of(issue string) SandboxType {
	microVM := c.Type == SandboxMicroVM
	if slices.Contains(c.CanaryIssues, issue) {
		microVM = !microVM
	}
	if microVM {
		return SandboxMicroVM
	}
	return SandboxGVisor
}

func (c SandboxConfig) Controller() SandboxType {
	if c.Type == SandboxMicroVM {
		return SandboxMicroVM
	}
	return SandboxGVisor
}

func (c SandboxConfig) AnyMicroVM() bool {
	return c.Type == SandboxMicroVM || len(c.CanaryIssues) > 0
}

type Tools struct{ GH, Git, JJ, Legion, AgentSecrets string }

type Pod struct {
	Env                      map[string]string
	Volumes                  []corev1.Volume
	VolumeMounts             []corev1.VolumeMount
	ServiceAccount           string
	ControllerServiceAccount string
}

type ProvisionTokens interface {
	Token(ctx context.Context, repo ghrepo.Repository) (string, error)
}

type Store interface {
	TreeLive(ctx context.Context, project, tree string) (bool, error)
	IssueRunsElsewhere(ctx context.Context, project, issue, tree string) (string, error)
	IssueSandboxHome(ctx context.Context, project, issue string) (string, error)
	ClaimLive(ctx context.Context, token claim.Token) (bool, error)
	IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error)
	IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	LongClaimIssues(ctx context.Context, project, dispatchProject string, now time.Time, atLeast int) ([]string, error)
	PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error)
	RunningTaskBranches(ctx context.Context, project, issue string) ([]string, error)
	GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error)
	GatewayClasses(ctx context.Context, project string) (map[string]runtime.GatewayClass, error)
	RaiseGatewayClass(ctx context.Context, project, issue string, templateSeq int64, templateHigh bool) (runtime.GatewayClass, error)
}

type Options struct {
	Namespace, Project, DispatchProject      string
	RetireProjectRulesConfigMap              string
	RetireProjectRulesApply                  bool
	Store                                    Store
	Image                                    string
	StorageClass                             string
	IssueVolume                              resource.Quantity
	Scheduling                               Scheduling
	Sandbox                                  SandboxConfig
	Resources                                PodResources
	StreamURL                                string
	DaemonURL, EnvoyURL, DispatchURL         string
	Dispatch                                 DispatchCredential
	ListenerBroker                           bool
	NATSURLs                                 []string
	Tools                                    Tools
	AgentSecrets                             *AgentSecrets
	Pod                                      Pod
	RoleApps                                 appauth.RoleApps
	RoleConfigFiles                          map[claim.Role][]string
	ExperimentVariants                       []runtime.Variant
	ProviderKeys                             map[string]string
	LaunchSecrets                            []string
	ProvidersSecrets                         []string
	NATSUser                                 string
	SessionStore                             ompsessions.Store
	CaptureSessionEvidence                   bool
	Agent                                    []string
	Setup                                    []string
	Plugins                                  *runtime.PluginInstall
	TestPostgres                             bool
	TestPostgresDisk                         *resource.Quantity
	MemoryGuard                              *shimwire.LauncherMemoryGuard
	IssuePodsActPercentSet                   bool
	ControllerMemoryGuard                    *shimwire.LauncherMemoryGuard
	VolumeTrim                               *shimwire.LauncherVolumeTrim
	BootTimeout                              time.Duration
	RegistrationIntervals                    int
	BusyBackoff                              time.Duration
	MarkClient                               rest.Interface
	TerminationGrace                         time.Duration
	ProbeInterval                            time.Duration
	SlowCommandTimeout                       time.Duration
	Tokens                                   ProvisionTokens
	GitHubRefreshInterval                    time.Duration
	GitHubBundles                            func() *appauth.Bundles
	GitHubRepositoryCredential               appauth.RepositoryCredential
	ControllerCredential                     runtime.ControllerCredential
	GitHubDirs                               func(repo ghrepo.Repository, roles []appauth.AppRole) []string
	PrepushRepositories                      []string
	Conns                                    runtime.Conns
	AgentRuns                                launcherconn.AgentRuns
	RepositoryCache                          RepositoryCache
	CacheRepositories                        func() []ghrepo.Repository
	RepositoryRenames                        ghrepo.Renames
	Paused                                   func() bool
	GitBaseURL                               string
	GitCA                                    []byte
	OriginTips                               workspace.OriginTips
	KeptPodStart                             runtime.KeptPodStart
	MemoryGuardKilled                        runtime.MemoryGuardKilled
	ControllerMemoryGuardKilled              runtime.ControllerMemoryGuardKilled
	LeakCheckSetting                         leakguard.Setting
	Contracts                                Contracts
	VolumeReported                           runtime.VolumeReported
	RoundPodEnds                             runtime.RoundPodEnds
	LaunchTakes                              runtime.LaunchTakes
	LaunchTook                               runtime.LaunchTook
	LaunchMarkRefused                        func(ctx context.Context, target runtime.GatewayClassTarget)
	LaunchAfterTemplate, LaunchBeforeRunning func(ctx context.Context, target runtime.GatewayClassTarget)
	LeakCheck                                LeakCheckReader
	ProjectReleaseHolds                      func() bool
	Now                                      func() time.Time
	Log                                      *slog.Logger
}

type PodResources struct {
	Issue, Controller corev1.ResourceRequirements
}

type DispatchCredential struct {
	Broker     bool
	Transition string
}

type DispatchTokens struct {
	TransitionLaunches   int
	LastTransitionLaunch time.Time
	LiveLaunches         int
	Complete             bool
}

type AgentSecrets struct {
	URL, Audience    string
	TokenExpiry      time.Duration
	ExchangeAudience string
}

type InstallRef struct{ CRD, ControllerNamespace, ControllerName string }

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}

const (
	modeRunning   = "Running"
	modeSuspended = "Suspended"
)

const (
	conditionReady     = "Ready"
	conditionSuspended = "Suspended"
	conditionFinished  = "Finished"

	reasonMultiplePods    = "MultiplePods"
	reasonReconcilerError = "ReconcilerError"
)

type sandbox struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              sandboxSpec   `json:"spec"`
	Status            sandboxStatus `json:"status,omitzero"`
}

type sandboxSpec struct {
	PodTemplate          podTemplate           `json:"podTemplate"`
	VolumeClaimTemplates []volumeClaimTemplate `json:"volumeClaimTemplates,omitempty"`
	OperatingMode        string                `json:"operatingMode,omitempty"`
	Service              *bool                 `json:"service,omitempty"`
}

type podTemplate struct {
	Metadata podMetadata    `json:"metadata"`
	Spec     corev1.PodSpec `json:"spec"`
}

type podMetadata struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type volumeClaimTemplate struct {
	Metadata volumeClaimMetadata              `json:"metadata"`
	Spec     corev1.PersistentVolumeClaimSpec `json:"spec"`
}

type volumeClaimMetadata struct {
	Name   string            `json:"name,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

type sandboxStatus struct {
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

func (s *sandbox) mode() string {
	if s.Spec.OperatingMode == "" {
		return modeRunning
	}
	return s.Spec.OperatingMode
}

func (s *sandbox) condition(kind string) *metav1.Condition {
	if c := meta.FindStatusCondition(s.Status.Conditions, kind); c != nil && c.ObservedGeneration == s.Generation {
		return c
	}
	return nil
}
