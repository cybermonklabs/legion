// Package sandbox runs each issue in one Agent Sandbox (agents.x-k8s.io/v1beta1 Sandbox,
// kubernetes-sigs/agent-sandbox v1.0.3). Its pod's one container, `roles`, runs one launcher that
// serves every role of the issue (Legion's six workflow roles, then each role the deployment
// defines), each role's generation in namespaces of its own (`legion launcher
// role-init`), and the roles share the issue's workspace and network. The project controller
// (`controller: daemon`) runs in a Sandbox of its own whose pod has the controller's launcher
// alone. The two are the runtime's two kinds of pod (podKind): one supervision path runs both, and
// each kind builds the facets of its pod the other does not.
//
// Process Suspend leaves the shared Sandbox running, and so does Release of a claim on an issue.
// The durable issue close first stops every stored role, then sets its Sandbox Suspended, waits
// for the pod to disappear, and deletes the Sandbox with the role Secrets it owns (SuspendIssue):
// the issue's disk was its pod's own generic ephemeral volume and went with the pod, and no
// session was ever on it, so the close leaves the issue nothing and its next launch makes
// Sandbox, pod and disk afresh. Re-admission finds no Sandbox and creates one, while an
// individual role's recovery in a healthy pod does not replace that pod. The controller's Sandbox
// is the controller's claim's, and goes with its Release or, once the claim is retired, with the
// orphan sweep.
//
// The Sandbox structs are Legion's own (types.go): importing sigs.k8s.io/agent-sandbox would move
// grpc, otel, and controller-runtime for every module under go.work.
package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/netip"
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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ runtime.Runtime = (*Runtime)(nil)
var _ runtime.RepositoryCacheSweeper = (*Runtime)(nil)

const apiTimeout = 30 * time.Second

const recheckInterval = 500 * time.Millisecond

// Runtime is the Agent Sandbox runtime. Build one with New.
type Runtime struct {
	namespace, project, image, storageClass string
	sessionWork                             handle.SessionWork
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
	natsURLs                                 []string
	tools                                    Tools
	pod                                      Pod
	issueRoles                               []claim.Role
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
	controllerSlackChannels                  []string
	agent                                    []string
	setup                                    []string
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
	prepushRepositories                      string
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
	pauseStopCovers                          runtime.PauseStopCovers
	pauseStopKept                            runtime.PauseStopKept
	launchMarkRefused                        func(ctx context.Context, target runtime.GatewayClassTarget)
	launchAfterTemplate, launchBeforeRunning func(ctx context.Context, target runtime.GatewayClassTarget)
	podShapes                                map[podShapeKey]string
	cacheConfig                              RepositoryCache
	cacheRepositories                        func() []ghrepo.Repository
	paused                                   func() (int64, bool)
	cacheDial                                func(ctx context.Context, network, address string) (net.Conn, error)
	gitBaseURL                               string
	gitCA                                    []byte
	originTips                               workspace.OriginTips

	lifetime                          context.Context
	dyn                               dynamic.Interface
	kube                              kubernetes.Interface
	sandboxes                         cache.SharedIndexInformer
	pods                              cache.SharedIndexInformer
	services                          cache.SharedIndexInformer
	sandboxFeed, podFeed, serviceFeed feed

	mu                       sync.Mutex
	changed                  chan struct{}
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
	intendedEnds             map[string]intendedEnd
	endReadings              map[string]endReading
	taken                    map[string]sandboxTaken
	occupiedCaches           map[string]bool
	cacheSweepAfter          string
	cacheHealth              map[string]cacheHealthRead
	cacheBearers             map[string]string
	gatewayClassBoot         atomic.Int64
	marks                    rest.Interface
}

