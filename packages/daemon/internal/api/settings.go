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

// Settings is the daemon's resolved legion.yaml as `GET /legion/v1/state` carries it (contract
// 35): the values the daemon runs on, defaults included (a file that omits
// `worker_boot_timeout_seconds` answers 120), keyed as the file is. The route answers only a
// credential of the daemon (contract entry 20261130025255), but every registered role's own secret
// is one, beside the operator's bearer and the read-only bearer Dispatch presents and keeps what it
// reads with, so the audience is every pod of the project and Dispatch; the block therefore leaves
// out every credential, every source of one (a secretsd or Secret key, a key command) and every
// path of a file holding one, and carries only what every pod may already know. Of the strings it
// carries, the four address keys (`daemon_url`, `envoy_url`, `nats_urls`, `dispatch_url`) ride
// endpointOf, which shows one with userinfo by its scheme and `[a URL with credentials]`; a
// URL form rides it too (PluginSourceOf), losing its userinfo, query and fragment; and
// `runtime.kubernetes.agent_secrets.url` rides as written, since the loader refuses userinfo, a
// path, a query and a fragment on it. Every other string is a name, a path, a quantity or a
// version, never a URL. SettingsOf is an allowlist: it names each field it emits, and a
// `config.Config` field added without a place in settings_test.go's emitted or excluded table
// fails TestSettingsOfClassifiesEveryConfigField.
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
	Roles                                   []RoleSettings             `json:"roles,omitempty"`
	RoleTypes                               []string                   `json:"role_types,omitempty"`
	maxFixAttemptsShown                     bool
	reviewRoundCapShown                     bool
}

// MarshalJSON writes the stand-ins on the one body that carries them and leaves the keys off
// every other, as PullRequestView.MarshalJSON writes `fixAttempts`: each key is written by a
// pointer of the outer value rather than by a field of the block, so no body this contract writes
// can carry it.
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

// RuntimeSettings is `runtime`: its name, the kubernetes block under that runtime alone, and the
// tmux block when the file names one.
type RuntimeSettings struct {
	Name       string              `json:"name"`
	Kubernetes *KubernetesSettings `json:"kubernetes,omitempty"`
	Tmux       *TmuxSettings       `json:"tmux,omitempty"`
}

// TmuxSettings is the settled `runtime.tmux` block: its Oh My Pi overlays as resolved, the names
// alone of its pane variables, whose values are the operator's free text, delivered to every pane,
// and the runtime whose claims the daemon takes over (`take_over`), empty for none.
type TmuxSettings struct {
	PaneEnv       []string `json:"pane_env"`
	PiConfigFiles []string `json:"pi_config_files"`
	TakeOver      string   `json:"take_over,omitempty"`
}

// KubernetesSettings is the settled `runtime.kubernetes` block without its credential file
// (`kubeconfig`, `context`), the session store's own fields (`session_dsn_secret`, the credential
// source, and `session_database`, the instance, login and service account behind it) and the
// operator's `pod` pieces, which every pod reads from its own spec.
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

// SandboxSettings is the settled `runtime.kubernetes.sandbox`: `type` is gvisor when the file
// names none, `canary_issues` is `[]` when it names none, and `microvm` is absent when the file
// names no such block.
type SandboxSettings struct {
	Type         string           `json:"type"`
	CanaryIssues []string         `json:"canary_issues"`
	MicroVM      *MicroVMSettings `json:"microvm,omitempty"`
}

// MicroVMSettings is `runtime.kubernetes.sandbox.microvm`: the ComputeClass of the microVM pods'
// nodes, absent in a block no issue pod uses that names none; the RuntimeClass every microVM pod
// runs under, `microvm` when the block names none; the guest memory in MiB every microVM pod asks
// Kata for, 256 when the block names none; the microVM issue pods' workspace volume's class,
// `runtime.kubernetes.storage_class` when the block names none, which the controller's disk is on
// in either sandbox; whether a microVM issue pod keeps that volume, false when the block names
// none; and the metadata endpoint's two members, absent while the block names none.
type MicroVMSettings struct {
	ComputeClass  string            `json:"compute_class,omitempty"`
	RuntimeClass  string            `json:"runtime_class"`
	DefaultMemory int               `json:"default_memory"`
	StorageClass  string            `json:"storage_class"`
	KeepVolume    bool              `json:"keep_volume"`
	Metadata      *MetadataSettings `json:"metadata,omitempty"`
}

