package shim_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The start of a next change's working copy, answered by the real shim with real jj in an issue
// pod's layout. The pod's working copy stands on the issue's branch and holds nothing of its own.
// Then GitHub merges the branch into main, and the branch moves to main's new head for the issue's
// next change. The daemon's frame arrives, the shim fetches and starts a new working copy on the
// moved branch in the workspace its environment names, and its answer carries the old working
// copy's commit and the branch's. The start is the shim's own: Oh My Pi reads nothing of it. A frame
// with an id that the shim cannot act on is answered with its reason.
func TestStartAtBranchAnswersTheDaemon(t *testing.T) {
	f := newWorkFixture(t)
	branch := "legion/" + workIssue
	old := f.jj(f.ws, "log", "-R", f.ws, "-r", "@", "--no-graph", "-T", "commit_id")
	mergedHead := f.jjRead(branch)
	seed := filepath.Join(f.root, "seed")
	f.writeIn(seed, "merged.txt")
	f.git(seed, "add", "-A")
	f.git(seed, "commit", "--quiet", "-m", "feat: the change (#1)")
	f.git(seed, "push", "--quiet", "origin", "main")
	f.git(seed, "push", "--quiet", "--force", "origin", "main:refs/heads/"+branch)
	merged := f.git(seed, "rev-parse", "HEAD")

	got := f.startAt(shimwire.StartAtBranch{ID: "start-1", Bookmark: branch, Base: "main", MergedHead: mergedHead, TimeoutMs: 120_000},
		shimwire.StartAtBranch{ID: "start-2", Bookmark: branch, TimeoutMs: 120_000})
	if want := (shimwire.StartAtBranchResult{ID: "start-1", OK: true, Moved: true, From: old, At: merged}); got[0] != want {
		t.Fatalf("the shim answered %#v, want %#v", got[0], want)
	}
	if err := got[0].Validate(); err != nil {
		t.Fatal(err)
	}
	if parents := f.jjRead("parents(@)"); parents != merged {
		t.Fatalf("the working copy's parents are %q after the start, want main's head %s", parents, merged)
	}
	if refused := got[1]; refused.ID != "start-2" || refused.OK || !strings.Contains(refused.Error, "names no bookmark or no base") {
		t.Fatalf("the shim answered the frame with no base %#v, want a refusal naming it", refused)
	}
}

// A start names only the issue's own branch, the one branch the issue's working copy takes: a start
// at the branch of a task of the shim's own issue (legion/<KEY>.<slug>), which has a working copy of
// its own, or at another issue's branch is refused before any command runs (startsAtBranch). Each branch
// is on origin at a commit the working copy could move to, and the working copy holds a file its
// role has not snapshotted, so any jj command the shim ran there, a read included, would snapshot
// it and record an operation.
func TestStartAtBranchRefusesABranchThatIsNotTheIssuesOwn(t *testing.T) {
	f := newWorkFixture(t)
	mergedHead := f.jjRead("legion/" + workIssue)
	seed := filepath.Join(f.root, "seed")
	f.writeIn(seed, "task.txt")
	f.git(seed, "add", "-A")
	f.git(seed, "commit", "--quiet", "-m", "feat: a task's change")
	task, other := "legion/"+workIssue+".d", "legion/OTHER-2"
	f.git(seed, "push", "--quiet", "origin", "HEAD:refs/heads/"+task, "HEAD:refs/heads/"+other)
	f.write("unsnapshotted.txt")
	operation := func() string {
		return f.jj(f.ws, "op", "log", "-R", f.ws, "--ignore-working-copy", "-n", "1", "--no-graph", "-T", "id")
	}
	before, parents := operation(), f.jjRead("parents(@)")

	got := f.startAt(
		shimwire.StartAtBranch{ID: "start-task", Bookmark: task, Base: "main", MergedHead: mergedHead, TimeoutMs: 120_000},
		shimwire.StartAtBranch{ID: "start-other", Bookmark: other, Base: "main", MergedHead: mergedHead, TimeoutMs: 120_000})
	for i, branch := range []string{task, other} {
		t.Run(branch, func(t *testing.T) {
			if got[i].OK || !strings.Contains(got[i].Error, branch) || !strings.Contains(got[i].Error, "this shim starts only its issue's own branch") {
				t.Fatalf("the start at %s answered %#v, want a refusal naming it and saying the shim takes only its issue's own branch", branch, got[i])
			}
		})
	}
	t.Run("operation", func(t *testing.T) {
		if after := operation(); after != before {
			t.Fatalf("the refused starts ran a jj command in the issue's working copy: its operation moved from %s to %s, want the refusal before any command runs", before, after)
		}
	})
	t.Run("parents", func(t *testing.T) {
		if now := f.jjRead("parents(@)"); now != parents {
			t.Fatalf("the working copy's parents are %s after the refused starts, want %s as before", now, parents)
		}
	})
}

// startAt is the real shim's answer to each request, asked in order over the daemon's end of the
// worker stream, with the shim's environment naming the fixture's workspace. It also holds that Oh
// My Pi read nothing of them.
func (f *workFixture) startAt(requests ...shimwire.StartAtBranch) []shimwire.StartAtBranchResult {
	f.t.Helper()
	var answers []shimwire.StartAtBranchResult
	f.ask(shimwire.TypeStartAtBranch, func(p *peer) {
		for _, request := range requests {
			p.send(f.t, request)
			got, ok := p.next(f.t).(shimwire.StartAtBranchResult)
			if !ok || got.ID != request.ID {
				f.t.Fatalf("the shim answered %#v, want the result of %s", got, request.ID)
			}
			answers = append(answers, got)
		}
	})
	return answers
}