// New builds the runtime from opts, starts its Sandbox and pod informers for ctx's lifetime, and
// returns once both stores have synced. A list or watch that fails before then is a refusal
// naming the failure: a runtime that cannot see its Sandboxes can verify nothing.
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
	provisionBound := workspace.FetchBudget + workspace.CloneTimeout + workspace.CheckoutTimeout
	longestStart := opts.BootTimeout
	if keptVolume(issuePod{}, opts.Sandbox.MicroVM) {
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
	case opts.Sandbox.Virtual != nil && opts.Sandbox.Virtual.DiskSize.Sign() <= 0:
		return refuse("no disk size for the virtual workspaces' block devices: %s is not a positive quantity", opts.Sandbox.Virtual.DiskSize.String())
	case opts.IssueVolume.Sign() <= 0:
		return refuse("no issue volume size: %s is not a positive quantity", opts.IssueVolume.String())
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
	issueRoles := issueRolesOf(opts.RoleApps.Deployed)
	if err := CheckPod(opts.Pod, issueRoles, opts.ProviderKeys, opts.Tools, opts.LaunchSecrets, opts.ProvidersSecrets, opts.SessionStore,
		exchangeOf(opts.AgentSecrets, opts.Dispatch.Broker)); err != nil {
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
		sessionWork: opts.SessionWork,
		volumeSize:  opts.IssueVolume, scheduling: opts.Scheduling, sandboxConfig: opts.Sandbox, resources: opts.Resources,
		streamURL: opts.StreamURL, daemonURL: opts.DaemonURL, envoyURL: opts.EnvoyURL, dispatchURL: opts.DispatchURL,
		dispatch: opts.Dispatch, listenerBroker: opts.ListenerBroker, natsURLs: opts.NATSURLs, tools: opts.Tools, agentSecrets: opts.AgentSecrets,
		pod: opts.Pod, issueRoles: issueRoles, roleApps: opts.RoleApps,
		roleConfigFiles: opts.RoleConfigFiles, experimentVariants: opts.ExperimentVariants,
		variantFiles: runtime.VariantOverlays(opts.ExperimentVariants),
		providerKeys: opts.ProviderKeys, providersSecrets: slices.Sorted(slices.Values(opts.ProvidersSecrets)), natsUser: opts.NATSUser,
		sessionStore: opts.SessionStore, captureSessionEvidence: opts.CaptureSessionEvidence, controllerSlackChannels: slices.Clone(opts.ControllerSlackChannels),
		bootTimeout: opts.BootTimeout, keptVolumeBound: keptVolumeAttachWait, cacheStartBound: workspace.CacheStartTimeout, renames: opts.RepositoryRenames, clock: clock.Real(), helloBindBound: apiTimeout, registrationIntervals: opts.RegistrationIntervals,
		busyBackoff: opts.BusyBackoff, markRowBound: markRowAttemptBound, provisionBound: provisionBound, terminationGrace: opts.TerminationGrace, gitHubRefresh: cmp.Or(opts.GitHubRefreshInterval, gitHubRefreshInterval),
		launchBound:   launchBound(opts.BootTimeout, longestStart, provisionBound, opts.TerminationGrace, len(issueRoles)),
		probeInterval: opts.ProbeInterval, slowCommandTimeout: opts.SlowCommandTimeout, agent: opts.Agent, setup: slices.Clone(opts.Setup),
		testPostgres: opts.TestPostgres, testPostgresDisk: opts.TestPostgresDisk, leakCheck: opts.LeakCheckSetting, contracts: opts.Contracts, roundPodEnds: opts.RoundPodEnds,
		launchTakes: opts.LaunchTakes, launchTook: opts.LaunchTook, pauseStopCovers: opts.PauseStopCovers, pauseStopKept: opts.PauseStopKept,
		launchMarkRefused: opts.LaunchMarkRefused, launchAfterTemplate: opts.LaunchAfterTemplate, launchBeforeRunning: opts.LaunchBeforeRunning,
		memoryGuard: opts.MemoryGuard, earlierMemoryGuard: earlierMemoryGuard, controllerMemoryGuard: opts.ControllerMemoryGuard, volumeTrim: opts.VolumeTrim,
		tokens: opts.Tokens, newGitHubBundles: opts.GitHubBundles, controllerCredential: opts.ControllerCredential, prepushRepositories: ghconfig.RenderPrepushRepositories(opts.PrepushRepositories),
		gitHubDirs: opts.GitHubDirs,
		store:      opts.Store, conns: opts.Conns, projectReleaseHolds: opts.ProjectReleaseHolds, now: opts.Now, log: opts.Log, marks: opts.MarkClient,
		changed: make(chan struct{}), watch: map[claim.Token]runtime.Locator{}, podTurns: map[string]chan struct{}{}, stranded: map[string]string{},
		intendedEnds: map[string]intendedEnd{}, endReadings: map[string]endReading{},
		taken: map[string]sandboxTaken{}, sessions: map[claim.Token]launchedSession{}, dispatchTokenClaims: map[claim.Token]string{},
		dispatchTokenUnread: map[claim.Token]string{},
		slotFences:          map[slotKey]*slotFence{},
		cacheConfig:         opts.RepositoryCache, cacheRepositories: opts.CacheRepositories, paused: opts.Paused, gitBaseURL: opts.GitBaseURL, gitCA: slices.Clone(opts.GitCA),
		originTips: opts.OriginTips,
		cacheDial:  (&net.Dialer{}).DialContext, occupiedCaches: map[string]bool{}, cacheBearers: map[string]string{},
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
		opts.ControllerMemoryGuardKilled, opts.VolumeReported, r.log)
	r.launchers.reported = r.launcherReported
	r.podShapes = podShapes(r)
	return r, nil
}

