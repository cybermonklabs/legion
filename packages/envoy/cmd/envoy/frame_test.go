package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestFrameVersionAndRefusal(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	out, err := frameCall(t, bin, "--version")
	if err != nil || out != "envoy devel\n" {
		t.Fatalf("version = %q, %v", out, err)
	}
	out, err = frameCall(t, bin, "send", "--source", "human", "team.example", "message")
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || out != "" {
		t.Fatalf("old send stdout = %q, error = %v", out, err)
	}
	// --source with a value other than envoy has no row: it is refused as an unknown flag and
	// names no new form (spec v58 line 1834).
	stderr := string(err.(*exec.ExitError).Stderr)
	if !strings.Contains(stderr, "Remove --source") || strings.Contains(stderr, "envoy session send") {
		t.Errorf("old send --source human: stderr %q; want the refusal of --source and no new form", stderr)
	}
}

func frameCall(t *testing.T, bin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir, cmd.Env = t.TempDir(), []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	return string(out), err
}
