package shim_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The adoption of a step of a task whose branch is not the issue's runs in that task's working
// copy, beside the issue's own, and makes it first when it is not there: a workspace of the
// pod's clone on the task's branch as origin has it, whose working copy then carries the frame's
// identity. The issue's own working copy is left as it was, so no task's commits land in another
// task's working copy. Each working copy the shim makes is warmed for CodeGraph. A first give of
// a slug and a later give of one alike: the part after the key is read whole.
func TestTheAdoptionOfATasksBranchMakesItsWorkingCopy(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	warmed := &warmedDirs{}
	p := pod.shim(t, warmed.record)

	for _, branch := range []string{"legion/INFRA-1.d", "legion/INFRA-1.b.2"} {
		got := pod.adopt(t, p, branch)
		if !got.OK {
			t.Fatalf("the adoption of %s answered %#v", branch, got)
		}
		dir, err := workspace.TaskDir(pod.issue, branch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the adoption of %s made no working copy at %s: %v", branch, dir, err)
		}
		if author := pod.jj(t, dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "author.email()"); author != adoptEmail {
			t.Fatalf("the working copy of %s is authored by %q, want the frame's %s", branch, author, adoptEmail)
		}
		if parent := pod.jj(t, dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "commit_id"); parent != pod.heads[branch] {
			t.Fatalf("the working copy of %s starts at %s, want the branch's head on origin %s", branch, parent, pod.heads[branch])
		}
		warmed.require(t, dir)
	}
	if author := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "author.email()"); author != pod.email {
		t.Fatalf("the issue's own working copy is authored by %q after the adoptions of two tasks' steps, want %q as it was", author, pod.email)
	}
}

// A reviewer's adoption of a step of a task whose branch is not the issue's runs in that task's
// working copy beside the issue working copy LEGION_WORKSPACE names, as every role's adoption
// does, wherever the shim's own process stands. Here it stands in the issue working copy of an
// unrelated clone: the layout of the same repository, issue key and task branch under a state
// directory of its own, with that branch on its own origin, so a shim that took its workspace
// from the directory it stands in would find a layout it accepts and make the task's working copy
// there. The task's working copy is a workspace of the assigned clone, starts at the branch's head
// on origin and carries the reviewer's identity; the issue's own working copy is left as it was;
// and so are the unrelated clone and the directory of its working copies, its issue's included. A
// first give of a slug and a later give of one alike. Control: an openWorkspace that reads the
// process's current directory in place of LEGION_WORKSPACE makes the task's working copy, and its
// lock, beside the unrelated issue working copy, and the test fails on that change.
func TestReviewerTaskAdoptionUsesAssignedIssueWorkspaceInsteadOfCurrentClone(t *testing.T) {
	testbin.RequireJJFilters(t)
	const (
		reviewUser  = "legion-reviewer[bot]"
		reviewEmail = "reviewer@example.test"
		// commit is the issue working copy's commit as the clone records it, and its author.
		commit = `commit_id ++ " " ++ author.email()`
	)
	for _, tc := range []struct{ name, branch string }{
		{"a first give", "legion/INFRA-1.d"},
		{"a later give", "legion/INFRA-1.b.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each layout sets the process's own environment, which ProvisionTask's git and jj run
			// under, so the unrelated pod is laid out first and the assigned pod's is the one kept.
			unrelated := newTaskPod(t)
			assigned := newTaskPod(t)
			copies := filepath.Dir(unrelated.issue)
			issueAt := assigned.jj(t, assigned.issue, "log", "-R", assigned.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", commit)
			cloneWas, copiesWas, issueWas := treeOf(t, unrelated.clone), treeOf(t, copies), treeOf(t, assigned.issue)
			t.Chdir(unrelated.issue)

			got := assigned.adoptAs(t, assigned.shim(t, nil), tc.branch, reviewUser, reviewEmail)
			// What must not change is read before the answer, so a working copy made where the
			// shim stands fails here whatever the adoption answered.
			requireUnchanged(t, "the working copies of the clone the shim stands in", copies, copiesWas)
			requireUnchanged(t, "the clone the shim stands in", unrelated.clone, cloneWas)
			if !got.OK {
				t.Fatalf("the reviewer's adoption of %s answered %#v", tc.branch, got)
			}
			dir, err := workspace.TaskDir(assigned.issue, tc.branch)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("the reviewer's adoption of %s made no working copy at %s, beside the assigned issue working copy: %v", tc.branch, dir, err)
			}
			listed := assigned.jj(t, assigned.clone, "workspace", "list", "-R", assigned.clone, "--ignore-working-copy", "-T", `name ++ "\n"`)
			if !slices.Contains(strings.Split(listed, "\n"), filepath.Base(dir)) {
				t.Fatalf("the assigned clone's workspaces are %q, want %s, the working copy of %s, among them", listed, filepath.Base(dir), tc.branch)
			}
			if author := assigned.jj(t, dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", `author.name() ++ " <" ++ author.email() ++ ">"`); author != reviewUser+" <"+reviewEmail+">" {
				t.Fatalf("the working copy of %s is authored by %q, want the reviewer's %s <%s>", tc.branch, author, reviewUser, reviewEmail)
			}
			if parent := assigned.jj(t, dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "commit_id"); parent != assigned.heads[tc.branch] {
				t.Fatalf("the working copy of %s starts at %s, want the branch's head on origin %s", tc.branch, parent, assigned.heads[tc.branch])
			}
			if now := assigned.jj(t, assigned.issue, "log", "-R", assigned.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", commit); now != issueAt {
				t.Fatalf("the assigned issue working copy is at %q after the reviewer's adoption of %s, want %q as it was", now, tc.branch, issueAt)
			}
			requireUnchanged(t, "the assigned issue working copy", assigned.issue, issueWas)
		})
	}
}

