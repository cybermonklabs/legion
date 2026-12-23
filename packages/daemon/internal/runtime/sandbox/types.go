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
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Scheduling is the placement the operator gives Legion's pods, which share the cluster's general
// nodes: a pod selects and tolerates what this names and, in a microVM, its ComputeClass, and
// nothing else (placement).
type Scheduling struct {
	NodeSelector  map[string]string
	Tolerations   []corev1.Toleration
	PriorityClass string
}

// SandboxType is the sandbox a pod runs in: an issue pod's, its issue's (SandboxConfig.Of), and
// the project controller's, the project's type (SandboxConfig.Controller).
type SandboxType string

const (
	// SandboxGVisor is gVisor: the sandbox of every issue pod the configuration names no other
	// for, of the controller's pod where the project's type is not microvm, and of every other pod
	// the runtime builds, the repository cache pods and the image probe's, whatever it says.
	SandboxGVisor SandboxType = "gvisor"
	// SandboxMicroVM is a GKE Sandbox microVM, on a node of the ComputeClass MicroVM names.
	SandboxMicroVM SandboxType = "microvm"
)

// SandboxConfig is runtime.kubernetes.sandbox, settled, as the daemon hands it over member for
// member (config.SandboxConfig): the sandbox of the project's issue pods and of its controller's
// pod, the issues whose pods run in the other one, and where a microVM pod runs. It places the
// issue pods (Of) and the controller's pod (Controller) alone: the repository cache pods and the
// image probe run in gVisor whatever it says. The zero value runs every pod in gVisor.
type SandboxConfig struct {
	Type         SandboxType
	CanaryIssues []string
	MicroVM      *MicroVM
	Virtual      *Virtual
}

// MicroVM is runtime.kubernetes.sandbox.microvm: the GKE ComputeClass whose nodes run the microVM
// pods; the StorageClass of the microVM issue pods' disks, runtime.kubernetes.storage_class where
// the block names none, which the loader fills in (the controller's disk stays on
// runtime.kubernetes.storage_class in either sandbox, diskSpec); the RuntimeClass and the guest
// memory of every microVM pod, an issue's and the controller's; whether an issue pod keeps its
// volume; and the metadata endpoint their launchers serve, nil for none.
type MicroVM struct {
	ComputeClass, StorageClass string
	RuntimeClass               string
	DefaultMemory              int
	KeepVolume                 bool
	Metadata                   *MetadataEndpoint
}

// MetadataEndpoint is runtime.kubernetes.sandbox.microvm.metadata, which a microVM pod's launcher
// is told (launcher.MetadataConfig): the cluster's Workload Identity pool,
// `<PROJECT_ID>.svc.id.goog`, which is also the audience of the projected token the launcher
// exchanges for a Google one (workloadIdentityVolumes), and the cluster's identity provider.
type MetadataEndpoint struct {
	WorkloadPool, IdentityProvider string
}

// Virtual is runtime.kubernetes.sandbox.virtual: which microVM issue pods mount a virtual
// workspace (VirtualWorkspace), the size of each such pod's raw block device, which the microVM
// block's StorageClass provisions, whether its lower layer lists each directory on its first
// lookup rather than the whole tree when it mounts, and the git cache's base URL its vws sidecar
// and workspace-init read the repository from (DefaultGitCache unless the block names another).
type Virtual struct {
	Issues, Repositories []string
	DiskSize             resource.Quantity
	LazyListing          bool
	GitCache             string
}

// VirtualWorkspace reports whether issue's pod, of repository repo, mounts a virtual workspace:
// the block names the issue's exact key or the repository in any case, and the pod runs in a
// microVM (Of), the one sandbox whose kernel the vws sidecar can mount in.
func (c SandboxConfig) VirtualWorkspace(issue, repo string) bool {
	v := c.Virtual
	if v == nil || c.Of(issue) != SandboxMicroVM {
		return false
	}
	return slices.Contains(v.Issues, issue) ||
		slices.ContainsFunc(v.Repositories, func(named string) bool { return strings.EqualFold(named, repo) })
}

// Of is the sandbox issue's pod runs in: Type, or the other one when CanaryIssues names the
// issue's exact key.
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

