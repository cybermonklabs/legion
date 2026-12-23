package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func TestTheTmuxSettingsShowTheTakeOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		block *config.Tmux
		want  string
	}{
		{&config.Tmux{TakeOver: config.TakeOverKubernetes}, `{"pane_env":[],"pi_config_files":[],"take_over":"kubernetes"}`},
		{&config.Tmux{}, `{"pane_env":[],"pi_config_files":[]}`},
	} {
		encoded, err := json.Marshal(tmuxSettingsOf(tc.block))
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != tc.want {
			t.Errorf("tmuxSettingsOf(%+v) = %s, want %s", tc.block, encoded, tc.want)
		}
	}
}

func TestTheMemoryGuardSettingsShowEachPodKindsOwnBlock(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(kubernetesSettingsOf(&config.Kubernetes{MemoryGuard: config.MemoryGuardConfig{
		IssuePods:     config.MemoryGuardPodConfig{Enabled: true, ActPercent: 80, FloorPercent: 15, WaitSeconds: 8, IntervalMilliseconds: 250},
		ControllerPod: config.MemoryGuardPodConfig{Enabled: false, ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 400},
	}}).MemoryGuard)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"issue_pods":{"enabled":true,"act_percent":80,"floor_percent":15,"wait_seconds":8,"interval_milliseconds":250},` +
		`"controller_pod":{"enabled":false,"act_percent":70,"floor_percent":20,"wait_seconds":9,"interval_milliseconds":400}}`
	if string(encoded) != want {
		t.Errorf("settings.runtime.kubernetes.memory_guard = %s, want %s", encoded, want)
	}
}

var settingsFixturePlanted = []string{
	"BEGIN", "PRIVATE KEY",
	"postgres://", "fixture-dsn-password",
	"legion:fixture-", "fixture-envoy-password", "fixture-nats-user",
	"legion:fixture-plugin-", "fixture-plugin-password", "fixture-plugin-token",
	"/var/run/legion/OPERATOR_TOKEN", "/var/run/legion/ENVOY_TOKEN", "/var/run/legion/NATS_NKEY_SEED",
	"/var/run/legion/NATS_DAEMON_NKEY_SEED", "/var/run/legion/DISPATCH_TOKEN", "/var/run/secrets/agent-secrets/token",
	"/etc/legion/kubeconfig", "legion-daemon@fixture-cluster",
	"SESSION_DSN_FIXTURE",
	"ANTHROPIC_API_KEY_FIXTURE", "GEMINI_API_KEY_FIXTURE",
	"/etc/legion-operator/overlay.yml", "operator-fixture-value",
	"operator-creds", "fixture-operator-creds", "/etc/legion-operator/creds", "fixture-operator-account",
}

var settingsForbiddenKeys = []string{
	"postgres_dsn", "private_key", "private_key_command", "private_key_secret", "token_command",
	"kubeconfig", "context", "session_dsn_secret", "session_database", "pod", "env", "volumes", "volume_mounts", "service_account", "controller_service_account",
	"prompt",
}

var settingsPathKeys = map[string]string{
	"settings.hooks[].prompt_file":     "the file a hook's words are read from, the deployment's own prose for its agents, carried as a path exactly as `instructions` is",
	"settings.private_name_rules_file": "the deployment's private-name rule file, carried as a path alone and never its rules, exactly as `instructions` is",
}

func TestSettingsOfAKubernetesConfigurationNamesEveryKeyAndNoSecret(t *testing.T) {
	t.Parallel()
	settings := SettingsOf(apifixture.LoadSettings(t, settingsFixtureFile+"role_types: [security]\nmodels: [checker-model]\n"))
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	wantTop := []string{
		"project", "port", "bind", "advertise_host", "state_dir", "runtime", "admission_cap", "admission_p0_bound", "daemon_url",
		"worker_stream_port", "omp_launch_prefix", "provider_keys", "instructions", "plan_guidance", "private_name_rules_file",
		"worker_boot_timeout_seconds", "worker_rpc_timeout_seconds", "worker_stop_timeout_seconds",
		"tree_stop_timeout_seconds", "slow_command_timeout_seconds", "probe_interval_seconds",
		"controller_wake_interval_seconds", "worker_boot_registration_deadline_intervals",
		"launch_failure_limit", "prompt_failure_limit", "prompt_retire_limit",
		"worker_wakes_per_minute", "worker_wake_burst", "envoy_url", "nats_urls",
		"dispatch_url", "projects", "gates", "github_apps", "linger_hours", "production_check_hours",
		"pod_update_grace_minutes", "stalled_tree_notice_hours", "worker_silence_minutes",
		"worker_background_hours",
		"pod_update_max_open_rounds", "pod_update_rounds_per_minute",
		"controller", "controller_turn_bound_minutes", "controller_session_max_age_hours", "consumer_names",
		"capabilities", "worker_backends", "role_config_files", "repository_renames",
		"hooks", "role_types", "models",
	}
	top := keysOf(t, encoded)
	assertKeys(t, "settings", top, wantTop)

	runtimeKeys := keysOf(t, top["runtime"])
	assertKeys(t, "settings.runtime", runtimeKeys, []string{"name", "kubernetes"})
	kubernetesKeys := keysOf(t, runtimeKeys["kubernetes"])
	assertKeys(t, "settings.runtime.kubernetes", kubernetesKeys, []string{
		"namespace", "image", "storage_class", "issue_volume", "scheduling", "resources", "session_store",
		"capture_session_evidence", "agent_secrets", "plugins", "setup", "test_postgres", "test_postgres_disk",
		"repository_cache", "idle_release", "memory_guard", "volume_trim", "sandbox",
	})
	assertKeys(t, "settings.runtime.kubernetes.volume_trim", keysOf(t, kubernetesKeys["volume_trim"]), []string{
		"enabled", "high_percent", "low_percent", "min_age_minutes", "interval_seconds",
	})
	assertKeys(t, "settings.runtime.kubernetes.idle_release", keysOf(t, kubernetesKeys["idle_release"]), []string{
		"idle_minutes", "backstop_minutes",
	})
	memoryGuardKeys := keysOf(t, kubernetesKeys["memory_guard"])
	assertKeys(t, "settings.runtime.kubernetes.memory_guard", memoryGuardKeys, []string{"issue_pods", "controller_pod"})
	for _, kind := range []string{"issue_pods", "controller_pod"} {
		assertKeys(t, "settings.runtime.kubernetes.memory_guard."+kind, keysOf(t, memoryGuardKeys[kind]), []string{
			"enabled", "act_percent", "floor_percent", "wait_seconds", "interval_milliseconds",
		})
	}
	assertKeys(t, "settings.runtime.kubernetes.repository_cache", keysOf(t, kubernetesKeys["repository_cache"]), []string{
		"volume", "refresh_minutes", "retain_hours", "resources",
	})
	apps := keysOf(t, top["github_apps"])
	assertKeys(t, "settings.github_apps", apps, []string{"implement", "review"})
	assertKeys(t, "settings.github_apps.implement", keysOf(t, apps["implement"]), []string{"app_id", "installations"})
	projects := keysOf(t, top["projects"])
	assertKeys(t, "settings.projects", projects, []string{"LEGION", "WIDGETS"})
	assertKeys(t, "settings.projects.WIDGETS", keysOf(t, projects["WIDGETS"]), []string{
		"slack_channels", "memory", "experiments", "production_check", "default_steps", "deploys",
	})
	if got := string(top["role_types"]); got != `["security"]` {
		t.Errorf("settings.role_types = %s, want [\"security\"]", got)
	}

	for _, planted := range settingsFixturePlanted {
		if !strings.Contains(settingsFixtureFile, planted) {
			t.Errorf("settingsFixturePlanted names %q, which settingsFixtureFile does not plant", planted)
		}
		if bytes.Contains(encoded, []byte(planted)) {
			t.Errorf("settings carry %q: %s", planted, encoded)
		}
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	exercised := map[string]bool{}
	for _, key := range everyKey(document, "settings") {
		if _, path := settingsPathKeys[key]; path {
			exercised[key] = true
			continue
		}
		name := key[strings.LastIndex(key, ".")+1:]
		if slices.Contains(settingsForbiddenKeys, name) || strings.HasSuffix(name, "_file") {
			t.Errorf("settings carry the key %s", key)
		}
	}
	for path := range settingsPathKeys {
		if !exercised[path] {
			t.Errorf("the fixture carries no %s, so the exemption for it is never read: set the key in settingsFixtureFile or drop the exemption", path)
		}
	}

	if bytes.Contains(encoded, []byte("null")) {
		t.Errorf("settings carry null: %s", encoded)
	}

	if want := []string{"ANTHROPIC_API_KEY", "GEMINI_API_KEY"}; !slices.Equal(settings.ProviderKeys, want) {
		t.Errorf("provider_keys = %q, want %q", settings.ProviderKeys, want)
	}
	if settings.Runtime.Kubernetes.SessionStore != "postgres" {
		t.Errorf("session_store = %q, want postgres", settings.Runtime.Kubernetes.SessionStore)
	}
	if got := settings.Projects["LEGION"].ProductionCheck; got != "tester" {
		t.Errorf("projects.LEGION.production_check = %q, want tester, which a project that names no key gets", got)
	}
	if got := settings.Projects["WIDGETS"].ProductionCheck; got != "off" {
		t.Errorf("projects.WIDGETS.production_check = %q, want the file's off as the word", got)
	}
	if got, want := settings.Projects["LEGION"].DefaultSteps, []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}; !slices.Equal(got, want) {
		t.Errorf("projects.LEGION.default_steps = %q, want %q, which a project that names no key runs", got, want)
	}
	if got, want := settings.Projects["WIDGETS"].DefaultSteps, []string{"implementer", "reviewer"}; !slices.Equal(got, want) {
		t.Errorf("projects.WIDGETS.default_steps = %q, want the file's %q", got, want)
	}
	if settings.ProductionCheckHours != 240 {
		t.Errorf("production_check_hours = %v, want the file's 240", settings.ProductionCheckHours)
	}
	if want := map[string]string{"tester": "omp"}; !maps.Equal(settings.WorkerBackends, want) {
		t.Errorf("worker_backends = %q, want %q", settings.WorkerBackends, want)
	}
	if want := []RepositoryRenameSettings{{From: "acme/widgets-legacy", To: "acme/widgets"}, {From: "sjawhar/legion", To: "cybermonklabs/legion"}}; !slices.Equal(settings.RepositoryRenames, want) {
		t.Errorf("repository_renames = %+v, want the file's pairs %+v", settings.RepositoryRenames, want)
	}
	if want := []string{"/bin/sh", "-c", "echo fixture-setup"}; !slices.Equal(settings.Runtime.Kubernetes.Setup, want) {
		t.Errorf("runtime.kubernetes.setup = %q, want %q", settings.Runtime.Kubernetes.Setup, want)
	}
	cache := settings.Runtime.Kubernetes.RepositoryCache
	if cache.Volume != "40Gi" || cache.RefreshMinutes != 15 || cache.RetainHours != 48 || cache.Resources.CPU != "500m" || cache.Resources.CPURequest != "500m" || cache.Resources.Memory != "1Gi" || cache.Resources.EphemeralStorage != "2Gi" {
		t.Errorf("runtime.kubernetes.repository_cache = %+v, want the file's volume, refresh, retention, cpu and memory with the default ephemeral storage", cache)
	}
	if settings.LingerHours != 1.5 || settings.WorkerStopTimeoutSeconds != 30 || settings.Controller != config.ControllerLaunchDaemon {
		t.Errorf("linger_hours %v, worker_stop_timeout_seconds %d, controller %q; want 1.5, 30, daemon", settings.LingerHours, settings.WorkerStopTimeoutSeconds, settings.Controller)
	}
	if settings.ConsumerNames != consumernames.ModeFresh {
		t.Errorf("consumer_names = %q, want the file's fresh", settings.ConsumerNames)
	}
	controller := settings.Runtime.Kubernetes.Resources.Controller
	if controller.CPU != "2" || controller.CPURequest != "1" || controller.MemoryRequest != "4Gi" || controller.EphemeralStorage != "10Gi" {
		t.Errorf("resources.controller = %+v, want the file's cpu, cpu_request and memory_request with the default ephemeral storage", controller)
	}
	if issue := settings.Runtime.Kubernetes.Resources.Issue; issue != (ReservationSettings{CPU: "4", CPURequest: "4", Memory: "24Gi", MemoryRequest: "24Gi", EphemeralStorage: "80Gi", EphemeralStorageRequest: "6Gi"}) {
		t.Errorf("resources.issue = %+v, want the file's cpu and memory, each requested in full, with the default disk bound", issue)
	}
	if want := []string{"C0123ABCD", "C0123ABCE"}; !slices.Equal(settings.Projects["LEGION"].SlackChannels, want) {
		t.Errorf("projects.LEGION.slack_channels = %q, want %q", settings.Projects["LEGION"].SlackChannels, want)
	}
	if want := map[string]string{"pool-capacity": "the pool is sized by hand for the admission cap"}; !maps.Equal(settings.Capabilities.Decided, want) {
		t.Errorf("capabilities.decided = %q, want %q", settings.Capabilities.Decided, want)
	}
	if want := "http://" + redact.URLWithCredentials; settings.EnvoyURL != want {
		t.Errorf("envoy_url = %q, want %q", settings.EnvoyURL, want)
	}
	if want := []string{"nats://" + redact.URLWithCredentials, "nats://nats-2.internal.example:4222"}; !slices.Equal(settings.NatsURLs, want) {
		t.Errorf("nats_urls = %q, want %q: the first entry's authority marked, the second unchanged", settings.NatsURLs, want)
	}
	want := PluginsSettings{PiLegion: "10.4.0", PiEnvoy: "https://" + redact.URLWithCredentials + "/pi-envoy-10.4.0.tgz"}
	if plugins := settings.Runtime.Kubernetes.Plugins; plugins == nil || *plugins != want {
		t.Errorf("runtime.kubernetes.plugins = %+v, want %+v", plugins, want)
	}
}

func TestSettingsOfTheSandboxShowsEachMember(t *testing.T) {
	t.Parallel()
	const pool = "example-project.svc.id.goog"
	const provider = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
	const metadata = `
        metadata:
          workload_pool: ` + pool + `
          identity_provider: ` + provider + `