// MetadataSettings is `runtime.kubernetes.sandbox.microvm.metadata`.
type MetadataSettings struct {
	WorkloadPool     string `json:"workload_pool"`
	IdentityProvider string `json:"identity_provider"`
}

// IdleReleaseSettings is the settled `runtime.kubernetes.idle_release`. Zero `idle_minutes` is
// release switched off.
type IdleReleaseSettings struct {
	IdleMinutes     int `json:"idle_minutes"`
	BackstopMinutes int `json:"backstop_minutes"`
}

// MemoryGuardSettings is the settled `runtime.kubernetes.memory_guard`, by the kind of pod a
// guard runs in: every issue pod's, and the project controller's pod's.
type MemoryGuardSettings struct {
	IssuePods     MemoryGuardPodSettings `json:"issue_pods"`
	ControllerPod MemoryGuardPodSettings `json:"controller_pod"`
}

// MemoryGuardPodSettings is one kind of pod's settled memory guard. `enabled` false is the guard
// switched off, and the pod's launcher is then handed no settings at all.
type MemoryGuardPodSettings struct {
	Enabled              bool `json:"enabled"`
	ActPercent           int  `json:"act_percent"`
	FloorPercent         int  `json:"floor_percent"`
	WaitSeconds          int  `json:"wait_seconds"`
	IntervalMilliseconds int  `json:"interval_milliseconds"`
}

// VolumeTrimSettings is the settled `runtime.kubernetes.volume_trim`. `enabled` false is the
// trimmer switched off, and the pod's launcher is then handed no settings at all.
type VolumeTrimSettings struct {
	Enabled         bool `json:"enabled"`
	HighPercent     int  `json:"high_percent"`
	LowPercent      int  `json:"low_percent"`
	MinAgeMinutes   int  `json:"min_age_minutes"`
	IntervalSeconds int  `json:"interval_seconds"`
}

// SchedulingSettings is `runtime.kubernetes.scheduling`; the selector and the tolerations are `{}`
// and `[]` when the file sets none.
type SchedulingSettings struct {
	NodeSelector  map[string]string    `json:"node_selector"`
	Tolerations   []TolerationSettings `json:"tolerations"`
	PriorityClass string               `json:"priority_class,omitempty"`
}

// TolerationSettings is one `scheduling.tolerations` entry; Value is absent under operator Exists.
type TolerationSettings struct {
	Key      string `json:"key"`
	Operator string `json:"operator"`
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect"`
}

// PodResourcesSettings is the settled reservations of the two pods the daemon builds: every issue
// pod's, whose one container runs Legion's six workflow roles and each role of the deployment,
// and the controller's pod's.
type PodResourcesSettings struct {
	Issue      ReservationSettings `json:"issue"`
	Controller ReservationSettings `json:"controller"`
}

// ReservationSettings is one settled reservation, every field filled.
type ReservationSettings struct {
	CPU                     string `json:"cpu"`
	CPURequest              string `json:"cpu_request"`
	Memory                  string `json:"memory"`
	MemoryRequest           string `json:"memory_request"`
	EphemeralStorage        string `json:"ephemeral_storage"`
	EphemeralStorageRequest string `json:"ephemeral_storage_request"`
}

// RepositoryCacheSettings is the settled `runtime.kubernetes.repository_cache`: each repository
// cache's volume, its fetch period, how long the cache of a repository no live record names is
// kept, and its one container's reservation in a pod's shape.
type RepositoryCacheSettings struct {
	Volume         string              `json:"volume"`
	RefreshMinutes int                 `json:"refresh_minutes"`
	RetainHours    int                 `json:"retain_hours"`
	Resources      ReservationSettings `json:"resources"`
}

// AgentSecretsSettings is `runtime.kubernetes.agent_secrets` without `token_file`, the path of the
// daemon's own login token. ExchangeAudience is absent where the block names none, so a deployment
// that never set it reads exactly as before the key existed.
type AgentSecretsSettings struct {
	URL                string `json:"url"`
	Audience           string `json:"audience"`
	TokenExpirySeconds int    `json:"token_expiry_seconds"`
	ExchangeAudience   string `json:"exchange_audience,omitempty"`
}

