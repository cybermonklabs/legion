package main

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// saveDate is the date every run of these tests names its branches by.
const saveDate = "20261214"

// saveBearer is the operator bearer the fixture's daemon admits on a state read, as the daemon's
// stateReader admits only a credential of its own.
const saveBearer = "operator-bearer-of-the-save-stand-in"

// saveFixture is the world `legion project save-workspaces` reads in these tests: a daemon that
// answers its state, a bare repository standing in for GitHub's acme/widgets, and the project's
// pods, each a directory that holds the disk its pod mounts at /legion. Its environment names the
// leak guard's fixture rule file, so every push the run makes passes the guard's rule pass.
// remote, where a test sets it, is the stand-in for GitHub of each repository in place of origin;
// gitEnv, the environment of the run's git in place of env; and aroundBundle runs in place of the
// bundle script, which it runs by calling bundle, as another pod's fetch that stored objects
// before the bundle, or a container that wrote in its directory, would act around it.
type saveFixture struct {
	t            *testing.T
	env          []string
	origin       string
	work         string
	pods         *fakeProjectPods
	remote       func(ghrepo.Repository) string
	gitEnv       []string
	aroundBundle func(dir string, bundle func() ([]byte, error)) ([]byte, error)
	// checker is the stand-in check's digest, recorded by the fixture's pods by default.
	check   string
	checker string
	// bearer is what the run presents on its state reads: saveBearer unless a test changes it.
	bearer string
}

func newSaveFixture(t *testing.T) *saveFixture {
	t.Helper()
	return newSaveFixtureOf(t, "sha1")
}

// newSaveFixtureOf is newSaveFixture with a stand-in for GitHub whose objects are of format, as
// git init's --object-format names one.
func newSaveFixtureOf(t *testing.T, format string) *saveFixture {
	t.Helper()
	base := realDir(t, t.TempDir())
	checkDir := t.TempDir()
	check := leakguardtest.Write(t, checkDir, leakguardtest.Passes)
	leakguardtest.Companions(t, checkDir, leakguardtest.Program)
	env := append(fixtureenv.Isolated(t.TempDir()), leakguard.RulesFileVar+"="+leakguardtest.WriteRules(t, t.TempDir()),
		leakguard.CheckVar+"="+check)
	f := &saveFixture{t: t, env: env, origin: filepath.Join(base, "origin.git"), check: check, checker: ghManifestOf(t, check),
		work: realDir(t, t.TempDir()), pods: &fakeProjectPods{t: t}, bearer: saveBearer}
	f.git(base, "init", "-q", "--bare", "--object-format="+format, "-b", "main", f.origin)
	seed := filepath.Join(base, "seed")
	f.git(base, "init", "-q", "--object-format="+format, "-b", "main", seed)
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
	p := &fakePod{name: name, issue: issue, phase: "Running", root: realDir(f.t, f.t.TempDir()), checker: f.checker}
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
	remote := f.remote
	if remote == nil {
		remote = func(ghrepo.Repository) string { return f.origin }
	}
	gitEnv := f.gitEnv
	if gitEnv == nil {
		gitEnv = f.env
	}
	code = workspaceSave{
		daemon:  daemon,
		bearer:  f.bearer,
		workDir: f.work,
		date:    saveDate,
		podsOf:  f.pods.of,
		contain: func(ctx context.Context, _, dir, origin string, args ...string) ([]byte, error) {
			bundle := func() ([]byte, error) {
				cmd := exec.CommandContext(ctx, "sh", append([]string{"-s", "--", dir, origin}, args...)...)
				cmd.Stdin = strings.NewReader(saveBundleScript)
				cmd.Dir = dir
				cmd.Env = f.env
				return cmd.CombinedOutput()
			}
			if f.aroundBundle != nil {
				return f.aroundBundle(dir, bundle)
			}
			return bundle()
		},
		remote: remote,
		gitEnv: gitEnv,
		stdout: &out,
		stderr: &errb,
	}.run(context.Background())
	return code, out.String(), errb.String()
}

// daemon is a daemon of project WIDGETS that answers its state, paused by the operator where
// paused is set, its pause waiting on the stops of waitsOn.
func (f *saveFixture) daemon(paused bool, waitsOn ...api.PauseStopView) string {
	f.t.Helper()
	if !paused {
		return f.daemonAnswering(nil)
	}
	return f.daemonAnswering(operatorPause(7, waitsOn...))
}

