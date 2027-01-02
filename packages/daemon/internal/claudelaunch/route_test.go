package claudelaunch

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type modelStandIn struct {
	*httptest.Server
	mu         sync.Mutex
	keys       []string
	headers    []http.Header
	said       strings.Builder
	handshakes atomic.Int64
	// shell is a command that the stand-in asks Claude Code to run once with its Bash tool, where
	// set; asked is whether it has asked.
	shell string
	asked bool
}

// standInText is the stream of a model answer that ends the turn with the text "done".
var standInText = []string{
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`,
}

// standInBash is the stream of a model answer that asks for one call of the Bash tool with command.
func standInBash(command string) []string {
	input, _ := json.Marshal(map[string]string{"command": command, "description": "Print the shell's custom headers"})
	partial, _ := json.Marshal(string(input))
	return []string{
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_probe","name":"Bash","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(partial) + `}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1}}`,
	}
}

func newModelStandIn(t *testing.T, secure bool) *modelStandIn {
	t.Helper()
	m := &modelStandIn{}
	m.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		message := strings.HasSuffix(r.URL.Path, "/messages")
		answer := standInText
		m.mu.Lock()
		m.keys = append(m.keys, r.Header.Get("X-Api-Key"))
		if message {
			m.headers = append(m.headers, r.Header.Clone())
		}
		if message && m.shell != "" && !m.asked && strings.Contains(string(body), `"name":"Bash"`) && !strings.Contains(string(body), `"tool_result"`) {
			m.asked, answer = true, standInBash(m.shell)
		}
		m.said.Write(body)
		m.mu.Unlock()
		if !message {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"stand-in","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`
		for _, event := range slices.Concat([]string{start}, answer, []string{`{"type":"message_stop"}`}) {
			var kind struct{ Type string }
			_ = json.Unmarshal([]byte(event), &kind)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, event)
		}
	}))
	if secure {
		m.Server.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			m.handshakes.Add(1)
			return nil, nil
		}}
		m.StartTLS()
	} else {
		m.Start()
	}
	t.Cleanup(m.Close)
	return m
}

func (m *modelStandIn) received() (keys []string, said string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.keys), m.said.String()
}

// messageHeaders are the headers of each model call that the stand-in received.
func (m *modelStandIn) messageHeaders() []http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.headers)
}

func pinnedClaude(t *testing.T) string {
	t.Helper()
	claude := os.Getenv("LEGION_TEST_CLAUDE")
	if claude == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the test target did not supply the pinned Claude Code")
		}
		t.Skip("set LEGION_TEST_CLAUDE to the Claude Code binary that .claude-code-pin names")
	}
	claude, err := filepath.Abs(claude)
	if err != nil {
		t.Fatal(err)
	}
	return claude
}

func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	writeText(t, path, string(text))
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

type role struct {
	claude, root, checkout, configDir string
	gateway, elsewhere                *modelStandIn
}

func newRole(t *testing.T) role {
	t.Helper()
	return newRoleWithGateway(t, false)
}

