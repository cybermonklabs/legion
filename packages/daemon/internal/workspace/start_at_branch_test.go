package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// nextBranch is the issue branch of every StartAtBranch test.
const nextBranch = "legion/ACME-1"

// branchFixture is a remote and a role's workspace laid out as provisioning lays them out: a
// colocated clone that tracks the remote's main and the issue's branch and keeps unreachable
// commits, and the issue's workspace added to it, both where Location puts them, whose working copy
// stands on the issue's pushed commit O and holds nothing of its own yet. The seed is the
// repository that writes the remote, as GitHub's merge and a move of the branch for the next change
// write it. Every command is the real git or jj under the fixture's own home.
type branchFixture struct {
	t                               *testing.T
	jj                              string
	run                             fixturegit.Runner
	root, home, remote, seed, clone string
	ws                              string
	// mergedHead is the issue's branch head when the fixture was laid out: the final head of the
	// pull request whose merge the next change starts from, not the merge or squash commit GitHub
	// writes on the base. Every start reads it, and leftBehindRevset subtracts its ancestry.
	mergedHead string
}

func newBranchFixture(t *testing.T) *branchFixture {
	t.Helper()
	root := t.TempDir()
	located, err := Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	f := &branchFixture{
		t: t, jj: fixturegit.CompiledJJ(t), root: root, home: filepath.Join(root, "home"),
		remote: filepath.Join(root, "remote.git"), seed: filepath.Join(root, "seed"),
		clone: located.Clone, ws: located.Dir,
	}
	for _, dir := range []string{f.home, filepath.Dir(f.clone), filepath.Dir(f.ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.run = fixturegit.Isolated(t, f.home)
	f.run.Run(root, fixturegit.InitBare(f.remote, "main")...)
	f.run.Run(root, fixturegit.InitWorkTree(f.seed, "main")...)
	f.writeIn(f.seed, "base.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "base")
	f.git("remote", "add", "origin", f.remote)
	f.git("push", "--quiet", "-u", "origin", "main")
	f.git("switch", "--quiet", "-c", nextBranch)
	f.writeIn(f.seed, "feature.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: the change")
	f.git("push", "--quiet", "origin", nextBranch)
	f.git("switch", "--quiet", "main")

	f.run.Run(root, "git", "clone", "--quiet", "--no-local", f.remote, f.clone)
	f.run.Run(f.clone, append([]string{f.jj}, fixturegit.JJInit(f.clone, true)[1:]...)...)
	f.run.Run(f.clone, f.jj, "config", "set", "-R", f.clone, "--repo", "git.abandon-unreachable-commits", "false")
	f.run.Run(f.clone, f.jj, "bookmark", "track", "-R", f.clone, "main@origin", nextBranch+"@origin")
	f.run.Run(f.clone, f.jj, "workspace", "add", "-R", f.clone, "--name", filepath.Base(f.ws), f.ws)
	f.inWorkspace("new", nextBranch)
	f.mergedHead = f.read(nextBranch)
	return f
}

// squashMerge is GitHub's squash merge of the branch into main, then a move of the branch to main's
// new head for the next change, which does not descend from the merged head. It answers main's head.
func (f *branchFixture) squashMerge() string {
	f.t.Helper()
	f.writeIn(f.seed, "feature.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: the change (#1)")
	f.git("push", "--quiet", "origin", "main")
	f.git("push", "--quiet", "--force", "origin", "main:refs/heads/"+nextBranch)
	return f.git("rev-parse", "HEAD")
}

// advanceMain is a later merge of another issue into main, which leaves the branch where it is.
func (f *branchFixture) advanceMain() string {
	f.t.Helper()
	f.writeIn(f.seed, "other.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: another issue's change (#2)")
	f.git("push", "--quiet", "origin", "main")
	return f.git("rev-parse", "HEAD")
}

// start is StartAtBranch of the issue's branch in the fixture's workspace (startAt).
func (f *branchFixture) start() (runtime.StartedAt, error) {
	f.t.Helper()
	return f.startAt(nextBranch)
}

// startAt is StartAtBranch of bookmark in the fixture's workspace, as the shim runs it (runner).
func (f *branchFixture) startAt(bookmark string) (runtime.StartedAt, error) {
	f.t.Helper()
	return StartAtBranch(f.runner(), f.jj, f.ws, bookmark, "main", f.mergedHead)
}

// runner runs one command in the fixture's workspace as the shim does: RunCommand in the workspace,
// under the fixture's own environment.
func (f *branchFixture) runner() func(args ...string) (string, error) {
	env := fixtureenv.Isolated(f.home)
	return func(args ...string) (string, error) {
		return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), env, f.ws, nil, args)
	}
}

// work is the work ReadWork counts in the fixture's workspace, the read the idle release and the
// pod update round make.
func (f *branchFixture) work() []string {
	f.t.Helper()
	_, _, work, err := ReadWork(f.runner(), f.jj, f.ws, nil)
	if err != nil {
		f.t.Fatalf("ReadWork: %v", err)
	}
	return work
}

// read is the commit ids revset names in the workspace, read without a snapshot, so it is the
// state StartAtBranch left.
func (f *branchFixture) read(revset string) string {
	f.t.Helper()
	return f.inWorkspace("log", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy")
}

// workingCopy is the working copy's commit, read with a snapshot, as a role's own jj reads it.
func (f *branchFixture) workingCopy() string {
	f.t.Helper()
	return f.inWorkspace("log", "-r", "@", "--no-graph", "-T", "commit_id")
}

func (f *branchFixture) inWorkspace(args ...string) string {
	f.t.Helper()
	return f.run.Run(f.ws, append(append([]string{f.jj}, args...), "-R", f.ws)...)
}

func (f *branchFixture) git(args ...string) string {
	f.t.Helper()
	return f.run.Run(f.seed, append([]string{"git"}, args...)...)
}

func (f *branchFixture) writeIn(dir, name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// After a squash merge, the working copy stands on the merged head O, and origin's branch moved to
// main's head M. StartAtBranch fetches the branch, which moves the tracked local bookmark to M, and
// starts a new working copy on M. The old working copy holds nothing, so jj abandons it, and the
// answer names it.
func TestStartAtBranchMovesTheWorkingCopyToTheMovedBranch(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	merged := f.squashMerge()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != merged {
		t.Fatalf("the working copy's parents are %q, want main's head %s", got, merged)
	}
	if got := f.read(nextBranch); got != merged {
		t.Fatalf("the local bookmark %s is at %q, want origin's %s: the fetch moves a tracked bookmark that did not move", nextBranch, got, merged)
	}
	if got := f.read("visible_heads() & " + old); got != "" {
		t.Fatalf("the old working copy %s, which held nothing, is still a visible head: jj did not abandon it", old)
	}
}

// The start's fetch takes no snapshot, so it must not rewrite the working-copy commit either: a
// rewrite would leave the working copy stale, and `jj new` and every later jj command of the
// workspace would fail. With jj's default git.abandon-unreachable-commits, a fetch that moves the
// branch off the merged head O abandons O and rebases the working copy off it. Provisioning turns
// that setting off on the clone, but the clone's configuration is the roles' to change, so the
// start turns it off for its own fetch. Here the clone has jj's default, and the start still moves
// and leaves the working copy current.
func TestStartAtBranchMovesUnderJJsDefaultForUnreachableCommits(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.run.Run(f.clone, f.jj, "config", "set", "-R", f.clone, "--repo", "git.abandon-unreachable-commits", "true")
	old := f.workingCopy()
	merged := f.squashMerge()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.inWorkspace("log", "-r", "parents(@)", "--no-graph", "-T", "commit_id"); got != merged {
		t.Fatalf("the working copy's parents, read with a snapshot, are %q, want main's head %s", got, merged)
	}
}

// A bookmark or a tag named with the branch's commit id, on another commit, takes no part in the
// start: jj reads a bare word as a tag or a bookmark before it reads it as a commit id. Here the ref
// stands on main's commit before the squash merge, an ancestor of the branch's commit M, which is
// main's head after the merge. The start moves the working copy onto M and answers that the base
// holds nothing M does not (BehindBase false), as it does with no such ref.
func TestStartAtBranchStartsAtTheBranchsCommitNotARefNamedWithItsID(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"bookmark", "tag"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			f := newBranchFixture(t)
			old := f.workingCopy()
			below := f.read("main")
			merged := f.squashMerge()
			f.inWorkspace(ref, "set", merged, "-r", below)
			if got := f.read(merged); got != below {
				t.Fatalf("a bare %s reads as %q, want the %s's commit %s", merged, got, ref, below)
			}

			started, err := f.start()
			if err != nil {
				t.Fatalf("StartAtBranch: %v", err)
			}
			if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
				t.Errorf("StartAtBranch = %+v, want %+v", started, want)
			}
			if got := f.read("parents(@)"); got != merged {
				t.Errorf("the working copy's parents are %q, want main's head %s, not the %s's commit %s", got, merged, ref, below)
			}
		})
	}
}

