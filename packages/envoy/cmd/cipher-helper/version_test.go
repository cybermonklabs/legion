package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
)

func TestVersionNamesTheStampedRelease(t *testing.T) {
	stamped := cmdtest.BuildCommand(t, cmdtest.Command{Name: "stamped", Flags: []string{
		"-ldflags", "-X github.com/cybermonklabs/legion/packages/envoy/internal/buildversion.tag=legion-envoy-v9.9.9",
	}})
	local := cmdtest.Build(t, "agent-secrets-helper")

	run := func(binary string) string {
		t.Helper()
		cmd := exec.Command(binary, "--version")
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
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
