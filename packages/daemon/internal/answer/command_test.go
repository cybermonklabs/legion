package answer

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghtool"
	"github.com/cybermonklabs/legion/packages/daemon/internal/omprpc"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var unrunCredential = config.AnswerCredential{Command: "agent-secrets get anthropic"}

func commandEngine(t *testing.T, credential config.AnswerCredential) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	routes := filepath.Join(dir, "agents-models.yml")
	writeFile(t, routes, agentRoutes(anthropicMessages, "http://127.0.0.1:9/agents"))
	engineDir := filepath.Join(dir, "engine")
	e, err := New(Config{
		OMP: HostOMP{Invocation: "/opt/omp/bin/omp", Release: "omp/18.18.6"}, Dir: engineDir, Start: procgroup.NoReaper,
		Answers: config.Answers{
			RoutesFile: routes,
			Providers: map[config.AnswerProvider]config.AnswerEndpoint{
				"anthropic": {BaseURL: "https://gateway.example/anthropic", Credential: credential},
			},
			Prices: map[string]config.AnswerPrice{
				"anthropic/claude-sonnet-5-5": {Input: 3, Output: 15}, "anthropic/claude-opus-5-5": {Input: 5, Output: 25},
				"anthropic/claude-haiku-5-5": {Input: 1, Output: 5},
			},
			Bounds: config.AnswerBounds{Answer: time.Minute, ModelCalls: 8, OutputTokens: 4000},
		},
		Environ: []string{
			"PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=/tmp/daemon", "LANG=C.UTF-8", "HTTPS_PROXY=http://proxy.example:3128",
			"HOME=/home/legion", "OMP_PROFILE=legion", "PI_PROFILE=legion", "XDG_CONFIG_HOME=/home/legion/.config",
			"XDG_DATA_HOME=/home/legion/.local/share", "PI_CONFIG_FILES=/etc/legion/overlay.yml", "PI_CODING_AGENT_DIR=/home/legion/.omp/agent",
			"OMP_SESSION_STORAGE=file", "LEGION_DAEMON_SECRET=hush", "OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.example",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, engineDir
}

func TestAnswerCommandForEachStore(t *testing.T) {
	e, engineDir := commandEngine(t, unrunCredential)
	raw, err := os.ReadFile(filepath.Join(engineDir, "home", ".omp", "agent", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		MCP struct {
			EnableProjectConfig *bool `yaml:"enableProjectConfig"`
		} `yaml:"mcp"`
		ModelRoles struct {
			Judge string `yaml:"judge"`
		} `yaml:"modelRoles"`
		Retry struct {
			ModelFallback  *bool               `yaml:"modelFallback"`
			FallbackChains map[string][]string `yaml:"fallbackChains"`
		} `yaml:"retry"`
		ContextPromotion struct {
			Enabled *bool `yaml:"enabled"`
		} `yaml:"contextPromotion"`
	}
	if err := yaml.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if enabled := settings.MCP.EnableProjectConfig; enabled == nil || *enabled {
		t.Errorf("the agent directory's config.yml does not set mcp.enableProjectConfig false:\n%s", raw)
	}
	if want := "anthropic/claude-haiku-5-5, anthropic/claude-sonnet-5-5, anthropic/claude-opus-5-5"; settings.ModelRoles.Judge != want {
		t.Errorf("modelRoles.judge = %q; want %q", settings.ModelRoles.Judge, want)
	}
	if chain, ok := settings.Retry.FallbackChains["judge"]; len(settings.Retry.FallbackChains) != 1 || !ok || len(chain) != 0 {
		t.Errorf("retry.fallbackChains = %q; want the judge's empty chain alone:\n%s", settings.Retry.FallbackChains, raw)
	}
	if fallback, promotion := settings.Retry.ModelFallback, settings.ContextPromotion.Enabled; fallback != nil || promotion == nil || *promotion {
		t.Errorf("the settings set retry.modelFallback, or do not set contextPromotion.enabled false:\n%s", raw)
	}
	const session = "01a22637-d184-752b-8683-7fca0ee608ad"
	const row = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-7--/2026-11-19T22-12-27-829Z_" +
		session + ".jsonl"
	for _, tc := range []struct {
		name       string
		store      Store
		resumeArgs []string
		storeEnv   []string
	}{
		{name: "files", store: Store{SessionDir: "/state/sessions/INFRA-7"}, resumeArgs: []string{"--resume", session, "--session-dir", "/state/sessions/INFRA-7"}},
		{name: "database", store: Store{DSNFile: "/run/secrets/session-dsn", SessionFile: row}, resumeArgs: []string{"--resume=" + row},
			storeEnv: []string{"OMP_SESSION_SQL_CREATE_TABLE=0", "OMP_SESSION_SQL_DSN_FILE=/run/secrets/session-dsn", "OMP_SESSION_STORAGE=sql"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Agent: Agent{Session: session}, Store: tc.store}
			work, err := e.workDir()
			if err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 || !strings.HasPrefix(work, filepath.Join(engineDir, "work")+"/") {
				t.Fatalf("working directory %s: %v %v; want a new empty directory under the engine's", work, entries, err)
			}
			p := e.process(req, work)
			want := append([]string{"--mode", "rpc"}, tc.resumeArgs...)
			want = append(want, "--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp", "--config="+work+".yml")
			if !slices.Equal(p.args, want) {
				t.Errorf("args = %q\nwant %q", p.args, want)
			}
			for _, flag := range []string{"--model", "--max-cost", "--max-time", "--session-dir"} {
				if slices.Contains(p.args, flag) && (flag != "--session-dir" || tc.store.SessionDir == "") {
					t.Errorf("args carry %s: %q", flag, p.args)
				}
			}
			if p.dir != work {
				t.Errorf("working directory = %q; want %q", p.dir, work)
			}
			wantEnv := append([]string{
				"AWS_EC2_METADATA_DISABLED=true", "HOME=" + filepath.Join(engineDir, "home"), "HTTPS_PROXY=http://proxy.example:3128",
				"LANG=C.UTF-8", "OMP_MCP_STARTUP_TIMEOUT_MS=0", "OMP_MCP_TIMEOUT_MS=0", "OMP_SESSION_EXCLUSIVE=1",
				"PATH=/usr/local/bin:/usr/bin:/bin", "PI_CODING_AGENT_DIR=" + filepath.Join(engineDir, "home", ".omp", "agent"),
				"TMPDIR=/tmp/daemon",
			}, tc.storeEnv...)
			slices.Sort(wantEnv)
			if !slices.Equal(p.env, wantEnv) {
				t.Errorf("env = %q\nwant %q", p.env, wantEnv)
			}
			for _, entry := range p.env {
				name, _, _ := strings.Cut(entry, "=")
				if name == "OMP_PROFILE" || name == "PI_PROFILE" || name == "PI_CONFIG_FILES" || strings.HasPrefix(name, "XDG_") {
					t.Errorf("env carries %s", entry)
				}
			}
			path, args := e.launch(p)
			if path != "/bin/sh" || !slices.Equal(args[:3], []string{"-c", `exec /opt/omp/bin/omp "$@"`, "omp"}) || !slices.Equal(args[3:], p.args) {
				t.Errorf("launch = %s %q; want the host's launch fragment under /bin/sh with the arguments untouched", path, args)
			}
		})
	}
}

func TestAnAnswersSettingsCarryItsRequestsChains(t *testing.T) {
	e, engineDir := commandEngine(t, unrunCredential)
	shared := filepath.Join(engineDir, "home", ".omp", "agent", "config.yml")
	before, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	type document struct {
		MCP struct {
			EnableProjectConfig *bool `yaml:"enableProjectConfig"`
		} `yaml:"mcp"`
		ModelRoles yaml.Node `yaml:"modelRoles"`
		Retry      struct {
			ModelFallback  *bool               `yaml:"modelFallback"`
			FallbackChains map[string][]string `yaml:"fallbackChains"`
		} `yaml:"retry"`
		ContextPromotion struct {
			Enabled *bool `yaml:"enabled"`
		} `yaml:"contextPromotion"`
	}
	rawChains := []byte(`{
		"anthropic/claude-opus-5-5": ["anthropic/claude-sonnet-5-5", "openai/gpt-5.2"],
		"gateway/*": ["anthropic/*"],
		"vision": ["openai/gpt-5.2"],
		"default": ["anthropic/claude-haiku-5-5"],
		"plan": ["anthropic/claude-opus-5-5"],
		"judge": ["openai/gpt-5.2"]
	}`)
	modelRoles := []byte(`{
		"vision": ["openai/gpt-5.2", "anthropic/claude-sonnet-5-5"],
		"default": "anthropic/claude-opus-5-5:high",
		"smol": null,
		"judge": ["openai/gpt-5.2"],
		"anthropic/claude-opus-5-5": "openai/gpt-5.2",
		"empty": "",
		"whitespace": " \t\n",
		"mixed": ["openai/gpt-5.2", null, 2, true, {"z":2,"a":1}],
		"number": 1.25,
		"boolean": true,
		"object": {"z":1,"a":{"last":2,"first":1}},
		"unicode": "\u0085\u2028\u2029"
	}`)
	chains, err := ParseFallbackChains(rawChains, modelRoles)
	if err != nil {
		t.Fatal(err)
	}
	wantRoles := string(modelRoles)
	clear(rawChains)
	clear(modelRoles)
	const judge = "anthropic/claude-haiku-5-5, anthropic/claude-sonnet-5-5, anthropic/claude-opus-5-5"
	for _, tc := range []struct {
		name      string
		chains    FallbackChains
		fallback  bool
		want      map[string][]string
		rolesJSON string
		roles     []string
	}{
		{name: "a request with chains", chains: chains, fallback: true, want: map[string][]string{
			"anthropic/claude-opus-5-5": {"anthropic/claude-sonnet-5-5", "openai/gpt-5.2"},
			"gateway/*":                 {"anthropic/*"},
			"vision":                    {"openai/gpt-5.2"},
			"default":                   {"anthropic/claude-haiku-5-5"},
			"plan":                      {"anthropic/claude-opus-5-5"},
			"judge":                     {},
		}, rolesJSON: wantRoles,
			roles: []string{"vision", "default", "smol", "anthropic/claude-opus-5-5", "empty", "whitespace", "mixed", "number", "boolean", "object", "unicode"}},
		{name: "a request with none", want: map[string][]string{"judge": {}}},
		{name: "empty objects", chains: parsedFallbackChains(t, "{} \n", "{}"), want: map[string][]string{"judge": {}}},
		{name: "roles without chains", chains: parsedFallbackChains(t, "{}",
			`{"plan":"openai/gpt-5.2","default":"anthropic/claude-sonnet-5-5"}`),
			want: map[string][]string{"judge": {}}, rolesJSON: `{"plan":"openai/gpt-5.2","default":"anthropic/claude-sonnet-5-5"}`,
			roles: []string{"plan", "default"}},
		{name: "an empty chain", chains: parsedFallbackChains(t, `{"default":[]}`, `{"default":"openai/gpt-5.2"}`), fallback: true,
			want: map[string][]string{"default": {}, "judge": {}}, rolesJSON: `{"default":"openai/gpt-5.2"}`, roles: []string{"default"}},
		{name: "only a judge chain", chains: parsedFallbackChains(t, `{"judge":["openai/gpt-5.2"]}`, `{"judge":null,"plan":"openai/gpt-5.2"}`),
			want: map[string][]string{"judge": {}}, rolesJSON: `{"plan":"openai/gpt-5.2"}`, roles: []string{"plan"}},
		{name: "chains without roles", chains: parsedFallbackChains(t, `{"openai/gpt-5.2":[],"judge":[]}`, "{}"), fallback: true,
			want: map[string][]string{"openai/gpt-5.2": {}, "judge": {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, err := e.workDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := e.writeAnswerSettings(Request{FallbackChains: tc.chains}, work); err != nil {
				t.Fatal(err)
			}
			path := work + ".yml"
			if p := e.process(Request{Store: Store{SessionDir: "/state/sessions/INFRA-7"}}, work); !slices.Contains(p.args, "--config="+path) {
				t.Errorf("args = %q; want the overlay %s", p.args, path)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("the answer's settings mode = %v; want 0600", info.Mode().Perm())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("the settings %s holds:\n%s", path, raw)
			var got document
			if err := yaml.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if enabled := got.MCP.EnableProjectConfig; enabled == nil || *enabled {
				t.Errorf("the settings do not set mcp.enableProjectConfig false")
			}
			if promotion := got.ContextPromotion.Enabled; promotion == nil || *promotion {
				t.Errorf("the settings do not set contextPromotion.enabled false")
			}
			assertSettingsKeyOrder(t, "modelRoles", got.ModelRoles, append(slices.Clone(tc.roles), "judge")...)
			want := map[string]any{}
			if tc.rolesJSON != "" {
				if err := json.Unmarshal([]byte(tc.rolesJSON), &want); err != nil {
					t.Fatal(err)
				}
			}
			want["judge"] = judge
			var have map[string]any
			if err := got.ModelRoles.Decode(&have); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(have)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &have); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(have, want) {
				t.Errorf("modelRoles values = %#v; want %#v", have, want)
			}
			for i := 0; i+1 < len(got.ModelRoles.Content); i += 2 {
				if got.ModelRoles.Content[i].Value == "object" {
					object := got.ModelRoles.Content[i+1]
					assertSettingsKeyOrder(t, "role object", *object, "z", "a")
					assertSettingsKeyOrder(t, "nested role object", *object.Content[3], "last", "first")
				}
			}
			switch fallback := got.Retry.ModelFallback; {
			case tc.fallback && (fallback == nil || !*fallback):
				t.Errorf("retry.modelFallback = %v; want true", fallback)
			case !tc.fallback && fallback != nil:
				t.Errorf("retry.modelFallback = %v; want it unset", *fallback)
			}
			if len(got.Retry.FallbackChains) != len(tc.want) {
				t.Errorf("retry.fallbackChains = %q; want %q", got.Retry.FallbackChains, tc.want)
			}
			for key, chain := range tc.want {
				if have, ok := got.Retry.FallbackChains[key]; !ok || !slices.Equal(have, chain) {
					t.Errorf("retry.fallbackChains[%q] = %q (set %v); want %q", key, have, ok, chain)
				}
			}
			after, err := os.ReadFile(shared)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Errorf("the agent directory's config.yml changed:\n%s\nwas:\n%s", after, before)
			}
		})
	}
}

func TestOhMyPiReadsEveryRequestStringOfAnAnswersSettingsBackUnchanged(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	texts := []string{
		"openai/gpt\u20285.2", "openai/gpt\u20295.2", "openai/gpt\u00855.2", "openai/gpt\n5.2", "openai/gpt\r\n5.2",
		"openai/gpt\t5.2", "  openai/gpt-5.2  ",
	}
	roles := []string{`"plain":"openai/gpt-5.2"`, `"null":null`, `"number":42`, `"boolean":true`}
	chains := []string{`"plain":["openai/gpt-5.2","anthropic/claude-sonnet-5-5"]`}
	for i, text := range texts {
		roles = append(roles,
			quote(text)+`:"openai/gpt-5.2"`,
			fmt.Sprintf(`"value %d":%s`, i, quote(text)),
			fmt.Sprintf(`"array %d":[%s,"openai/gpt-5.2"]`, i, quote(text)),
			fmt.Sprintf(`"object %d":{%s:%s,"plain":"openai/gpt-5.2"}`, i, quote(text), quote(text)),
		)
		chains = append(chains, quote(text)+`:["openai/gpt-5.2"]`, fmt.Sprintf(`"chain %d":[%s,"openai/gpt-5.2"]`, i, quote(text)))
	}
	rawRoles, rawChains := "{"+strings.Join(roles, ",")+"}", "{"+strings.Join(chains, ",")+"}"
	e, _ := commandEngine(t, unrunCredential)
	work, err := e.workDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.writeAnswerSettings(Request{FallbackChains: parsedFallbackChains(t, rawChains, rawRoles)}, work); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	testbin.OMPHome(t, omp, home)
	var stderr strings.Builder
	list := exec.CommandContext(testwait.Context(t), omp, "config", "list", "--json")
	list.Dir, list.Stderr = work, &stderr
	list.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "PI_CONFIG_FILES=" + settingsFile(work)}
	out, err := list.Output()
	if err != nil {
		t.Fatalf("omp config list --json: %v: %s", err, stderr.String())
	}
	var listed struct {
		ModelRoles struct {
			Value map[string]any `json:"value"`
		} `json:"modelRoles"`
		FallbackChains struct {
			Value map[string]any `json:"value"`
		} `json:"retry.fallbackChains"`
		CrossInstance struct {
			Value *bool `json:"value"`
		} `json:"task.crossInstance"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		t.Fatalf("omp config list --json printed no settings: %v", err)
	}
	if read := listed.CrossInstance.Value; read == nil || *read {
		t.Errorf("Oh My Pi does not read task.crossInstance false, which the daemon sets for every agent, from the answer's settings")
	}
	var wantRoles, wantChains map[string]any
	if err := json.Unmarshal([]byte(rawRoles), &wantRoles); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(rawChains), &wantChains); err != nil {
		t.Fatal(err)
	}
	delete(listed.ModelRoles.Value, "judge")
	delete(listed.FallbackChains.Value, "judge")
	for _, read := range []struct {
		name      string
		got, want map[string]any
	}{
		{"modelRoles", listed.ModelRoles.Value, wantRoles},
		{"retry.fallbackChains", listed.FallbackChains.Value, wantChains},
	} {
		for key, want := range read.want {
			if got, ok := read.got[key]; !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("Oh My Pi read %s[%q] as %#v (present %t); want %#v", read.name, key, got, ok, want)
			}
		}
		for key, got := range read.got {
			if _, ok := read.want[key]; !ok {
				t.Errorf("Oh My Pi read %s[%q] = %#v, a key the request does not hold", read.name, key, got)
			}
		}
	}
	if t.Failed() {
		raw, err := os.ReadFile(settingsFile(work))
		t.Logf("the settings Oh My Pi read (%v):\n%s", err, raw)
	}
}

func TestARequestNamesTheRowItsDatabaseStoreResumes(t *testing.T) {
	const session = "01a22637-d184-752b-8683-7fca0ee608ad"
	const folder = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-7--"
	const row = folder + "/2026-11-19T22-12-27-829Z_" + session + ".jsonl"
	const dsnFile = "/run/secrets/session-dsn"
	for _, tc := range []struct {
		name    string
		store   Store
		refusal string
	}{
		{"a files store", Store{SessionDir: "/state/sessions/INFRA-7"}, ""},
		{"a database store naming a row of the session", Store{DSNFile: dsnFile, SessionFile: row}, ""},
		{"a database store naming no row", Store{DSNFile: dsnFile}, "names a DSN file and no session table key to resume"},
		{"a files store naming a row", Store{SessionDir: "/state/sessions/INFRA-7", SessionFile: row}, "names the session table key " + strconv.Quote(row) + " under a files store"},
		{"a relative session table key", Store{DSNFile: dsnFile, SessionFile: strings.TrimPrefix(row, "/")}, "the session table key " + strconv.Quote(strings.TrimPrefix(row, "/")) + " is not absolute"},
		{"a database store naming a row the id table found under another name", Store{DSNFile: dsnFile, SessionFile: folder + "/current.jsonl"}, ""},
		{"a key ending in a slash", Store{DSNFile: dsnFile, SessionFile: row + "/"}, "names no session file"},
		{"a key that names no session file", Store{DSNFile: dsnFile, SessionFile: folder + "/.jsonl"}, "names no session file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{
				Agent:    Agent{Session: session, GHUsage: ghtool.Usage{Repository: ghrepo.MustParse("acme/widgets")}},
				Store:    tc.store,
				Question: Question{ID: "q-1", Text: "Is it open?"},
				GH:       &fakeGH{},
			}
			err := req.validate()
			switch {
			case tc.refusal == "" && err != nil:
				t.Fatalf("validate = %v; want the request taken", err)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
				t.Fatalf("validate = %v; want the refusal saying %q", err, tc.refusal)
			}
		})
	}
}

func TestAnswerWritesTheRoutes(t *testing.T) {
	const fileKey = "file-key-7c1d"
	keyDir := t.TempDir()
	keyFile := filepath.Join(keyDir, "the operator's key")
	writeFile(t, keyFile, fileKey+"\n")
	for _, tc := range []struct {
		name       string
		credential config.AnswerCredential
		command    string
	}{
		{name: "api_key_file", credential: config.AnswerCredential{File: keyFile}, command: "cat -- '" + keyDir + `/the operator'\''s key'`},
		{name: "api_key_command", credential: unrunCredential, command: "agent-secrets get anthropic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, engineDir := commandEngine(t, tc.credential)
			apiKey := "!cd -- '" + engineDir + "/keys-cwd' || exit 1; " + tc.command
			path := filepath.Join(engineDir, "home", ".omp", "agent", "models.yml")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("routes mode = %v; want 0600", info.Mode().Perm())
			}
			for _, dir := range []string{engineDir, filepath.Join(engineDir, "home"), filepath.Join(engineDir, "work"), filepath.Join(engineDir, "keys-cwd")} {
				if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
					t.Errorf("%s: %v %v; want a 0700 directory", dir, info, err)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(engineDir, "keys-cwd")); err != nil || len(entries) != 0 {
				t.Errorf("the key directory holds %v (%v); want it empty", entries, err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var routes struct {
				Providers map[string]struct {
					BaseURL string            `yaml:"baseUrl"`
					APIKey  string            `yaml:"apiKey"`
					API     string            `yaml:"api"`
					Headers map[string]string `yaml:"headers"`
					Models  []map[string]any  `yaml:"models"`
				} `yaml:"providers"`
			}
			if err := yaml.Unmarshal(raw, &routes); err != nil {
				t.Fatal(err)
			}
			if len(routes.Providers) != 1 {
				t.Fatalf("routes name providers %v; want anthropic alone:\n%s", routes.Providers, raw)
			}
			route := routes.Providers["anthropic"]
			if route.BaseURL != "https://gateway.example/anthropic" || route.APIKey != apiKey || route.API != "anthropic-messages" {
				t.Errorf("anthropic's route = %+v; want apiKey %q", route, apiKey)
			}
			if route.Headers["X-Api-Key"] != apiKey || route.Headers["X-Team"] != "legion" {
				t.Errorf("anthropic's headers = %v; want the key header on the key command and the rest kept", route.Headers)
			}
			if len(route.Models) != 1 || route.Models[0]["maxTokens"] != 4000 || route.Models[0]["omitMaxOutputTokens"] != nil {
				t.Errorf("anthropic's models = %v; want maxTokens 4000 and no omitMaxOutputTokens", route.Models)
			}
			if strings.Contains(string(raw), "agents-own-key") || strings.Contains(string(raw), "elsewhere") || strings.Contains(string(raw), fileKey) {
				t.Errorf("the routes keep a key or a provider answers does not name:\n%s", raw)
			}
			if tc.credential.File == "" {
				return
			}
			run := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", strings.TrimPrefix(route.APIKey, "!"))
			run.Env = []string{"PATH=/usr/bin:/bin"}
			if out, err := run.Output(); err != nil || string(out) != fileKey+"\n" {
				t.Errorf("the key command under /bin/sh printed %q (%v); want the file's key", out, err)
			}
		})
	}
}

var replyPlum = toolUse{id: "call_r", name: "reply", input: `{"kind":"answered","text":"The code word is plum.","needs":""}`}

func TestAnswerReadsTheKeyAgainAfterA401(t *testing.T) {
	t.Parallel()
	const keyA, keyB = "engine-key-a-51e0", "engine-key-b-93c7"
	dir := t.TempDir()
	dirs, environ, command := filepath.Join(dir, "dirs"), filepath.Join(dir, "environ"), filepath.Join(dir, "print-key")
	script := "#!/bin/sh\n" +
		"env > " + shellprefix.Literal(environ) + "\n" +
		"if [ -e " + shellprefix.Literal(dirs) + " ]; then key=" + keyB + "; else key=" + keyA + "; fi\n" +
		"pwd >> " + shellprefix.Literal(dirs) + "\n" +
		"echo \"$key\"\n"
	if err := testexec.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, anthropicMessages, withCredential(config.AnswerCredential{Command: command}))
	recorded := filepath.Join(r.dir, "agent-work")
	if info, err := os.Stat(recorded); err != nil || !info.IsDir() {
		t.Fatalf("the session's recorded working directory %s: %v %v; want it in place, as on a tmux host", recorded, info, err)
	}
	daemon := []string{"PATH=/usr/bin:/bin", "no_proxy=127.0.0.1", "HOME=/home/legion", "OMP_PROFILE=legion", "LEGION_DAEMON_SECRET=hush"}
	var err error
	if r.engine, err = New(Config{OMP: r.engine.omp, Dir: filepath.Join(r.dir, "engine"), Answers: r.answers, Environ: daemon, Start: procgroup.NoReaper}); err != nil {
		t.Fatal(err)
	}
	r.stand.accept(keyB)
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, replyPlum)})
	reply := r.answer(r.request())
	if reply.Fault != "" || reply.Text != "The code word is plum." {
		t.Errorf("reply = %+v; want the stand-in's reply once the key command printed B", reply)
	}
	var sent []string
	for _, request := range r.stand.requests()[before:] {
		sent = append(sent, request.header.Get("Authorization")+" / X-Api-Key "+request.header.Get("X-Api-Key"))
	}
	if want := []string{"Bearer " + keyA + " / X-Api-Key " + keyA, "Bearer " + keyB + " / X-Api-Key " + keyB}; !slices.Equal(sent, want) {
		t.Errorf("the model requests carried %q; want A, refused, then B", sent)
	}
	keys := filepath.Join(r.dir, "engine", "keys-cwd")
	if raw, err := os.ReadFile(dirs); err != nil || string(raw) != keys+"\n"+keys+"\n" {
		t.Errorf("the key command ran in %q (%v); want twice, each in the engine's key directory %s and never in the session's %s", raw, err, keys, recorded)
	}
	raw, err := os.ReadFile(environ)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		name, value, _ := strings.Cut(line, "=")
		got[name] = value
		if strings.Contains(value, keyA) || strings.Contains(value, keyB) {
			t.Errorf("the key command's environment carries a key in %s", name)
		}
	}
	if got["PATH"] != "/usr/bin:/bin" || got["no_proxy"] != "127.0.0.1" || got["HOME"] != filepath.Join(r.dir, "engine", "home") {
		t.Errorf("the key command's PATH, no_proxy and HOME = %q, %q, %q; want the daemon's, the daemon's and the engine's home", got["PATH"], got["no_proxy"], got["HOME"])
	}
	for _, name := range []string{"OMP_PROFILE", "LEGION_DAEMON_SECRET"} {
		if value, ok := got[name]; ok {
			t.Errorf("the key command's environment carries the daemon's %s=%s", name, value)
		}
	}
}

