// packages/envoy/cmd/cipher-helper/version_test.go

package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
)

// TestVersionNamesTheStampedRelease: the sitting runbook checks a helper restart with
// `agent-secrets-helper --version`, so a build stamped as the release_build job stamps it prints
// exactly the tag, and does so without any of the configuration `serve` needs (it answers before
// loadConfig). Any other build says devel rather than naming a release it is not. That other build
// is the plain agent-secrets-helper one, which main_test.go's tests build too on Linux and cmdtest
// hands every test of this process as one binary. main prints a fixed name, so a binary's name
// never reaches the output, and in a run of the whole package on Linux the stamped build is the
// only one this test adds.
func TestVersionNamesTheStampedRelease(t *testing.T) {
	stamped := cmdtest.BuildCommand(t, cmdtest.Command{Name: "stamped", Flags: []string{
		"-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.tag=legion-envoy-v9.9.9",
	}})
	local := cmdtest.Build(t, "agent-secrets-helper")

	run := func(binary string) string {
		t.Helper()
		cmd := exec.Command(binary, "--version")
		cmd.Env = []string{"PATH=/usr/bin:/bin"} // no HOME, XDG_RUNTIME_DIR or AGENT_SECRETS_URL
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s --version: %v", binary, err)
		}
		return string(out)
	}
	if got := run(stamped); got != "agent-secrets-helper legion-envoy-v9.9.9\n" {
		t.Fatalf("stamped --version: %q", got)
	}
	if got := run(local); !strings.HasPrefix(got, "agent-secrets-helper devel") {
		t.Fatalf("local --version: %q, want agent-secrets-helper devel…", got)
	}
}