// daemonAnswering is a daemon of project WIDGETS whose n-th answer of its state holds pauses[n],
// and the last of pauses once it has given each: nil for a project that runs. Its record of each
// issue WID-1 to WID-9 names acme/widgets. It serves the state only to a read presenting
// saveBearer, and refuses any other with the daemon's 403, counting no answer for it.
func (f *saveFixture) daemonAnswering(pauses ...*api.PausedView) string {
	f.t.Helper()
	issues := map[string]api.Issue{}
	for n := 1; n <= 9; n++ {
		issues[fmt.Sprintf("WID-%d", n)] = api.Issue{Repo: "acme/widgets"}
	}
	bodies := make([][]byte, len(pauses))
	for i, paused := range pauses {
		body, err := json.Marshal(api.State{
			Daemon: api.DaemonInfo{Project: "widgets"},
			Settings: api.Settings{Project: "WIDGETS", Runtime: api.RuntimeSettings{Name: "kubernetes",
				Kubernetes: &api.KubernetesSettings{Namespace: "legion-test", Image: "registry.example/worker@sha256:" + strings.Repeat("ab", 32)}}},
			Issues: issues,
			Paused: paused,
		})
		if err != nil {
			f.t.Fatal(err)
		}
		bodies[i] = body
	}
	var mu sync.Mutex
	answered := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+saveBearer {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"Invalid state read credential"}`))
			return
		}
		mu.Lock()
		body := bodies[min(answered, len(bodies)-1)]
		answered++
		mu.Unlock()
		_, _ = w.Write(body)
	}))
	f.t.Cleanup(server.Close)
	return server.URL
}

// operatorPause is the operator's pause id for the cutover, waiting on the stops of waitsOn.
func operatorPause(id int64, waitsOn ...api.PauseStopView) *api.PausedView {
	return &api.PausedView{ID: id, Since: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
		By: api.PauseActorView{Kind: "operator"}, Reason: "the cutover", WaitsOn: append([]api.PauseStopView{}, waitsOn...), Held: []api.PauseHeldView{}}
}

// fakePod is an issue pod whose filesystem is the directory root: its disk is root/legion.
type fakePod struct {
	name, issue, phase, root string
	claims                   []string
	checker                  string
	checkerErr               string
}

func (p *fakePod) clone() string {
	return filepath.Join(p.root, "legion", "repos", "github.com", "acme", "widgets")
}

// asMounted makes the two pointers of each of p's working copies, a clone's gitdir record and the
// copy's own .git, name what the pod's processes see under /legion, as an issue pod's disk holds
// them, for every clone of p's disk. A record git wrote relative to the record's directory (the
// worker image's jj asks git for worktree.useRelativePaths, which git 2.48 and later honour) names
// the same files under any mount, so it stays as git wrote it. An absolute one is rewritten, and
// git in this test's process can no longer use that copy afterwards.
func (p *fakePod) asMounted(t *testing.T) {
	t.Helper()
	records, err := filepath.Glob(filepath.Join(p.root, "legion", "repos", "github.com", "*", "*", ".git", "worktrees", "*", "gitdir"))
	if err != nil || len(records) == 0 {
		t.Fatalf("pod %s: no worktree record to rewrite (%v)", p.name, err)
	}
	for _, record := range records {
		gitdir, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		pointer := strings.TrimSpace(string(gitdir))
		if !filepath.IsAbs(pointer) {
			continue
		}
		pointer = filepath.Clean(pointer)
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
// own directory, as a kubectl exec into that pod would see it, and the project's kept volumes.
// execs counts the commands run in each pod, by its name; after, where a test sets it, runs once
// each command in a pod has ended, as an agent that still runs there would write while the run
// reads.
type fakeProjectPods struct {
	t     *testing.T
	mu    sync.Mutex
	pods  []*fakePod
	kept  []keptVolume
	asked []string
	execs map[string]int
	after func(pod string, argv []string)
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
		listed = append(listed, projectPod{name: p.name, issue: p.issue, phase: p.phase, claims: p.claims, checker: p.checker, checkerErr: p.checkerErr})
	}
	return listed, nil
}

func (f *fakeProjectPods) keptVolumes(context.Context) ([]keptVolume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.kept), nil
}

func (f *fakeProjectPods) exec(ctx context.Context, pod string, stdin io.Reader, stdout io.Writer, argv ...string) error {
	f.mu.Lock()
	if f.execs == nil {
		f.execs = map[string]int{}
	}
	f.execs[pod]++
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
	err := cmd.Run()
	if f.after != nil {
		f.after(pod, argv)
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// touched is each namespace and project the command reached the pods of, and how many commands
// it ran in each pod, by the pod's name.
func (f *fakeProjectPods) touched() (asked []string, execs map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked), maps.Clone(f.execs)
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
		"  acme/widgets wid-1 at " + own + ": 1 commit origin lacks, pushed to legion/WID-1.cutover-" + saveDate + " (new branch); no uncommitted change to a tracked file",
		"  acme/widgets wid-1.docs at " + clean + ": nothing origin lacks; no uncommitted change to a tracked file",
		"  acme/widgets wid-1.impl at " + task + ": 1 commit origin lacks, pushed to legion/WID-1.cutover-" + saveDate + ".impl (new branch); no uncommitted change to a tracked file",
		"pod legion-widgets-wid-2 (WID-2)",
		"  acme/widgets wid-2 at " + clean + ": nothing origin lacks; 2 uncommitted changes to tracked files, not saved:",
		"    M README.md",
		"    D docs/guide.md",
		"  acme/widgets branch side at " + side + ": origin lacks it and no saved working copy holds it; not saved",
		"saved 2 working copies to branches; not saved: 2 uncommitted changes in 1 working copy, 1 ref or jj head; failed: 0",
		"after the last pod was read, project WIDGETS is still under pause 7, which waits on no claim",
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
// agents can still change what the run would read. The run says which, reads no pod and pushes
// nothing. The same world paused, with no stop left, is the case above.
func TestProjectSaveWorkspacesRefusesAProjectThatIsNotPaused(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]struct {
		daemon func(*saveFixture) string
		reason string
	}{
		"not paused": {
			daemon: func(f *saveFixture) string { return f.daemon(false) },
			reason: "legion project save-workspaces: project WIDGETS is not paused, so its agents can still change the working copies this run would read;",
		},
		"its pause waits on a stop": {
			daemon: func(f *saveFixture) string {
				return f.daemon(true, api.PauseStopView{Claim: legionclaim.Token("legion-widgets-wid-1-implementer"), Issue: "WID-1", Role: legionclaim.RoleImplementer,
					AskedAt: time.Date(2026, 12, 14, 9, 0, 1, 0, time.UTC)})
			},
			reason: "legion project save-workspaces: project WIDGETS is paused, but pause 7 since 2026-12-14T09:00:00Z by the operator: the cutover; waits on 1 claim — " +
				api.ClaimName("WID-1", legionclaim.RoleImplementer, legionclaim.Token("legion-widgets-wid-1-implementer")) + ", and those agents can still change their working copies;",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			one.asMounted(t)
			branches := f.legionBranches()

			code, stdout, stderr := f.run(refused.daemon(f))
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, refused.reason) || !strings.HasSuffix(stderr, " Nothing was read or pushed.\n") {
				t.Fatalf("save-workspaces exited %d, stdout %q, stderr %q; want 1, and on stderr alone the refusal %q", code, stdout, stderr, refused.reason)
			}
			if asked, execs := f.pods.touched(); len(asked) != 0 || len(execs) != 0 {
				t.Fatalf("the refused run reached the pods (%v) and ran commands in them (%v); want none", asked, execs)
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

// The run reads the daemon's state with the operator's bearer, which every state read presents:
// without it, or with another, the daemon refuses the read, and the run says so, reads no pod and
// pushes nothing. The same world with the bearer is the case above, which reads the state twice.
func TestProjectSaveWorkspacesPresentsTheOperatorBearer(t *testing.T) {
	t.Parallel()
	for name, bearer := range map[string]string{"no bearer": "", "another bearer": "a-bearer-the-daemon-never-issued"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			f.bearer = bearer
			one := f.pod("legion-widgets-wid-1", "WID-1")
			own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			one.asMounted(t)
			branches := f.legionBranches()

			code, stdout, stderr := f.run(f.daemon(true))
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "legion project save-workspaces: ") || !strings.Contains(stderr, "/legion/v1/state answered 403: ") {
				t.Fatalf("save-workspaces exited %d, stdout %q, stderr %q; want 1 and the daemon's 403 on the state read", code, stdout, stderr)
			}
			if bearer != "" && strings.Contains(stderr, bearer) {
				t.Fatalf("the refusal %q prints the bearer the run presented", stderr)
			}
			if asked, execs := f.pods.touched(); len(asked) != 0 || len(execs) != 0 {
				t.Fatalf("the refused run reached the pods (%v) and ran commands in them (%v); want none", asked, execs)
			}
			if got := f.legionBranches(); got != branches || f.originHas(own) {
				t.Fatalf("the refused run pushed: branches\n%s\nwant\n%s", got, branches)
			}
		})
	}
}

// What the command does not push it says, and it exits 1: a pod that does not run is not read,
// and no command runs in it, and a commit that changes a workflow is left for a person, because
// the operator's credential can push a workflow the agents' App could not. A copy whose own
// bookmark on origin is the commit jj made of the working copy reads as clean, since its edits are
// origin's.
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
		"  acme/widgets wid-3 at " + workflow + ": 1 commit origin lacks, not pushed: its commits change .github/workflows/ci.yaml, which the agents' App may not push, so read them and push them by hand; no uncommitted change to a tracked file",
		"pod legion-widgets-wid-4 (WID-4)",
		"  acme/widgets wid-4 at " + mainHead + ": nothing origin lacks; no uncommitted change to a tracked file (a file that matches legion/WID-4 at " + pushed + ", which origin holds, counts as saved)",
		"pod legion-widgets-wid-5 (WID-5): not read: the pod is Pending, not Running",
		"saved 0 working copies to branches; not saved: 0 uncommitted changes in 0 working copies, 0 refs or jj heads; failed: 2",
		"after the last pod was read, project WIDGETS is still under pause 7, which waits on no claim",
		"",
	}, "\n")
	if stdout != report {
		t.Fatalf("report:\n%s\nwant:\n%s\nstderr:\n%s", stdout, report, stderr)
	}
	if _, execs := f.pods.touched(); execs[five.name] != 0 {
		t.Fatalf("the run ran %d commands in pod %s, which is %s; want none", execs[five.name], five.name, five.phase)
	}
}

// A merge is read by its own diff against its first parent: a copy whose commit merges a side
// branch of origin that changed a workflow brings that change into the copy's branch, though the
// side commit itself is origin's, so the merge is withheld as a direct workflow commit is.
func TestProjectSaveWorkspacesWithholdsAMergeThatBringsInAWorkflowChange(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	side := filepath.Join(realDir(t, t.TempDir()), "side")
	f.git(filepath.Dir(side), "clone", "-q", f.origin, side)
	f.commit(side, ".github/workflows/ci.yaml", "on: [push, workflow_dispatch]\n")
	f.git(side, "push", "-q", "origin", "HEAD:refs/heads/side")

	three := f.pod("legion-widgets-wid-3", "WID-3")
	copied := f.copyOf(three, "wid-3", "main")
	f.git(copied, "merge", "-q", "--no-ff", "-m", "merge the side branch", "origin/side")
	merge := f.git(copied, "rev-parse", "HEAD")
	if f.originHas(merge) {
		t.Fatalf("origin holds the merge %s before the run; the case needs a merge only the pod holds", merge)
	}
	three.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := f.legionBranches(); got != branches || f.originHas(merge) {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s\nstdout:\n%s", got, branches, stdout)
	}
	line := "  acme/widgets wid-3 at " + merge + ": 1 commit origin lacks, not pushed: its commits change .github/workflows/ci.yaml, which the agents' App may not push, so read them and push them by hand; no uncommitted change to a tracked file"
	if !hasLine(stdout, line) {
		t.Fatalf("report:\n%s\nwant the line:\n%s\nstderr:\n%s", stdout, line, stderr)
	}
}

// A working copy whose .git pointer is gone, while its git worktree record still names its
// directory and the directory holds its files, is compared as any other: the edit to a tracked
// file is listed, and the copy is not reported as a directory that is gone.
func TestProjectSaveWorkspacesListsTheEditsOfACopyWhoseGitPointerIsGone(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	five := f.pod("legion-widgets-wid-5", "WID-5")
	copied := f.copyOf(five, "wid-5", "main")
	clean := f.git(copied, "rev-parse", "HEAD")
	f.write(copied, "README.md", "widgets, edited\n")
	five.asMounted(t)
	if err := os.Remove(filepath.Join(copied, ".git")); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := f.run(f.daemon(true))
	lines := []string{
		"  acme/widgets wid-5 at " + clean + ": nothing origin lacks; 1 uncommitted change to a tracked file, not saved:",
		"    M README.md",
	}
	if !strings.Contains(stdout, "\n"+strings.Join(lines, "\n")+"\n") {
		t.Fatalf("save-workspaces exited %d; report:\n%s\nwant the lines:\n%s\nstderr:\n%s", code, stdout, strings.Join(lines, "\n"), stderr)
	}
}

// A copy whose own bookmark on origin is a child of its HEAD is compared with HEAD as well as the
// child: a file as HEAD holds it is clean though the child changed it, and an edit to a file the
// child deleted is listed, since neither commit holds the file as the copy does.
func TestProjectSaveWorkspacesComparesACopyWithItsHeadAndItsBookmarksChild(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	seed := filepath.Join(realDir(t, t.TempDir()), "six")
	f.git(filepath.Dir(seed), "clone", "-q", f.origin, seed)
	f.write(seed, "README.md", "widgets, as the bookmark has them\n")
	f.git(seed, "rm", "-q", "docs/guide.md")
	f.git(seed, "commit", "-q", "-am", "the bookmark's child")
	child := f.git(seed, "rev-parse", "HEAD")
	f.git(seed, "push", "-q", "origin", "HEAD:refs/heads/legion/WID-6")

	six := f.pod("legion-widgets-wid-6", "WID-6")
	f.git(six.clone(), "fetch", "-q", "origin")
	f.git(six.clone(), "branch", "legion/WID-6", "origin/legion/WID-6")
	copied := f.copyOf(six, "wid-6", "main")
	head := f.git(copied, "rev-parse", "HEAD")
	f.write(copied, "docs/guide.md", "how to use widgets, edited\n")
	six.asMounted(t)

	_, stdout, stderr := f.run(f.daemon(true))
	lines := []string{
		"  acme/widgets wid-6 at " + head + ": nothing origin lacks; 1 uncommitted change to a tracked file (a file that matches legion/WID-6 at " + child + ", which origin holds, counts as saved), not saved:",
		"    M docs/guide.md",
	}
	if !strings.Contains(stdout, "\n"+strings.Join(lines, "\n")+"\n") {
		t.Fatalf("report:\n%s\nwant the lines:\n%s\nstderr:\n%s", stdout, strings.Join(lines, "\n"), stderr)
	}
}

// legion/WID-1.cutover-<date> is also the branch of a task of WID-1 whose slug is
// cutover-<date>. Where origin already holds it, at a tip no run in this work directory pushed,
// the run refuses the copy and leaves the branch where it is, though a fast-forward would move it.
func TestProjectSaveWorkspacesLeavesABranchNoRunOfItsWorkDirectoryPushed(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	branch := "legion/WID-1.cutover-" + saveDate
	clean := f.git(f.origin, "rev-parse", "legion/WID-1")
	f.git(f.origin, "update-ref", "refs/heads/"+branch, clean)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	one.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := f.legionBranches(); got != branches || f.originHas(own) {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s\nstdout:\n%s", got, branches, stdout)
	}
	line := "  acme/widgets wid-1 at " + own + ": 1 commit origin lacks, not pushed: origin already holds " + branch + " at " + clean +
		", which no run in this work directory pushed: it can be the branch of a task of that slug, so push the commits by hand to a branch of another name; no uncommitted change to a tracked file"
	if !hasLine(stdout, line) {
		t.Fatalf("report:\n%s\nwant the line:\n%s\nstderr:\n%s", stdout, line, stderr)
	}
}

// A branch origin did not hold when the run fetched it, and holds by the push, is one the run did
// not make: the push only creates the branch, so it is refused and the branch stays where its
// maker put it.
func TestProjectSaveWorkspacesLeavesABranchOriginMadeSinceItsFetch(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	branch := "legion/WID-1.cutover-" + saveDate
	clean := f.git(f.origin, "rev-parse", "legion/WID-1")
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	one.asMounted(t)
	var made sync.Once
	f.pods.after = func(_ string, argv []string) {
		if len(argv) < 3 || argv[2] != podObjectsScript {
			return
		}
		made.Do(func() {
			cmd := exec.Command("git", "update-ref", "refs/heads/"+branch, clean)
			cmd.Dir, cmd.Env = f.origin, f.env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("make %s on origin: %v: %s", branch, err, out)
			}
		})
	}

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := f.git(f.origin, "rev-parse", branch); got != clean {
		t.Fatalf("origin's %s is at %s after the run, want it left at %s\nstdout:\n%s", branch, got, clean, stdout)
	}
	prefix := "  acme/widgets wid-1 at " + own + ": 1 commit origin lacks, not pushed to " + branch + ": origin refused the push to " + branch + ": "
	if !slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool { return strings.HasPrefix(line, prefix) }) {
		t.Fatalf("report:\n%s\nwant a line that begins:\n%s\nstderr:\n%s", stdout, prefix, stderr)
	}
}

// A run moves a branch only from a tip a run in its work directory pushed: the same world run
// again finds the branch already holds the copy's commit and moves nothing, and a later commit of
// the copy is a fast-forward from that tip.
func TestProjectSaveWorkspacesMovesOnlyABranchItsWorkDirectoryPushed(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	branch := "legion/WID-1.cutover-" + saveDate
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	one.asMounted(t)
	daemon := f.daemon(true)

	for i, want := range []string{
		"1 commit origin lacks, pushed to " + branch + " (new branch); no uncommitted change to a tracked file",
		"1 commit that only " + branch + " holds on origin: the branch already held it; no uncommitted change to a tracked file",
	} {
		code, stdout, stderr := f.run(daemon)
		line := "  acme/widgets wid-1 at " + own + ": " + want
		if code != 0 || !hasLine(stdout, line) {
			t.Fatalf("run %d exited %d, want 0; report:\n%s\nwant the line:\n%s\nstderr:\n%s", i+1, code, stdout, line, stderr)
		}
		if got := f.git(f.origin, "rev-parse", branch); got != own {
			t.Fatalf("origin's %s is at %s after run %d, want %s", branch, got, i+1, own)
		}
	}

	later := f.git(one.clone(), "commit-tree", own+"^{tree}", "-p", own, "-m", "more of the issue's work")
	f.write(filepath.Join(one.clone(), ".git", "worktrees", "wid-1"), "HEAD", later+"\n")
	code, stdout, stderr := f.run(daemon)
	line := "  acme/widgets wid-1 at " + later + ": 2 commits origin lacks, pushed to " + branch + " (fast-forward); no uncommitted change to a tracked file"
	if code != 0 || !hasLine(stdout, line) {
		t.Fatalf("the run after a later commit exited %d, want 0; report:\n%s\nwant the line:\n%s\nstderr:\n%s", code, stdout, line, stderr)
	}
	if got := f.git(f.origin, "rev-parse", branch); got != later {
		t.Fatalf("origin's %s is at %s after the later commit's run, want %s", branch, got, later)
	}
}

// A commit of a pod that is no well-formed git object, here one whose author line names no
// email, is refused by git's check of each object the pod's commits bring (git index-pack
// --strict), on any version of git: a fetch of a bundle checks its objects only from git 2.46. The
// copy is not pushed, and the report names the check's refusal.
func TestProjectSaveWorkspacesRefusesAMalformedObjectOfAPod(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	f.copyOf(one, "wid-1", "legion/WID-1")
	parent := f.git(one.clone(), "rev-parse", "origin/legion/WID-1")
	scratch := t.TempDir()
	f.write(scratch, "commit", "tree "+f.git(one.clone(), "rev-parse", parent+"^{tree}")+"\nparent "+parent+
		"\nauthor a role 1765702800 +0000\ncommitter a role <role@example.com> 1765702800 +0000\n\nan author with no email\n")
	bad := f.git(one.clone(), "hash-object", "--literally", "-t", "commit", "-w", filepath.Join(scratch, "commit"))
	f.write(filepath.Join(one.clone(), ".git", "worktrees", "wid-1"), "HEAD", bad+"\n")
	one.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 {
		t.Fatalf("save-workspaces exited %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := f.legionBranches(); got != branches || f.originHas(bad) {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged, and origin without %s:\n%s\nstdout:\n%s", got, bad, branches, stdout)
	}
	prefix := "  acme/widgets wid-1 at " + bad + ": not read: "
	if !slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool {
		return strings.HasPrefix(line, prefix) && strings.Contains(line, "index-pack") && strings.Contains(line, "missingEmail")
	}) {
		t.Fatalf("report:\n%s\nwant a line that begins %q and names index-pack's refusal, missingEmail\nstderr:\n%s", stdout, prefix, stderr)
	}
}

// The header of the bundle the container makes is read before git stores any of its objects: a v2
// or v3 signature, v3's object format alone of the capabilities, prerequisites, then the ref of
// each head the run asked for, by its number, at that head, once at most, then a blank line before
// the pack. A head it names no ref of is one origin's clone held when the bundle was made, which
// fetchBundle checks once the pack is stored. A header of any other shape is refused, and the
// refusal names what it found.
func TestProjectSaveWorkspacesRefusesABundleHeaderOfAnotherShape(t *testing.T) {
	t.Parallel()
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	base := "-" + strings.Repeat("0", 40) + " the commit both heads build on\n"
	heads := one + " refs/save/0\n" + two + " refs/save/1\n"
	for name, c := range map[string]struct{ header, refusal string }{
		"a v2 bundle":                  {header: "# v2 git bundle\n" + base + heads + "\n"},
		"a v3 bundle of sha1":          {header: "# v3 git bundle\n@object-format=sha1\n" + base + heads + "\n"},
		"heads in another order":       {header: "# v2 git bundle\n" + two + " refs/save/1\n" + one + " refs/save/0\n\n"},
		"a long prerequisite subject":  {header: "# v2 git bundle\n-" + strings.Repeat("0", 40) + " " + strings.Repeat("s", 200<<10) + "\n" + heads + "\n"},
		"another signature":            {header: "# v4 git bundle\n" + heads + "\n", refusal: `"# v4 git bundle"`},
		"another object format":        {header: "# v3 git bundle\n@object-format=sha256\n" + heads + "\n", refusal: "sha256"},
		"a filter":                     {header: "# v3 git bundle\n@filter=blob:none\n" + heads + "\n", refusal: `"@filter=blob:none"`},
		"a capability in a v2 bundle":  {header: "# v2 git bundle\n@object-format=sha1\n" + heads + "\n", refusal: `"@object-format=sha1"`},
		"a short object id":            {header: "# v2 git bundle\n" + one[:39] + " refs/save/0\n" + two + " refs/save/1\n\n", refusal: one[:39]},
		"a ref of another name":        {header: "# v2 git bundle\n" + one + " refs/heads/main\n" + two + " refs/save/1\n\n", refusal: "refs/heads/main"},
		"a head at another commit":     {header: "# v2 git bundle\n" + two + " refs/save/0\n" + two + " refs/save/1\n\n", refusal: "refs/save/0 at " + two},
		"a head twice":                 {header: "# v2 git bundle\n" + heads + one + " refs/save/0\n\n", refusal: "twice"},
		"a head origin's clone held":   {header: "# v2 git bundle\n" + one + " refs/save/0\n\n"},
		"a prerequisite after a ref":   {header: "# v2 git bundle\n" + heads + base + "\n", refusal: "-" + strings.Repeat("0", 40)},
		"a header with no blank line":  {header: "# v2 git bundle\n" + heads, refusal: "ends"},
		"a ref line longer than a ref": {header: "# v2 git bundle\n" + one + " refs/save/0" + strings.Repeat("x", 200<<10) + "\n" + two + " refs/save/1\n\n", refusal: "longer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := bufio.NewReader(strings.NewReader(c.header + "PACK"))
			err := readBundleHeader(r, "sha1", []string{one, two})
			if c.refusal == "" {
				rest, _ := io.ReadAll(r)
				if err != nil || string(rest) != "PACK" {
					t.Fatalf("readBundleHeader answered %v and left %.40q unread; want no refusal, and the pack alone unread", err, rest)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.refusal) {
				t.Fatalf("readBundleHeader answered %v; want a refusal that names %.80q", err, c.refusal)
			}
		})
	}
}

// A pod's disk is listed again once its clones are saved, and a pod whose listing changed while
// the run read it, as when an agent the runtime could not stop still runs there, is not read: the
// report names what changed, and the run exits 1.
func TestProjectSaveWorkspacesCountsAPodWhoseDiskChangedWhileItWasReadAsNotRead(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	clean := f.git(one.clone(), "rev-parse", "origin/legion/WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	one.asMounted(t)
	var moved sync.Once
	// podPython sends the listing's script on stdin and its length as the loader's first argument.
	listing := strconv.Itoa(len(podListingScript))
	f.pods.after = func(_ string, argv []string) {
		if len(argv) < 5 || argv[0] != "python3" || argv[4] != listing {
			return
		}
		moved.Do(func() {
			head := filepath.Join(one.clone(), ".git", "worktrees", "wid-1", "HEAD")
			if err := os.WriteFile(head, []byte(clean+"\n"), 0o644); err != nil {
				t.Errorf("move the copy's HEAD: %v", err)
			}
		})
	}

	code, stdout, stderr := f.run(f.daemon(true))
	line := "  not read: its disk changed while the run read it, so an agent may still run there: acme/widgets worktree wid-1's HEAD was " + own + ", and is " + clean
	if code != 1 || !hasLine(stdout, line) {
		t.Fatalf("save-workspaces exited %d, want 1; report:\n%s\nwant the line:\n%s\nstderr:\n%s", code, stdout, line, stderr)
	}
}

// The daemon's state is read again once every pod is read, and the report's last line says
// whether the pause the run began under still stands, waiting on no claim. A project resumed,
// paused again under another pause, or whose pause waits on a claim by then is one whose agents
// may have changed a working copy after the run read it, and the run exits 1.
func TestProjectSaveWorkspacesReadsThePauseAgainOnceEveryPodIsRead(t *testing.T) {
	t.Parallel()
	stop := api.PauseStopView{Claim: legionclaim.Token("legion-widgets-wid-1-implementer"), Issue: "WID-1", Role: legionclaim.RoleImplementer,
		AskedAt: time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)}
	for name, c := range map[string]struct {
		after *api.PausedView
		code  int
		line  string
	}{
		"held": {after: operatorPause(7), code: 0,
			line: "after the last pod was read, project WIDGETS is still under pause 7, which waits on no claim"},
		"resumed": {after: nil, code: 1,
			line: "after the last pod was read, project WIDGETS is no longer paused, so an agent may have changed a working copy the run had read; pause it and run this again"},
		"paused again": {after: operatorPause(8), code: 1,
			line: "after the last pod was read, project WIDGETS is under pause 8, not pause 7, so it ran between them and an agent may have changed a working copy the run had read; run this again"},
		"waits on a claim": {after: operatorPause(7, stop), code: 1,
			line: "after the last pod was read, project WIDGETS is under pause 7 since 2026-12-14T09:00:00Z by the operator: the cutover; waits on 1 claim — " +
				api.ClaimName("WID-1", legionclaim.RoleImplementer, stop.Claim) + ", so an agent may have changed a working copy the run had read; run this again once the pause waits on no claim"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			one.asMounted(t)

			code, stdout, stderr := f.run(f.daemonAnswering(operatorPause(7), c.after))
			lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
			if code != c.code || lines[len(lines)-1] != c.line {
				t.Fatalf("save-workspaces exited %d, want %d; report:\n%s\nwant its last line:\n%s\nstderr:\n%s", code, c.code, stdout, c.line, stderr)
			}
		})
	}
}

// hasLine reports whether report holds line as one of its lines.
func hasLine(report, line string) bool {
	return slices.Contains(strings.Split(report, "\n"), line)
}

// Each file a comparison lists is a line of the report and counts in its totals, whatever its
// status: a file the index added (A), an unmerged path (U), and a path the comparison could not
// read (?), with why. A copy with a path of the last kind is not read, and the run exits 1.
func TestProjectSaveWorkspacesCountsACopyWithAPathItCouldNotCompareAsNotRead(t *testing.T) {
	t.Parallel()
	widgets := ghrepo.MustParse("acme/widgets")
	head := strings.Repeat("a", 40)
	pods := []podSave{{
		pod: projectPod{name: "legion-widgets-wid-1", issue: "WID-1", phase: "Running"},
		clones: []cloneSave{{repo: widgets, copies: []copySave{
			{repo: widgets, name: "wid-1", head: head, changes: []fileChange{{status: 'A', path: "added.txt"}, {status: 'U', path: "both.txt"}}},
			{repo: widgets, name: "wid-1.impl", part: "impl", head: head, changes: []fileChange{
				{status: 'M', path: "README.md"},
				{status: '?', path: "vendor/lib", reason: "a submodule, which the run does not read"},
				{status: '?', path: "odd\x1bname", reason: "its directory could not be read: \a"},
			}},
		}}},
	}}
	project := savedProject{key: "WIDGETS", paused: &api.PausedView{ID: 7, Since: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
		By: api.PauseActorView{Kind: "operator"}, Reason: "the cutover"}}

	var out strings.Builder
	code := printSaveReport(&out, project, saveDate, pods, keptRead{})
	report := strings.Join([]string{
		"project WIDGETS: paused: pause 7 since 2026-12-14T09:00:00Z by the operator: the cutover; waits on no claim",
		"1 issue pod; each commit origin lacks goes to legion/<KEY>.cutover-" + saveDate,
		"pod legion-widgets-wid-1 (WID-1)",
		"  acme/widgets wid-1 at " + head + ": nothing origin lacks; 2 uncommitted changes to tracked files, not saved:",
		"    A added.txt",
		"    U both.txt",
		"  acme/widgets wid-1.impl at " + head + ": nothing origin lacks; 1 uncommitted change to a tracked file and 2 paths the run could not compare, not saved:",
		"    M README.md",
		"    ? vendor/lib: a submodule, which the run does not read",
		`    ? odd\x1bname: its directory could not be read: \a`,
		"saved 0 working copies to branches; not saved: 5 uncommitted changes in 2 working copies, 0 refs or jj heads; failed: 1",
		"",
	}, "\n")
	if code != 1 || out.String() != report {
		t.Fatalf("printSaveReport answered %d, want 1; report:\n%s\nwant:\n%s", code, out.String(), report)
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

// A clone of SHA-256 objects is saved as a clone of SHA-1 objects is: the work directory's clone of
// origin takes origin's object format, and so does the container's bundle of the pod's commits.
func TestProjectSaveWorkspacesSavesTheCommitsOfASHA256Clone(t *testing.T) {
	t.Parallel()
	f := newSaveFixtureOf(t, "sha256")
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	if len(own) != 64 {
		t.Fatalf("the fixture's commit %s is no SHA-256 id", own)
	}
	one.asMounted(t)

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 0,
		"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file")
	if got := f.git(f.origin, "rev-parse", "legion/WID-1.cutover-"+saveDate); got != own {
		t.Fatalf("origin's legion/WID-1.cutover-%s is at %s after the run, want %s", saveDate, got, own)
	}
}

// A git under safe.bareRepository=explicit, as an operator's configuration can set it, refuses a
// bare repository it finds by its working directory alone. The run names its clone of origin to
// each git it runs there, the leak guard's included, and saves as any other run.
func TestProjectSaveWorkspacesNamesItsCloneToAGitThatFindsNoBareRepositoryItself(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	f.gitEnv = append(slices.Clip(f.env), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.bareRepository", "GIT_CONFIG_VALUE_0=explicit")
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	one.asMounted(t)

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 0,
		"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file")
}

// The container writes in the directory where the run keeps a pod's archive of objects and its
// bundle, so the run follows nothing the container can have left there: an archive path that is a
// link is replaced, never written through, and a bundle that is a link or a FIFO is not read, so
// no file a link names reaches the report and no open waits for a writer.
func TestProjectSaveWorkspacesFollowsNothingTheContainerLeft(t *testing.T) {
	t.Parallel()
	t.Run("an archive that is a link", func(t *testing.T) {
		t.Parallel()
		f := newSaveFixture(t)
		one := f.pod("legion-widgets-wid-1", "WID-1")
		own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
		one.asMounted(t)
		victim := filepath.Join(realDir(t, t.TempDir()), "victim")
		f.write(filepath.Dir(victim), "victim", "a file the run must not write\n")
		dir := filepath.Join(f.work, "pods", one.name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(dir, "acme.widgets-objects.tar")); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := f.run(f.daemon(true))
		if got, err := os.ReadFile(victim); err != nil || string(got) != "a file the run must not write\n" {
			t.Fatalf("the file the archive's link named holds %.80q (%v) after the run; want it as it was", got, err)
		}
		wantLines(t, code, stdout, stderr, 0,
			"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file")
	})
	for name, plant := range map[string]func(t *testing.T, bundle, secret string){
		"a bundle that is a link": func(t *testing.T, bundle, secret string) {
			if err := os.Symlink(secret, bundle); err != nil {
				t.Errorf("link the bundle's path to %s: %v", secret, err)
			}
		},
		"a bundle that is a FIFO": func(t *testing.T, bundle, _ string) {
			if err := syscall.Mkfifo(bundle, 0o600); err != nil {
				t.Errorf("make a FIFO at the bundle's path: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			one.asMounted(t)
			secret := filepath.Join(realDir(t, t.TempDir()), "secret")
			f.write(filepath.Dir(secret), "secret", "a secret first line\n")
			f.aroundBundle = func(dir string, bundle func() ([]byte, error)) ([]byte, error) {
				out, err := bundle()
				path := filepath.Join(dir, "acme.widgets.bundle")
				if removed := os.Remove(path); removed != nil {
					t.Errorf("remove the bundle the script made: %v", removed)
				}
				plant(t, path, secret)
				return out, err
			}
			daemon := f.daemon(true)

			var code int
			var stdout, stderr string
			done := make(chan struct{})
			go func() {
				defer close(done)
				code, stdout, stderr = f.run(daemon)
			}()
			select {
			case <-done:
			case <-time.After(time.Minute):
				t.Fatal("the run had not ended a minute after it began: it waits on what the container left at the bundle's path")
			}
			prefix := "  acme/widgets wid-1 at " + own + ": not read: "
			if code != 1 || !slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool { return strings.HasPrefix(line, prefix) }) ||
				strings.Contains(stdout, "a secret first line") || f.originHas(own) {
				t.Fatalf("save-workspaces exited %d, want 1; report:\n%s\nwant a line that begins %q, no line of the file the link named, and origin without %s\nstderr:\n%s",
					code, stdout, prefix, own, stderr)
			}
		})
	}
}
