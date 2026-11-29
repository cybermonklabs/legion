package shim_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// This release's shim adopts its issue's own branch alone: a frame that names the branch of a task
// of the issue's plan, a first give of a slug or a later give alike, is refused, and the refusal
// says that the shim adopts only its issue's own branch and that a task's branch is adopted from a
// later release on. The refusal comes before any command runs: with a file in the issue's working
// copy that its role has not snapshotted, the repository's operation log has not moved after the
// refused adoptions, and any jj command run there, a read included, would have snapshotted that file
// and recorded an operation. The shim neither makes the task's working copy nor adopts the issue's
// own in its place: nothing appears beside the issue's working copy, and that working copy keeps its
// author.
//
// The fault it catches is a shim that adopts the issue's working copy for a task's step, as a shim
// that reads no branch does (its control: runAdoption without adoptsBranch, which answers ok and
// authors the issue's working copy with the frame's identity), and a shim that refuses only after
// its first jj read of the working copy (its control: adoptsBranch after describedArgs's read).
func TestTheAdoptionRefusesATasksBranch(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newIssuePod(t)
	p := pod.shim(t)
	// A file the issue's role has not snapshotted yet: any jj command the shim ran in the issue's
	// working copy, a read included, would snapshot it and record an operation.
	if err := os.WriteFile(filepath.Join(pod.issue, "unsnapshotted.txt"), []byte("a role's edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := pod.jj(t, pod.issue, "op", "log", "-R", pod.issue, "--ignore-working-copy", "-n", "1", "--no-graph", "-T", "id")
	for _, branch := range []string{"legion/INFRA-1.d", "legion/INFRA-1.b.2"} {
		got := pod.adopt(t, p, branch)
		if got.OK {
			t.Fatalf("the adoption of %s answered %#v, want a refusal", branch, got)
		}
		for _, want := range []string{branch, "this shim adopts only its issue's own branch", "a task's branch is adopted from a later release on"} {
			if !strings.Contains(got.Error, want) {
				t.Fatalf("the adoption of %s was refused with %q, want it to say %q", branch, got.Error, want)
			}
		}
	}
	if author := pod.jj(t, pod.issue, "log", "-R", pod.issue, "--ignore-working-copy", "-r", "@", "--no-graph", "-T", "author.email()"); author != pod.email {
		t.Fatalf("the issue's own working copy is authored by %q after the refused adoptions of two tasks' branches, want %q as it was", author, pod.email)
	}
	if after := pod.jj(t, pod.issue, "op", "log", "-R", pod.issue, "--ignore-working-copy", "-n", "1", "--no-graph", "-T", "id"); after != before {
		t.Fatalf("the refused adoptions ran a jj command in the issue's working copy: its operation moved from %s to %s, want the refusal before any command runs", before, after)
	}
	pod.requireNoTaskCopy(t)
}

// The adoption of a step of the task that holds the issue's own branch — a frame with no branch,
// as every daemon before the branch sent, or one naming legion/<KEY> — runs in LEGION_WORKSPACE as
// it always has, and makes no working copy.
func TestTheAdoptionOfTheIssuesBranchIsTodays(t *testing.T) {
	testbin.RequireJJFilters(t)
	for _, branch := range []string{"", "legion/INFRA-1"} {
		t.Run("branch "+branch, func(t *testing.T) {
			pod := newIssuePod(t)
			p := pod.shim(t)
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

// A frame naming a branch of another issue is refused by name, and makes nothing.
func TestTheAdoptionRefusesABranchOfAnotherIssue(t *testing.T) {
	testbin.RequireJJFilters(t)
	pod := newIssuePod(t)
	p := pod.shim(t)
	if got := pod.adopt(t, p, "legion/OTHER-2.d"); got.OK || !strings.Contains(got.Error, "legion/OTHER-2.d") {
		t.Fatalf("the adoption of another issue's branch answered %#v, want a refusal naming it", got)
	}
	pod.requireNoTaskCopy(t)
}

const (
	adoptUser  = "legion-implementer[bot]"
	adoptEmail = "implementer@example.test"
)

// issuePod is an issue pod as provisioning lays it out (workspace.Location): the shared clone of a
// remote and the issue's working copy, a workspace of it.
type issuePod struct {
	home, issue string
	user, email string
}

func newIssuePod(t *testing.T) *issuePod {
	t.Helper()
	root := t.TempDir()
	pod := &issuePod{home: filepath.Join(root, "home"), user: "tester", email: "tester@example.test"}
	remote, seed := filepath.Join(root, "remote"), filepath.Join(root, "seed")
	located, err := workspace.Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), "INFRA-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{pod.home, remote, seed, filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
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
	pod.issue = located.Dir
	return pod
}

// shim runs a shim whose LEGION_WORKSPACE is the issue's working copy, and answers the daemon's end
// of its stream.
func (pod *issuePod) shim(t *testing.T) *peer {
	t.Helper()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(fixtureenv.Isolated(pod.home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+pod.issue)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)
	return p
}

// adopt sends one adoption of branch under the fixture's App identity and answers the shim's
// result (peer.next, which waits as every wait of the test does).
func (pod *issuePod) adopt(t *testing.T, p *peer, branch string) shimwire.AdoptWorkingCopyResult {
	t.Helper()
	p.send(t, shimwire.AdoptWorkingCopy{ID: "adopt " + branch, JJUser: adoptUser, JJEmail: adoptEmail, TimeoutMs: 120_000, Branch: branch})
	frame := p.next(t)
	got, ok := frame.(shimwire.AdoptWorkingCopyResult)
	if !ok {
		t.Fatalf("the shim answered the adoption of %q with %#v", branch, frame)
	}
	return got
}

// requireNoTaskCopy fails the test unless the issue's working copy is still the only one in its
// directory of workspaces.
func (pod *issuePod) requireNoTaskCopy(t *testing.T) {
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

func (pod *issuePod) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"git"}, args...))
}

func (pod *issuePod) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return pod.run(t, dir, append([]string{"jj"}, args...))
}

func (pod *issuePod) run(t *testing.T, dir string, args []string) string {
	t.Helper()
	return fixturegit.Isolated(t, pod.home).With(
		"JJ_USER="+pod.user, "JJ_EMAIL="+pod.email,
		"GIT_AUTHOR_NAME="+pod.user, "GIT_AUTHOR_EMAIL="+pod.email,
		"GIT_COMMITTER_NAME="+pod.user, "GIT_COMMITTER_EMAIL="+pod.email,
	).Run(dir, args...)
}
