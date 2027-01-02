package envoyops_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/envoyops"
)

const omp = "4b0c9b7e-2f8a-4c1e-9d3a-7f6e5d4c3b2a"

type configEnv struct {
	t    *testing.T
	root string
	vars map[string]string
	tree []agentsession.Process
}

func newConfigEnv(t *testing.T) *configEnv {
	t.Helper()
	root := t.TempDir()
	return &configEnv{t: t, root: root, vars: map[string]string{"HOME": filepath.Join(root, "home"), "PATH": "/usr/bin:/bin"}}
}

func (e *configEnv) write(rel string, content any) string {
	e.t.Helper()
	path := filepath.Join(e.root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	data, ok := content.(string)
	if !ok {
		raw, err := json.Marshal(content)
		if err != nil {
			e.t.Fatal(err)
		}
		data = string(raw)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *configEnv) config(settingsPath string) envoyops.Config {
	return envoyops.Config{
		Lookup:       func(name string) (string, bool) { v, ok := e.vars[name]; return v, ok },
		Ancestry:     func() ([]agentsession.Process, error) { return e.tree, nil },
		SettingsPath: settingsPath,
	}
}

func (e *configEnv) neutral() string {
	return filepath.Join(e.root, "home", ".config", "legion", "envoy.json")
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func opsError(t *testing.T, err error, code string) *envoyops.Error {
	t.Helper()
	var refused *envoyops.Error
	if !errors.As(err, &refused) {
		t.Fatalf("error %v (%T), want *envoyops.Error %s", err, err, code)
	}
	if refused.Code != code {
		t.Errorf("code %s, want %s (%s)", refused.Code, code, refused.Detail)
	}
	return refused
}

func TestViewConfigShowsEachSettingAndItsSource(t *testing.T) {
	e := newConfigEnv(t)
	file := e.write("handed.json", map[string]any{"envoy": map[string]any{"enabled": true, "url": "http://listener.test:9020/", "token": "secret-literal", "natsSeed": "!cat seed"}})
	e.vars["ENVOY_CONFIG_FILE"] = file

	view, err := envoyops.ViewConfig(e.config(""))
	if err != nil {
		t.Fatal(err)
	}

	want := `{"path":"` + file + `","enabled":true,"url":"http://listener.test:9020","bearer":"bearer","seed":"command",` +
		`"session":{"agent":false,"owner_session":null,"reply_address":null,"socket":null,"go_harness":false,"harness":null,"harness_pid":null,"trade_name":"cipherclient","reason":"` + view.Session.Reason + `"},` +
		`"reason":{"path":"ENVOY_CONFIG_FILE","file_exists":true,"enabled_by":"envoy.enabled","off":null,"url":"envoy.url","bearer":{"source":"envoy.token","kind":"literal"}}}`
	if got := asJSON(t, view); got != want {
		t.Errorf("view\n%s\nwant\n%s", got, want)
	}
	if view.Session.Reason == "" {
		t.Error("the session view gives no reason")
	}
}

func TestViewConfigWhenEnvoyIsOff(t *testing.T) {
	e := newConfigEnv(t)

	view, err := envoyops.ViewConfig(e.config(""))
	if err != nil {
		t.Fatal(err)
	}

	if view.Path != e.neutral() || view.Enabled || view.URL != nil || view.Reason.FileExists || view.Reason.Path != "HOME" ||
		view.Reason.EnabledBy != nil || view.Reason.URL != nil || view.Reason.Off == nil || view.Bearer != "none" || view.Reason.Bearer.Source != nil ||
		view.Reason.Bearer.Kind != "none" || view.Seed != "none" {
		t.Errorf("view %s", asJSON(t, view))
	}
	if !strings.Contains(*view.Reason.Off, "Envoy is off") {
		t.Errorf("off reason %q", *view.Reason.Off)
	}
}

func TestViewConfigNamesTheBearersKindWithoutResolvingIt(t *testing.T) {
	marker := "command-ran"
	for _, row := range []struct {
		name   string
		token  any
		vars   map[string]string
		bearer string
		source string
		kind   string
	}{
		{"none", nil, nil, "none", "", "none"},
		{"a literal envoy.token", "secret-literal", nil, "bearer", "envoy.token", "literal"},
		{"a command envoy.token", "!touch " + marker, nil, "bearer", "envoy.token", "command"},
		{"an empty envoy.token", "", nil, "bearer", "envoy.token", "empty"},
		{"ENVOY_TOKEN", "!touch " + marker, map[string]string{"ENVOY_TOKEN": "secret-variable"}, "bearer", "ENVOY_TOKEN", "literal"},
		{"ENVOY_TOKEN_FILE naming no file", "!touch " + marker, map[string]string{"ENVOY_TOKEN_FILE": "/nonexistent/secret-path"}, "bearer", "ENVOY_TOKEN_FILE", "file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			envoy := map[string]any{"enabled": true}
			if row.token != nil {
				envoy["token"] = row.token
			}
			file := e.write("selected/envoy.json", map[string]any{"envoy": envoy})
			for k, v := range row.vars {
				e.vars[k] = v
			}

			view, err := envoyops.ViewConfig(e.config(file))
			if err != nil {
				t.Fatal(err)
			}

			if view.Bearer != row.bearer || deref(view.Reason.Bearer.Source) != row.source || view.Reason.Bearer.Kind != row.kind {
				t.Errorf("bearer %q, reason %s, want %q, source %q, kind %q", view.Bearer, asJSON(t, view.Reason.Bearer), row.bearer, row.source, row.kind)
			}
			if view.Reason.Path != "--config" {
				t.Errorf("path reason %q", view.Reason.Path)
			}
			if _, err := os.Stat(filepath.Join(e.root, "selected", marker)); err == nil {
				t.Error("the view ran envoy.token's command")
			}
			if strings.Contains(asJSON(t, view), "secret-") {
				t.Errorf("the view holds a secret: %s", asJSON(t, view))
			}
		})
	}
}

func TestViewConfigCheckedReadsTheSettingsFileOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a pipe reopened through /proc/self/fd is a Linux path")
	}
	for _, row := range []struct {
		name   string
		token  string
		kind   string
		checks envoyops.ConfigChecks
	}{
		{"a literal, no check", "secret-literal", "literal", envoyops.ConfigChecks{}},
		{"a command, no check", "!echo secret-command", "command", envoyops.ConfigChecks{}},
		{"empty, no check", "", "empty", envoyops.ConfigChecks{}},
		{"a literal, both checks", "secret-literal", "literal", envoyops.ConfigChecks{Bearer: true, Seed: true}},
		{"a command, both checks", "!echo secret-command", "command", envoyops.ConfigChecks{Bearer: true, Seed: true}},
		{"empty, the seed check", "", "empty", envoyops.ConfigChecks{Seed: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if _, err := w.WriteString(asJSON(t, map[string]any{"envoy": map[string]any{"enabled": true, "token": row.token, "natsSeed": "seed-literal"}})); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			view, err := envoyops.ViewConfigChecked(t.Context(), e.config(fmt.Sprintf("/proc/self/fd/%d", r.Fd())), row.checks)
			if err != nil {
				t.Fatal(err)
			}

			if view.Bearer != "bearer" || deref(view.Reason.Bearer.Source) != "envoy.token" || view.Reason.Bearer.Kind != row.kind || view.Seed != "literal" {
				t.Errorf("bearer %q %s, seed %q from a file that can be read once, want bearer envoy.token %s and seed literal", view.Bearer, asJSON(t, view.Reason.Bearer), view.Seed, row.kind)
			}
		})
	}
}