// A move leaves the old working copy as no working copy, and the idle release and the pod update
// round count only work a working copy or a bookmark reaches (WorkRevset). So a working copy that
// reaches work no bookmark and no tag holds is refused with that work and its ways out, and does
// not move: the working copy's own edit, and a commit under it that no push reached. The same
// commit held by a local bookmark moves, since the release still counts it through the bookmark.
func TestStartAtBranchRefusesToLeaveWorkOnlyTheWorkingCopyReaches(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, f *branchFixture, work string) {
		t.Helper()
		before, parents := f.workingCopy(), f.read("parents(@)")
		f.squashMerge()
		started, err := f.start()
		if err == nil {
			t.Fatalf("StartAtBranch = %+v, want a refusal: the move leaves %s to no working copy and no bookmark", started, work)
		}
		for _, want := range []string{"reaches work that no bookmark and no tag holds: 1 commit, " + work + ".", "The working copy did not move.", "bookmark create", "then start again"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
		}
		if got := f.workingCopy(); got != before {
			t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
		}
		if got := f.read("parents(@)"); got != parents {
			t.Fatalf("the working copy's parents are %q after the refusal, want %q", got, parents)
		}
		if counted := f.work(); !slices.Contains(counted, work) {
			t.Fatalf("the work ReadWork counts after the refusal is %v, want %s in it", counted, work)
		}
	}

	t.Run("an edit in the working copy", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		f.writeIn(f.ws, "notes.txt")
		refused(t, f, f.workingCopy())
	})
	t.Run("an unpushed commit no bookmark holds", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		f.writeIn(f.ws, "notes.txt")
		f.inWorkspace("commit", "-m", "feat: the role's own commit")
		refused(t, f, f.read("@-"))
	})
	t.Run("the same commit held by a local bookmark moves", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		f.writeIn(f.ws, "notes.txt")
		f.inWorkspace("commit", "-m", "feat: the role's own commit")
		f.inWorkspace("bookmark", "create", "keep", "-r", "@-")
		kept, old := f.read("@-"), f.workingCopy()
		merged := f.squashMerge()
		started, err := f.start()
		if err != nil {
			t.Fatalf("StartAtBranch: %v", err)
		}
		if !started.Moved || started.From != old || started.At != merged || f.read("parents(@)") != merged {
			t.Fatalf("StartAtBranch = %+v with the working copy's parents %q, want a move from %s to %s", started, f.read("parents(@)"), old, merged)
		}
		if counted := f.work(); !slices.Contains(counted, kept) {
			t.Fatalf("the work ReadWork counts after the move is %v, want the bookmarked commit %s in it", counted, kept)
		}
	})
}