`
	for _, tc := range []struct {
		name, block string
		want        SandboxSettings
		wire        string
	}{
		{
			name: "no block",
			want: SandboxSettings{Type: "gvisor", CanaryIssues: []string{}},
			wire: `{"type":"gvisor","canary_issues":[]}`,
		},
		{
			name:  "a canary list on a gVisor project",
			block: "    sandbox:\n      canary_issues: [LEGION-208, LEGION-209]\n      microvm:\n        compute_class: example-microvm\n        storage_class: example-microvm-disk" + metadata,
			want: SandboxSettings{Type: "gvisor", CanaryIssues: []string{"LEGION-208", "LEGION-209"}, MicroVM: &MicroVMSettings{
				ComputeClass: "example-microvm", RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "example-microvm-disk",
				Metadata: &MetadataSettings{WorkloadPool: pool, IdentityProvider: provider},
			}},
			wire: `{"type":"gvisor","canary_issues":["LEGION-208","LEGION-209"],"microvm":{"compute_class":"example-microvm","runtime_class":"microvm","default_memory":256,` +
				`"storage_class":"example-microvm-disk","keep_volume":false,"metadata":{"workload_pool":"` + pool + `","identity_provider":"` + provider + `"}}}`,
		},
		{
			name:  "a microVM project",
			block: "    sandbox:\n      type: microvm\n      microvm: {compute_class: example-microvm, runtime_class: legion-microvm-roomy, default_memory: 512, keep_volume: true}\n",
			want: SandboxSettings{Type: "microvm", CanaryIssues: []string{}, MicroVM: &MicroVMSettings{
				ComputeClass: "example-microvm", RuntimeClass: "legion-microvm-roomy", DefaultMemory: 512, StorageClass: "gp3", KeepVolume: true,
			}},
			wire: `{"type":"microvm","canary_issues":[],"microvm":{"compute_class":"example-microvm","runtime_class":"legion-microvm-roomy","default_memory":512,` +
				`"storage_class":"gp3","keep_volume":true}}`,
		},
		{
			name:  "an inert microvm block",
			block: "    sandbox:\n      microvm:" + metadata,
			want: SandboxSettings{Type: "gvisor", CanaryIssues: []string{}, MicroVM: &MicroVMSettings{
				RuntimeClass: "microvm", DefaultMemory: 256, StorageClass: "gp3", Metadata: &MetadataSettings{WorkloadPool: pool, IdentityProvider: provider},
			}},
			wire: `{"type":"gvisor","canary_issues":[],"microvm":{"runtime_class":"microvm","default_memory":256,"storage_class":"gp3","keep_volume":false,` +
				`"metadata":{"workload_pool":"` + pool + `","identity_provider":"` + provider + `"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := SettingsOf(apifixture.LoadSettings(t, settingsFixtureFile+tc.block))
			if got := settings.Runtime.Kubernetes.Sandbox; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("runtime.kubernetes.sandbox = %+v, want %+v", got, tc.want)
			}
			encoded, err := json.Marshal(settings)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			kubernetes := keysOf(t, keysOf(t, keysOf(t, encoded)["runtime"])["kubernetes"])
			if got := string(kubernetes["sandbox"]); got != tc.wire {
				t.Errorf("settings.runtime.kubernetes.sandbox =\n%s\nwant\n%s", got, tc.wire)
			}
		})
	}
}