// A task's working copy whose checkout did not run — registered with no file, as
// workspace.ProvisionLockedTask leaves it when the adoption's budget or a stop of the shim cuts its
// checkout short, since it registers the workspace with no sparse pattern and checks it out after
// — is checked out by the next adoption, which then runs in it: its files are there, and its
// working copy carries the frame's identity.
func TestTheAdoptionChecksOutATasksWorkingCopyWhoseCheckoutDidNotRun(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	const branch = "legion/INFRA-1.d"
	dir, err := workspace.TaskDir(pod.issue, branch)
	if err != nil {
		t.Fatal(err)
	}
	pod.jj(t, pod.clone, "git", "fetch", "--branch", branch)
	pod.jj(t, pod.clone, "bookmark", "track", branch+"@origin")
	pod.jj(t, pod.clone, "workspace", "add", dir, "--name", filepath.Base(dir), "--revision", pod.heads[branch], "--sparse-patterns", "empty")
	if _, err := os.Stat(filepath.Join(dir, "d.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the registered working copy of %s holds d.txt before any adoption (%v), want no file: the row's own premise", branch, err)
	}

	p := pod.shim(t, nil)
	if got := pod.adopt(t, p, branch); !got.OK {
		t.Fatalf("the adoption of %s answered %#v", branch, got)
	}
	for _, file := range []string{"f.txt", "d.txt"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatalf("the working copy of %s holds no %s after the adoption (%v), want its checkout finished", branch, file, err)
		}
	}
	if author := pod.jj(t, dir, "log", "-R", dir, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "author.email()"); author != adoptEmail {
		t.Fatalf("the working copy of %s is authored by %q, want the frame's %s", branch, author, adoptEmail)
	}
}