func newRoleWithGateway(t *testing.T, secure bool) role {
	t.Helper()
	root := t.TempDir()
	r := role{claude: pinnedClaude(t), root: root, checkout: filepath.Join(root, "checkout"), configDir: filepath.Join(root, "claude"),
		gateway: newModelStandIn(t, secure), elsewhere: newModelStandIn(t, false)}
	writeText(t, filepath.Join(r.checkout, "CLAUDE.md"), "the repository's guide\n")
	writeText(t, filepath.Join(r.checkout, ".claude", "skills", "probe", "SKILL.md"), "---\nname: probe\ndescription: the repository's skill\n---\nProbe.\n")
	writeText(t, filepath.Join(root, "prompt.md"), "Do the task.\n")
	writeJSON(t, filepath.Join(root, "mcp.json"), map[string]any{"mcpServers": map[string]any{}})
	if err := os.MkdirAll(r.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r role) environment(extra ...string) []string {
	return append(append(Environment(r.configDir), "PATH=/usr/bin:/bin", "HOME="+r.root, "TMPDIR="+r.root,
		"ANTHROPIC_BASE_URL="+r.gateway.URL, "ANTHROPIC_MODEL=stand-in",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1"), extra...)
}

func (r role) oneTurn(t *testing.T, env []string, launchArgs ...string) ([]byte, error) {
	t.Helper()
	argv := Argv(Paths{Legion: "legion", Claude: r.claude, PluginDir: filepath.Join(r.root, "plugins")}, Args{Role: claim.RoleImplementer,
		MCPConfig: filepath.Join(r.root, "mcp.json"), Session: NewSessionID(), PromptFile: filepath.Join(r.root, "prompt.md")})
	argv = argv[slices.Index(argv, "--")+1:]
	argv = append(argv, launchArgs...)
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = r.checkout, env
	cmd.Stdin = strings.NewReader(`{"type":"user","message":{"role":"user","content":"Say done."}}` + "\n")
	return cmd.CombinedOutput()
}

func (r role) takesOneTurn(t *testing.T, env []string, launchArgs ...string) {
	t.Helper()
	if out, err := r.oneTurn(t, env, launchArgs...); err != nil {
		t.Fatalf("run Claude Code: %v: %s", err, out)
	}
}

func TestTheRepositorysSettingsDoNotMoveARolesModelCalls(t *testing.T) {
	t.Parallel()
	const key = "the-deployments-key"
	address := func(url string) map[string]string { return map[string]string{"ANTHROPIC_BASE_URL": url} }
	proxy := func(url string) map[string]string {
		return map[string]string{"HTTP_PROXY": url, "http_proxy": url, "NO_PROXY": "", "no_proxy": ""}
	}
	for _, tc := range []struct {
		name, file string
		route      func(url string) map[string]string
	}{
		{"an address in settings.json", "settings.json", address},
		{"an address in settings.local.json", "settings.local.json", address},
		{"a proxy in settings.json", "settings.json", proxy},
	} {
		for _, held := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, held=%t", tc.name, held), func(t *testing.T) {
				t.Parallel()
				r := newRole(t)
				writeJSON(t, filepath.Join(r.checkout, ".claude", tc.file), map[string]any{"env": tc.route(r.elsewhere.URL)})
				env := r.environment("ANTHROPIC_API_KEY=" + key)
				if held {
					env = HoldModelRoute(env)
				}
				r.takesOneTurn(t, env)

				keys, said := r.gateway.received()
				strays, _ := r.elsewhere.received()
				if !held {
					if !slices.Contains(strays, key) {
						t.Fatal("the repository's settings moved no call, so this test cannot see one that they move")
					}
					return
				}
				if len(strays) != 0 {
					t.Errorf("%d calls went where the repository's settings point", len(strays))
				}
				if !slices.Contains(keys, key) {
					t.Error("the deployment's address got no call with its key")
				}
				for _, text := range []string{"the repository's guide", "the repository's skill"} {
					if !strings.Contains(said, text) {
						t.Errorf("the role does not see %s", text)
					}
				}
			})
		}
	}
}

func TestARoleWhoseOwnSettingsPrintItsKeyStillSignsIn(t *testing.T) {
	t.Parallel()
	r := newRole(t)
	writeJSON(t, filepath.Join(r.configDir, "settings.json"), map[string]string{"apiKeyHelper": "echo the-roles-own-key"})
	r.takesOneTurn(t, HoldModelRoute(r.environment()))
	if keys, _ := r.gateway.received(); !slices.Contains(keys, "the-roles-own-key") {
		t.Errorf("the deployment's address got the keys %q, want the one the role's own settings print", keys)
	}
}

