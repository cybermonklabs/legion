package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var agentSandbox = sandbox.InstallRef{
	CRD: "sandboxes.agents.x-k8s.io", ControllerNamespace: "agent-sandbox-system", ControllerName: "agent-sandbox-controller",
}

var workerImageTools = sandbox.Tools{
	GH: "/usr/local/bin/gh", Git: "/usr/bin/git", JJ: "/usr/local/bin/jj", Legion: "/opt/legion/bin/legion",
	AgentSecrets: "/opt/legion/bin/agent-secrets",
}

var imageProbeRetry = bootprobe.Image

type sandboxReads struct {
	client *rest.Config
	opts   sandbox.Options
}

func readSandbox(cfg config.Config, project string, credential sandbox.DispatchCredential, paneNatsUser string, lookup func(string) (string, bool), log *slog.Logger) (sandboxReads, error) {
	k := *cfg.Runtime.Kubernetes
	rc, err := kubeClient(k)
	if err != nil {
		return sandboxReads{}, err
	}
	opts, err := sandboxOptions(cfg, k, project, credential, lookup, log)
	if err != nil {
		return sandboxReads{}, err
	}
	opts.NATSUser = paneNatsUser
	return sandboxReads{client: rc, opts: opts}, nil
}

const (
	PluginsFromFile   = "legion.yaml"
	PluginsFromBinary = "binary"
)

func ResolvedPlugins(cfg config.Config) (*runtime.PluginInstall, string) {
	k := cfg.Runtime.Kubernetes
	if k == nil || k.Plugins == nil {
		return nil, ""
	}
	source := PluginsFromFile
	if k.PluginsFromBinary {
		source = PluginsFromBinary
	}
	return &runtime.PluginInstall{PiLegion: k.Plugins.PiLegion, PiEnvoy: k.Plugins.PiEnvoy, Contract: api.DaemonAPIVersion()}, source
}

const probeBudgetMargin = 60 * time.Second

func ProbeBudget(cfg config.Config) (budget time.Duration, derived bool) {
	if bound := cfg.WorkerBootTimeout + probeBudgetMargin; bound > cfg.SlowCommandTimeout {
		return bound, true
	}
	return cfg.SlowCommandTimeout, false
}

func ProbeBudgetLine(cfg config.Config) (line string, derived bool) {
	budget, derived := ProbeBudget(cfg)
	if !derived {
		return "", false
	}
	return fmt.Sprintf("image probe: each attempt waits %ds: worker_boot_timeout_seconds (%d) + %ds is above slow_command_timeout_seconds (%d)",
		int(budget.Seconds()), int(cfg.WorkerBootTimeout.Seconds()), int(probeBudgetMargin.Seconds()), int(cfg.SlowCommandTimeout.Seconds())), true
}

func logProbeBudget(log *slog.Logger, cfg config.Config) {
	budget, derived := ProbeBudget(cfg)
	if !derived {
		return
	}
	log.Info("daemon: the image probe's attempt outlives slow_command_timeout_seconds",
		"budgetSeconds", int(budget.Seconds()),
		"slow_command_timeout_seconds", int(cfg.SlowCommandTimeout.Seconds()),
		"worker_boot_timeout_seconds", int(cfg.WorkerBootTimeout.Seconds()))
}

func logPlugins(log *slog.Logger, plugins *runtime.PluginInstall, source string) {
	if plugins == nil {
		log.Warn("daemon: this daemon knows no plugin versions to relaunch a stale process onto; set runtime.kubernetes.plugins or run a release build")
		return
	}
	log.Info("daemon: stale-plugin relaunches install", "piLegion", api.PluginSourceOf(plugins.PiLegion), "piEnvoy", api.PluginSourceOf(plugins.PiEnvoy), "source", source)
}

