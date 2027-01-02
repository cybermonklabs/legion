package envoysettings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoyjsontest"
	"github.com/sjawhar/envoy/envoysettings"
)

func lookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) { value, ok := env[key]; return value, ok }
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func config(t *testing.T, entries map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "envoy.json")
	data, err := json.Marshal(map[string]any{"envoy": entries})
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data))
	return path
}

func TestSelectedConfigPath(t *testing.T) {
	root := t.TempDir()
	env := map[string]string{"ENVOY_CONFIG_FILE": root + "/named", "OMP_PROFILE": "work", "PI_CODING_AGENT_DIR": root + "/pi", "CLAUDE_CODE_CHILD_SESSION": "1", "CLAUDE_CONFIG_DIR": root + "/claude", "OPENCODE_CONFIG_DIR": root + "/open", "XDG_CONFIG_HOME": root + "/xdg", "HOME": root + "/home"}
	for _, tc := range []struct{ key, path string }{
		{"ENVOY_CONFIG_FILE", "/named"}, {"PI_CODING_AGENT_DIR", "/pi/envoy.json"}, {"CLAUDE_CONFIG_DIR", "/claude/envoy.json"}, {"OPENCODE_CONFIG_DIR", "/open/envoy.json"}, {"XDG_CONFIG_HOME", "/xdg/legion/envoy.json"}, {"HOME", "/home/.config/legion/envoy.json"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			s, err := envoysettings.Load(lookup(env), "")
			if err != nil || s.Path != root+tc.path || s.PathSource != tc.key {
				t.Fatalf("settings = %+v, %v", s, err)
			}
			value := env[tc.key]
			env[tc.key] = "private-relative-path"
			s, err = envoysettings.Load(lookup(env), "")
			if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), "private-relative-path") {
				t.Fatalf("relative %s = %v", tc.key, err)
			}
			override, err := envoysettings.Load(lookup(env), root+"/override")
			if err != nil || override.Path != root+"/override" || override.PathSource != "--config" {
				t.Fatalf("override = %+v, %v", override, err)
			}
			env[tc.key] = value
		})
		delete(env, tc.key)
	}
	env = map[string]string{"HOME": root, "OMP_PROFILE": "default", "PI_CODING_AGENT_DIR": "ignored", "CLAUDE_CODE_CHILD_SESSION": "0", "CLAUDE_CONFIG_DIR": "also-ignored"}
	s, err := envoysettings.Load(lookup(env), "")
	if err != nil || s.Path != root+"/.config/legion/envoy.json" {
		t.Fatalf("default profile = %+v, %v", s, err)
	}
}

func TestEnvoyJSONFixtures(t *testing.T) {
	for _, c := range envoyjsontest.Cases(t) {
		t.Run(c.Name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "envoy.json")
			write(t, path, string(c.File))
			got, err := envoysettings.Load(lookup(nil), path)
			if len(c.Issues) == 0 {
				if err != nil || !slices.Equal(got.NatsURLs, c.NatsURLs) {
					t.Fatalf("settings = %v, %v; want NATS URLs %q", got, err, c.NatsURLs)
				}
				return
			}
			found := got.Ignored
			if !slices.ContainsFunc(c.Issues, func(issue string) bool { return !strings.HasSuffix(issue, ": Unrecognized key") }) {
				if err != nil || !slices.Equal(got.NatsURLs, c.NatsURLs) {
					t.Fatalf("settings = %v, %v; want the unknown members %q ignored and NATS URLs %q", got, err, c.Issues, c.NatsURLs)
				}
			} else {
				var invalid *envoysettings.FileError
				if !errors.As(err, &invalid) {
					t.Fatalf("error = %v; want problems %q", err, c.Issues)
				}
				found = invalid.Problems
			}
			var problems []string
			for _, p := range found {
				problems = append(problems, p.String())
			}
			if !slices.Equal(problems, c.Issues) {
				t.Fatalf("problems = %q; want %q", problems, c.Issues)
			}
		})
	}
}

