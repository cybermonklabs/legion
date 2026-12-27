package main

import (
	"strings"
	"testing"
)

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