func prepareSandbox(cfg config.Config, o overrides, reads sandboxReads, p *plan) error {
	p.stream = "tcp://" + net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.WorkerStreamPort))
	p.launchMarks = &launchMarks{}
	p.podFailures = &podFailures{}
	if o.runtime != nil {
		p.newRuntime, p.probe = o.runtime, o.probe
		if o.launchMarkRefused != nil {
			o.launchMarkRefused(p.launchMarks.refused)
		}
		return nil
	}
	boot, err := sandboxBootOf(cfg, reads)
	if err != nil {
		return err
	}
	p.memoryGuardKills = &memoryGuardKills{}
	p.volumeReports = &volumeTrimReports{}
	p.launchRounds = &launchRounds{}
	p.pauseFlag = &pauseFlag{}
	opts := reads.opts
	opts.RoundPodEnds = p.launchRounds.ends
	opts.LaunchTakes = p.launchRounds.takes
	opts.LaunchTook = p.launchRounds.took
	opts.LaunchMarkRefused = p.launchMarks.refused
	opts.PodFailed = p.podFailures.failed
	opts.Paused = p.pauseFlag.paused
	p.setAgentRuns = func(runs *taskwayRuns) {
		opts.AgentRuns = nil
		if runs != nil {
			opts.AgentRuns = runs
		}
	}
	if o.editSandboxOptions != nil {
		o.editSandboxOptions(&opts)
	}
	p.newRuntime = sandboxRuntime(reads.client, &opts, p.repositories.servesRepository, p.repositories.serving, cfg.RepositoryRenames,
		p.installed, p.left, p.launchReads, o.githubAPI, p.memoryGuardKills, p.volumeReports, nil)
	p.clusterCheck = boot.clusterCheck
	p.claimsCheck = func(ctx context.Context, st *store.Store) error {
		legacy, err := st.HasLegacySandboxClaims(ctx, p.project)
		if err != nil {
			return err
		}
		if legacy {
			return fmt.Errorf("refuse the Kubernetes runtime before any schema write: project %s still has legacy per-claim Sandbox locators", p.project)
		}
		return nil
	}
	verdictFile, _ := envValue(o.environment(), bootProbeVerdictFile)
	p.probe = func(ctx context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error) {
		sandboxed, ok := rt.(*sandbox.Runtime)
		if !ok {
			return bootprobe.ImageReport{}, fmt.Errorf("the image probe needs the Agent Sandbox runtime, not %T", rt)
		}
		live := func() (bootprobe.ImageReport, error) { return sandboxed.ProbeImage(ctx, boot.probe) }
		if verdictFile == "" {
			return live()
		}
		digest, err := sandboxed.ProbeInputDigest(boot.probe)
		if err != nil {
			reads.opts.Log.Warn("daemon: running the worker image probe; could not fingerprint the rendered probe", "error", err)
			return live()
		}
		return probeOrUseVerdict(verdictFile, probeIdentity(cfg, reads, boot.probe, digest), time.Now(), reads.opts.Log, live)
	}
	if o.probe != nil {
		p.probe = o.probe
	}
	return nil
}

type sandboxBoot struct {
	clusterCheck func(context.Context) error
	probe        sandbox.ImageProbe
}

func sandboxBootOf(cfg config.Config, reads sandboxReads) (sandboxBoot, error) {
	probe, err := imageProbe(cfg, prompts.RoleReferences())
	if err != nil {
		return sandboxBoot{}, err
	}
	clusterCheck := func(ctx context.Context) error {
		checking, cancel := context.WithTimeout(ctx, cfg.SlowCommandTimeout)
		defer cancel()
		if err := sandbox.CheckInstalled(checking, reads.client, agentSandbox); err != nil {
			return err
		}
		return sandbox.CensusLegacyIssueSandboxes(ctx, reads.client, reads.opts.Namespace, reads.opts.Project, reads.opts.IssueDisks(), reads.opts.Log)
	}
	return sandboxBoot{clusterCheck: clusterCheck, probe: probe}, nil
}

var probeReservation = config.Reservation{CPU: "500m", CPURequest: "500m", Memory: "1Gi", MemoryRequest: "1Gi", EphemeralStorage: "5Gi", EphemeralStorageRequest: "1Gi"}

func imageProbe(cfg config.Config, references promptrefs.Names) (sandbox.ImageProbe, error) {
	resources, err := requirements("the image probe's reservation", probeReservation)
	if err != nil {
		return sandbox.ImageProbe{}, err
	}
	budget, _ := ProbeBudget(cfg)
	return sandbox.ImageProbe{
		Contract: api.DaemonAPIVersion(), Budget: budget, Retry: imageProbeRetry,
		RoleReferences:     references,
		RequireResumeInCWD: slices.Contains(cfg.Backends(), runtime.BackendOmp),
		Resources:          resources,
	}, nil
}

func kubeClient(k config.Kubernetes) (*rest.Config, error) {
	rc, _, err := restConfigOf(k.Kubeconfig, k.Context, "runtime.kubernetes")
	return rc, err
}