// A job can write in the working copy while a start runs: the role's own, which no longer holds its
// next task, or another role's whose step has ended. An edit written after the start's first read,
// here while its fetch runs, is read again right before the move, with a snapshot, and the start is
// refused as it is for an edit made before the first read: the working copy does not move, and the
// work the idle release and the pod update round count still holds the edit. The fault: the read
// of the work a move would leave behind ran once, before the fetch, so a later snapshot (the
// fetch's, while it took one, else `jj new`'s own) took the edit into the old working copy, and
// `jj new` moved the working copy to the branch, whose tree does not hold it: the edit was left on
// a change no working copy and no bookmark reaches.
func TestStartAtBranchRefusesAnEditWrittenAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	parents := f.read("parents(@)")
	f.squashMerge()
	inner, wrote := f.runner(), false
	run := func(args ...string) (string, error) {
		if !wrote && slices.Contains(args, "fetch") {
			wrote = true
			f.writeIn(f.ws, "notes.txt")
		}
		return inner(args...)
	}
	started, err := StartAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead)
	if !wrote {
		t.Fatal("the start ran no fetch to write the edit during")
	}
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal: the move would leave the edit written during the fetch to no working copy and no bookmark", started)
	}
	for _, want := range []string{"reaches work that no bookmark and no tag holds", "The working copy did not move.", "then start again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if got := f.read("parents(@)"); got != parents {
		t.Fatalf("the working copy's parents are %q after the refusal, want %q", got, parents)
	}
	if edit, counted := f.workingCopy(), f.work(); !slices.Contains(counted, edit) {
		t.Fatalf("the work ReadWork counts after the refusal is %v, want the edited working copy %s in it", counted, edit)
	}
}

// An edit no snapshot has read when the start begins is work a move would leave behind: the
// start's first read snapshots it, so the start refuses to move and names it. Unlike the subtests
// above, nothing here snapshots the edit before the start does: the start's own reads must.
func TestStartAtBranchRefusesAnEditNoSnapshotHasRead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.squashMerge()
	f.writeIn(f.ws, "unsnapshotted.txt")
	started, err := f.start()
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal of the edit no snapshot had read", started)
	}
	if !strings.Contains(err.Error(), "reaches work that no bookmark and no tag holds") {
		t.Fatalf("StartAtBranch = %v, want the refusal of work the move would leave behind", err)
	}
}

