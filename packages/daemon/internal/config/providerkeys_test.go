package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

const stubAgentSecrets = `#!/bin/sh
echo "$*" >> "$STUB_DIR/calls"
echo "${AGENT_SECRETS_URL-}" > "$STUB_DIR/url"
if [ "$1" != "--reason=legion-daemon-provider-key" ] || [ "$3" != "--" ]; then
  echo "stub: unexpected arguments" >&2
  exit 98
fi
name=$2
shift 3
case "$name" in
  AGENT_KEY) AGENT_KEY=agent-value; export AGENT_KEY ;;
  SECOND_KEY) SECOND_KEY=second-value; export SECOND_KEY ;;
  EMPTY_KEY) EMPTY_KEY=; export EMPTY_KEY ;;
  MISSING_KEY) echo "agent-secrets: no secret named 'MISSING_KEY'" >&2; exit 1 ;;
  PENDING_KEY) echo 'agent-secrets: request r-1 is still waiting for approval; nothing was run' >&2; exit 75 ;;
  KILLED_KEY) echo 'agent-secrets: waiting for a grant' >&2; kill -KILL $$ ;;
  FOLDED_NAME_KEY_0123) echo "agent-secrets: no secret $(printf %s "$name" | tr A-Z a-z)" >&2; exit 5 ;;
  *) echo "stub: unexpected $name" >&2; exit 99 ;;
esac
exec "$@"
`

const brokerURL = "https://broker.example"

const shownRead = "agent-secrets --reason=legion-daemon-provider-key [the key name] -- printenv [the key name]"