// restConfigOf also returns the user of the kubeconfig context that it selects, as the file writes
// that user, and no user for in-cluster credentials. For a server that it does not reach over TLS,
// client-go leaves the user's exec and auth-provider blocks out of the rest.Config.
func restConfigOf(kubeconfig, kubeContext, key string) (*rest.Config, *clientcmdapi.AuthInfo, error) {
	if kubeconfig == "" {
		rc, err := rest.InClusterConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("%s names no kubeconfig, so the daemon reads in-cluster credentials: %w", key, err)
		}
		return rc, nil, nil
	}
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}, &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	if kubeContext == "" {
		raw, err := loader.RawConfig()
		if err != nil {
			return nil, nil, fmt.Errorf("read %s.kubeconfig %s: %w", key, kubeconfig, err)
		}
		if raw.CurrentContext == "" {
			return nil, nil, fmt.Errorf("%s.context is required: the kubeconfig %s sets no current context", key, kubeconfig)
		}
		kubeContext = raw.CurrentContext
	}
	rc, err := loader.ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("%s.kubeconfig %s: %w", key, kubeconfig, err)
	}
	raw, err := loader.RawConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("read %s.kubeconfig %s: %w", key, kubeconfig, err)
	}
	var user *clientcmdapi.AuthInfo
	if selected := raw.Contexts[kubeContext]; selected != nil {
		user = raw.AuthInfos[selected.AuthInfo]
	}
	return rc, user, nil
}

func sandboxOptions(cfg config.Config, k config.Kubernetes, project string, credential sandbox.DispatchCredential, lookup func(string) (string, bool), log *slog.Logger) (sandbox.Options, error) {
	issueVolume, err := resource.ParseQuantity(k.IssueVolume)
	if err != nil {
		return sandbox.Options{}, fmt.Errorf("runtime.kubernetes.issue_volume: %w", err)
	}
	var testPostgresDisk *resource.Quantity
	if k.TestPostgresDisk != "" {
		size, err := resource.ParseQuantity(k.TestPostgresDisk)
		if err != nil {
			return sandbox.Options{}, fmt.Errorf("runtime.kubernetes.test_postgres_disk: %w", err)
		}
		testPostgresDisk = &size
	}
	var tolerations []corev1.Toleration
	for _, t := range k.Scheduling.Tolerations {
		tolerations = append(tolerations, corev1.Toleration{
			Key: t.Key, Operator: corev1.TolerationOperator(t.Operator), Value: t.Value, Effect: corev1.TaintEffect(t.Effect),
		})
	}
	issue, err := requirements("runtime.kubernetes.resources.issue", k.Resources.Issue)
	if err != nil {
		return sandbox.Options{}, err
	}
	controller, err := requirements("runtime.kubernetes.resources.controller", k.Resources.Controller)
	if err != nil {
		return sandbox.Options{}, err
	}
	var agentSecrets *sandbox.AgentSecrets
	if a := k.AgentSecrets; a != nil {
		agentSecrets = &sandbox.AgentSecrets{
			URL: a.URL, Audience: a.Audience, TokenExpiry: time.Duration(a.TokenExpirySeconds) * time.Second,
			ExchangeAudience: a.ExchangeAudience, GitHubRoleSessions: a.GitHubRoleSessions,
		}
	}
	cache, err := repositoryCache(k.RepositoryCache)
	if err != nil {
		return sandbox.Options{}, err
	}
	sandboxed, err := sandboxConfig(k.Sandbox)
	if err != nil {
		return sandbox.Options{}, err
	}
	if sandboxed.Virtual != nil {
		sandboxed.Virtual.MetadataDenialLabel, _ = lookup(sandbox.MetadataDenialLabelVariable)
	}
	var volumeTrim *shimwire.LauncherVolumeTrim
	if t := k.VolumeTrim; t.Enabled {
		volumeTrim = &shimwire.LauncherVolumeTrim{
			HighPercent: t.HighPercent, LowPercent: t.LowPercent,
			MinAgeMinutes: t.MinAgeMinutes, IntervalSeconds: t.IntervalSeconds,
		}
	}
	plugins, _ := ResolvedPlugins(cfg)
	opts := sandbox.Options{
		Namespace: k.Namespace, Project: project, DispatchProject: cfg.Project, Image: k.Image, StorageClass: k.StorageClass, IssueVolume: issueVolume,
		Scheduling: sandbox.Scheduling{NodeSelector: k.Scheduling.NodeSelector, Tolerations: tolerations, PriorityClass: k.Scheduling.PriorityClass},
		Sandbox:    sandboxed,
		Resources:  sandbox.PodResources{Issue: issue, Controller: controller},
		DaemonURL:  cfg.DaemonURL, EnvoyURL: cfg.EnvoyURL, DispatchURL: cfg.DispatchURL,
		Dispatch:               credential,
		ListenerBroker:         cfg.ListenerPresentsBrokerToken(),
		NATSURLs:               cfg.NatsURLs,
		NativeNATSURLs:         cfg.NativeNatsURLs,
		Tools:                  workerImageTools,
		Pod:                    sandbox.Pod(k.Pod),
		FreePlaces:             freePodPlaces,
		RoleConfigFiles:        cfg.RoleConfigFiles,
		ProviderKeys:           providerSecretKeys(cfg.ProviderKeys),
		LaunchSecrets:          launchSecretNames(cfg, lookup),
		ProvidersSecrets:       providersSecrets(cfg, lookup),
		SessionStore:           k.SessionStore,
		CaptureSessionEvidence: k.CaptureSessionEvidence,
		Setup:                  k.Setup,
		Plugins:                plugins,
		TestPostgres:           k.TestPostgres,
		TestPostgresDisk:       testPostgresDisk,
		MemoryGuard:            launcherMemoryGuard(k.MemoryGuard.IssuePods),
		IssuePodsActPercentSet: k.MemoryGuard.IssuePodsActPercentSet,
		ControllerMemoryGuard:  launcherMemoryGuard(k.MemoryGuard.ControllerPod),
		LeakCheckSetting:       cfg.LeakCheck,
		Contracts:              sandboxContracts(),
		BootTimeout:            cfg.WorkerBootTimeout,
		RegistrationIntervals:  cfg.WorkerBootRegistrationDeadlineIntervals,
		BusyBackoff:            busyBackoffFirst,
		TerminationGrace:       cfg.WorkerStopTimeout,
		ProbeInterval:          cfg.ProbeInterval,
		SlowCommandTimeout:     cfg.SlowCommandTimeout,
		AgentSecrets:           agentSecrets,
		RepositoryCache:        cache,
		VolumeTrim:             volumeTrim,
		Log:                    log,
	}
	opts.RetireProjectRulesConfigMap, _ = lookup("LEGION_RETIRE_PROJECT_RULES_CONFIGMAP")
	if value, ok := lookup("LEGION_RETIRE_PROJECT_RULES_APPLY"); ok {
		opts.RetireProjectRulesApply, err = strconv.ParseBool(value)
		if err != nil {
			return sandbox.Options{}, errors.New("LEGION_RETIRE_PROJECT_RULES_APPLY must be a boolean")
		}
	}
	opts.ExperimentVariants = experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	return opts, nil
}

