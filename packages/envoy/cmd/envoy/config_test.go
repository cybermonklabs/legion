package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestConfigScripts(t *testing.T) {
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Dir:  filepath.Join("testdata", "settings"),
				Cmds: map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
				Condition: func(cond string) (bool, error) {
					if cond != "testhooks" {
						return false, fmt.Errorf("unknown condition %q", cond)
					}
					return slices.Contains(tags, "testhooks"), nil
				},
			})
		})
	}
}

func TestInboxViewCutsLongTextOnClaudeCodeAndCodexHosts(t *testing.T) {
	long := strings.Repeat("0123456789", 2600)
	socket := agentsockettest.New(t)
	socket.Script(http.MethodGet, "/session", agentsockettest.Session(sessionA, `,"title":"Alpha","machine_id":"machine-1","dir":"/work/a","connected":true,"topics":[],"refused":[]`))
	socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","at":"2026-12-31T00:00:00Z","from":"agent:` + sessionB + `","topic":"direct","text":"` + long + `","state":"unread"}]}`})
	binary := cmdtest.Build(t, "envoy", "testhooks")
	cache := t.TempDir()
	dir := filepath.Join(cache, "legion", "envoy", "output")
	view := func(host string, args ...string) call {
		t.Helper()
		c := runEnvoy(t, binary, map[string]string{"ENVOY_AGENT_SOCKET": socket.Path, "ENVOY_TEST_ANCESTRY": host, "ENVOY_TEST_SOCKET_TIMEOUT": "2s", "XDG_CACHE_HOME": cache, "HOME": t.TempDir()}, "", append([]string{"inbox", "view"}, args...)...)
		if c.exit != 0 || c.stderr != "" {
			t.Fatalf("inbox view on %s %v: exit %d, stderr %q", host, args, c.exit, c.stderr)
		}
		return c
	}
	saved := func() []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			if entry.Name() != clikit.SpillIndexName {
				names = append(names, filepath.Join(dir, entry.Name()))
			}
		}
		return names
	}

	whole := view("omp").stdout
	if !strings.Contains(whole, long) || len(saved()) != 0 {
		t.Fatalf("on Oh My Pi the text %d characters long holds the whole message %v, with files %q; want it whole and no file", utf8.RuneCountInString(whole), strings.Contains(whole, long), saved())
	}
	for _, host := range []string{"claude", "codex"} {
		t.Run(host, func(t *testing.T) {
			before := saved()
			printed := view(host).stdout
			if n := utf8.RuneCountInString(printed); n > clikit.HostTextLimit {
				t.Errorf("printed %d characters, more than %d", n, clikit.HostTextLimit)
			}
			at := strings.LastIndex(printed, "\n[")
			if at < 0 || !strings.HasSuffix(printed, "]\n") {
				t.Fatalf("printed %q..., want the start of the text and a note line", printed[:min(len(printed), 200)])
			}
			kept, note := printed[:at], printed[at+1:]
			var added []string
			for _, name := range saved() {
				if !slices.Contains(before, name) {
					added = append(added, name)
				}
			}
			if len(added) != 1 || !strings.Contains(note, added[0]) {
				t.Fatalf("note %q, new files %q; want one new file in %s that the note names", note, added, dir)
			}
			rest, err := os.ReadFile(added[0])
			if err != nil {
				t.Fatal(err)
			}
			if kept+string(rest) != whole {
				t.Errorf("the start (%d bytes) and the file (%d bytes) do not make the whole text (%d bytes)", len(kept), len(rest), len(whole))
			}
		})
	}
	before := saved()
	if asJSON := view("claude", "--json").stdout; !strings.Contains(asJSON, long) || len(saved()) != len(before) {
		t.Errorf("--json on Claude Code holds the whole message %v and wrote %d files; want it whole and no file", strings.Contains(asJSON, long), len(saved())-len(before))
	}
}

