package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type Settings struct {
	Project                                 string                     `json:"project"`
	Port                                    int                        `json:"port"`
	Bind                                    string                     `json:"bind"`
	AdvertiseHost                           string                     `json:"advertise_host,omitempty"`
	StateDir                                string                     `json:"state_dir"`
	Runtime                                 RuntimeSettings            `json:"runtime"`
	AdmissionCap                            int                        `json:"admission_cap"`
	AdmissionP0Bound                        *int                       `json:"admission_p0_bound,omitempty"`
	DaemonURL                               string                     `json:"daemon_url"`
	WorkerStreamPort                        int                        `json:"worker_stream_port"`
	OmpInvocation                           string                     `json:"omp_invocation,omitempty"`
	OmpLaunchPrefix                         []string                   `json:"omp_launch_prefix"`
	ProviderKeys                            []string                   `json:"provider_keys"`
	Instructions                            string                     `json:"instructions,omitempty"`
	PlanGuidance                            string                     `json:"plan_guidance,omitempty"`
	PrivateNameRulesFile                    string                     `json:"private_name_rules_file,omitempty"`
	WorkerBootTimeoutSeconds                int                        `json:"worker_boot_timeout_seconds"`
	WorkerRPCTimeoutSeconds                 int                        `json:"worker_rpc_timeout_seconds"`
	WorkerStopTimeoutSeconds                int                        `json:"worker_stop_timeout_seconds"`
	TreeStopTimeoutSeconds                  int                        `json:"tree_stop_timeout_seconds"`
	SlowCommandTimeoutSeconds               int                        `json:"slow_command_timeout_seconds"`
	ProbeIntervalSeconds                    int                        `json:"probe_interval_seconds"`
	ControllerWakeIntervalSeconds           int                        `json:"controller_wake_interval_seconds"`
	WorkerBootRegistrationDeadlineIntervals int                        `json:"worker_boot_registration_deadline_intervals"`
	LaunchFailureLimit                      int                        `json:"launch_failure_limit"`
	PromptFailureLimit                      int                        `json:"prompt_failure_limit"`
	PromptRetireLimit                       int                        `json:"prompt_retire_limit"`
	WorkerWakesPerMinute                    int                        `json:"worker_wakes_per_minute"`
	WorkerWakeBurst                         int                        `json:"worker_wake_burst"`
	EnvoyURL                                string                     `json:"envoy_url"`
	NatsURLs                                []string                   `json:"nats_urls"`
	DispatchURL                             string                     `json:"dispatch_url,omitempty"`
	DispatchTokenBroker                     bool                       `json:"dispatch_token_broker,omitempty"`
	BlockerMergeEndsWait                    bool                       `json:"blocker_merge_ends_wait,omitempty"`
	Projects                                map[string]ProjectSettings `json:"projects"`
	Gates                                   GatesSettings              `json:"gates"`
	GitHubApps                              *GitHubAppsSettings        `json:"github_apps,omitempty"`
	LingerHours                             float64                    `json:"linger_hours"`
	ProductionCheckHours                    float64                    `json:"production_check_hours"`
	PodUpdateGraceMinutes                   float64                    `json:"pod_update_grace_minutes"`
	StalledTreeNoticeHours                  float64                    `json:"stalled_tree_notice_hours"`
	WorkerSilenceMinutes                    float64                    `json:"worker_silence_minutes"`
	WorkerBackgroundHours                   float64                    `json:"worker_background_hours"`
	PodUpdateMaxOpenRounds                  *int                       `json:"pod_update_max_open_rounds"`
	PodUpdateRoundsPerMinute                *int                       `json:"pod_update_rounds_per_minute"`
	Controller                              config.ControllerLaunch    `json:"controller"`
	ControllerTurnBoundMinutes              float64                    `json:"controller_turn_bound_minutes"`
	ControllerSessionMaxAgeHours            float64                    `json:"controller_session_max_age_hours"`
	ConsumerNames                           consumernames.Mode         `json:"consumer_names"`
	Capabilities                            CapabilitiesSettings       `json:"capabilities"`
	WorkerBackends                          map[string]string          `json:"worker_backends"`
	RoleConfigFiles                         map[string][]string        `json:"role_config_files"`
	RolePromptFiles                         map[string]string          `json:"role_prompt_files,omitempty"`
	Models                                  []string                   `json:"models,omitempty"`
	WorkerStallBackstopHours                map[string]float64         `json:"worker_stall_backstop_hours,omitempty"`
	RepositoryRenames                       []RepositoryRenameSettings `json:"repository_renames"`
	Hooks                                   []HookSettings             `json:"hooks"`
	RoleTypes                               []string                   `json:"role_types,omitempty"`
	maxFixAttemptsShown                     bool
	reviewRoundCapShown                     bool
}