func sandboxContracts() sandbox.Contracts {
	return sandbox.Contracts{Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor,
		MergedHeads: api.DaemonAPIWorkspaceMergedHeads(),
		ResumeInCWD: api.DaemonAPITaskBranchAdoption(), ReviewRoles: api.DaemonAPIReviewRoles(), SHA256ReviewHeads: api.DaemonAPISHA256ReviewHeads(),
		GitHubNarrowed: api.DaemonAPINarrowedGitHub(), GitHubInstallationWide: api.DaemonAPIInstallationWideGitHub()}
}

func launcherMemoryGuard(g config.MemoryGuardPodConfig) *shimwire.LauncherMemoryGuard {
	if !g.Enabled {
		return nil
	}
	return &shimwire.LauncherMemoryGuard{
		ActPercent: g.ActPercent, FloorPercent: g.FloorPercent,
		WaitSeconds: g.WaitSeconds, IntervalMilliseconds: g.IntervalMilliseconds,
	}
}

func sandboxConfig(c config.SandboxConfig) (sandbox.SandboxConfig, error) {
	settled := sandbox.SandboxConfig{Type: sandbox.SandboxType(c.Type), CanaryIssues: c.CanaryIssues}
	if m := c.MicroVM; m != nil {
		settled.MicroVM = &sandbox.MicroVM{
			ComputeClass: m.ComputeClass, StorageClass: m.StorageClass, RuntimeClass: m.RuntimeClass, DefaultMemory: m.DefaultMemory,
			KeepVolume: m.KeepVolume, KeepVolumeLimit: m.KeepVolumeLimit,
		}
		if work := m.BlockWork; work != nil {
			settled.MicroVM.BlockWork = &sandbox.BlockWork{Image: work.Image, WorkerImage: work.WorkerImage, Issues: work.Issues}
		}
		if endpoint := m.Metadata; endpoint != nil {
			settled.MicroVM.Metadata = &sandbox.MetadataEndpoint{
				WorkloadPool: endpoint.WorkloadPool, IdentityProvider: endpoint.IdentityProvider,
				ServiceAccount: endpoint.ServiceAccount,
			}
		}
	}
	if v := c.Virtual; v != nil {
		size, err := resource.ParseQuantity(v.DiskSize)
		if err != nil {
			return sandbox.SandboxConfig{}, fmt.Errorf("runtime.kubernetes.sandbox.virtual.disk_size: %w", err)
		}
		settled.Virtual = &sandbox.Virtual{Issues: v.Issues, Repositories: v.Repositories, DiskSize: size,
			LazyListing: v.Listing == config.VirtualListingLazy, GitCache: v.GitCache, WarmPool: v.WarmPool}
	}
	return settled, nil
}

