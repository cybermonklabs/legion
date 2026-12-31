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
	for _, want := range []string{"envoy session send SESSION --message-file -", "envoy topic publish TOPIC --message-file -", "source agent"} {
		if !strings.Contains(string(err.(*exec.ExitError).Stderr), want) {
			t.Errorf("old send stderr lacks %q: %s", want, err.(*exec.ExitError).Stderr)
		}
	}
}

func frameCall(t *testing.T, bin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Dir, cmd.Env = t.TempDir(), []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	return string(out), err
}
