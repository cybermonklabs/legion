package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ runtime.Runtime = (*Runtime)(nil)
var _ runtime.RepositoryCacheSweeper = (*Runtime)(nil)

// SupportsTaskWorktrees reports that this runtime can ask its launchers to open task working copies.
func (*Runtime) SupportsTaskWorktrees() bool { return true }

const apiTimeout = 30 * time.Second

const recheckInterval = 500 * time.Millisecond

type Runtime struct {
	launcherconn.Agents

	namespace, project, image, storageClass string
	dispatchProject                         string

	retireProjectRulesConfigMap string
	retireProjectRulesApply     bool
	rulesPreviewMu              sync.Mutex
	rulesPreviewAfter           string

	probeRun                                 string
	volumeSize                               resource.Quantity
	scheduling                               Scheduling
	sandboxConfig                            SandboxConfig
	resources                                PodResources
	streamURL, daemonURL, envoyURL           string
	dispatchURL                              string
	dispatch                                 DispatchCredential
	listenerBroker                           bool
	natsURLs, nativeNATSURLs                 []string
	tools                                    Tools
	pod                                      Pod
	issueRoles                               []claim.Role
	freePlaces                               int
	roleApps                                 appauth.RoleApps
	roleConfigFiles                          map[claim.Role][]string
	experimentVariants                       []runtime.Variant
	variantFiles                             []string
	providerKeys                             map[string]string
	providersSecrets                         []string
	natsUser                                 string
	sessionStore                             ompsessions.Store
	captureSessionEvidence                   bool
	agentSecrets                             *AgentSecrets
	agent                                    []string
	setup                                    []string
	plugins                                  *runtime.PluginInstall
	testPostgres                             bool
	bootTimeout                              time.Duration
	registrationIntervals                    int
	busyBackoff                              time.Duration
	markRowBound                             time.Duration
	provisionBound                           time.Duration
	launchBound                              time.Duration
	terminationGrace                         time.Duration
	probeInterval                            time.Duration
	slowCommandTimeout                       time.Duration
	tokens                                   ProvisionTokens
	newGitHubBundles                         func() *appauth.Bundles
	githubRepositoryCredential               appauth.RepositoryCredential
	controllerCredential                     runtime.ControllerCredential
	gitHubDirs                               func(repo ghrepo.Repository, roles []appauth.AppRole) []string
	store                                    Store
	conns                                    runtime.Conns
	launchers                                *launchers
	launcherAuth                             launcherCredentials
	projectReleaseHolds                      func() bool
	now                                      func() time.Time
	log                                      *slog.Logger
	launchedMu                               sync.Mutex
	slotFences                               map[slotKey]*slotFence
	testPostgresDisk                         *resource.Quantity
	keptVolumeBound                          time.Duration
	cacheStartBound                          time.Duration
	renames                                  ghrepo.Renames
	clock                                    clock.Clock
	helloBindBound                           time.Duration
	gitHubRefresh                            time.Duration
	memoryGuard                              *shimwire.LauncherMemoryGuard
	earlierMemoryGuard                       *shimwire.LauncherMemoryGuard
	controllerMemoryGuard                    *shimwire.LauncherMemoryGuard
	leakCheck                                leakguard.Setting
	contracts                                Contracts
	volumeTrim                               *shimwire.LauncherVolumeTrim
	roundPodEnds                             runtime.RoundPodEnds
	launchTakes                              runtime.LaunchTakes
	launchTook                               runtime.LaunchTook
	launchMarkRefused                        func(ctx context.Context, target runtime.GatewayClassTarget)
	tellPodFailed                            func(context.Context, runtime.PodFailure) error
	launchAfterTemplate, launchBeforeRunning func(ctx context.Context, target runtime.GatewayClassTarget)
	podShapes                                map[podShapeKey]string
	cacheConfig                              RepositoryCache
	cacheRepositories                        func() []ghrepo.Repository
	paused                                   func() bool
	cacheDial                                func(ctx context.Context, network, address string) (net.Conn, error)
	gitBaseURL                               string
	gitCA                                    []byte
	originTips                               workspace.OriginTips
	launchersClosed                          <-chan struct{}

	lifetime                          context.Context
	dyn                               dynamic.Interface
	kube                              kubernetes.Interface
	sandboxes                         cache.SharedIndexInformer
	pods                              cache.SharedIndexInformer
	services                          cache.SharedIndexInformer
	sandboxFeed, podFeed, serviceFeed feed

	mu                       sync.Mutex
	changed                  chan struct{}
	launcherChanged          chan struct{}
	watch                    map[claim.Token]runtime.Locator
	observer                 *observer
	sessions                 map[claim.Token]launchedSession
	dispatchTokenClaims      map[claim.Token]string
	dispatchTokenUnread      map[claim.Token]string
	dispatchTokensReconciled bool
	transitionLaunches       int
	lastTransitionLaunch     time.Time
	podTurns                 map[string]chan struct{}
	stranded                 map[string]string
	strandedGen              uint64
	lostCreates              map[string]bool
	reportsUnknown           map[string]unknownReports
	intendedEnds             map[string]intendedEnd
	endReadings              map[string]endReading
	taken                    map[string]sandboxTaken
	occupiedCaches           map[string]bool
	cacheSweepAfter          string
	cacheRequests            map[string]ghrepo.Repository
	cacheHealth              map[string]cacheHealthRead
	cacheBearers             map[string]string
	gatewayClassBoot         atomic.Int64
	marks                    rest.Interface
	callerWake               atomic.Pointer[callerWake]
	pool                     *warmPool
	guestBoots               guestBoots
	keptTurn                 chan struct{}
	keptRefusals             atomic.Int64
	keptUnsettled            map[string]time.Time
	keptWaits                map[string]bool
	keptTold                 map[types.UID]bool
	keptSettledAfter         time.Time
}

func New(ctx context.Context, rc *rest.Config, opts Options) (*Runtime, error) {
	r, err := configure(opts)
	if err != nil {
		return nil, err
	}
	c, err := clients(rc)
	if err != nil {
		return nil, err
	}
	if r.marks == nil {
		r.marks = c.marks
	}
	if err := r.start(ctx, c); err != nil {
		return nil, err
	}
	return r, nil
}

func configure(opts Options) (*Runtime, error) {
	r, err := configureProber(opts)
	if err != nil {
		return nil, err
	}
	if err := checkSupervision(opts); err != nil {
		return nil, err
	}
	r.retireProjectRulesConfigMap = opts.RetireProjectRulesConfigMap
	r.retireProjectRulesApply = opts.RetireProjectRulesApply
	return r, nil
}

func checkSupervision(opts Options) error {
	refuse := func(format string, args ...any) error { return fmt.Errorf("sandbox runtime: "+format, args...) }
	switch {
	case opts.Tokens == nil:
		return refuse("no provisioning token source")
	case opts.GitHubBundles == nil:
		return refuse("no github bundle source for the roles' gh files")
	case opts.ControllerCredential == nil:
		return refuse("no github credential function for the controller's gh files")
	case opts.GitHubDirs == nil:
		return refuse("no github directories function for the pods' gh directories")
	case opts.Store == nil:
		return refuse("no store")
	case opts.Conns == nil:
		return refuse("no connection directory")
	case opts.CacheRepositories == nil:
		return refuse("no repository set for the repository caches")
	case opts.Contracts.Daemon <= 0 || opts.Contracts.FirstFloor <= 0 || opts.Contracts.Floor < opts.Contracts.FirstFloor:
		return refuse("contracts %+v: the daemon's contract and the first floor must be positive, and the floor no lower than the first floor", opts.Contracts)
	}
	if err := opts.RepositoryCache.check(opts.Pod); err != nil {
		return refuse("%v", err)
	}
	host, ok := strings.CutPrefix(opts.StreamURL, "tcp://")
	if _, _, err := net.SplitHostPort(host); !ok || err != nil {
		return refuse("stream URL %q is not tcp://host:port, which a pod can dial", opts.StreamURL)
	}
	return nil
}

