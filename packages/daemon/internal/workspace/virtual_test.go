package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// Task copies of a virtual issue use the issue volume, as checkout tasks do.
func TestLocationOfAVirtualWorkspace(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse("acme/widgets")
	virtual, err := LocationIn(VirtualRoot, VirtualStateDir, repository, "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/vws/workspaces/acme/widgets/widgets-42"; virtual.Dir != want {
		t.Fatalf("LocationIn(VirtualRoot) = %s, want %s", virtual.Dir, want)
	}
	checkout, err := Location(VirtualStateDir, repository, "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	if checkout.Dir != "/legion/workspaces/acme/widgets/widgets-42" || checkout.Clone != virtual.Clone {
		t.Fatalf("Location = %+v, want the issue volume's workspace of the clone %s", checkout, virtual.Clone)
	}
	for _, want := range []Workspace{virtual, checkout} {
		got, err := locationOf(want.Dir)
		if err != nil {
			t.Fatalf("locationOf(%s): %v", want.Dir, err)
		}
		if got.Dir != want.Dir || got.Clone != "/legion/repos/github.com/acme/widgets" {
			t.Errorf("locationOf(%s) = %+v, want the clone on the issue volume", want.Dir, got)
		}
		if !located(Workspace{Dir: want.Dir, Clone: want.Clone}) {
			t.Errorf("%s with its clone %s is not located", want.Dir, want.Clone)
		}
		review, err := ReviewRootOf(want.Dir)
		if err != nil || review != "/legion/reviews" {
			t.Errorf("ReviewRootOf(%s) = %q, %v; want /legion/reviews", want.Dir, review, err)
		}
	}
	for _, issueDir := range []string{virtual.Dir, checkout.Dir} {
		task, err := TaskDir(issueDir, "legion/WIDGETS-42.lemma-a")
		if err != nil || task != "/legion/workspaces/acme/widgets/widgets-42.lemma-a" {
			t.Errorf("TaskDir(%s) = %q, %v; want the task on the issue disk", issueDir, task, err)
		}
		if strings.HasPrefix(task, VirtualRoot+string(filepath.Separator)) {
			t.Errorf("task path %q is under the virtual mount root", task)
		}
	}
	own, err := TaskDir(virtual.Dir, "legion/WIDGETS-42")
	if err != nil || own != virtual.Dir {
		t.Errorf("TaskDir for the issue branch = %q, %v; want %q", own, err, virtual.Dir)
	}
	if _, err := locationOf("/vws/workspaces/acme/widgets"); err == nil {
		t.Error("locationOf took a directory above the virtual layout's workspaces")
	}
}

// virtualRig is a virtual provision of WIDGETS-42 of acme/widgets: a bare remote that stands in
// for GitHub and a git clone of it to make history in (history), a stand-in repository cache that
// answers independence queries from the remote's default branch alone and streams a fallback checkout
// (virtualCache), or, for a rig made on a git cache (newVirtualRigOnGitCache), the git cache that
// serves the remote (gitCache), a stand-in vwsd (vwstest), and a runner that acts out jj's vws
// working copy (k6Runner). Its virtual root, state directory and vwsd run directory are the test's
// own.
type virtualRig struct {
	t        *testing.T
	run      *k6Runner
	history  *history
	cache    *virtualCache
	gitCache *fixturegit.GitCache
	vwsd     *vwstest.Server
	request  Request

	mu       sync.Mutex
	logged   []string
	status   *vwsv1.Envelope
	refusal  *vwsv1.Envelope
	mounts   []*vwsv1.MountRequest
	mountDir func(string)
}

func newVirtualRig(t *testing.T) *virtualRig {
	t.Helper()
	r := &virtualRig{t: t, run: &k6Runner{recordingRunner: newLocalRunner(t)}}
	r.history = newHistory(t, r.run.remote)
	r.cache = &virtualCache{remote: r.run.remote}
	r.vwsd = vwstest.Serve(t, r.answer)
	state := filepath.Join(t.TempDir(), "legion")
	r.request = Request{
		StateDir: state, WorkspaceRoot: filepath.Join(t.TempDir(), "vws", "workspaces"),
		Repo: ghrepo.MustParse("acme/widgets"), Issue: "WIDGETS-42", DefaultBranch: "main",
		CredentialHelper: GitHubCredentialHelper, Log: r.log,
	}
	return r
}

func (r *virtualRig) log(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logged = append(r.logged, line)
}

func (r *virtualRig) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.logged)
}

// answer is the stand-in vwsd's: READY unless status says otherwise, and a mount that makes the
// workspace's directory, as vwsd's overlay mount gives it one, unless refusal refuses it.
func (r *virtualRig) answer(request *vwsv1.Request) *vwsv1.Envelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	if request.GetStatus() != nil {
		if r.status != nil {
			return r.status
		}
		return vwstest.Status(vwsv1.StatusResult_READY, "")
	}
	mount := request.GetMount()
	if mount == nil {
		return vwstest.Failure(vwsv1.Error_INVALID, "the stand-in serves status and mount alone")
	}
	r.mounts = append(r.mounts, mount)
	if r.refusal != nil {
		return r.refusal
	}
	if err := os.MkdirAll(mount.GetWorkspacePath(), 0o755); err != nil {
		return vwstest.Failure(vwsv1.Error_INTERNAL, err.Error())
	}
	return vwstest.Mounted("mount-1")
}

func (r *virtualRig) mounted() []*vwsv1.MountRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.mounts)
}

