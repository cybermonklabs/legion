package shim_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/shim"
)

func TestParseAddressAcceptsTheListenersTwoFamiliesOnly(t *testing.T) {
	for _, tc := range []struct {
		value, network, address string
	}{
		{"unix:///run/legion/worker-stream.sock", "unix", "/run/legion/worker-stream.sock"},
		{"unix:///run/s.sock?x=1", "unix", "/run/s.sock?x=1"},
		{"unix:///tmp/tmp-q?x/state/worker-stream.sock", "unix", "/tmp/tmp-q?x/state/worker-stream.sock"},
		{"unix:///tmp/a#b/worker-stream.sock", "unix", "/tmp/a#b/worker-stream.sock"},
		{"unix:///tmp/100%25 done/worker-stream.sock", "unix", "/tmp/100%25 done/worker-stream.sock"},
		{"tcp://legion-daemon.legion.svc:13371", "tcp", "legion-daemon.legion.svc:13371"},
		{"tcp://127.0.0.1:1/", "tcp", "127.0.0.1:1"},
		{"tcp://[::1]:65535", "tcp", "[::1]:65535"},
	} {
		network, address, err := shim.ParseAddress(tc.value)
		if err != nil || network != tc.network || address != tc.address {
			t.Errorf("ParseAddress(%q) = %q, %q, %v; want %q, %q", tc.value, network, address, err, tc.network, tc.address)
		}
	}
	for _, value := range []string{
		"",
		"/run/legion/worker-stream.sock",
		"unix://run/legion/worker-stream.sock", // not an absolute path
		"unix:/run/legion/worker-stream.sock",
		"unix:///",
		"unix:///run/legion/",
		"unix://",
		"tcp://127.0.0.1",
		"tcp://127.0.0.1:",
		"tcp://127.0.0.1:0",
		"tcp://127.0.0.1:65536",
		"tcp://:13371",
		"tcp://127.0.0.1:13371/path",
		"tcp://127.0.0.1:13371?x=1",
		"tcp://127.0.0.1:13371?",
		"tcp://user@127.0.0.1:13371",
		"tcp://127.0.0.1:13371#frag",
		"http://127.0.0.1:13371",
	} {
		_, _, err := shim.ParseAddress(value)
		if err == nil {
			t.Errorf("ParseAddress(%q) accepted a malformed address", value)
			continue
		}
		if !strings.Contains(err.Error(), "--connect") || !strings.Contains(err.Error(), value) {
			t.Errorf("ParseAddress(%q) = %v; the refusal must name --connect and the value", value, err)
		}
	}
}

func TestReadBootTokenRefusesAnUnreadableOrBlankFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "token")
	if err := os.WriteFile(good, []byte("  the-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if token, err := shim.ReadBootToken(good); err != nil || token != "the-token" {
		t.Fatalf("ReadBootToken = %q, %v; want the trimmed token", token, err)
	}

	blank := filepath.Join(dir, "blank")
	if err := os.WriteFile(blank, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for path, want := range map[string]string{blank: "is blank", missing: "is unreadable"} {
		_, err := shim.ReadBootToken(path)
		if err == nil || !strings.Contains(err.Error(), "--boot-token-file "+path+" "+want) {
			t.Errorf("ReadBootToken(%s) = %v; want a refusal naming the flag, the path, and %q", path, err, want)
		}
	}
}

// Under a pane user the daemon writes the pane's boot token 0640, owned by itself and readable
// by the group the pane user is in (paneuser.Modes.File); the shim, which runs as that user,
// reads it as it reads an owner-only one, since it holds no file to a mode.
func TestReadBootTokenReadsAGroupReadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legion-omp-legion-42-tester")
	if err := os.WriteFile(path, []byte("  the-token\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// The process umask clears bits of the mode os.WriteFile is given, as it does for every
	// writer, so the mode the daemon applies is applied here too.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if token, err := shim.ReadBootToken(path); err != nil || token != "the-token" {
		t.Fatalf("ReadBootToken of a 0640 file = %q, %v; want the trimmed token", token, err)
	}
}

// --provider-env-dir exactly as shipped (worker-shim.ts:578-620): every regular file becomes
// NAME=trimmed contents for the child, a NAME whose NAME_FILE pointer the shim's environment
// already carries is left to its file's reader, and a NAME that is already a variable of the
// shim's own environment — an empty value included — is refused naming the key and its file.
func TestReadProviderEnvExportsFilesSkipsFilePointersAndRefusesShadows(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ANTHROPIC_API_KEY", "sk-provider\n")
	write("DISPATCH_TOKEN", "read-through-its-file")
	// A Kubernetes Secret mount: KEY -> ..data/KEY, and ..data -> a timestamped directory.
	data := filepath.Join(dir, "..2026_09_22")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "OPENAI_API_KEY"), []byte(" sk-mounted "), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..2026_09_22", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "OPENAI_API_KEY"), filepath.Join(dir, "OPENAI_API_KEY")); err != nil {
		t.Fatal(err)
	}

	shimEnv := map[string]string{"DISPATCH_TOKEN_FILE": "/var/run/secrets/DISPATCH_TOKEN", "PATH": "/usr/bin"}
	lookup := func(name string) (string, bool) { v, ok := shimEnv[name]; return v, ok }
	env, err := shim.ReadProviderEnv(dir, lookup)
	if err != nil {
		t.Fatalf("ReadProviderEnv: %v", err)
	}
	if want := []string{"ANTHROPIC_API_KEY=sk-provider", "OPENAI_API_KEY=sk-mounted"}; !reflect.DeepEqual(env, want) {
		t.Fatalf("ReadProviderEnv = %q, want %q", env, want)
	}

	shimEnv["ANTHROPIC_API_KEY"] = ""
	_, err = shim.ReadProviderEnv(dir, lookup)
	if err == nil || !strings.Contains(err.Error(), "--provider-env-dir key ANTHROPIC_API_KEY ("+filepath.Join(dir, "ANTHROPIC_API_KEY")+")") {
		t.Fatalf("ReadProviderEnv = %v; want a refusal naming the key and its file", err)
	}
	if strings.Contains(err.Error(), "sk-provider") {
		t.Fatalf("the refusal leaks the secret: %v", err)
	}

	missing := filepath.Join(dir, "nowhere")
	if _, err := shim.ReadProviderEnv(missing, lookup); err == nil ||
		!strings.Contains(err.Error(), "--provider-env-dir "+missing+" is unreadable") {
		t.Fatalf("ReadProviderEnv(missing) = %v; want a refusal naming the flag and the directory", err)
	}
}