func agentSecretsStub(t *testing.T) (environ []string, stubDir string) {
	t.Helper()
	stubDir = t.TempDir()
	if err := testexec.WriteFile(filepath.Join(stubDir, "agent-secrets"), []byte(stubAgentSecrets), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{
		"PATH=" + stubDir + ":/usr/bin:/bin",
		"STUB_DIR=" + stubDir,
		"HOME=" + t.TempDir(),
		"AGENT_SECRETS_URL=" + brokerURL,
	}, stubDir
}

func readStub(t *testing.T, stubDir, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(stubDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(body))
}

func TestMaterializeProviderKeysWritesEachValueAsADaemonHeldFile(t *testing.T) {
	environ, stubDir := agentSecretsStub(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	logged := &strings.Builder{}
	log := slog.New(slog.NewTextHandler(logged, nil))

	dir, err := MaterializeProviderKeys([]ProviderKey{
		{Env: "AGENT_ENV", Secret: "AGENT_KEY"},
		{Env: "SECOND_ENV", Secret: "SECOND_KEY"},
	}, stateDir, environ, paneuser.Modes{}, log)
	if err != nil {
		t.Fatalf("MaterializeProviderKeys: %v", err)
	}

	if want := filepath.Join(stateDir, "secrets", "provider-env"); dir != want {
		t.Errorf("dir = %q, want %q", dir, want)
	}
	if info, err := os.Stat(dir); err != nil {
		t.Errorf("provider-env directory: %v", err)
	} else if info.Mode().Perm() != 0o700 {
		t.Errorf("provider-env directory mode %v, want 0700", info.Mode().Perm())
	}
	for name, want := range map[string]string{"AGENT_ENV": "agent-value", "SECOND_ENV": "second-value"} {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		} else if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", path, info.Mode().Perm())
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s holds the wrong bytes", name)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("provider-env holds %d entries, want exactly the two variables (no temporary files, nothing named for a broker secret)", len(entries))
	}

	if calls := readStub(t, stubDir, "calls"); calls != "--reason=legion-daemon-provider-key AGENT_KEY -- printenv AGENT_KEY\n--reason=legion-daemon-provider-key SECOND_KEY -- printenv SECOND_KEY" {
		t.Errorf("agent-secrets was run as:\n%s", calls)
	}
	if got := readStub(t, stubDir, "url"); got != brokerURL {
		t.Errorf("agent-secrets ran with AGENT_SECRETS_URL %q, want the daemon's own %q", got, brokerURL)
	}
	if strings.Contains(logged.String(), "SECOND_KEY") {
		t.Errorf("a broker secret's name reached the log:\n%s", logged)
	}
	if strings.Contains(logged.String(), "-value") {
		t.Errorf("a value reached the log:\n%s", logged)
	}
}

func TestMaterializeProviderKeysKeepsExactlyTheConfiguredKeys(t *testing.T) {
	environ, _ := agentSecretsStub(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	log := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))

	agent := ProviderKey{Env: "AGENT_ENV", Secret: "AGENT_KEY"}
	dir, err := MaterializeProviderKeys([]ProviderKey{agent, {Env: "SECOND_ENV", Secret: "SECOND_KEY"}}, stateDir, environ, paneuser.Modes{}, log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeProviderKeys([]ProviderKey{agent}, stateDir, environ, paneuser.Modes{}, log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SECOND_ENV")); !os.IsNotExist(err) {
		t.Errorf("a key dropped from provider_keys is still on disk (stat: %v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENT_ENV")); err != nil {
		t.Errorf("a configured key is gone: %v", err)
	}

	none, err := MaterializeProviderKeys(nil, stateDir, environ, paneuser.Modes{}, log)
	if err != nil || none != "" {
		t.Fatalf("no provider keys = (%q, %v), want no directory", none, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the provider-env directory outlived its last key (stat: %v)", err)
	}
}

func TestMaterializeProviderKeysRefuses(t *testing.T) {
	const pasted = "MadeUpProviderKey0123456789abcdefXYZ"
	for _, tc := range []struct {
		name, env, key string
		path           bool
		want           string
	}{
		{"the broker refuses", "ENV_MISSING_KEY", "MISSING_KEY", true, "provider_keys.ENV_MISSING_KEY: " + shownRead + " failed (exit 1): agent-secrets: no secret named '[the key name]'"},
		{"the request still waits for approval", "ENV_PENDING_KEY", "PENDING_KEY", true, "provider_keys.ENV_PENDING_KEY: " + shownRead + " failed (exit 75): agent-secrets: request r-1 is still waiting for approval; nothing was run"},
		{"the value is empty", "ENV_EMPTY_KEY", "EMPTY_KEY", true, "provider_keys.ENV_EMPTY_KEY: " + shownRead + " printed no value"},
		{"the read is killed", "ENV_KILLED_KEY", "KILLED_KEY", true, "provider_keys.ENV_KILLED_KEY: " + shownRead + " failed (signal: killed): agent-secrets: waiting for a grant"},
		{"no agent-secrets command", "ENV_AGENT_KEY", "AGENT_KEY", false, "provider_keys.AGENT_ENV: the agent-secrets command is not on PATH, so the broker secret it names cannot be read"},
		{"a provider's key pasted where its name goes", "GEMINI_API_KEY", pasted, true, "provider_keys.GEMINI_API_KEY: " + shownRead + " failed (exit 99): stub: unexpected [the key name]"},
		{"a stderr quoting the key name case-folded", "ENV_FOLDED_NAME_KEY", "FOLDED_NAME_KEY_0123", true, "provider_keys.ENV_FOLDED_NAME_KEY: " + shownRead + " failed (exit 5): its stderr (45 bytes) holds part of the key name, so it is not printed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environ, _ := agentSecretsStub(t)
			if !tc.path {
				environ[0] = "PATH=" + t.TempDir()
			}
			stateDir := filepath.Join(t.TempDir(), "state")
			log := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
			_, err := MaterializeProviderKeys([]ProviderKey{
				{Env: "AGENT_ENV", Secret: "AGENT_KEY"},
				{Env: tc.env, Secret: tc.key},
			}, stateDir, environ, paneuser.Modes{}, log)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), pasted) {
				t.Errorf("the refusal quotes the key pasted where its name goes: %v", err)
			}
			if strings.Contains(err.Error(), "-value\n") || strings.Contains(err.Error(), "agent-value") {
				t.Errorf("the refusal carries a value: %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(stateDir, "secrets", "provider-env", "AGENT_ENV")); !os.IsNotExist(statErr) {
				t.Errorf("a refused boot still wrote AGENT_ENV (stat: %v)", statErr)
			}
		})
	}
}

func TestProviderKeysMayNotNameAnAgentSecretsVariable(t *testing.T) {
	for _, name := range []string{"AGENT_SECRETS_URL", "AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_LAUNCHER_TOKEN"} {
		_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"provider_keys:\n  "+name+": x\n"), noEnv)
		if err == nil || !strings.Contains(err.Error(), "provider_keys names "+name) || !strings.Contains(err.Error(), "AGENT_SECRETS_") {
			t.Fatalf("%s: err %v, want the agent-secrets refusal", name, err)
		}
	}
}

