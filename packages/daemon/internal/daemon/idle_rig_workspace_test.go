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
	root       string
	remote     string
	repo       ghrepo.Repository
	home       string
	leakCheck  string
	diagnostic *projectMoveDiagnostic

	mu   sync.Mutex
	live map[string]idleRigWorkspace
}

type idleRigWorkspace struct {
	cluster, dir string
}

func newIdleRigWorkspaces(t *testing.T, keys []string, diagnostic *projectMoveDiagnostic) *idleRigWorkspaces {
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
		live: map[string]idleRigWorkspace{}, diagnostic: diagnostic}
	for _, dir := range []string{w.home, filepath.Join(root, "disks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range append(fixtureenv.Home(w.home), "JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid") {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	git := fixturegit.Runner{TB: t, Env: w.env()}
	diagnostic.fixtureRun(git, projectMoveScope{Pod: "fixture", Slot: "workspace"}, "git_init_bare", root, fixturegit.InitBare(w.remote, "main")...)
	var stream strings.Builder
	when := time.Now().Unix()
	commit := func(ref, message, file, content string) {
		fmt.Fprintf(&stream, "commit refs/heads/%s\n", ref)
		if ref == "main" {
			stream.WriteString("mark :1\n")
		}
		fmt.Fprintf(&stream, "committer Legion test <legion-test@example.invalid> %d +0000\n", when)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(message), message)
		if ref != "main" {
			stream.WriteString("from :1\n")
		}
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata %d\n%s\n", file, len(content), content)
	}
	commit("main", "The project's main", "README.md", "The project the rig's issues are on.\n")
	for _, key := range keys {
		commit("legion/"+key, "The branch of "+key, idleRigBranchFile(key), "The branch of "+key+".\n")
	}
	stream.WriteString("done\n")
	importer := exec.CommandContext(t.Context(), "git", "fast-import", "--quiet", "--done")
	importer.Dir, importer.Env, importer.Stdin = w.remote, w.env(), strings.NewReader(stream.String())
	if out, err := diagnostic.command(importer, projectMoveScope{Pod: "fixture", Slot: "workspace"}, "git_fast_import"); err != nil {
		t.Fatalf("import the move's issue branches: %v\n%s", err, out)
	}
	return w
}

func idleRigBranchFile(key string) string { return strings.ToLower(key) + ".txt" }

func (w *idleRigWorkspaces) env() []string {
	return append(fixtureenv.Isolated(w.home), "PATH="+os.Getenv("PATH"), "PUBLIC_LEAK_CHECK="+w.leakCheck)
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
	if err := w.readyDisk(ctx, ws.Dir, ws.Bookmark, projectMoveScope{Cluster: cluster, Pod: pod, Slot: "workspace"}); err != nil {
		return fmt.Errorf("provision %s's workspace on disk %s: %w", key, disk, err)
	}
	w.mu.Lock()
	w.live[pod] = idleRigWorkspace{cluster: cluster, dir: ws.Dir}
	w.mu.Unlock()
	return nil
}

func (w *idleRigWorkspaces) readyDisk(ctx context.Context, dir, bookmark string, scope projectMoveScope) error {
	kept, err := idleRigPathExists(dir)
	if err != nil {
		return err
	}
	if kept {
		if err := w.run(ctx, scope, "jj_workspace_update_stale", dir, "jj", "workspace", "update-stale"); err != nil {
			return err
		}
		return w.run(ctx, scope, "jj_git_fetch", dir, "jj", "git", "fetch")
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	checkout, err := os.MkdirTemp(parent, "checkout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(checkout)
	if err := w.run(ctx, scope, "git_clone", parent, "git", "clone", "--branch", bookmark, "--", w.remote, checkout); err != nil {
		return err
	}
	if err := w.run(ctx, scope, "jj_git_init", checkout, "jj", "git", "init", "--colocate"); err != nil {
		return err
	}
	if err := w.run(ctx, scope, "jj_bookmark_track", checkout, "jj", "bookmark", "track", bookmark, "--remote", "origin"); err != nil {
		return err
	}
	return os.Rename(checkout, dir)
}

func idleRigPathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (w *idleRigWorkspaces) run(ctx context.Context, scope projectMoveScope, stage, dir string, argv ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, w.env()
	if out, err := w.diagnostic.command(cmd, scope, stage); err != nil {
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
	live, ok := w.running(pod)
	if !ok {
		t.Fatalf("the pod %s runs no workspace", pod)
	}
	dir := live.dir
	stage := "jj_workspace_command"
	switch args[0] {
	case "log":
		stage = "jj_log"
	case "git":
		stage = "jj_git_import"
	case "new":
		stage = "jj_new"
	}
	return w.diagnostic.fixtureRun(fixturegit.Runner{TB: t, Env: w.env()},
		projectMoveScope{Cluster: live.cluster, Pod: pod, Slot: "workspace"}, stage,
		dir, append([]string{"jj", "-R", dir}, args...)...)
}

func (w *idleRigWorkspaces) leaveLocalTag(t *testing.T, pod, tag, base string) {
	t.Helper()
	live, ok := w.running(pod)
	if !ok {
		t.Fatalf("the pod %s runs no workspace", pod)
	}
	head := w.jj(t, pod, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	w.diagnostic.fixtureRun(fixturegit.Runner{TB: t, Env: w.env()},
		projectMoveScope{Cluster: live.cluster, Pod: pod, Slot: "workspace"}, "git_tag",
		live.dir, "git", "tag", tag, head)
	w.jj(t, pod, "git", "import")
	w.jj(t, pod, "new", base)
	if tagged := w.jj(t, pod, "log", "-r", "(tags() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | remote_tags())) & commit_id("+head+")", "--no-graph", "-T", "commit_id"); tagged != head {
		t.Fatalf("fixture commit %s is not held solely by its local tag: %q", head, tagged)
	}
}

func (w *idleRigWorkspaces) work(ctx context.Context, pod string, commits []string, change string) error {
	live, ok := w.running(pod)
	if !ok {
		return fmt.Errorf("the pod %s runs no workspace", pod)
	}
	for _, name := range commits {
		if err := os.WriteFile(filepath.Join(live.dir, name), []byte("The work "+name+" holds.\n"), 0o644); err != nil {
			return err
		}
		if err := w.run(ctx, projectMoveScope{Cluster: live.cluster, Pod: pod, Slot: "workspace"}, "jj_commit", live.dir, "jj", "commit", "-m", name); err != nil {
			return err
		}
	}
	if change != "" {
		return os.WriteFile(filepath.Join(live.dir, change), []byte("The working copy's change "+change+".\n"), 0o644)
	}
	return nil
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
