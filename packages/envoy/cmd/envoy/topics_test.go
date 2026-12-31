package main

import (
	"strings"
	"testing"
)

func TestHelpTopicsNameWhatTheProgramReads(t *testing.T) {
	environment := callWith(migration, "help", "environment")
	if environment.exit != 0 || environment.stderr != "" {
		t.Fatalf("help environment: exit %d, stderr %q", environment.exit, environment.stderr)
	}
	for _, name := range []string{
		"ENVOY_CONFIG_FILE", "ENVOY_URL", "ENVOY_TOKEN_FILE", "ENVOY_TOKEN", "ENVOY_MACHINE_ID",
		"ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_SESSION_ID",
		"OMP_SESSION_ID", "AGENT_SESSION_OMP_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID",
		"OMPCODE", "CLAUDECODE", "AGENT_SECRETS_SESSION", "AGENT_SECRETS_URL", "SLACK_POST_SECRET_NAME",
		"HOME", "XDG_CONFIG_HOME", "NO_COLOR",
	} {
		if !strings.Contains(environment.stdout, name) {
			t.Errorf("help environment does not name %s", name)
		}
	}
	output := callWith(migration, "help", "output")
	for _, want := range []string{"--json", "--fields", "--all", "stdout", "stderr", "bare array"} {
		if !strings.Contains(output.stdout, want) {
			t.Errorf("help output does not name %q", want)
		}
	}
	exits := callWith(migration, "help", "exit-codes")
	for _, want := range []string{"envoy session send\n", "envoy topic follow\n", "envoy role claim\n", "  75  "} {
		if !strings.Contains(exits.stdout, want) {
			t.Errorf("help exit-codes does not hold %q", want)
		}
	}
	unknown := callWith(migration, "help", "nonesuch")
	if unknown.exit != 2 || unknown.stdout != "" || !strings.Contains(unknown.stderr, `"nonesuch"`) {
		t.Errorf("help nonesuch: exit %d, stdout %q, stderr %q", unknown.exit, unknown.stdout, unknown.stderr)
	}
}