// A refusal of a foreign branch runs no jj command and neither waits for nor takes the workspace
// lock (.jj/legion-workspace.lock), for the adoption and for the start at the branch alike. Each
// row holds that lock on a workspace directory that has only .jj and starts the shim with a
// recording jj that runs no real binary. A refusal before the lock answers with the branch error,
// never mentions the lock, logs no wait for the lock, and runs no jj command.
//
// Its controls are lockWorkspace taken before workspace.TaskDir in adoptionDir and startsAtBranch
// moved after lockWorkspace in runStartAtBranch (which fail all three rows).
func TestABranchRefusalRunsNoJJAndWaitsForNoWorkspaceLock(t *testing.T) {
	rows := []struct {
		name    string
		start   bool
		branch  string
		wantErr string
	}{
		{name: "adoption of another issue's branch", branch: "legion/OTHER-2.d", wantErr: "is of issue OTHER-2"},
		{name: "start at another issue's branch", start: true, branch: "legion/OTHER-2", wantErr: "this shim starts only its issue's own branch"},
		{name: "start at a task of the shim's own issue", start: true, branch: "legion/INFRA-1.d", wantErr: "this shim starts only its issue's own branch"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			located, err := workspace.Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "INFRA-1")
			if err != nil {
				t.Fatal(err)
			}
			w := podWorkspace{t: t, home: t.TempDir(), dir: located.Dir}
			if err := os.MkdirAll(filepath.Join(w.dir, ".jj"), 0o755); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(w.dir, ".jj", "legion-workspace.lock")
			holdLock(t, lock)
			bin, log := recordingJJ(t, "jj-is-never-run", "")
			p, shim := w.startShim(bin)

			var gotOK bool
			var gotErr string
			if tc.start {
				p.send(t, shimwire.StartAtBranch{
					ID:         "start " + tc.branch,
					Bookmark:   tc.branch,
					Base:       "main",
					MergedHead: strings.Repeat("a", 40),
					TimeoutMs:  commandBudgetMillis(t),
				})
				frame := p.next(t)
				got, ok := frame.(shimwire.StartAtBranchResult)
				if !ok {
					t.Fatalf("the shim answered the start at %s with %#v, want StartAtBranchResult; log:\n%s", tc.branch, frame, shim.log)
				}
				gotOK, gotErr = got.OK, got.Error
			} else {
				p.send(t, shimwire.AdoptWorkingCopy{
					ID:        "adopt " + tc.branch,
					JJUser:    adoptUser,
					JJEmail:   adoptEmail,
					TimeoutMs: commandBudgetMillis(t),
					Branch:    tc.branch,
				})
				frame := p.next(t)
				got, ok := frame.(shimwire.AdoptWorkingCopyResult)
				if !ok {
					t.Fatalf("the shim answered the adoption of %s with %#v, want AdoptWorkingCopyResult; log:\n%s", tc.branch, frame, shim.log)
				}
				gotOK, gotErr = got.OK, got.Error
			}

			if gotOK || !strings.Contains(gotErr, tc.branch) || !strings.Contains(gotErr, tc.wantErr) {
				t.Errorf("the shim answered ok=%v error=%q for %s, want ok=false naming %q and saying %q; log:\n%s",
					gotOK, gotErr, tc.branch, tc.branch, tc.wantErr, shim.log)
			}
			if strings.Contains(gotErr, "was still held") {
				t.Errorf("the shim's refusal %q mentions %q, want a branch refusal before the workspace lock is taken; log:\n%s",
					gotErr, "was still held", shim.log)
			}
			if ran, err := os.ReadFile(log); !os.IsNotExist(err) {
				t.Errorf("jj ran (read %s: %v):\n%s\nwant no jj command to run; log:\n%s", log, err, ran, shim.log)
			}
			if n := shim.log.count("waits for the workspace lock"); n != 0 {
				t.Errorf("the shim's log says %d time(s) that it waits for the workspace lock, want 0; log:\n%s", n, shim.log)
			}
		})
	}
}

// The adoption of a step of the task that holds the issue's own branch — a frame with no branch,
// as every daemon before the branch sent, or one naming legion/<KEY> — runs in LEGION_WORKSPACE as
// it always has, and makes no working copy.
func TestTheAdoptionOfTheIssuesBranchIsTodays(t *testing.T) {
	testbin.RequireJJFilters(t)
	for _, branch := range []string{"", "legion/INFRA-1"} {
		t.Run("branch "+branch, func(t *testing.T) {
			pod := newTaskPod(t)
			p := pod.shim(t, nil)
			if got := pod.adopt(t, p, branch); !got.OK {
				t.Fatalf("the adoption answered %#v", got)
			}
			if author := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "author.email()"); author != adoptEmail {
				t.Fatalf("the issue's own working copy is authored by %q, want the frame's %s", author, adoptEmail)
			}
			pod.requireNoTaskCopy(t)
		})
	}
}