func TestEndpointOfMasksUserinfoAndKeepsThePath(t *testing.T) {
	t.Parallel()
	const marked = "://" + redact.URLWithCredentials
	for _, tc := range []struct{ address, want string }{
		{"http://envoy-listener.internal.example:9020", "http://envoy-listener.internal.example:9020"},
		{"http://legion@envoy-listener.internal.example:9020", "http" + marked},
		{"http://legion:fixture-envoy-password" + "@envoy-listener.internal.example:9020", "http" + marked},
		{"https://dispatch.internal.example/legion", "https://dispatch.internal.example/legion"},
		{"https://legion:fixture-dispatch-password" + "@dispatch.internal.example/legion", "https" + marked + "/legion"},
		{"nats://legion:fixture-nats-password" + "@nats.internal.example:4222", "nats" + marked},
		{"http://user:p" + "@ssword@envoy-listener.internal.example:9020", "http" + marked},
		{"http://user:p" + "@ssword", "http" + marked},
		{"https://madeUpHead0123?madeUpTail0123@dispatch.internal.example/legion", "https" + marked},
		{"https://madeUpHead0123#madeUpTail0123@dispatch.internal.example/legion", "https" + marked},
		{"https://madeUpHead0123/madeUpTail0123@dispatch.internal.example/legion", "https" + marked},
		{"", ""},
		{"not a url", "xxxxx"},
		{"//host-only", "xxxxx"},
	} {
		if got := endpointOf(tc.address); got != tc.want {
			t.Errorf("endpointOf(%q) = %q, want %q", tc.address, got, tc.want)
		}
	}
}