func repositoryCache(c config.RepositoryCacheConfig) (sandbox.RepositoryCache, error) {
	volume, err := resource.ParseQuantity(c.Volume)
	if err != nil {
		return sandbox.RepositoryCache{}, fmt.Errorf("runtime.kubernetes.repository_cache.volume: %w", err)
	}
	resources, err := requirements("runtime.kubernetes.repository_cache.resources", c.Resources)
	if err != nil {
		return sandbox.RepositoryCache{}, err
	}
	return sandbox.RepositoryCache{
		Volume: volume, Refresh: time.Duration(c.RefreshMinutes) * time.Minute, Retain: time.Duration(c.RetainHours) * time.Hour,
		Resources: resources, Bucket: c.Bucket, ServiceAccount: c.ServiceAccount,
	}, nil
}

func providersSecrets(cfg config.Config, lookup func(string) (string, bool)) []string {
	if natsauth.Configured(cfg.NatsNkeySeedFile, lookup) {
		return []string{natsauth.SeedVariable}
	}
	return nil
}

func newSecretsLogin(cfg config.Config, log *slog.Logger) (supervise.Enroller, supervise.Registrar, *cipher.Client) {
	k := cfg.Runtime.Kubernetes
	if k == nil || k.AgentSecrets == nil {
		return nil, nil, nil
	}
	client := &cipher.Client{URL: k.AgentSecrets.URL, HTTP: secretsBrokerClient(), TokenFile: k.AgentSecrets.TokenFile, Service: k.AgentSecrets.LauncherService, Log: log}
	go func() { _ = client.Start(context.Background()) }()
	return newBrokerEnroller(client, cfg.GitHubApps), newRegistrar(*k.AgentSecrets, client), client
}