func TestSessionListSelectsNestedPointers(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{
		Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}},
		Body:   `[{"session_id":"` + sessionB + `","topics":["notifications.team.example"],"roles":["example-lead"],"capabilities":["reply"],"tmux_place":{"session_name":"work","pane_index":2}}]`,
	})

	c := rigEnvoy(t, r, "omp", "", "session", "list", "--json", "--fields", "/topics/0,/roles/0,/capabilities/0,/tmux_place/pane_index,/topics/1")

	if c.exit != 0 {
		t.Fatalf("exit %d, %q", c.exit, c.stderr)
	}
	for _, want := range []string{`"/topics/0":"notifications.team.example"`, `"/roles/0":"example-lead"`, `"/capabilities/0":"reply"`, `"/tmux_place/pane_index":2`, `"/topics/1":null`} {
		if !strings.Contains(c.stdout, want) {
			t.Errorf("stdout %q lacks %s", c.stdout, want)
		}
	}

	refused := rigEnvoy(t, r, "omp", "", "session", "list", "--json", "--fields", "/topics/0/name")
	if refused.exit != 2 || refused.stdout != "" || !strings.Contains(refused.stderr, "Available fields: session_id, ") {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 2 listing the fields", refused.exit, refused.stdout, refused.stderr)
	}
	if gets := r.Requests("/v1/sessions"); len(gets) != 1 {
		t.Errorf("%d GET /v1/sessions; want 1, and none for the refused selection", len(gets))
	}
}

var leafCalls = map[string][]string{
	"session list": {"session", "list", "--json"},
	"session send": {"session", "send", sessionB, "--message-file", "-", "--idempotency-key", "key-1", "--json"},
}

func leafRig(t *testing.T) *envoyopstest.Rig {
	t.Helper()
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	scriptMessages(r)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}, Body: `[{"session_id":"` + sessionB + `"}]`})
	return r
}

func writeEnvoyJSON(t *testing.T, r *envoyopstest.Rig, section map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"envoy": section})
	if err != nil {
		t.Fatal(err)
	}
	return writeSettingsFile(t, r, string(body))
}

func writeSettingsFile(t *testing.T, r *envoyopstest.Rig, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "envoy.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_CONFIG_FILE"] = path
	return dir
}

func writeTokenFile(t *testing.T, r *envoyopstest.Rig, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret-pointer-path")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_TOKEN_FILE"] = path
}

func expectBearer(t *testing.T, r *envoyopstest.Rig, bearer string) {
	t.Helper()
	requests := r.Listener.Requests()
	if len(requests) == 0 {
		t.Fatal("no request reached the listener")
	}
	for _, request := range requests {
		if got := request.Header.Get("Authorization"); got != "Bearer "+bearer {
			t.Errorf("%s %s carried Authorization %q; want the bearer %q", request.Method, request.Path, got, bearer)
		}
	}
	if trades := r.Broker.Sessions(); len(trades) != 0 {
		t.Errorf("trades %q; want none beside a bearer", trades)
	}
}

func TestLeafRefusesSettingsBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name, code, detail string
		setup              func(*testing.T, *envoyopstest.Rig)
	}{
		{"no file and no variable", "ENVOY_OFF", "Envoy is off: no envoy.json at ", func(_ *testing.T, r *envoyopstest.Rig) { delete(r.Env, "ENVOY_URL") }},
		{"a file that turns Envoy off over ENVOY_URL", "ENVOY_OFF", "sets envoy.enabled to false", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": false, "url": r.Listener.URL()})
		}},
		{"an envoy.json that is not JSON", "SETTINGS_INVALID", "envoy.json: invalid JSON at line 1, column ", func(t *testing.T, r *envoyopstest.Rig) { writeSettingsFile(t, r, "{") }},
		{"an ENVOY_URL that is not http", "SETTINGS_INVALID", "ENVOY_URL: must be an http or https URL", func(_ *testing.T, r *envoyopstest.Rig) { r.Env["ENVOY_URL"] = "not-a-url" }},
		{"an ENVOY_TOKEN_FILE that holds a space", "SETTINGS_INVALID", "ENVOY_TOKEN_FILE: names a file that holds whitespace or a control character", func(t *testing.T, r *envoyopstest.Rig) {
			writeTokenFile(t, r, "secret-pointer value\n")
		}},
		{"a literal envoy.token that holds a space", "SETTINGS_INVALID", "envoy.token: holds whitespace or a control character", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "secret-literal value"})
		}},
		{"a command envoy.token that fails", "SETTINGS_INVALID", "envoy.token: the command exited with status 3", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "!echo secret-command; echo secret-stderr >&2; exit 3"})
		}},
		{"an ENVOY_TOKEN that holds a space", "SETTINGS_INVALID", "ENVOY_TOKEN: holds whitespace or a control character", func(_ *testing.T, r *envoyopstest.Rig) {
			r.Env["ENVOY_TOKEN"] = "secret-variable value"
		}},
	} {
		for name, args := range leafCalls {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				r := leafRig(t)
				tc.setup(t, r)
				c := rigEnvoy(t, r, "omp", "hello", args...)
				problem := expectFailure(t, c, 1, tc.code)
				if detail, _ := problem["detail"].(string); !strings.Contains(detail, tc.detail) || problem["applied"] != "no" {
					t.Errorf("problem %v; want applied no and a detail that holds %q", problem, tc.detail)
				}
				if strings.Contains(c.stderr, "secret-") {
					t.Errorf("stderr %q holds a secret", c.stderr)
				}
				expectNothingSent(t, r)
			})
		}
	}
}

