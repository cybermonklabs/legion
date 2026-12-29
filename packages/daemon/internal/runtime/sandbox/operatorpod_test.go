package sandbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func operatorRouteFixture(t *testing.T) Pod {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "deploy", "kubernetes", "operator-route", "pod.yml"))
	if err != nil {
		t.Fatal(err)
	}
	filled := bytes.ReplaceAll(raw, []byte("${MODEL_TOKEN_AUDIENCE}"), []byte("operator-audience"))
	filled = bytes.ReplaceAll(filled, []byte("${POD_SERVICE_ACCOUNT}"), []byte("operator-account"))
	path := filepath.Join(t.TempDir(), "pod.yml")
	if err := os.WriteFile(path, filled, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture, err := config.ReadPodFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return Pod(fixture)
}

// TestImageEnvIsWhatTheWorkerImageSets holds ImageEnv to the names the worker image's final stage
// sets with ENV, both ways: a name the image sets that ImageEnv lacks is one an operator's pod.env
// may override unrefused, and a name ImageEnv keeps that the image no longer sets is refused for
// nothing.
func TestImageEnvIsWhatTheWorkerImageSets(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	set := finalStageEnv(t, string(raw))
	var unlisted, unset []string
	for _, name := range set {
		if !slices.Contains(ImageEnv, name) {
			unlisted = append(unlisted, name)
		}
	}
	for _, name := range ImageEnv {
		if !slices.Contains(set, name) {
			unset = append(unset, name)
		}
	}
	if len(unlisted) > 0 || len(unset) > 0 {
		t.Fatalf("worker.Dockerfile's final stage sets %v with ENV: ImageEnv lacks %v, and names %v, which the image does not set", set, unlisted, unset)
	}
}