func TestViewConfigCheckedResolvesOnlyTheCheckedCredentials(t *testing.T) {
	for _, row := range []struct {
		name   string
		checks envoyops.ConfigChecks
		code   string
		detail string
	}{
		{"no check", envoyops.ConfigChecks{}, "", ""},
		{"the bearer", envoyops.ConfigChecks{Bearer: true}, envoyops.CodeBearerUnusable, "envoy.token: the command exited with status 1"},
		{"the seed", envoyops.ConfigChecks{Seed: true}, envoyops.CodeSeedUnusable, "envoy.natsSeed: the command exited with status 1"},
		{"both", envoyops.ConfigChecks{Bearer: true, Seed: true}, envoyops.CodeSeedUnusable, "envoy.natsSeed: the command exited with status 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			file := e.write("selected.json", map[string]any{"envoy": map[string]any{"enabled": true, "url": "http://listener.test", "token": "!touch token-ran; false", "natsSeed": "!touch seed-ran; false"}})

			view, err := envoyops.ViewConfigChecked(t.Context(), e.config(file), row.checks)

			if row.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				if view.Bearer != "bearer" || view.Seed != "command" {
					t.Errorf("bearer %q seed %q, want bearer and command", view.Bearer, view.Seed)
				}
			} else if refused := opsError(t, err, row.code); !strings.Contains(refused.Detail, row.detail) {
				t.Errorf("detail %q, want it to hold %q", refused.Detail, row.detail)
			}
			for marker, ran := range map[string]bool{"token-ran": row.checks.Bearer && !row.checks.Seed, "seed-ran": row.checks.Seed} {
				if _, err := os.Stat(filepath.Join(e.root, marker)); (err == nil) != ran {
					t.Errorf("%s exists %v, want %v", marker, err == nil, ran)
				}
			}
		})
	}
}