func TestProviderKeysMayNotNameAGhVariableEveryPaneSets(t *testing.T) {
	for _, name := range []string{"GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH"} {
		t.Run(name, func(t *testing.T) {
			want := "provider_keys names " + name + ", which the daemon sets on every pane and pod (the role's GitHub App tokens are the gh files under LEGION_GH_OWNERS_DIR, GH_CONFIG_DIR its issue's owner's and LEGION_GH_PATH the real gh `legion gh` runs; GH_TOKEN, GITHUB_TOKEN and GH_HOST are emptied so nothing outranks them), so a provider key may not use that name"
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"provider_keys:\n  "+name+": "+name+"_TESTS\n"), noEnv)
			if err == nil || err.Error() != want {
				t.Fatalf("LoadForValidation = %v, want %q", err, want)
			}
		})
	}
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"provider_keys:\n  GEMINI_API_KEY: GEMINI_API_KEY_TESTS\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation with a provider key of another name: %v", err)
	}
	if want := []ProviderKey{{Env: "GEMINI_API_KEY", Secret: "GEMINI_API_KEY_TESTS"}}; !reflect.DeepEqual(cfg.ProviderKeys, want) {
		t.Fatalf("ProviderKeys = %+v, want %+v", cfg.ProviderKeys, want)
	}
}

func TestATmuxProviderKeyIsRefusedForAVariablePaneEnvMayNotSet(t *testing.T) {
	for _, tc := range []struct{ name, how, value string }{
		{runtime.RoleIdentitiesVariable, "a broker secret", runtime.RoleIdentitiesVariable + "_TESTS"},
		{runtime.RoleIdentitiesVariable, "a file", "file:/etc/legion/providers/" + runtime.RoleIdentitiesVariable},
		{runtime.RoleProfileVariable, "a broker secret", runtime.RoleProfileVariable + "_TESTS"},
		{runtime.RoleProfileVariable, "a file", "file:/etc/legion/providers/" + runtime.RoleProfileVariable},
		{runtime.RoleTypeVariable, "a broker secret", runtime.RoleTypeVariable + "_TESTS"},
		{runtime.RoleTypeVariable, "a file", "file:/etc/legion/providers/" + runtime.RoleTypeVariable},
		{runtime.SessionExclusiveVariable, "a broker secret", runtime.SessionExclusiveVariable + "_TESTS"},
		{"ENVOY_TOKEN_FILE", "a broker secret", "ENVOY_TOKEN_FILE_TESTS"},
	} {
		t.Run(tc.name+" as "+tc.how, func(t *testing.T) {
			why := runtime.PaneVariableRefusal(tc.name, "")
			if why == "" {
				t.Fatalf("runtime.PaneVariableRefusal(%s, \"\") refuses nothing, so this row tests nothing", tc.name)
			}
			want := "provider_keys names " + tc.name + ": " + why
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"provider_keys:\n  "+tc.name+": "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != want {
				t.Fatalf("LoadForValidation = %v, want %q", err, want)
			}
		})
	}
}

func TestAProviderKeyMayNameAFileUnderTmux(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"provider_keys:\n  ANTHROPIC_API_KEY: file:/etc/legion/providers//ANTHROPIC_API_KEY\n  GEMINI_API_KEY: GEMINI_API_KEY_TESTS\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation with a file provider key: %v", err)
	}
	want := []ProviderKey{{Env: "ANTHROPIC_API_KEY", File: "/etc/legion/providers/ANTHROPIC_API_KEY"}, {Env: "GEMINI_API_KEY", Secret: "GEMINI_API_KEY_TESTS"}}
	if !reflect.DeepEqual(cfg.ProviderKeys, want) {
		t.Fatalf("ProviderKeys = %+v, want %+v", cfg.ProviderKeys, want)
	}
	_, err = LoadForValidation(writeConfigFile(t, minimalFile+"provider_keys:\n  GH_TOKEN: file:/etc/legion/providers/GH_TOKEN\n"), noEnv)
	if err == nil || !strings.HasPrefix(err.Error(), "provider_keys names GH_TOKEN, which the daemon sets on every pane and pod") {
		t.Fatalf("LoadForValidation of a file provider key named GH_TOKEN = %v, want the gh variable refused", err)
	}
}