// A bookmark whose commit origin does not hold is refused, and the working copy does not move: a
// start would put the next change on a commit no push reached. That is a branch only the workspace
// has, for which the fetch finds nothing and exits 0, and a local bookmark one commit ahead of its
// origin row, a move that was never pushed.
func TestStartAtBranchRefusesABranchOriginDoesNotHold(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, f *branchFixture, bookmark string, says ...string) {
		t.Helper()
		before, parents := f.workingCopy(), f.read("parents(@)")
		started, err := f.startAt(bookmark)
		if err == nil {
			t.Fatalf("StartAtBranch of %s = %+v, want a refusal: origin does not hold its commit", bookmark, started)
		}
		for _, want := range append(says, "The working copy of "+f.ws+" did not move.", "then start again") {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
		}
		if got := f.workingCopy(); got != before {
			t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
		}
		if got := f.read("parents(@)"); got != parents {
			t.Fatalf("the working copy's parents are %q after the refusal, want %q", got, parents)
		}
	}

	t.Run("a branch only the workspace has", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		local := "legion/ACME-2"
		f.writeIn(f.ws, "notes.txt")
		f.inWorkspace("commit", "-m", "feat: a commit no push reached")
		f.inWorkspace("bookmark", "create", local, "-r", "@-")
		f.inWorkspace("new", nextBranch)
		refused(t, f, local, "Bookmark "+local+" is not on origin", f.read(local))
	})
	t.Run("a local bookmark one commit ahead of origin's", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		pushed := f.read(nextBranch)
		f.writeIn(f.ws, "notes.txt")
		f.inWorkspace("commit", "-m", "feat: a commit no push reached")
		f.inWorkspace("bookmark", "set", nextBranch, "-r", "@-")
		ahead := f.read(nextBranch)
		f.inWorkspace("new", pushed)
		refused(t, f, nextBranch, "Bookmark "+nextBranch+" is at "+ahead+", and origin's at "+pushed+".", "--allow-backwards")
	})
}

// An untracked origin row beside a local row is refused whatever the local row, even where the two
// hold the same commit: a push to a branch jj does not track fails (Non-tracking remote bookmark
// legion/ACME-1@origin exists), so the switch stops the next change before it starts there, with
// the jj bookmark track way out. The working copy does not move.
func TestStartAtBranchRefusesAnUntrackedOriginRow(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	before := f.workingCopy()
	f.inWorkspace("bookmark", "untrack", nextBranch+"@origin")

	started, err := f.start()
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal: origin's row is untracked, so the next push would fail", started)
	}
	for _, want := range []string{"Bookmark " + nextBranch + " is not tracked in " + f.ws + ".", "The working copy did not move.", "bookmark track"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
}

// A role that deletes the issue's local bookmark with jj bookmark delete, while origin's row stays
// tracked at its commit, is refused: the start says the local bookmark was deleted, names origin's
// row as tracked at its commit, and gives the jj bookmark set way out to restore it. The working
// copy does not move. This refusal splits from the refusal of a bookmark neither the clone nor
// origin holds, which names no commit of origin's and gives another way out; with that refusal in
// its place the assertions below fail.
func TestStartAtBranchRefusesADeletedLocalBookmark(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	before := f.workingCopy()
	originAt := f.read(nextBranch + "@origin")
	f.inWorkspace("bookmark", "delete", nextBranch)

	started, err := f.start()
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal: the local bookmark was deleted", started)
	}
	for _, want := range []string{"the local bookmark was deleted", "is tracked at " + originAt, "The working copy did not move.", "bookmark set"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
}