// provision runs ProvisionVirtual once, from the remote as it stands, failing the test on an error.
func (r *virtualRig) provision() Workspace {
	r.t.Helper()
	working, err := r.try()
	if err != nil {
		r.t.Fatalf("ProvisionVirtual: %v\nit logged:\n%s", err, strings.Join(r.lines(), "\n"))
	}
	return working
}

// try runs ProvisionVirtual once, from the remote as it stands, reading the rig's git cache where
// it has one and its repository cache where not.
func (r *virtualRig) try() (Workspace, error) {
	r.t.Helper()
	return r.tryWith(r.run)
}

// tryWith is try through run, a runner that wraps the rig's own.
func (r *virtualRig) tryWith(run Runner) (Workspace, error) {
	r.t.Helper()
	request := r.request
	if r.gitCache != nil {
		request.Source = ForIssuePodFromGitCache(staticToken(testInstallationToken), r.t.TempDir(), GitCache{URL: r.gitCache.URL + "/acme/widgets", CAFile: r.gitCache.CAFile}, newTestClock(), 0, r.log)
	} else {
		request.Source = ForIssuePod(staticToken(testInstallationToken), r.t.TempDir(), r.cache.serve(r.t), testCacheToken, testCacheCA(), newTestClock(), 0, nil, r.log)
	}
	return ProvisionVirtual(testwait.Context(r.t), run, request, vwsclient.New(r.vwsd.Run))
}

// virtualDir is the workspace ProvisionVirtual mounts: <WorkspaceRoot>/acme/widgets/widgets-42.
func (r *virtualRig) virtualDir() string {
	return filepath.Join(r.request.WorkspaceRoot, "acme", "widgets", "widgets-42")
}

// onlyMount is the one mount request the stand-in vwsd read, failing the test on any other count.
func (r *virtualRig) onlyMount() *vwsv1.MountRequest {
	r.t.Helper()
	mounts := r.mounted()
	if len(mounts) != 1 {
		r.t.Fatalf("vwsd read %d mount requests, want 1: %v", len(mounts), mounts)
	}
	return mounts[0]
}

func TestReviewProbeRerunInTheSamePod(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	first := r.provision()
	mount := r.onlyMount()
	r.mu.Lock()
	r.refusal = vwstest.Failure(vwsv1.Error_BUSY, r.virtualDir()+" is mounted already")
	r.status = vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{
		State:  vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: mount.WorkspacePath, CommitId: mount.CommitId}},
	}}})
	r.mu.Unlock()
	second := r.provision()
	if second.Dir != first.Dir {
		t.Fatalf("retry returned %q, want mounted workspace %q", second.Dir, first.Dir)
	}
}

func TestVirtualRetryAfterFallback(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	r.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "fuse unavailable")
	first := r.provision()
	second := r.provision()
	if second.Dir != first.Dir {
		t.Fatalf("fallback retry returned %q, want checkout %q", second.Dir, first.Dir)
	}
	if target, err := os.Readlink(r.virtualDir()); err != nil || target != first.Dir {
		t.Fatalf("fallback symlink = %q, %v; want %q", target, err, first.Dir)
	}
}

func TestVirtualRetryAfterRegistrationFailure(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	request := r.request
	request.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), r.cache.serve(t), testCacheToken, testCacheCA(), newTestClock(), 0, nil, r.log)
	runner := &failVirtualAddOnce{Runner: r.run}
	_, err := ProvisionVirtual(testwait.Context(t), runner, request, vwsclient.New(r.vwsd.Run))
	if err == nil || !strings.Contains(err.Error(), "registration interrupted") {
		t.Fatalf("first provision = %v, want registration failure", err)
	}
	mount := r.onlyMount()
	r.mu.Lock()
	r.refusal = vwstest.Failure(vwsv1.Error_BUSY, r.virtualDir()+" is mounted already")
	r.status = vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{
		State:  vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: mount.WorkspacePath, CommitId: mount.CommitId}},
	}}})
	r.mu.Unlock()
	working, err := ProvisionVirtual(testwait.Context(t), runner, request, vwsclient.New(r.vwsd.Run))
	if err != nil || working.Dir != r.virtualDir() {
		t.Fatalf("retry = %+v, %v, want registered virtual workspace", working, err)
	}
	if _, err := os.Stat(filepath.Join(working.Dir, ".jj")); err != nil {
		t.Fatalf("retry did not register the workspace: %v", err)
	}
}

func TestVirtualRetryAfterBookmarkFailure(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	request := r.request
	request.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), r.cache.serve(t), testCacheToken, testCacheCA(), newTestClock(), 0, nil, r.log)
	runner := &failVirtualBookmarkOnce{Runner: r.run, dir: r.virtualDir()}
	_, err := ProvisionVirtual(testwait.Context(t), runner, request, vwsclient.New(r.vwsd.Run))
	if err == nil || !strings.Contains(err.Error(), "bookmark interrupted") {
		t.Fatalf("first provision = %v, want bookmark failure", err)
	}
	mount := r.onlyMount()
	r.mu.Lock()
	r.refusal = vwstest.Failure(vwsv1.Error_BUSY, r.virtualDir()+" is mounted already")
	r.status = vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{
		State:  vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: mount.WorkspacePath, CommitId: mount.CommitId}},
	}}})
	r.mu.Unlock()
	working, err := ProvisionVirtual(testwait.Context(t), runner, request, vwsclient.New(r.vwsd.Run))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := readBookmark(testwait.Context(t), r.run, working, working.Bookmark)
	if err != nil || !rows.local.present {
		t.Fatalf("retry bookmark = %+v, %v; want a local issue bookmark", rows, err)
	}
}