func TestViewConfigReportsTheSessionPredicate(t *testing.T) {
	for _, row := range []struct {
		name      string
		vars      map[string]string
		tree      []agentsession.Process
		agent     bool
		owner     string
		socket    string
		goHarness bool
		harness   string
		trade     string
	}{
		{"no harness", map[string]string{"OMP_SESSION_ID": omp}, nil, false, "", "", false, "", "cipherclient"},
		{"under omp", map[string]string{"OMP_SESSION_ID": omp}, []agentsession.Process{{PID: 42, Comm: "omp"}}, true, omp, "", false, "omp", "session"},
		{"a socket", map[string]string{"ENVOY_AGENT_SOCKET": "/nonexistent/agent.sock", "OMP_SESSION_ID": omp}, []agentsession.Process{{PID: 42, Comm: "omp"}}, true, "", "/nonexistent/agent.sock", false, "", "socket"},
		{"a Go harness socket", map[string]string{"ENVOY_AGENT_SOCKET": "/nonexistent/agent.sock", "ENVOY_AGENT_SOCKET_KIND": "go-harness"}, nil, true, "", "/nonexistent/agent.sock", true, "", "socket"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			for k, v := range row.vars {
				e.vars[k] = v
			}
			e.tree = row.tree

			view, err := envoyops.ViewConfig(e.config(""))
			if err != nil {
				t.Fatal(err)
			}

			s := view.Session
			if s.Agent != row.agent || deref(s.OwnerSession) != row.owner || deref(s.Socket) != row.socket || s.GoHarness != row.goHarness ||
				deref(s.Harness) != row.harness || s.TradeName != row.trade || s.Reason == "" {
				t.Errorf("session %s", asJSON(t, s))
			}
			if row.owner != "" && deref(s.ReplyAddress) != row.owner {
				t.Errorf("reply address %v, want %s", s.ReplyAddress, row.owner)
			}
			if row.harness != "" && (s.HarnessPID == nil || *s.HarnessPID != 42) {
				t.Errorf("harness pid %v", s.HarnessPID)
			}
			if row.socket != "" && !strings.Contains(s.Reason, "ENVOY_AGENT_SOCKET") {
				t.Errorf("reason %q does not name the socket", s.Reason)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestViewConfigRefusesSettingsItCannotRead(t *testing.T) {
	for _, row := range []struct {
		name   string
		vars   map[string]string
		file   any
		detail string
	}{
		{"a relative chain variable", map[string]string{"XDG_CONFIG_HOME": "rel"}, nil, "XDG_CONFIG_HOME: is not an absolute path"},
		{"a file that is not envoy.json", nil, map[string]any{"envoy": map[string]any{"extra": 1}}, "envoy.extra: Unrecognized key"},
		{"a file that is not JSON", nil, "{", "envoy.json: invalid JSON at line 1, column "},
		{"an ENVOY_URL that is not http", map[string]string{"ENVOY_URL": "not-a-url"}, nil, "ENVOY_URL: must be an http or https URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			for k, v := range row.vars {
				e.vars[k] = v
			}
			if row.file != nil {
				e.write("home/.config/legion/envoy.json", row.file)
			}

			_, err := envoyops.ViewConfig(e.config(""))

			refused := opsError(t, err, envoyops.CodeSettings)
			if !strings.Contains(refused.Detail, row.detail) {
				t.Errorf("detail %q, want it to hold %q", refused.Detail, row.detail)
			}
		})
	}
}

func TestCheckBearerResolvesTheBearerWithoutPrintingIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  any
		vars   map[string]string
		reason string
	}{
		{"none", nil, nil, ""},
		{"a literal", "secret-literal", nil, ""},
		{"a command", "!echo secret-command; echo secret-stderr >&2", nil, ""},
		{"ENVOY_TOKEN", nil, map[string]string{"ENVOY_TOKEN": "secret-variable"}, ""},
		{"a missing token file", "secret-literal", map[string]string{"ENVOY_TOKEN_FILE": "/nonexistent/secret-path-marker"}, "ENVOY_TOKEN_FILE: names a file that could not be read"},
		{"ENVOY_TOKEN with a space", "secret-literal", map[string]string{"ENVOY_TOKEN": "secret-with space"}, "ENVOY_TOKEN: holds whitespace or a control character"},
		{"a token for another listener", "secret-literal", map[string]string{"ENVOY_URL": "http://other.test"}, "envoy.token: is for http://listener.test, but ENVOY_URL names http://other.test"},
		{"an empty token", "", nil, "envoy.token: must be a non-empty bearer token"},
		{"a failing command", "!false", nil, "envoy.token: the command exited with status 1"},
		{"a silent command", "!true", nil, "envoy.token: the command printed nothing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			envoy := map[string]any{"enabled": true, "url": "http://listener.test"}
			if row.token != nil {
				envoy["token"] = row.token
			}
			file := e.write("selected.json", map[string]any{"envoy": envoy})
			for k, v := range row.vars {
				e.vars[k] = v
			}

			err := envoyops.CheckBearer(t.Context(), e.config(file))

			if row.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			refused := opsError(t, err, envoyops.CodeBearerUnusable)
			if !strings.Contains(refused.Detail, row.reason) || strings.Contains(refused.Detail, "secret-") {
				t.Errorf("detail %q, want %q and no value", refused.Detail, row.reason)
			}
		})
	}
}