// Controller is the sandbox the project controller's pod runs in: Type, a microVM where it is
// microvm and gVisor otherwise. CanaryIssues never moves it: the list names issues, and the
// controller has none, so the controller of a gVisor project stays in gVisor whatever the list or
// the microvm block says.
func (c SandboxConfig) Controller() SandboxType {
	if c.Type == SandboxMicroVM {
		return SandboxMicroVM
	}
	return SandboxGVisor
}

// AnyMicroVM reports whether a pod may run in a microVM: Type is microvm, under which the
// controller's pod runs in one and so does every issue pod the canary list does not name, or
// CanaryIssues names an issue, whose pod then runs in a microVM on a gVisor project.
func (c SandboxConfig) AnyMicroVM() bool {
	return c.Type == SandboxMicroVM || len(c.CanaryIssues) > 0
}

// Tools are absolute paths inside the worker image. Legion is the `legion` every container runs
// (/opt/legion/bin/legion), whose directory also leads the pod's PATH. AgentSecrets is the
// `agent-secrets` client (/opt/legion/bin/agent-secrets), which the shim runs only for a pod the
// runtime enrolls with the secrets broker (Options.AgentSecrets). GH, Git, and JJ reach no agent: a
// tree agent's gh, git and jj are the ones its PATH resolves in the image, and its credential is
// the gh files under GH_CONFIG_DIR, so the three serve only CheckPod's refusal of an operator's
// mount at, under, or above a path the image owns (operatorpod.go).
type Tools struct{ GH, Git, JJ, Legion, AgentSecrets string }

// Pod is what the operator adds to every pod Legion runs, the image probe's included
// (runtime.kubernetes.pod): variables and volume mounts for the agent's container (the worker's,
// or the probe's), never an init container, the volumes those mounts name, beside Legion's own, and
// the ServiceAccount the pods run as, the namespace's default when unset. ControllerServiceAccount
// is the one the project controller's pod runs as in its place when set (controllerPod's
// serviceAccount); unset, that pod runs as ServiceAccount like every issue pod, and a repository
// cache's pod runs as ServiceAccount too while the cache's bucket is off (RepositoryCache). A
// variable's value reaches the process as written: the kubelet's `$(NAME)` expansion does not apply
// (kubeletLiteral). CheckPod refuses a name or path of Legion's own or the worker image's. Its
// fields are config.PodConfig's, one for one, since the daemon converts the one into the other.
type Pod struct {
	Env                      map[string]string
	Volumes                  []corev1.Volume
	VolumeMounts             []corev1.VolumeMount
	ServiceAccount           string
	ControllerServiceAccount string
}

// ProvisionTokens mints the installation token workspace-init uses to clone a repository.
// The daemon's is appauth; a harness's may be a token file read on every call.
type ProvisionTokens interface {
	Token(ctx context.Context, repo ghrepo.Repository) (string, error)
}

// Store is the durable state the runtime reads: the daemon's store (store.Store), or a test's
// fake.
type Store interface {
	TreeLive(ctx context.Context, project, tree string) (bool, error)
	IssueRunsElsewhere(ctx context.Context, project, issue, tree string) (string, error)
	IssueSandboxHome(ctx context.Context, project, issue string) (string, error)
	ClaimUnretired(ctx context.Context, token claim.Token) (bool, error)
	IssueClaims(ctx context.Context, project, issue string) ([]supervise.Claim, error)
	IssuesClaims(ctx context.Context, project string, issues []string) ([]supervise.Claim, error)
	ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error)
	LongClaimIssues(ctx context.Context, project, dispatchProject string, now time.Time, atLeast int) ([]string, error)
	PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error)
	GatewayClass(ctx context.Context, project, issue string) (runtime.GatewayClass, error)
	GatewayClasses(ctx context.Context, project string) (map[string]runtime.GatewayClass, error)
	RaiseGatewayClass(ctx context.Context, project, issue string, templateSeq int64, templateHigh bool) (runtime.GatewayClass, error)
}