// A `jj workspace add` of the virtual working copy that is interrupted after it wrote the
// workspace's .jj but before the shared clone registered the workspace leaves a partial .jj. A
// finishing retry would set a bookmark in a workspace the clone does not track and fail; the next
// provision instead removes that partial .jj and adds the workspace from nothing, registering it
// again and setting its bookmark. The leftover is made with `jj workspace forget`, which leaves
// the workspace's .jj while the clone no longer tracks it. The control is the un-recovered path,
// which this provision took on the previous code and failed at the bookmark.
func TestVirtualRecoversAPartialWorkspaceAdd(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newVirtualRig(t)
	first := r.provision()
	mount := r.onlyMount()
	name := filepath.Base(first.Dir)

	// The interrupted-add leftover: the workspace's .jj on disk with no entry in the shared clone,
	// no creation record, and no bookmark the add had not yet set.
	runSetup(t, first.Clone, "jj", "workspace", "forget", name, "--ignore-working-copy", "-R", first.Clone)
	runSetup(t, first.Clone, "jj", "bookmark", "delete", exactName(first.Bookmark), "--ignore-working-copy", "-R", first.Clone)
	entries, err := os.ReadDir(first.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == ".jj" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(first.Dir, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(first.Dir, ".jj", createdFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(first.Dir, ".jj")); err != nil {
		t.Fatalf("the interrupted add left no .jj to recover from: %v", err)
	}

	// vwsd keeps F mounted, so the retry reads the mounted commit and reaches workspace registration.
	r.mu.Lock()
	r.refusal = vwstest.Failure(vwsv1.Error_BUSY, r.virtualDir()+" is mounted already")
	r.status = vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{
		State:  vwsv1.StatusResult_READY,
		Mounts: []*vwsv1.MountStatus{{WorkspacePath: mount.WorkspacePath, CommitId: mount.CommitId}},
	}}})
	r.mu.Unlock()

	second := r.provision()
	if second.Dir != first.Dir {
		t.Fatalf("recovery returned %q, want %q", second.Dir, first.Dir)
	}
	registered, err := workspaceRegistered(ctx, r.run, second.Clone, name)
	if err != nil || !registered {
		t.Fatalf("after recovery the clone registers %q = %v, %v; want it registered", name, registered, err)
	}
	rows, err := readBookmark(ctx, r.run, second, second.Bookmark)
	if err != nil || !rows.local.present {
		t.Fatalf("recovery bookmark = %+v, %v; want a local issue bookmark", rows, err)
	}
}

// history is a git clone of the remote that stands in for GitHub, in which a test makes the commits
// of the default branch and of the issue's branch and pushes them.
type history struct {
	t   *testing.T
	dir string
}

func newHistory(t *testing.T, remote string) *history {
	t.Helper()
	scratch := t.TempDir()
	runSetup(t, scratch, "git", "clone", "--quiet", remote, "work")
	return &history{t: t, dir: filepath.Join(scratch, "work")}
}

func (h *history) git(args ...string) string {
	h.t.Helper()
	return strings.TrimSpace(runSetup(h.t, h.dir, append([]string{"git"}, args...)...))
}

// on checks out branch, made at start when the clone has no such branch yet.
func (h *history) on(branch, start string) {
	h.t.Helper()
	probe := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	probe.Dir = h.dir
	probe.Env = setupEnvironment()
	if probe.Run() == nil {
		h.git("checkout", "--quiet", branch)
		return
	}
	h.git("checkout", "--quiet", "-b", branch, start)
}

// write commits files (a nil body deletes its path) on the branch checked out, and answers the commit.
func (h *history) write(files map[string]*string, message string) string {
	h.t.Helper()
	for rel, body := range files {
		full := filepath.Join(h.dir, filepath.FromSlash(rel))
		if body == nil {
			h.git("rm", "--quiet", rel)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(*body), 0o644); err != nil {
			h.t.Fatal(err)
		}
		h.git("add", rel)
	}
	h.git("commit", "--quiet", "--allow-empty", "-m", message)
	return h.git("rev-parse", "HEAD")
}

// merge merges the commits from into the branch checked out, and answers the merge.
func (h *history) merge(from ...string) string {
	h.t.Helper()
	h.git(append([]string{"merge", "--quiet", "--no-edit"}, from...)...)
	return h.git("rev-parse", "HEAD")
}

func (h *history) push(branches ...string) {
	h.t.Helper()
	h.git(append([]string{"push", "--quiet", "--force", "origin"}, branches...)...)
}

// virtualCache is the stand-in repository cache of a virtual provision: POST /v1/independent,
// answered from the remote's default branch alone, as the narrowed cache holds it (a commit main
// does not reach is 404, naming it), and every other route as fakeCache answers it, streaming main
// for a fallback's checkout. It records the commits each independence request named.
type virtualCache struct {
	fakeCache
	remote string

	asked sync.Mutex
	asks  [][]string
}