func configureProber(opts Options) (*Runtime, error) {
	provisionBound := workspace.ProvisionBound
	longestStart := opts.BootTimeout
	if keptVolume(issuePod{}, opts.Sandbox.MicroVM, false) {
		longestStart = max(longestStart, keptVolumeAttachWait)
	}
	refuse := func(format string, args ...any) (*Runtime, error) {
		return nil, fmt.Errorf("sandbox runtime: "+format, args...)
	}
	pool, poolSet := opts.Scheduling.NodeSelector[poolKey]
	switch {
	case opts.Namespace == "":
		return refuse("no namespace")
	case opts.Project == "":
		return refuse("no project")
	case opts.DispatchProject == "":
		return refuse("no Dispatch project: the project the issues of project %q are recorded under", opts.Project)
	case !strings.Contains(opts.Image, "@sha256:"):
		return refuse("image %q is not pinned by digest (…@sha256:…)", opts.Image)
	case opts.StorageClass == "":
		return refuse("no storage class for the issue volume (the cluster has no default class to fall back on)")
	case opts.Sandbox.AnyMicroVM() && (opts.Sandbox.MicroVM == nil || opts.Sandbox.MicroVM.ComputeClass == ""):
		return refuse("no compute class for the pods that run in a microVM (sandbox type %q, canary issues %v): the ComputeClass whose nodes run them",
			opts.Sandbox.Type, opts.Sandbox.CanaryIssues)
	case opts.Sandbox.AnyMicroVM() && opts.Sandbox.MicroVM.StorageClass == "":
		return refuse("no storage class for the disks of the issue pods that run in a microVM (the cluster has no default class to fall back on)")
	case opts.Sandbox.AnyMicroVM() && opts.Sandbox.MicroVM.RuntimeClass == "":
		return refuse("no runtime class for the pods that run in a microVM: the RuntimeClass they run under")
	case opts.Sandbox.AnyMicroVM() && opts.Sandbox.MicroVM.DefaultMemory <= 0:
		return refuse("no guest memory for the pods that run in a microVM: %d MiB is not a positive amount", opts.Sandbox.MicroVM.DefaultMemory)
	case opts.Sandbox.MicroVM != nil && opts.Sandbox.MicroVM.KeepVolumeLimit != nil && (*opts.Sandbox.MicroVM.KeepVolumeLimit < 0 || !opts.Sandbox.MicroVM.KeepVolume):
		return refuse("kept volume limit %d: a limit is a non-negative count of kept volumes and needs KeepVolume", *opts.Sandbox.MicroVM.KeepVolumeLimit)
	case opts.Sandbox.Virtual != nil && opts.Sandbox.Virtual.DiskSize.Sign() <= 0:
		return refuse("no disk size for the virtual workspaces' block devices: %s is not a positive quantity", opts.Sandbox.Virtual.DiskSize.String())
	case opts.IssueVolume.Sign() <= 0:
		return refuse("no issue volume size: %s is not a positive quantity", opts.IssueVolume.String())
	case opts.SessionStore.Kind == ompsessions.StoreRDSIAM:
		return refuse("rds-iam requires the Agent Substrate runtime with a peer-admitted session proxy")
	case !opts.SessionStore.InDatabase():
		return refuse("no session store that keeps sessions in a database (runtime.kubernetes.session_store): an issue pod's disk is deleted with the pod, so no session can live on it")
	case opts.CaptureSessionEvidence && (opts.SessionStore.Kind != ompsessions.StorePostgres ||
		opts.AgentSecrets == nil || opts.AgentSecrets.ExchangeAudience == ""):
		return refuse("capture_session_evidence requires the PostgreSQL session store and a broker exchange audience")
	case opts.BootTimeout <= 0 || opts.TerminationGrace <= 0 || opts.ProbeInterval <= 0 || opts.SlowCommandTimeout <= 0:
		return refuse("the boot timeout, termination grace, probe interval, and slow command timeout must be positive")
	case opts.RegistrationIntervals <= 0:
		return refuse("the registration deadline intervals %d is not positive", opts.RegistrationIntervals)
	case opts.BusyBackoff <= 0:
		return refuse("the busy backoff %s is not positive", opts.BusyBackoff)
	case opts.GitHubRefreshInterval < 0:
		return refuse("the GitHub refresh interval %s is negative", opts.GitHubRefreshInterval)
	case (opts.DispatchURL == "") != !opts.Dispatch.Broker:
		return refuse("the Dispatch URL and Dispatch.Broker are configured together (URL %q, Dispatch.Broker: %t): a launch's Dispatch credential is its role's own trade at the secrets broker",
			opts.DispatchURL, opts.Dispatch.Broker)
	case opts.Dispatch.Transition != "" && !opts.Dispatch.Broker:
		return refuse("Dispatch.Transition is given without Dispatch.Broker: it is the shared token a launch into a pod built before the broker carries, which only Dispatch.Broker hands out")
	case opts.Dispatch.Broker && (opts.AgentSecrets == nil || opts.AgentSecrets.ExchangeAudience == ""):
		return refuse("Dispatch.Broker is set but AgentSecrets names no exchange audience: under the broker a launch carries no Dispatch token and its role trades its pod's exchange identity, which no pod carries without one")
	case opts.ListenerBroker && (opts.AgentSecrets == nil || opts.AgentSecrets.ExchangeAudience == ""):
		return refuse("ListenerBroker is set but AgentSecrets names no exchange audience: with no Envoy bearer a role reaches the listener only by trading its pod's exchange identity, which no pod carries without one")
	case opts.ListenerBroker && slices.Contains(opts.LaunchSecrets, envoyTokenKey):
		return refuse("ListenerBroker is set but LaunchSecrets names %s: a daemon that holds no Envoy bearer hands no launch one", envoyTokenKey)
	case poolSet:
		return refuse("scheduling node selector sets %s=%q: Legion's pods share the cluster's general nodes, and the retired Legion pool's label would set them apart on nodes of their own",
			poolKey, pool)
	}
	if v := opts.Sandbox.Virtual; v != nil && (len(v.Issues)+len(v.Repositories) > 0 || v.MetadataDenialLabel != "") {
		label := v.MetadataDenialLabel
		if !strings.Contains(label, "/") || strings.HasPrefix(label, "legion.dev/") || len(validation.IsQualifiedName(label)) > 0 {
			return refuse("virtual workspaces require a qualified deployment metadata denial label in %s", MetadataDenialLabelVariable)
		}
	}
	if errs := validation.IsValidLabelValue(opts.Project); len(errs) > 0 {
		return refuse("project %q is not a label value: %s", opts.Project, strings.Join(errs, "; "))
	}
	for _, tool := range []struct{ name, path string }{
		{"gh", opts.Tools.GH}, {"git", opts.Tools.Git}, {"jj", opts.Tools.JJ}, {"legion", opts.Tools.Legion},
		{"agent-secrets", opts.Tools.AgentSecrets},
	} {
		if !filepath.IsAbs(tool.path) {
			return refuse("the image's %s path %q is not absolute", tool.name, tool.path)
		}
	}
	for _, pod := range []struct {
		what         string
		requirements corev1.ResourceRequirements
	}{{"the issue pod", opts.Resources.Issue}, {"the controller's pod", opts.Resources.Controller}} {
		if err := checkRequirements(pod.what, pod.requirements); err != nil {
			return refuse("%v", err)
		}
	}
	if a := opts.AgentSecrets; a != nil {
		var workloadPool string
		if opts.Sandbox.AnyMicroVM() && opts.Sandbox.MicroVM.Metadata != nil {
			workloadPool = opts.Sandbox.MicroVM.Metadata.WorkloadPool
		}
		switch {
		case a.URL == "":
			return refuse("agent secrets: no broker URL")
		case a.Audience == "":
			return refuse("agent secrets: no token audience")
		case a.TokenExpiry < 10*time.Minute || a.TokenExpiry > time.Hour:
			return refuse("agent secrets: token expiry %s is not between %s and %s (the API server's floor and the cluster's admission cap)", a.TokenExpiry, 10*time.Minute, time.Hour)
		case a.ExchangeAudience == a.Audience:
			return refuse("agent secrets: the exchange audience is the enrollment's own, %q; the cluster projects one volume per audience", a.Audience)
		case workloadPool != "" && a.Audience == workloadPool:
			return refuse("agent secrets: the enrollment's audience is the Workload Identity pool's, %q, which the metadata endpoint's token holds; the cluster projects one volume per audience", workloadPool)
		case workloadPool != "" && a.ExchangeAudience == workloadPool:
			return refuse("agent secrets: the exchange audience is the Workload Identity pool's, %q, which the metadata endpoint's token holds; the cluster projects one volume per audience", workloadPool)
		}
	}
	issueRoles := slices.Clone(claim.Roles)
	blockWork := opts.Sandbox.MicroVM != nil && opts.Sandbox.MicroVM.BlockWork != nil
	if err := CheckPod(opts.Pod, issueRoles, opts.ProviderKeys, opts.Tools, opts.LaunchSecrets, opts.ProvidersSecrets, opts.SessionStore,
		exchangeOf(opts.AgentSecrets, opts.Dispatch.Broker), blockWork); err != nil {
		return refuse("%v", err)
	}
	for _, name := range opts.ProvidersSecrets {
		if !slices.Contains(opts.LaunchSecrets, name) {
			return refuse("providers secret %s is not a launch secret (%s)", name, strings.Join(opts.LaunchSecrets, ", "))
		}
	}
	for role, files := range opts.RoleConfigFiles {
		if role != claim.RoleController && !slices.Contains(issueRoles, role) {
			return refuse("Oh My Pi overlays for %q, which is no role of an issue pod or the controller", role)
		}
		for _, file := range files {
			if !filepath.IsAbs(file) || strings.Contains(file, ":") {
				return refuse("%s's Oh My Pi overlay %q is not an absolute path PI_CONFIG_FILES can name", role, file)
			}
		}
	}
	for _, variant := range opts.ExperimentVariants {
		for _, file := range variant.ConfigFiles {
			if !filepath.IsAbs(file) || strings.Contains(file, ":") {
				return refuse("the overlay %q of experiment %s variant %s is not an absolute path PI_CONFIG_FILES can name", file, variant.Experiment, variant.Name)
			}
		}
	}
	earlierMemoryGuard := opts.MemoryGuard
	if earlierMemoryGuard != nil && !opts.IssuePodsActPercentSet {
		earlier := *earlierMemoryGuard
		earlier.ActPercent = shimwire.MemoryGuardIssueEarlierActDefault
		earlierMemoryGuard = &earlier
	}
	r := &Runtime{
		namespace: opts.Namespace, project: opts.Project, dispatchProject: opts.DispatchProject, image: opts.Image, storageClass: opts.StorageClass,
		volumeSize: opts.IssueVolume, scheduling: opts.Scheduling, sandboxConfig: opts.Sandbox, resources: opts.Resources,
		streamURL: opts.StreamURL, daemonURL: opts.DaemonURL, envoyURL: opts.EnvoyURL, dispatchURL: opts.DispatchURL,
		dispatch: opts.Dispatch, listenerBroker: opts.ListenerBroker, natsURLs: opts.NATSURLs, nativeNATSURLs: opts.NativeNATSURLs, tools: opts.Tools, agentSecrets: opts.AgentSecrets,
		pod: opts.Pod, issueRoles: issueRoles, freePlaces: opts.FreePlaces, roleApps: opts.RoleApps,
		roleConfigFiles: opts.RoleConfigFiles, experimentVariants: opts.ExperimentVariants,
		variantFiles: runtime.VariantOverlays(opts.ExperimentVariants),
		providerKeys: opts.ProviderKeys, providersSecrets: slices.Sorted(slices.Values(opts.ProvidersSecrets)), natsUser: opts.NATSUser,
		sessionStore: opts.SessionStore, captureSessionEvidence: opts.CaptureSessionEvidence,
		bootTimeout: opts.BootTimeout, keptVolumeBound: keptVolumeAttachWait, cacheStartBound: workspace.CacheStartTimeout, renames: opts.RepositoryRenames, clock: clock.Real(), helloBindBound: apiTimeout, registrationIntervals: opts.RegistrationIntervals,
		busyBackoff: opts.BusyBackoff, markRowBound: markRowAttemptBound, provisionBound: provisionBound, terminationGrace: opts.TerminationGrace, gitHubRefresh: cmp.Or(opts.GitHubRefreshInterval, gitHubRefreshInterval),
		launchBound:   launchBound(opts.BootTimeout, longestStart, provisionBound, opts.TerminationGrace, len(issueRoles)),
		probeInterval: opts.ProbeInterval, slowCommandTimeout: opts.SlowCommandTimeout, agent: opts.Agent, setup: slices.Clone(opts.Setup), plugins: opts.Plugins,
		testPostgres: opts.TestPostgres, testPostgresDisk: opts.TestPostgresDisk, leakCheck: opts.LeakCheckSetting, contracts: opts.Contracts, roundPodEnds: opts.RoundPodEnds,
		launchTakes: opts.LaunchTakes, launchTook: opts.LaunchTook, launchMarkRefused: opts.LaunchMarkRefused, tellPodFailed: opts.PodFailed,
		launchAfterTemplate: opts.LaunchAfterTemplate, launchBeforeRunning: opts.LaunchBeforeRunning,
		memoryGuard: opts.MemoryGuard, earlierMemoryGuard: earlierMemoryGuard, controllerMemoryGuard: opts.ControllerMemoryGuard, volumeTrim: opts.VolumeTrim,
		tokens: opts.Tokens, newGitHubBundles: opts.GitHubBundles, githubRepositoryCredential: opts.GitHubRepositoryCredential, controllerCredential: opts.ControllerCredential,
		gitHubDirs: opts.GitHubDirs,
		store:      opts.Store, conns: opts.Conns, launchersClosed: opts.LaunchersClosed, projectReleaseHolds: opts.ProjectReleaseHolds, now: opts.Now, log: opts.Log, marks: opts.MarkClient,
		changed: make(chan struct{}), launcherChanged: make(chan struct{}), watch: map[claim.Token]runtime.Locator{}, podTurns: map[string]chan struct{}{}, stranded: map[string]string{},
		intendedEnds: map[string]intendedEnd{}, endReadings: map[string]endReading{},
		taken: map[string]sandboxTaken{}, sessions: map[claim.Token]launchedSession{}, dispatchTokenClaims: map[claim.Token]string{},
		dispatchTokenUnread: map[claim.Token]string{},
		slotFences:          map[slotKey]*slotFence{},
		cacheConfig:         opts.RepositoryCache, cacheRepositories: opts.CacheRepositories, paused: opts.Paused, gitBaseURL: opts.GitBaseURL, gitCA: slices.Clone(opts.GitCA),
		originTips: opts.OriginTips,
		cacheDial:  (&net.Dialer{}).DialContext, occupiedCaches: map[string]bool{}, cacheBearers: map[string]string{},
		pool:     newWarmPool(),
		keptTurn: make(chan struct{}, 1),
	}
	if len(r.agent) == 0 {
		r.agent = []string{defaultAgent}
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	r.launchers = newLaunchers(opts.LeakCheckSetting, opts.LeakCheck, opts.KeptPodStart, opts.MemoryGuardKilled,
		opts.ControllerMemoryGuardKilled, opts.VolumeReported, opts.AgentRuns, r.log)
	r.launchers.Reported = r.launcherReported
	r.Agents = r.launchers.Agents()
	r.podShapes = podShapes(r)
	return r, nil
}

func checkRequirements(what string, requirements corev1.ResourceRequirements) error {
	for _, list := range []struct {
		name string
		list corev1.ResourceList
	}{{"requests", requirements.Requests}, {"limits", requirements.Limits}} {
		for _, name := range slices.Sorted(maps.Keys(list.list)) {
			if name != corev1.ResourceCPU && name != corev1.ResourceMemory && name != corev1.ResourceEphemeralStorage {
				return fmt.Errorf("resources: %s names %s in its %s; a reservation is cpu, memory and ephemeral-storage alone", what, name, list.name)
			}
		}
	}
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		request, limit := requirements.Requests[name], requirements.Limits[name]
		switch {
		case request.Sign() <= 0 || limit.Sign() <= 0:
			return fmt.Errorf("resources: %s reserves no %s (request %s, limit %s); a reservation is a positive request under a positive limit", what, name, request.String(), limit.String())
		case request.Cmp(limit) > 0:
			return fmt.Errorf("resources: %s requests %s %s past its limit %s; the request may not exceed the limit", what, name, request.String(), limit.String())
		}
	}
	request, limit := requirements.Requests[corev1.ResourceEphemeralStorage], requirements.Limits[corev1.ResourceEphemeralStorage]
	switch {
	case request.Sign() <= 0 || limit.Sign() <= 0:
		return fmt.Errorf("resources: %s bounds no ephemeral-storage (request %s, limit %s); the bound is a positive request under a positive limit", what, request.String(), limit.String())
	case request.Cmp(limit) > 0:
		return fmt.Errorf("resources: %s requests ephemeral-storage %s past its limit %s; the request may not exceed the limit", what, request.String(), limit.String())
	}
	return nil
}