func secretsBrokerClient() *http.Client {
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     tlstimeout.Transport(clientBase, tlsTimeouts),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type brokerEnroller struct {
	client       *cipher.Client
	githubAppIDs map[appauth.AppRole]int64
}

func newBrokerEnroller(client *cipher.Client, apps config.GitHubApps) brokerEnroller {
	return brokerEnroller{client: client, githubAppIDs: map[appauth.AppRole]int64{
		appauth.Implement: appauth.ConfiguredAppID(apps, appauth.Implement),
		appauth.Review:    appauth.ConfiguredAppID(apps, appauth.Review),
	}}
}

func (b brokerEnroller) Enroll(ctx context.Context, e supervise.PodEnrollment) (string, error) {
	enrolled, err := b.client.Enroll(ctx, cipher.PodEnrollment{
		PodUID: e.PodUID, Slot: e.Slot, Thumbprint: e.Thumbprint, PodToken: e.PodToken, Session: e.Session, Claim: e.Claim,
	})
	if err != nil {
		return "", b.githubTransportError(ctx, err)
	}
	return enrolled.ID, nil
}

func (b brokerEnroller) EnrollTmux(ctx context.Context, token string, generation int64, thumbprint string) (string, error) {
	id, err := b.client.EnrollTmux(ctx, token, generation, thumbprint)
	return id, b.githubTransportError(ctx, err)
}

func (b brokerEnroller) githubTransportError(ctx context.Context, err error) error {
	if err != nil && b.client.GitHubUnreachable(ctx, err) {
		return fmt.Errorf("%w: %w", runtime.ErrGitHubCipherUnreachable, err)
	}
	return err
}

func (b brokerEnroller) Revoke(ctx context.Context, id string) error { return b.client.Revoke(ctx, id) }

func (b brokerEnroller) GitHubRoleStep(ctx context.Context, id string) (string, bool, error) {
	step, active, err := b.client.GitHubRoleStep(ctx, id)
	return step, active, b.githubTransportError(ctx, err)
}

// SetGitHubRoleStep uses the lease role because plan-defined tasks already resolve it to a role of the same App.
func (b brokerEnroller) SetGitHubRoleStep(ctx context.Context, id, step, previous, role string, active bool) error {
	var appID int64
	if active {
		app, _ := appauth.AppRoleFor(claim.Role(role), appauth.Planned{})
		appID = b.githubAppIDs[app]
	}
	return b.githubTransportError(ctx, b.client.SetGitHubRoleStep(ctx, id, step, previous, role, appID, active))
}

func (b brokerEnroller) retireGitHubRoles(ctx context.Context, st *store.Store, project string, log *slog.Logger) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		ends, err := st.GitHubRoleEnds(ctx, project)
		if err != nil && ctx.Err() == nil {
			log.Warn("read GitHub role ends", "error", err)
		}
		for _, end := range ends {
			if ctx.Err() != nil {
				return
			}
			err := b.SetGitHubRoleStep(ctx, end.Enrollment, end.Step, "", "", false)
			var refusal *cipher.APIError
			if err == nil || errors.As(err, &refusal) && refusal.GitHubEnrollmentEnded() {
				err = st.ClearGitHubRoleEnd(ctx, project, end)
			}
			if err != nil && ctx.Err() == nil {
				log.Warn("settle GitHub role end", "enrollment", end.Enrollment, "delivery", end.Step, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (b brokerEnroller) Carried(ctx context.Context, sessionIDs []string) ([]supervise.CarriedEnrollment, error) {
	carried, err := b.client.Carried(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	out := make([]supervise.CarriedEnrollment, len(carried))
	for i, c := range carried {
		out[i] = supervise.CarriedEnrollment(c)
	}
	return out, nil
}

func providerSecretKeys(keys []config.ProviderKey) map[string]string {
	if len(keys) == 0 {
		return nil
	}
	secretKeys := make(map[string]string, len(keys))
	for _, key := range keys {
		secretKeys[key.Env] = key.Secret
	}
	return secretKeys
}

func requirements(key string, reservation config.Reservation) (corev1.ResourceRequirements, error) {
	requests, limits := corev1.ResourceList{}, corev1.ResourceList{}
	for _, field := range []struct {
		name          corev1.ResourceName
		list          corev1.ResourceList
		key, quantity string
	}{
		{corev1.ResourceCPU, limits, "cpu", reservation.CPU},
		{corev1.ResourceCPU, requests, "cpu_request", reservation.CPURequest},
		{corev1.ResourceMemory, limits, "memory", reservation.Memory},
		{corev1.ResourceMemory, requests, "memory_request", reservation.MemoryRequest},
		{corev1.ResourceEphemeralStorage, limits, "ephemeral_storage", reservation.EphemeralStorage},
		{corev1.ResourceEphemeralStorage, requests, "ephemeral_storage_request", reservation.EphemeralStorageRequest},
	} {
		quantity, err := resource.ParseQuantity(field.quantity)
		if err != nil {
			return corev1.ResourceRequirements{}, fmt.Errorf("%s.%s: %w", key, field.key, err)
		}
		field.list[field.name] = quantity
	}
	return corev1.ResourceRequirements{Requests: requests, Limits: limits}, nil
}

func sandboxRuntime(rc *rest.Config, configured *sandbox.Options, served func(ghrepo.Repository) bool,
	serving func(ghrepo.Repository) ghrepo.Repository, renames ghrepo.Renames,
	installed *appauth.Installed, left *appauth.LeftOut, launchReads *appauth.LaunchReads, githubAPI string, kills *memoryGuardKills,
	reports *volumeTrimReports, leakCheckBuilt func(sandbox.LeakCheckReader)) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		opts := *configured
		opts.Conns, opts.StreamURL, opts.Store, opts.CacheRepositories, opts.RepositoryRenames = listener, address, st, cached, renames
		opts.LaunchersClosed = listener.Closed()
		opts.ProjectReleaseHolds = held
		opts.RoleApps = roleApps
		opts.KeptPodStart = keptPodStart(st, opts.Project)
		opts.VolumeReported = reports.report
		opts.LeakCheck = leakCheckSource(apps, githubAPI, opts.LeakCheckSetting)
		if leakCheckBuilt != nil {
			leakCheckBuilt(opts.LeakCheck)
		}
		opts.MemoryGuardKilled = kills.killed
		opts.ControllerMemoryGuardKilled = kills.controllerKilled
		if apps != nil {
			if err := implementLeases(&opts, apps, serving); err != nil {
				return nil, err
			}
			opts.GitHubBundles = appauth.GitHubBundles(apps, served, renames, installed, left, opts.RoleApps, opts.Log)
			opts.GitHubRepositoryCredential = appauth.GitHubRepositoryCredential(apps, serving)
			opts.ControllerCredential = launchReads.ControllerCredential(apps, served, renames, installed, left, opts.Log)
			opts.GitHubDirs = func(repo ghrepo.Repository, roles []appauth.AppRole) []string {
				return appauth.GitHubDirs(served, renames, installed, left, roles, repo)
			}
		}
		rt, err := sandbox.New(ctx, rc, opts)
		if err != nil {
			return nil, err
		}
		listener.SetLauncherResolver(rt.LauncherResolver())
		return rt, nil
	}
}

func keptPodStart(st *store.Store, project string) runtime.KeptPodStart {
	return func(ctx context.Context, issue, podUID string, keptSince time.Time) error {
		return st.StartKeptPod(ctx, project, issue, podUID, keptSince)
	}
}

type memoryGuardKills struct {
	pool     *store.Pool
	handlers []intake.Handler
}

var errMemoryGuardKillsUnbound = errors.New("the daemon's memory guard kill holder was never bound to the workflow " +
	"(daemon.go, plan.memoryGuardKills.bind), so this report cannot be applied until it is bound")

func (m *memoryGuardKills) bind(pool *store.Pool, handlers []intake.Handler) {
	m.pool, m.handlers = pool, handlers
}

func (m *memoryGuardKills) killed(ctx context.Context, issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
	return m.apply(ctx, report, intake.MemoryGuardKill{Issue: issue, Token: token, PodUID: podUID, Report: report}, issue, podUID)
}

func (m *memoryGuardKills) controllerKilled(ctx context.Context, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error {
	return m.apply(ctx, report, intake.ControllerMemoryGuardKill{Token: token, PodUID: podUID, Report: report}, "the controller", podUID)
}

func (m *memoryGuardKills) apply(ctx context.Context, report shimwire.LauncherMemoryKill, fact intake.Fact, owner, podUID string) error {
	if m.pool == nil || len(m.handlers) == 0 {
		return errMemoryGuardKillsUnbound
	}
	if _, err := intake.ApplyFact(pg.Worker(ctx, pg.ClassSupervise), m.pool, "launcher", memoryGuardKillEventID(report), fact, m.handlers...); err != nil {
		return fmt.Errorf("apply the memory guard's kill of pid %d in %s's pod %s: %w", report.PID, owner, podUID, err)
	}
	return nil
}

func memoryGuardKillEventID(report shimwire.LauncherMemoryKill) string {
	return fmt.Sprintf("memory-guard-kill:%s:%d", report.Guard, report.Sequence)
}

type volumeTrimReports struct {
	pool     *store.Pool
	handlers []intake.Handler
}

var errVolumeReportsUnbound = errors.New("the daemon's volume report holder was never bound to the workflow " +
	"(daemon.go, plan.volumeReports.bind), so this report and every later one is dropped")

func (v *volumeTrimReports) bind(pool *store.Pool, handlers []intake.Handler) {
	v.pool, v.handlers = pool, handlers
}

func (v *volumeTrimReports) report(ctx context.Context, issue, podUID string, report shimwire.LauncherVolumeReport) error {
	if v.pool == nil || len(v.handlers) == 0 {
		return errVolumeReportsUnbound
	}
	fact := intake.VolumeNearFull{Issue: issue, PodUID: podUID, Report: record.VolumeNearFull{
		Trimmer: report.Trimmer, Episode: report.Episode, RaisedBy: report.RaisedBy,
		UsedBytes: report.UsedBytes, FreeBytes: report.FreeBytes, FreedBytes: report.FreedBytes,
		StopReason: report.StopReason, RefusedReads: report.RefusedReads, RefusedReadsOmitted: report.RefusedReadsOmitted,
		Sizes: volumeSizes(report.Sizes), SizesOmitted: report.SizesOmitted,
		SizesAt: report.SizesAt, SizesPartial: report.SizesPartial,
		SizesMissing: volumeMissing(report.SizesMissing), SizesMissingOmitted: report.SizesMissingOmitted,
		Faults: report.Faults, FaultsOmitted: report.FaultsOmitted, SwitchedOff: report.SwitchedOff,
	}}
	eventID := fmt.Sprintf("volume-near-full:%s:%s:%s:%d:%s", issue, podUID, report.Trimmer, report.Episode, rand.Text())
	if _, err := intake.ApplyFact(pg.Worker(ctx, pg.ClassSupervise), v.pool, "launcher", eventID, fact, v.handlers...); err != nil {
		return fmt.Errorf("apply the volume report of %s's pod %s: %w", issue, podUID, err)
	}
	return nil
}

func volumeSizes(sizes []shimwire.LauncherVolumeSize) []record.VolumeSize {
	if len(sizes) == 0 {
		return nil
	}
	kept := make([]record.VolumeSize, 0, len(sizes))
	for _, size := range sizes {
		kept = append(kept, record.VolumeSize{Path: size.Path, Bytes: size.Bytes,
			BytesOverHour: size.BytesOverHour, BytesOverDay: size.BytesOverDay,
			Refused: size.Refused, Refusals: size.Refusals, HardLinkLimitReached: size.HardLinkLimitReached})
	}
	return kept
}

func volumeMissing(missing []shimwire.LauncherVolumeMissing) []record.VolumeMissing {
	if len(missing) == 0 {
		return nil
	}
	kept := make([]record.VolumeMissing, 0, len(missing))
	for _, one := range missing {
		kept = append(kept, record.VolumeMissing{Path: one.Path, Reason: one.Reason})
	}
	return kept
}

type implementTokens struct {
	apps    appauth.Tokens
	serving func(ghrepo.Repository) ghrepo.Repository
}

func newImplementTokens(apps appauth.Tokens, serving func(ghrepo.Repository) ghrepo.Repository) *implementTokens {
	return &implementTokens{apps: apps, serving: serving}
}

func (t *implementTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	if t.serving != nil {
		repo = t.serving(repo)
	}
	lease, err := t.apps.ReadToken(ctx, appauth.Implement, repo.Owner())
	if err != nil {
		return "", err
	}
	return lease.Token, nil
}

func implementLeases(opts *sandbox.Options, apps appauth.Tokens, serving func(ghrepo.Repository) ghrepo.Repository) error {
	tokens := newImplementTokens(apps, serving)
	originTips, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: opts.GitBaseURL}, opts.GitCA, tokens.Token)
	if err != nil {
		return fmt.Errorf("the reader of origin's refs: %w", err)
	}
	opts.Tokens, opts.OriginTips = tokens, originTips
	return nil
}

func leakCheckSource(apps appauth.Tokens, githubAPI string, setting leakguard.Setting) sandbox.LeakCheckReader {
	if apps == nil || !setting.Configured() {
		return nil
	}
	repository := setting.Repository
	source := &leakguard.Source{Repository: repository, Token: leakCheckToken(apps, repository), API: githubAPI}
	if forgetter, ok := apps.(appauth.Forgetter); ok {
		source.Forget = func() { forgetter.Forget(appauth.Implement, repository.Owner()) }
	}
	return source
}

func leakCheckToken(apps appauth.Tokens, repository ghrepo.Repository) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		lease, err := apps.ReadToken(ctx, appauth.Implement, repository.Owner())
		switch {
		case err == nil:
			return lease.Token, nil
		case appauth.NarrowingRefused(err):
			return "", fmt.Errorf("GitHub refused the daemon's implement App the reading permissions on %s, and the daemon reads %s with no wider token: %w", repository.Owner(), repository, err)
		default:
			return "", fmt.Errorf("the daemon could not mint its read-only token for %s: %w", repository, err)
		}
	}
}