func TestPluginSourceOfMasksOnlyTheURLForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ source, want string }{
		{"10.4.0", "10.4.0"},
		{"/opt/plugins/pi-legion-10.4.0.tgz", "/opt/plugins/pi-legion-10.4.0.tgz"},
		{"https://plugins.internal.example/pi-legion-10.4.0.tgz", "https://plugins.internal.example/pi-legion-10.4.0.tgz"},
		{"https://legion:secret@plugins.internal.example/pi-legion-10.4.0.tgz?X-Amz-Signature=abc#frag", "https://" + redact.URLWithCredentials + "/pi-legion-10.4.0.tgz"},
		{"http://plugins.internal.example/x.tgz?token=t", "http://plugins.internal.example/x.tgz"},
		{"https://registry.example/@sjawhar/pi-legion/-/pi-legion-10.4.0.tgz", "https://registry.example/@sjawhar/pi-legion/-/pi-legion-10.4.0.tgz"},
		{"https://madeUpPluginHead0123/@registry.example/pi-legion-10.4.0.tgz", "https://" + redact.URLWithCredentials},
		{"https://madeUpPluginHead0123?madeUpTail0123@registry.example/@sjawhar/pi-legion/-/x.tgz", "https://" + redact.URLWithCredentials},
	} {
		if got := PluginSourceOf(tc.source); got != tc.want {
			t.Errorf("PluginSourceOf(%q) = %q, want %q", tc.source, got, tc.want)
		}
	}
}