func (r *Runtime) start(ctx context.Context, c runtimeClients) error {
	r.keptSettledAfter = r.clock.Now().Add(keptCreateSettles)
	if err := r.startInformers(ctx, c); err != nil {
		return err
	}
	r.logUnprobedPods()
	go r.refreshGitHubCredentialsEvery(ctx, r.clock.NewTimer(r.gitHubRefresh), r.gitHubRefresh)
	go r.keepWarmPoolEvery(ctx, warmPoolInterval)
	return nil
}

func (r *Runtime) startInformers(ctx context.Context, c runtimeClients) error {
	r.dyn, r.kube, r.lifetime = patientDynamic{c.requests.dyn, r}, patientKube{c.requests.kube, r}, ctx
	r.launchers.memoryKills.ctx, r.launchers.memoryKills.clock = ctx, r.clock
	sandboxes := c.informers.dyn.Resource(sandboxGVR).Namespace(r.namespace)
	pods := c.informers.kube.CoreV1().Pods(r.namespace)
	services := c.informers.kube.CoreV1().Services(r.namespace)
	r.sandboxFeed.resource, r.podFeed.resource, r.serviceFeed.resource = "Sandbox", "pod", "Service"
	project := labelProject + "=" + r.project
	failed := make(chan struct{}, 1)
	r.sandboxes = r.informer(&r.sandboxFeed, failed, c.informers.dyn, &unstructured.Unstructured{}, project, poolIssueIndexers(),
		func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) {
			return sandboxes.List(ctx, o)
		},
		func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			return sandboxes.Watch(ctx, o)
		})
	r.pods = r.informer(&r.podFeed, failed, c.informers.kube, &corev1.Pod{}, project, nil,
		func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) { return pods.List(ctx, o) },
		func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) { return pods.Watch(ctx, o) })
	r.services = r.informer(&r.serviceFeed, failed, c.informers.kube, &corev1.Service{}, "", nil,
		func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) {
			return services.List(ctx, o)
		},
		func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			return services.Watch(ctx, o)
		})
	for _, informer := range []cache.SharedIndexInformer{r.sandboxes, r.pods, r.services} {
		if _, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(obj any) { r.notify(obj, false) },
			UpdateFunc: func(_, obj any) { r.notify(obj, false) },
			DeleteFunc: func(obj any) { r.notify(obj, true) },
		}); err != nil {
			return fmt.Errorf("sandbox runtime: %w", err)
		}
	}
	if err := r.watchCallerChanges(); err != nil {
		return fmt.Errorf("sandbox runtime: %w", err)
	}
	running, stop := context.WithCancel(ctx)
	go r.sandboxes.RunWithContext(running)
	go r.pods.RunWithContext(running)
	go r.services.RunWithContext(running)
	sandboxesSynced := r.sandboxes.HasSyncedChecker().Done()
	podsSynced := r.pods.HasSyncedChecker().Done()
	servicesSynced := r.services.HasSyncedChecker().Done()
	for sandboxesSynced != nil || podsSynced != nil || servicesSynced != nil {
		select {
		case <-sandboxesSynced:
			sandboxesSynced = nil
		case <-podsSynced:
			podsSynced = nil
		case <-servicesSynced:
			servicesSynced = nil
		case <-ctx.Done():
			stop()
			return fmt.Errorf("sandbox runtime: the informers did not sync: %w", ctx.Err())
		case <-failed:
			if !r.synced() {
				if err := errors.Join(r.sandboxFeed.check(), r.podFeed.check(), r.serviceFeed.check()); err != nil {
					stop()
					return fmt.Errorf("sandbox runtime: listing the namespace %s's Sandboxes, pods and Services failed before the stores synced: %w",
						r.namespace, err)
				}
			}
		}
	}
	context.AfterFunc(ctx, stop)
	return nil
}