func TestMaterializeProviderKeysReadsAFileKey(t *testing.T) {
	environ, stubDir := agentSecretsStub(t)
	keyFile := filepath.Join(t.TempDir(), "anthropic")
	if err := os.WriteFile(keyFile, []byte("  file-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	log := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
	dir, err := MaterializeProviderKeys([]ProviderKey{{Env: "ANTHROPIC_API_KEY", File: keyFile}, {Env: "AGENT_ENV", Secret: "AGENT_KEY"}}, stateDir, environ, paneuser.Modes{}, log)
	if err != nil {
		t.Fatalf("MaterializeProviderKeys: %v", err)
	}
	for name, want := range map[string]string{"ANTHROPIC_API_KEY": "file-value", "AGENT_ENV": "agent-value"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", path, info.Mode().Perm())
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s holds the wrong bytes", name)
		}
	}
	if calls := readStub(t, stubDir, "calls"); calls != "--reason=legion-daemon-provider-key AGENT_KEY -- printenv AGENT_KEY" {
		t.Errorf("agent-secrets was run as:\n%s\nwant only the broker secret's one read", calls)
	}
}

func TestMaterializeProviderKeysHandsThePaneTheAirlockProxyAsAFile(t *testing.T) {
	const grant = "airlock-grant-7d1e"
	airlock := "http://agent-secrets:" + grant + "@127.0.0.1:47123"
	environ := []string{"HTTPS_PROXY=" + airlock, "https_proxy=" + airlock, "HTTP_PROXY=http://someone:other@proxy.example:3128",
		"ALL_PROXY=" + airlock, "PATH=/usr/bin"}
	stateDir := filepath.Join(t.TempDir(), "state")
	log := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
	dir, err := MaterializeProviderKeys(nil, stateDir, environ, paneuser.Modes{}, log)
	if err != nil || dir != ProviderEnvDir(stateDir) {
		t.Fatalf("MaterializeProviderKeys with the airlock proxy and no key = %q, %v; want %s", dir, err, ProviderEnvDir(stateDir))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
		path := filepath.Join(dir, entry.Name())
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, want a 0600 file", path, err)
		}
		if got, _ := os.ReadFile(path); string(got) != airlock {
			t.Errorf("%s does not hold the airlock proxy's URL", path)
		}
	}
	if want := []string{"HTTPS_PROXY", "https_proxy"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("the provider-env directory holds %q, want %q", names, want)
	}

	keyFile := filepath.Join(t.TempDir(), "proxy")
	if err := os.WriteFile(keyFile, []byte("http://proxy.example:3128\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = MaterializeProviderKeys([]ProviderKey{{Env: "HTTPS_PROXY", File: keyFile}}, stateDir, environ, paneuser.Modes{}, log)
	if err == nil || !strings.Contains(err.Error(), "provider_keys.HTTPS_PROXY") || strings.Contains(err.Error(), grant) {
		t.Fatalf("MaterializeProviderKeys with a provider key HTTPS_PROXY beside the airlock proxy = %v, want it refused naming the entry and not the grant", err)
	}

	none, err := MaterializeProviderKeys(nil, stateDir, []string{"PATH=/usr/bin"}, paneuser.Modes{}, log)
	if err != nil || none != "" {
		t.Fatalf("MaterializeProviderKeys with neither = %q, %v; want none", none, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the provider-env directory is still there (stat: %v)", err)
	}
}

func TestMaterializeProviderKeysRefusesAFileKeyItCannotUse(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("file-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct{ name, file, want string }{
		{"a missing file", missing, "provider_keys.ANTHROPIC_API_KEY names a file that could not be read: it does not exist"},
		{"an empty file", empty, "provider_keys.ANTHROPIC_API_KEY names " + empty + ", which is empty"},
		{"a file others can read", shared, "provider_keys.ANTHROPIC_API_KEY " + shared + " is readable by its group or others (mode 0644); chmod 0600 it"},
		{"a directory", dir, "provider_keys.ANTHROPIC_API_KEY names " + dir + ", which is not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environ, _ := agentSecretsStub(t)
			stateDir := filepath.Join(t.TempDir(), "state")
			log := slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
			_, err := MaterializeProviderKeys([]ProviderKey{{Env: "AGENT_ENV", Secret: "AGENT_KEY"}, {Env: "ANTHROPIC_API_KEY", File: tc.file}}, stateDir, environ, paneuser.Modes{}, log)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(stateDir, "secrets", "provider-env", "AGENT_ENV")); !os.IsNotExist(statErr) {
				t.Errorf("a refused boot still wrote AGENT_ENV (stat: %v)", statErr)
			}
		})
	}
}

func TestMaterializeProviderKeysNamesATokenShapedVariableByItsEntry(t *testing.T) {
	const pasted, pasted32 = "AKIA" + "MADEUP0123456789", "AKIA" + "QWERTYUIOPASDFGH"
	const ordinary = "OPENAI_API_KEY"
	for _, tc := range []struct {
		name        string
		entry       func(t *testing.T, env string, environ []string, providerDir string) ProviderKey
		want, holds string
	}{
		{"the broker refuses", secretEntry("MISSING_KEY"), "{entry}: " + shownRead + " failed (exit 1): agent-secrets: no secret named '[the key name]'", ""},
		{"the value is empty", secretEntry("EMPTY_KEY"), "{entry}: " + shownRead + " printed no value", ""},
		{"no agent-secrets command", func(t *testing.T, env string, environ []string, _ string) ProviderKey {
			environ[0] = "PATH=" + t.TempDir()
			return ProviderKey{Env: env, Secret: "AGENT_KEY"}
		}, "{entry}: the agent-secrets command is not on PATH, so the broker secret it names cannot be read", ""},
		{"an agent-secrets command that cannot start", func(t *testing.T, env string, environ []string, _ string) ProviderKey {
			bin := t.TempDir()
			if err := testexec.WriteFile(filepath.Join(bin, "agent-secrets"), []byte("#!/no/such/interpreter\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			environ[0] = "PATH=" + bin
			return ProviderKey{Env: env, Secret: "AGENT_KEY"}
		}, "{entry}: could not run " + shownRead + ": ", ""},
		{"a file key that cannot be read", func(t *testing.T, env string, _ []string, _ string) ProviderKey {
			return ProviderKey{Env: env, File: filepath.Join(t.TempDir(), "missing")}
		}, "{entry} names a file that could not be read: it does not exist", ""},
		{"its file cannot be written", func(t *testing.T, env string, _ []string, providerDir string) ProviderKey {
			if err := os.MkdirAll(filepath.Join(providerDir, env), 0o700); err != nil {
				t.Fatal(err)
			}
			return ProviderKey{Env: env, Secret: "AGENT_KEY"}
		}, "{entry}: write its file: rename ", "provider-env/{name}: "},
		{"a stale file cannot be removed", func(t *testing.T, env string, _ []string, providerDir string) ProviderKey {
			if os.Geteuid() == 0 {
				t.Skip("root removes a file from a directory it may not write")
			}
			locked := filepath.Join(providerDir, env, "locked")
			if err := os.MkdirAll(locked, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(locked, "value"), []byte("stale-value"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0o700) })
			return ProviderKey{Env: "AGENT_ENV", Secret: "AGENT_KEY"}
		}, "provider_keys: remove {name}, which no configured variable names: ", "provider-env/{name}/locked"},
	} {
		for _, run := range []struct{ label, env, entry, name string }{
			{"a token", pasted, "provider_keys entry 2", "[the variable name]"},
			{"a base32 token with no digit", pasted32, "provider_keys entry 2", "[the variable name]"},
			{"an ordinary name", ordinary, "provider_keys." + ordinary, ordinary},
		} {
			t.Run(tc.name+" as "+run.label, func(t *testing.T) {
				environ, _ := agentSecretsStub(t)
				keyFile := filepath.Join(t.TempDir(), "key")
				if err := os.WriteFile(keyFile, []byte("file-value\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				stateDir := filepath.Join(t.TempDir(), "state")
				providerDir := ProviderEnvDir(stateDir)
				second := tc.entry(t, run.env, environ, providerDir)
				var logged testlog.Buffer
				_, err := MaterializeProviderKeys([]ProviderKey{{Env: "FILE_ENV", File: keyFile}, second}, stateDir, environ, paneuser.Modes{}, slog.New(slog.NewTextHandler(&logged, nil)))

				shown := strings.NewReplacer("{entry}", run.entry, "{name}", run.name)
				want, holds := shown.Replace(tc.want), shown.Replace(tc.holds)
				printed := logged.String()
				if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), holds) {
					t.Fatalf("err = %v, want one that starts %q and holds %q", err, want, holds)
				}
				printed += err.Error()
				if run.env != ordinary && strings.Contains(strings.ToLower(printed), strings.ToLower(run.env)) {
					t.Errorf("the variable pasted from a token is printed:\n%s", printed)
				}
			})
		}
	}
}

func secretEntry(secret string) func(*testing.T, string, []string, string) ProviderKey {
	return func(_ *testing.T, env string, _ []string, _ string) ProviderKey {
		return ProviderKey{Env: env, Secret: secret}
	}
}
