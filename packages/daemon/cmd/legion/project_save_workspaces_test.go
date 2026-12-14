package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// saveDate is the date every run of these tests names its branches by.
const saveDate = "20261214"

// saveFixture is the world `legion project save-workspaces` reads in these tests: a daemon that
// answers its state, a bare repository standing in for GitHub's acme/widgets, and the project's
// pods, each a directory that holds the disk its pod mounts at /legion.
type saveFixture struct {
	t      *testing.T
	env    []string
	origin string
	work   string
	pods   *fakeProjectPods
}

func newSaveFixture(t *testing.T) *saveFixture {
	t.Helper()
	base := realDir(t, t.TempDir())
	f := &saveFixture{t: t, env: fixtureenv.Isolated(t.TempDir()), origin: filepath.Join(base, "origin.git"),
		work: realDir(t, t.TempDir()), pods: &fakeProjectPods{t: t}}
	f.git(base, "init", "-q", "--bare", "-b", "main", f.origin)
	seed := filepath.Join(base, "seed")
	f.git(base, "init", "-q", "-b", "main", seed)
	f.write(seed, "README.md", "widgets\n")
	f.write(seed, "docs/guide.md", "how to use widgets\n")
	f.write(seed, ".github/workflows/ci.yaml", "on: push\n")
	f.git(seed, "add", "-A")
	f.git(seed, "commit", "-q", "-m", "seed")
	f.git(seed, "push", "-q", f.origin, "HEAD:refs/heads/main", "HEAD:refs/heads/legion/WID-1", "HEAD:refs/heads/legion/WID-2")
	return f
}