func (r *Runtime) informer(f *feed, failed chan<- struct{}, client any, example k8sruntime.Object, selector string,
	indexers cache.Indexers, list cache.ListWithContextFunc, watchFn cache.WatchFuncWithContext,
) cache.SharedIndexInformer {
	selected := func(o metav1.ListOptions) metav1.ListOptions {
		o.LabelSelector = selector
		return o
	}
	record := func(err error) {
		f.record(err, r.now())
		if err != nil {
			select {
			case failed <- struct{}{}:
			default:
			}
		}
	}
	lw := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) {
			object, err := list(ctx, selected(o))
			record(err)
			return object, err
		},
		WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			w, err := watchFn(ctx, selected(o))
			record(err)
			return w, err
		},
	}
	return cache.NewSharedIndexInformerWithOptions(cache.ToListWatcherWithWatchListSemantics(lw, client), example,
		cache.SharedIndexInformerOptions{Indexers: indexers})
}

type feed struct {
	resource string
	mu       sync.Mutex
	failed   error
	since    time.Time
}

func (f *feed) record(err error, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		f.failed = nil
		return
	}
	if f.failed == nil {
		f.since = now
	}
	f.failed = err
}

func (f *feed) check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed == nil {
		return nil
	}
	return fmt.Errorf("the %s store may be stale: its list or watch has failed since %s: %w",
		f.resource, f.since.UTC().Format(time.RFC3339), f.failed)
}

func call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, apiTimeout)
}

func (r *Runtime) synced() bool {
	return r.sandboxes.HasSynced() && r.pods.HasSynced() && r.services.HasSynced()
}

func (r *Runtime) notify(obj any, gone bool) {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	var name string
	var pod *corev1.Pod
	var event *unstructured.Unstructured
	switch o := obj.(type) {
	case *corev1.Pod:
		name, pod = o.Name, o
	case *corev1.Service:
		name = o.Name
	case *unstructured.Unstructured:
		name, event = o.GetName(), o
	default:
		return
	}
	if pod != nil && (gone || pod.DeletionTimestamp != nil) {
		r.guestBoots.forget(pod.UID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if event != nil {
		r.dropCaughtUp(name)
	}
	close(r.changed)
	r.changed = make(chan struct{})
	if pod != nil {
		r.captureEndReading(pod, gone)
	}
	if r.observer == nil {
		return
	}
	for token, loc := range r.watch {
		if loc.Sandbox.Name == name {
			r.observer.mark(token)
		}
	}
}

func (r *Runtime) await(ctx context.Context, budget time.Duration, what string, done func(context.Context) (bool, error)) error {
	return r.awaitChange(ctx, budget, what, false, done)
}

func (r *Runtime) awaitChange(ctx context.Context, budget time.Duration, what string, launcherReports bool, done func(context.Context) (bool, error)) error {
	bounded, cancel := r.clock.WithTimeout(ctx, budget)
	defer cancel()
	for {
		r.mu.Lock()
		changed := r.changed
		var launcherChanged <-chan struct{}
		if launcherReports {
			launcherChanged = r.launcherChanged
		}
		r.mu.Unlock()
		began := r.clock.Now()
		ok, err := done(bounded)
		if err != nil || ok {
			return err
		}
		recheck, stop := r.clock.WithDeadline(context.WithoutCancel(ctx), began.Add(recheckInterval))
		ended := false
		select {
		case <-bounded.Done():
			ended = true
		case <-changed:
		case <-launcherChanged:
		case <-recheck.Done():
		}
		stop()
		if ended {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("timed out after %s waiting for %s", budget, what)
		}
	}
}

func (r *Runtime) storedObject(name string) (*unstructured.Unstructured, error) {
	obj, ok, err := r.sandboxes.GetStore().GetByKey(r.namespace + "/" + name)
	if err != nil || !ok {
		return nil, err
	}
	return obj.(*unstructured.Unstructured), nil
}

func (r *Runtime) storedSandbox(name string) (*sandbox, error) {
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return nil, err
	}
	return decodeSandbox(u)
}

func (r *Runtime) storedPod(name string) *corev1.Pod {
	obj, ok, err := r.pods.GetStore().GetByKey(r.namespace + "/" + name)
	if err != nil || !ok {
		return nil
	}
	return obj.(*corev1.Pod)
}

func ownedBy(p *corev1.Pod, uid types.UID) bool {
	if p == nil {
		return false
	}
	owner := metav1.GetControllerOf(p)
	return owner != nil && owner.UID == uid
}

func terminal(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

func imageDrift(p *corev1.Pod, image string) (string, bool) {
	if p == nil {
		return "", false
	}
	return imageOtherThan(&p.Spec, image)
}

type workerImageMismatch struct {
	container, image, expected string
}

func (m *workerImageMismatch) subject(pod string) string {
	if m.container != "" {
		return pod + " container " + m.container
	}
	return pod
}

func (r *Runtime) workerImageDrift(p *corev1.Pod) *workerImageMismatch {
	if p != nil && p.Labels[labelIssue] != "" && hasIssueBlockWork(&p.Spec) {
		return blockWorkImageOtherThan(&p.Spec, r.blockWorkForLabel(p.Labels[labelIssue]).workerImage(r.image))
	}
	if image, drifted := imageDrift(p, r.image); drifted {
		return &workerImageMismatch{image: image, expected: r.image}
	}
	return nil
}

func (r *Runtime) configuredImageDrift(p *corev1.Pod) *workerImageMismatch {
	if mismatch := r.workerImageDrift(p); mismatch != nil {
		return mismatch
	}
	if p == nil || !hasIssueBlockWork(&p.Spec) {
		return nil
	}
	cfg := r.blockWorkForLabel(p.Labels[labelIssue])
	if cfg != nil {
		for _, c := range p.Spec.InitContainers {
			if (c.Name == workDiskMounter || c.Name == workDiskFill) && c.Image != cfg.Image {
				return &workerImageMismatch{container: c.Name, image: c.Image, expected: cfg.Image}
			}
		}
	}
	return nil
}

func imageOtherThan(spec *corev1.PodSpec, image string) (string, bool) {
	for _, containers := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for _, c := range containers {
			if c.Image != image {
				return c.Image, true
			}
		}
	}
	return "", false
}

const defaultServiceAccount = "default"

func serviceAccountOr(name string) string {
	return cmp.Or(name, defaultServiceAccount)
}

func accountDrift(p *corev1.Pod, account string) (string, bool) {
	if p == nil {
		return "", false
	}
	runs := serviceAccountOr(p.Spec.ServiceAccountName)
	return runs, runs != serviceAccountOr(account)
}

func decodeSandbox(u *unstructured.Unstructured) (*sandbox, error) {
	var s sandbox
	if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &s); err != nil {
		return nil, fmt.Errorf("decode sandbox %s: %w", u.GetName(), err)
	}
	return &s, nil
}

