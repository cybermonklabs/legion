package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// The Codex start sets LEGION_CODEX_SHELL_GATEWAY_PATH on every worker, empty where the credential
// command reads no file, as an actor's does. The bridge protects the worker shell whenever the
// variable is set, empty too: the shell is denied the private directory and the boot token. Only a
// start that sets no such variable, which is no Legion start, runs the shell unprotected.
func TestTheCodexBridgeProtectsTheShellOfAWorkerWithNoGatewayFile(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, private := filepath.Join(dir, "home"), filepath.Join(dir, "private")
	for _, made := range []string{home, private} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"gpt-5.5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	boot := filepath.Join(private, "boot-token")
	if err := os.WriteFile(boot, []byte("boot"), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := []string{"/opt/codex/bin/codex", "app-server"}
	env := []string{runtime.CodexHomeVariable + "=" + home, "LEGION_BOOT_TOKEN_FILE=" + boot}

	cfg, err := codexBridgeConfig(argv, append(env, runtime.CodexShellGatewayVariable+"="), io.Discard)
	if err != nil {
		t.Fatalf("codexBridgeConfig = %v", err)
	}
	if cfg.ShellArgs == nil {
		t.Fatalf("with %s= set and empty the bridge leaves the worker shell unprotected", runtime.CodexShellGatewayVariable)
	}
	args, err := cfg.ShellArgs(private)
	if err != nil {
		t.Fatalf("the shell's protection with no gateway file = %v", err)
	}
	for _, denied := range []string{private, boot} {
		quoted, _ := json.Marshal(denied)
		if len(args) < 2 || !strings.Contains(args[1], string(quoted)+` = "deny"`) {
			t.Errorf("the shell's protection %q does not deny %s", args, denied)
		}
	}

	cfg, err = codexBridgeConfig(argv, env, io.Discard)
	if err != nil {
		t.Fatalf("codexBridgeConfig with no %s = %v", runtime.CodexShellGatewayVariable, err)
	}
	if cfg.ShellArgs != nil {
		t.Errorf("with no %s the bridge protects a shell no Legion start named", runtime.CodexShellGatewayVariable)
	}
}