func TestListenerURLs(t *testing.T) {
	for _, address := range []string{"listener.test:9020", "http://127.0.0.1:65536", "http://127.0.0.256:9020", "http://[::1]x:9020"} {
		for _, field := range []string{"envoy.url", "dispatch.serverUrl", "ENVOY_URL"} {
			t.Run(field+"/"+address, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "envoy.json")
				env := map[string]string{}
				switch field {
				case "envoy.url":
					write(t, path, fmt.Sprintf(`{"envoy":{"url":%q}}`, address))
				case "dispatch.serverUrl":
					write(t, path, fmt.Sprintf(`{"dispatch":{"serverUrl":%q}}`, address))
				default:
					env[field] = address
				}
				_, err := envoysettings.Load(lookup(env), path)
				if err == nil || !strings.Contains(err.Error(), field) {
					t.Fatalf("error = %v; want %s refused", err, field)
				}
			})
		}
	}
	for addr, want := range map[string]string{"http://127.1:9020": "http://127.0.0.1:9020", "http://[::1]:9020": "http://[::1]:9020"} {
		path := config(t, map[string]any{"enabled": true, "url": "\u00a0" + addr + "/\ufeff", "natsAuth": "arbitrary", "inbound": ""})
		s, err := envoysettings.Load(lookup(nil), path)
		if err != nil || s.URL != want {
			t.Fatalf("listener = %q, %v; want %q", s.URL, err, want)
		}
	}
}

func TestBearerPriorityAndOrigin(t *testing.T) {
	path := config(t, map[string]any{"enabled": true, "url": "https://listener.test/prefix/", "token": "fixture-file-secret"})
	tokenFile := filepath.Join(t.TempDir(), "bearer")
	write(t, tokenFile, "\u00a0fixture-pointer-secret\ufeff\n")
	for _, tc := range []struct {
		env           map[string]string
		token, source string
		refused       bool
	}{
		{map[string]string{"ENVOY_TOKEN_FILE": tokenFile, "ENVOY_TOKEN": "fixture-env-secret"}, "fixture-pointer-secret", "ENVOY_TOKEN_FILE", false},
		{map[string]string{"ENVOY_TOKEN": "fixture-env-secret", "ENVOY_URL": "https://other.test"}, "fixture-env-secret", "ENVOY_TOKEN", false},
		{map[string]string{"ENVOY_URL": "https://LISTENER.TEST:443/another"}, "fixture-file-secret", "envoy.token", false},
		{map[string]string{"ENVOY_URL": "https://other.test"}, "", "", true},
		{map[string]string{"ENVOY_TOKEN_FILE": tokenFile + "-missing", "ENVOY_TOKEN": "fixture-env-secret"}, "", "", true},
		{map[string]string{"ENVOY_TOKEN": "fixture-env\u00a0secret"}, "", "", true},
	} {
		s, err := envoysettings.Load(lookup(tc.env), path)
		var bearer string
		if err == nil {
			bearer, err = s.Bearer(t.Context())
		}
		if (err != nil) != tc.refused || bearer != tc.token || (!tc.refused && s.BearerSource != tc.source) {
			t.Fatalf("bearer error = %v, source = %q, value matched = %t", err, s.BearerSource, bearer == tc.token)
		}
		if formatted := fmt.Sprintf("%v %+v %#v %v", s, s, s, err); strings.Contains(formatted, "fixture-") {
			t.Fatal("settings formatting exposed a secret")
		}
	}
}

func TestDisabledSettingsBypassEnvironment(t *testing.T) {
	path := config(t, map[string]any{"enabled": false, "token": "!false"})
	s, err := envoysettings.Load(lookup(map[string]string{"ENVOY_URL": "invalid", "ENVOY_TOKEN_FILE": "missing"}), path)
	if err != nil || s.Enabled {
		t.Fatalf("disabled settings = %v, %v", s, err)
	}
	token, err := s.Bearer(t.Context())
	if err != nil || token != "" {
		t.Fatalf("disabled bearer = %t, %v", token != "", err)
	}
}