// An absent pod-update round cap is null: no numeric value can mean no limit.
func TestSettingsOfAMinimalConfigurationResolvesTheDefaults(t *testing.T) {
	t.Parallel()
	settings := SettingsOf(minimalSettingsConfig(t))
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if settings.WorkerBootTimeoutSeconds != 120 {
		t.Errorf("worker_boot_timeout_seconds %d; want the default 120", settings.WorkerBootTimeoutSeconds)
	}
	if settings.Runtime.Name != "tmux" || settings.Runtime.Kubernetes != nil {
		t.Errorf("runtime = %+v, want tmux with no kubernetes block", settings.Runtime)
	}
	if settings.GitHubApps != nil {
		t.Errorf("github_apps = %+v, want none", settings.GitHubApps)
	}
	top := keysOf(t, encoded)
	for key, want := range map[string]string{"provider_keys": "[]", "omp_launch_prefix": "[]", "nats_urls": "[]", "repository_renames": "[]", "projects": "{}", "capabilities": `{"decided":{}}`} {
		if got := string(top[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	for _, absent := range []string{"advertise_host", "omp_invocation", "instructions", "dispatch_url", "github_apps", "role_prompt_files"} {
		if raw, present := top[absent]; present {
			t.Errorf("%s = %s, want absent", absent, raw)
		}
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantNull := []string{"settings.pod_update_max_open_rounds", "settings.pod_update_rounds_per_minute"}
	if got := slices.Sorted(slices.Values(nullKeys(document, "settings"))); !slices.Equal(got, wantNull) {
		t.Errorf("settings carry the null keys %q, want %q and no other: %s", got, wantNull, encoded)
	}
	if bytes.Contains(encoded, []byte("postgres://")) || bytes.Contains(encoded, []byte("fixture-dsn-password")) {
		t.Errorf("settings carry the DSN: %s", encoded)
	}

	set := SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+"worker_boot_timeout_seconds: 90\n"))
	if set.WorkerBootTimeoutSeconds != 90 {
		t.Errorf("worker_boot_timeout_seconds = %d, want the file's 90", set.WorkerBootTimeoutSeconds)
	}
}

const rolePromptFileWords = "Write the job report from this file."

func rolePromptFileSettings(t *testing.T, dir, body string) Settings {
	t.Helper()
	for _, name := range []string{"planner.md", "reviewer.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(rolePromptFileWords+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body+"role_prompt_files: {planner: planner.md, reviewer: reviewer.md}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return SettingsOf(cfg)
}

func TestSettingsOfRolePromptFilesShowsPathsNotContents(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	encoded, err := json.Marshal(rolePromptFileSettings(t, dir, minimalSettingsFile))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(keysOf(t, encoded)["role_prompt_files"], &got); err != nil {
		t.Fatalf("decode role_prompt_files: %v", err)
	}
	want := map[string]string{"planner": filepath.Join(dir, "planner.md"), "reviewer": filepath.Join(dir, "reviewer.md")}
	if !maps.Equal(got, want) {
		t.Errorf("role_prompt_files = %v, want %v", got, want)
	}
	if bytes.Contains(encoded, []byte(rolePromptFileWords)) {
		t.Error("settings expose the role prompt file's words")
	}
}

func TestSettingsOfServesTheListedModels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, file, want string }{
		{name: "the key", file: "models: [m-one]\n", want: `["m-one"]`},
	} {
		encoded, err := json.Marshal(SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+tc.file)))
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if got := string(keysOf(t, encoded)["models"]); got != tc.want {
			t.Errorf("%s: models = %s, want %s: %s", tc.name, got, tc.want, encoded)
		}
	}
	none, err := json.Marshal(SettingsOf(minimalSettingsConfig(t)))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if raw, present := keysOf(t, none)["models"]; present {
		t.Errorf("models = %s for a file that lists none, want absent", raw)
	}
}

func TestSettingsShowTheLaunchPrefixWithoutItsArguments(t *testing.T) {
	t.Parallel()
	const token = "madeUpLaunchToken0123456789"
	cfg := minimalSettingsConfig(t)
	cfg.OmpLaunchPrefix = []string{"/usr/bin/env", "OMP_TOKEN=" + token, "secrets"}
	encoded, err := json.Marshal(SettingsOf(cfg))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got, want := string(keysOf(t, encoded)["omp_launch_prefix"]), `["env","(2 arguments, not shown)"]`; got != want {
		t.Fatalf("omp_launch_prefix = %s, want %s", got, want)
	}
	if strings.Contains(string(encoded), token[:10]) {
		t.Fatalf("the settings hold the launch prefix's token: %s", encoded)
	}
}

// Join the made-up tokens so source scanners do not treat them as credentials.
func TestSettingsListATokenShapedProviderVariableByItsEntry(t *testing.T) {
	t.Parallel()
	pasted := []string{"AKIA" + "MADEUP0123456789", "AKIA" + "QWERTYUIOPASDFGH"}
	cfg := minimalSettingsConfig(t)
	cfg.ProviderKeys = []config.ProviderKey{{Env: pasted[0], Secret: "a"}, {Env: "OPENAI_API_KEY", Secret: "b"}, {Env: pasted[1], Secret: "c"}}
	settings := SettingsOf(cfg)
	if want := []string{"provider_keys entry 1", "OPENAI_API_KEY", "provider_keys entry 3"}; !slices.Equal(settings.ProviderKeys, want) {
		t.Errorf("provider_keys = %q, want %q", settings.ProviderKeys, want)
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, token := range pasted {
		if bytes.Contains(bytes.ToLower(encoded), []byte(strings.ToLower(token))) {
			t.Errorf("the settings hold the variable pasted from a token: %s", encoded)
		}
	}
}

// Join the made-up tokens so source scanners do not treat them as credentials.
func TestSettingsNameATokenShapedModelByItsEntry(t *testing.T) {
	t.Parallel()
	pasted := []string{"sk-ant" + "-api03-" + "Fq7Zm2Xw9Rt4Pvn8Ys3Lgj5Kb6Hc1Nd0", "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"}
	settings := SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+"models: ["+pasted[0]+", "+pasted[1]+", critic-model]\n"))
	if want := []string{"models entry 1", "models entry 2", "critic-model"}; !slices.Equal(settings.Models, want) {
		t.Errorf("settings.models = %q, want %q", settings.Models, want)
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, token := range pasted {
		for i := 0; i+8 <= len(token); i++ {
			if bytes.Contains(encoded, []byte(token[i:i+8])) {
				t.Fatalf("the settings hold %q of a model pasted from a token: %s", token[i:i+8], encoded)
			}
		}
	}
}

