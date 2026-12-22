// packages/envoy/cmd/cipher/version_test.go

package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func buildStampedAgentSecrets(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets",
		Flags: []string{"-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.tag=legion-envoy-v9.9.9"}})
}

// TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel: the release_build job stamps its tag into
// the binary (release-envoy-listener.yaml), and the sitting runbook checks a restart with
// `--version`, so a stamped build prints exactly the tag. Any other build says devel rather than
// naming a release it is not.
func TestVersionNamesTheStampedReleaseAndOtherwiseSaysDevel(t *testing.T) {
	t.Parallel()
	// The stamp is a flag the package's shared build (buildAgentSecrets) is made without, so the
	// stamped binary is a build of its own.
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