func (s Settings) MarshalJSON() ([]byte, error) {
	type wire Settings
	type standIn struct {
		wire
		MaxFixAttempts *int `json:"max_fix_attempts,omitempty"`
		ReviewRoundCap *int `json:"review_round_cap,omitempty"`
	}
	out := standIn{wire: wire(s)}
	if s.maxFixAttemptsShown {
		maxFixAttempts := maxFixAttemptsStandIn
		out.MaxFixAttempts = &maxFixAttempts
	}
	if s.reviewRoundCapShown {
		reviewRoundCap := reviewRoundCapStandIn
		out.ReviewRoundCap = &reviewRoundCap
	}
	return json.Marshal(out)
}

type RuntimeSettings struct {
	Name       string              `json:"name"`
	Kubernetes *KubernetesSettings `json:"kubernetes,omitempty"`
	Tmux       *TmuxSettings       `json:"tmux,omitempty"`
}

type TmuxSettings struct {
	PaneEnv       []string `json:"pane_env"`
	PiConfigFiles []string `json:"pi_config_files"`
	TakeOver      string   `json:"take_over,omitempty"`
}

type KubernetesSettings struct {
	Namespace              string                  `json:"namespace"`
	Image                  string                  `json:"image"`
	StorageClass           string                  `json:"storage_class"`
	IssueVolume            string                  `json:"issue_volume"`
	Scheduling             SchedulingSettings      `json:"scheduling"`
	Resources              PodResourcesSettings    `json:"resources"`
	SessionStore           string                  `json:"session_store"`
	CaptureSessionEvidence bool                    `json:"capture_session_evidence,omitempty"`
	AgentSecrets           *AgentSecretsSettings   `json:"agent_secrets,omitempty"`
	Plugins                *PluginsSettings        `json:"plugins,omitempty"`
	Setup                  []string                `json:"setup"`
	TestPostgres           bool                    `json:"test_postgres"`
	TestPostgresDisk       string                  `json:"test_postgres_disk,omitempty"`
	RepositoryCache        RepositoryCacheSettings `json:"repository_cache"`
	IdleRelease            IdleReleaseSettings     `json:"idle_release"`
	MemoryGuard            MemoryGuardSettings     `json:"memory_guard"`
	VolumeTrim             VolumeTrimSettings      `json:"volume_trim"`
	Sandbox                SandboxSettings         `json:"sandbox"`
}

type SandboxSettings struct {
	Type         string           `json:"type"`
	CanaryIssues []string         `json:"canary_issues"`
	MicroVM      *MicroVMSettings `json:"microvm,omitempty"`
}

type MicroVMSettings struct {
	ComputeClass  string            `json:"compute_class,omitempty"`
	RuntimeClass  string            `json:"runtime_class"`
	DefaultMemory int               `json:"default_memory"`
	StorageClass  string            `json:"storage_class"`
	KeepVolume    bool              `json:"keep_volume"`
	Metadata      *MetadataSettings `json:"metadata,omitempty"`
}

type MetadataSettings struct {
	WorkloadPool     string `json:"workload_pool"`
	IdentityProvider string `json:"identity_provider"`
}

type IdleReleaseSettings struct {
	IdleMinutes     int `json:"idle_minutes"`
	BackstopMinutes int `json:"backstop_minutes"`
}

type MemoryGuardSettings struct {
	IssuePods     MemoryGuardPodSettings `json:"issue_pods"`
	ControllerPod MemoryGuardPodSettings `json:"controller_pod"`
}