func issueRolesOf(deployed appauth.DeploymentApps) []claim.Role {
	return claim.InRoleOrder(slices.AppendSeq(slices.Clone(claim.Roles), maps.Keys(deployed)))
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
	if err := r.startInformers(ctx, c); err != nil {
		return err
	}
	go r.refreshGitHubCredentialsEvery(ctx, r.gitHubRefresh)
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
	r.sandboxes = r.informer(&r.sandboxFeed, c.informers.dyn, &unstructured.Unstructured{}, project,
		func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) {
			return sandboxes.List(ctx, o)
		},
		func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			return sandboxes.Watch(ctx, o)
		})
	r.pods = r.informer(&r.podFeed, c.informers.kube, &corev1.Pod{}, project,
		func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) { return pods.List(ctx, o) },
		func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) { return pods.Watch(ctx, o) })
	r.services = r.informer(&r.serviceFeed, c.informers.kube, &corev1.Service{}, "",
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
	running, stop := context.WithCancel(ctx)
	go r.sandboxes.RunWithContext(running)
	go r.pods.RunWithContext(running)
	go r.services.RunWithContext(running)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !r.synced() {
		select {
		case <-ctx.Done():
			stop()
			return fmt.Errorf("sandbox runtime: the informers did not sync: %w", ctx.Err())
		case <-tick.C:
			if err := errors.Join(r.sandboxFeed.check(), r.podFeed.check(), r.serviceFeed.check()); err != nil {
				stop()
				return fmt.Errorf("sandbox runtime: listing the namespace %s's Sandboxes, pods and Services failed before the stores synced: %w",
					r.namespace, err)
			}
		}
	}
	context.AfterFunc(ctx, stop)
	return nil
}