// Under DISPATCH_TOKEN_BROKER=1 a role's Dispatch credential is the token its client trades its
// pod's identity for, and its launch carries no DISPATCH_TOKEN_FILE pointer, so a providers-Secret
// key DISPATCH_TOKEN or DISPATCH_TOKEN_FILE would land in Oh My Pi's environment as a shared
// credential: the start is refused, naming the key and its file, and leaking neither value.
// Without DISPATCH_TOKEN_BROKER, DISPATCH_TOKEN is skipped as before where its pointer is set.
func TestAProvidersDispatchTokenIsRefusedUnderTheBroker(t *testing.T) {
	for _, key := range []string{"DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE"} {
		t.Run(key, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{"ANTHROPIC_API_KEY": "sk-provider-not-a-secret", key: "shared-dispatch-bearer"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			brokered := map[string]string{"DISPATCH_TOKEN_BROKER": "1", "PATH": "/usr/bin"}
			_, err := shim.ReadProviderEnv(dir, func(name string) (string, bool) { v, ok := brokered[name]; return v, ok })
			if err == nil || !strings.Contains(err.Error(), "--provider-env-dir key "+key+" ("+filepath.Join(dir, key)+")") {
				t.Fatalf("ReadProviderEnv under DISPATCH_TOKEN_BROKER=1 = %v; want a refusal naming the key and its file", err)
			}
			if strings.Contains(err.Error(), "shared-dispatch-bearer") {
				t.Fatalf("the refusal leaks the token: %v", err)
			}
		})
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "DISPATCH_TOKEN"), []byte("read-through-its-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointed := map[string]string{"DISPATCH_TOKEN_FILE": "/var/run/legion/launcher-private/generations/1/DISPATCH_TOKEN"}
	env, err := shim.ReadProviderEnv(dir, func(name string) (string, bool) { v, ok := pointed[name]; return v, ok })
	if err != nil || len(env) != 0 {
		t.Fatalf("ReadProviderEnv without DISPATCH_TOKEN_BROKER = %q, %v; want DISPATCH_TOKEN skipped for its pointer, as before", env, err)
	}
}

func TestReadAgentSecretsFlagsAreAllOrNone(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("a.b.c"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "agent-secrets")
	if err := execfile.Write(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{"agent-secrets-key-dir": true, "pod-token-file": true, "agent-secrets-bin": true}
	got, err := shim.ReadAgentSecretsFlags(all, dir, token, bin)
	if err != nil || got == nil || got.KeyDir != dir || got.TokenFile != token || got.Binary != bin {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := shim.ReadAgentSecretsFlags(map[string]bool{}, "", "", ""); err != nil || got != nil {
		t.Fatalf("none set: %+v, %v; want nil, nil", got, err)
	}
	for name, set := range map[string]map[string]bool{
		"key dir alone": {"agent-secrets-key-dir": true},
		"token alone":   {"pod-token-file": true},
		"two of three":  {"agent-secrets-key-dir": true, "pod-token-file": true},
	} {
		if _, err := shim.ReadAgentSecretsFlags(set, dir, token, bin); err == nil || !strings.Contains(err.Error(), "together") {
			t.Fatalf("%s: err %v, want the all-or-none refusal", name, err)
		}
	}
	if _, err := shim.ReadAgentSecretsFlags(all, filepath.Join(dir, "missing"), token, bin); err == nil || !strings.Contains(err.Error(), "--agent-secrets-key-dir") {
		t.Fatalf("missing key dir: %v", err)
	}
	if _, err := shim.ReadAgentSecretsFlags(all, dir, filepath.Join(dir, "no-token"), bin); err == nil || !strings.Contains(err.Error(), "--pod-token-file") {
		t.Fatalf("missing token: %v", err)
	}
	if _, err := shim.ReadAgentSecretsFlags(all, dir, token, filepath.Join(dir, "no-bin")); err == nil || !strings.Contains(err.Error(), "--agent-secrets-bin") {
		t.Fatalf("missing binary: %v", err)
	}
}