// A workspace whose working copy already stands on the branch's commit is left as it stands: the
// second call of one next change, and a fresh workspace, which provisioning starts at the bookmark.
// No commit is made, and the working copy keeps its commit.
func TestStartAtBranchChangesNothingWhereTheWorkspaceIsAtTheBranch(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	merged := f.squashMerge()
	if _, err := f.start(); err != nil {
		t.Fatalf("the first StartAtBranch: %v", err)
	}
	at := f.workingCopy()
	heads := f.read("visible_heads()")

	started, err := f.start()
	if err != nil {
		t.Fatalf("the second StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{From: at, At: merged}); started != want {
		t.Fatalf("the second StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.workingCopy(); got != at {
		t.Fatalf("the working copy is %s after the second call, want %s unchanged", got, at)
	}
	if got := f.read("visible_heads()"); got != heads {
		t.Fatalf("the visible heads are %q after the second call, want %q: it made a commit", got, heads)
	}
}

// Each jj command run without --ignore-working-copy first snapshots the working copy, and a
// snapshot reads every file of it: on the checkout of a large repository under a slow filesystem
// one takes about a minute, so a start whose fetch snapshots too spends its budget before it moves.
// The start snapshots the working copy to read it, at its first command, and again at its read
// right before the move, of the work the move would leave behind; `jj new` snapshots it to move it.
// No other command of the start snapshots: the fetch, the track and the reads between leave the
// working copy alone.
//
// An edit written after the first read is in none of the reads before the one right before the
// move, which snapshots it and refuses the move: `jj new`'s own snapshot would take the edit into
// the working copy it leaves, and move the working copy to the branch, whose tree does not hold the
// edit, leaving it on a change no working copy and no bookmark reaches
// (TestStartAtBranchRefusesAnEditWrittenAfterItsFirstRead). So a start whose every command after
// its first read meets a new edit takes one snapshot after that read, the read's, and does not
// move; one that also snapshotted at its fetch or its track would take two.
func TestStartAtBranchSnapshotsOnlyToReadTheWorkingCopyAndToMoveIt(t *testing.T) {
	t.Parallel()
	t.Run("a start that changes nothing snapshots at its first read alone", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		started, snapshots, err := f.snapshotsOfStart(0)
		if err != nil || started.Moved {
			t.Fatalf("StartAtBranch = %+v, %v; want no move: the working copy already stands at the branch", started, err)
		}
		if snapshots != 1 {
			t.Fatalf("the start took %d snapshots of the working copy, want 1, its first read's", snapshots)
		}
	})
	// A move refuses to leave an edit its first read snapshots, so the edits begin after that read,
	// whose snapshot then reads no change and records nothing.
	refusedAfterOneSnapshot := func(t *testing.T, f *branchFixture) {
		t.Helper()
		started, snapshots, err := f.snapshotsOfStart(1)
		if err == nil || started.Moved {
			t.Fatalf("StartAtBranch = %+v, %v; want a refusal of the edits written after its first read", started, err)
		}
		if !strings.Contains(err.Error(), "reaches work that no bookmark and no tag holds") {
			t.Fatalf("StartAtBranch = %v, want the refusal of work the move would leave behind", err)
		}
		if snapshots != 1 {
			t.Fatalf("the start took %d snapshots of the working copy after its first read, want 1, its read's right before the move", snapshots)
		}
	}
	t.Run("a move snapshots after its first read only right before the move", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		f.squashMerge()
		refusedAfterOneSnapshot(t, f)
	})
	t.Run("a move that tracks the recreated branch snapshots after its first read only right before the move", func(t *testing.T) {
		t.Parallel()
		f := newBranchFixture(t)
		f.recreateBranch()
		refusedAfterOneSnapshot(t, f)
	})
}

// snapshotsOfStart is StartAtBranch of the issue's branch in which each command from the first-th
// on (0 for every one) runs with a file in the working copy that no snapshot has read, and how
// many snapshots of the working copy those commands took: jj records an operation for each
// snapshot that reads a change, so each such command that snapshots records one.
func (f *branchFixture) snapshotsOfStart(first int) (runtime.StartedAt, int, error) {
	f.t.Helper()
	run, ran := f.runner(), 0
	edited := func(args ...string) (string, error) {
		if ran >= first {
			f.writeIn(f.ws, fmt.Sprintf("edit-%d.txt", ran))
		}
		ran++
		return run(args...)
	}
	before := f.snapshots()
	started, err := StartAtBranch(edited, f.jj, f.ws, nextBranch, "main", f.mergedHead)
	return started, f.snapshots() - before, err
}

// snapshots is how many snapshots that read a change the clone's operation log holds.
func (f *branchFixture) snapshots() int {
	f.t.Helper()
	ops := OutputLines(f.inWorkspace("op", "log", "--no-graph", "-T", `description ++ "\n"`, "--ignore-working-copy"))
	count := 0
	for _, op := range ops {
		if op == "snapshot working copy" {
			count++
		}
	}
	return count
}

// A base that moved on after the branch moved, by a later merge of another issue, holds commits the
// branch does not. The answer says so, and the working copy still stands where the branch is.
func TestStartAtBranchSaysWhereTheBaseMovedOnSince(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	merged := f.squashMerge()
	if started, err := f.start(); err != nil || started.BehindBase {
		t.Fatalf("StartAtBranch = %+v, %v; want a move with the branch at main's head", started, err)
	}
	f.advanceMain()
	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if started.Moved || started.At != merged || !started.BehindBase {
		t.Fatalf("StartAtBranch = %+v, want the working copy left at %s and the base named ahead of it", started, merged)
	}
}