type MemoryGuardPodSettings struct {
	Enabled              bool `json:"enabled"`
	ActPercent           int  `json:"act_percent"`
	FloorPercent         int  `json:"floor_percent"`
	WaitSeconds          int  `json:"wait_seconds"`
	IntervalMilliseconds int  `json:"interval_milliseconds"`
}

type VolumeTrimSettings struct {
	Enabled         bool `json:"enabled"`
	HighPercent     int  `json:"high_percent"`
	LowPercent      int  `json:"low_percent"`
	MinAgeMinutes   int  `json:"min_age_minutes"`
	IntervalSeconds int  `json:"interval_seconds"`
}

type SchedulingSettings struct {
	NodeSelector  map[string]string    `json:"node_selector"`
	Tolerations   []TolerationSettings `json:"tolerations"`
	PriorityClass string               `json:"priority_class,omitempty"`
}

type TolerationSettings struct {
	Key      string `json:"key"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect"`
}

type PodResourcesSettings struct {
	Issue      ReservationSettings `json:"issue"`
	Controller ReservationSettings `json:"controller"`
}

type ReservationSettings struct {
	CPU                     string `json:"cpu"`
	CPURequest              string `json:"cpu_request"`
	Memory                  string `json:"memory"`
	MemoryRequest           string `json:"memory_request"`
	EphemeralStorage        string `json:"ephemeral_storage"`
	EphemeralStorageRequest string `json:"ephemeral_storage_request"`
}

type RepositoryCacheSettings struct {
	Volume         string              `json:"volume"`
	RefreshMinutes int                 `json:"refresh_minutes"`
	RetainHours    int                 `json:"retain_hours"`
	Resources      ReservationSettings `json:"resources"`
}

type AgentSecretsSettings struct {
	URL                string `json:"url"`
	Audience           string `json:"audience"`
	TokenExpirySeconds int    `json:"token_expiry_seconds"`
	ExchangeAudience   string `json:"exchange_audience,omitempty"`
}

type PluginsSettings struct {
	PiLegion string `json:"pi_legion"`
	PiEnvoy  string `json:"pi_envoy"`
}

type ProjectSettings struct {
	SlackChannels   []string             `json:"slack_channels"`
	Memory          MemorySettings       `json:"memory"`
	Experiments     []ExperimentSettings `json:"experiments"`
	ProductionCheck string               `json:"production_check"`
	DefaultSteps    []string             `json:"default_steps"`
	Deploys         []DeploySettings     `json:"deploys"`
}

func (p ProjectSettings) DeclaredExperiments(key string) []config.Experiment {
	project := config.Project{
		Memory: config.Memory{
			Mode:             p.Memory.Mode,
			ConfigFiles:      p.Memory.ConfigFiles,
			InstructionsPath: p.Memory.Instructions,
		},
		Experiments: make([]config.Experiment, 0, len(p.Experiments)),
	}
	for _, experiment := range p.Experiments {
		declared := config.Experiment{
			Name: experiment.Name, Mode: experiment.Mode, Unit: experiment.Unit, Roles: experiment.Roles, OnVariant: experiment.OnVariant,
			Variants: make([]config.Variant, 0, len(experiment.Variants)),
		}
		for _, variant := range experiment.Variants {
			declared.Variants = append(declared.Variants, config.Variant{Name: variant.Name, Weight: variant.Weight,
				ConfigFiles: variant.ConfigFiles, InstructionsPath: variant.Instructions, Plan: config.PlanGroup(variant.Plan)})
		}
		project.Experiments = append(project.Experiments, declared)
	}
	return project.ExperimentsDeclared("projects." + key)
}

type MemorySettings struct {
	Mode         config.ExperimentMode `json:"mode,omitempty"`
	ConfigFiles  []string              `json:"config_files"`
	Instructions string                `json:"instructions,omitempty"`
}

type ExperimentSettings struct {
	Name      string                `json:"name"`
	Mode      config.ExperimentMode `json:"mode"`
	Unit      config.ExperimentUnit `json:"unit"`
	Roles     []claim.Role          `json:"roles,omitempty"`
	OnVariant string                `json:"on_variant,omitempty"`
	Variants  []VariantSettings     `json:"variants"`
}