func (c *virtualCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/independent" {
		c.fakeCache.ServeHTTP(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testCacheToken {
		http.Error(w, "", http.StatusUnauthorized)
		return
	}
	w.Header().Set(CacheRepositoryHeader, "acme/widgets")
	var body struct {
		Commits []string `json:"commits"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Commits) == 0 {
		http.Error(w, "the body is no list of commits", http.StatusBadRequest)
		return
	}
	c.asked.Lock()
	c.asks = append(c.asks, body.Commits)
	c.asked.Unlock()
	for _, commit := range body.Commits {
		held := exec.Command("git", "--git-dir="+c.remote, "merge-base", "--is-ancestor", commit, "refs/heads/main")
		held.Dir = c.remote
		held.Env = setupEnvironment()
		if held.Run() != nil {
			http.Error(w, "the repository cache holds no commit "+commit, http.StatusNotFound)
			return
		}
	}
	heads := exec.Command("git", append([]string{"--git-dir=" + c.remote, "merge-base", "--independent"}, body.Commits...)...)
	heads.Dir = c.remote
	heads.Env = setupEnvironment()
	out, err := heads.Output()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string][]string{"heads": strings.Fields(string(out))})
}

func (c *virtualCache) serve(t *testing.T) string {
	t.Helper()
	c.mu.Lock()
	if c.body == nil {
		c.body = cacheTar(t, cacheOf(t, c.remote))
	}
	c.mu.Unlock()
	server := httptest.NewTLSServer(c)
	t.Cleanup(server.Close)
	return server.URL
}

func (c *virtualCache) independentAsks() [][]string {
	c.asked.Lock()
	defer c.asked.Unlock()
	return slices.Clone(c.asks)
}

// k6Runner is the test's runner, recordingRunner, with jj's vws working copy acted out: a `jj
// workspace add --working-copy vws --vws-base F … --revision R W` registers the workspace as jj's
// local working copy does with no file (--sparse-patterns empty), keeping its --no-colocate, so
// that every later jj command opens W as a workspace of the clone, and then writes into W what the
// vws working copy writes into the overlay's upper directory: diff(F, R), each added or changed
// file's bytes, and a whiteout, recorded in upper, for each path R deletes. It records each such add.
type k6Runner struct {
	*recordingRunner

	vws   sync.Mutex
	adds  []vwsAdd
	upper map[string]string
}

type failVirtualAddOnce struct {
	Runner
	failed bool
}

func (r *failVirtualAddOnce) Run(ctx context.Context, command Command) (Result, error) {
	if _, ok := parseVwsAdd(command.Argv); ok && !r.failed {
		r.failed = true
		return Result{ExitCode: 1, Stderr: "registration interrupted"}, nil
	}
	return r.Runner.Run(ctx, command)
}

type failVirtualBookmarkOnce struct {
	Runner
	dir    string
	failed bool
}

func (r *failVirtualBookmarkOnce) Run(ctx context.Context, command Command) (Result, error) {
	if !r.failed && command.Dir == r.dir && len(command.Argv) >= 3 && command.Argv[0] == "jj" && command.Argv[1] == "bookmark" && command.Argv[2] == "set" {
		r.failed = true
		return Result{ExitCode: 1, Stderr: "bookmark interrupted"}, nil
	}
	return r.Runner.Run(ctx, command)
}

// vwsAdd is one `jj workspace add` as provisioning ran it.
type vwsAdd struct {
	argv                               []string
	base, record, name, revision, dest string
	clone                              string
	noColocate                         bool
}

// parseVwsAdd is argv's virtual workspace add, and whether argv is one.
func parseVwsAdd(argv []string) (vwsAdd, bool) {
	if len(argv) < 3 || argv[0] != "jj" || argv[1] != "workspace" || argv[2] != "add" || !slices.Contains(argv, "--working-copy") {
		return vwsAdd{}, false
	}
	add := vwsAdd{argv: slices.Clone(argv)}
	for i := 3; i < len(argv); i++ {
		next := func() string {
			i++
			if i < len(argv) {
				return argv[i]
			}
			return ""
		}
		switch argv[i] {
		case "--working-copy":
			if next() != "vws" {
				return vwsAdd{}, false
			}
		case "--vws-base":
			add.base = next()
		case "--vws-record":
			add.record = next()
		case "--name":
			add.name = next()
		case "--revision", "-r":
			add.revision = next()
		case "-R":
			add.clone = next()
		case "--no-colocate":
			add.noColocate = true
		default:
			add.dest = argv[i]
		}
	}
	return add, true
}

func (r *k6Runner) Run(ctx context.Context, command Command) (Result, error) {
	add, ok := parseVwsAdd(command.Argv)
	if !ok {
		return r.recordingRunner.Run(ctx, command)
	}
	r.vws.Lock()
	r.adds = append(r.adds, add)
	r.vws.Unlock()
	local := []string{"jj", "workspace", "add", add.dest, "--name", add.name, "--revision", add.revision, "--sparse-patterns", "empty"}
	if add.noColocate {
		local = append(local, "--no-colocate")
	}
	result, err := r.recordingRunner.Run(ctx, Command{Argv: append(local, "-R", add.clone), Env: command.Env, Dir: command.Dir, Timeout: command.Timeout})
	if err != nil || result.ExitCode != 0 {
		return result, err
	}
	revision := strings.TrimSpace(runSetup(r.t, add.clone, "jj", "log", "-r", add.revision, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", add.clone))
	upper := map[string]string{}
	gitDir := filepath.Join(add.clone, ".git")
	for _, entry := range diffTree(r.t, gitDir, add.base, revision) {
		path := filepath.Join(add.dest, filepath.FromSlash(entry.path))
		if entry.status == "D" {
			upper[entry.path] = "whiteout"
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatal(err)
		}
		body := runSetup(r.t, add.clone, "git", "--git-dir="+gitDir, "cat-file", "blob", entry.blob)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
		upper[entry.path] = "write"
	}
	r.vws.Lock()
	r.upper = upper
	r.vws.Unlock()
	return result, nil
}

func (r *k6Runner) vwsAdds() []vwsAdd {
	r.vws.Lock()
	defer r.vws.Unlock()
	return slices.Clone(r.adds)
}

func (r *k6Runner) written() map[string]string {
	r.vws.Lock()
	defer r.vws.Unlock()
	return r.upper
}

// treeChange is one path of `git diff-tree -r --no-renames`: its status letter and the new blob.
type treeChange struct{ status, path, blob string }

func diffTree(t *testing.T, gitDir, from, to string) []treeChange {
	t.Helper()
	out := runSetup(t, filepath.Dir(gitDir), "git", "--git-dir="+gitDir, "diff-tree", "-r", "--no-renames", from, to)
	var changes []treeChange
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		meta, path, _ := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		changes = append(changes, treeChange{status: fields[4], path: path, blob: fields[3]})
	}
	return changes
}

// wantUpper is diff(from, to) of the remote, as the vws working copy writes it: a write for each
// added or changed path, a whiteout for each deleted one.
func wantUpper(t *testing.T, remote, from, to string) map[string]string {
	t.Helper()
	want := map[string]string{}
	for _, change := range diffTree(t, remote, from, to) {
		want[change.path] = "write"
		if change.status == "D" {
			want[change.path] = "whiteout"
		}
	}
	return want
}

// entriesOf is every path under dir but what is under .jj, relative to it.
func entriesOf(t *testing.T, dir string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == ".jj" {
			return filepath.SkipDir
		}
		if rel != "." && !entry.IsDir() {
			entries = append(entries, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// requireVirtual holds a virtual provision's workspace to what it must be: W under the rig's
// virtual root, mounted once at fork with the clone's workspace name, registered through jj with
// fork as its base, the stand-in vwsd's record socket, the revision start and --no-colocate (once,
// or twice with the same argv where jj still registered the workspace and the add was run again
// after its forget), starting at start, holding no checkout marker, and logging no miss.
func (r *virtualRig) requireVirtual(working Workspace, fork, start string) {
	r.t.Helper()
	t := r.t
	if working.Dir != r.virtualDir() {
		t.Fatalf("the workspace is %s, want the virtual %s", working.Dir, r.virtualDir())
	}
	mount := r.onlyMount()
	if mount.GetWorkspacePath() != working.Dir || hex.EncodeToString(mount.GetCommitId()) != fork || mount.GetRepo() != "acme/widgets" || mount.GetWorkspace() != "widgets-42" || mount.GetListing() != vwsv1.Listing_WHOLE {
		t.Errorf("vwsd mounted %v, want %s of acme/widgets at %s, workspace widgets-42, listed whole", mount, fork, working.Dir)
	}
	adds := r.run.vwsAdds()
	if len(adds) == 0 || len(adds) > 2 || !slices.Equal(adds[0].argv, adds[len(adds)-1].argv) {
		t.Fatalf("provisioning ran the vws adds %v, want one, or one run again after its forget", adds)
	}
	add := adds[len(adds)-1]
	if add.base != fork || add.dest != working.Dir || add.name != "widgets-42" || add.record != vwsclient.New(r.vwsd.Run).RecordSocket() || add.clone != working.Clone || !add.noColocate {
		t.Errorf("the vws add was %q, want base %s, record %s, name widgets-42, --no-colocate, at %s of %s", add.argv, fork, vwsclient.New(r.vwsd.Run).RecordSocket(), working.Dir, working.Clone)
	}
	if slices.Contains(add.argv, "--sparse-patterns") {
		t.Errorf("the vws add %q names sparse patterns", add.argv)
	}
	if parent := commitOf(t, working.Dir, "@-"); parent != start {
		t.Errorf("the workspace starts at %s, want %s", parent, start)
	}
	if marked, err := HasCheckoutMarker(working.Dir); err != nil || marked {
		t.Errorf("the virtual workspace holds a checkout marker (%v, %v)", marked, err)
	}
	for _, line := range r.lines() {
		if strings.Contains(line, "virtual-miss") || strings.Contains(line, "checking out") {
			t.Errorf("a virtual provision logged %q", line)
		}
	}
}

// A new issue — no branch on GitHub, or the branch the daemon made at an older commit of main — is
// mounted at the commit it starts at, and the vws add writes no file into the workspace: its fork
// point is that commit.
func TestProvisionVirtualWritesNoFileForNewIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		branch bool
	}{{"no branch", false}, {"a branch at an older main", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			start := r.history.git("rev-parse", "HEAD")
			if tc.branch {
				r.history.git("branch", "legion/WIDGETS-42", start)
				r.history.push("legion/WIDGETS-42")
			}
			r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
			r.history.push("main")
			if !tc.branch {
				start = r.history.git("rev-parse", "HEAD")
			}

			working := r.provision()
			r.requireVirtual(working, start, start)
			if entries := entriesOf(t, working.Dir); len(entries) != 0 {
				t.Errorf("provisioning wrote %q into the workspace, want nothing but .jj", entries)
			}
			if written := r.run.written(); len(written) != 0 {
				t.Errorf("the vws add wrote %v, want nothing", written)
			}
			if asks := r.cache.independentAsks(); tc.branch && len(asks) != 1 {
				t.Errorf("the repository cache was asked %v, want one ask whether it holds the branch's commit", asks)
			}
		})
	}
}

// An issue whose branch adds, changes and deletes files on top of an older main is mounted at that
// main commit, its fork point, and the vws add writes exactly diff(fork point, branch).
func TestProvisionVirtualChecksOutIssueDiffOnly(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	r.history.write(map[string]*string{"kept.txt": new("kept\n"), "changed.txt": new("before\n"), "gone.txt": new("to delete\n")}, "base files")
	fork := r.history.git("rev-parse", "HEAD")
	r.history.on("legion/WIDGETS-42", fork)
	r.history.write(map[string]*string{"changed.txt": new("after\n"), "dir/added.txt": new("added\n")}, "issue work")
	branch := r.history.write(map[string]*string{"gone.txt": nil}, "more issue work")
	r.history.on("main", "")
	r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
	r.history.push("main", "legion/WIDGETS-42")

	working := r.provision()
	r.requireVirtual(working, fork, branch)
	want := wantUpper(t, r.run.remote, fork, branch)
	if written := r.run.written(); !maps.Equal(written, want) {
		t.Errorf("the vws add wrote %v, want diff(fork point, branch) %v", written, want)
	}
	if entries := entriesOf(t, working.Dir); !slices.Equal(entries, []string{"changed.txt", "dir/added.txt"}) {
		t.Errorf("the workspace holds %q, want the branch's added and changed files alone", entries)
	}
}

// A pod that takes over a kept volume provisions again on the clone the volume holds, with a new
// mount: the branch's newer head is fetched into that clone, the workspace jj still registers is
// added again at the new mount, and the vws add writes diff(fork point, the newer head).
func TestProvisionVirtualAgainOnAKeptVolume(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	fork := r.history.git("rev-parse", "HEAD")
	r.history.on("legion/WIDGETS-42", fork)
	r.history.write(map[string]*string{"first.txt": new("first\n")}, "first issue work")
	r.history.push("legion/WIDGETS-42")
	first := r.provision()

	branch := r.history.write(map[string]*string{"second.txt": new("second\n")}, "second issue work")
	r.history.push("legion/WIDGETS-42")
	r.request.WorkspaceRoot = filepath.Join(t.TempDir(), "vws", "workspaces")
	r.mu.Lock()
	r.mounts = nil
	r.mu.Unlock()
	r.run.vws.Lock()
	r.run.adds = nil
	r.run.vws.Unlock()

	second := r.provision()
	if second.Clone != first.Clone {
		t.Fatalf("the second provision's clone is %s, want the kept %s", second.Clone, first.Clone)
	}
	r.requireVirtual(second, fork, branch)
	if written, want := r.run.written(), wantUpper(t, r.run.remote, fork, branch); !maps.Equal(written, want) {
		t.Errorf("the vws add wrote %v, want diff(fork point, the newer head) %v", written, want)
	}
}

// An issue branch that merged main twice holds two main commits; its fork point is
// the newer one, which the repository cache names as the one head, whatever commits of the
// branch the shallow history leaves out. A branch whose main parents are two commits neither of
// which holds the other has no one fork point: it is checked out instead, saying why by name.
func TestForkPointWithTwoBoundaryParents(t *testing.T) {
	t.Parallel()
	t.Run("merged main twice", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRig(t)
		base := r.history.git("rev-parse", "HEAD")
		r.history.on("legion/WIDGETS-42", base)
		r.history.write(map[string]*string{"i1.txt": new("i1\n")}, "i1")
		r.history.on("main", "")
		r.history.write(map[string]*string{"m2.txt": new("m2\n")}, "m2")
		r.history.on("legion/WIDGETS-42", "")
		r.history.merge("main")
		r.history.write(map[string]*string{"i2.txt": new("i2\n")}, "i2")
		r.history.on("main", "")
		newest := r.history.write(map[string]*string{"m3.txt": new("m3\n")}, "m3")
		r.history.on("legion/WIDGETS-42", "")
		r.history.merge("main")
		branch := r.history.write(map[string]*string{"i3.txt": new("i3\n")}, "i3")
		r.history.on("main", "")
		r.history.write(map[string]*string{"m4.txt": new("m4\n")}, "m4")
		r.history.push("main", "legion/WIDGETS-42")

		working := r.provision()
		r.requireVirtual(working, newest, branch)
		if written, want := r.run.written(), wantUpper(t, r.run.remote, newest, branch); !maps.Equal(written, want) {
			t.Errorf("the vws add wrote %v, want diff(%s, branch) %v", written, newest, want)
		}
		if asks := r.cache.independentAsks(); len(asks) == 0 || !slices.Contains(asks[len(asks)-1], newest) {
			t.Errorf("the repository cache was asked %v, want a last ask naming %s", asks, newest)
		}
	})
	t.Run("two independent main parents", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRig(t)
		base := r.history.git("rev-parse", "HEAD")
		r.history.on("side", base)
		side := r.history.write(map[string]*string{"side.txt": new("side\n")}, "side")
		r.history.on("main", "")
		ahead := r.history.write(map[string]*string{"ahead.txt": new("ahead\n")}, "ahead")
		r.history.on("legion/WIDGETS-42", base)
		r.history.write(map[string]*string{"i1.txt": new("i1\n")}, "i1")
		r.history.merge(ahead, side)
		r.history.on("main", "")
		r.history.merge("side")
		r.history.push("main", "legion/WIDGETS-42")

		working := r.provision()
		if len(r.mounted()) != 0 {
			t.Errorf("vwsd mounted %v, want no mount for a branch with no one fork point", r.mounted())
		}
		requireFallback(t, r, working, "fork point not unique")
		if asks := r.cache.independentAsks(); len(asks) == 0 || !slices.Contains(asks[len(asks)-1], side) || !slices.Contains(asks[len(asks)-1], ahead) {
			t.Errorf("the repository cache was asked %v, want a last ask naming %s and %s", asks, side, ahead)
		}
	})
}

// requireFallback checks a provision that fell back to a checkout: the checkout at the issue
// volume's workspace of the clone, the virtual workspace a symlink to it, and the two lines, the
// first before the checkout's steps and the last after it, each naming the reason, which starts
// with reason.
func requireFallback(t *testing.T, r *virtualRig, working Workspace, reason string) {
	t.Helper()
	checkout, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if working.Dir != checkout.Dir {
		t.Errorf("the fallback's workspace is %s, want the checkout %s", working.Dir, checkout.Dir)
	}
	if target, err := os.Readlink(r.virtualDir()); err != nil || target != checkout.Dir {
		t.Errorf("the virtual workspace %s links to %q (%v), want %s", r.virtualDir(), target, err, checkout.Dir)
	}
	unavailable := regexp.MustCompile(`^virtual workspace unavailable \((` + regexp.QuoteMeta(reason) + `[^\n]*)\); checking out$`)
	miss := regexp.MustCompile(`^virtual-miss reason=(` + regexp.QuoteMeta(reason) + `.*)$`)
	lines := r.lines()
	first, last := -1, -1
	var said, missed string
	for i, line := range lines {
		if m := unavailable.FindStringSubmatch(line); m != nil && first < 0 {
			first, said = i, m[1]
		}
		if m := miss.FindStringSubmatch(line); m != nil {
			last, missed = i, m[1]
		}
	}
	if first < 0 || last != len(lines)-1 || said != missed || first >= last {
		t.Fatalf("the fallback logged %q, want `virtual workspace unavailable (%s…); checking out` first and `virtual-miss reason=` with the same reason last", lines, reason)
	}
	if len(r.run.vwsAdds()) != 0 {
		t.Errorf("the fallback ran the vws add %v", r.run.vwsAdds())
	}
}

// A sidecar that answers UNAVAILABLE gets the checkout at the issue volume's
// workspace, the virtual workspace a symlink to it, and the miss logged by the sidecar's reason. A
// mount vwsd refuses, as it refuses a lazy listing it does not serve, takes the same fallback with
// the refusal as its reason, and never a whole listing in its place.
func TestProvisionVirtualFallsBackWhenUnavailable(t *testing.T) {
	t.Parallel()
	tree := map[string]string{"alpha.txt": "alpha content\n", "nested/beta.txt": "beta content\n"}
	t.Run("the sidecar is unavailable", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRig(t)
		pushTreeFiles(t, r.run.remote, "main", tree)
		r.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "mknod /dev/fuse: operation not permitted")
		working := r.provision()
		requireFallback(t, r, working, "mknod /dev/fuse: operation not permitted")
		requireWholeTree(t, working, tree)
		if len(r.mounted()) != 0 {
			t.Errorf("an unavailable sidecar was asked to mount %v", r.mounted())
		}
	})
	t.Run("a lazy mount is refused", func(t *testing.T) {
		t.Parallel()
		r := newVirtualRig(t)
		pushTreeFiles(t, r.run.remote, "main", tree)
		r.request.Listing = vwsv1.Listing_LAZY
		r.refusal = vwstest.Failure(vwsv1.Error_INVALID, "lazy listing is not served")
		working := r.provision()
		requireFallback(t, r, working, "vwsd answered INVALID: lazy listing is not served")
		requireWholeTree(t, working, tree)
		if mount := r.onlyMount(); mount.GetListing() != vwsv1.Listing_LAZY {
			t.Errorf("vwsd was asked for %v, want the lazy listing the request named", mount)
		}
		if _, err := os.Stat(filepath.Join(working.Clone, ".git", "shallow")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the checkout's clone is shallow (%v): the virtual provision's clone was kept, where the checkout needs one made from the repository cache", err)
		}
	})
}

