package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const jjWorkspaceName = lockCloneIssue

const gitIndexLockRefusal = "Could not acquire lock for index file"

type jjClone struct {
	*lockClone
	run fixturegit.Runner
}

func newJJClone(t *testing.T) *jjClone {
	t.Helper()
	return newJJCloneUnder(t, t.TempDir())
}

func newJJCloneUnder(t *testing.T, root string) *jjClone {
	t.Helper()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("this row drives the real %s, which the worker image and CI both install: %v", tool, err)
		}
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	run := fixturegit.Isolated(t, home)
	remote, seed := filepath.Join(root, "remote"), filepath.Join(root, "seed")
	located, err := workspace.Location(root, ghrepo.MustParse(lockCloneOwner+"/"+lockCloneRepo), jjWorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	clone, ws := located.Clone, located.Dir
	for _, dir := range []string{filepath.Dir(clone), filepath.Dir(ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run.Run(root, fixturegit.InitBare(remote, "main")...)
	run.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Run(seed, "git", "add", "base.txt")
	run.Run(seed, "git", "commit", "--quiet", "-m", "base")
	run.Run(seed, "git", "push", "--quiet", remote, "main")
	run.Run(root, "git", "clone", "--quiet", "--no-checkout", remote, clone)
	run.Run(clone, fixturegit.JJInit(clone, true)...)
	run.Run(clone, "jj", "sparse", "set", "--clear", "--color=never", "-R", clone)
	run.Run(clone, "jj", "abandon", "@", "--color=never", "-R", clone)
	run.Run(clone, "jj", "workspace", "add", ws, "--name", jjWorkspaceName, "--revision", "main", "--sparse-patterns", "empty", "-R", clone)
	run.Run(ws, "jj", "sparse", "reset")
	admin := filepath.Join(clone, ".git", "worktrees")
	entries, err := os.ReadDir(admin)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the clone's git worktree entries after one `jj workspace add` = %v (%v), want exactly the workspace's own", entries, err)
	}
	return &jjClone{
		lockClone: &lockClone{
			t: t, root: root, dir: ws, clone: clone,
			gitDir:   filepath.Join(clone, ".git"),
			worktree: filepath.Join(admin, entries[0].Name()),
			repo:     filepath.Join(clone, ".jj", "repo"),
		},
		run: run,
	}
}

func (c *jjClone) blocked(when string) string {
	c.t.Helper()
	out, err := c.run.Try(c.dir, "jj", "status", "--color=never")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, gitIndexLockRefusal) {
		c.t.Fatalf("jj status %s: %v\n%s\nwant exit 1 holding %q", when, err, out, gitIndexLockRefusal)
	}
	return out
}

func (c *jjClone) worked(when string) string {
	c.t.Helper()
	out, err := c.run.Try(c.dir, "jj", "status", "--color=never")
	if err != nil {
		c.t.Fatalf("jj status %s: %v\n%s\nwant it to work", when, err, out)
	}
	return out
}

func holdsOpen(t *testing.T, lock string) int {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatalf("this row holds the lock open in a live process: %v", err)
	}
	file, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	holder := exec.Command(sleep, "600")
	holder.ExtraFiles = []*os.File{file}
	if err := holder.Start(); err != nil {
		t.Fatalf("start the process that holds %s open: %v", lock, err)
	}
	t.Cleanup(func() {
		if err := holder.Process.Kill(); err != nil {
			t.Error(err)
		}
		_ = holder.Wait()
	})
	return holder.Process.Pid
}

// A stale index.lock in the issue workspace's own git worktree entry is what wedges a pod's
// clone: jj takes that lock to write the workspace's git index whenever it has something to
// snapshot, and a lock left behind by a killed writer makes every later jj of that workspace fail
// after a second of retries. Nothing but this sweep removes such a lock while the pod runs — the
// pod's `workspace-init provision` ran before any container started — so a clock pass is the whole
// of the issue's recovery, and this row reads it the way a role does: jj refuses the workspace,
// one pass runs, jj works again.
//
// jj is read before the lock's own removal is, which is this row's point: a pass that removed
// nothing fails here on jj's real refusal rather than on a missing file.
func TestAStaleIndexLockBlocksJJUntilTheSweepRemovesIt(t *testing.T) {
	t.Parallel()
	c := newJJClone(t)
	c.write(filepath.Join(c.dir, "work.txt"), "a role's unsnapshotted work\n")
	lock := c.worktreeLock("index.lock", "", time.Hour)
	t.Logf("jj status with the stale lock:\n%s", c.blocked("with the stale lock in the workspace's worktree entry"))

	log := &lockedBuffer{}
	c.sweep(log, procRoot(t, os.Getpid())).pass(context.Background(), false)

	t.Logf("jj status after the sweep's clock pass:\n%s", c.worked("after the sweep's clock pass"))
	requireRemoved(t, log, lock)
}

// The control of the row above: the same workspace, the same stale lock, and a live process
// holding that lock open. One clock pass removes nothing, the file is where it was, and jj stays
// refused — which is what makes the removal above the sweep's own decision rather than this test
// deleting a file. A lock some process still holds must never be removed, whatever its age: two
// writers would then replace one file, and the loser's write would be the one the clone kept.
func TestAHeldIndexLockStaysAndJJStaysBlocked(t *testing.T) {
	t.Parallel()
	c := newJJClone(t)
	c.write(filepath.Join(c.dir, "work.txt"), "a role's unsnapshotted work\n")
	lock := c.worktreeLock("index.lock", "", time.Hour)
	holder := holdsOpen(t, lock)
	t.Logf("jj status with the held lock:\n%s", c.blocked("with the held lock in the workspace's worktree entry"))

	log := &lockedBuffer{}
	c.sweep(log, procRoot(t, holder)).pass(context.Background(), false)

	requireKept(t, log, lock, "a process of the container holds it open")
	t.Logf("jj status after the sweep's clock pass:\n%s", c.blocked("after the sweep's clock pass"))
}