func TestFileCommandsReadBesideConfigAndKeepSecretsOutOfErrors(t *testing.T) {
	path := config(t, map[string]any{"enabled": true, "token": "!cat token; printf x >> ran; sleep 30 &", "natsSeed": "!cat seed"})
	dir := filepath.Dir(path)
	write(t, filepath.Join(dir, "token"), "\u00a0one-token\ufeff\n")
	write(t, filepath.Join(dir, "seed"), "seed-value\n")
	s, err := envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("command ran during Load: %v", err)
	}
	for range 2 {
		token, err := s.Bearer(t.Context())
		if err != nil || token != "one-token" {
			t.Fatalf("token matched = %t, error = %v", token == "one-token", err)
		}
	}
	if ran, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || string(ran) != "x" {
		t.Fatalf("token command ran %d times (%v)", len(ran), err)
	}
	if kind, err := s.CheckSeed(t.Context()); err != nil || kind != "command" {
		t.Fatalf("seed = %q, %v", kind, err)
	}
	path = config(t, map[string]any{"enabled": true, "token": "!printf never-print-this; exit 3"})
	s, err = envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Bearer(t.Context())
	if err == nil || !strings.Contains(err.Error(), "envoy.token") || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "never-print-this") {
		t.Fatalf("command error = %v", err)
	}
}

func TestEnvoyIsOnOnlyWhenTheFileOrTheEnvironmentTurnsItOn(t *testing.T) {
	t.Parallel()
	file := config(t, map[string]any{"url": "https://file.test", "token": "fixture-file-secret", "natsSeed": ""})
	absent := filepath.Join(t.TempDir(), "envoy.json")
	enabled := config(t, map[string]any{"enabled": true})
	disabled := config(t, map[string]any{"enabled": false, "url": "https://file.test"})
	for _, tc := range []struct {
		name, path                  string
		env                         map[string]string
		on                          bool
		why, url, urlSource, source string
	}{
		{"absent file", absent, nil, false, "no envoy.json at " + absent, "", "", ""},
		{"no enabled key", file, nil, false, file + " has no enabled envoy section", "", "", ""},
		{"NATS variable without a server", file, map[string]string{"ENVOY_NATS_URL": " ,\u00a0,"}, false, "neither ENVOY_URL nor ENVOY_NATS_URL", "", "", ""},
		{"NATS variable", file, map[string]string{"ENVOY_NATS_URL": "nats://nats.test:4222"}, true, "ENVOY_NATS_URL", "http://127.0.0.1:9020", "default", ""},
		{"listener variable", file, map[string]string{"ENVOY_URL": "https://file.test/"}, true, "ENVOY_URL", "https://file.test", "ENVOY_URL", ""},
		{"listener variable and token", absent, map[string]string{"ENVOY_URL": "https://other.test", "ENVOY_TOKEN": "fixture-env-secret"}, true, "ENVOY_URL", "https://other.test", "ENVOY_URL", "ENVOY_TOKEN"},
		{"enabled without a URL", enabled, nil, true, "envoy.enabled", "http://127.0.0.1:9020", "default", ""},
		{"disabled wins", disabled, map[string]string{"ENVOY_URL": "https://file.test", "ENVOY_NATS_URL": "nats://nats.test:4222", "ENVOY_TOKEN": "fixture-env-secret"}, false, disabled + " sets envoy.enabled to false", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := envoysettings.Load(lookup(tc.env), tc.path)
			if err != nil {
				t.Fatal(err)
			}
			reason := s.EnabledBy
			if !tc.on {
				reason = s.OffReason
			}
			if s.Enabled != tc.on || !strings.Contains(reason, tc.why) || s.URL != tc.url || s.URLSource != tc.urlSource || s.BearerSource != tc.source {
				t.Fatalf("settings = %#v; want on %t (%q), URL %q from %q, bearer from %q", s, tc.on, tc.why, tc.url, tc.urlSource, tc.source)
			}
			if !tc.on && !strings.Contains(s.OffReason, "Envoy is off") {
				t.Fatalf("off reason = %q", s.OffReason)
			}
			bearer, err := s.Bearer(t.Context())
			if err != nil || (bearer != "") != (tc.source != "") || strings.Contains(bearer, "file") {
				t.Fatalf("bearer from %q: present %t, %v", tc.source, bearer != "", err)
			}
		})
	}
}

func TestSeedKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		entries map[string]any
		kind    string
		refused bool
	}{
		{map[string]any{}, "none", false},
		{map[string]any{"natsSeed": ""}, "empty", false},
		{map[string]any{"natsSeed": "fixture-seed"}, "literal", false},
		{map[string]any{"natsSeed": "fixture seed"}, "literal", true},
		{map[string]any{"natsSeed": "!printf fixture-seed"}, "command", false},
		{map[string]any{"natsSeed": "!printf 'fixture\\nseed'"}, "command", true},
	} {
		path := config(t, tc.entries)
		s, err := envoysettings.Load(lookup(nil), path)
		if err != nil || s.SeedKind != tc.kind {
			t.Fatalf("%v: seed kind = %q, %v; want %q", tc.entries, s.SeedKind, err, tc.kind)
		}
		kind, err := s.CheckSeed(t.Context())
		if (err != nil) != tc.refused || (!tc.refused && kind != tc.kind) {
			t.Fatalf("%v: checked seed = %q, %v", tc.entries, kind, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "envoy.natsSeed") || strings.Contains(err.Error(), "fixture")) {
			t.Fatalf("seed error = %v", err)
		}
	}
}

func TestBearerKinds(t *testing.T) {
	t.Parallel()
	tokenFile := filepath.Join(t.TempDir(), "bearer")
	for _, tc := range []struct {
		name    string
		entries map[string]any
		env     map[string]string
		kind    string
	}{
		{"no bearer", map[string]any{"enabled": true}, nil, "none"},
		{"Envoy off", map[string]any{"enabled": false, "token": "!false"}, map[string]string{"ENVOY_TOKEN": "fixture-env-secret"}, "none"},
		{"a token file", map[string]any{"enabled": true, "token": "!false"}, map[string]string{"ENVOY_TOKEN_FILE": tokenFile + "-missing", "ENVOY_TOKEN": "fixture-env-secret"}, "file"},
		{"a token variable", map[string]any{"enabled": true, "token": "!false"}, map[string]string{"ENVOY_TOKEN": "fixture-env-secret"}, "literal"},
		{"a literal envoy.token", map[string]any{"enabled": true, "token": "fixture-file-secret"}, nil, "literal"},
		{"a command envoy.token", map[string]any{"enabled": true, "token": "!false"}, nil, "command"},
		{"an empty envoy.token", map[string]any{"enabled": true, "token": ""}, nil, "empty"},
		{"an envoy.token the file does not turn on", map[string]any{"token": "fixture-file-secret"}, map[string]string{"ENVOY_URL": "https://listener.test"}, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := envoysettings.Load(lookup(tc.env), config(t, tc.entries))
			if err != nil || s.BearerKind != tc.kind {
				t.Fatalf("bearer kind = %q from %q, %v; want %q", s.BearerKind, s.BearerSource, err, tc.kind)
			}
		})
	}
}