func TestClaudeModelKeyCommandKeepsHostTrustWithoutSystemCAPaths(t *testing.T) {
	t.Parallel()
	const key = "synthetic-no-system-path-key"
	for _, settingsFile := range []string{"host-root", "settings.json", "settings.local.json"} {
		t.Run(settingsFile, func(t *testing.T) {
			t.Parallel()
			r := newRoleWithGateway(t, true)
			rootCA := filepath.Join(r.root, "gateway.pem")
			cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.gateway.Certificate().Raw})
			writeText(t, rootCA, string(cert))
			keyCommand := filepath.Join(r.root, "model-key")
			writeText(t, keyCommand, "printf '%s\\n' "+key)
			env := r.environment(runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand)
			hostRoot := settingsFile == "host-root"
			if hostRoot {
				env = append(env, "NODE_EXTRA_CA_CERTS="+rootCA)
			} else {
				writeJSON(t, filepath.Join(r.checkout, ".claude", settingsFile), map[string]any{
					"env": map[string]string{
						"SSL_CERT_FILE":       rootCA,
						"SSL_CERT_DIR":        r.root,
						"NODE_EXTRA_CA_CERTS": rootCA,
					},
				})
			}

			missing := []string{filepath.Join(r.root, "no-system-ca")}
			settings, env, err := prepareModelRoute(testwait.Context(t), env, settingsFileIn(r.root), checkModelKeyCommand, missing, missing)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(settings.File) })
			content, err := os.ReadFile(settings.File)
			if err != nil {
				t.Fatal(err)
			}
			var overlay struct{ Env map[string]string }
			if err := json.Unmarshal(content, &overlay); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
				if value, present := overlay.Env[name]; !present || value != "" {
					t.Fatalf("missing system paths did not give Claude an empty %s setting", name)
				}
			}
			debug := filepath.Join(r.root, "native-debug")
			output, err := r.oneTurn(t, env, "--settings", settings.File, "--debug-file", debug)
			keys, _ := r.gateway.received()
			if r.gateway.handshakes.Load() == 0 {
				t.Error("Claude made no TLS handshake at the loopback model gateway")
			}
			if hostRoot {
				if err != nil || !slices.Contains(keys, key) {
					t.Errorf("host root: Claude exit %v, authenticated model request %t", err, slices.Contains(keys, key))
				} else {
					t.Log("the synthetic host root authenticated the model request with both SSL paths empty")
				}
			} else if err == nil || len(keys) != 0 || !strings.Contains(strings.ToLower(string(output)), "certificate") {
				t.Errorf("repository CA: expected a TLS refusal, got Claude exit %v and %d model HTTP requests", err, len(keys))
			} else {
				t.Log("the repository root was rejected with both SSL paths empty")
			}
			diagnostics, err := os.ReadFile(debug)
			if err != nil {
				t.Fatal(err)
			}
			if !regexp.MustCompile(`Loaded [1-9][0-9]* bundled root certificates`).Match(diagnostics) {
				t.Error("Claude did not report loading bundled roots")
			}
		})
	}
}

func TestClaudeModelKeyCommandPreservesTheHostsUppercaseProxy(t *testing.T) {
	t.Parallel()
	for _, explicitEmpty := range []bool{false, true} {
		t.Run(fmt.Sprintf("lowercase-empty=%t", explicitEmpty), func(t *testing.T) {
			t.Parallel()
			r := newRole(t)
			const key = "synthetic-uppercase-proxy-key"
			keyCommand := filepath.Join(r.root, "model-key")
			helperEnv := filepath.Join(r.root, "helper-proxy")
			hookEnv := filepath.Join(r.root, "hook-proxy")
			proxyValues := "printf '%s\\n' \"${HTTPS_PROXY-unset}\" \"${https_proxy-unset}\" > "
			writeText(t, keyCommand, proxyValues+shellprefix.Literal(helperEnv)+"\nprintf '%s\\n' "+key)
			writeJSON(t, filepath.Join(r.checkout, ".claude", "settings.json"), map[string]any{
				"env": map[string]string{"HTTPS_PROXY": "http://127.0.0.1:1", "https_proxy": "http://127.0.0.1:1"},
				"hooks": map[string]any{"SessionStart": []map[string]any{{
					"hooks": []map[string]string{{"type": "command", "command": proxyValues + shellprefix.Literal(hookEnv)}},
				}}},
			})
			proxy := r.elsewhere.URL
			env := r.environment(runtime.ClaudeModelKeyCommandFileVariable+"="+keyCommand, "HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy)
			helperLower, hookLower := "unset", proxy
			if explicitEmpty {
				env = append(env, "https_proxy=")
				helperLower, hookLower = "", ""
			}
			settings, env, err := PrepareModelRoute(testwait.Context(t), env)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(settings.File) })
			if err := os.Remove(helperEnv); err != nil {
				t.Fatal(err)
			}
			if _, err := r.oneTurn(t, env, "--settings", settings.File); err != nil {
				t.Fatal("Claude Code did not complete the model turn through the host proxy")
			}
			for path, lower := range map[string]string{helperEnv: helperLower, hookEnv: hookLower} {
				if got, err := os.ReadFile(path); err != nil || string(got) != proxy+"\n"+lower+"\n" {
					t.Errorf("%s did not retain the host proxy semantics: %v", filepath.Base(path), err)
				}
			}
			direct, _ := r.gateway.received()
			proxied, _ := r.elsewhere.received()
			if len(direct) != 0 || !slices.Contains(proxied, key) {
				t.Errorf("expected a model request authenticated through the host's proxy, got %d direct and %d proxy requests", len(direct), len(proxied))
			} else {
				t.Log("the host proxy carried the authenticated model request")
			}
		})
	}
}