// Options is what a Runtime is built from. Every field without a stated default is required.
type Options struct {
	Namespace, Project, DispatchProject      string
	SessionWork                              handle.SessionWork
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
	ControllerSlackChannels                  []string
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
	ControllerCredential                     runtime.ControllerCredential
	GitHubDirs                               func(repo ghrepo.Repository, roles []appauth.AppRole) []string
	PrepushRepositories                      []string
	Conns                                    runtime.Conns
	RepositoryCache                          RepositoryCache
	CacheRepositories                        func() []ghrepo.Repository
	RepositoryRenames                        ghrepo.Renames
	Paused                                   func() (int64, bool)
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
	PauseStopCovers                          runtime.PauseStopCovers
	PauseStopKept                            runtime.PauseStopKept
	LaunchMarkRefused                        func(ctx context.Context, target runtime.GatewayClassTarget)
	LaunchAfterTemplate, LaunchBeforeRunning func(ctx context.Context, target runtime.GatewayClassTarget)
	LeakCheck                                LeakCheckReader
	ProjectReleaseHolds                      func() bool
	Now                                      func() time.Time
	Log                                      *slog.Logger
}

// PodResources are the requirements of the two pods the runtime builds, each a whole pod's: an
// issue pod's, whose one container runs every workflow role, and the project controller's.
type PodResources struct {
	Issue, Controller corev1.ResourceRequirements
}

// DispatchCredential is the Dispatch credential a launch's role holds.
//
// Broker is dispatch_token_broker, which every launch of a daemon that writes Dispatch runs under:
// a launch into a pod that carries an exchange identity (launch.trades) carries no Dispatch token
// at all, and its role is told DISPATCH_TOKEN_BROKER=1, under which its Dispatch client trades that
// identity at the secrets broker for a token of its own session. It needs
// AgentSecrets.ExchangeAudience, so every pod a launch builds carries the identity. Transition,
// given only with Broker, is the shared token dispatch_token_transition_file holds: a launch that
// keeps a live pod built before the identity carries it as DISPATCH_TOKEN in its start command's
// Files, which the launcher writes into the generation's private directory and its role reads
// through DISPATCH_TOKEN_FILE, since a role of such a pod has no identity to trade until its update
// round replaces the pod; with no Transition such a launch is refused, nothing of the pod touched,
// and waits for that round (runtime.ErrAwaitingPodRound).
type DispatchCredential struct {
	Broker     bool
	Transition string
}

// DispatchTokens is what the runtime counts of the Dispatch tokens its launches hand out
// (Runtime.DispatchTokens): the two counts a deployment under dispatch_token_broker reads before
// it removes dispatch_token_transition_file (dispatch://INFRA-4425 R4).
//
// TransitionLaunches is how many launches since this runtime was built sent a start that carried
// the transition token (DispatchCredential.Transition), and LastTransitionLaunch when the latest
// of them was sent, zero before the first. LiveLaunches is how many claims' live generations
// started with DISPATCH_TOKEN in their start command's Files, whichever daemon started them: the
// launcher deletes those files with the generation, so a token handed to a role lives exactly as
// long as the generation it was handed to.
//
// Complete is whether LiveLaunches counts the current generation of every claim: true once a
// reconciliation has adopted every known claim that names a process, and each claim it adopted has
// been read running, has left the watch or has been launched again. A restarted daemon learns an
// earlier daemon's generations only from those reads, so until then LiveLaunches can be lower than
// the generations that carry a token. It can be true for a short time while a process its claim has
// let go still holds a token: between a relaunch's start and the earlier process's stop, or after
// a daemon stopped in the middle of a launch. The claim's next launch stops that process.
type DispatchTokens struct {
	TransitionLaunches   int
	LastTransitionLaunch time.Time
	LiveLaunches         int
	Complete             bool
}

// AgentSecrets is the secrets broker the runtime enrolls every pod with: the URL the
// pod's `agent-secrets` client calls, and the audience and lifetime of the projected token each
// pod carries for it. Nil enrolls none, and no pod carries the token, the key volume, the
// variables, or the shim flags. ExchangeAudience is the audience of a second projected token
// every enrolled pod carries. Empty, no pod carries an exchange identity.
type AgentSecrets struct {
	URL, Audience    string
	TokenExpiry      time.Duration
	ExchangeAudience string
}

// InstallRef names the pieces of Agent Sandbox a cluster must have: the Sandbox CRD, and the
// controller's Deployment. Production's are sandboxes.agents.x-k8s.io and
// agent-sandbox-system/agent-sandbox-controller.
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