func (r *Runtime) informer(f *feed, client any, example k8sruntime.Object, selector string, list cache.ListWithContextFunc,
	watchFn cache.WatchFuncWithContext,
) cache.SharedIndexInformer {
	selected := func(o metav1.ListOptions) metav1.ListOptions {
		o.LabelSelector = selector
		return o
	}
	lw := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (k8sruntime.Object, error) {
			object, err := list(ctx, selected(o))
			f.record(err, r.now())
			return object, err
		},
		WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			w, err := watchFn(ctx, selected(o))
			f.record(err, r.now())
			return w, err
		},
	}
	return cache.NewSharedIndexInformerWithOptions(cache.ToListWatcherWithWatchListSemantics(lw, client), example,
		cache.SharedIndexInformerOptions{})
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
	r.mu.Lock()
	defer r.mu.Unlock()
	if event != nil {
		r.dropCaughtUp(name, event)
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
	bounded, cancel := r.clock.WithTimeout(ctx, budget)
	defer cancel()
	for {
		r.mu.Lock()
		changed := r.changed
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

// PodAt is the project's pod whose address is addr, as the synced store holds it, and false for an
// address no running pod of the project holds: the operator's machine, the daemon itself. A pod's
// traffic to the daemon's Service keeps the pod's own address, so this is the pod a request from
// addr came from (api's Options.CallerPod). A pod that has run to its end is passed over, since
// the address it last held may already be a new pod's.
//
// The answer names whose claims can name the pod: an issue pod's exact issue key, read from its
// workspace-init container (provisionedIssue), not from its issue label, which past 63 characters
// is shortened and hashed; the controller's pod, by its labels (podKindOf); and neither for a
// repository cache, which carries the project's label and provisions no issue.
func (r *Runtime) PodAt(addr netip.Addr) (runtime.CallerPod, bool) {
	for _, obj := range r.pods.GetStore().List() {
		pod, ok := obj.(*corev1.Pod)
		if !ok || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		held := append([]corev1.PodIP{{IP: pod.Status.PodIP}}, pod.Status.PodIPs...)
		for _, ip := range held {
			if parsed, err := netip.ParseAddr(ip.IP); err == nil && parsed.Unmap() == addr.Unmap() {
				caller := runtime.CallerPod{UID: string(pod.UID)}
				if issue, provisioned := provisionedIssue(pod.Spec); provisioned {
					caller.Issue = issue
				} else if kind, err := podKindOf(pod.Labels); err == nil {
					_, caller.Controller = kind.(controllerPod)
				}
				return caller, true
			}
		}
	}
	return runtime.CallerPod{}, false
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
			Namespace: r.namespace, Name: SandboxName(token), PodUID: podUID, Container: podContainer(role), Generation: generation,
		},
	}
}

func (r *Runtime) locatorForPod(l launch, uid types.UID) runtime.Locator {
	loc := r.locatorFor(l.spec.Claim, l.spec.Role, uid, l.spec.Generation)
	loc.Sandbox.Name = l.name
	return loc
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
	if err := loc.Validate(); err != nil {
		return err
	}
	switch {
	case loc.Runtime != runtime.RuntimeSandbox:
		return fmt.Errorf("sandbox runtime: locator %s is a %s locator", loc.Claim, loc.Runtime)
	case loc.Sandbox.Namespace != r.namespace:
		return fmt.Errorf("sandbox runtime: locator %s is in namespace %s, not %s", loc.Claim, loc.Sandbox.Namespace, r.namespace)
	case !sandboxNameForClaim(loc.Claim, loc.Sandbox.Name):
		return fmt.Errorf("sandbox runtime: locator %s names sandbox %s, not the claim's %s", loc.Claim, loc.Sandbox.Name, SandboxName(loc.Claim))
	}
	return nil
}

// ProvisionsWorkspaces is true: every pod's init containers provision its claim's workspace on the
// issue's disk: the pod's own ephemeral volume, which goes with the pod, or a kept volume
// (keptVolume), which the issue's Sandbox owns and which outlives the pod.
func (r *Runtime) ProvisionsWorkspaces() bool { return true }