func TestBearersTheListenerCannotTakeAreRefusedWithoutTheirValue(t *testing.T) {
	t.Parallel()
	refused := "ENVOY_TOKEN_FILE: names a file that holds whitespace or a control character"
	for _, tc := range []struct {
		name    string
		entries map[string]any
		env     map[string]string
		pointer string
		token   string
		reason  string
	}{
		{"an empty token file", map[string]any{"enabled": true}, nil, " \n", "", "ENVOY_TOKEN_FILE: names a file that is empty"},
		{"a token file with a space inside", map[string]any{"enabled": true}, nil, "one two\n", "", refused},
		{"a token file holding a NUL", map[string]any{"enabled": true}, nil, "\x00", "", refused},
		{"a token file with a no-break space inside", map[string]any{"enabled": true}, nil, "pointer\u00a0value", "", refused},
		{"a token file trimmed as JavaScript trims", map[string]any{"enabled": true}, nil, "\u00a0\ufeffpointer-value\ufeff\u00a0\n", "pointer-value", ""},
		{"an envoy.token with a space inside", map[string]any{"enabled": true, "token": "file token"}, nil, "", "", "envoy.token: holds whitespace or a control character"},
		{"an envoy.token with a BOM inside", map[string]any{"enabled": true, "token": "file\ufefftoken"}, nil, "", "", "envoy.token: holds whitespace or a control character"},
		{"an envoy.token holding a NUL", map[string]any{"enabled": true, "token": "file\x00token"}, nil, "", "", "envoy.token: holds whitespace or a control character"},
		{"an ENVOY_TOKEN with a newline", map[string]any{"enabled": true}, map[string]string{"ENVOY_TOKEN": "env\ntoken"}, "", "", "ENVOY_TOKEN: holds whitespace or a control character"},
		{"an ENVOY_TOKEN that ends in a no-break space", map[string]any{"enabled": true}, map[string]string{"ENVOY_TOKEN": "env-token\u00a0"}, "", "", "ENVOY_TOKEN: holds whitespace or a control character"},
		{"an ENVOY_TOKEN with a C1 next line", map[string]any{"enabled": true}, map[string]string{"ENVOY_TOKEN": "env\u0085token"}, "", "", "ENVOY_TOKEN: holds whitespace or a control character"},
		{"an ENVOY_TOKEN with a C1 control", map[string]any{"enabled": true}, map[string]string{"ENVOY_TOKEN": "env\u009ftoken"}, "", "", "ENVOY_TOKEN: holds whitespace or a control character"},
		{"an ENVOY_TOKEN with a no-break space and no file", nil, map[string]string{"ENVOY_URL": "http://listener.test", "ENVOY_TOKEN": "env\u00a0token"}, "", "", "ENVOY_TOKEN: holds whitespace or a control character"},
		{"an empty envoy.token for another listener", map[string]any{"enabled": true, "url": "http://listener.test", "token": ""}, map[string]string{"ENVOY_URL": "http://other.test"}, "", "", "envoy.token: is for http://listener.test, but ENVOY_URL names http://other.test"},
		{"an envoy.token with no url, for the default listener", map[string]any{"enabled": true, "token": "file-token"}, map[string]string{"ENVOY_URL": "http://127.0.0.1:9020"}, "", "file-token", ""},
		{"an ENVOY_URL with a user, the default port and a path, for the file's listener", map[string]any{"enabled": true, "url": "http://listener.test", "token": "file-token"}, map[string]string{"ENVOY_URL": "HTTP://user@Listener.TEST:80/base/"}, "", "file-token", ""},
		{"an empty ENVOY_TOKEN_FILE, which leaves ENVOY_TOKEN", map[string]any{"enabled": true, "token": "file-token"}, map[string]string{"ENVOY_TOKEN_FILE": "", "ENVOY_TOKEN": "env-token"}, "", "env-token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "envoy.json")
			if tc.entries != nil {
				path = config(t, tc.entries)
			}
			env := map[string]string{}
			for key, value := range tc.env {
				env[key] = value
			}
			if tc.pointer != "" {
				env["ENVOY_TOKEN_FILE"] = filepath.Join(t.TempDir(), "pointer-path-marker")
				write(t, env["ENVOY_TOKEN_FILE"], tc.pointer)
			}
			s, err := envoysettings.Load(lookup(env), path)
			var token string
			if err == nil {
				token, err = s.Bearer(t.Context())
			}
			if tc.reason == "" {
				if err != nil || token != tc.token {
					t.Fatalf("bearer matched = %t, error = %v; want %q", token == tc.token, err, tc.token)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("bearer error = %v; want %q", err, tc.reason)
			}
			fileToken, _ := tc.entries["token"].(string)
			for _, hidden := range []string{fileToken, env["ENVOY_TOKEN"], tc.pointer, env["ENVOY_TOKEN_FILE"]} {
				if strings.TrimSpace(hidden) != "" && strings.Contains(err.Error(), hidden) {
					t.Errorf("bearer error %q holds %q", err, hidden)
				}
			}
		})
	}
}