type launchMarks struct {
	queue   func(context.Context, ...runtime.GatewayClassTarget) error
	log     *slog.Logger
	mu      sync.Mutex
	pending map[runtime.GatewayClassTarget]struct{}
	order   []runtime.GatewayClassTarget
	closed  bool
	ready   chan struct{}
}

const (
	launchMarksTry   = 10 * time.Second
	launchMarksPause = time.Second
)

func (m *launchMarks) bind(ctx context.Context, queue func(context.Context, ...runtime.GatewayClassTarget) error, log *slog.Logger) (stop func()) {
	m.queue, m.log = queue, log
	m.pending = map[runtime.GatewayClassTarget]struct{}{}
	m.ready = make(chan struct{}, 1)
	draining, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.drain(draining)
	}()
	return sync.OnceFunc(func() {
		m.close()
		cancel()
		<-done
	})
}

func (m *launchMarks) refused(_ context.Context, target runtime.GatewayClassTarget) {
	if m.queue == nil {
		slog.Default().Error("daemon: the gateway-class write a launch could not make was not queued: the holder of the launch's word was never bound to the workflow (daemon.go, plan.launchMarks.bind)",
			"issue", target.Issue, "controller", target.Controller, "uid", target.SandboxUID)
		return
	}
	m.mu.Lock()
	closed := m.closed
	if !closed {
		if _, waiting := m.pending[target]; !waiting {
			m.pending[target] = struct{}{}
			m.order = append(m.order, target)
		}
	}
	m.mu.Unlock()
	if closed {
		m.drop(target)
		return
	}
	select {
	case m.ready <- struct{}{}:
	default:
	}
}