type VariantSettings struct {
	Name         string   `json:"name"`
	Weight       int      `json:"weight"`
	ConfigFiles  []string `json:"config_files"`
	Instructions string   `json:"instructions,omitempty"`
	Plan         string   `json:"plan,omitempty"`
}

type DeploySettings struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Step     string `json:"step"`
}

type RepositoryRenameSettings struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type GatesSettings struct {
	Design []record.DesignStep `json:"design"`
}

type GitHubAppsSettings struct {
	Implement GitHubAppSettings `json:"implement"`
	Review    GitHubAppSettings `json:"review"`
}

type GitHubAppSettings struct {
	AppID         string            `json:"app_id"`
	Installations map[string]string `json:"installations"`
}

type CapabilitiesSettings struct {
	Decided map[string]string `json:"decided"`
}

type HookSettings struct {
	Name       string   `json:"name"`
	On         string   `json:"on"`
	Moves      []string `json:"moves"`
	Every      int      `json:"every"`
	Roles      []string `json:"roles"`
	PromptFile string   `json:"prompt_file,omitempty"`
}

func SettingsOf(cfg config.Config) Settings {
	settings := Settings{
		Project:                                 cfg.Project,
		Port:                                    cfg.Port,
		Bind:                                    cfg.Bind,
		AdvertiseHost:                           cfg.AdvertiseHost,
		StateDir:                                cfg.StateDir,
		Runtime:                                 RuntimeSettings{Name: cfg.Runtime.Name, Kubernetes: kubernetesSettingsOf(cfg.Runtime.Kubernetes), Tmux: tmuxSettingsOf(cfg.Runtime.Tmux)},
		AdmissionCap:                            cfg.AdmissionCap,
		AdmissionP0Bound:                        cfg.AdmissionP0Bound,
		DaemonURL:                               endpointOf(cfg.DaemonURL),
		WorkerStreamPort:                        cfg.WorkerStreamPort,
		OmpInvocation:                           cfg.OmpInvocation,
		OmpLaunchPrefix:                         stringsOf(omplaunch.PrefixShown(cfg.OmpLaunchPrefix)),
		ProviderKeys:                            make([]string, len(cfg.ProviderKeys)),
		Instructions:                            cfg.InstructionsPath,
		PlanGuidance:                            cfg.PlanGuidancePath,
		PrivateNameRulesFile:                    cfg.PrivateNameRulesFile,
		WorkerBootTimeoutSeconds:                seconds(cfg.WorkerBootTimeout),
		WorkerRPCTimeoutSeconds:                 seconds(cfg.WorkerRPCTimeout),
		WorkerStopTimeoutSeconds:                seconds(cfg.WorkerStopTimeout),
		TreeStopTimeoutSeconds:                  seconds(cfg.TreeStopTimeout),
		SlowCommandTimeoutSeconds:               seconds(cfg.SlowCommandTimeout),
		ProbeIntervalSeconds:                    seconds(cfg.ProbeInterval),
		ControllerWakeIntervalSeconds:           seconds(cfg.ControllerWakeInterval),
		WorkerBootRegistrationDeadlineIntervals: cfg.WorkerBootRegistrationDeadlineIntervals,
		LaunchFailureLimit:                      cfg.LaunchFailureLimit,
		PromptFailureLimit:                      cfg.PromptFailureLimit,
		PromptRetireLimit:                       cfg.PromptRetireLimit,
		WorkerWakesPerMinute:                    cfg.WorkerWakesPerMinute,
		WorkerWakeBurst:                         cfg.WorkerWakeBurst,
		EnvoyURL:                                endpointOf(cfg.EnvoyURL),
		NatsURLs:                                make([]string, len(cfg.NatsURLs)),
		DispatchURL:                             endpointOf(cfg.DispatchURL),
		DispatchTokenBroker:                     cfg.DispatchTokenBroker,
		BlockerMergeEndsWait:                    cfg.BlockerMergeEndsWait,
		Projects:                                make(map[string]ProjectSettings, len(cfg.Projects)),
		Gates:                                   GatesSettings{Design: append([]record.DesignStep{}, cfg.Gates.Steps()...)},
		LingerHours:                             cfg.Linger.Hours(),
		ProductionCheckHours:                    cfg.ProductionCheckBound.Hours(),
		PodUpdateGraceMinutes:                   cfg.PodUpdateGrace.Minutes(),
		StalledTreeNoticeHours:                  cfg.StalledTreeNotice.Hours(),
		WorkerSilenceMinutes:                    cfg.WorkerSilence.Minutes(),
		WorkerBackgroundHours:                   cfg.WorkerBackground.Hours(),
		PodUpdateMaxOpenRounds:                  cfg.PodUpdateMaxOpenRounds,
		PodUpdateRoundsPerMinute:                cfg.PodUpdateRoundsPerMinute,
		Controller:                              cfg.ControllerLaunch,
		ControllerTurnBoundMinutes:              cfg.ControllerTurnBound.Minutes(),
		ControllerSessionMaxAgeHours:            cfg.ControllerSessionMaxAge.Hours(),
		ConsumerNames:                           cfg.ConsumerNames,
		Capabilities:                            CapabilitiesSettings{Decided: make(map[string]string, len(cfg.Capabilities.Decided))},
		WorkerBackends:                          make(map[string]string, len(cfg.WorkerBackends)),
		RoleConfigFiles:                         make(map[string][]string, len(cfg.RoleConfigFiles)),
		Models:                                  cfg.ModelsShown(),
		RepositoryRenames:                       repositoryRenamesOf(cfg.RepositoryRenames),
		Hooks:                                   hooksSettingsOf(cfg.Hooks),
	}
	for i, key := range cfg.ProviderKeys {
		settings.ProviderKeys[i] = key.Env
		if redact.TokenShaped(key.Env) {
			settings.ProviderKeys[i] = fmt.Sprintf("provider_keys entry %d", i+1)
		}
	}
	for i, raw := range cfg.NatsURLs {
		settings.NatsURLs[i] = endpointOf(raw)
	}
	for key, project := range cfg.Projects {
		entry := ProjectSettings{
			SlackChannels: stringsOf(project.SlackChannels),
			Memory: MemorySettings{
				Mode:         project.Memory.Mode,
				ConfigFiles:  stringsOf(project.Memory.ConfigFiles),
				Instructions: project.Memory.InstructionsPath,
			},
			Experiments:     experimentsOf(project.Experiments),
			ProductionCheck: project.ProductionCheckWord(),
			DefaultSteps:    plan.Written(project.RunsByDefault()),
			Deploys:         []DeploySettings{},
		}
		settings.Projects[key] = entry
	}
	if apps := cfg.GitHubApps; apps.Implement.AppID != "" || apps.Review.AppID != "" {
		settings.GitHubApps = &GitHubAppsSettings{Implement: gitHubAppSettingsOf(apps.Implement), Review: gitHubAppSettingsOf(apps.Review)}
	}
	for name, reason := range cfg.Capabilities.Decided {
		settings.Capabilities.Decided[string(name)] = reason
	}
	for role, backend := range cfg.WorkerBackends {
		settings.WorkerBackends[string(role)] = string(backend)
	}
	for role, files := range cfg.RoleConfigFiles {
		settings.RoleConfigFiles[string(role)] = stringsOf(files)
	}
	if len(cfg.RolePromptFiles) > 0 {
		settings.RolePromptFiles = make(map[string]string, len(cfg.RolePromptFiles))
		for role, file := range cfg.RolePromptFiles {
			settings.RolePromptFiles[string(role)] = file.PathShown(role)
		}
	}
	for role, bound := range cfg.WorkerStallBackstops {
		if settings.WorkerStallBackstopHours == nil {
			settings.WorkerStallBackstopHours = make(map[string]float64, len(cfg.WorkerStallBackstops))
		}
		settings.WorkerStallBackstopHours[string(role)] = bound.Hours()
	}
	for _, roleType := range cfg.RoleTypes {
		settings.RoleTypes = append(settings.RoleTypes, string(roleType))
	}
	return settings
}