func encodeSandbox(s sandbox) (*unstructured.Unstructured, error) {
	object, err := k8sruntime.DefaultUnstructuredConverter.ToUnstructured(&s)
	if err != nil {
		return nil, fmt.Errorf("encode sandbox %s: %w", s.Name, err)
	}
	return &unstructured.Unstructured{Object: object}, nil
}

func (r *Runtime) sandboxClient() dynamic.ResourceInterface {
	return r.dyn.Resource(sandboxGVR).Namespace(r.namespace)
}

func (r *Runtime) locatorFor(token claim.Token, role claim.Role, uid types.UID, generation uint64) runtime.Locator {
	podUID := string(uid)
	return runtime.Locator{
		Runtime:     runtime.RuntimeSandbox,
		Claim:       token,
		Incarnation: runtime.SandboxIncarnation(podUID, generation),
		Sandbox: &runtime.SandboxLocator{
			Namespace: r.namespace, Name: r.sandboxOf(token), PodUID: podUID, Container: podContainer(role), Generation: generation,
		},
	}
}

func launcherOf(slot claim.Agent) claim.Role { return claim.Role(slot) }

func slotOf(role claim.Role) claim.Agent { return claim.Agent(role) }

func podContainer(role claim.Role) string {
	if role == claim.RoleController {
		return runtime.ControllerPodContainer
	}
	return runtime.IssuePodContainer
}

func (r *Runtime) checkLocator(loc runtime.Locator) error {
	if err := r.checkOwnLocator(loc); err != nil {
		return err
	}
	if loc.Sandbox.Name != r.sandboxOf(loc.Claim) {
		return fmt.Errorf("sandbox runtime: locator %s names sandbox %s, not the claim's %s", loc.Claim, loc.Sandbox.Name, r.sandboxOf(loc.Claim))
	}
	return nil
}

// checkOwnLocator takes a pod of any name in this runtime's namespace: the pod of an earlier run can
// have another name than the claim's pod of today, as after the issue's adopted warm pod is gone. What
// becomes of its process is told by the pod's UID, not by the name.
func (r *Runtime) checkOwnLocator(loc runtime.Locator) error {
	if err := loc.Validate(); err != nil {
		return err
	}
	switch {
	case loc.Runtime != runtime.RuntimeSandbox:
		return fmt.Errorf("sandbox runtime: locator %s is a %s locator", loc.Claim, loc.Runtime)
	case loc.Sandbox.Namespace != r.namespace:
		return fmt.Errorf("sandbox runtime: locator %s is in namespace %s, not %s", loc.Claim, loc.Sandbox.Namespace, r.namespace)
	}
	return nil
}

func (r *Runtime) ProvisionsWorkspaces() bool { return true }

func (r *Runtime) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkOwnLocator(loc); err != nil {
		return err
	}
	s, err := r.storedSandbox(loc.Sandbox.Name)
	if err != nil {
		return fmt.Errorf("suspend %s: %w", loc.Claim, err)
	}
	if s == nil {
		r.forgetIf(loc)
		return nil
	}
	pod := r.storedPod(loc.Sandbox.Name)
	if !ownedBy(pod, s.UID) || string(pod.UID) != loc.Sandbox.PodUID || terminal(pod) || endAskedFor(s, loc) {
		r.forgetIf(loc)
		return nil
	}
	state, connected := r.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	if connected && (state.Child == nil || state.Child.Generation != loc.Sandbox.Generation) {
		r.forgetIf(loc)
		return nil
	}
	if !connected {
		if beforeLaunchers(pod) {
			r.log.Info("sandbox runtime: suspend sends no stop: the pod is in or failed in an init container, so no launcher of it is connected",
				"claim", loc.Claim, "sandbox", loc.Sandbox.Name, "pod", loc.Sandbox.PodUID, "generation", loc.Sandbox.Generation)
			r.forgetIf(loc)
			return nil
		}
		if moved, ok := r.movedStream(pod, loc.Sandbox.Container); ok {
			return fmt.Errorf("suspend %s: its launcher is not connected and dials a stream this daemon has moved from (%s), so no stop can reach its process, which may still run", loc.Claim, moved)
		}
	}
	stopping, cancel := context.WithTimeout(ctx, r.bootTimeout+r.terminationGrace)
	defer cancel()
	ended := func(context.Context) bool {
		if r.podEnded(loc.Sandbox.Name, loc.Sandbox.PodUID) {
			return true
		}
		s, err := r.storedSandbox(loc.Sandbox.Name)
		return err == nil && s != nil && endAskedFor(s, loc)
	}
	if err := r.stopUnlessEnded(stopping, stopping, loc.Claim, loc.Sandbox.PodUID, r.stopFrame(loc.Sandbox.Generation), ended); err != nil {
		return fmt.Errorf("suspend %s: %w", loc.Claim, err)
	}
	r.forgetIf(loc)
	return nil
}

func (r *Runtime) podEnded(name, uid string) bool {
	pod := r.storedPod(name)
	return pod == nil || string(pod.UID) != uid || terminal(pod)
}

func (r *Runtime) stopUnlessEnded(awaiting, stopping context.Context, token claim.Token, podUID string, stop shimwire.LauncherStop,
	ended func(context.Context) bool,
) error {
	awaiting, endAwait := context.WithCancel(awaiting)
	defer endAwait()
	stopping, cancel := context.WithCancel(stopping)
	defer cancel()
	var seen atomic.Bool
	go func() {
		look := func(ctx context.Context) (bool, error) { return ended(ctx), nil }
		if r.awaitChange(stopping, r.bootTimeout+r.terminationGrace, "the end of pod "+podUID, false, look) == nil {
			seen.Store(true)
			endAwait()
			cancel()
		}
	}()
	if err := r.launchers.StopAwaiting(awaiting, stopping, token, podUID, stop); err != nil && !seen.Load() {
		return err
	}
	return nil
}

func (r *Runtime) TaskScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64) (bool, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, err
	}
	if loc.Sandbox.Generation != generation {
		return false, fmt.Errorf("task %s: a different sandbox generation was recorded", loc.Claim)
	}
	state, connected := r.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	if connected {
		return state.LastExit != nil && state.LastExit.Generation == generation && state.LastExit.ScopeEnded, nil
	}
	return r.podScopeEnd(ctx, loc)
}

func (r *Runtime) podScopeEnd(ctx context.Context, loc runtime.Locator) (bool, error) {
	pod, err := r.recordedPod(ctx, loc)
	if errors.Is(err, runtime.ErrPodGone) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("task %s: cannot read the recorded pod %s: %w", loc.Claim, loc.Sandbox.PodUID, err)
	}
	ended, _ := taskScopeEndedInPod(pod, loc.Sandbox.Container, time.Time{})
	return ended, nil
}

