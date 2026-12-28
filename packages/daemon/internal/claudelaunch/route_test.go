package claudelaunch

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type modelStandIn struct {
	*httptest.Server
	mu   sync.Mutex
	keys []string
	said strings.Builder
}

func newModelStandIn(t *testing.T) *modelStandIn {
	t.Helper()
	m := &modelStandIn{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.keys = append(m.keys, r.Header.Get("X-Api-Key"))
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
	t.Cleanup(m.Close)
	return m
}

func (m *modelStandIn) received() (keys []string, said string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.keys), m.said.String()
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
	root := t.TempDir()
	r := role{claude: pinnedClaude(t), root: root, checkout: filepath.Join(root, "checkout"), configDir: filepath.Join(root, "claude"),
		gateway: newModelStandIn(t), elsewhere: newModelStandIn(t)}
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

func (r role) takesOneTurn(t *testing.T, env []string) {
	t.Helper()
	argv := Argv(Paths{Legion: "legion", Claude: r.claude, PluginDir: filepath.Join(r.root, "plugins")}, Args{Role: claim.RoleImplementer,
		MCPConfig: filepath.Join(r.root, "mcp.json"), Session: NewSessionID(), PromptFile: filepath.Join(r.root, "prompt.md")})
	argv = argv[slices.Index(argv, "--")+1:]
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = r.checkout, env
	cmd.Stdin = strings.NewReader(`{"type":"user","message":{"role":"user","content":"Say done."}}` + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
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