var heredocStart = regexp.MustCompile(`<<-?["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)

// finalStageEnv returns, sorted, every name an ENV instruction sets in the Dockerfile's last stage
// or in a stage of the same file that stage is built FROM.
func finalStageEnv(t *testing.T, dockerfile string) []string {
	t.Helper()
	type stage struct {
		base string
		env  []string
	}
	stages := map[string]*stage{}
	var last *stage
	instruction := func(line string) {
		keyword, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch strings.ToUpper(keyword) {
		case "FROM":
			var words []string
			for _, word := range strings.Fields(args) {
				if !strings.HasPrefix(word, "--") {
					words = append(words, word)
				}
			}
			if len(words) == 0 {
				t.Fatalf("worker.Dockerfile: FROM names no image: %q", line)
			}
			last = &stage{base: strings.ToLower(words[0])}
			if len(words) >= 3 && strings.EqualFold(words[1], "AS") {
				stages[strings.ToLower(words[2])] = last
			}
		case "ENV":
			if last == nil {
				t.Fatalf("worker.Dockerfile: ENV before any FROM: %q", line)
			}
			last.env = append(last.env, envNames(args)...)
		}
	}
	var pending strings.Builder
	heredoc := ""
	for _, line := range strings.Split(dockerfile, "\n") {
		if heredoc != "" {
			if strings.TrimSpace(line) == heredoc {
				heredoc = ""
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || (trimmed == "" && pending.Len() > 0) {
			continue
		}
		if body, continued := strings.CutSuffix(trimmed, `\`); continued {
			pending.WriteString(body)
			pending.WriteByte(' ')
			continue
		}
		pending.WriteString(trimmed)
		whole := pending.String()
		pending.Reset()
		if whole == "" {
			continue
		}
		instruction(whole)
		if m := heredocStart.FindStringSubmatch(whole); m != nil {
			heredoc = m[1]
		}
	}
	if last == nil {
		t.Fatal("worker.Dockerfile has no FROM")
	}
	var names []string
	seen := map[*stage]bool{}
	for s := last; s != nil && !seen[s]; s = stages[s.base] {
		seen[s] = true
		names = append(names, s.env...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// envNames returns the names one ENV instruction's arguments set: each NAME of NAME=value, or the
// first word alone in the older ENV NAME value form.
func envNames(args string) []string {
	var words []string
	var word strings.Builder
	quote, inWord := byte(0), false
	for i := 0; i < len(args); i++ {
		c := args[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(args) {
				word.WriteByte(c)
				i++
				c = args[i]
			} else if c == quote {
				quote = 0
			}
			word.WriteByte(c)
		case c == '"' || c == '\'':
			quote, inWord = c, true
			word.WriteByte(c)
		case c == '\\' && i+1 < len(args):
			word.WriteByte(c)
			i++
			word.WriteByte(args[i])
			inWord = true
		case c == ' ' || c == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	if len(words) == 0 {
		return nil
	}
	if !strings.Contains(words[0], "=") {
		return words[:1]
	}
	names := make([]string, 0, len(words))
	for _, w := range words {
		name, _, _ := strings.Cut(w, "=")
		names = append(names, name)
	}
	return names
}

func TestCheckPodRefusesWhatCollidesWithLegionsOwn(t *testing.T) {
	t.Parallel()
	mountAt := func(path string) Pod {
		return Pod{
			Volumes:      []corev1.Volume{{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-creds"}}}},
			VolumeMounts: []corev1.VolumeMount{{Name: "creds", MountPath: path, ReadOnly: true}},
		}
	}
	env := func(name, value string) Pod { return Pod{Env: map[string]string{name: value}} }
	envSets := func(name, who string) string { return "runtime.kubernetes.pod.env sets " + name + ", which " + who }
	overlaps := func(path, owned string, image bool) string {
		if image {
			return "runtime.kubernetes.pod.volume_mounts[0].mount_path " + path + " overlaps " + owned + ", which the worker image owns: a mount may be neither at, under, nor above one of the image's"
		}
		return "runtime.kubernetes.pod.volume_mounts[0].mount_path " + path + " overlaps " + owned + ", which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's"
	}
	throughLinks := func(path, owned, spelled, against string) string {
		return "runtime.kubernetes.pod.volume_mounts[0].mount_path " + path + " overlaps " + owned + " (spelled " + spelled + " against " + against +
			", through the worker image's directory links), which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's"
	}
	overlapsStateHome := func(path string) string {
		return "runtime.kubernetes.pod.volume_mounts[0].mount_path " + path + " overlaps /home/legion/.local/state, which Legion reserves in the image's home directory: a mount may be neither at, under, nor above Legion's reserved state home"
	}
	keyNames := func(name, who string) string {
		return "provider_keys names " + name + ", which " + who + ": a provider key must name a variable nothing else in the pod sets"
	}
	keyPointer := func(name, who string) string {
		return "provider_keys names " + name + ", whose pointer " + name + "_FILE " + who + ": the shim skips a key whose pointer the pod sets"
	}
	sharedDispatchToken := func(name string) string {
		return "provider_keys names " + name + ", a Dispatch credential, under dispatch_token_broker: each role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no shared one; remove the key"
	}
	const (
		byRuntime  = "Legion's runtime sets in every pod"
		byImage    = "the worker image sets (packages/daemon/docker/worker.Dockerfile ENV)"
		byIdentity = "every launch sets (the git identity the role's GitHub App commits as)"
		byRoles    = "every launch sets (the identities of the issue's roles, which the push step reads)"
		byEnvoy    = "every launch sets (the pointer to the launch secret ENVOY_TOKEN)"
		bySessions = "the pod baseline sets, and it decides where Oh My Pi keeps the session a resume reads"
		byStore    = "Legion sets to place the sessions a resume reads (runtime.kubernetes.session_store)"
		byOverlays = "the runtime composes in every pod from the operator's own overlays and the role's own (role_config_files)"
		byOperator = "runtime.kubernetes.pod.env sets"
		byClaude   = "Legion's runtime sets for a role it launches on Claude Code (worker_backends)"
		byBroker   = "Legion's runtime sets in every pod that carries an exchange identity under dispatch_token_broker"
		byProbe    = "Legion's runtime sets in the image probe's pod, to tell legion probe-image it is the daemon's boot run"
	)
	fixture := operatorRouteFixture(t)
	for _, tc := range []struct {
		name        string
		pod         Pod
		keys        map[string]string
		exchange    PodExchange
		want        string
		wantDetails []string
		prefix      bool
	}{
		{name: "a variable the runtime sets", pod: env("LEGION_TREE", "LEGSMOKE-1"), want: envSets("LEGION_TREE", byRuntime)},
		{name: "the pod's PATH", pod: env("PATH", "/usr/bin"), want: envSets("PATH", byRuntime)},
		{name: "a Claude Code worker's configuration directory", pod: env("CLAUDE_CONFIG_DIR", "/etc/operator/claude"),
			want: envSets("CLAUDE_CONFIG_DIR", byClaude)},
		{name: "Claude Code's scheduled prompts", pod: env("CLAUDE_CODE_DISABLE_CRON", "0"),
			want: envSets("CLAUDE_CODE_DISABLE_CRON", byClaude)},
		{name: "Claude Code's background tasks", pod: env("CLAUDE_CODE_DISABLE_BACKGROUND_TASKS", "0")},
		{name: "an operator's Claude Code setting", pod: env("CLAUDE_CODE_USE_FOUNDRY", "1")},
		{name: "the Oh My Pi exclusive session setting", pod: env("OMP_SESSION_EXCLUSIVE", "0"),
			want: envSets("OMP_SESSION_EXCLUSIVE", ""), wantDetails: []string{"ID", "fresh", "resum"}},
		{name: "a provider key for the Oh My Pi exclusive session setting", keys: map[string]string{"OMP_SESSION_EXCLUSIVE": "exclusive"},
			want: "provider_keys names OMP_SESSION_EXCLUSIVE, which ", wantDetails: []string{"ID", "fresh", "resum"}},
		{name: "the image's HOME", pod: env("HOME", "/tmp/elsewhere"), want: envSets("HOME", byImage)},
		{name: "the AWS CLI CA bundle", pod: env("AWS_CA_BUNDLE", "/tmp/roots.pem"), want: envSets("AWS_CA_BUNDLE", byImage)},
		{name: "the image's profile", pod: env("OMP_PROFILE", "other"), want: envSets("OMP_PROFILE", byImage)},
		{name: "the Oh My Pi the probe proves", pod: env("LEGION_OMP_PATH", "/usr/bin/true"), want: envSets("LEGION_OMP_PATH", byImage)},
		{name: "Oh My Pi's config root", pod: env("PI_CONFIG_DIR", ".elsewhere"), want: envSets("PI_CONFIG_DIR", bySessions)},
		{name: "Oh My Pi's session store", pod: env("OMP_SESSION_STORAGE", "sql"), want: envSets("OMP_SESSION_STORAGE", byStore)},
		{name: "Oh My Pi's session database", pod: env("OMP_SESSION_SQL_DSN_FILE", "/etc/operator/dsn"), want: envSets("OMP_SESSION_SQL_DSN_FILE", byStore)},
		{name: "the name the session database's URL is mounted under", pod: env("OMP_SESSION_SQL_DSN", "postgres://operator.internal.example/sessions"),
			want: envSets("OMP_SESSION_SQL_DSN", "is the name the providers volume mounts the session database's URL under (runtime.kubernetes.session_store)")},
		{name: "Oh My Pi's config root override", pod: env("OMP_CONFIG_ROOT", "/var/lib/operator/omp"),
			want: envSets("OMP_CONFIG_ROOT", "replaces the config root Oh My Pi keeps the agent directory and a session's path key under (Legion's runtime sets none)")},
		{name: "a variable of the App's git identity", pod: env("JJ_USER", "operator"), want: envSets("JJ_USER", byIdentity)},
		{name: "the identities of the issue's roles", pod: env("LEGION_ROLE_IDENTITIES", `{"implementer":{"name":"x","email":"x@example.invalid"}}`),
			want: envSets("LEGION_ROLE_IDENTITIES", byRoles)},
		{name: "a provider key for the identities of the issue's roles", keys: map[string]string{"LEGION_ROLE_IDENTITIES": "identities"},
			want: keyNames("LEGION_ROLE_IDENTITIES", byRoles)},
		{name: "the launch's role catalog", pod: env(runtime.RoleProfileVariable, "legacy"),
			want: envSets(runtime.RoleProfileVariable, "every launch sets (the role catalog the agent runs)")},
		{name: "a provider key for the launch's role catalog", keys: map[string]string{runtime.RoleProfileVariable: "profile"},
			want: keyNames(runtime.RoleProfileVariable, "every launch sets (the role catalog the agent runs)")},
		{name: "the type of a role's step", pod: env(runtime.RoleTypeVariable, "testing"),
			want: "runtime.kubernetes.pod.env sets LEGION_ROLE_TYPE, which ", prefix: true},
		{name: "a provider key for the type of a role's step", keys: map[string]string{runtime.RoleTypeVariable: "type"},
			want: "provider_keys names LEGION_ROLE_TYPE, which ", prefix: true},
		{name: "a variable pointing at a launch secret", pod: env("ENVOY_TOKEN_FILE", "/etc/envoy"), want: envSets("ENVOY_TOKEN_FILE", byEnvoy)},
		{name: "the image probe's run", pod: env("LEGION_IMAGE_PROBE_RUN", "build"), want: envSets("LEGION_IMAGE_PROBE_RUN", byProbe)},
		{name: "a provider key for the image probe's run", keys: map[string]string{"LEGION_IMAGE_PROBE_RUN": "run"},
			want: keyNames("LEGION_IMAGE_PROBE_RUN", byProbe)},
		{name: "the Dispatch broker's word under dispatch_token_broker", pod: env("DISPATCH_TOKEN_BROKER", "1"), exchange: ExchangeAndBroker,
			want: envSets("DISPATCH_TOKEN_BROKER", byBroker)},
		{name: "a provider key for the Dispatch broker's word under dispatch_token_broker", keys: map[string]string{"DISPATCH_TOKEN_BROKER": "broker"},
			exchange: ExchangeAndBroker, want: keyNames("DISPATCH_TOKEN_BROKER", byBroker)},
		{name: "the Dispatch broker's word without dispatch_token_broker", pod: env("DISPATCH_TOKEN_BROKER", "1")},
		{name: "a provider key for the Dispatch token under dispatch_token_broker", keys: map[string]string{"DISPATCH_TOKEN": "dispatch"},
			exchange: ExchangeAndBroker, want: sharedDispatchToken("DISPATCH_TOKEN")},
		{name: "a provider key for the Dispatch token's pointer under dispatch_token_broker", keys: map[string]string{"DISPATCH_TOKEN_FILE": "dispatch"},
			exchange: ExchangeAndBroker, want: sharedDispatchToken("DISPATCH_TOKEN_FILE")},
		{name: "a provider key for the Dispatch token with the exchange and no broker", keys: map[string]string{"DISPATCH_TOKEN": "dispatch"},
			exchange: ExchangeIdentity, want: keyPointer("DISPATCH_TOKEN", byRuntime)},
		{name: "a provider key for the Dispatch token's pointer with the exchange and no broker", keys: map[string]string{"DISPATCH_TOKEN_FILE": "dispatch"},
			exchange: ExchangeIdentity, want: keyNames("DISPATCH_TOKEN_FILE", byRuntime)},
		{name: "a provider key for the Dispatch token's pointer with no exchange", keys: map[string]string{"DISPATCH_TOKEN_FILE": "dispatch"},
			want: keyNames("DISPATCH_TOKEN_FILE", byRuntime)},
		{name: "a volume Legion names", pod: Pod{Volumes: []corev1.Volume{
			{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "legion-creds"}}},
			{Name: "launcher-tester", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "a"}}},
		}}, want: "runtime.kubernetes.pod.volumes[1].name launcher-tester is a volume Legion puts in every pod"},
		{name: "an issue's own claim", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: IssueClaimName("legion-acme-acme-7-architect")}}},
		}}, want: "runtime.kubernetes.pod.volumes[0].persistent_volume_claim.name issue-legion-acme-acme-7 is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own"},
		{name: "a repository cache's own claim", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: cacheClaimName("legion-acme-cache-acme-widgets-1234abcd")}}},
		}}, want: "runtime.kubernetes.pod.volumes[0].persistent_volume_claim.name cache-legion-acme-cache-acme-widgets-1234abcd is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own"},
		{name: "a tree's claim of the earlier layout", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "tree-legion-share-share-1-architect"}}},
		}}, want: "runtime.kubernetes.pod.volumes[0].persistent_volume_claim.name tree-legion-share-share-1-architect is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own"},
		{name: "an issue pod's own disk", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: SandboxName("legion-acme-acme-7-architect") + "-" + issueVolume}}},
		}}, want: "runtime.kubernetes.pod.volumes[0].persistent_volume_claim.name legion-acme-acme-7-issue is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own"},
		{name: "an issue pod's test database disk", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: SandboxName("legion-acme-acme-7-architect") + "-" + testPGVolume}}},
		}}, want: "runtime.kubernetes.pod.volumes[0].persistent_volume_claim.name legion-acme-acme-7-testpg is a claim Legion makes for an issue's, a tree's or a repository cache's own volume: name a claim of your own"},
		{name: "an operator's claim ending in testpg", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "operator-testpg"}}},
		}}},
		{name: "an operator's claim naming testpg short of its end", pod: Pod{Volumes: []corev1.Volume{
			{Name: "share", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "legion-shared-testpg-data"}}},
		}}},
		{name: "a mount at a path Legion mounts", pod: mountAt("/var/run/legion/launcher"), want: overlaps("/var/run/legion/launcher", "/var/run/legion/launcher", false)},
		{name: "a mount at the test server log's path", pod: mountAt("/var/run/legion/testpg.log"),
			want: overlaps("/var/run/legion/testpg.log", "/var/run/legion/testpg.log", false)},
		{name: "a mount under a path Legion mounts", pod: mountAt("/legion/operator"), want: overlaps("/legion/operator", "/legion", false)},
		{name: "a mount above a path Legion mounts", pod: mountAt("/var/run/legion"), want: overlaps("/var/run/legion", "/var/run/legion/agent-secrets", false)},
		{name: "a mount at the root", pod: mountAt("/"), want: overlaps("/", "/home/legion/.config", false)},
		{name: "a mount where an issue pod holds the home's volumes", pod: mountAt("/var/run/legion/home"),
			want: overlaps("/var/run/legion/home", "/var/run/legion/home", false)},
		{name: "a mount under where an issue pod holds the home's volumes", pod: mountAt("/var/run/legion/home/operator"),
			want: overlaps("/var/run/legion/home/operator", "/var/run/legion/home", false)},
		{name: "a mount at the roles directory spelled through /run", pod: mountAt("/run/legion/roles"),
			want: throughLinks("/run/legion/roles", "/var/run/legion/roles", "/run/legion/roles", "/run/legion/roles")},
		{name: "a mount under the home's volumes spelled through /run", pod: mountAt("/run/legion/home/operator"),
			want: throughLinks("/run/legion/home/operator", "/var/run/legion/home", "/run/legion/home/operator", "/run/legion/home")},
		{name: "a mount under a role's private directory spelled through /run", pod: mountAt("/run/legion/roles/implementer/private"),
			want: throughLinks("/run/legion/roles/implementer/private", "/var/run/legion/roles", "/run/legion/roles/implementer/private", "/run/legion/roles")},
		{name: "a mount above Legion's paths spelled through /run", pod: mountAt("/run/legion"),
			want: throughLinks("/run/legion", "/var/run/legion/agent-secrets", "/run/legion", "/run/legion/agent-secrets")},
		{name: "a mount at the image's git spelled through /bin", pod: mountAt("/bin/git"),
			want: "runtime.kubernetes.pod.volume_mounts[0].mount_path /bin/git overlaps /usr/bin/git (spelled /bin/git against /bin/git, through the worker image's directory links), which the worker image owns: a mount may be neither at, under, nor above one of the image's"},
		{name: "a mount under a path the image owns", pod: mountAt("/opt/omp/bin"), want: overlaps("/opt/omp/bin", "/opt/omp", true)},
		{name: "a mount over a database the image owns", pod: mountAt("/home/legion/.omp/profiles/legion/agent/agent.db"),
			want: overlaps("/home/legion/.omp/profiles/legion/agent/agent.db", "/home/legion/.omp/profiles/legion/agent/agent.db", true)},
		{name: "a mount above the image's bun, gh and jj", pod: mountAt("/usr/local/bin"), want: overlaps("/usr/local/bin", "/usr/local/bin/bun", true)},
		{name: "a mount at the image's Claude Code pin", pod: mountAt("/opt/legion/claude-code"), want: overlaps("/opt/legion/claude-code", "/opt/legion", true)},
		{name: "a mount at the image's bun", pod: mountAt("/usr/local/bin/bun"), want: overlaps("/usr/local/bin/bun", "/usr/local/bin/bun", true)},
		{name: "a mount at the image's jj", pod: mountAt("/usr/local/bin/jj"), want: overlaps("/usr/local/bin/jj", "/usr/local/bin/jj", true)},
		{name: "a mount at the image's git", pod: mountAt("/usr/bin/git"), want: overlaps("/usr/bin/git", "/usr/bin/git", true)},
		{name: "a mount at Legion's reserved state home", pod: mountAt("/home/legion/.local/state"), want: overlapsStateHome("/home/legion/.local/state")},
		{name: "a mount under Legion's reserved state home", pod: mountAt("/home/legion/.local/state/tester"), want: overlapsStateHome("/home/legion/.local/state/tester")},
		{name: "a mount above Legion's reserved state home", pod: mountAt("/home/legion/.local"), want: overlapsStateHome("/home/legion/.local")},
		{name: "a provider key the runtime sets", keys: map[string]string{"PATH": "search_path"}, want: keyNames("PATH", byRuntime)},
		{name: "a provider key the image sets", keys: map[string]string{"HOME": "home"}, want: keyNames("HOME", byImage)},
		{name: "a provider key whose pointer the runtime sets", keys: map[string]string{"DISPATCH_TOKEN": "dispatch"},
			want: keyPointer("DISPATCH_TOKEN", byRuntime)},
		{name: "a provider key for the settings overlays", keys: map[string]string{"PI_CONFIG_FILES": "overlays"},
			want: keyNames("PI_CONFIG_FILES", byOverlays)},
		{name: "a provider key for the config root", keys: map[string]string{"PI_CONFIG_DIR": "root"}, want: keyNames("PI_CONFIG_DIR", bySessions)},
		{name: "a provider key for the session store", keys: map[string]string{"OMP_SESSION_STORAGE": "store"},
			want: keyNames("OMP_SESSION_STORAGE", byStore)},
		{name: "a provider key for the session database's URL", keys: map[string]string{"OMP_SESSION_SQL_DSN": "dsn"},
			want: "provider_keys names OMP_SESSION_SQL_DSN, the file the providers volume mounts the session database's URL as (runtime.kubernetes.session_store): two of the volume's items would share that path"},
		{name: "a provider key of the App's git identity", keys: map[string]string{"GIT_AUTHOR_NAME": "author"},
			want: keyNames("GIT_AUTHOR_NAME", byIdentity)},
		{name: "a provider key a launch secret's pointer names", keys: map[string]string{"ENVOY_TOKEN": "envoy"},
			want: keyPointer("ENVOY_TOKEN", byEnvoy)},
		{name: "a provider key the pod's env also sets", pod: env("OPENAI_BASE_URL", "https://gateway.internal.example"),
			keys: map[string]string{"OPENAI_BASE_URL": "openai_base_url"}, want: keyNames("OPENAI_BASE_URL", byOperator)},
		{name: "a provider key whose pointer the pod's env sets", pod: env("GEMINI_API_KEY_FILE", "/var/run/operator/gemini"),
			keys: map[string]string{"GEMINI_API_KEY": "gemini"}, want: keyPointer("GEMINI_API_KEY", byOperator)},
		{name: "a provider key reading a providers secret's key", keys: map[string]string{"FOO": "NATS_NKEY_SEED"},
			want: "provider_keys names FOO from the providers Secret's key NATS_NKEY_SEED, which the pod mounts as the launch secret NATS_NKEY_SEED: the shim would export that secret into Oh My Pi's environment as FOO"},
		{name: "a provider key reading the session database's URL", keys: map[string]string{"DATABASE_URL": "SESSION_DSN"},
			want: "provider_keys names DATABASE_URL from the providers Secret's key SESSION_DSN, which holds the session database's URL (runtime.kubernetes.session_dsn_secret): the shim would export that URL into Oh My Pi's environment as DATABASE_URL"},
		{name: "the live harnesses' operator pod", pod: fixture, keys: map[string]string{"ANTHROPIC_API_KEY": "anthropic"}},
		{name: "an operator's own overlays, which the role's are composed after",
			pod: Pod{Env: map[string]string{"PI_CONFIG_FILES": "/etc/operator/overlay.yml"}}},
		{name: "an operator's own spend attributes, which the launch's issue and role are composed after",
			pod: Pod{Env: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}},
		{name: "Dispatch's public dashboard", pod: env("DISPATCH_PUBLIC_URL", "https://dispatch.example.org")},
		{name: "a public dashboard with no scheme", pod: env("DISPATCH_PUBLIC_URL", "dispatch.example.org"),
			want: `runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to "dispatch.example.org", which is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens, a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535: boot accepts only a dashboard address every agent's dispatch command reads`},
		{name: "a public dashboard on another scheme", pod: env("DISPATCH_PUBLIC_URL", "ftp://dispatch.example.org"),
			want: `runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to "ftp://dispatch.example.org", which is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens, a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535: boot accepts only a dashboard address every agent's dispatch command reads`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckPod(tc.pod, claim.Roles, tc.keys, testOptions().Tools, []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"}, []string{"NATS_NKEY_SEED"}, postgresStore, tc.exchange, false)
			switch {
			case len(tc.wantDetails) != 0:
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("CheckPod = %v, want refusal starting with %q", err, tc.want)
				}
				reason := strings.TrimPrefix(err.Error(), tc.want)
				for _, detail := range tc.wantDetails {
					if !strings.Contains(reason, detail) {
						t.Errorf("CheckPod refusal reason %q does not explain %q", reason, detail)
					}
				}
			case tc.prefix:
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("CheckPod = %v, want a refusal starting with %q", err, tc.want)
				}
			case tc.want == "" && err != nil:
				t.Fatalf("CheckPod = %v, want no refusal", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("CheckPod = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckPodNamesATokenShapedProviderVariableByNoText(t *testing.T) {
	t.Parallel()
	const pasted, pasted32 = "AKIA" + "MADEUP0123456789", "AKIA" + "QWERTYUIOPASDFGH"
	const ordinary = "OPENAI_API_KEY"
	for _, tc := range []struct {
		name string
		env  func(variable string) map[string]string
		key  string
		want string
	}{
		{"the pod's env sets it", func(v string) map[string]string { return map[string]string{v: "x"} }, "openai",
			"provider_keys names {variable}, which runtime.kubernetes.pod.env sets: a provider key must name a variable nothing else in the pod sets"},
		{"the pod's env sets its pointer", func(v string) map[string]string { return map[string]string{v + "_FILE": "/var/run/operator/key"} }, "openai",
			"provider_keys names {variable}, whose pointer {pointer} runtime.kubernetes.pod.env sets: the shim skips a key whose pointer the pod sets"},
		{"it reads a providers secret's key", nil, "NATS_NKEY_SEED",
			"provider_keys names {variable} from the providers Secret's key NATS_NKEY_SEED, which the pod mounts as the launch secret NATS_NKEY_SEED: the shim would export that secret into Oh My Pi's environment as {variable}"},
		{"it reads the session database's URL", nil, "SESSION_DSN",
			"provider_keys names {variable} from the providers Secret's key SESSION_DSN, which holds the session database's URL (runtime.kubernetes.session_dsn_secret): the shim would export that URL into Oh My Pi's environment as {variable}"},
	} {
		for _, run := range []struct{ label, variable, shown, pointer string }{
			{"a token", pasted, "a variable that holds a token's run", "(its name and _FILE)"},
			{"a base32 token with no digit", pasted32, "a variable that holds a token's run", "(its name and _FILE)"},
			{"an ordinary name", ordinary, ordinary, ordinary + "_FILE"},
		} {
			t.Run(tc.name+" as "+run.label, func(t *testing.T) {
				var pod Pod
				if tc.env != nil {
					pod.Env = tc.env(run.variable)
				}
				want := strings.NewReplacer("{variable}", run.shown, "{pointer}", run.pointer).Replace(tc.want)
				err := CheckPod(pod, claim.Roles, map[string]string{run.variable: tc.key}, testOptions().Tools, []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"},
					[]string{"NATS_NKEY_SEED"}, postgresStore, NoExchange, false)
				if err == nil || err.Error() != want {
					t.Fatalf("CheckPod = %v, want %q", err, want)
				}
			})
		}
	}
}

func TestCheckPodRefusesPICodingAgentDir(t *testing.T) {
	t.Parallel()
	const who = "moves the agent directory Oh My Pi keeps a file session under (Legion's runtime sets none, and keeps every pod's sessions in the database runtime.kubernetes.session_store names)"
	check := func(pod Pod, keys map[string]string) error {
		return CheckPod(pod, claim.Roles, keys, testOptions().Tools, []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"},
			[]string{"NATS_NKEY_SEED"}, postgresStore, NoExchange, false)
	}
	want := "runtime.kubernetes.pod.env sets PI_CODING_AGENT_DIR, which " + who
	if err := check(Pod{Env: map[string]string{"PI_CODING_AGENT_DIR": "/srv/agent"}}, nil); err == nil || err.Error() != want {
		t.Fatalf("CheckPod of an operator's agent directory = %v, want %q", err, want)
	}
	want = "provider_keys names PI_CODING_AGENT_DIR, which " + who + ": a provider key must name a variable nothing else in the pod sets"
	if err := check(Pod{}, map[string]string{"PI_CODING_AGENT_DIR": "agent-dir"}); err == nil || err.Error() != want {
		t.Fatalf("CheckPod of a provider key naming the agent directory = %v, want %q", err, want)
	}
}

func TestCheckPodHoldsDispatchPublicURLToTheAgentsRule(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-public-url.json"))
	if err != nil {
		t.Fatalf("read the public-URL fixture: %v", err)
	}
	var fixture struct{ Valid, Invalid, AgentsOnly []string }
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse the public-URL fixture: %v", err)
	}
	check := func(value string) error {
		return CheckPod(Pod{Env: map[string]string{"DISPATCH_PUBLIC_URL": value}}, claim.Roles, nil, testOptions().Tools,
			[]string{"NATS_NKEY_SEED"}, []string{"NATS_NKEY_SEED"}, postgresStore, NoExchange, false)
	}
	for _, value := range fixture.Valid {
		if err := check(value); err != nil {
			t.Errorf("CheckPod(%q) = %v, want it accepted", value, err)
		}
	}
	const refusal = ", which is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens, a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535: boot accepts only a dashboard address every agent's dispatch command reads"
	for _, value := range append(fixture.Invalid, fixture.AgentsOnly...) {
		shown := fmt.Sprintf("%+q", value)
		if strings.ContainsAny(value, "@?#") {
			shown = redact.URL(value)
		}
		if want := "runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to " + shown + refusal; check(value) == nil || check(value).Error() != want {
			t.Errorf("CheckPod(%q) = %v, want %q", value, check(value), want)
		}
	}
	const password, user = "madeUpDash'boardPassword0123", "madeUpDashboardUser0123"
	err = check("https://" + user + ":" + password + "@dispatch.example.org:0")
	if want := "runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to https://" + redact.URLWithCredentials + refusal; err == nil || err.Error() != want {
		t.Errorf("CheckPod(a dashboard URL with userinfo) = %v, want %q", err, want)
	}
	for _, value := range []string{"https://madeUpDashHead0123/madeUpDashTail0123@dispatch.example.org", "https://madeUpDashHead0123?madeUpDashTail0123@dispatch.example.org"} {
		err := check(value)
		if want := "runtime.kubernetes.pod.env sets DISPATCH_PUBLIC_URL to " + redact.URLNotPrinted + refusal; err == nil || err.Error() != want {
			t.Errorf("CheckPod(%q) = %v, want %q", value, err, want)
		}
	}
}

func TestTheRuntimeRefusesAnOperatorPodCollidingWithLegionsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Options)
		want   string
	}{
		{"an image variable", func(o *Options) { o.Pod.Env = map[string]string{"HOME": "/tmp"} },
			"sandbox runtime: runtime.kubernetes.pod.env sets HOME, which the worker image sets (packages/daemon/docker/worker.Dockerfile ENV)"},
		{"the identities of the issue's roles", func(o *Options) {
			o.Pod.Env = map[string]string{"LEGION_ROLE_IDENTITIES": `{"implementer":{"name":"x","email":"x@example.invalid"}}`}
		}, "sandbox runtime: runtime.kubernetes.pod.env sets LEGION_ROLE_IDENTITIES, which every launch sets (the identities of the issue's roles, which the push step reads)"},
		{"a launch secret's pointer", func(o *Options) {
			o.LaunchSecrets, o.ProviderKeys = []string{"ENVOY_TOKEN"}, map[string]string{"ENVOY_TOKEN": "envoy"}
		}, "sandbox runtime: provider_keys names ENVOY_TOKEN, whose pointer ENVOY_TOKEN_FILE every launch sets (the pointer to the launch secret ENVOY_TOKEN): the shim skips a key whose pointer the pod sets"},
		{"a provider key reading a providers secret's key", func(o *Options) {
			o.LaunchSecrets, o.ProvidersSecrets = []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"}, []string{"NATS_NKEY_SEED"}
			o.ProviderKeys = map[string]string{"FOO": "NATS_NKEY_SEED"}
		}, "sandbox runtime: provider_keys names FOO from the providers Secret's key NATS_NKEY_SEED, which the pod mounts as the launch secret NATS_NKEY_SEED: the shim would export that secret into Oh My Pi's environment as FOO"},
		{"the session database's URL key a providers secret", func(o *Options) {
			o.LaunchSecrets, o.ProvidersSecrets = []string{"ENVOY_TOKEN", "NATS_NKEY_SEED"}, []string{"NATS_NKEY_SEED"}
			o.SessionStore = ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "NATS_NKEY_SEED"}
		}, "sandbox runtime: runtime.kubernetes.session_dsn_secret NATS_NKEY_SEED is the providers Secret's key the pod mounts as the launch secret NATS_NKEY_SEED: name a key of its own for the session database's URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			tc.change(&opts)
			if _, err := configure(opts); err == nil || err.Error() != tc.want {
				t.Fatalf("configure = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheGitOriginInputsAreReservedToTheLaunch(t *testing.T) {
	t.Parallel()
	for _, variable := range []string{runtime.GitBaseURLVariable, workspace.GitOriginCAFileVariable} {
		t.Run(variable, func(t *testing.T) {
			t.Parallel()
			for _, source := range []string{"runtime.kubernetes.pod.env", "provider_keys"} {
				t.Run(source, func(t *testing.T) {
					t.Parallel()
					opts := testOptions()
					opts.GitBaseURL = "https://git.example.test/mirror"
					if source == "runtime.kubernetes.pod.env" {
						opts.Pod.Env = map[string]string{variable: "not-from-the-launch"}
					} else {
						opts.ProviderKeys = map[string]string{variable: "git_origin"}
					}
					_, err := configure(opts)
					if err == nil || !strings.Contains(err.Error(), variable) || !strings.Contains(err.Error(), source) {
						t.Fatalf("configure with %s in %s = %v; want a refusal naming the variable and its input", variable, source, err)
					}
				})
			}
		})
	}
}