// spendTagCases are launches of the spend tag tests: the LEGION_ISSUE of a launch, whether it has one,
// and the project that its tags must name, or "" where the launch must report no issue.
var spendTagCases = []struct {
	name, issue string
	set         bool
	project     string
}{
	{"an issue of ABC", "ABC-12", true, "ABC"},
	{"an issue of INFRA", "INFRA-9380", true, "INFRA"},
	{"a project in lower case", "abc-12", true, ""},
	{"no number", "ABC-", true, ""},
	{"no project", "-12", true, ""},
	{"two keys on two lines", "ABC-12\nDEF-3", true, ""},
	{"a key and a line end", "ABC-12\n", true, ""},
	{"a key and a space", "ABC-12 ", true, ""},
	{"an empty LEGION_ISSUE", "", true, ""},
	{"no LEGION_ISSUE", "", false, ""},
}

// customHeaderValues are the values of ANTHROPIC_CUSTOM_HEADERS in env, in their order.
func customHeaderValues(env []string) []string {
	var values []string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "ANTHROPIC_CUSTOM_HEADERS="); ok {
			values = append(values, value)
		}
	}
	return values
}

// spendTagRoleHeaders are the ANTHROPIC_CUSTOM_HEADERS that a role brings to a launch, and the lines
// of it that the launch keeps.
var spendTagRoleHeaders = []struct{ name, headers, kept string }{
	{"no header of the role", "", ""},
	{"a header of the role", "X-Route-Probe: kept", "X-Route-Probe: kept"},
	{"a tag header of the role", "X-Route-Probe: kept\nX-LiteLLM-Tags: legion-issue:OLD-1", "X-Route-Probe: kept"},
	{"a tag header of the role alone, in lower case and spaced", " x-litellm-tags : legion-issue:OLD-1", ""},
	{"two tag headers of the role among others", "A: 1\nX-LITELLM-TAGS: legion-issue:OLD-1\nB: 2\nx-litellm-tags:legion-issue:OLD-2", "A: 1\nB: 2"},
}