func repositoryRenamesOf(renames ghrepo.Renames) []RepositoryRenameSettings {
	pairs := renames.Pairs()
	settings := make([]RepositoryRenameSettings, len(pairs))
	for i, pair := range pairs {
		settings[i] = RepositoryRenameSettings{From: pair.From.String(), To: pair.To.String()}
	}
	return settings
}

func hooksSettingsOf(hooks []config.Hook) []HookSettings {
	settings := make([]HookSettings, len(hooks))
	for i, hook := range hooks {
		moves := stringsOf(hook.Moves)
		if len(moves) == 0 {
			moves = []string{"any"}
		}
		roles := make([]string, len(hook.Roles))
		for j, role := range hook.Roles {
			roles[j] = string(role)
		}
		settings[i] = HookSettings{
			Name:       hook.Name,
			On:         hook.On,
			Moves:      moves,
			Every:      hook.Every,
			Roles:      roles,
			PromptFile: hook.PromptFile,
		}
	}
	return settings
}

func tmuxSettingsOf(block *config.Tmux) *TmuxSettings {
	if block == nil {
		return nil
	}
	return &TmuxSettings{PaneEnv: stringsOf(slices.Sorted(maps.Keys(block.PaneEnv))), PiConfigFiles: stringsOf(block.PiConfigFiles), TakeOver: block.TakeOver}
}