func (m *launchMarks) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}

func (m *launchMarks) next() (runtime.GatewayClassTarget, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.order) == 0 {
		return runtime.GatewayClassTarget{}, false
	}
	target := m.order[0]
	m.order = m.order[1:]
	delete(m.pending, target)
	return target, true
}

func (m *launchMarks) drain(ctx context.Context) {
	defer m.dropPending()
	defer m.close()
	for {
		target, ok := m.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-m.ready:
				continue
			}
		}
		for {
			attempt, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), launchMarksTry)
			err := m.queue(attempt, target)
			cancel()
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				m.drop(target)
				return
			}
			m.log.Warn("daemon: the gateway-class write a launch could not make is not queued yet; trying again",
				"issue", target.Issue, "controller", target.Controller, "uid", target.SandboxUID, "error", err)
			select {
			case <-ctx.Done():
				m.drop(target)
				return
			case <-time.After(launchMarksPause):
			}
		}
	}
}

func (m *launchMarks) dropPending() {
	for {
		target, ok := m.next()
		if !ok {
			return
		}
		m.drop(target)
	}
}

func (m *launchMarks) drop(target runtime.GatewayClassTarget) {
	m.log.Error("daemon: the gateway-class write a launch could not make was not queued; the daemon's next start finds the mark among its differences",
		"issue", target.Issue, "controller", target.Controller, "uid", target.SandboxUID)
}
