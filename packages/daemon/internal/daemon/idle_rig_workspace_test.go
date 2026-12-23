package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type idleRigWorkspaces struct {
	root      string
	remote    string
	repo      ghrepo.Repository
	home      string
	leakCheck string

	mu   sync.Mutex
	live map[string]idleRigWorkspace
}

type idleRigWorkspace struct {
	cluster, dir, clone string
}

func newIdleRigWorkspaces(t *testing.T, keys []string) *idleRigWorkspaces {
	t.Helper()
	repo, err := ghrepo.Parse("--repo", liveRepo)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is required for the rig's workspaces: %v", tool, err)
		}
	}
	root := t.TempDir()
	w := &idleRigWorkspaces{root: root, remote: filepath.Join(root, "remote.git"), repo: repo,
		home: filepath.Join(root, "home"), leakCheck: leakguardtest.Write(t, root, leakguardtest.Passes),
		live: map[string]idleRigWorkspace{}}
	for _, dir := range []string{w.home, filepath.Join(root, "disks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range append(fixtureenv.Home(w.home), "JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid") {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Runner{TB: t, Env: w.env()}
	git.Run(root, fixturegit.InitBare(w.remote, "main")...)
	git.Run(seed, fixturegit.InitWorkTree(seed, "main")...)
	writeIdleRigFile(t, filepath.Join(seed, "README.md"), "The project the rig's issues are on.\n")
	git.Run(seed, "git", "add", "-A")
	git.Run(seed, "git", "commit", "--quiet", "-m", "The project's main")
	git.Run(seed, "git", "remote", "add", "origin", w.remote)
	git.Run(seed, "git", "push", "--quiet", "origin", "main")
	for _, key := range keys {
		git.Run(seed, "git", "checkout", "--quiet", "-b", "legion/"+key, "main")
		writeIdleRigFile(t, filepath.Join(seed, idleRigBranchFile(key)), "The branch of "+key+".\n")
		git.Run(seed, "git", "add", "-A")
		git.Run(seed, "git", "commit", "--quiet", "-m", "The branch of "+key)
		git.Run(seed, "git", "push", "--quiet", "origin", "legion/"+key)
	}
	return w
}

func idleRigBranchFile(key string) string { return strings.ToLower(key) + ".txt" }

func (w *idleRigWorkspaces) env() []string {
	return append(fixtureenv.Isolated(w.home), "PATH="+os.Getenv("PATH"), "PUBLIC_LEAK_CHECK="+w.leakCheck)
}

func writeIdleRigFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (w *idleRigWorkspaces) provision(ctx context.Context, cluster, disk, pod, key string) error {
	if disk == "" {
		return fmt.Errorf("the pod %s has no disk", pod)
	}
	diskRoot := filepath.Join(w.root, "disks", disk)
	ws, err := workspace.Location(diskRoot, w.repo, key)
	if err != nil {
		return err
	}
	if err := w.readyDisk(ctx, diskRoot, ws); err != nil {
		return fmt.Errorf("provision %s's workspace on disk %s: %w", key, disk, err)
	}
	w.mu.Lock()
	w.live[pod] = idleRigWorkspace{cluster: cluster, dir: ws.Dir, clone: ws.Clone}
	w.mu.Unlock()
	return nil
}

func (w *idleRigWorkspaces) readyDisk(ctx context.Context, diskRoot string, ws workspace.Workspace) error {
	kept, err := idleRigPathExists(ws.Dir)
	if err != nil {
		return err
	}
	if kept {
		if err := w.run(ctx, ws.Dir, "jj", "workspace", "update-stale"); err != nil {
			return err
		}
		return w.run(ctx, ws.Dir, "jj", "git", "fetch")
	}
	if err := os.MkdirAll(filepath.Dir(ws.Dir), 0o755); err != nil {
		return err
	}
	cloned, err := idleRigPathExists(ws.Clone)
	if err != nil {
		return err
	}
	if cloned {
		err = w.run(ctx, ws.Clone, "jj", "git", "fetch")
	} else {
		err = w.run(ctx, diskRoot, "jj", "git", "clone", "--colocate", w.remote, ws.Clone)
	}
	if err != nil {
		return err
	}
	if err := w.run(ctx, ws.Clone, "jj", "bookmark", "track", ws.Bookmark, "--remote", "origin"); err != nil {
		return err
	}
	return w.run(ctx, ws.Clone, "jj", "workspace", "add", ws.Dir, "--name", filepath.Base(ws.Dir), "--revision", ws.Bookmark)
}

func idleRigPathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (w *idleRigWorkspaces) run(ctx context.Context, dir string, argv ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, w.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return nil
}

func (w *idleRigWorkspaces) podGone(cluster, pod string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if live, ok := w.live[pod]; ok && live.cluster == cluster {
		delete(w.live, pod)
	}
}

func (w *idleRigWorkspaces) running(pod string) (idleRigWorkspace, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	live, ok := w.live[pod]
	return live, ok
}

func (w *idleRigWorkspaces) dir(t *testing.T, pod string) string {
	t.Helper()
	live, ok := w.running(pod)
	if !ok {
		t.Fatalf("the pod %s runs no workspace", pod)
	}
	return live.dir
}

func (w *idleRigWorkspaces) jj(t *testing.T, pod string, args ...string) string {
	t.Helper()
	dir := w.dir(t, pod)
	return fixturegit.Runner{TB: t, Env: w.env()}.Run(dir, append([]string{"jj", "-R", dir}, args...)...)
}

func (w *idleRigWorkspaces) leaveLocalTag(t *testing.T, pod, tag, base string) {
	t.Helper()
	live, ok := w.running(pod)
	if !ok {
		t.Fatalf("the pod %s runs no workspace", pod)
	}
	head := w.jj(t, pod, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	fixturegit.Runner{TB: t, Env: w.env()}.Run(live.clone, "git", "tag", tag, head)
	w.jj(t, pod, "git", "import")
	w.jj(t, pod, "new", base)
	if tagged := w.jj(t, pod, "log", "-r", "(tags() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | remote_tags())) & commit_id("+head+")", "--no-graph", "-T", "commit_id"); tagged != head {
		t.Fatalf("fixture commit %s is not held solely by its local tag: %q", head, tagged)
	}
}

func (w *idleRigWorkspaces) work(t *testing.T, pod string, commits []string, change string) {
	t.Helper()
	dir := w.dir(t, pod)
	for _, name := range commits {
		writeIdleRigFile(t, filepath.Join(dir, name), "The work "+name+" holds.\n")
		w.jj(t, pod, "commit", "-m", name)
	}
	if change != "" {
		writeIdleRigFile(t, filepath.Join(dir, change), "The working copy's change "+change+".\n")
	}
}

func (w *idleRigWorkspaces) holds(t *testing.T, pod, file string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(w.dir(t, pod), file))
	return err == nil
}

func (w *idleRigWorkspaces) remoteHolds(t *testing.T, key, file string) bool {
	t.Helper()
	out, err := fixturegit.Runner{TB: t, Env: w.env()}.Try(w.root, "git", "--git-dir="+w.remote, "cat-file", "-e", "refs/heads/legion/"+key+":"+file)
	return err == nil && strings.TrimSpace(out) == ""
}