// A local bookmark that moved after its last push, while origin's moved too, is in conflict after
// the fetch. StartAtBranch refuses with the conflict's sides and ways out, and the working copy has
// not moved: the local commit is a role's work no push ever reached.
func TestStartAtBranchRefusesALocalBookmarkThatNeverPushed(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.inWorkspace("commit", "-m", "feat: a commit that was never pushed")
	f.inWorkspace("bookmark", "set", nextBranch, "-r", "@-")
	unpushed := f.read("@-")
	before := f.workingCopy()
	f.squashMerge()

	_, err := f.start()
	if err == nil {
		t.Fatal("StartAtBranch moved a working copy whose bookmark is in conflict")
	}
	for _, want := range []string{"Bookmark " + nextBranch + " is conflicted.", unpushed, "did not move", "--allow-backwards"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
	if got := f.read("parents(@)"); got != unpushed {
		t.Fatalf("the working copy's parents are %q after the refusal, want the unpushed commit %s", got, unpushed)
	}
}

// A conflicted origin row is refused with its sides, and the working copy does not move:
// parseBookmarkRow accepts such a row with one added commit and one removed, and the switch would
// otherwise start at that added commit though origin's branch may not hold it.
//
// conflictedOriginRun feeds the real switch a conflicted origin row, its conflict flag set, adding
// the merged head and removing the pushed commit, the exact shape bookmarkRowTemplate prints, so the
// real switch runs on the real parsed row. The test feeds the row to exercise the refusal, without
// depending on the timing of the fetches that could leave one.
func TestStartAtBranchRefusesAConflictedOriginRow(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	pushed := f.read(nextBranch)
	before := f.workingCopy()
	merged := f.squashMerge()

	run := conflictedOriginRun(f.runner(), merged, pushed)
	started, err := StartAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead)
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal: origin's row is conflicted, so origin's branch may not hold %s", started, merged)
	}
	for _, want := range []string{"Remote bookmark " + nextBranch + "@origin is conflicted.", merged, pushed, "did not move", "start again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
}

// conflictedOriginRun wraps run so the one jj bookmark list StartAtBranch makes answers a conflicted
// origin row, here adding merged and removing pushed. Every other command runs for real.
func conflictedOriginRun(run func(args ...string) (string, error), merged, pushed string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		out, err := run(args...)
		if err != nil || len(args) < 3 || args[1] != "bookmark" || args[2] != "list" {
			return out, err
		}
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "origin|") {
				lines[i] = "origin|1|1|1|" + merged + "|" + pushed
			}
		}
		return strings.Join(lines, "\n"), nil
	}
}

// With both the local row and the origin row conflicted, StartAtBranch answers the origin refusal,
// which says to start again: the local refusal's first way out, to set the bookmark to its origin
// row, fails while that row is conflicted.
func TestStartAtBranchRefusesTheOriginRowFirstWhenBothConflict(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	pushed := f.read(nextBranch)
	before := f.workingCopy()
	merged := f.squashMerge()

	run := conflictedBothRun(f.runner(), merged, pushed)
	started, err := StartAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead)
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want the origin refusal: both rows are conflicted", started)
	}
	if want := "Remote bookmark " + nextBranch + "@origin is conflicted."; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal %q does not say %q", err, want)
	}
	if local := "Bookmark " + nextBranch + " is conflicted."; strings.Contains(err.Error(), local) {
		t.Errorf("the refusal %q is the local one %q, want the origin refusal", err, local)
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
}

// conflictedBothRun wraps run so the one jj bookmark list StartAtBranch makes answers both rows
// conflicted: the local row and origin's each add merged and remove pushed. Every other command
// runs for real. The test feeds the rows to exercise the refusal, without depending on the timing
// of the fetches that could leave them.
func conflictedBothRun(run func(args ...string) (string, error), merged, pushed string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		out, err := run(args...)
		if err != nil || len(args) < 3 || args[1] != "bookmark" || args[2] != "list" {
			return out, err
		}
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			switch {
			case strings.HasPrefix(line, "local|"):
				lines[i] = "local|1|1|0|" + merged + "|" + pushed
			case strings.HasPrefix(line, "origin|"):
				lines[i] = "origin|1|1|1|" + merged + "|" + pushed
			}
		}
		return strings.Join(lines, "\n"), nil
	}
}

// leftBehindRevset must subtract the other workspaces' working copies, which WorkRevset counts, so a
// start moves when @'s parent is another workspace's working-copy commit, with nothing at risk: that
// commit stays counted through its working copy after the move.
func TestStartAtBranchMovesPastAnotherWorkspacesWorkingCopy(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	other := filepath.Join(f.root, "other")
	f.run.Run(f.clone, f.jj, "workspace", "add", "-R", f.clone, "--name", "other", other)
	f.writeIn(other, "other.txt")
	otherWC := f.run.Run(other, f.jj, "log", "-R", other, "-r", "@", "--no-graph", "-T", "commit_id")
	f.inWorkspace("new", otherWC)
	old := f.workingCopy()
	if parent := f.read("parents(@)"); parent != otherWC {
		t.Fatalf("the working copy's parent is %q, want the other workspace's working copy %s", parent, otherWC)
	}
	merged := f.squashMerge()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != merged {
		t.Fatalf("the working copy's parent is %q after the move, want main's head %s", got, merged)
	}
	if counted := f.work(); !slices.Contains(counted, otherWC) {
		t.Fatalf("the work ReadWork counts after the move is %v, want the other workspace's working copy %s in it", counted, otherWC)
	}
}

