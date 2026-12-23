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

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/omprpc"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unrunCredential is an api_key_command, for the tests that build an engine and run no model call.
var unrunCredential = config.AnswerCredential{Command: "agent-secrets get anthropic"}

// commandEngine is an engine built over a routes file and an environment that carries every
// variable an answer's Oh My Pi must not get, its provider's key given by credential, for the tests
// that only read what it would start.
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

// TestAnswerCommandForEachStore builds an answer's Oh My Pi for a files store and for a database
// store: `--mode rpc`, the session it resumes, every off flag, the answer's own settings file beside
// its working directory as the overlay that outranks a project's settings, and no --model,
// --max-cost or --max-time. A files store's session is `--resume <the full session id>
// --session-dir <dir>`; a database store's is `--resume=<the session table's key>` alone
// (Store.SessionFile), the row's path as the role launcher hands it, with no --session-dir. Each
// has OMP_SESSION_EXCLUSIVE=1, OMP_MCP_STARTUP_TIMEOUT_MS=0 and OMP_MCP_TIMEOUT_MS=0, the engine's
// own home and agent directory, an empty working directory, and an environment of the engine's
// listed names alone, with no OMP_PROFILE, PI_PROFILE, XDG_* or PI_CONFIG_FILES, no variable
// carrying a provider's key, and nothing else of the daemon's. The agent directory's settings,
// which every answer shares, load no project's MCP servers (mcp.enableProjectConfig false), give
// the judge role the models answers.prices prices, cheapest first, with no fallback past them, move
// the answer to no larger model (contextPromotion.enabled false), and hold no request's chains and
// no retry.modelFallback.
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