func TestSettingsOfNamesThePrivateNameRuleFileByItsPathAlone(t *testing.T) {
	t.Parallel()
	const path = "/etc/legion/private-names.toml"
	encoded, err := json.Marshal(SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+"private_name_rules_file: "+path+"\n")))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if got, want := string(keysOf(t, encoded)["private_name_rules_file"]), `"`+path+`"`; got != want {
		t.Errorf("private_name_rules_file = %s, want %s", got, want)
	}

	none, err := json.Marshal(SettingsOf(minimalSettingsConfig(t)))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if raw, present := keysOf(t, none)["private_name_rules_file"]; present {
		t.Errorf("private_name_rules_file = %s for a file that names none, want absent", raw)
	}
}

// Every registered session can read settings, so omit deployment-owned repositories.
func TestSettingsOfLeavesOutTheCommitIssueTrailerRepositories(t *testing.T) {
	t.Parallel()
	const stamped = "acme/stamped"
	body := strings.Replace(settingsFixtureFile, "  WIDGETS:\n", "  WIDGETS:\n    commit_issue_trailer_repos: ["+stamped+"]\n", 1)
	if body == settingsFixtureFile {
		t.Fatal("the fixture's WIDGETS project was not given the key")
	}
	cfg := apifixture.LoadSettings(t, body)
	if got := cfg.Projects["WIDGETS"].CommitIssueTrailerRepos; len(got) != 1 || got[0].String() != stamped {
		t.Fatalf("the fixture's project carries %v, want %s: the assertions below would prove nothing", got, stamped)
	}
	encoded, err := json.Marshal(SettingsOf(cfg))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range everyKey(document, "settings") {
		if strings.HasSuffix(key, ".commit_issue_trailer_repos") {
			t.Errorf("settings carry the key %s: %s", key, encoded)
		}
	}
	if bytes.Contains(encoded, []byte(stamped)) {
		t.Errorf("settings carry the configured repository: %s", encoded)
	}
}

// Watched repositories reach the authenticated controller, not every settings reader.
func TestSettingsOfLeavesOutTheWatchedWorkflows(t *testing.T) {
	t.Parallel()
	const repository, file = "acme/watched", "nightly-only.yaml"
	body := strings.Replace(settingsFixtureFile, "  WIDGETS:\n", "  WIDGETS:\n    watched_workflows:\n      - "+repository+"/"+file+"@schedule,push\n", 1)
	if body == settingsFixtureFile {
		t.Fatal("the fixture's WIDGETS project was not given the key")
	}
	cfg := apifixture.LoadSettings(t, body)
	if got := cfg.Projects["WIDGETS"].WatchedWorkflows; len(got) != 1 || got[0].Repository.String() != repository || got[0].File != file {
		t.Fatalf("the fixture's project carries %v, want %s/%s: the assertions below would prove nothing", got, repository, file)
	}
	encoded, err := json.Marshal(SettingsOf(cfg))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range everyKey(document, "settings") {
		if strings.HasSuffix(key, ".watched_workflows") {
			t.Errorf("settings carry the key %s: %s", key, encoded)
		}
	}
	for _, named := range []string{repository, file} {
		if bytes.Contains(encoded, []byte(named)) {
			t.Errorf("settings carry the configured %s: %s", named, encoded)
		}
	}
}