func TestCheckSeedResolvesTheSeedWithoutPrintingIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		seed   any
		reason string
	}{
		{"none", nil, ""},
		{"empty", "", ""},
		{"a literal", "seed-literal", ""},
		{"a command", "!echo seed-command; echo seed-stderr >&2", ""},
		{"a failing command", "!echo seed-stdout; echo seed-stderr >&2; exit 1", "envoy.natsSeed: the command exited with status 1"},
		{"two words", "!printf 'a b'", "envoy.natsSeed: the command printed more than one line, or whitespace inside its value"},
		{"a literal with a no-break space", "seed\u00a0literal", "envoy.natsSeed: holds whitespace or a control character"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			envoy := map[string]any{"enabled": false, "token": "!false"}
			if row.seed != nil {
				envoy["natsSeed"] = row.seed
			}
			file := e.write("selected.json", map[string]any{"envoy": envoy})

			err := envoyops.CheckSeed(t.Context(), e.config(file))

			if row.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			refused := opsError(t, err, envoyops.CodeSeedUnusable)
			if !strings.Contains(refused.Detail, row.reason) || strings.Contains(refused.Detail, "seed-") || strings.Contains(refused.Detail, "a b") {
				t.Errorf("detail %q, want %q and no value", refused.Detail, row.reason)
			}
		})
	}
}