func TestTwoJSONValuesAreInvalidJSON(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "envoy.json")
	first := `{"envoy":{"enabled":true}} `
	write(t, path, first+`{"envoy":{"token":"second-value"}}`)
	_, err := envoysettings.Load(lookup(nil), path)
	var invalid *envoysettings.FileError
	want := fmt.Sprintf("%s: invalid JSON at line 1, column %d", path, len(first)+1)
	if !errors.As(err, &invalid) || len(invalid.Problems) != 1 || err.Error() != want {
		t.Fatalf("two JSON values = %v; want %q", err, want)
	}
}

func TestFileCommandThatOutlivesItsBoundIsStopped(t *testing.T) {
	t.Parallel()
	path := config(t, map[string]any{"enabled": true, "token": "!(sleep 11; printf late > late) & sleep 30"})
	s, err := envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = s.Bearer(t.Context())
	if took := time.Since(started); err == nil || !strings.Contains(err.Error(), "did not finish within 10 s") || took > 15*time.Second {
		t.Fatalf("bounded command = %v after %s", err, took)
	}
	time.Sleep(13*time.Second - time.Since(started))
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the command kept running past its bound: %v", err)
	}
}

func TestACancelledCallLeavesTheBearerCommandToTheNextCall(t *testing.T) {
	t.Parallel()
	path := config(t, map[string]any{"enabled": true, "token": "!printf x >> ran; sleep 2; printf slow-token"})
	s, err := envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	first, cancel := context.WithCancel(t.Context())
	timer := time.AfterFunc(300*time.Millisecond, cancel)
	defer timer.Stop()
	started := time.Now()
	_, err = s.Bearer(first)
	if took := time.Since(started); !errors.Is(err, context.Canceled) || took > time.Second {
		t.Fatalf("the cancelled call = %v after %s; want its own cancellation when it was cancelled", err, took)
	}
	token, err := s.Bearer(t.Context())
	if err != nil || token != "slow-token" {
		t.Fatalf("the next call: token matched = %t, error = %v", token == "slow-token", err)
	}
	if ran, err := os.ReadFile(filepath.Join(filepath.Dir(path), "ran")); err != nil || string(ran) != "xx" {
		t.Fatalf("the command ran %d times (%v); want twice: the cancelled call stops its own run, and the next call runs the command again", len(ran), err)
	}
}

func TestAFailedBearerCommandIsNotKept(t *testing.T) {
	t.Parallel()
	path := config(t, map[string]any{"enabled": true, "token": "!if [ -e failed ]; then printf second-token; else touch failed; exit 3; fi"})
	s, err := envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Bearer(t.Context()); err == nil || !strings.Contains(err.Error(), "exited with status 3") {
		t.Fatalf("the first call = %v; want the command's failure", err)
	}
	if token, err := s.Bearer(t.Context()); err != nil || token != "second-token" {
		t.Fatalf("the second call: token matched = %t, error = %v; want the command run again", token == "second-token", err)
	}
}

func TestUnreadableFileIsAProblem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, err := envoysettings.Load(lookup(nil), dir)
	var invalid *envoysettings.FileError
	if !errors.As(err, &invalid) || invalid.Path != dir || len(invalid.Problems) != 1 || invalid.Problems[0].String() != ": could not be read" || err.Error() != dir+": could not be read" {
		t.Fatalf("directory as envoy.json = %#v: %v", err, err)
	}
	_, err = envoysettings.Load(lookup(map[string]string{}), "")
	if err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Fatalf("no HOME = %v", err)
	}
}