// PluginsSettings is `runtime.kubernetes.plugins`.
type PluginsSettings struct {
	PiLegion string `json:"pi_legion"`
	PiEnvoy  string `json:"pi_envoy"`
}

// ProjectSettings is one `projects.<KEY>` entry. It names no repository the project works in: an
// issue's repository is Dispatch's resolution of it, and the state's `repositories` shows the
// repositories the live records name.
type ProjectSettings struct {
	SlackChannels   []string             `json:"slack_channels"`
	Memory          MemorySettings       `json:"memory"`
	Experiments     []ExperimentSettings `json:"experiments"`
	ProductionCheck string               `json:"production_check"`
	DefaultSteps    []string             `json:"default_steps"`
	Deploys         []DeploySettings     `json:"deploys"`
}

// DeclaredExperiments is every experiment this project declares, as the daemon's own loader
// builds the list: the `memory` block's experiment first, then the `experiments` key's own in the
// file's order (config.Project.ExperimentsDeclared, which this reverses the two keys back
// through). A project that declares `experiments.memory` writes no block, since the loader refuses
// the two together, so its `memory` experiment is one of the key's own and stands at its place in
// the file's order (config.Project.MemoryIsBlock). key
// is the project's own Dispatch key, which is the map key the settings carry this project under
// and which each arm's overlay key path begins with.
//
// The settings carry the two keys as the file writes them — the block under `memory`, the key's
// own under `experiments` — because that is what an operator reads them for, so a reader that
// must answer for every experiment the deployment draws, as `legion state` does when it counts
// each one's arms, asks here rather than writing the mapping a second time.
//
// A project whose settings carry no `memory` block and no experiment of its own declares the
// memory experiment all the same, at mode off: every tree such a project opens is drawn for it
// and recorded at no arm, so `legion state` prints that project's memory line with the arms its
// issues hold, as it printed one before any experiment was declared.
//
// The daemon serves the settings from the same configuration it declares its experiments from
// (internal/daemon's source), so this answers what that daemon drew for.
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

// MemorySettings is a project's `memory` block as the file writes it: the mode each new tree is
// drawn under, absent for a project that names no block, which is off (config.Memory.Word); the
// Oh My Pi overlays every role of a memory-group tree names after the operator's and its own, `[]`
// for a project that names none; and the one instructions file the daemon appends to such a role's
// system prompt, absent when the block names none. The paths are the operator's own file names,
// which no credential rides in.
type MemorySettings struct {
	Mode         config.ExperimentMode `json:"mode,omitempty"`
	ConfigFiles  []string              `json:"config_files"`
	Instructions string                `json:"instructions,omitempty"`
}

// ExperimentSettings is one `projects.<KEY>.experiments.<name>` block as the file writes it: the
// name it is declared under, the mode each new unit it covers is drawn under, the unit one draw
// covers, the issue roles whose launches load its arms (absent where the block names none, which
// is every issue role), the arm `on` gives every unit (absent where the block names none), and the
// arms it draws among in the file's order.
type ExperimentSettings struct {
	Name      string                `json:"name"`
	Mode      config.ExperimentMode `json:"mode"`
	Unit      config.ExperimentUnit `json:"unit"`
	Roles     []claim.Role          `json:"roles,omitempty"`
	OnVariant string                `json:"on_variant,omitempty"`
	Variants  []VariantSettings     `json:"variants"`
}

// VariantSettings is one arm of an experiment as the file writes it: its name, the weight a
// random draw gives it against its siblings, the Oh My Pi overlays each role its experiment
// reaches of a unit drawn into it names, `[]` for an arm that names none, the one instructions
// file such a role's system prompt takes, absent where the arm names none, and how the issues
// drawn into it are done (`plan`), absent where the arm names none. The paths are the operator's
// own file names, which no credential rides in, as the `memory` block's are.
type VariantSettings struct {
	Name         string   `json:"name"`
	Weight       int      `json:"weight"`
	ConfigFiles  []string `json:"config_files"`
	Instructions string   `json:"instructions,omitempty"`
	Plan         string   `json:"plan,omitempty"`
}