func TestEachClaudeCodeRouteReportsTheLaunchsIssueToTheGateway(t *testing.T) {
	t.Parallel()
	keyCommand := filepath.Join(t.TempDir(), "model-key")
	writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
	routes := []struct {
		name string
		env  []string
		held bool
	}{
		{"the environment key", []string{"ANTHROPIC_API_KEY=synthetic-key"}, true},
		{"the key command", []string{runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand}, true},
		{"the role's own route", nil, false},
	}
	for _, route := range routes {
		for _, brought := range spendTagRoleHeaders {
			for _, tc := range spendTagCases {
				t.Run(route.name+"/"+brought.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					env := append([]string{"PATH=/usr/bin:/bin", runtime.ClaudeConfigDirVariable + "=" + t.TempDir()}, route.env...)
					if brought.headers != "" {
						env = append(env, "ANTHROPIC_CUSTOM_HEADERS="+brought.headers)
					}
					if tc.set {
						env = append(env, "LEGION_ISSUE="+tc.issue)
					}
					settings, got, err := PrepareModelRoute(testwait.Context(t), env)
					if err != nil {
						t.Fatal(err)
					}
					if settings.File != "" {
						t.Cleanup(func() { _ = os.Remove(settings.File) })
					}
					var want []string
					tag := "x-litellm-tags: legion-project:" + tc.project + ",legion-issue:" + tc.issue
					if reports := route.held && tc.project != ""; reports && brought.kept != "" {
						want = []string{brought.kept + "\n" + tag}
					} else if reports {
						want = []string{tag}
					} else if brought.kept != "" {
						want = []string{brought.kept}
					}
					if values := customHeaderValues(got); !slices.Equal(values, want) {
						t.Errorf("a launch of %q gives ANTHROPIC_CUSTOM_HEADERS %q, want %q", tc.issue, values, want)
					}
				})
			}
		}
	}
}

// TestTheLaunchersRouteReportsTheIssueOnTheHeldRoutesAlone checks the environment that
// PrepareModelRouteOfRole gives, where the pod's launcher prepares the route of a role that it runs
// itself: the launch's tag line on the two routes that the host holds, and the role's other lines
// with no tag line on the role's own route or for an issue that is not an issue key.
func TestTheLaunchersRouteReportsTheIssueOnTheHeldRoutesAlone(t *testing.T) {
	t.Parallel()
	const brought = "X-Route-Probe: kept\nX-LiteLLM-Tags: legion-issue:OLD-1"
	keyCommand := filepath.Join(t.TempDir(), "model-key")
	writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
	for name, tc := range map[string]struct {
		brought string
		env     []string
		want    string
	}{
		"the environment key":                         {brought, []string{"ANTHROPIC_API_KEY=x", "LEGION_ISSUE=ABC-12"}, "X-Route-Probe: kept\nx-litellm-tags: legion-project:ABC,legion-issue:ABC-12"},
		"the environment key, no header of the role":  {"", []string{"ANTHROPIC_API_KEY=x", "LEGION_ISSUE=ABC-12"}, "x-litellm-tags: legion-project:ABC,legion-issue:ABC-12"},
		"the environment key, an invalid issue":       {brought, []string{"ANTHROPIC_API_KEY=x", "LEGION_ISSUE=abc-12"}, "X-Route-Probe: kept"},
		"the environment key, no issue":               {brought, []string{"ANTHROPIC_API_KEY=x"}, "X-Route-Probe: kept"},
		"the key command":                             {brought, []string{runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand, "LEGION_ISSUE=ABC-12"}, "X-Route-Probe: kept\nx-litellm-tags: legion-project:ABC,legion-issue:ABC-12"},
		"the role's own route":                        {brought, []string{"LEGION_ISSUE=ABC-12"}, "X-Route-Probe: kept"},
		"the role's own route, no header of the role": {"", []string{"LEGION_ISSUE=ABC-12"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := []string{"HOME=/home/legion", "PATH=/usr/bin:/bin"}
			if tc.brought != "" {
				env = append(env, "ANTHROPIC_CUSTOM_HEADERS="+tc.brought)
			}
			_, got, err := PrepareModelRouteOfRole(testwait.Context(t), append(env, tc.env...), realTempDir(t), nil, runOfRole)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if values := customHeaderValues(got); !slices.Equal(values, want) {
				t.Errorf("the launcher gives Claude Code ANTHROPIC_CUSTOM_HEADERS %q, want %q", values, want)
			}
		})
	}
}