// git runs git in dir under the fixture's own home and identity, and answers what it printed.
func (f *saveFixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *saveFixture) write(dir, name, content string) {
	f.t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// commit writes file in the working copy at dir and commits it there, as a role's commit, and
// answers the commit.
func (f *saveFixture) commit(dir, file, content string) string {
	f.t.Helper()
	f.write(dir, file, content)
	f.git(dir, "add", "-A")
	f.git(dir, "commit", "-q", "-m", "work on "+file)
	return f.git(dir, "rev-parse", "HEAD")
}

// originHas reports whether the stand-in for GitHub holds commit.
func (f *saveFixture) originHas(commit string) bool {
	cmd := exec.Command("git", "cat-file", "-e", commit+"^{commit}")
	cmd.Dir = f.origin
	cmd.Env = f.env
	return cmd.Run() == nil
}

// legionBranches is every legion/ branch on the stand-in for GitHub, with its commit.
func (f *saveFixture) legionBranches() string {
	f.t.Helper()
	return f.git(f.origin, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/legion/")
}

// pod is a running issue pod of issue: its disk holds a clone of acme/widgets, as provisioning
// leaves one, and the working copies the test adds with copyOf.
func (f *saveFixture) pod(name, issue string) *fakePod {
	f.t.Helper()
	p := &fakePod{name: name, issue: issue, phase: "Running", root: realDir(f.t, f.t.TempDir())}
	f.git(p.root, "clone", "-q", "--no-hardlinks", f.origin, p.clone())
	f.pods.add(p)
	return p
}

// copyOf adds the working copy name to p's disk, at origin's branch, as a git worktree of the
// clone, the record each working copy of an issue pod has, and answers its directory.
func (f *saveFixture) copyOf(p *fakePod, name, branch string) string {
	f.t.Helper()
	dir := filepath.Join(p.root, "legion", "workspaces", "acme", "widgets", name)
	f.git(p.clone(), "worktree", "add", "-q", "--detach", dir, "origin/"+branch)
	return dir
}

// run is one `legion project save-workspaces` against daemon, with the fixture's pods, its
// stand-in for GitHub, and the bundle script run on this machine in place of a container.
func (f *saveFixture) run(daemon string) (code int, stdout, stderr string) {
	f.t.Helper()
	var out, errb bytes.Buffer
	code = workspaceSave{
		daemon:  daemon,
		workDir: f.work,
		date:    saveDate,
		podsOf:  f.pods.of,
		contain: func(ctx context.Context, _, dir, origin string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "sh", append([]string{"-s", "--", dir, origin}, args...)...)
			cmd.Stdin = strings.NewReader(saveBundleScript)
			cmd.Dir = dir
			cmd.Env = f.env
			return cmd.CombinedOutput()
		},
		remote: func(ghrepo.Repository) string { return f.origin },
		gitEnv: f.env,
		stdout: &out,
		stderr: &errb,
	}.run(context.Background())
	return code, out.String(), errb.String()
}

// daemon is a daemon of project WIDGETS that answers its state, paused by the operator where
// paused is set, its pause waiting on the stops of waitsOn.
func (f *saveFixture) daemon(paused bool, waitsOn ...api.PauseStopView) string {
	f.t.Helper()
	state := api.State{
		Daemon: api.DaemonInfo{Project: "widgets"},
		Settings: api.Settings{Project: "WIDGETS", Runtime: api.RuntimeSettings{Name: "kubernetes",
			Kubernetes: &api.KubernetesSettings{Namespace: "legion-test", Image: "registry.example/worker@sha256:" + strings.Repeat("ab", 32)}}},
	}
	if paused {
		state.Paused = &api.PausedView{ID: 7, Since: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
			By: api.PauseActorView{Kind: "operator"}, Reason: "the cutover", WaitsOn: append([]api.PauseStopView{}, waitsOn...), Held: []api.PauseHeldView{}}
	}
	body, err := json.Marshal(state)
	if err != nil {
		f.t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	f.t.Cleanup(server.Close)
	return server.URL
}

// fakePod is an issue pod whose filesystem is the directory root: its disk is root/legion.
type fakePod struct {
	name, issue, phase, root string
}

func (p *fakePod) clone() string {
	return filepath.Join(p.root, "legion", "repos", "github.com", "acme", "widgets")
}

// asMounted rewrites the two pointers of each of p's working copies, the clone's gitdir record
// and the copy's own .git, to the paths the pod's processes see under /legion, as an issue pod's
// disk holds them. Git in this test's process can no longer use the copies afterwards.
func (p *fakePod) asMounted(t *testing.T) {
	t.Helper()
	records, err := filepath.Glob(filepath.Join(p.clone(), ".git", "worktrees", "*", "gitdir"))
	if err != nil || len(records) == 0 {
		t.Fatalf("pod %s: no worktree record to rewrite (%v)", p.name, err)
	}
	for _, record := range records {
		gitdir, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		pointer := filepath.Join(strings.TrimSpace(string(gitdir)))
		if err := os.WriteFile(record, []byte(strings.TrimPrefix(pointer, p.root)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pointer, []byte("gitdir: "+strings.TrimPrefix(filepath.Dir(record), p.root)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeProjectPods is the project's pods as the command reaches them through kubectl: a list, and
// an exec that runs the command on this machine with every path under /legion moved to the pod's
// own directory, as a kubectl exec into that pod would see it.
type fakeProjectPods struct {
	t     *testing.T
	mu    sync.Mutex
	pods  []*fakePod
	asked []string
	execs int
}

func (f *fakeProjectPods) add(p *fakePod) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pods = append(f.pods, p)
}

// of is the command's reach of the pods of project in namespace, which it records.
func (f *fakeProjectPods) of(namespace, project string) projectPods {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, namespace+"/"+project)
	return f
}

func (f *fakeProjectPods) list(context.Context) ([]projectPod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	listed := make([]projectPod, 0, len(f.pods))
	for _, p := range f.pods {
		listed = append(listed, projectPod{name: p.name, issue: p.issue, phase: p.phase})
	}
	return listed, nil
}

func (f *fakeProjectPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	f.mu.Lock()
	f.execs++
	i := slices.IndexFunc(f.pods, func(p *fakePod) bool { return p.name == pod })
	f.mu.Unlock()
	if i < 0 {
		return fmt.Errorf("pods %q not found", pod)
	}
	p := f.pods[i]
	args := make([]string, len(argv)-1)
	for j, arg := range argv[1:] {
		if arg == "/legion" || strings.HasPrefix(arg, "/legion/") {
			arg = p.root + arg
		}
		args[j] = arg
	}
	cmd := exec.CommandContext(ctx, argv[0], args...)
	cmd.Dir = p.root
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (f *fakeProjectPods) touched() (asked []string, execs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked), f.execs
}

// realDir is dir with its symlinks resolved: the pods' scripts refuse a disk reached through one.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// treeDigest is every entry under root, by its path: its mode, its modification time, and its
// content or the target of its link, so that a run that wrote, touched, added or removed anything
// there reads as a different digest.
func treeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	digest := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%v %d", info.Mode(), info.ModTime().UnixNano())
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			line += " -> " + target
		case info.Mode().IsRegular():
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(content)
			line += " " + hex.EncodeToString(sum[:])
		}
		digest[strings.TrimPrefix(path, root)] = line
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// The two pods of the cutover's own case: WID-1's pod holds a commit origin lacks in its issue's
// working copy and another in a task's, beside a task's clean copy; WID-2's pod holds edits no
// commit took, and a local branch whose commit origin lacks. The command pushes each commit to a
// branch of its own copy, lists each edit to a tracked file and the branch, and changes nothing
// on either disk.
func TestProjectSaveWorkspacesPushesEachCopysUnpushedCommitsAndListsWhatItCannotSave(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)

	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	task := f.commit(f.copyOf(one, "wid-1.impl", "legion/WID-1"), "impl.txt", "a task's work\n")
	f.copyOf(one, "wid-1.docs", "legion/WID-1")
	clean := f.git(one.clone(), "rev-parse", "origin/legion/WID-1")

	two := f.pod("legion-widgets-wid-2", "WID-2")
	edited := f.copyOf(two, "wid-2", "legion/WID-2")
	f.write(edited, "README.md", "widgets, edited\n")
	if err := os.Remove(filepath.Join(edited, "docs", "guide.md")); err != nil {
		t.Fatal(err)
	}
	f.write(edited, "scratch.txt", "an untracked file\n")
	tree := f.git(two.clone(), "rev-parse", "origin/main^{tree}")
	side := f.git(two.clone(), "commit-tree", tree, "-p", "origin/main", "-m", "side work")
	f.git(two.clone(), "branch", "side", side)

	for _, commit := range []string{own, task, side} {
		if f.originHas(commit) {
			t.Fatalf("origin holds %s before the run; the case needs commits only a pod holds", commit)
		}
	}
	one.asMounted(t)
	two.asMounted(t)
	before := map[string]map[string]string{one.name: treeDigest(t, one.root), two.name: treeDigest(t, two.root)}

	// Exit 1: WID-2's pod holds a local branch whose commits origin lacks and no saved copy holds,
	// which the run reports and does not push.
	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	want := strings.Join([]string{
		"legion/WID-1 " + clean,
		"legion/WID-1.cutover-" + saveDate + " " + own,
		"legion/WID-1.cutover-" + saveDate + ".impl " + task,
		"legion/WID-2 " + clean,
	}, "\n")
	if got := f.legionBranches(); got != want {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant:\n%s\nstdout:\n%s", got, want, stdout)
	}
	report := strings.Join([]string{
		"project WIDGETS: paused: pause 7 since 2026-12-14T09:00:00Z by the operator: the cutover; waits on no claim",
		"2 issue pods; each commit origin lacks goes to legion/<KEY>.cutover-" + saveDate,
		"pod legion-widgets-wid-1 (WID-1)",
		"  acme/widgets wid-1 at " + own + ": 1 commit origin lacks, pushed to legion/WID-1.cutover-" + saveDate + " (new branch); no uncommitted change",
		"  acme/widgets wid-1.docs at " + clean + ": nothing origin lacks; no uncommitted change",
		"  acme/widgets wid-1.impl at " + task + ": 1 commit origin lacks, pushed to legion/WID-1.cutover-" + saveDate + ".impl (new branch); no uncommitted change",
		"pod legion-widgets-wid-2 (WID-2)",
		"  acme/widgets wid-2 at " + clean + ": nothing origin lacks; 2 uncommitted changes to tracked files, not saved:",
		"    M README.md",
		"    D docs/guide.md",
		"  acme/widgets branch side at " + side + ": origin lacks it and no saved working copy holds it; not saved",
		"saved 2 working copies to branches; not saved: 2 uncommitted changes in 1 working copy, 1 local branch; failed: 0",
		"",
	}, "\n")
	if stdout != report {
		t.Fatalf("report:\n%s\nwant:\n%s\nstderr:\n%s", stdout, report, stderr)
	}
	for _, p := range []*fakePod{one, two} {
		if after := treeDigest(t, p.root); !maps.Equal(before[p.name], after) {
			t.Fatalf("pod %s's disk changed in the run: %s", p.name, digestChange(before[p.name], after))
		}
	}
	if asked, _ := f.pods.touched(); !slices.Equal(asked, []string{"legion-test/widgets"}) {
		t.Fatalf("the command reached the pods of %v, want the daemon's namespace and project token, legion-test/widgets", asked)
	}
}

// A project that is not paused, or whose pause still waits on a role to stop, is refused: its
// agents can still change what the run would read. The run reads no pod and pushes nothing. The
// same world paused, with no stop left, is the case above.
func TestProjectSaveWorkspacesRefusesAProjectThatIsNotPaused(t *testing.T) {
	t.Parallel()
	for name, paused := range map[string]func(*saveFixture) string{
		"not paused": func(f *saveFixture) string { return f.daemon(false) },
		"its pause waits on a stop": func(f *saveFixture) string {
			return f.daemon(true, api.PauseStopView{Claim: legionclaim.Token("legion-widgets-wid-1-implementer"), Issue: "WID-1", Role: legionclaim.RoleImplementer,
				AskedAt: time.Date(2026, 12, 14, 9, 0, 1, 0, time.UTC)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			one.asMounted(t)
			branches := f.legionBranches()

			code, stdout, stderr := f.run(paused(f))
			if code != 1 || stdout != "" || stderr == "" {
				t.Fatalf("save-workspaces exited %d, stdout %q, stderr %q; want 1, a refusal on stderr alone", code, stdout, stderr)
			}
			if asked, execs := f.pods.touched(); len(asked) != 0 || execs != 0 {
				t.Fatalf("the refused run reached the pods (%v) and ran %d commands in them; want none", asked, execs)
			}
			if got := f.legionBranches(); got != branches || f.originHas(own) {
				t.Fatalf("the refused run pushed: branches\n%s\nwant\n%s", got, branches)
			}
			if entries, err := os.ReadDir(f.work); err != nil || len(entries) != 0 {
				t.Fatalf("the refused run wrote %d entries in its work directory (%v)", len(entries), err)
			}
		})
	}
}

// What the command does not push it says, and it exits 1: a pod that does not run is not read,
// and a commit that changes a workflow is left for a person, because the operator's credential
// can push a workflow the agents' App could not. A copy whose own bookmark on origin is the commit
// jj made of the working copy reads as clean, since its edits are origin's.
func TestProjectSaveWorkspacesReportsWhatItWithholds(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)

	three := f.pod("legion-widgets-wid-3", "WID-3")
	workflow := f.commit(f.copyOf(three, "wid-3", "legion/WID-1"), ".github/workflows/ci.yaml", "on: [push, pull_request]\n")

	four := f.pod("legion-widgets-wid-4", "WID-4")
	seed := filepath.Join(realDir(t, t.TempDir()), "four")
	f.git(filepath.Dir(seed), "clone", "-q", f.origin, seed)
	pushed := f.commit(seed, "four.txt", "the working copy's commit\n")
	f.git(seed, "push", "-q", "origin", "HEAD:refs/heads/legion/WID-4")
	f.git(four.clone(), "fetch", "-q", "origin")
	f.git(four.clone(), "branch", "legion/WID-4", "origin/legion/WID-4")
	copied := f.copyOf(four, "wid-4", "main")
	f.write(copied, "four.txt", "the working copy's commit\n")

	five := f.pod("legion-widgets-wid-5", "WID-5")
	five.phase = "Pending"

	three.asMounted(t)
	four.asMounted(t)
	branches := f.legionBranches()
	mainHead := f.git(f.origin, "rev-parse", "main")

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := f.legionBranches(); got != branches || f.originHas(workflow) {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s", got, branches)
	}
	report := strings.Join([]string{
		"project WIDGETS: paused: pause 7 since 2026-12-14T09:00:00Z by the operator: the cutover; waits on no claim",
		"3 issue pods; each commit origin lacks goes to legion/<KEY>.cutover-" + saveDate,
		"pod legion-widgets-wid-3 (WID-3)",
		"  acme/widgets wid-3 at " + workflow + ": 1 commit origin lacks, not pushed: its commits change .github/workflows/ci.yaml, which the agents' App may not push, so read them and push them by hand; no uncommitted change",
		"pod legion-widgets-wid-4 (WID-4)",
		"  acme/widgets wid-4 at " + mainHead + ": nothing origin lacks; no uncommitted change beyond legion/WID-4 at " + pushed + ", which origin holds",
		"pod legion-widgets-wid-5 (WID-5): not read: the pod is Pending, not Running",
		"saved 0 working copies to branches; not saved: 0 uncommitted changes in 0 working copies, 0 local branches; failed: 2",
		"",
	}, "\n")
	if stdout != report {
		t.Fatalf("report:\n%s\nwant:\n%s\nstderr:\n%s", stdout, report, stderr)
	}
}

// digestChange names the first entry two digests disagree on.
func digestChange(before, after map[string]string) string {
	for key, value := range before {
		if other, ok := after[key]; !ok || other != value {
			return fmt.Sprintf("%s was %q, is %q", key, value, other)
		}
	}
	for key, value := range after {
		if _, ok := before[key]; !ok {
			return fmt.Sprintf("%s is new: %q", key, value)
		}
	}
	return "no entry differs"
}