func TestLeafSendsTheBearerOfEachSource(t *testing.T) {
	for _, tc := range []struct {
		name, bearer string
		setup        func(*testing.T, *envoyopstest.Rig)
	}{
		{"ENVOY_TOKEN_FILE", "pointer-token", func(t *testing.T, r *envoyopstest.Rig) { writeTokenFile(t, r, "\u00a0 pointer-token \n") }},
		{"a literal envoy.token", "literal-token", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "literal-token"})
		}},
		{"a command envoy.token", "command-token", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "!printf command-token"})
		}},
		{"a listener only envoy.json names", "file-token", func(t *testing.T, r *envoyopstest.Rig) {
			writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "file-token"})
			delete(r.Env, "ENVOY_URL")
		}},
	} {
		for name, args := range leafCalls {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				r := leafRig(t)
				tc.setup(t, r)
				if c := rigEnvoy(t, r, "omp", "hello", args...); c.exit != 0 {
					t.Fatalf("exit %d, %q", c.exit, c.stderr)
				}
				expectBearer(t, r, tc.bearer)
			})
		}
	}
}

func TestBroadcastSendsTheCommandBearerOnEachWriteAndRunsTheCommandOnce(t *testing.T) {
	r := leafRig(t)
	r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
	dir := writeEnvoyJSON(t, r, map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "!printf x >> runs; echo command-token"})
	c := rigEnvoy(t, r, "omp", "hello", "session", "broadcast", "--message-file", "-", "--invocation-id", "0f8fad5b-d9cb-469f-a165-70867728950e", "--json")
	if c.exit != 0 {
		t.Fatalf("broadcast: exit %d, %q", c.exit, c.stderr)
	}
	if sends := r.Requests("/v1/messages/send"); len(sends) != 2 {
		t.Fatalf("%d sends; want one to each of 2 recipients", len(sends))
	}
	expectBearer(t, r, "command-token")
	if runs, err := os.ReadFile(filepath.Join(dir, "runs")); err != nil || string(runs) != "x" {
		t.Errorf("the token command ran %d times (%v); want once", len(runs), err)
	}
}

func TestLeafRunsTheTokenCommandOnlyWhenItsTokenIsUsed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		section func(url string) map[string]any
		vars    map[string]string
		check   func(*testing.T, *envoyopstest.Rig, call)
	}{
		{"ENVOY_TOKEN names the token", func(url string) map[string]any { return map[string]any{"enabled": true, "url": url} }, map[string]string{"ENVOY_TOKEN": "variable-token"},
			func(t *testing.T, r *envoyopstest.Rig, c call) {
				if c.exit != 0 {
					t.Fatalf("exit %d, %q", c.exit, c.stderr)
				}
				expectBearer(t, r, "variable-token")
			}},
		{"the section is not enabled", func(url string) map[string]any { return map[string]any{"url": url} }, nil,
			func(t *testing.T, _ *envoyopstest.Rig, c call) {
				if c.exit != 0 {
					t.Fatalf("exit %d, %q", c.exit, c.stderr)
				}
			}},
		{"ENVOY_URL names another listener", func(string) map[string]any { return map[string]any{"enabled": true, "url": "http://other.test"} }, nil,
			func(t *testing.T, r *envoyopstest.Rig, c call) {
				problem := expectFailure(t, c, 1, "SETTINGS_INVALID")
				if detail, _ := problem["detail"].(string); !strings.Contains(detail, "envoy.token: is for http://other.test") {
					t.Errorf("problem %v; want the token's listener named", problem)
				}
				expectNothingSent(t, r)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := leafRig(t)
			section := tc.section(r.Listener.URL())
			section["token"] = "!touch ran; echo command-token"
			dir := writeEnvoyJSON(t, r, section)
			for name, value := range tc.vars {
				r.Env[name] = value
			}
			c := rigEnvoy(t, r, "omp", "", "session", "list", "--json")
			if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
				t.Error("the token command ran though its token was not used")
			}
			tc.check(t, r, c)
		})
	}
}
