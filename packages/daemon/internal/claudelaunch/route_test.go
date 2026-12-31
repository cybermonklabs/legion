package claudelaunch

import (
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
}

func newModelStandIn(t *testing.T, secure bool) *modelStandIn {
	t.Helper()
	m := &modelStandIn{}
	m.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.keys = append(m.keys, r.Header.Get("X-Api-Key"))
		if strings.HasSuffix(r.URL.Path, "/messages") {
			m.headers = append(m.headers, r.Header.Clone())
		}
		m.said.Write(body)
		m.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/messages") {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"stand-in","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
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
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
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
			settings, env, err := prepareModelRoute(testwait.Context(t), env, missing, missing)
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

// lastCustomHeaders is the last ANTHROPIC_CUSTOM_HEADERS of env, the one that a started process gets.
func lastCustomHeaders(env []string) (value string, set bool) {
	for _, entry := range env {
		if v, ok := strings.CutPrefix(entry, "ANTHROPIC_CUSTOM_HEADERS="); ok {
			value, set = v, true
		}
	}
	return value, set
}

// isTagLine is whether a line of ANTHROPIC_CUSTOM_HEADERS names the header x-litellm-tags, as
// Claude Code reads a line: a header name, a colon and its value.
func isTagLine(line string) bool {
	name, _, _ := strings.Cut(line, ":")
	return strings.EqualFold(strings.TrimSpace(name), "x-litellm-tags")
}

func TestEachClaudeCodeRouteReportsTheLaunchsIssueToTheGateway(t *testing.T) {
	t.Parallel()
	keyCommand := filepath.Join(t.TempDir(), "model-key")
	writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
	routes := map[string][]string{
		"the environment key":  {"ANTHROPIC_API_KEY=synthetic-key"},
		"the key command":      {runtime.ClaudeModelKeyCommandFileVariable + "=" + keyCommand},
		"the role's own route": nil,
	}
	roleHeaders := map[string]string{
		"no header of the role":    "",
		"a header of the role":     "X-Route-Probe: kept",
		"a tag header of the role": "X-Route-Probe: kept\nX-LiteLLM-Tags: legion-issue:OLD-1",
	}
	for route, routeEnv := range routes {
		for held, headers := range roleHeaders {
			for _, tc := range spendTagCases {
				t.Run(route+"/"+held+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					env := append([]string{"PATH=/usr/bin:/bin", runtime.ClaudeConfigDirVariable + "=" + t.TempDir()}, routeEnv...)
					if headers != "" {
						env = append(env, "ANTHROPIC_CUSTOM_HEADERS="+headers)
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
					value, set := lastCustomHeaders(got)
					if tc.project == "" {
						if value != headers || set != (headers != "") {
							t.Errorf("a launch of %q gives ANTHROPIC_CUSTOM_HEADERS %q (set %t), want the role's %q", tc.issue, value, set, headers)
						}
						return
					}
					var tags [][]string
					var others []string
					for _, line := range strings.Split(value, "\n") {
						if _, field, _ := strings.Cut(line, ":"); isTagLine(line) {
							tags = append(tags, strings.Split(strings.TrimSpace(field), ","))
						} else {
							others = append(others, line)
						}
					}
					want := []string{"legion-project:" + tc.project, "legion-issue:" + tc.issue}
					if len(tags) != 1 || !slices.Equal(tags[0], want) {
						t.Errorf("a launch of %q gives ANTHROPIC_CUSTOM_HEADERS %q, want one x-litellm-tags line with the tags %q", tc.issue, value, want)
					}
					for _, line := range strings.Split(headers, "\n") {
						if line != "" && !isTagLine(line) && !slices.Contains(others, line) {
							t.Errorf("a launch of %q gives ANTHROPIC_CUSTOM_HEADERS %q, which lost the role's line %q", tc.issue, value, line)
						}
					}
				})
			}
		}
	}
}

func TestClaudeCodeSendsTheLaunchsIssueToTheGateway(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"the environment key", "the key command"} {
		for _, issue := range []string{"ABC-12", ""} {
			t.Run(fmt.Sprintf("%s, LEGION_ISSUE=%q", route, issue), func(t *testing.T) {
				t.Parallel()
				r := newRole(t)
				env := r.environment("ANTHROPIC_CUSTOM_HEADERS=X-Route-Probe: kept", "LEGION_ISSUE="+issue)
				if route == "the environment key" {
					env = append(env, "ANTHROPIC_API_KEY=synthetic-key")
				} else {
					keyCommand := filepath.Join(r.root, "model-key")
					writeText(t, keyCommand, "printf '%s\\n' synthetic-key\n")
					env = append(env, runtime.ClaudeModelKeyCommandFileVariable+"="+keyCommand)
				}
				settings, env, err := PrepareModelRoute(testwait.Context(t), env)
				if err != nil {
					t.Fatal(err)
				}
				arg := settings.Inline
				if settings.File != "" {
					t.Cleanup(func() { _ = os.Remove(settings.File) })
					arg = settings.File
				}
				r.takesOneTurn(t, env, "--settings", arg)
				calls := r.gateway.messageHeaders()
				if len(calls) == 0 {
					t.Fatal("the gateway got no model call")
				}
				var want []string
				if issue != "" {
					project, _, _ := strings.Cut(issue, "-")
					want = []string{"legion-project:" + project + ",legion-issue:" + issue}
				}
				for _, call := range calls {
					if got := call.Values("X-Litellm-Tags"); !slices.Equal(got, want) {
						t.Errorf("a model call carried x-litellm-tags %q, want %q", got, want)
					}
					if got := call.Get("X-Route-Probe"); got != "kept" {
						t.Errorf("a model call carried X-Route-Probe %q, want the role's own value", got)
					}
				}
			})
		}
	}
}