// fsmonitorSettings is every fsmonitor setting jj reads for dir: its repository's and its
// workspace's configuration, and git's core.fsmonitor in the clone's own configuration.
func fsmonitorSettings(t *testing.T, dir, clone string) []string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(runSetup(t, dir, "jj", "config", "list", "--include-overridden", "-R", dir, "--ignore-working-copy"), "\n") {
		if strings.HasPrefix(line, "fsmonitor.") || strings.HasPrefix(line, "core.fsmonitor") {
			found = append(found, line)
		}
	}
	probe := exec.Command("git", "--git-dir="+filepath.Join(clone, ".git"), "config", "--local", "--get-all", "core.fsmonitor")
	probe.Dir = clone
	probe.Env = setupEnvironment()
	if out, err := probe.Output(); err == nil {
		found = append(found, "core.fsmonitor="+strings.TrimSpace(string(out)))
	}
	return found
}

// Decision L4. A virtual workspace runs no file monitor: neither its repository's nor its
// workspace's configuration names fsmonitor.backend, and the clone names no core.fsmonitor. The
// control plants fsmonitor.backend in the repository's configuration, which the same reading names.
func TestVirtualSkipsWatchman(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	working := r.provision()
	if found := fsmonitorSettings(t, working.Dir, working.Clone); len(found) != 0 {
		t.Errorf("the virtual workspace's configuration names a file monitor: %q", found)
	}
	runSetup(t, working.Dir, "jj", "config", "set", "--repo", "fsmonitor.backend", "watchman", "-R", working.Dir, "--ignore-working-copy")
	if found := fsmonitorSettings(t, working.Dir, working.Clone); len(found) == 0 {
		t.Fatal("control: the reading did not see the fsmonitor.backend the test planted")
	}
}