func taskScopeEndedInPod(pod *corev1.Pod, container string, launchKnownAt time.Time) (ended, restarted bool) {
	if pod == nil {
		return true, false
	}
	if pod.UID == "" {
		return false, false
	}
	if terminal(pod) {
		if len(pod.Status.ContainerStatuses) == 0 {
			return pod.Spec.NodeName == "", false
		}
		if container != "" {
			ended := taskContainerTermination(pod, container)
			return ended != nil && (launchKnownAt.IsZero() || ended.FinishedAt.Time.After(launchKnownAt)), false
		}
		for _, role := range pod.Spec.Containers {
			if taskContainerTermination(pod, role.Name) == nil {
				return false, false
			}
		}
		return len(pod.Spec.Containers) != 0, false
	}
	if launchKnownAt.IsZero() || !privatePodPID(pod) {
		return false, false
	}
	status := containerStatus(pod, container)
	if status == nil {
		return false, false
	}
	if running := status.State.Running; running != nil {
		restarted := status.RestartCount > 0 && running.StartedAt.Time.After(launchKnownAt)
		return restarted, restarted
	}
	termination := status.State.Terminated
	return termination != nil && termination.FinishedAt.Time.After(launchKnownAt), false
}

func taskContainerTermination(pod *corev1.Pod, container string) *corev1.ContainerStateTerminated {
	status := containerStatus(pod, container)
	if status == nil || status.State.Running != nil {
		return nil
	}
	return status.State.Terminated
}

func privatePodPID(pod *corev1.Pod) bool {
	return !pod.Spec.HostPID && (pod.Spec.ShareProcessNamespace == nil || !*pod.Spec.ShareProcessNamespace)
}

// recordedPod reads the pod of the locator from the cluster itself. ErrPodGone says that the cluster no
// longer knows that pod, and with it every process in it has ended. A person who takes a pod off by
// force while its node is cut off breaks that, and nothing here can see it.
func (r *Runtime) recordedPod(ctx context.Context, loc runtime.Locator) (*corev1.Pod, error) {
	pod, err := r.apiPod(ctx, loc.Sandbox.Name)
	if err != nil {
		return nil, err
	}
	if pod != nil && pod.UID == "" {
		return nil, fmt.Errorf("the answer for the pod %s has no UID, so it is not the cluster's", loc.Sandbox.Name)
	}
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		return nil, runtime.ErrPodGone
	}
	return pod, nil
}

func (r *Runtime) NativeIssuePod(ctx context.Context, issue string) (string, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return "", err
	}
	pod, err := r.apiPod(ctx, name)
	if err != nil || pod == nil {
		return "", err
	}
	return string(pod.UID), nil
}

// NativeTaskScopeEnd reads the current Pod and the authenticated launcher for an exact task launch.
// The roles container runs the launcher as PID 1. A container restart ends its old scope
// when the Pod leaves ShareProcessNamespace and HostPID disabled.
func (r *Runtime) NativeTaskScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64, launchRecordedAt *time.Time) (bool, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, err
	}
	if loc.Sandbox.Generation != generation || loc.Sandbox.Container != runtime.IssuePodContainer {
		return false, fmt.Errorf("native task %s: the locator does not name the requested issue process generation", loc.Claim)
	}
	pod, err := r.recordedPod(ctx, loc)
	if err != nil {
		return false, err
	}
	var launchedAt time.Time
	if launchRecordedAt != nil {
		launchedAt = *launchRecordedAt
	}
	running, _, _ := r.launchers.PreparedTaskStart(loc.Claim, loc.Sandbox.PodUID, generation, nil)
	if running {
		return false, nil
	}
	ended, restarted := taskScopeEndedInPod(pod, loc.Sandbox.Container, launchedAt)
	if ended && !restarted {
		return true, nil
	}
	return r.launchers.NativeScopeEnded(loc.Claim, loc.Sandbox.PodUID, generation, restarted), nil
}

func (r *Runtime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	ended, err := r.TaskScopeEnd(ctx, loc, generation)
	if err != nil {
		return err
	}
	if ended {
		r.forgetIf(loc)
		return nil
	}
	stopping, cancel := context.WithTimeout(ctx, r.bootTimeout+r.terminationGrace)
	defer cancel()
	command := r.stopFrame(generation)
	command.ID = rand.Text()
	command.ProveScope = true
	proven := func(ctx context.Context) bool {
		if !r.podEnded(loc.Sandbox.Name, loc.Sandbox.PodUID) {
			return false
		}
		ended, err := r.podScopeEnd(ctx, loc)
		return err == nil && ended
	}
	if err := r.stopUnlessEnded(stopping, stopping, loc.Claim, loc.Sandbox.PodUID, command, proven); err != nil {
		return err
	}
	r.forgetIf(loc)
	return nil
}

func (r *Runtime) stopFrame(generation uint64) shimwire.LauncherStop {
	return shimwire.LauncherStop{
		ID: "stop-" + strconv.FormatUint(generation, 10), Generation: generation,
		GraceMs: int(math.Ceil(r.terminationGrace.Seconds() * 1000)),
	}
}

const daemonSuspendedAct = "the daemon suspended the pod's sandbox"

const daemonDeletedAct = "the daemon deleted the pod's sandbox"

func (r *Runtime) suspend(ctx context.Context, s *sandbox) (*sandbox, error) {
	r.meanToEndPodOf(ctx, s, daemonSuspendedAct)
	return r.sendSuspended(ctx, s)
}

var suspendedMode = jsonPatchOp{Op: "add", Path: "/spec/operatingMode", Value: modeSuspended}

func (r *Runtime) sendSuspended(ctx context.Context, s *sandbox) (*sandbox, error) {
	return r.patch(ctx, s, suspendedMode)
}

func (r *Runtime) releaseHolds(act string) error {
	if r.projectReleaseHolds == nil || !r.projectReleaseHolds() {
		return nil
	}
	return fmt.Errorf("sandbox runtime: %s: %w", act, runtime.ErrProjectReleased)
}

func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("sandbox runtime: release: %w", err)
	}
	if err := r.guardControllerVolumeReap(ctx, k.Claim); err != nil {
		return err
	}
	if k.Locator != nil {
		if err := r.Stop(ctx, *k.Locator); err != nil {
			state, connected := r.launchers.State(k.Claim, k.Locator.Sandbox.PodUID)
			if !connected || !exitedGeneration(state, k.Locator.Sandbox.Generation) {
				return err
			}
			r.log.Warn("sandbox runtime: released a claim whose process has exited, though its launcher cannot tell that nothing of it still runs; the launcher starts no other generation of the role until it can, and the pod's end ends what is left",
				"claim", k.Claim, "sandbox", k.Locator.Sandbox.Name, "pod", k.Locator.Sandbox.PodUID, "generation", k.Locator.Sandbox.Generation, "error", err)
		}
	}
	r.forget(k.Claim)
	return r.releaseControllerSandbox(ctx, k.Claim)
}

func exitedGeneration(state shimwire.LauncherState, generation uint64) bool {
	return state.LastExit != nil && state.LastExit.Generation == generation
}

func (r *Runtime) ReleaseProjectController(ctx context.Context, token claim.Token) error {
	r.forget(token)
	name := SandboxName(token)
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	defer release()
	u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil
	}
	if err != nil {
		return fmt.Errorf("release %s: read its Sandbox: %w", token, err)
	}
	if u.GetLabels()[labelProject] != r.project || u.GetDeletionTimestamp() != nil {
		return nil
	}
	kind, err := podKindOf(u.GetLabels())
	if _, controller := kind.(controllerPod); err != nil || !controller {
		return nil
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	if err := r.deleteFencedOrRefuse(ctx, s, "sandbox runtime: deleted a released claim's sandbox", "claim", token); err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	return nil
}

func (r *Runtime) releaseControllerSandbox(ctx context.Context, token claim.Token) error {
	s, err := r.controllerSandbox(ctx, token)
	if err != nil {
		return err
	}
	if s == nil {
		return nil
	}
	release, err := r.lockPod(ctx, s.Name)
	if err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	defer release()
	if err := r.deleteFenced(ctx, s, "sandbox runtime: deleted a released claim's sandbox", "claim", token); err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	return nil
}

func (r *Runtime) guardControllerVolumeReap(ctx context.Context, token claim.Token) error {
	s, err := r.controllerSandbox(ctx, token)
	if err != nil || s == nil {
		return err
	}
	if err := r.guardSessionVolumeReap(ctx, s); err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	return nil
}

func (r *Runtime) controllerSandbox(ctx context.Context, token claim.Token) (*sandbox, error) {
	name := SandboxName(token)
	s, err := r.storedSandbox(name)
	if err != nil {
		return nil, fmt.Errorf("release %s: %w", token, err)
	}
	if s == nil || s.Labels[labelProject] != r.project {
		return nil, nil
	}
	kind, err := podKindOf(s.Labels)
	if _, controller := kind.(controllerPod); err != nil || !controller {
		return nil, nil
	}
	return s, nil
}