func TestAnswerReadsAKeyFileThroughItsCommand(t *testing.T) {
	t.Parallel()
	const fileKey = "file-key-7c1d"
	keyFile := filepath.Join(t.TempDir(), "the operator's keys", "anthropic key")
	writeFile(t, keyFile, fileKey+"\n")
	r := newRig(t, anthropicMessages, withCredential(config.AnswerCredential{File: keyFile}))
	r.stand.accept(fileKey)
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, replyPlum)})
	reply := r.answer(r.request())
	if reply.Fault != "" || reply.Text != "The code word is plum." {
		t.Errorf("reply = %+v; want the stand-in's reply on the file's key", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 || requests[0].header.Get("Authorization") != "Bearer "+fileKey || requests[0].header.Get("X-Api-Key") != fileKey {
		for _, request := range requests {
			t.Logf("a model request carried Authorization %q, X-Api-Key %q", request.header.Get("Authorization"), request.header.Get("X-Api-Key"))
		}
		t.Errorf("the stand-in got %d model requests; want one carrying the file's key", len(requests))
	}
	err := filepath.WalkDir(filepath.Join(r.dir, "engine"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), fileKey) {
			t.Errorf("the engine's file %s holds the key", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

const keyCommandFailure = "The apiKey command for provider anthropic produced no key"

func TestAnswerRunsNothingOfAKeyCommandWhoseDirectoryIsGone(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages, withCredential(config.AnswerCredential{Command: "echo leaked > leak; echo key"}),
		withBounds(func(b *config.AnswerBounds) { b.Answer = 10 * time.Second }))
	recorded := filepath.Join(r.dir, "agent-work")
	if info, err := os.Stat(recorded); err != nil || !info.IsDir() {
		t.Fatalf("the session's recorded working directory %s: %v %v; want it in place, as on a tmux host", recorded, info, err)
	}
	if err := os.Remove(filepath.Join(r.dir, "engine", "keys-cwd")); err != nil {
		t.Fatal(err)
	}
	before := len(r.stand.requests())
	reply := r.answer(r.request())
	if reply.Fault != AnswerSeconds || reply.Kind != NotAnswered || reply.Text != "" || reply.Needs != "" {
		t.Errorf("reply = %+v; want AnswerSeconds, not answered and nothing to post", reply)
	}
	for _, request := range r.stand.requests()[before:] {
		t.Errorf("a model request reached the stand-in, carrying Authorization %q", request.header.Get("Authorization"))
	}
	var failed []string
	for _, file := range testbin.SessionFiles(t, r.sessions) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			var entry struct {
				Type    string         `json:"type"`
				Message omprpc.Message `json:"message"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil || entry.Type != "message" || entry.Message.Role != omprpc.RoleAssistant {
				continue
			}
			if entry.Message.StopReason == "error" && strings.Contains(entry.Message.ErrorMessage, keyCommandFailure) {
				failed = append(failed, entry.Message.ErrorMessage)
			}
		}
	}
	if len(failed) == 0 {
		t.Errorf("the session records no model call failed on %q; want the key command run at least once", keyCommandFailure)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(cwd, "leak")); !os.IsNotExist(err) {
		t.Errorf("the test's own working directory holds a leak file (%v)", err)
	}
	err = filepath.WalkDir(r.dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "leak" {
			t.Errorf("the key command wrote %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnswerRunsThePinnedOMPOnAFilesStoreSession(t *testing.T) {
	t.Parallel()
	r := newRig(t, anthropicMessages)
	if err := os.RemoveAll(filepath.Join(r.dir, "agent-work")); err != nil {
		t.Fatal(err)
	}
	before := len(r.stand.requests())
	var observed []string
	observe := func() {
		pids := processesResuming(t, r.session)
		if len(pids) != 1 {
			observed = append(observed, fmt.Sprintf("%d processes resume the session: %v", len(pids), pids))
			return
		}
		proc := filepath.Join("/proc", strconv.Itoa(pids[0]))
		cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
		entries, _ := os.ReadDir(cwd)
		if err != nil || !strings.HasPrefix(cwd, filepath.Join(r.dir, "engine", "work")+"/answer-") || len(entries) != 0 {
			observed = append(observed, fmt.Sprintf("the process runs in %q (%v), holding %v", cwd, err, entries))
		}
		environ, err := os.ReadFile(filepath.Join(proc, "environ"))
		if err != nil {
			observed = append(observed, err.Error())
			return
		}
		for _, entry := range strings.Split(string(environ), "\x00") {
			if name, _, _ := strings.Cut(entry, "="); name == "OMP_PROFILE" || name == "PI_PROFILE" || name == "PI_CONFIG_FILES" || strings.HasPrefix(name, "XDG_") {
				observed = append(observed, "the process's environment carries "+entry)
			}
		}
		if !slices.Contains(strings.Split(string(environ), "\x00"), "OMP_SESSION_EXCLUSIVE=1") {
			observed = append(observed, "the process's environment lacks OMP_SESSION_EXCLUSIVE=1")
		}
	}
	r.stand.then(step{during: observe, body: anthropicMessages.calls(standInUsage, toolUse{id: "call_r", name: "reply", input: `{"kind":"answered","text":"The code word is plum.","needs":""}`})})
	reply := r.answer(r.request())
	if reply.Fault != "" || reply.Text != "The code word is plum." || reply.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("reply = %+v", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d model requests for the answer; want 1", len(requests))
	}
	body := requests[0].body
	if !holds(body, "Remember this: the code word is plum.") || !holds(body, "Noted: the code word is plum.") {
		t.Errorf("the answer's request does not carry the agent's conversation:\n%.3000s", body)
	}
	if entries, err := os.ReadDir(filepath.Join(r.dir, "engine", "work")); err != nil || len(entries) != 0 {
		t.Errorf("the engine's work directory after the answer holds %v (%v); want the answer's directory removed", entries, err)
	}
	if len(observed) > 0 {
		t.Errorf("during the answer: %q", observed)
	}
	if files := testbin.SessionFiles(t, r.sessions); len(files) != 1 || !strings.Contains(files[0], r.session) {
		t.Errorf("session files = %v; want the agent's one session, %s", files, r.session)
	}
	if running := processesResuming(t, r.session); len(running) > 0 {
		t.Errorf("Oh My Pi processes still resume the session after the answer: %v", running)
	}
}

func TestAnswerRunsThePinnedOMPOnADatabaseStoreSession(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_answer_sessions_test")
	ctx := context.Background()
	conn, err := ompsessions.Connect(ctx, dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, anthropicMessages, withDatabase(dsnFile))
	row, found, unlisted, err := ompsessions.FindByID(ctx, conn, r.session)
	if err != nil || !found || unlisted {
		t.Fatalf("the session table's row of %s = %q, %v, unlisted %v, %v; want the agent's session through its id row", r.session, row, found, unlisted, err)
	}
	if row != r.sessionFile {
		t.Fatalf("the session table's row of %s is %s; want the session file the agent's Oh My Pi reports, %s", r.session, row, r.sessionFile)
	}
	agentSessions := filepath.Join(r.dir, "agent-home", ".omp", "agent", "sessions") + string(filepath.Separator)
	if !strings.HasPrefix(row, agentSessions) {
		t.Fatalf("the agent's session is the row %s; want it under the agent home's sessions directory, %s", row, agentSessions)
	}
	before := len(r.stand.requests())
	r.stand.then(step{body: anthropicMessages.calls(standInUsage, replyPlum)})
	req := r.request()
	req.Store = Store{DSNFile: dsnFile, SessionFile: row}
	reply := r.answer(req)
	if reply.Fault != "" || reply.Kind != Answered || reply.Text != "The code word is plum." || reply.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("reply = %+v", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d model requests for the answer; want 1", len(requests))
	}
	body := requests[0].body
	if !holds(body, "Remember this: the code word is plum.") || !holds(body, "Noted: the code word is plum.") {
		t.Errorf("the answer's request does not carry the agent's conversation:\n%.3000s", body)
	}
	content, ok, err := ompsessions.Read(ctx, conn, row)
	if err != nil || !ok || !strings.Contains(string(content), req.Question.Text) {
		t.Errorf("the agent's session row after the answer: %v, %v; want it to hold the question %q:\n%.3000s", ok, err, req.Question.Text, content)
	}
	if entries, err := os.ReadDir(filepath.Join(r.dir, "engine", "work")); err != nil || len(entries) != 0 {
		t.Errorf("the engine's work directory after the answer holds %v (%v); want the answer's directory removed", entries, err)
	}
}

func TestHostCheck(t *testing.T) {
	ctx := context.Background()
	omp := testbin.OMP(t)
	dir := t.TempDir()
	older := filepath.Join(dir, "omp-older")
	writeFile(t, older, "#!/bin/sh\necho 'omp/18.18.5'\n")
	spaced := filepath.Join(dir, "omp-spaced")
	writeFile(t, spaced, "#!/bin/sh\nprintf '\\nomp 18.18.6  (fork)\\nmore\\n'\n")
	for _, script := range []string{older, spaced} {
		if err := os.Chmod(script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := func(ompPath string) func(string) string {
		return envOf(map[string]string{"LEGION_OMP_PATH": ompPath, "PATH": "/usr/bin:/bin", "HOME": dir})
	}
	refusals := []struct {
		name, invocation, ompPath, agents, reason string
	}{
		{name: "no omp named", agents: "omp/18.18.6", reason: "omp_invocation is not set"},
		{name: "omp missing", ompPath: filepath.Join(dir, "absent"), agents: "omp/18.18.6", reason: "LEGION_OMP_PATH is not an executable"},
		{name: "another release", ompPath: older, agents: "omp/18.18.6", reason: "runs Oh My Pi omp/18.18.5"},
		{name: "agents' release unknown", ompPath: omp, agents: "unread", reason: "the agents' Oh My Pi release is unknown"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			host, err := CheckHost(ctx, tc.invocation, env(tc.ompPath), procgroup.NoReaper, tc.agents)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("CheckHost = %+v, %v; want a refusal naming %q", host, err, tc.reason)
			}
		})
	}
	t.Run("the agents' release", func(t *testing.T) {
		version := exec.CommandContext(testwait.Context(t), omp, "--version")
		version.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir}
		printed, err := version.Output()
		if err != nil {
			t.Fatal(err)
		}
		agents := strings.TrimSpace(string(printed))
		host, err := CheckHost(ctx, "", env(omp), procgroup.NoReaper, agents)
		if err != nil {
			t.Fatal(err)
		}
		if host.Release != agents || !strings.Contains(host.Invocation, "omp") {
			t.Errorf("host = %+v", host)
		}
	})
	t.Run("the agents' release in the probe's form", func(t *testing.T) {
		if _, err := CheckHost(ctx, "", env(spaced), procgroup.NoReaper, "omp_18.18.6_(fork)"); err != nil {
			t.Fatal(err)
		}
	})
}
