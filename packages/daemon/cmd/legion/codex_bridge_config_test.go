package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheCodexBridgeProtectsARolesShellWithAndWithoutATokenFile(t *testing.T) {
	for name, tokenFile := range map[string]string{"a token file": filepath.Join(t.TempDir(), "gateway"), "no token file": ""} {
		t.Run(name, func(t *testing.T) {
			home, private := t.TempDir(), t.TempDir()
			configFile, boot := filepath.Join(home, "config.toml"), filepath.Join(t.TempDir(), "boot")
			hidden := []string{private, boot}
			if tokenFile != "" {
				hidden = append(hidden, tokenFile)
			}
			for _, path := range append([]string{configFile}, hidden[1:]...) {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := codexBridgeConfig([]string{"/opt/codex/bin/codex", "app-server"}, []string{
				"LEGION_ROLE=implementer", "LEGION_CODEX_MARKETPLACE=/opt/legion/marketplace",
				"LEGION_CODEX_ROLE_ENTRY=/opt/legion/claude-envoy/legion/codex-role-server.js", "LEGION_CODEX_BUN=/usr/local/bin/bun",
				"CODEX_HOME=" + home, "LEGION_BOOT_TOKEN_FILE=" + boot, "LEGION_CODEX_SHELL_GATEWAY_PATH=" + tokenFile,
			})
			if err != nil || cfg.ShellArgs == nil {
				t.Fatalf("codexBridgeConfig = %v with shell policy %t, want the policy of every role's launch", err, cfg.ShellArgs != nil)
			}
			if _, err := cfg.ShellArgs(private); err != nil {
				t.Fatal(err)
			}
			config, err := os.ReadFile(configFile)
			if err != nil {
				t.Fatal(err)
			}
			_, shell, found := strings.Cut(string(config), "[permissions.legion_shell]\n")
			shell, _, _ = strings.Cut(shell, "\n[")
			if !found {
				t.Fatalf("the launch stored no legion_shell profile, which its config.toml names as the default: %s", config)
			}
			for _, path := range hidden {
				if !strings.Contains(shell, fmt.Sprintf(`%q = "deny"`, path)) {
					t.Errorf("the worker's shell is not denied %s: %s", path, shell)
				}
			}
		})
	}
}

func TestTheCodexBridgeTakesTheRoleItsLaunchNames(t *testing.T) {
	argv := []string{"/opt/codex/bin/codex", "app-server"}
	env := func(role string, pairs ...string) []string {
		return append([]string{"LEGION_ROLE=" + role, "LEGION_CODEX_MARKETPLACE=/opt/legion/marketplace",
			"LEGION_CODEX_ROLE_ENTRY=/opt/legion/claude-envoy/legion/codex-role-server.js",
			"LEGION_CODEX_BUN=/usr/local/bin/bun"}, pairs...)
	}
	for _, role := range []string{"implementer", "architect", "controller", "prober"} {
		cfg, err := codexBridgeConfig(argv, env(role))
		if err != nil || cfg.Register == nil || cfg.Lifecycle == nil {
			t.Errorf("codexBridgeConfig for the %s = %v; want the role's own registration and lifecycle", role, err)
		}
	}
	_, err := codexBridgeConfig(argv, env("architect", "LEGION_CODEX_MARKETPLACE="))
	if err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_MARKETPLACE") {
		t.Fatalf("codexBridgeConfig with no marketplace = %v, want it named", err)
	}
}