func (r *Runtime) ReadUnpushed(ctx context.Context, read runtime.UnpushedRead, token claim.Token) (runtime.UnpushedWork, error) {
	if _, agent, ok := token.Cut(); ok && agent == claim.Agent(claim.RoleReviewer) {
		return runtime.UnpushedWork{}, fmt.Errorf("read %s's workspace for unpushed work: a reviewer an earlier own-clone deployment started may still work in its private clone of the issue, not the issue workspace", read.Issue)
	}
	conn, held, err := r.runningClaimConn(ctx, read.Issue, token)
	if err != nil {
		return runtime.UnpushedWork{}, err
	}
	if held.Role == claim.RoleReviewer {
		return runtime.UnpushedWork{}, fmt.Errorf("read %s's workspace for unpushed work: a reviewer an earlier own-clone deployment started may still work in its private clone of the issue, not the issue workspace", read.Issue)
	}
	work, err := retryMergedHeadWidth(r, &requestHeads{sent: read.MergedHeads, mayRetry: true}, readUnpushedFrames,
		[]any{"issue", read.Issue, "claim", token, "pod", held.Locator.Sandbox.PodUID},
		func(sent []string) (runtime.UnpushedWork, error) {
			read.MergedHeads = sent
			return conn.ReadUnpushed(ctx, read, runtime.UnpushedReadTimeout)
		})
	if err != nil {
		return runtime.UnpushedWork{}, fmt.Errorf("read %s's workspace for unpushed work over %s: %w", read.Issue, token, err)
	}
	return work, nil
}

var _ runtime.WorkspaceWorkReader = (*Runtime)(nil)

func (r *Runtime) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := firstWorkspaceRead(mergedHeads, func(heads *requestHeads) (runtime.WorkspaceWork, error) {
		return r.claimWorkspaceWork(ctx, issue, token, heads)
	})
	if err != nil {
		return work, err
	}
	return r.leaveOutOriginHeld(ctx, issue, mergedHeads, work, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.claimWorkspaceWork(ctx, issue, token, &requestHeads{sent: heads})
	}), nil
}

func (r *Runtime) claimWorkspaceWork(ctx context.Context, issue string, token claim.Token, heads *requestHeads) (runtime.WorkspaceWork, error) {
	conn, held, err := r.runningClaimConn(ctx, issue, token)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	pod := held.Locator.Sandbox.PodUID
	work, err := r.shimWorkspaceWork(ctx, issue, pod, token, conn, heads)
	switch {
	case errors.Is(err, runtime.ErrWorkspaceSideHeadsNotRead):
		work, fallbackErr := r.podLauncherRead(ctx, issue, pod, heads)
		if errors.Is(fallbackErr, runtime.ErrNoWorkspaceReader) {
			return work, fmt.Errorf("read %s's workspace in pod %s: the shim did not count side heads and the launcher cannot read them: %w", issue, pod, runtime.ErrWorkspaceSideHeadsNotRead)
		}
		return work, fallbackErr
	case errors.Is(err, runtime.ErrShimCannotReadWorkspace):
		return r.podWorkspaceWork(ctx, issue, pod, token, heads, []string{shimCannotRead(token, err)})
	case err != nil && refusedSideHeadWidth(err.Error()):
		work, fallbackErr := r.podLauncherRead(ctx, issue, pod, heads)
		if fallbackErr != nil {
			return work, fmt.Errorf("read %s's workspace over %s: %v; the all-head read through the pod's launcher: %w", issue, token, err, fallbackErr)
		}
		return work, nil
	case err != nil:
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace over %s: %w", issue, token, err)
	}
	if held.Role != claim.RoleReviewer || work.HoldsWork() || (r.contracts.Daemon > 0 && held.PluginContract == r.contracts.Daemon) {
		return work, nil
	}
	return r.podWorkspaceWork(ctx, issue, pod, token, heads, nil)
}

func (r *Runtime) shimWorkspaceWork(ctx context.Context, issue, pod string, token claim.Token, conn runtime.Conn, heads *requestHeads) (runtime.WorkspaceWork, error) {
	budget := runtime.WorkspaceReadBudget(ctx, r.slowCommandTimeout)
	work, err := retryMergedHeadWidth(r, heads, workspaceWorkFrames, []any{"issue", issue, "claim", token, "pod", pod},
		func(sent []string) (runtime.WorkspaceWork, error) {
			return conn.WorkspaceWork(ctx, issue, budget, sent)
		})
	work.PodUID = pod
	return work, err
}

func (r *Runtime) podWorkspaceWork(ctx context.Context, issue, pod string, asked claim.Token, heads *requestHeads, shims []string) (runtime.WorkspaceWork, error) {
	none := runtime.WorkspaceWork{PodUID: pod}
	session, silent := r.launchers.podLaunchers(issue, pod)
	if session != nil {
		return r.launcherRead(ctx, issue, pod, session, false, heads)
	}
	var unasked []claim.Token
	if len(shims) == 0 {
		claims, err := r.store.IssueClaims(ctx, r.project, issue)
		if err != nil {
			return none, fmt.Errorf("read %s's workspace in pod %s: %w", issue, pod, err)
		}
		var conns []podRoleConn
		conns, unasked = r.podRoleConns(claims, issue, pod, asked)
		for _, other := range conns {
			work, err := r.shimWorkspaceWork(ctx, issue, pod, other.token, other.conn, heads)
			if errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
				shims = append(shims, shimCannotRead(other.token, err))
				break
			}
			if err != nil {
				return none, fmt.Errorf("read %s's workspace over %s in pod %s: %w", issue, other.token, pod, err)
			}
			return work, nil
		}
	}
	return none, noLauncherRead(issue, pod, silent, shims, unasked)
}

func shimCannotRead(token claim.Token, err error) string {
	return fmt.Sprintf("the shim of %s sent the read on to Oh My Pi, which refused it: %q", token, runtime.RefusalReason(err))
}

type podRoleConn struct {
	token claim.Token
	conn  runtime.Conn
}

func (r *Runtime) podRoleConns(claims []supervise.Claim, issue, pod string, except claim.Token) (conns []podRoleConn, unasked []claim.Token) {
	for _, c := range claims {
		if c.Project != r.project || c.Issue != issue || c.Token == except || c.Role == claim.RoleReviewer ||
			c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != pod {
			continue
		}
		conn, err := r.runningProcessConn(*c.Locator)
		if err != nil {
			unasked = append(unasked, c.Token)
			continue
		}
		conns = append(conns, podRoleConn{token: c.Token, conn: conn})
	}
	slices.SortFunc(conns, func(a, b podRoleConn) int { return strings.Compare(string(a.token), string(b.token)) })
	slices.Sort(unasked)
	return conns, unasked
}

func (r *Runtime) runningClaimConn(ctx context.Context, issue string, token claim.Token) (runtime.Conn, supervise.Claim, error) {
	stored, found, err := r.store.ReadClaim(ctx, token)
	if err != nil {
		return nil, supervise.Claim{}, fmt.Errorf("read %s's workspace: %w", issue, err)
	}
	if !found || stored.Locator == nil {
		return nil, supervise.Claim{}, fmt.Errorf("read %s's workspace: %s holds no role process to read it", issue, token)
	}
	conn, err := r.runningProcessConn(*stored.Locator)
	if err != nil {
		return nil, supervise.Claim{}, fmt.Errorf("read %s's workspace: %w", issue, err)
	}
	return conn, stored, nil
}

func (r *Runtime) runningProcessConn(loc runtime.Locator) (runtime.Conn, error) {
	if err := r.checkLocator(loc); err != nil {
		return nil, err
	}
	view, err := r.view(loc.Sandbox.Name)
	if err != nil {
		return nil, err
	}
	if view.pod == nil || string(view.pod.UID) != loc.Sandbox.PodUID || terminal(view.pod) {
		return nil, fmt.Errorf("%s's recorded role process %s is not in its running issue pod", loc.Claim, loc.Incarnation)
	}
	conn, ok := r.conns.Conn(loc.Claim)
	if !ok {
		return nil, fmt.Errorf("%s has no connection to ask over", loc.Claim)
	}
	return conn, nil
}