func TestSettingsOfNamesAProjectsExperiments(t *testing.T) {
	t.Parallel()
	const declared = `    experiments:
      plan-length:
        mode: random
        unit: issue
        variants:
          - {name: short, weight: 3}
          - name: long
      review-depth:
        mode: on
        roles: [planner, implementer]
        on_variant: deep
        variants:
          - {name: deep}
          - {name: shallow}
`
	body := strings.Replace(settingsFixtureFile, "  WIDGETS:\n", "  WIDGETS:\n"+declared, 1)
	if body == settingsFixtureFile {
		t.Fatal("the fixture's WIDGETS project was not given the key")
	}
	settings := SettingsOf(apifixture.LoadSettings(t, body))
	want := []ExperimentSettings{
		{Name: "plan-length", Mode: config.ExperimentRandom, Unit: config.ExperimentIssue, Variants: []VariantSettings{
			{Name: "short", Weight: 3, ConfigFiles: []string{}},
			{Name: "long", Weight: 1, ConfigFiles: []string{}},
		}},
		{Name: "review-depth", Mode: config.ExperimentOn, Unit: config.ExperimentTree, Roles: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, OnVariant: "deep", Variants: []VariantSettings{
			{Name: "deep", Weight: 1, ConfigFiles: []string{}},
			{Name: "shallow", Weight: 1, ConfigFiles: []string{}},
		}},
	}
	if got := settings.Projects["WIDGETS"].Experiments; !reflect.DeepEqual(got, want) {
		t.Fatalf("the project's experiments = %+v, want %+v", got, want)
	}
	if got := settings.Projects["LEGION"].Experiments; len(got) != 0 {
		t.Fatalf("a project that declares no experiment under the key carries %+v, want none", got)
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	projects := keysOf(t, keysOf(t, encoded)["projects"])
	assertKeys(t, "settings.projects.WIDGETS", keysOf(t, projects["WIDGETS"]), []string{
		"slack_channels", "memory", "experiments", "production_check", "default_steps", "deploys",
	})
	if got := string(keysOf(t, projects["LEGION"])["experiments"]); got != "[]" {
		t.Errorf("a project that declares no experiment under the key carries experiments = %s, want []: the key always rides the wire, so a reader tells such a project from a daemon too old to know it (contract 141)", got)
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := nullKeys(document, "settings"); len(got) != 0 {
		t.Errorf("settings carry the null keys %q, want none: an arm that names no overlay carries `[]`", got)
	}
}

func TestTheSettingsCarryThePlanOfAVariant(t *testing.T) {
	t.Parallel()
	const declared = `    experiments:
      planning:
        mode: random
        unit: issue
        variants:
          - {name: a, plan: owner}
          - {name: b, plan: default}
`
	body := strings.Replace(settingsFixtureFile, "  WIDGETS:\n", "  WIDGETS:\n"+declared, 1)
	if body == settingsFixtureFile {
		t.Fatal("the fixture's WIDGETS project was not given the key")
	}
	settings := SettingsOf(apifixture.LoadSettings(t, body))
	variants := settings.Projects["WIDGETS"].Experiments[0].Variants
	if variants[0].Plan != "owner" || variants[1].Plan != "default" {
		t.Fatalf("the arms' plans = %q and %q, want owner and default", variants[0].Plan, variants[1].Plan)
	}
	encoded, err := json.Marshal(settings.Projects["WIDGETS"].Experiments[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"plan":"default"`)) {
		t.Errorf("the experiment's settings = %s, want the key plan on its arm", encoded)
	}
	back := settings.Projects["WIDGETS"].DeclaredExperiments("WIDGETS")
	if len(back) != 2 || back[1].Name != "planning" {
		t.Fatalf("declared experiments = %+v, want memory then planning", back)
	}
	if got := back[1].Variants[1].Plan; got != config.PlanGroupDefault {
		t.Errorf("the declared arm b's plan = %q, want %q", got, config.PlanGroupDefault)
	}
	if !back[1].SetsPlan() {
		t.Error("the declared planning sets no plan, want it to")
	}
}

func TestSettingsPodUpdateRounds(t *testing.T) {
	t.Parallel()
	maximal := SettingsOf(settingsFixtureConfig(t))
	if maximal.PodUpdateMaxOpenRounds == nil || maximal.PodUpdateRoundsPerMinute == nil {
		t.Fatalf("pod_update_max_open_rounds = %v, pod_update_rounds_per_minute = %v; want the file's two numbers",
			maximal.PodUpdateMaxOpenRounds, maximal.PodUpdateRoundsPerMinute)
	}
	if *maximal.PodUpdateMaxOpenRounds != 6 || *maximal.PodUpdateRoundsPerMinute != 2 {
		t.Errorf("pod_update_max_open_rounds = %d, pod_update_rounds_per_minute = %d; want the file's 6 and 2",
			*maximal.PodUpdateMaxOpenRounds, *maximal.PodUpdateRoundsPerMinute)
	}
	encoded, err := json.Marshal(maximal)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for key, want := range map[string]string{"pod_update_max_open_rounds": "6", "pod_update_rounds_per_minute": "2"} {
		if got := string(keysOf(t, encoded)[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}

	minimal := SettingsOf(minimalSettingsConfig(t))
	if minimal.PodUpdateMaxOpenRounds != nil || minimal.PodUpdateRoundsPerMinute != nil {
		t.Errorf("pod_update_max_open_rounds = %v, pod_update_rounds_per_minute = %v; want nil for both, since the file names no limit",
			minimal.PodUpdateMaxOpenRounds, minimal.PodUpdateRoundsPerMinute)
	}
	encoded, err = json.Marshal(minimal)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	top := keysOf(t, encoded)
	for _, key := range []string{"pod_update_max_open_rounds", "pod_update_rounds_per_minute"} {
		raw, present := top[key]
		if !present || string(raw) != "null" {
			t.Errorf("%s = %s (present: %v), want null, the limit no file named", key, raw, present)
		}
	}
}

func TestSettingsOfTheHooksNamesEachHookAndNoWords(t *testing.T) {
	t.Parallel()
	byDefault := SettingsOf(minimalSettingsConfig(t))
	want := []HookSettings{{
		Name:  "work-back",
		On:    config.HookEventWorkBack,
		Moves: []string{"any"},
		Every: 5,
		Roles: []string{"implementer", "tester", "reviewer"},
	}}
	if !reflect.DeepEqual(byDefault.Hooks, want) {
		t.Errorf("the hooks of a file naming none = %+v, want the one default hook %+v", byDefault.Hooks, want)
	}

	const promptFile = "/etc/legion/hooks/back-to-implementing.md"
	const inline = "Read the reviewer's thread before you write anything."
	named := SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+`hooks:
  - name: back-to-implementing
    on: work_back
    moves: [reviewing-implementing, testing-implementing]
    every: 2
    roles: [implementer]
    prompt_file: `+promptFile+`
  - name: stuck
    on: work_back
    every: 3
    roles: [implementer, tester]
    prompt: `+inline+`
`))
	wantNamed := []HookSettings{
		{
			Name: "back-to-implementing", On: config.HookEventWorkBack,
			Moves: []string{"reviewing-implementing", "testing-implementing"}, Every: 2,
			Roles: []string{"implementer"}, PromptFile: promptFile,
		},
		{
			Name: "stuck", On: config.HookEventWorkBack, Moves: []string{"any"}, Every: 3,
			Roles: []string{"implementer", "tester"},
		},
	}
	if !reflect.DeepEqual(named.Hooks, wantNamed) {
		t.Errorf("the hooks of the file = %+v, want %+v", named.Hooks, wantNamed)
	}

	encoded, err := json.Marshal(named)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	hooks := []json.RawMessage{}
	if err := json.Unmarshal(keysOf(t, encoded)["hooks"], &hooks); err != nil {
		t.Fatalf("read the hooks of %s: %v", encoded, err)
	}
	if len(hooks) != 2 {
		t.Fatalf("the wire carries %d hooks, want the file's 2: %s", len(hooks), encoded)
	}
	assertKeys(t, "settings.hooks[0]", keysOf(t, hooks[0]), []string{"name", "on", "moves", "every", "roles", "prompt_file"})
	assertKeys(t, "settings.hooks[1]", keysOf(t, hooks[1]), []string{"name", "on", "moves", "every", "roles"})
	for _, words := range []string{inline, config.DefaultWorkBackPrompt} {
		if bytes.Contains(encoded, []byte(words)) {
			t.Errorf("settings carry a hook's words %q: %s", words, encoded)
		}
	}
}

func keysOf(t *testing.T, encoded []byte) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("unmarshal %s: %v", encoded, err)
	}
	return object
}

func assertKeys(t *testing.T, name string, object map[string]json.RawMessage, want []string) {
	t.Helper()
	got := slices.Sorted(maps.Keys(object))
	if expected := slices.Sorted(slices.Values(want)); !slices.Equal(got, expected) {
		t.Errorf("%s keys = %q, want %q", name, got, expected)
	}
}

func everyKey(document any, prefix string) []string {
	var keys []string
	switch value := document.(type) {
	case map[string]any:
		for key, member := range value {
			path := prefix + "." + key
			keys = append(keys, path)
			keys = append(keys, everyKey(member, path)...)
		}
	case []any:
		for _, member := range value {
			keys = append(keys, everyKey(member, prefix+"[]")...)
		}
	}
	return keys
}

func nullKeys(document any, prefix string) []string {
	var keys []string
	switch value := document.(type) {
	case map[string]any:
		for key, member := range value {
			path := prefix + "." + key
			if member == nil {
				keys = append(keys, path)
			}
			keys = append(keys, nullKeys(member, path)...)
		}
	case []any:
		for _, member := range value {
			keys = append(keys, nullKeys(member, prefix+"[]")...)
		}
	}
	return keys
}

func TestSettingsOfNamesTheExchangeAudienceOnlyWhereItIsSet(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ audience, want string }{
		"set":   {"legion-broker-exchange", `"exchange_audience":"legion-broker-exchange"`},
		"unset": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := settingsFixtureConfig(t)
			cfg.Runtime.Kubernetes.AgentSecrets.ExchangeAudience = tc.audience
			encoded, err := json.Marshal(SettingsOf(cfg).Runtime.Kubernetes.AgentSecrets)
			if err != nil {
				t.Fatal(err)
			}
			const before = `{"url":"https://agent-secrets.internal.example","audience":"fixture-broker-audience","token_expiry_seconds":1800`
			want := before + "}"
			if tc.want != "" {
				want = before + "," + tc.want + "}"
			}
			if string(encoded) != want {
				t.Fatalf("settings.runtime.kubernetes.agent_secrets = %s, want %s", encoded, want)
			}
		})
	}
}

func TestPGDiskTheSettingsNameTheTestDatabasesDiskOnlyWhereItIsSet(t *testing.T) {
	t.Parallel()
	base := strings.Replace(settingsFixtureFile, "    test_postgres: true\n    test_postgres_disk: 8Gi\n", "", 1)
	if base == settingsFixtureFile {
		t.Fatal("the maximal settings fixture no longer sets the test database and its disk")
	}
	for name, tc := range map[string]struct{ block, want string }{
		"set":   {"    test_postgres: true\n    test_postgres_disk: 20Gi\n", "20Gi"},
		"unset": {"    test_postgres: true\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(SettingsOf(apifixture.LoadSettings(t, base+tc.block)))
			if err != nil {
				t.Fatal(err)
			}
			kubernetes := keysOf(t, keysOf(t, keysOf(t, encoded)["runtime"])["kubernetes"])
			got, set := kubernetes["test_postgres_disk"]
			switch {
			case tc.want == "" && set:
				t.Errorf("settings.runtime.kubernetes.test_postgres_disk = %s, want the key absent", got)
			case tc.want != "" && string(got) != `"`+tc.want+`"`:
				t.Errorf("settings.runtime.kubernetes.test_postgres_disk = %s, want %q", got, tc.want)
			}
		})
	}
}

func TestSettingsOfNamesTheDispatchTokenBrokerOnlyWhereItIsOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		on   bool
		want string
	}{
		"on":  {true, "true"},
		"off": {false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := settingsFixtureConfig(t)
			cfg.DispatchTokenBroker = tc.on
			encoded, err := json.Marshal(SettingsOf(cfg))
			if err != nil {
				t.Fatal(err)
			}
			raw, present := keysOf(t, encoded)["dispatch_token_broker"]
			if got := string(raw); present != (tc.want != "") || got != tc.want {
				t.Fatalf("settings.dispatch_token_broker = %q (present %t), want %q", got, present, tc.want)
			}
		})
	}
}

func TestSettingsOfNamesBlockerMergeEndsWaitOnlyWhereItIsOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		on   bool
		want string
	}{
		"on":  {true, "true"},
		"off": {false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := settingsFixtureConfig(t)
			cfg.BlockerMergeEndsWait = tc.on
			encoded, err := json.Marshal(SettingsOf(cfg))
			if err != nil {
				t.Fatal(err)
			}
			raw, present := keysOf(t, encoded)["blocker_merge_ends_wait"]
			if got := string(raw); present != (tc.want != "") || got != tc.want {
				t.Fatalf("settings.blocker_merge_ends_wait = %q (present %t), want %q", got, present, tc.want)
			}
		})
	}
}