func kubernetesSettingsOf(block *config.Kubernetes) *KubernetesSettings {
	if block == nil {
		return nil
	}
	settings := &KubernetesSettings{
		Namespace:    block.Namespace,
		Image:        block.Image,
		StorageClass: block.StorageClass,
		IssueVolume:  block.IssueVolume,
		Scheduling: SchedulingSettings{
			NodeSelector:  make(map[string]string, len(block.Scheduling.NodeSelector)),
			Tolerations:   make([]TolerationSettings, len(block.Scheduling.Tolerations)),
			PriorityClass: block.Scheduling.PriorityClass,
		},
		Resources: PodResourcesSettings{
			Issue:      reservationSettingsOf(block.Resources.Issue),
			Controller: reservationSettingsOf(block.Resources.Controller),
		},
		SessionStore:           string(block.SessionStore.Kind),
		CaptureSessionEvidence: block.CaptureSessionEvidence,
		Setup:                  stringsOf(block.Setup),
		TestPostgres:           block.TestPostgres,
		TestPostgresDisk:       block.TestPostgresDisk,
		RepositoryCache: RepositoryCacheSettings{
			Volume:         block.RepositoryCache.Volume,
			RefreshMinutes: block.RepositoryCache.RefreshMinutes,
			RetainHours:    block.RepositoryCache.RetainHours,
			Resources:      reservationSettingsOf(block.RepositoryCache.Resources),
		},
		IdleRelease: IdleReleaseSettings{
			IdleMinutes:     block.IdleRelease.IdleMinutes,
			BackstopMinutes: block.IdleRelease.BackstopMinutes,
		},
		Sandbox: SandboxSettings{
			Type:         string(block.Sandbox.Type),
			CanaryIssues: stringsOf(block.Sandbox.CanaryIssues),
		},
		MemoryGuard: MemoryGuardSettings{
			IssuePods:     memoryGuardPodSettingsOf(block.MemoryGuard.IssuePods),
			ControllerPod: memoryGuardPodSettingsOf(block.MemoryGuard.ControllerPod),
		},
		VolumeTrim: VolumeTrimSettings{
			Enabled:         block.VolumeTrim.Enabled,
			HighPercent:     block.VolumeTrim.HighPercent,
			LowPercent:      block.VolumeTrim.LowPercent,
			MinAgeMinutes:   block.VolumeTrim.MinAgeMinutes,
			IntervalSeconds: block.VolumeTrim.IntervalSeconds,
		},
	}
	maps.Copy(settings.Scheduling.NodeSelector, block.Scheduling.NodeSelector)
	for i, toleration := range block.Scheduling.Tolerations {
		settings.Scheduling.Tolerations[i] = TolerationSettings{Key: toleration.Key, Operator: toleration.Operator, Value: toleration.Value, Effect: toleration.Effect}
	}
	if broker := block.AgentSecrets; broker != nil {
		settings.AgentSecrets = &AgentSecretsSettings{URL: broker.URL, Audience: broker.Audience, TokenExpirySeconds: broker.TokenExpirySeconds, ExchangeAudience: broker.ExchangeAudience}
	}
	if plugins := block.Plugins; plugins != nil {
		settings.Plugins = &PluginsSettings{PiLegion: PluginSourceOf(plugins.PiLegion), PiEnvoy: PluginSourceOf(plugins.PiEnvoy)}
	}
	if microVM := block.Sandbox.MicroVM; microVM != nil {
		settings.Sandbox.MicroVM = &MicroVMSettings{
			ComputeClass: microVM.ComputeClass, RuntimeClass: microVM.RuntimeClass, DefaultMemory: microVM.DefaultMemory,
			StorageClass: microVM.StorageClass, KeepVolume: microVM.KeepVolume,
		}
		if metadata := microVM.Metadata; metadata != nil {
			settings.Sandbox.MicroVM.Metadata = &MetadataSettings{WorkloadPool: metadata.WorkloadPool, IdentityProvider: metadata.IdentityProvider}
		}
	}
	return settings
}

