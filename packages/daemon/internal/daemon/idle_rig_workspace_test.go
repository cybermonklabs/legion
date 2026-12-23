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

// idleRigWorkspaces is the remote the rig's issue pods are provisioned from and the workspace of
// each pod while it runs: a local bare repository standing for GitHub, holding `main` and each
// issue's branch `legion/<KEY>`, and on each pod's disk a colocated Git and Jujutsu checkout.
// The rig makes it with git and jj run on the remote directly (provision), not with
// workspace.Provision: Provision reaches the repository at
// https://github.com/<repo> alone (workspace.GitHubURL), and every process it starts may use no
// transport but https, so it can reach no local remote. So a pod's workspace holds what the
// remote holds when the pod starts, and nothing the test wrote by hand anywhere else; a pod the
// controller makes again on the same disk finds the workspace that disk kept and fetches the
// remote again, as a restarted pod's provisioning does over the workspace its disk kept.
//
// Every git and jj it runs, and every one the pods' role processes run, is under one home of its
// own (env) with an identity of the test's. The rig sets that home and identity on the test
// process too (fixtureenv.Home), so nothing it starts with the process's own environment reads
// the machine's. A push runs the git first on PATH, which in an issue pod is Legion's wrapper
// running the leak guard before it writes, so the environment names a stand-in of the shared
// check that clears every write, as the shim's own workspace tests name one (leakguardtest).
type idleRigWorkspaces struct {
	root string
	// remote is the bare repository standing for GitHub, the origin of each disk's checkout.
	// repo is the repository the rig's issues are on (liveRepo).
	remote string
	repo   ghrepo.Repository
	home   string
	// leakCheck is the stand-in of the shared public leak check every push of the rig runs.
	leakCheck string

	mu sync.Mutex
	// live is each running pod's workspace, by pod name: where its role processes read and push.
	live map[string]idleRigWorkspace
}

type idleRigWorkspace struct {
	cluster, dir string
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
	git := fixturegit.Runner{TB: t, Env: w.env()}
	git.Run(root, fixturegit.InitBare(w.remote, "main")...)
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
	// Each issue's branch holds a commit of its own, so a workspace provisioned on it is told
	// from one on main or on another issue's branch.
	for _, key := range keys {
		commit("legion/"+key, "The branch of "+key, idleRigBranchFile(key), "The branch of "+key+".\n")
	}
	stream.WriteString("done\n")
	importer := exec.CommandContext(t.Context(), "git", "fast-import", "--quiet", "--done")
	importer.Dir, importer.Env, importer.Stdin = w.remote, w.env(), strings.NewReader(stream.String())
	if out, err := importer.CombinedOutput(); err != nil {
		t.Fatalf("import the move's issue branches: %v\n%s", err, out)
	}
	return w
}

func idleRigBranchFile(key string) string { return strings.ToLower(key) + ".txt" }

func (w *idleRigWorkspaces) env() []string {
	return append(fixtureenv.Isolated(w.home), "PATH="+os.Getenv("PATH"), "PUBLIC_LEAK_CHECK="+w.leakCheck)
}

// provision readies the pod's disk for the issue's workspace (readyDisk) and records that
// workspace as the pod's. It runs on the pod's own goroutine (idleRigPods.podReady), so it answers
// its failure rather than failing the test.
func (w *idleRigWorkspaces) provision(ctx context.Context, cluster, disk, pod, key string) error {
	if disk == "" {
		return fmt.Errorf("the pod %s has no disk", pod)
	}
	diskRoot := filepath.Join(w.root, "disks", disk)
	ws, err := workspace.Location(diskRoot, w.repo, key)
	if err != nil {
		return err
	}
	if err := w.readyDisk(ctx, ws.Dir, ws.Bookmark); err != nil {
		return fmt.Errorf("provision %s's workspace on disk %s: %w", key, disk, err)
	}
	w.mu.Lock()
	w.live[pod] = idleRigWorkspace{cluster: cluster, dir: ws.Dir}
	w.mu.Unlock()
	return nil
}

func (w *idleRigWorkspaces) readyDisk(ctx context.Context, dir, bookmark string) error {
	kept, err := idleRigPathExists(dir)
	if err != nil {
		return err
	}
	if kept {
		if err := w.run(ctx, dir, "jj", "workspace", "update-stale"); err != nil {
			return err
		}
		return w.run(ctx, dir, "jj", "git", "fetch")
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
	if err := w.run(ctx, parent, "git", "clone", "--branch", bookmark, "--", w.remote, checkout); err != nil {
		return err
	}
	if err := w.run(ctx, checkout, "jj", "git", "init", "--colocate"); err != nil {
		return err
	}
	if err := w.run(ctx, checkout, "jj", "bookmark", "track", bookmark, "--remote", "origin"); err != nil {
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

// podGone is the pod of cluster gone: its workspace is no running pod's any more. The workspace
// stays on the disk, which only the Sandbox's own delete takes.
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
	fixturegit.Runner{TB: t, Env: w.env()}.Run(live.dir, "git", "tag", tag, head)
	w.jj(t, pod, "git", "import")
	w.jj(t, pod, "new", base)
	if tagged := w.jj(t, pod, "log", "-r", "(tags() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | remote_tags())) & commit_id("+head+")", "--no-graph", "-T", "commit_id"); tagged != head {
		t.Fatalf("fixture commit %s is not held solely by its local tag: %q", head, tagged)
	}
}

// work leaves work in the pod's workspace as its role would: each of commits a commit of its own
// file, described by its name, and then a change of the working copy when change names a file.
func (w *idleRigWorkspaces) work(ctx context.Context, pod string, commits []string, change string) error {
	live, ok := w.running(pod)
	if !ok {
		return fmt.Errorf("the pod %s runs no workspace", pod)
	}
	for _, name := range commits {
		if err := os.WriteFile(filepath.Join(live.dir, name), []byte("The work "+name+" holds.\n"), 0o644); err != nil {
			return err
		}
		if err := w.run(ctx, live.dir, "jj", "commit", "-m", name); err != nil {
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