// A frame naming a branch of another issue is refused by name before any command runs, and makes
// nothing: no git or jj is started for it, and no working copy is made beside the issue's.
func TestTheAdoptionRefusesABranchOfAnotherIssue(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	// The shim's git and jj, recording each command they run before they hand it on: first on
	// PATH, where the shim looks them up (openWorkspace, adoptionDir). Each hands the fixture's
	// own tool the PATH past its own directory, so a tool on PATH that is itself a wrapper looking
	// its tool up on PATH never finds this one again.
	record := filepath.Join(t.TempDir(), "commands")
	bin := t.TempDir()
	for _, tool := range []string{"git", "jj"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf '%s\\n' \"" + tool + " $*\" >> '" + record + "'\nPATH=\"${PATH#*:}\" exec '" + path + "' \"$@\"\n"
		if err := testexec.WriteFile(filepath.Join(bin, tool), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	p := pod.shim(t, nil)
	for _, branch := range []string{"legion/OTHER-2", "legion/OTHER-2.d"} {
		got := pod.adopt(t, p, branch)
		t.Run("refusal "+branch, func(t *testing.T) {
			if got.OK || !strings.Contains(got.Error, branch) {
				t.Fatalf("the adoption of another issue's branch %s answered %#v, want a refusal naming it", branch, got)
			}
		})
		t.Run("commands "+branch, func(t *testing.T) {
			if ran := recorded(t, record); ran != "" {
				t.Fatalf("the refused adoption of another issue's branch %s ran\n%swant no git or jj command: the branch is refused before any command", branch, ran)
			}
		})
		t.Run("no copy "+branch, func(t *testing.T) {
			pod.requireNoTaskCopy(t)
		})
	}
}

const (
	adoptUser  = "legion-implementer[bot]"
	adoptEmail = "implementer@example.test"
)

// taskPod is an issue pod as provisioning lays it out (workspace.Location): the shared clone of a
// remote and the issue's working copy, a workspace of it, with the task branches the daemon made
// on the remote when each task started.
type taskPod struct {
	remote, home, clone, issue string
	user, email                string
	heads                      map[string]string
}

func newTaskPod(t *testing.T) *taskPod {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(root, "state")
	pod := &taskPod{remote: filepath.Join(root, "remote"), home: filepath.Join(root, "home"), user: "tester", email: "tester@example.test", heads: map[string]string{}}
	remote, seed := pod.remote, filepath.Join(root, "seed")
	located, err := workspace.Location(state, ghrepo.MustParse("acme/widgets"), "INFRA-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{pod.home, remote, seed, filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// workspace.ProvisionLockedTask runs its jj and git under the process's own environment
	// (workspace's execRunner), so the process reads the fixture's home and identity, as the shim
	// does.
	for _, entry := range append(fixtureenv.Home(pod.home), "JJ_USER="+pod.user, "JJ_EMAIL="+pod.email) {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	// That runner reaches a remote over https alone, and the fixture's remote is a local path, which
	// git reaches over its file transport: the git and jj the shim finds on PATH add that transport,
	// as the tools of the workspace package's own tests do (its testTools).
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is required: %v", tool, err)
		}
		script := "#!/bin/sh\n[ -z \"${GIT_ALLOW_PROTOCOL+set}\" ] || export GIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\"\nexec '" + path + "' \"$@\"\n"
		if err := testexec.WriteFile(filepath.Join(bin, tool), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	pod.git(t, remote, fixturegit.InitBare(remote, "")[1:]...)
	pod.git(t, seed, fixturegit.InitWorkTree(seed, "main")[1:]...)
	if err := os.WriteFile(filepath.Join(seed, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pod.git(t, seed, "add", "-A")
	pod.git(t, seed, "commit", "--quiet", "-m", "one")
	pod.git(t, seed, "push", "--quiet", remote, "main", "main:refs/heads/legion/INFRA-1")
	pod.git(t, root, "clone", "--quiet", "--no-local", remote, located.Clone)
	pod.jj(t, located.Clone, fixturegit.JJInit(located.Clone, true)[1:]...)
	pod.jj(t, located.Clone, "bookmark", "track", "main@origin", "legion/INFRA-1@origin")
	pod.jj(t, located.Clone, "workspace", "add", "--name", filepath.Base(located.Dir), located.Dir)
	pod.clone, pod.issue = located.Clone, located.Dir
	// Each task's branch is made on the remote at its start, after the pod cloned it, with a
	// commit of its own.
	for _, task := range []string{"d", "b.2"} {
		branch := "legion/INFRA-1." + task
		if err := os.WriteFile(filepath.Join(seed, task+".txt"), []byte(task+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pod.git(t, seed, "add", "-A")
		pod.git(t, seed, "commit", "--quiet", "-m", "start "+task)
		pod.git(t, seed, "push", "--quiet", remote, "HEAD:refs/heads/"+branch)
		pod.heads[branch] = pod.git(t, seed, "rev-parse", "HEAD")
	}
	return pod
}

// shim runs a shim whose LEGION_WORKSPACE is the issue's working copy, with warm as its CodeGraph
// warm-up, and answers the daemon's end of its stream.
func (pod *taskPod) shim(t *testing.T, warm func(context.Context, procgroup.Starter, string, time.Time)) *peer {
	t.Helper()
	p, _ := pod.shimAt(t, pod.issue, warm)
	return p
}

// shimAt runs a shim whose LEGION_WORKSPACE is dir, with warm as its CodeGraph warm-up, and
// answers the daemon's end of its stream and the shim, whose log a caller reads.
func (pod *taskPod) shimAt(t *testing.T, dir string, warm func(context.Context, procgroup.Starter, string, time.Time)) (*peer, *running) {
	t.Helper()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(fixtureenv.Isolated(pod.home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+dir)
	cfg.WarmCodegraph = warm
	shim := run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)
	return p, shim
}

// adopt sends one adoption of branch under the fixture's App identity (adoptAs).
func (pod *taskPod) adopt(t *testing.T, p *peer, branch string) shimwire.AdoptWorkingCopyResult {
	t.Helper()
	return pod.adoptAs(t, p, branch, adoptUser, adoptEmail)
}

// adoptAs sends one adoption of branch under the identity user and email name, and answers the
// shim's result (peer.next, which waits as every wait of the test does).
func (pod *taskPod) adoptAs(t *testing.T, p *peer, branch, user, email string) shimwire.AdoptWorkingCopyResult {
	t.Helper()
	p.send(t, shimwire.AdoptWorkingCopy{ID: "adopt " + branch, JJUser: user, JJEmail: email, TimeoutMs: commandBudgetMillis(t), Branch: branch})
	frame := p.next(t)
	got, ok := frame.(shimwire.AdoptWorkingCopyResult)
	if !ok {
		t.Fatalf("the shim answered the adoption of %q with %#v", branch, frame)
	}
	return got
}

// requireNoTaskCopy fails the test unless the issue's working copy is still the only one in its
// directory of workspaces.
func (pod *taskPod) requireNoTaskCopy(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(pod.issue))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(pod.issue) {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("the workspaces beside the issue's are %v, want the issue's alone", names)
	}
}

// requireUnchanged fails the test unless every path under root holds what it held in before
// (treeOf), naming each path added, removed or changed.
func requireUnchanged(t *testing.T, what, root string, before map[string]string) {
	t.Helper()
	after := treeOf(t, root)
	var changed []string
	for rel, was := range before {
		if now, ok := after[rel]; !ok {
			changed = append(changed, "removed "+rel)
		} else if now != was {
			changed = append(changed, "changed "+rel)
		}
	}
	for rel := range after {
		if _, ok := before[rel]; !ok {
			changed = append(changed, "added "+rel)
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		t.Fatalf("%s at %s changed: %s", what, root, strings.Join(changed, ", "))
	}
}

func (pod *taskPod) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"git"}, args...))
}

func (pod *taskPod) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"jj"}, args...))
}