func TestCheckSeedChecksTheFileBeforeRunningTheCommand(t *testing.T) {
	e := newConfigEnv(t)
	file := e.write("selected.json", map[string]any{"envoy": map[string]any{"natsSeed": "!touch ran"}, "dispatch": map[string]any{"enabled": 1}})

	err := envoyops.CheckSeed(t.Context(), e.config(file))

	refused := opsError(t, err, envoyops.CodeSettings)
	if !strings.Contains(refused.Detail, "dispatch.enabled: Expected boolean") {
		t.Errorf("detail %q", refused.Detail)
	}
	if _, err := os.Stat(filepath.Join(e.root, "ran")); err == nil {
		t.Error("the seed command ran")
	}
}

func TestCheckConfigChecksOnlyTheFile(t *testing.T) {
	for _, row := range []struct {
		name string
		file any
	}{
		{"no file", nil},
		{"a file that turns Envoy off", map[string]any{"envoy": map[string]any{"enabled": false, "url": "http://127.1:9020", "token": "!touch ran"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			if row.file != nil {
				e.write("home/.config/legion/envoy.json", row.file)
			}
			for k, v := range map[string]string{"ENVOY_URL": "not-a-url", "ENVOY_TOKEN": "secret with space", "ENVOY_TOKEN_FILE": "/nonexistent", "ENVOY_NATS_URL": "nats://x"} {
				e.vars[k] = v
			}

			check, err := envoyops.CheckConfig(e.config(""))
			if err != nil {
				t.Fatal(err)
			}

			if !check.Passed || check.Path != e.neutral() || check.Reasons == nil {
				t.Errorf("check %+v", check)
			}
			if _, err := os.Stat(filepath.Join(e.root, "home", ".config", "legion", "ran")); err == nil {
				t.Error("the check ran envoy.token's command")
			}
		})
	}
}

func TestCheckConfigListsEveryFailedCheck(t *testing.T) {
	for _, row := range []struct {
		name string
		file any
		want []string
	}{
		{"an invalid URL", map[string]any{"envoy": map[string]any{"url": "http://127.0.0.256:9020"}}, []string{"envoy.url: must be an http or https URL"}},
		{"every problem of the file", map[string]any{"envoy": map[string]any{"extra": 1, "url": "http://127.0.0.256:9020"}}, []string{"envoy.extra: Unrecognized key", "envoy.url: must be an http or https URL"}},
		{"not JSON", "{", []string{"invalid JSON at line 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := newConfigEnv(t)
			file := e.write("selected.json", row.file)

			check, err := envoyops.CheckConfig(e.config(file))
			if err != nil {
				t.Fatal(err)
			}

			if check.Passed || check.Path != file || len(check.Reasons) == 0 {
				t.Fatalf("check %+v", check)
			}
			for i, want := range row.want {
				if i >= len(check.Reasons) || !strings.HasPrefix(check.Reasons[i], want) {
					t.Errorf("reasons %q, want %q at %d", check.Reasons, want, i)
				}
			}
			if data := asJSON(t, check); !strings.HasPrefix(data, `{"passed":false,"reasons":[`) {
				t.Errorf("JSON %s", data)
			}
		})
	}
}

func TestCheckConfigRefusesWhenNoFileCanBeChosen(t *testing.T) {
	e := newConfigEnv(t)
	e.vars["OPENCODE_CONFIG_DIR"] = "opencode"

	_, err := envoyops.CheckConfig(e.config(""))

	refused := opsError(t, err, envoyops.CodeSettings)
	if !strings.Contains(refused.Detail, "OPENCODE_CONFIG_DIR: is not an absolute path") {
		t.Errorf("detail %q", refused.Detail)
	}
}