// Suspend ends only the recorded role process. It never changes the issue Sandbox operating mode:
// every other resident role shares that pod and stays reachable until its own explicit stop or
// issue-level lifecycle effect. A recorded process its pod or launcher shows already ended — the
// pod replaced or gone, or the launcher running no child or another generation — is stopped
// already, and nothing is sent. So is one whose launcher is not connected from a pod still in, or
// failed in, an init container (beforeLaunchers): no launcher of that pod connected since its init
// containers last ran, and none can until they end, so there is no answer to wait for. Waiting for
// one held the stop for the boot timeout and the termination grace and then failed it, while the
// claim it stops stayed held behind it. The stop of one whose launcher is not connected and dials a
// stream this daemon has moved from (movedStream) is refused at once, with an error that names the
// moved stream, and the claim stays in the watch: that launcher never reaches this daemon, so no
// stop can reach the process, and a launcher whose connection is gone keeps its child, so the
// process may still run and is never answered stopped. Waiting would only refuse it later, after
// the boot timeout and the termination grace. A relaunch that meets that refusal goes on to its
// Resume, which replaces the pod (movedInPod, relaunch). Only a stop a launcher can answer is
// waited on: a connected launcher's, and the reconnect of one of a pod past its init containers
// that dials this daemon's stream.
func (r *Runtime) Suspend(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkLocator(loc); err != nil {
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
	if !ownedBy(pod, s.UID) || string(pod.UID) != loc.Sandbox.PodUID || terminal(pod) {
		r.forgetIf(loc)
		return nil
	}
	state, connected := r.launchers.state(loc.Claim, loc.Sandbox.PodUID)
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
	if err := r.launchers.stop(stopping, loc.Claim, loc.Sandbox.PodUID, r.stopFrame(loc.Sandbox.Generation)); err != nil {
		return fmt.Errorf("suspend %s: %w", loc.Claim, err)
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

// Release is a claim-scoped operation: it ends at most the recorded role process and forgets the
// claim from this runtime. It never suspends or deletes an issue Sandbox, even when this runtime
// sees no sibling role: the issue's Sandbox, Secrets, pod and that pod's disk go by the tree cleanup
// (CleanupTree, once every claim of the tree retired), the issue's close and release (SuspendIssue;
// ReleaseIssue keeps a Sandbox owning a kept volume) and the orphan sweep. An update round's
// replacement (ReplacePod, ReplaceIssuePod) takes the pod, and with it the disk the pod owns, and
// keeps the Sandbox, Suspended, with its Secrets and a kept volume (replaceRoundPod). A launch that
// replaces a pod does the same, except that it deletes the role Secret of each slot the new pod
// drops (deleteRoleSecrets, in relaunch). It then runs that Sandbox again, and deletes the Sandbox
// only to replace it for another disk shape or a volume reset (replaceSupersededSandbox). The
// project controller's Sandbox is its claim's alone, so releasing that claim deletes it
// (releaseControllerSandbox).
func (r *Runtime) Release(ctx context.Context, k runtime.Known) error {
	if err := k.Validate(); err != nil {
		return fmt.Errorf("sandbox runtime: release: %w", err)
	}
	if err := r.guardControllerVolumeReap(ctx, k.Claim); err != nil {
		return err
	}
	if k.Locator != nil {
		if err := r.Suspend(ctx, *k.Locator); err != nil {
			return err
		}
	}
	r.forget(k.Claim)
	return r.releaseControllerSandbox(ctx, k.Claim)
}

// ReleaseProjectController is Release of the controller's claim token for a project release,
// which records the controller's Sandbox deleted once this answers nil: the controller's process
// is already stopped, its claim stored suspended, so there is no locator to suspend, and the delete
// refuses a Sandbox written since it was decided (deleteFencedOrRefuse) where Release keeps it for
// the orphan sweep, which the release holds until the daemon's next boot. Under the pod's launch
// turn it reads the Sandbox from the API server rather than the informer's store, as
// DeleteProjectSandbox does, because the fence is the object's resourceVersion: a write that
// ended before the release's delete, whose watch event the store has not applied yet, would
// otherwise make the delete a conflict and leave the controller standing, and a controller the
// store has not heard of yet would answer as gone while it stands.
// A Sandbox already gone, being deleted, of another project or of another kind than the
// controller's is left as it is and answers nil, as Release leaves it. The session-volume guard
// runs on that copy too, inside the fenced delete, and not on the store's first: the controller's
// process is already stopped, so no suspension waits on it.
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

// ReadUnpushed uses the same live connection checks as WorkspaceWork. A reviewer from
// an earlier deployment may still use a private clone, so never count its workspace
// as the issue's shared workspace.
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
	work, err := conn.ReadUnpushed(ctx, read, runtime.UnpushedReadTimeout)
	if err != nil {
		return runtime.UnpushedWork{}, fmt.Errorf("read %s's workspace for unpushed work over %s: %w", read.Issue, token, err)
	}
	return work, nil
}

var _ runtime.WorkspaceWorkReader = (*Runtime)(nil)

// WorkspaceWork asks the shim of the claim token names to read unpushed work in the issue's
// workspace. A round may give the read a longer budget than SlowCommandTimeout. A read that lists
// work is weighed against what origin holds now (leaveOutOriginHeld), which can read the workspace
// again. A refused read is not an answer that no work exists. The caller supplies merged heads to
// exclude. The answer names the pod the claim records (runtime.WorkspaceWork.PodUID).
func (r *Runtime) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.claimWorkspaceWork(ctx, issue, token, mergedHeads)
	if err != nil {
		return work, err
	}
	return r.leaveOutOriginHeld(ctx, issue, mergedHeads, work, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.claimWorkspaceWork(ctx, issue, token, heads)
	}), nil
}

