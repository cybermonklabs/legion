package envoysettings_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
			var invalid *envoysettings.FileError
			if !errors.As(err, &invalid) {
				t.Fatalf("error = %v; want problems %q", err, c.Issues)
			}
			var problems []string
			for _, p := range invalid.Problems {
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
	for _, addr := range []string{"http://127.1:9020", "http://[::1]:9020"} {
		path := config(t, map[string]any{"url": "\u00a0" + addr + "/\ufeff", "natsAuth": "arbitrary", "inbound": ""})
		s, err := envoysettings.Load(lookup(nil), path)
		if err != nil || s.URL != addr {
			t.Fatalf("listener = %q, %v; want %q", s.URL, err, addr)
		}
	}
}

func TestBearerPriorityAndOrigin(t *testing.T) {
	path := config(t, map[string]any{"url": "https://listener.test/prefix/", "token": "fixture-file-secret"})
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
	path := config(t, map[string]any{"token": "!cat token; printf x >> ran; sleep 30 &", "natsSeed": "!cat seed"})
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
	path = config(t, map[string]any{"token": "!printf never-print-this; exit 3"})
	s, err = envoysettings.Load(lookup(nil), path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Bearer(t.Context())
	if err == nil || !strings.Contains(err.Error(), "envoy.token") || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "never-print-this") {
		t.Fatalf("command error = %v", err)
	}
}