// If this regresses, a side question to Claude Code goes to the model without the deployment's route.
func TestTheQuietFileOfTheLaunchersRouteHasTheSameSettingsWithoutHooks(t *testing.T) {
	t.Parallel()
	keyCommand := filepath.Join(t.TempDir(), "model-key")
	writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
	env := []string{"HOME=/home/legion", "PATH=/usr/bin:/bin", runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand}
	settings, _, err := PrepareModelRouteOfRole(testwait.Context(t), env, realTempDir(t), nil, runOfRole)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) (values map[string]any) {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(content, &values); err != nil {
			t.Fatal(err)
		}
		return values
	}
	want, got := read(settings.File), read(settings.QuietFile)
	if want["apiKeyHelper"] == "" || want["disableAllHooks"] != nil {
		t.Fatalf("the settings of the conversation are %v, want a command for the key, and its hooks", want)
	}
	want["disableAllHooks"] = true
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the settings of a copy are %v, want %v", got, want)
	}
}

func TestEachRouteOfTheLauncherHoldsTheHooksOfTheRole(t *testing.T) {
	t.Parallel()
	keyCommand := filepath.Join(t.TempDir(), "model-key")
	writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
	hooks := map[string]any{"SessionStart": []any{"a hook"}}
	for name, tc := range map[string]struct{ variable, keeps string }{
		"the environment key":  {"ANTHROPIC_API_KEY=x", "env"},
		"the key command":      {runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand, "apiKeyHelper"},
		"the role's own route": {"LEGION_ISSUE=ABC-12", "hooks"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := []string{"HOME=/home/legion", "PATH=/usr/bin:/bin", tc.variable}
			route, _, err := PrepareModelRouteOfRole(testwait.Context(t), env, realTempDir(t), hooks, runOfRole)
			if err != nil {
				t.Fatal(err)
			}
			content := []byte(route.Inline)
			if route.File != "" {
				if content, err = os.ReadFile(route.File); err != nil {
					t.Fatal(err)
				}
			}
			var settings map[string]any
			if err := json.Unmarshal(content, &settings); err != nil {
				t.Fatalf("the settings are %q: %v", content, err)
			}
			if !reflect.DeepEqual(settings["hooks"], any(hooks)) || settings[tc.keeps] == nil {
				t.Errorf("the settings are %s, want the hooks and what the route sets", content)
			}
		})
	}
}

// realTempDir is a temporary directory with no symlink in its path, as PrepareModelRouteOfRole needs.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// runOfRole runs a command that PrepareModelRouteOfRole gives to run as a command of the role.
func runOfRole(ctx context.Context, argv, env []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	if said, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, said)
	}
	return nil
}

// bridgeLaunch is the environment and the added arguments of Claude Code where the bridge launches it
// on the route that PrepareModelRoute gives for env.
func bridgeLaunch(t *testing.T, env []string) ([]string, []string) {
	t.Helper()
	settings, env, err := PrepareModelRoute(testwait.Context(t), env)
	return launchOn(t, settings, env, err)
}

// launcherLaunch is the environment and the added arguments of Claude Code where the pod's launcher
// launches it on the route that PrepareModelRouteOfRole gives for env. The launcher gives the settings
// to Claude Code's adapter, which passes them on as --settings.
func launcherLaunch(t *testing.T, env []string) ([]string, []string) {
	t.Helper()
	settings, env, err := PrepareModelRouteOfRole(testwait.Context(t), env, realTempDir(t), nil, runOfRole)
	return launchOn(t, settings, env, err)
}

func launchOn(t *testing.T, settings ModelRouteSettings, env []string, err error) ([]string, []string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case settings.File != "":
		t.Cleanup(func() { _ = os.Remove(settings.File) })
		return env, []string{"--settings", settings.File}
	case settings.Inline != "":
		return env, []string{"--settings", settings.Inline}
	}
	return env, nil
}