func (pod *taskPod) run(t *testing.T, dir string, args []string) string {
	t.Helper()
	return fixturegit.Isolated(t, pod.home).With(
		"JJ_USER="+pod.user, "JJ_EMAIL="+pod.email,
		"GIT_AUTHOR_NAME="+pod.user, "GIT_AUTHOR_EMAIL="+pod.email,
		"GIT_COMMITTER_NAME="+pod.user, "GIT_COMMITTER_EMAIL="+pod.email,
	).Run(dir, args...)
}

// warmedDirs records each directory a shim's CodeGraph warm-up was started for.
type warmedDirs struct {
	mu   sync.Mutex
	dirs []string
}

func (w *warmedDirs) record(_ context.Context, _ procgroup.Starter, dir string, _ time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dirs = append(w.dirs, dir)
}

// require fails the test unless a warm-up was started for dir exactly once: it waits for the first
// start (testwait.Until), then counts the starts for dir.
func (w *warmedDirs) require(t *testing.T, dir string) {
	t.Helper()
	dirs := testwait.Until(t, "the CodeGraph warm-up to start for "+dir, func() ([]string, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return slices.Clone(w.dirs), slices.Contains(w.dirs, dir)
	})
	if count := len(slices.DeleteFunc(slices.Clone(dirs), func(d string) bool { return d != dir })); count != 1 {
		t.Fatalf("the CodeGraph warm-up was started for %v, want %s once", dirs, dir)
	}
}
