package shim_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shim"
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
		"unix://run/legion/worker-stream.sock",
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

// TestParseAddressTakesAWorkerStreamOverWSS holds the worker stream of an actor's role: the address
// the launcher's transport takes, wss://<host>:<port>/stream, and no other WSS address.
func TestParseAddressTakesAWorkerStreamOverWSS(t *testing.T) {
	for _, value := range []string{"wss://legion.legion.example:443/stream", "wss://127.0.0.1:13371/stream"} {
		network, address, err := shim.ParseAddress(value)
		if err != nil || network != "wss" || address != value {
			t.Errorf("ParseAddress(%q) = %q, %q, %v; want wss and the address as given", value, network, address, err)
		}
	}
	for _, value := range []string{
		"wss://legion.legion.example/stream",
		"wss://legion.legion.example:443/legion/v1/worker",
		"wss://legion.legion.example:443",
		"wss://legion.legion.example:0/stream",
		"wss://user@legion.legion.example:443/stream",
		"wss://legion.legion.example:443/stream?x=1",
		"wss://legion.legion.example:443/stream#frag",
		"ws://legion.legion.example:443/stream",
	} {
		_, _, err := shim.ParseAddress(value)
		if err == nil {
			t.Errorf("ParseAddress(%q) accepted an address the worker stream's transport refuses", value)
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

func TestReadBootTokenReadsAGroupReadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legion-omp-legion-42-tester")
	if err := os.WriteFile(path, []byte("  the-token\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if token, err := shim.ReadBootToken(path); err != nil || token != "the-token" {
		t.Fatalf("ReadBootToken of a 0640 file = %q, %v; want the trimmed token", token, err)
	}
}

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