func (r *Runtime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	var errs []error
	controllers := map[string]bool{}
	located := make([]runtime.Locator, 0, len(known))
	for _, k := range known {
		if k.Claim.IsController() {
			controllers[SandboxName(k.Claim)] = true
		}
		if err := k.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("reconcile orphans: %w", err))
			continue
		}
		if k.Locator == nil {
			continue
		}
		if err := r.checkLocator(*k.Locator); err != nil {
			errs = append(errs, fmt.Errorf("reconcile orphans: %w", err))
			continue
		}
		located = append(located, *k.Locator)
	}
	r.adopt(located, len(errs) == 0)
	var retirementCandidates []*unstructured.Unstructured
	for _, obj := range r.sandboxes.GetStore().List() {
		u := obj.(*unstructured.Unstructured)
		if u.GetLabels()[labelProbe] != "" || u.GetLabels()[labelCache] != "" || u.GetDeletionTimestamp() != nil {
			continue
		}
		// A warm pod no issue has adopted is the pool's to keep or delete (keepWarmPool), and one
		// an issue adopted is swept as that issue's Sandbox once its launch has labelled it with the
		// issue's tree (ensureSandbox), which it carries from then on. One an issue adopted whose
		// launch neither labelled nor settled it is settled here (settleStrandedGuest).
		if u.GetLabels()[labelPool] != "" && u.GetLabels()[labelTree] == "" {
			if u.GetLabels()[labelIssue] != "" && r.now().Sub(u.GetCreationTimestamp().Time) >= grace {
				if err := r.settleStrandedGuest(ctx, u); err != nil {
					errs = append(errs, err)
				}
			}
			continue
		}
		r.warnPodDrift(u)
		if age := r.now().Sub(u.GetCreationTimestamp().Time); age >= grace {
			if err := r.sweep(ctx, u, controllers); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if target := r.retireProjectRulesConfigMap; target != "" && projectRulesCandidate(u, target) {
			retirementCandidates = append(retirementCandidates, u)
		}
	}
	if len(retirementCandidates) != 0 {
		r.retireProjectRulesTemplates(ctx, retirementCandidates)
	}
	return errors.Join(errs...)
}

func (r *Runtime) warnPodDrift(u *unstructured.Unstructured) {
	pod := r.storedPod(u.GetName())
	if !ownedBy(pod, u.GetUID()) {
		return
	}
	kind, err := podKindOf(u.GetLabels())
	covered := err == nil && roundCovers(kind)
	keeps, held := "its next launch that installs no plugin replaces the pod", "until the next launch of its role replaces the pod"
	if covered {
		keeps, held = "the pod keeps it until it is next made", "until the pod ends"
	}
	if mismatch := r.configuredImageDrift(pod); mismatch != nil {
		release := "its agents call this daemon as the older release, and "
		if slices.Contains([]string{initContainer, workDiskSeed, workDiskMounter, workDiskFill}, mismatch.container) {
			release = ""
		}
		r.log.Warn(fmt.Sprintf("sandbox runtime: %s runs image %s, the configured image is %s; %s%s",
			mismatch.subject(u.GetName()), mismatch.image, mismatch.expected, release, keeps),
			"sandbox", u.GetName(), "pod", pod.UID)
	}
	if kind, err := podKindOf(u.GetLabels()); err == nil {
		configured := kind.serviceAccount(r)
		if account, drifted := accountDrift(pod, configured); drifted {
			r.log.Warn(fmt.Sprintf("sandbox runtime: %s runs as ServiceAccount %s, the configured ServiceAccount is %s; its agents hold that identity %s",
				u.GetName(), account, serviceAccountOr(configured), held),
				"sandbox", u.GetName(), "pod", pod.UID)
		}
	}
	annotations, _, _ := unstructured.NestedStringMap(u.Object, "spec", "podTemplate", "metadata", "annotations")
	if held, recorded := recordedLeakChecker(annotations, u.GetAnnotations(), string(pod.UID)); len(r.leakCheckDrift(held, recorded)) > 0 {
		current := r.leakCheck.ManifestSHA256
		if current == "" {
			current = "none"
		}
		r.log.Warn(fmt.Sprintf("sandbox runtime: %s runs leak check manifest %s, the configured manifest is %s; its agents keep the held check, and %s",
			u.GetName(), held, current, keeps), "sandbox", u.GetName(), "pod", pod.UID)
	}
}

func (r *Runtime) sweep(ctx context.Context, u *unstructured.Unstructured, controllers map[string]bool) error {
	kind, err := podKindOf(u.GetLabels())
	if err != nil {
		return fmt.Errorf("reconcile orphans: Sandbox %s: %v; kept", u.GetName(), err)
	}
	name := u.GetName()
	switch kind.(type) {
	case controllerPod:
		if controllers[name] {
			return nil
		}
		if owned, err := r.controllerOwned(ctx, name); err != nil || owned {
			return err
		}
		release, err := r.lockPod(ctx, name)
		if err != nil {
			return err
		}
		defer release()
		if owned, err := r.controllerOwned(ctx, name); err != nil || owned {
			return err
		}
		s, err := decodeSandbox(u)
		if err != nil {
			return fmt.Errorf("reconcile orphans: decode Sandbox %s: %w", name, err)
		}
		if err := r.deleteFenced(ctx, s, "sandbox runtime: deleted an orphaned sandbox", "role", claim.RoleController); err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
		return nil
	}
	issue, tree := u.GetLabels()[labelIssue], u.GetLabels()[labelTree]
	if !claim.IsIssueKey(issue) || !claim.IsIssueKey(tree) {
		return fmt.Errorf("reconcile orphans: Sandbox %s names no issue and tree (labels %s=%q, %s=%q); kept", name, labelIssue, issue, labelTree, tree)
	}
	if live, err := r.store.TreeLive(ctx, r.project, tree); err != nil {
		return fmt.Errorf("reconcile orphans: %w", err)
	} else if live {
		return nil
	}
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	live, err := r.store.TreeLive(ctx, r.project, tree)
	if err != nil {
		return fmt.Errorf("reconcile orphans: %w", err)
	}
	if live {
		return nil
	}
	home, held, _, err := r.sandboxHome(ctx, issue, tree)
	if err != nil {
		return fmt.Errorf("reconcile orphans: %w", err)
	}
	if home != "" && (labelValue(home) == tree || held != "") {
		return nil
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return fmt.Errorf("reconcile orphans: decode Sandbox %s: %w", name, err)
	}
	if home != "" {
		if err := r.relabelForHome(ctx, s, home); err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
		return nil
	}
	if err := r.deleteFenced(ctx, s, "sandbox runtime: deleted an orphaned sandbox", "tree", tree); err != nil {
		return fmt.Errorf("reconcile orphans: %w", err)
	}
	return nil
}

func (r *Runtime) controllerOwned(ctx context.Context, name string) (bool, error) {
	token := claim.ControllerToken(r.project)
	if name != SandboxName(token) {
		return false, nil
	}
	live, err := r.store.ClaimLive(ctx, token)
	if err != nil {
		return false, fmt.Errorf("reconcile orphans: %w", err)
	}
	return live, nil
}

func (r *Runtime) deleteFenced(ctx context.Context, s *sandbox, msg string, attrs ...any) error {
	err := r.deleteFencedOrRefuse(ctx, s, msg, attrs...)
	if !errors.Is(err, errWrittenSinceRead) {
		return err
	}
	r.log.Info("sandbox runtime: kept a sandbox written since its delete was decided; the orphan sweep decides it again",
		append([]any{"sandbox", s.Name, "uid", s.UID, "error", err}, attrs...)...)
	return nil
}

var errWrittenSinceRead = errors.New("it was written since its delete was decided, so it was kept")

func (r *Runtime) deleteFencedOrRefuse(ctx context.Context, s *sandbox, msg string, attrs ...any) error {
	if err := r.guardSessionVolumeReap(ctx, s); err != nil {
		return err
	}
	r.meanToEndPodOf(ctx, s, daemonDeletedAct)
	name, uid, version := s.Name, s.UID, s.ResourceVersion
	policy := metav1.DeletePropagationForeground
	fence := metav1.Preconditions{UID: &uid, ResourceVersion: &version}
	err := r.sandboxClient().Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy, Preconditions: &fence})
	failure := fault.Kubernetes(fault.KubeSandboxDelete, err)
	switch {
	case err == nil:
		r.forgetLauncherCredentials(s)
		r.noteTaken(name, sandboxTaken{uid: uid})
		r.log.Info(msg, append([]any{"sandbox", name, "uid", uid}, attrs...)...)
	case failure.Class == fault.Gone:
		r.forgetLauncherCredentials(s)
		r.noteTaken(name, sandboxTaken{uid: uid})
	case failure.RecognizedTransient():
		return fmt.Errorf("delete sandbox %s: %w: %w", name, errWrittenSinceRead, err)
	default:
		return fmt.Errorf("delete sandbox %s: %w", name, err)
	}
	return nil
}