// TestAnAnswersSettingsCarryItsRequestsChains writes the answer's own --config overlay for
// requests with chains, no chains, empty objects, an empty chain and only a judge chain. It keeps
// configured chains and the raw merged modelRoles record in their separate request orders, even
// roles no chain names and roles with no chains at all. Every role value stays unchanged, null
// included. Judge's assignment stays the engine's own and its chain stays empty. Non-judge chains
// set retry.modelFallback true; none leave it unset. Reusing either input changes nothing. Each
// file keeps mcp.enableProjectConfig and contextPromotion.enabled false, is 0600, and leaves the
// shared config.yml holding no request's chains or role entries.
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
	clear(rawChains) // The caller may discard or reuse both JSON objects after parsing.
	clear(modelRoles)
	const judge = "anthropic/claude-haiku-5-5, anthropic/claude-sonnet-5-5, anthropic/claude-opus-5-5"
	for _, tc := range []struct {
		name      string
		chains    FallbackChains
		fallback  bool
		want      map[string][]string
		rolesJSON string
		// roles are the raw record's keys in the file's order, before judge.
		roles []string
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
			// JSON gives YAML's integer and float representations the same comparison type.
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

// TestOhMyPiReadsEveryRequestStringOfAnAnswersSettingsBackUnchanged writes an answer's settings
// (ParseFallbackChains, writeAnswerSettings) for a request whose strings each hold one of U+2028,
// U+2029, U+0085, \n, \r\n, a tab, or leading and trailing spaces: as a role's key, as a role's
// value alone, inside an array and as an object's key and value, as a chain's key and as a
// selector, beside a plain model selector and the non-string role values null, a number and a
// boolean. The pinned Oh My Pi reads the file back (`omp config list --json`, the file named by
// PI_CONFIG_FILES, in an empty HOME and the answer's empty working directory), and every role entry
// but the engine's judge and every chain is the request's JSON value, with no key added. The reader
// is the pinned Oh My Pi itself, which reads settings with Bun's YAML reader, since CI's daemon-go
// legs install no Bun. yaml.v3 writes a U+2028 or U+2029 of a plain or single-quoted scalar raw and
// indents the text after it, and that reader keeps the indentation in the string.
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
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		t.Fatalf("omp config list --json printed no settings: %v", err)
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

// TestARequestNamesTheRowItsDatabaseStoreResumes refuses a request whose store does not name the
// session process hands Oh My Pi (Request.validate): a database store with no session table key, a
// files store that carries one, a relative key, which Oh My Pi would resolve against the answer's
// empty working directory, and a key whose last element does not end in `_<the session's
// id>.jsonl`, the suffix ompsessions.FindByID matches: a row of another session, a subagent's file
// under the session's own, and a key ending in a `/`. A database store naming a row of the session,
// and a files store naming none, are taken.
func TestARequestNamesTheRowItsDatabaseStoreResumes(t *testing.T) {
	const session = "01a22637-d184-752b-8683-7fca0ee608ad"
	const folder = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-7--"
	const row = folder + "/2026-11-19T22-12-27-829Z_" + session + ".jsonl"
	const dsnFile = "/run/secrets/session-dsn"
	for _, tc := range []struct {
		name    string
		store   Store
		refusal string // "" for a request taken
	}{
		{"a files store", Store{SessionDir: "/state/sessions/INFRA-7"}, ""},
		{"a database store naming a row of the session", Store{DSNFile: dsnFile, SessionFile: row}, ""},
		{"a database store naming no row", Store{DSNFile: dsnFile}, "names a DSN file and no session table key to resume"},
		{"a files store naming a row", Store{SessionDir: "/state/sessions/INFRA-7", SessionFile: row}, "names the session table key " + strconv.Quote(row) + " under a files store"},
		{"a relative session table key", Store{DSNFile: dsnFile, SessionFile: strings.TrimPrefix(row, "/")}, "the session table key " + strconv.Quote(strings.TrimPrefix(row, "/")) + " is not absolute"},
		{"a row of another session", Store{DSNFile: dsnFile, SessionFile: folder + "/2026-11-19T22-12-27-829Z_01a22637-d184-752b-8683-7fca0ee608ae.jsonl"}, "is no row of session " + session},
		{"a subagent's file of the session", Store{DSNFile: dsnFile, SessionFile: strings.TrimSuffix(row, ".jsonl") + "/0-scout.jsonl"}, "is no row of session " + session},
		{"a key ending in a slash", Store{DSNFile: dsnFile, SessionFile: row + "/"}, "is no row of session " + session},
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

// TestAnswerWritesTheRoutes reads the routes the engine writes into its own agent directory from
// the agents' routes file: the provider answers.providers names and no other, with answers' base
// URL and the provider's key command in place of the agents' endpoint, key and key header, each
// model limited to the output_tokens bound, and no key in the file. Each key command first enters
// the engine's empty key directory or ends (`cd -- '<engine>/keys-cwd' || exit 1;`); then an
// api_key_command is the command, and an api_key_file, whose path holds a space and a quote, is
// `cat --` and the path as one shell word, which prints the file's key under /bin/sh.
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

// replyPlum is a stand-in turn that replies the answer every key test expects.
var replyPlum = toolUse{id: "call_r", name: "reply", input: `{"kind":"answered","text":"The code word is plum.","needs":""}`}

// TestAnswerReadsTheKeyAgainAfterA401 answers at a stand-in that refuses key A with a 401 and takes
// key B, with the provider's key from an api_key_command that prints A on its first run and B on
// every later one: Oh My Pi runs the route's key command when the model call needs the key and
// again after the 401 (keyCommand), so the answer is the stand-in's reply, its accepted request
// carries B in its Authorization and in the key header, and the command ran twice. The session's
// recorded working directory exists, as the agent's checkout does on a tmux host, and Oh My Pi
// resumes into it; the command still runs in the engine's key directory each time, never there.
// It runs in the environment of the answer's Oh My Pi: of the daemon's variables PATH and the proxy
// variables reach it and nothing else does, HOME is the engine's, and no variable carries a key.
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

// TestAnswerReadsAKeyFileThroughItsCommand answers at a stand-in that takes only the key of an
// api_key_file whose path holds a space and a quote: the route's key command prints the file
// (keyCommand), so the model request carries the file's key in its Authorization and in the key
// header, and no file of the engine's holds the key.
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
		if err != nil || entry.IsDir() {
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

// keyCommandFailure is the error Oh My Pi records on the model call whose provider's key command
// printed no key (ApiKeyCommandError, config/api-key-resolver.ts at the pin).
const keyCommandFailure = "The apiKey command for provider anthropic produced no key"

// TestAnswerRunsNothingOfAKeyCommandWhoseDirectoryIsGone removes the engine's key directory after
// New and answers with an api_key_command that writes a file where it runs and then prints a key,
// `echo leaked > leak; echo key`, while the session's recorded working directory exists, as on a
// tmux host, so Oh My Pi starts the key command there: the `cd` into the key directory fails and
// ends the shell before either part of the command runs (keyCommand). The answer is bounded at 10
// seconds, past Oh My Pi's first model call and short of its 30-second wait before it runs a key
// command that printed nothing again, so it ends as AnswerSeconds, not answered and posting
// nothing. The key command ran: the session records that first model call as failed on a key
// command that printed no key. And nothing of it ran: no model request reached the stand-in, and
// no leak file is written, in the recorded directory or anywhere else the test owns.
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

// TestAnswerRunsThePinnedOMPOnAFilesStoreSession runs the pinned Oh My Pi with the engine's command
// on a files-store session the agent's own Oh My Pi made: the model request carries the agent's
// conversation, the one process resuming the session runs in the engine's empty working directory
// under the environment the engine built, the session keeps its one file, the answer is the
// stand-in's reply, and the process has ended. The agent's own working directory is removed first,
// as it is absent from a Kubernetes daemon's host: Oh My Pi resumes into a session's recorded
// working directory whenever it can enter it, and into its launch directory only otherwise
// (session-manager.ts at the pin, SessionManager's open).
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

// TestAnswerRunsThePinnedOMPOnADatabaseStoreSession runs the pinned Oh My Pi with the engine's
// command on a database-store session the agent's own Oh My Pi made, under OMP_SESSION_STORAGE=sql
// in the agent's own working directory, as a pod's agent runs (agentSession): the session is a row
// of the session table, and the row the test resolves from the session's id, as the role launcher
// does (ompsessions.FindByID, launcher.sessionByID), is the session file the agent's Oh My Pi
// reports (rig.sessionFile, omprpc.State.SessionFile), which lies under the sessions directory of
// the agent's home, not of the engine's. The answer runs from the engine's own empty working
// directory on Store{DSNFile, SessionFile}: it is the stand-in's reply, the stand-in got the
// answer's one model request, and that request carries the agent's conversation, so the process
// resumed that exact row, which holds the question after. Handed the bare id in place of the row,
// Oh My Pi would look the id up in the folder of the answer's working directory, which holds no
// row, and exit at its start (Engine.process).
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
	row, found, err := ompsessions.FindByID(ctx, conn, r.session)
	if err != nil || !found {
		t.Fatalf("the session table's row of %s = %q, %v, %v; want the agent's session", r.session, row, found, err)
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

// TestHostCheck refuses, with the reason, a host whose Oh My Pi is missing or whose `--version`
// release is not the agents' release, and accepts one whose release is the same.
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
		host, err := CheckHost(ctx, "", env(omp), procgroup.NoReaper, "omp/18.18.6")
		if err != nil {
			t.Fatal(err)
		}
		if host.Release != "omp/18.18.6" || !strings.Contains(host.Invocation, "omp") {
			t.Errorf("host = %+v", host)
		}
	})
	t.Run("the agents' release in the probe's form", func(t *testing.T) {
		if _, err := CheckHost(ctx, "", env(spaced), procgroup.NoReaper, "omp_18.18.6_(fork)"); err != nil {
			t.Fatal(err)
		}
	})
}