func (r *Runtime) claimWorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	conn, held, err := r.runningClaimConn(ctx, issue, token)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	pod := held.Locator.Sandbox.PodUID
	work, err := conn.WorkspaceWork(ctx, issue, runtime.WorkspaceReadBudget(ctx, r.slowCommandTimeout), mergedHeads)
	switch {
	case errors.Is(err, runtime.ErrWorkspaceSideHeadsNotRead):
		work, fallbackErr := r.launcherWorkspaceRead(ctx, issue, pod, true, mergedHeads)
		if errors.Is(fallbackErr, runtime.ErrNoWorkspaceReader) {
			return work, fmt.Errorf("read %s's workspace in pod %s: the shim did not count side heads and the launcher cannot read them: %w", issue, pod, runtime.ErrWorkspaceSideHeadsNotRead)
		}
		return work, fallbackErr
	case errors.Is(err, runtime.ErrShimCannotReadWorkspace):
		return r.podWorkspaceWork(ctx, issue, pod, token, mergedHeads, []string{shimCannotRead(token, err)})
	case err != nil:
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace over %s: %w", issue, token, err)
	}
	work.PodUID = pod
	if held.Role != claim.RoleReviewer || work.HoldsWork() || (r.contracts.Daemon > 0 && held.PluginContract == r.contracts.Daemon) {
		return work, nil
	}
	return r.podWorkspaceWork(ctx, issue, pod, token, mergedHeads, nil)
}