// DeploySettings is the shape one `projects.<KEY>.deploys` entry had while the daemon read the
// key: the repository as `<owner>/<name>`, the workflow's path and the step whose success was a
// deploy. Nothing fills it any more — the loader keeps no entry — so the list is always empty;
// the type is here so the key keeps the shape every reader of the settings knows until it goes.
type DeploySettings struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Step     string `json:"step"`
}

// RepositoryRenameSettings is one `repository_renames` entry as the file writes it: the
// repository as it was and the one it moved to, each `<owner>/<name>`.
type RepositoryRenameSettings struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// GatesSettings is `gates`. Design is the design-gate steps the deployment gates, in the order
// `gates.design` named them, and `[]` for a deployment that gates none.
type GatesSettings struct {
	Design []record.DesignStep `json:"design"`
}

// GitHubAppsSettings is `github_apps`, each App its id and installations alone: never a private
// key, nor the command or secret key it came from.
type GitHubAppsSettings struct {
	Implement GitHubAppSettings `json:"implement"`
	Review    GitHubAppSettings `json:"review"`
}

// GitHubAppSettings is one App of `github_apps`.
type GitHubAppSettings struct {
	AppID         string            `json:"app_id"`
	Installations map[string]string `json:"installations"`
}

// CapabilitiesSettings is `capabilities`: the decided capabilities with their reasons, `{}` when
// none.
type CapabilitiesSettings struct {
	Decided map[string]string `json:"decided"`
}

// HookSettings is one `hooks` entry as the state shows it: the hook's name, the event it stands
// on, the moves back it selects, how many of them fire it, the roles its words are put in front
// of, and the path those words are read from. The words themselves are never shown — neither the
// `prompt` a hook writes inline nor the text of the file `prompt_file` names — because every registered
// session reads this route, which serves the path of `instructions` rather than its text.
type HookSettings struct {
	Name       string   `json:"name"`
	On         string   `json:"on"`
	Moves      []string `json:"moves"`
	Every      int      `json:"every"`
	Roles      []string `json:"roles"`
	PromptFile string   `json:"prompt_file,omitempty"`
}

// RoleSettings is one role of `roles` as the state shows it: its name, its type, its model
// (absent where the file names none, and the key `roles.<name>.model` where it holds a token's run,
// config.Role.ModelShown, since the reader takes a token there and refuses only what config's
// modelArgument refuses), the GitHub App it names and
// the path of its prompt file. The words of the prompt are never shown, as a hook's are not
// (HookSettings).
type RoleSettings struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Model      string `json:"model,omitempty"`
	GitHubApp  string `json:"github_app"`
	PromptFile string `json:"prompt_file"`
}

// SettingsOf is cfg as the state shows it: every setting of the resolved file the audience of the
// state route may read (Settings), and no credential, credential source or credential file path.
// Of the URLs it emits, the four address keys ride endpointOf and a plugin source in
// URL form rides PluginSourceOf, so no userinfo reaches the wire; `agent_secrets.url` is the one
// URL that rides as written, which the loader has made safe by refusing userinfo, a path, a query
// and a fragment on it (internal/config/kubernetes.go, readAgentSecrets). Every slice and map it
// emits is non-nil, so the state marshals no `null` inside it.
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
	for _, role := range cfg.Roles {
		settings.Roles = append(settings.Roles, RoleSettings{
			Name: string(role.Name), Type: string(role.Type), Model: role.ModelShown(), GitHubApp: role.GitHubApp, PromptFile: role.PromptFile,
		})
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

// PluginSourceOf is one `runtime.kubernetes.plugins` source as the state shows it, and as `legion
// config check`'s plugins line and the boot's plugins log line print it. The loader
// (internal/config/kubernetes.go, readPluginSource) admits an exact version, an absolute tarball
// path, or an http(s) URL stored whole, so a private or pre-signed tarball URL carries its
// credential in userinfo or in a query (`X-Amz-Signature`): the URL form, told by the loader's own
// shape test, rides endpointOf, which masks the userinfo and drops the query and fragment; a
// version and a path carry no credential and pass through unchanged, never `xxxxx`. The one "@"
// the loader admits past a plugin URL's host is a path segment that is the plugins' scope
// (runtime.PluginScope, a registry tarball URL's `/@sjawhar/pi-legion/-/…`): such a URL keeps its
// path, where endpointOf, for which any "@" past the host is a credential's, would show the mark.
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