func reservationSettingsOf(reservation config.Reservation) ReservationSettings {
	return ReservationSettings{
		CPU: reservation.CPU, CPURequest: reservation.CPURequest,
		Memory: reservation.Memory, MemoryRequest: reservation.MemoryRequest,
		EphemeralStorage: reservation.EphemeralStorage, EphemeralStorageRequest: reservation.EphemeralStorageRequest,
	}
}

func memoryGuardPodSettingsOf(guard config.MemoryGuardPodConfig) MemoryGuardPodSettings {
	return MemoryGuardPodSettings{
		Enabled: guard.Enabled, ActPercent: guard.ActPercent, FloorPercent: guard.FloorPercent,
		WaitSeconds: guard.WaitSeconds, IntervalMilliseconds: guard.IntervalMilliseconds,
	}
}

func gitHubAppSettingsOf(app config.GitHubApp) GitHubAppSettings {
	settings := GitHubAppSettings{AppID: app.AppID, Installations: make(map[string]string, len(app.Installations))}
	maps.Copy(settings.Installations, app.Installations)
	return settings
}

func seconds(d time.Duration) int {
	return int(d / time.Second)
}

func stringsOf(values []string) []string {
	return append([]string{}, values...)
}

func experimentsOf(experiments []config.Experiment) []ExperimentSettings {
	declared := make([]ExperimentSettings, 0, len(experiments))
	for _, experiment := range experiments {
		entry := ExperimentSettings{
			Name: experiment.Name, Mode: experiment.Mode, Unit: experiment.Unit, Roles: slices.Clone(experiment.Roles), OnVariant: experiment.OnVariant,
			Variants: make([]VariantSettings, 0, len(experiment.Variants)),
		}
		for _, variant := range experiment.Variants {
			entry.Variants = append(entry.Variants, VariantSettings{Name: variant.Name, Weight: variant.Weight,
				ConfigFiles: stringsOf(variant.ConfigFiles), Instructions: variant.InstructionsPath, Plan: string(variant.Plan)})
		}
		declared = append(declared, entry)
	}
	return declared
}

func endpointOf(address string) string {
	if address == "" {
		return ""
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "xxxxx"
	}
	if natsurl.UserinfoPastHost(u) {
		return u.Scheme + "://" + redact.URLWithCredentials
	}
	if u.User != nil {
		return u.Scheme + "://" + redact.URLWithCredentials + u.EscapedPath()
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

func PluginSourceOf(source string) string {
	u, err := url.Parse(source)
	if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") {
		return source
	}
	if !scopedOnly(u) {
		return endpointOf(source)
	}
	if u.User != nil {
		return u.Scheme + "://" + redact.URLWithCredentials + u.EscapedPath()
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

func scopedOnly(u *url.URL) bool {
	if strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
		return false
	}
	scoped := false
	for _, segment := range strings.Split(u.Path, "/") {
		switch {
		case segment == runtime.PluginScope:
			scoped = true
		case strings.Contains(segment, "@"):
			return false
		}
	}
	return scoped
}
