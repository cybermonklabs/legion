package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The real git used by the daemon tests is the one fixtureenv guarded on PATH.
func TestDaemonGitUsesGuardedPath(t *testing.T) {
	t.Parallel()
	if os.Getenv("DAEMON_TEST_GIT_PATH_CHILD") == "1" {
		want, err := exec.LookPath("git")
		if err != nil || realGit != want {
			t.Fatalf("real git = %q; guarded PATH gives %q (%v)", realGit, want, err)
		}
		return
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestDaemonGitUsesGuardedPath$", "-test.count=1")
	child.Env = append(os.Environ(), "DAEMON_TEST_GIT_PATH_CHILD=1", "LEGION_TEST_PG_DSN=", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("check guarded git: %v\n%s", err, out)
	}
}