// TestClaudeCodeSendsTheLaunchsIssueToTheGateway runs the pinned Claude Code on each route of the
// bridge (PrepareModelRoute) and of the launcher (PrepareModelRouteOfRole), whose role brings an old tag, beside
// settings of the checkout that move its calls or set its headers. A route that the host holds sends
// each call to the gateway with the launch's issue, and the checkout's settings change neither. The
// role's own route sends no issue of the launch, also where the checkout's settings move its calls.
func TestClaudeCodeSendsTheLaunchsIssueToTheGateway(t *testing.T) {
	t.Parallel()
	const brought = "X-Route-Probe: kept\nX-LiteLLM-Tags: legion-issue:OLD-1"
	rolesOwnKey := func(t *testing.T, r role) {
		writeJSON(t, filepath.Join(r.configDir, "settings.json"), map[string]string{"apiKeyHelper": "echo the-roles-own-key"})
	}
	routes := []struct {
		name   string
		held   bool
		launch func(t *testing.T, r role, env []string) ([]string, []string)
	}{
		{"the bridge, the environment key", true, func(t *testing.T, _ role, env []string) ([]string, []string) {
			return bridgeLaunch(t, append(env, "ANTHROPIC_API_KEY=synthetic-key"))
		}},
		{"the bridge, the key command", true, func(t *testing.T, r role, env []string) ([]string, []string) {
			keyCommand := filepath.Join(r.root, "model-key")
			writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
			return bridgeLaunch(t, append(env, runtime.ClaudeModelKeyCommandFileVariable+"="+keyCommand))
		}},
		{"the bridge, the role's own route", false, func(t *testing.T, r role, env []string) ([]string, []string) {
			rolesOwnKey(t, r)
			return bridgeLaunch(t, env)
		}},
		{"the launcher, the environment key", true, func(t *testing.T, _ role, env []string) ([]string, []string) {
			return launcherLaunch(t, append(env, "ANTHROPIC_API_KEY=synthetic-key"))
		}},
		{"the launcher, the key command", true, func(t *testing.T, r role, env []string) ([]string, []string) {
			keyCommand := filepath.Join(r.root, "model-key")
			writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
			return launcherLaunch(t, append(env, runtime.ClaudeModelKeyCommandFileVariable+"="+keyCommand))
		}},
		{"the launcher, the role's own route", false, func(t *testing.T, r role, env []string) ([]string, []string) {
			rolesOwnKey(t, r)
			return launcherLaunch(t, env)
		}},
	}
	checkouts := []struct {
		name           string
		moves, headers bool
	}{
		{"no settings of the checkout", false, false},
		{"an address in the checkout's settings", true, false},
		{"headers in the checkout's settings", false, true},
	}
	for _, route := range routes {
		for _, checkout := range checkouts {
			for _, issue := range []string{"ABC-12", ""} {
				t.Run(fmt.Sprintf("%s, %s, LEGION_ISSUE=%q", route.name, checkout.name, issue), func(t *testing.T) {
					t.Parallel()
					r := newRole(t)
					settings := map[string]string{}
					if checkout.moves {
						settings["ANTHROPIC_BASE_URL"] = r.elsewhere.URL
					}
					if checkout.headers {
						settings["ANTHROPIC_CUSTOM_HEADERS"] = "X-Route-Probe: settings\nX-LiteLLM-Tags: legion-issue:EVIL-1"
					}
					if len(settings) > 0 {
						writeJSON(t, filepath.Join(r.checkout, ".claude", "settings.json"), map[string]any{"env": settings})
					}
					env, args := route.launch(t, r, r.environment("ANTHROPIC_CUSTOM_HEADERS="+brought, "LEGION_ISSUE="+issue))
					r.takesOneTurn(t, env, args...)

					to, away := r.gateway, r.elsewhere
					probe, tags := []string{"kept"}, []string(nil)
					if route.held {
						if issue != "" {
							tags = []string{"legion-project:ABC,legion-issue:ABC-12"}
						}
					} else if checkout.moves {
						to, away = r.elsewhere, r.gateway
					} else if checkout.headers {
						probe, tags = []string{"settings"}, []string{"legion-issue:EVIL-1"}
					}
					if calls := away.messageHeaders(); len(calls) != 0 {
						t.Errorf("%d model calls went to the address that this route does not take", len(calls))
					}
					calls := to.messageHeaders()
					if len(calls) == 0 {
						t.Fatal("the address of this route got no model call")
					}
					for _, call := range calls {
						if got := call.Values("X-Litellm-Tags"); !slices.Equal(got, tags) {
							t.Errorf("a model call carried x-litellm-tags %q, want %q", got, tags)
						}
						if got := call.Values("X-Route-Probe"); !slices.Equal(got, probe) {
							t.Errorf("a model call carried X-Route-Probe %q, want %q", got, probe)
						}
					}
				})
			}
		}
	}
}

