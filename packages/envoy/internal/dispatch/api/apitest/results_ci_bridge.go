//go:build testhooks

package apitest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func ResultGitFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	checkout := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{
			"-c", "user.name=Dispatch fixture", "-c", "user.email=fixture@example.com",
			"-c", "commit.gpgsign=false",
		}, args...)...)
		cmd.Dir = checkout
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + checkout, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--object-format=sha1")
	return checkout, git
}