// R3: no workspace has a .git directory. The virtual workspace has no .git of any kind, and the
// clone has no git worktree entry for it, because the vws add names --no-colocate. The control adds
// a second workspace through the same acted-out jj without --no-colocate, which gives it a .git.
func TestNoGitDirInVirtualWorkspace(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	working := r.provision()
	if _, err := os.Lstat(filepath.Join(working.Dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the virtual workspace has a .git (%v)", err)
	}
	if entries, err := os.ReadDir(filepath.Join(working.Clone, ".git", "worktrees")); err == nil && len(entries) != 0 {
		t.Errorf("the clone holds git worktree entries %v, want none for a virtual workspace", entries)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}

	control := filepath.Join(t.TempDir(), "control")
	if err := os.Mkdir(control, 0o755); err != nil {
		t.Fatal(err)
	}
	base := hex.EncodeToString(r.onlyMount().GetCommitId())
	add := []string{"jj", "workspace", "add", "--working-copy", "vws", "--vws-base", base, "--vws-record", "unused",
		"--name", "control", "--revision", base, control, "-R", working.Clone}
	if _, err := RunChecked(testwait.Context(t), r.run, add, nil, working.Clone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(control, ".git")); err != nil {
		t.Fatalf("control: an add without --no-colocate left no .git (%v), so the reading above cannot see one", err)
	}
}

// The release's read of the workspace (the shim's: SnapshotTaskWorkingCopies, then ReadWork with
// the issue's merged heads) finds a change no branch on origin holds in a virtual workspace, and
// finds none in a virtual workspace that holds no change, on either cache, for a new issue and for
// an issue branch with commits of its own. In every row but the first, origin's refs reach commits
// behind those the provision fetched at depth one, which the read walks in Git (historyWhole): the
// provision leaves the clone with every such commit, and with no tree of one. The first row, a
// default branch of one commit, has nothing behind its depth-one fetch.
func TestUnpushedWorkCheckOnVirtualWorkspace(t *testing.T) {
	t.Parallel()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T, dir string) (string, bool, []string) {
		t.Helper()
		runIn := func(at string, args ...string) (string, error) {
			command := exec.Command(args[0], args[1:]...)
			command.Dir = at
			command.Env = setupEnvironment()
			var stderr bytes.Buffer
			command.Stderr = &stderr
			out, err := command.Output()
			if err != nil {
				return "", errors.New(stderr.String())
			}
			return strings.TrimSpace(string(out)), nil
		}
		if err := SnapshotTaskWorkingCopies(runIn, jj, dir, "WIDGETS-42", nil); err != nil {
			t.Fatal(err)
		}
		head, changed, work, err := ReadWork(func(args ...string) (string, error) { return runIn(dir, args...) }, jj, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return head, changed, work
	}
	// Each seed answers a commit of main behind the commits the provision fetches at depth one,
	// whose tree is not the empty tree of the rig's first commit, which every Git holds.
	moved := func(r *virtualRig) string {
		behind := r.history.write(map[string]*string{"m1.txt": new("m1\n")}, "m1")
		r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
		r.history.push("main")
		return behind
	}
	branched := func(r *virtualRig) string {
		base := r.history.git("rev-parse", "HEAD")
		behind := r.history.write(map[string]*string{"m1.txt": new("m1\n")}, "m1")
		r.history.on("legion/WIDGETS-42", base)
		r.history.write(map[string]*string{"issue.txt": new("issue work\n")}, "issue work")
		r.history.on("main", "")
		r.history.write(map[string]*string{"m2.txt": new("m2\n")}, "m2")
		r.history.push("main", "legion/WIDGETS-42")
		return behind
	}
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
		seed func(*virtualRig) string
	}{
		{"a new issue on a default branch of one commit", newVirtualRig, nil},
		{"a new issue on a default branch of several commits", newVirtualRig, moved},
		{"an issue branch with commits of its own", newVirtualRig, branched},
		{"a new issue on a default branch of several commits, from a git cache", newVirtualRigOnGitCache, moved},
		{"an issue branch with commits of its own, from a git cache", newVirtualRigOnGitCache, branched},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			// GitHub applies a fetch's filter; the rig's stand-in for it applies none unless told to,
			// and would then send the trees the last check counts.
			r.history.git("--git-dir="+r.run.remote, "config", "uploadpack.allowFilter", "true")
			behind := ""
			if tc.seed != nil {
				behind = tc.seed(r)
			}
			working := r.provision()
			// ReadWork asks Git about the work in the clone the workspace's place in the layout
			// derives (layoutWorkspace), which in a pod is /legion's clone of a workspace under
			// VirtualRoot. This rig's workspace root is a temporary directory, from which the layout
			// derives a clone beside it, so that path is made to name the clone ProvisionVirtual
			// filled.
			derived, err := layoutWorkspace(working.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(derived.Clone), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(working.Clone, derived.Clone); err != nil {
				t.Fatal(err)
			}
			if head, changed, work := read(t, working.Dir); changed || len(work) != 0 {
				t.Fatalf("control: the read of a virtual workspace with no change found %s changed=%v, work %v", head, changed, work)
			}
			runSetup(t, working.Dir, "jj", "describe", "-m", "work not pushed", "-R", working.Dir)
			at := commitOf(t, working.Dir, "@")
			if head, _, work := read(t, working.Dir); head != at || !slices.Contains(work, at) {
				t.Fatalf("the read found head %s and work %v, want %s, the virtual workspace's unpushed change", head, work, at)
			}
			if behind == "" {
				return
			}
			gitDir := filepath.Join(working.Clone, ".git")
			if _, err := os.Lstat(filepath.Join(gitDir, "shallow")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the clone has a .git/shallow (%v), want every commit origin's refs reach", err)
			}
			probe := exec.Command("git", "--git-dir="+gitDir, "cat-file", "-e", behind+"^{tree}")
			probe.Env = append(setupEnvironment(), "GIT_NO_LAZY_FETCH=1")
			if probe.Run() == nil {
				t.Errorf("the clone holds the tree of %s, a commit behind the ones the workspace reads, want its commit alone", behind)
			}
		})
	}
}