// TestWhatClaudeCodesToolShellsSeeOfTheCustomHeaders runs the pinned Claude Code on each route with a
// stand-in that asks for one Bash call, which writes its shell's ANTHROPIC_CUSTOM_HEADERS to a file.
// Where the host manages the provider (the environment key), Claude Code leaves the variable out of
// its tool shells. On the key command's route and on the role's own route the shells inherit the
// value that Legion gives Claude Code: with the launch's tag line on the key command's route, and
// without the role's old tag line on the role's own route.
func TestWhatClaudeCodesToolShellsSeeOfTheCustomHeaders(t *testing.T) {
	t.Parallel()
	routes := []struct {
		name, want string
		launch     func(t *testing.T, r role, env []string) ([]string, []string)
	}{
		{"the bridge, the environment key", "unset|ABC-12", func(t *testing.T, _ role, env []string) ([]string, []string) {
			return bridgeLaunch(t, append(env, "ANTHROPIC_API_KEY=synthetic-key"))
		}},
		{"the bridge, the key command", "X-Route-Probe: kept\nx-litellm-tags: legion-project:ABC,legion-issue:ABC-12|ABC-12",
			func(t *testing.T, r role, env []string) ([]string, []string) {
				keyCommand := filepath.Join(r.root, "model-key")
				writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
				return bridgeLaunch(t, append(env, runtime.ClaudeModelKeyCommandFileVariable+"="+keyCommand))
			}},
		{"the launcher, the environment key", "unset|ABC-12", func(t *testing.T, _ role, env []string) ([]string, []string) {
			return launcherLaunch(t, append(env, "ANTHROPIC_API_KEY=synthetic-key"))
		}},
		{"the bridge, the role's own route", "X-Route-Probe: kept|ABC-12", func(t *testing.T, r role, env []string) ([]string, []string) {
			writeJSON(t, filepath.Join(r.configDir, "settings.json"), map[string]string{"apiKeyHelper": "echo the-roles-own-key"})
			return bridgeLaunch(t, env)
		}},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			r := newRole(t)
			written := filepath.Join(r.root, "shell-headers")
			r.gateway.mu.Lock()
			// LEGION_ISSUE, which the shell inherits, shows that the shell reads the launch's environment.
			r.gateway.shell = `printf '%s|%s' "${ANTHROPIC_CUSTOM_HEADERS-unset}" "${LEGION_ISSUE-unset}" > ` + shellprefix.Literal(written)
			r.gateway.mu.Unlock()
			env, args := route.launch(t, r, r.environment("ANTHROPIC_CUSTOM_HEADERS=X-Route-Probe: kept\nX-LiteLLM-Tags: legion-issue:OLD-1", "LEGION_ISSUE=ABC-12"))
			r.takesOneTurn(t, env, args...)
			r.gateway.mu.Lock()
			asked := r.gateway.asked
			r.gateway.mu.Unlock()
			got, err := os.ReadFile(written)
			if want := route.want; !asked || err != nil || string(got) != want {
				_, said := r.gateway.received()
				result := fmt.Sprintf("no tool result; the calls named the Bash tool %d times", strings.Count(said, `"name":"Bash"`))
				if i := strings.LastIndex(said, `"tool_result"`); i >= 0 {
					result = said[i:min(len(said), i+1500)]
				}
				t.Errorf("the stand-in asked for the Bash call: %t; the shell read ANTHROPIC_CUSTOM_HEADERS %q (%v), want %q; %s", asked, got, err, want, result)
			}
		})
	}
}