func (r *Runtime) podWorkspaceWork(ctx context.Context, issue, pod string, asked claim.Token, mergedHeads, shims []string) (runtime.WorkspaceWork, error) {
	none := runtime.WorkspaceWork{PodUID: pod}
	session, silent := r.launchers.podLaunchers(issue, pod)
	if session != nil {
		return r.launcherRead(ctx, issue, pod, session, false, mergedHeads)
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
			work, err := other.conn.WorkspaceWork(ctx, issue, runtime.WorkspaceReadBudget(ctx, r.slowCommandTimeout), mergedHeads)
			if errors.Is(err, runtime.ErrShimCannotReadWorkspace) {
				shims = append(shims, shimCannotRead(other.token, err))
				break
			}
			if err != nil {
				return none, fmt.Errorf("read %s's workspace over %s in pod %s: %w", issue, other.token, pod, err)
			}
			work.PodUID = pod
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

// ReconcileOrphans deletes the project's Sandboxes nothing owns, once older than grace. An issue
// Sandbox is owned by its tree's lifecycle: it is an orphan once its tree's cleanup confirmed or
// when it has no lifecycle, which a launch whose create reached the API after its tree's cleanup
// listed it can leave. The orphan sweep deletes none of the Sandboxes of a tree whose lifecycle is
// open or releasing (CleanupTree, the issue's close or release and a replacing launch,
// replaceSupersededSandbox, do), whatever claims are known: a launch passes its claim's lifecycle check
// before it creates a Sandbox, so what this runtime launches is never swept. The project
// controller's Sandbox is owned by the controller's claim: it is an orphan once that claim is
// retired or gone. known is every claim the daemon has not retired, a suspended one included
// (knownClaims), so a retired controller's Sandbox goes and a suspended one's, which owns the
// volume its working root is on, stays; known was read before this listing, so a controller
// launched in between is missing from it, and a Sandbox known does not name is kept while the
// store holds its claim unretired, read again under the pod's launch turn (controllerOwned). Every
// delete runs under the pod's launch turn, so a launch that begins meanwhile waits for the delete
// and then creates the Sandbox afresh, and is fenced to the Sandbox as the decision read it, its
// uid and resourceVersion (deleteFenced): an issue Sandbox's tree is read again under the turn,
// and a Sandbox written since the informer's snapshot — relabelled for a new tree by a re-admitted
// issue's launch (ensureSandbox), which keeps its uid and owns no volume at all, its pod's disk
// being the pod's own, or set Running — is kept as a conflict for the next sweep to judge on what
// it holds then. Every start writes the Sandbox its generation's address record
// (recordAddresses), so a controller relaunched into it since makes the delete a conflict, and the
// next sweep judges it again. The image probe's Sandbox (labelled legion.dev/probe) is no claim's
// and never an orphan: the probe deletes it, and its shutdown time has the controller delete it
// otherwise (probe.go). A repository cache's Sandbox (labelled legion.dev/cache) is no claim's
// either: reconciliation skips it, and SweepRepositoryCaches keeps, repairs or retires it
// separately. Known claims with locators join the watch unless it already holds a newer
// incarnation, and are evaluated at once: in one hold of r.mu, in which the line of
// each pod end read while no claim of its pod was watched is written too (adopt, tellEndReadings).
// A pod's event reads its end under r.mu as well (captureEndReading), so at a boot, whose
// informers read every end that came while no daemon ran before that hold, an event before the
// hold sees no claim of the pod and leaves the line to the hold, and an event after it sees every
// claim: the line names every role of the pod the boot adopted. Nothing here lists Secrets: each
// goes with its Sandbox.
// Each Sandbox whose pod runs an image other than the runtime's (imageDrift), or as a
// ServiceAccount other than the configured one (accountDrift), is warned of, named with both
// images or both accounts, at the boot reconciliation and at every sweep until the pod is
// replaced — an issue pod for the image at its idle release or by a round another drift or the
// floor opens (an image alone opens none), and for the account by its update round; the
// controller's pod, which no round covers, by its next launch that installs no plugin (warnPodDrift,
// roundCovers): a release whose daemon stops serving a route, or stops setting a variable, that
// the previous image's agents call or read leaves such a pod's agents calling this daemon as the
// older release, and a pod created under an account the configuration has since moved off leaves
// its agents holding the identity that account grants, so a release is pinned, or the old
// account deleted, only once every tree is drained or every pod replaced, and the boot log is
// where an operator reads which pods are still to go. Only a warning: refusing the pod would
// stop it being observed.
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
	keeps := "its next launch that installs no plugin replaces the pod"
	if covered {
		keeps = "the pod keeps it until its idle release, unless the floor rises above the pod's contract"
	}
	if other, drifted := imageDrift(pod, r.image); drifted {
		r.log.Warn(fmt.Sprintf("sandbox runtime: %s runs image %s, the configured image is %s; its agents call this daemon as the older release, and %s", u.GetName(), other, r.image, keeps),
			"sandbox", u.GetName(), "pod", pod.UID)
	}
	if kind, err := podKindOf(u.GetLabels()); err == nil {
		configured := kind.serviceAccount(r)
		if account, drifted := accountDrift(pod, configured); drifted {
			r.log.Warn(fmt.Sprintf("sandbox runtime: %s runs as ServiceAccount %s, the configured ServiceAccount is %s; its agents hold that identity until the pod is replaced — by its update round where a round covers the pod, by the next launch of one of its roles where none does",
				u.GetName(), account, serviceAccountOr(configured)),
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
	if home, err := r.store.IssueSandboxHome(ctx, r.project, issue); err != nil {
		return fmt.Errorf("reconcile orphans: %w", err)
	} else if home == tree {
		return nil
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return fmt.Errorf("reconcile orphans: decode Sandbox %s: %w", name, err)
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
	unretired, err := r.store.ClaimUnretired(ctx, token)
	if err != nil {
		return false, fmt.Errorf("reconcile orphans: %w", err)
	}
	return unretired, nil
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
