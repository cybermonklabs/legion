package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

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
	"settings.hooks[].prompt_file": "the file a hook's words are read from, the deployment's own prose for its agents, carried as a path exactly as `instructions` is",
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
	if settings.Runtime.Name != "tmux" {
		t.Errorf("runtime = %+v, want tmux", settings.Runtime)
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
	for _, absent := range []string{"advertise_host", "omp_invocation", "instructions", "dispatch_url", "github_apps", "native_nats_urls"} {
		if raw, present := top[absent]; present {
			t.Errorf("%s = %s, want absent", absent, raw)
		}
	}
	var document any
	if err := json.Unmarshal(encoded, &document); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := nullKeys(document, "settings"); len(got) != 0 {
		t.Errorf("settings carry the null keys %q, want none: %s", got, encoded)
	}
	if bytes.Contains(encoded, []byte("postgres://")) || bytes.Contains(encoded, []byte("fixture-dsn-password")) {
		t.Errorf("settings carry the DSN: %s", encoded)
	}

	set := SettingsOf(apifixture.LoadSettings(t, apifixture.MinimalSettingsFile+"worker_boot_timeout_seconds: 90\n"))
	if set.WorkerBootTimeoutSeconds != 90 {
		t.Errorf("worker_boot_timeout_seconds = %d, want the file's 90", set.WorkerBootTimeoutSeconds)
	}
}

func TestSettingsShowTheGoalCheckIntervalInMinutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, line, want string }{
		{"default", "", "60"},
		{"decimal", "goal_check_interval_minutes: 1.5\n", "1.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := SettingsOf(apifixture.LoadSettings(t, minimalSettingsFile+tc.line))
			encoded, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(keysOf(t, encoded)["goal_check_interval_minutes"]); got != tc.want {
				t.Errorf("settings.goal_check_interval_minutes = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSettingsOfServesTheListedModels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, file, want string }{
		{name: "the key", file: "models: [m-one]\n", want: `["m-one"]`},
	} {
		encoded, err := json.Marshal(SettingsOf(apifixture.LoadSettings(t, apifixture.MinimalSettingsFile+tc.file)))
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

func TestSettingsNameATokenShapedModelByItsEntry(t *testing.T) {
	t.Parallel()
	pasted := []string{"sk-ant" + "-api03-" + "Fq7Zm2Xw9Rt4Pvn8Ys3Lgj5Kb6Hc1Nd0", "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"}
	settings := SettingsOf(apifixture.LoadSettings(t, apifixture.MinimalSettingsFile+"models: ["+pasted[0]+", "+pasted[1]+", critic-model]\n"))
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

func TestSettingsOfLeavesOutTheTLSFiles(t *testing.T) {
	t.Parallel()
	const cert = "/fixture/daemon-tls-certificate.pem"
	const key = "/fixture/daemon-tls-private.key"
	const url = "https://daemon.example.test:13370"
	const configFile = minimalSettingsFile + "daemon_url: " + url + "\ntls_cert_file: " + cert + "\ntls_key_file: " + key + "\n"
	for _, tc := range []struct{ name, setting, path string }{
		{"certificate", "tls_cert_file", cert},
		{"key", "tls_key_file", key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(SettingsOf(apifixture.LoadSettings(t, configFile)))
			if err != nil {
				t.Fatal(err)
			}
			if got := string(keysOf(t, encoded)["daemon_url"]); got != `"`+url+`"` {
				t.Fatalf("settings.daemon_url = %s, want %q", got, url)
			}
			if bytes.Contains(encoded, []byte(`"`+tc.setting+`"`)) || bytes.Contains(encoded, []byte(tc.path)) {
				t.Errorf("settings expose %s or its configured path: %s", tc.setting, encoded)
			}
		})
	}
}
func TestSettingsOfLeavesOutTheCommitIssueTrailerRepositories(t *testing.T) {
	t.Parallel()
	const stamped = "acme/stamped"
	body := strings.Replace(apifixture.SettingsFile, "  WIDGETS:\n", "  WIDGETS:\n    commit_issue_trailer_repos: ["+stamped+"]\n", 1)
	if body == apifixture.SettingsFile {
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
	body := strings.Replace(apifixture.SettingsFile, "  WIDGETS:\n", "  WIDGETS:\n"+declared, 1)
	if body == apifixture.SettingsFile {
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
		"memory", "experiments", "production_check", "default_steps", "deploys",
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
	body := strings.Replace(apifixture.SettingsFile, "  WIDGETS:\n", "  WIDGETS:\n"+declared, 1)
	if body == apifixture.SettingsFile {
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
	named := SettingsOf(apifixture.LoadSettings(t, apifixture.MinimalSettingsFile+`hooks:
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

func TestPGDiskTheSettingsNameTheTestDatabasesDiskOnlyWhereItIsSet(t *testing.T) {
	t.Parallel()
	base := strings.Replace(apifixture.SettingsFile, "    test_postgres: true\n    test_postgres_disk: 8Gi\n", "", 1)
	if base == apifixture.SettingsFile {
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
