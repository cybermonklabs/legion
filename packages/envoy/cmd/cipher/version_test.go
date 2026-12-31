package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/buildversion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
)

func buildStampedAgentSecrets(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets",
		Flags: []string{"-ldflags", "-X github.com/cybermonklabs/legion/packages/envoy/internal/buildversion.tag=legion-envoy-v9.9.9"}})
}

func TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel(t *testing.T) {
	t.Parallel()
	stamped := buildStampedAgentSecrets(t)
	if out, err := exec.Command(stamped, "--version").Output(); err != nil || string(out) != "agent-secrets legion-envoy-v9.9.9\n" {
		t.Fatalf("stamped --version: %q (%v); want agent-secrets legion-envoy-v9.9.9", out, err)
	}
	if out, err := exec.Command(buildAgentSecrets(t), "--version").Output(); err != nil || !strings.HasPrefix(string(out), "agent-secrets devel") {
		t.Fatalf("local --version: %q (%v); want agent-secrets devel…", out, err)
	}
}

func TestBrokerUserAgent(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct {
		build buildversion.Build
		want  string
	}{
		{buildversion.Build{Tag: "legion-envoy-v40.52.0", Commit: commit}, "legion-cipher/40.52.0"},
		{buildversion.Build{Commit: commit}, "legion-cipher/commit-" + commit},
		{buildversion.Build{Revision: commit}, "legion-cipher/commit-" + commit},
		{buildversion.Build{Revision: commit, Modified: true}, "legion-cipher/devel"},
		{buildversion.Build{}, "legion-cipher/devel"},
	} {
		if got := brokerUserAgentFor(row.build); got != row.want {
			t.Errorf("User-Agent for %+v = %q, want %q", row.build, got, row.want)
		}
	}
}
