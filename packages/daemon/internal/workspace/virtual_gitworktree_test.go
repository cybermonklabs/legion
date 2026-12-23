package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestVirtualWorkspaceBackendMustNameItsOwnClone(t *testing.T) {
	t.Parallel()
	ws, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(ws.Clone, ".jj", "repo", "store")
	for _, dir := range []string{store, filepath.Join(ws.Clone, ".git"), filepath.Join(ws.Dir, ".jj")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, ".jj", "repo"), []byte(filepath.Join(ws.Clone, ".jj", "repo")), 0o644); err != nil {
		t.Fatal(err)
	}
	pointer := filepath.Join(store, "git_target")
	if err := os.WriteFile(pointer, []byte("../../../.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyVirtualGitBackend(ws); err != nil {
		t.Fatalf("own backend rejected: %v", err)
	}
	other := t.TempDir()
	if err := os.WriteFile(pointer, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyVirtualGitBackend(ws); err == nil {
		t.Fatal("accepted another directory as the shared clone's backend")
	}
}

func TestVirtualWorkspaceOf(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_VIRTUAL_SWEEP") == "1" {
		clone := "/legion/repos/github.com/acme/widgets"
		virtual := "/vws/workspaces/acme/widgets/widgets-42"
		checkout := "/legion/workspaces/acme/widgets/widgets-42"
		entry := filepath.Join(clone, ".git", "worktrees", "widgets-42")
		for _, dir := range []string{entry, filepath.Join(clone, ".jj", "repo", "store"), filepath.Join(virtual, ".jj"), filepath.Join(checkout, ".jj")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for path, value := range map[string]string{
			filepath.Join(clone, ".jj", "repo", "store", "git_target"): "../../../.git",
			filepath.Join(virtual, ".jj", "repo"):                      filepath.Join(clone, ".jj", "repo"),
			filepath.Join(checkout, ".jj", "repo"):                     filepath.Join(clone, ".jj", "repo"),
			filepath.Join(entry, "gitdir"):                             filepath.Join(checkout, ".git") + "\n",
			filepath.Join(checkout, ".git"):                            "gitdir: " + entry + "\n",
		} {
			if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := WorkspaceOf(checkout); err != nil {
			t.Fatalf("checkout control: %v", err)
		}
		got, err := WorkspaceOf(virtual)
		if err != nil || got.Clone != clone {
			t.Fatalf("virtual WorkspaceOf = %+v, %v; want clone %s", got, err, clone)
		}
		if err := os.WriteFile(filepath.Join(virtual, ".jj", "repo"), []byte("/legion/unrelated"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := WorkspaceOf(virtual); err == nil {
			t.Fatal("accepted a virtual workspace pointing to another repository")
		}
		if err := os.WriteFile(filepath.Join(virtual, ".jj", "repo"), []byte(filepath.Join(clone, ".jj", "repo")), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(clone, ".jj", "repo", "store", "git_target"), []byte("/legion"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := WorkspaceOf(virtual); err == nil {
			t.Fatal("accepted a virtual workspace whose git backend names another directory")
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := os.Getenv("TEST_SRCDIR")
	relative := filepath.FromSlash(os.Getenv("LEGION_TEST_BWRAP"))
	if root == "" || !filepath.IsLocal(relative) {
		t.Fatal("Bubblewrap must be declared under TEST_SRCDIR by LEGION_TEST_BWRAP")
	}
	cmd := exec.Command(filepath.Join(root, relative), "--unshare-user", "--tmpfs", "/", "--ro-bind", "/usr", "/usr",
		"--ro-bind", "/lib", "/lib", "--ro-bind", "/lib64", "/lib64", "--symlink", "usr/bin", "/bin",
		"--proc", "/proc", "--dev", "/dev", "--dir", "/vws", "--dir", "/legion", "--dir", "/tmp",
		"--ro-bind", self, "/test", "--setenv", "LEGION_TEST_VIRTUAL_SWEEP", "1",
		"--setenv", "TMPDIR", "/tmp", "--setenv", "HOME", "/tmp", "--setenv", "PATH", "/usr/bin", "--chdir", "/",
		"--unsetenv", "TEST_TOTAL_SHARDS", "--unsetenv", "TEST_SHARD_INDEX", "--unsetenv", "TEST_SHARD_STATUS_FILE",
		"/test", "-test.run=^TestVirtualWorkspaceOf$")
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated virtual workspace probe: %v\n%s", err, out)
	}
}