// After a squash merge the merged head O is a commit the branch no longer reaches once a fetch has
// moved the branch off it, and no local or remote bookmark holds it. The left-behind read must not
// name it: a start subtracts the merged head's ancestry (leftBehindRevset). Here a first start
// refuses after its fetch — origin's row comes back untracked, so the fetch has already moved
// origin's row off O — and once the role tracks the branch and sets it to origin's new head, a
// second start moves to that head rather than refusing O as work only the working copy reaches.
func TestStartAtBranchMovesAfterAFetchLeftTheMergedHeadHeldByNothing(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	f.inWorkspace("bookmark", "untrack", nextBranch+"@origin")
	merged := f.squashMerge()

	if _, err := f.start(); err == nil {
		t.Fatal("the first StartAtBranch moved, want a refusal: origin's row is untracked after its fetch")
	} else if want := "Bookmark " + nextBranch + " is not tracked in " + f.ws + "."; !strings.Contains(err.Error(), want) {
		t.Fatalf("the first refusal %q does not say %q", err, want)
	}
	// The role tracks the branch, which jj leaves conflicted, then sets it to origin's new head.
	f.inWorkspace("bookmark", "track", nextBranch+"@origin")
	f.inWorkspace("bookmark", "set", nextBranch, "-r", nextBranch+"@origin", "--allow-backwards")

	started, err := f.start()
	if err != nil {
		t.Fatalf("the second StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("the second StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != merged {
		t.Fatalf("the working copy's parent is %q after the move, want main's head %s", got, merged)
	}
}

// GitHub deletes the branch on merge, an earlier fetch deletes the local bookmark with it, and the
// daemon recreates the branch at the base for the next change. A fetch the test runs brings it back
// as an untracked origin row with no local row; the start then tracks it itself, as provisioning does,
// rather than refusing it, and moves. The merged head O is held by nothing through all of this, so
// without subtracting its ancestry the left-behind read would name it and refuse; with it the start
// moves to the recreated branch's head.
func TestStartAtBranchMovesWhenTheBranchWasDeletedThenRecreated(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	recreated := f.recreateBranch()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: recreated}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != recreated {
		t.Fatalf("the working copy's parent is %q after the move, want the recreated branch's head %s", got, recreated)
	}
}

func TestStartAtBranchAfterProvisioningWithoutTheIssueBranch(t *testing.T) {
	t.Parallel()
	for _, localWork := range []bool{false, true} {
		name := "empty working copy"
		if localWork {
			name = "local bookmark with work"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			req.Issue = "ACME-1"
			ref := "refs/heads/" + nextBranch
			mergedHead := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			runSetup(t, run.remote, "git", "update-ref", ref, mergedHead)
			runSetup(t, run.remote, "git", "update-ref", "-d", ref, mergedHead)

			ws, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatalf("provision after the issue branch was deleted: %v", err)
			}
			jj := run.tools["jj"]
			if localWork {
				if err := os.WriteFile(filepath.Join(ws.Dir, "notes.txt"), []byte("unpublished work\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				runSetup(t, ws.Dir, jj, "describe", "-m", "Unpublished work")
				runSetup(t, ws.Dir, jj, "bookmark", "set", nextBranch, "-r", "@")
			}
			before := commitOf(t, ws.Dir, "@")
			localRev := `present("` + nextBranch + `")`
			if local := commitOf(t, ws.Dir, localRev); !localWork && local != "" {
				if empty := commitOf(t, ws.Dir, `@ & empty() & description(exact:"")`); local != before || empty != before {
					t.Fatalf("before origin recreated the branch, local bookmark = %q, want only the empty, undescribed working copy %s", local, before)
				}
				t.Logf("provisioning left a local bookmark on empty, undescribed working copy %s", local)
			}

			pushTreeFiles(t, run.remote, "main", map[string]string{"next.txt": "the new base\n"})
			at := strings.TrimSpace(runSetup(t, run.remote, "git", "rev-parse", "refs/heads/main"))
			runSetup(t, run.remote, "git", "update-ref", ref, at)
			started, err := StartAtBranch(func(args ...string) (string, error) {
				return RunCommand(t.Context(), procgroup.NoReaper, time.Minute, time.Now(), setupEnvironment(), ws.Dir, nil, args)
			}, jj, ws.Dir, nextBranch, "main", mergedHead)
			if localWork {
				if err == nil || !strings.Contains(err.Error(), "is not tracked") {
					t.Fatalf("StartAtBranch = %+v, %v; want the untracked bookmark refusal", started, err)
				}
				if local, working := commitOf(t, ws.Dir, localRev), commitOf(t, ws.Dir, "@"); local != before || working != before {
					t.Fatalf("start changed the local bookmark or working copy: %s, %s; want both at %s", local, working, before)
				}
				return
			}
			if want := (runtime.StartedAt{Moved: true, From: before, At: at}); err != nil || started != want {
				t.Fatalf("StartAtBranch = %+v, %v; want %+v", started, err, want)
			}
			if local, parent := commitOf(t, ws.Dir, localRev), commitOf(t, ws.Dir, "@-"); local != at || parent != at {
				t.Fatalf("start left the local bookmark or working-copy parent at %s, %s; want both at the recreated branch %s", local, parent, at)
			}
			rows, err := readBookmark(t.Context(), run, ws, nextBranch)
			if err != nil || !rows.origin.tracked {
				t.Fatalf("recreated origin bookmark is not tracked after the start: %+v, %v", rows.origin, err)
			}
		})
	}
}

// recreateBranch is GitHub's merge of the branch into main, which deletes the branch, then an
// earlier fetch that deletes the local bookmark the branch tracked, then the daemon's recreation of
// the branch at main's head for the next change, which a second fetch brings back as an untracked
// origin row with no local row. It answers main's head.
func (f *branchFixture) recreateBranch() string {
	f.t.Helper()
	f.writeIn(f.seed, "feature.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: the change (#1)")
	f.git("push", "--quiet", "origin", "main")
	f.git("push", "--quiet", "origin", "--delete", nextBranch)
	recreated := f.git("rev-parse", "HEAD")
	f.inWorkspace("git", "fetch", "--remote", "origin", "--branch", nextBranch, "--branch", "main")
	f.git("push", "--quiet", "origin", "main:refs/heads/"+nextBranch)
	f.inWorkspace("git", "fetch", "--remote", "origin", "--branch", nextBranch, "--branch", "main")
	return recreated
}

// An empty merged head is refused before the start fetches or runs any jj command: without the
// merged pull request's final head the start cannot tell that pull request's commits from work only
// this workspace holds. The working copy does not move, and no bookmark is created or moved. The
// wire refuses an empty mergedHead too (shimwire.StartAtBranch.Validate).
func TestStartAtBranchRefusesWithoutAMergedHead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.squashMerge()
	before := f.workingCopy()
	heads := f.read("visible_heads()")
	branchAt := f.read(nextBranch)

	started, err := StartAtBranch(f.runner(), f.jj, f.ws, nextBranch, "main", "")
	if err == nil {
		t.Fatalf("StartAtBranch with no merged head = %+v, want a refusal", started)
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
	if got := f.read("visible_heads()"); got != heads {
		t.Fatalf("the visible heads are %q after the refusal, want %q: a commit was made or a bookmark moved", got, heads)
	}
	if got := f.read(nextBranch); got != branchAt {
		t.Fatalf("the local bookmark %s is at %q after the refusal, want %q unmoved", nextBranch, got, branchAt)
	}
}

// leftBehindRevset must tolerate a merged head the clone does not hold: a fresh pod clone after a
// release fetches origin's branches, and after a squash merge that deleted or moved the branch no
// branch holds the merged head, so the clone lacks that commit. Inlining ::<mergedHead> would make
// jj answer `Revision "<id>" doesn't exist` and the read error at every start; present(<mergedHead>)
// answers none for a missing commit. Here the merged head is a valid commit id the repository does
// not hold, and with nothing else in the way the start moves.
func TestStartAtBranchMovesWhenTheCloneLacksTheMergedHead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	merged := f.squashMerge()
	absent := strings.Repeat("a", 40)
	if got := f.read("present(" + absent + ")"); got != "" {
		t.Fatalf("the repository holds %s, want a commit it does not hold", absent)
	}

	started, err := StartAtBranch(f.runner(), f.jj, f.ws, nextBranch, "main", absent)
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (runtime.StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
}

// The track step must not reach a conflicted origin row: parseBookmarkRow accepts such a row with
// one added commit and one removed, so tracking it would start the next change at origin's added
// commit though origin's branch may not hold it. Here the fed origin row is present, conflicted and
// untracked, with no local row — the shape that would pass the track guard but for its conflict
// test. The start refuses it with the origin conflict and runs no bookmark track.
func TestStartAtBranchDoesNotTrackAConflictedOriginRow(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	pushed := f.read(nextBranch)
	before := f.workingCopy()
	merged := f.squashMerge()

	real := f.runner()
	var tracked bool
	run := func(args ...string) (string, error) {
		if len(args) >= 3 && args[1] == "bookmark" && args[2] == "track" {
			tracked = true
		}
		out, err := real(args...)
		if err != nil || len(args) < 3 || args[1] != "bookmark" || args[2] != "list" {
			return out, err
		}
		// Keep only origin's row, present, conflicted and untracked, with no local row.
		return "origin|1|1|0|" + merged + "|" + pushed, nil
	}
	started, err := StartAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead)
	if err == nil {
		t.Fatalf("StartAtBranch = %+v, want a refusal: origin's row is conflicted", started)
	}
	if want := "Remote bookmark " + nextBranch + "@origin is conflicted."; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal %q does not say %q", err, want)
	}
	if tracked {
		t.Fatal("StartAtBranch ran bookmark track on a conflicted origin row")
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the refusal, want %s", got, before)
	}
}
