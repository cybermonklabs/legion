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
)

const nextBranch = "legion/ACME-1"

type branchFixture struct {
	t                               *testing.T
	jj                              string
	run                             fixturegit.Runner
	root, home, remote, seed, clone string
	ws                              string
	mergedHead                      string
	logged                          []string
}

func newBranchFixture(t *testing.T) *branchFixture {
	t.Helper()
	return newBranchFixtureOf(t, "sha1")
}

func newBranchFixtureOf(t *testing.T, format string) *branchFixture {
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
	f.run.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", f.remote)
	f.run.Run(root, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main", f.seed)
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

func (f *branchFixture) squashMerge() string {
	f.t.Helper()
	f.writeIn(f.seed, "feature.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: the change (#1)")
	f.git("push", "--quiet", "origin", "main")
	f.git("push", "--quiet", "--force", "origin", "main:refs/heads/"+nextBranch)
	return f.git("rev-parse", "HEAD")
}

func (f *branchFixture) advanceMain() string {
	f.t.Helper()
	f.writeIn(f.seed, "other.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: another issue's change (#2)")
	f.git("push", "--quiet", "origin", "main")
	return f.git("rev-parse", "HEAD")
}

func (f *branchFixture) start() (StartedAt, error) {
	f.t.Helper()
	return f.startAt(nextBranch)
}

func (f *branchFixture) startAt(bookmark string) (StartedAt, error) {
	f.t.Helper()
	return startAtBranch(f.runner(), f.jj, f.ws, bookmark, "main", f.mergedHead, "", nil)
}

func (f *branchFixture) runner() func(args ...string) (string, error) {
	env := fixtureenv.Isolated(f.home)
	return func(args ...string) (string, error) {
		return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), env, f.ws, nil, args)
	}
}

func (f *branchFixture) work() []string {
	f.t.Helper()
	_, _, work, err := ReadWork(f.runner(), f.jj, f.ws, f.t.TempDir(), nil)
	if err != nil {
		f.t.Fatalf("ReadWork: %v", err)
	}
	return work
}

func (f *branchFixture) read(revset string) string {
	f.t.Helper()
	return f.inWorkspace("log", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy")
}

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

func TestStartAtBranchMovesTheWorkingCopyToTheMovedBranch(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			checkStartAtMovedBranch(t, newBranchFixtureOf(t, format))
		})
	}
}

func checkStartAtMovedBranch(t *testing.T, f *branchFixture) {
	t.Helper()
	old := f.workingCopy()
	merged := f.squashMerge()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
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
	if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.inWorkspace("log", "-r", "parents(@)", "--no-graph", "-T", "commit_id"); got != merged {
		t.Fatalf("the working copy's parents, read with a snapshot, are %q, want main's head %s", got, merged)
	}
}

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
			if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
				t.Errorf("StartAtBranch = %+v, want %+v", started, want)
			}
			if got := f.read("parents(@)"); got != merged {
				t.Errorf("the working copy's parents are %q, want main's head %s, not the %s's commit %s", got, merged, ref, below)
			}
		})
	}
}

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
	started, err := startAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead, "", nil)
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
	if want := (StartedAt{From: at, At: merged}); started != want {
		t.Fatalf("the second StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.workingCopy(); got != at {
		t.Fatalf("the working copy is %s after the second call, want %s unchanged", got, at)
	}
	if got := f.read("visible_heads()"); got != heads {
		t.Fatalf("the visible heads are %q after the second call, want %q: it made a commit", got, heads)
	}
}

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

func (f *branchFixture) snapshotsOfStart(first int) (StartedAt, int, error) {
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
	started, err := startAtBranch(edited, f.jj, f.ws, nextBranch, "main", f.mergedHead, "", nil)
	return started, f.snapshots() - before, err
}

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

func TestStartAtBranchRefusesAConflictedOriginRow(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	pushed := f.read(nextBranch)
	before := f.workingCopy()
	merged := f.squashMerge()

	run := conflictedOriginRun(f.runner(), merged, pushed)
	started, err := startAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead, "", nil)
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

func TestStartAtBranchRefusesTheOriginRowFirstWhenBothConflict(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	pushed := f.read(nextBranch)
	before := f.workingCopy()
	merged := f.squashMerge()

	run := conflictedBothRun(f.runner(), merged, pushed)
	started, err := startAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead, "", nil)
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
	if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != merged {
		t.Fatalf("the working copy's parent is %q after the move, want main's head %s", got, merged)
	}
	if counted := f.work(); !slices.Contains(counted, otherWC) {
		t.Fatalf("the work ReadWork counts after the move is %v, want the other workspace's working copy %s in it", counted, otherWC)
	}
}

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
	f.inWorkspace("bookmark", "track", nextBranch+"@origin")
	f.inWorkspace("bookmark", "set", nextBranch, "-r", nextBranch+"@origin", "--allow-backwards")

	started, err := f.start()
	if err != nil {
		t.Fatalf("the second StartAtBranch: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("the second StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != merged {
		t.Fatalf("the working copy's parent is %q after the move, want main's head %s", got, merged)
	}
}

func TestStartAtBranchMovesWhenTheBranchWasDeletedThenRecreated(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	recreated := f.recreateBranch()

	started, err := f.start()
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: recreated}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
	if got := f.read("parents(@)"); got != recreated {
		t.Fatalf("the working copy's parent is %q after the move, want the recreated branch's head %s", got, recreated)
	}
}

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

func TestPrepareRefusesWithoutAMergedHead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.squashMerge()
	before := f.workingCopy()
	heads := f.read("visible_heads()")
	branchAt := f.read(nextBranch)

	clock := newTestClock()
	start := WorkingCopyStart{Branch: nextBranch, Base: "main", Clock: clock, Log: func(string) {}, Deadline: clock.Now().Add(time.Minute)}
	started, err := start.Prepare(t.Context(), f.runner(), nil, "git", f.jj, f.ws)
	if err == nil || !strings.Contains(err.Error(), "was given no merged head") {
		t.Fatalf("Prepare with no merged head = %+v, %v; want a refusal naming the missing head", started, err)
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

func (f *branchFixture) cuttingFetches(cuts int) (run func(args ...string) (string, error), fetches *int) {
	f.t.Helper()
	cut := append(fixtureenv.Isolated(f.home), cutPackGitConfig(f.t))
	real := f.runner()
	fetches = new(int)
	return func(args ...string) (string, error) {
		if args[0] != "git" || !slices.Contains(args, "fetch") {
			return real(args...)
		}
		*fetches++
		if *fetches > cuts {
			return real(args...)
		}
		return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), cut, f.ws, nil, args)
	}, fetches
}

func (f *branchFixture) moveStart(mergedHead string, clock *testClock, logged *[]string) WorkingCopyStart {
	return WorkingCopyStart{
		Branch: nextBranch, Base: "main", MergedHead: mergedHead,
		AuthorizedRepository: ghrepo.MustParse("acme/widgets"), AuthorizedOrigin: f.remote,
		Clock: clock, Log: func(line string) { *logged = append(*logged, line) }, Deadline: clock.Now().Add(time.Minute),
	}
}

func TestPrepareRetriesTheFetchOfTheStartCommitAfterGitCutItsPackShort(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	tip := f.advanceMain()
	if got := f.read("present(" + tip + ")"); got != "" {
		t.Fatalf("the clone holds main's head %s, so the move would fetch nothing", tip)
	}
	run, fetches := f.cuttingFetches(1)
	clock := newTestClock()
	var logged []string

	started, err := f.moveStart(f.mergedHead, clock, &logged).Prepare(t.Context(), run, nil, "git", f.jj, f.ws)
	if err != nil {
		t.Fatalf("Prepare after one fetch cut short: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: tip, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v", started, want)
	}
	if *fetches != 2 || !slices.Equal(clock.waits, fetchBackoff[:1]) {
		t.Fatalf("Prepare fetched %d times and waited %v, want 2 fetches and one wait of %s", *fetches, clock.waits, fetchBackoff[0])
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "fetch of "+tip+" attempt 1 failed; retrying in 5s") || !strings.Contains(logged[0], "fatal: early EOF") {
		t.Fatalf("Prepare logged %q, want one retry of the fetch of %s that names git's early EOF", logged, tip)
	}
	if got := strings.TrimSpace(f.git("ls-remote", "origin", "refs/heads/"+nextBranch)); !strings.HasPrefix(got, tip+"\t") {
		t.Fatalf("origin's %s is %q after Prepare, want main's head %s", nextBranch, got, tip)
	}
}

func TestPrepareFailsTheFetchOfACommitOriginLacksAtOnce(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.advanceMain()
	before := f.workingCopy()
	absent := strings.Repeat("a", 40)
	run, fetches := f.cuttingFetches(0)
	clock := newTestClock()
	var logged []string

	started, err := f.moveStart(absent, clock, &logged).Prepare(t.Context(), run, nil, "git", f.jj, f.ws)
	if err == nil || !strings.Contains(err.Error(), "fetch commit "+absent+" from origin") {
		t.Fatalf("Prepare with a merged head origin lacks = %+v, %v; want the failed fetch of %s", started, err, absent)
	}
	if *fetches != 1 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("Prepare fetched %d times, waited %v and logged %q; want one fetch, no wait, nothing logged", *fetches, clock.waits, logged)
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the working copy is %s after the failed fetch, want %s", got, before)
	}
}

func TestStartAtBranchMovesWhenTheCloneLacksTheMergedHead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	old := f.workingCopy()
	merged := f.squashMerge()
	absent := strings.Repeat("a", 40)
	if got := f.read("present(" + absent + ")"); got != "" {
		t.Fatalf("the repository holds %s, want a commit it does not hold", absent)
	}

	started, err := startAtBranch(f.runner(), f.jj, f.ws, nextBranch, "main", absent, "", nil)
	if err != nil {
		t.Fatalf("StartAtBranch: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: merged}); started != want {
		t.Fatalf("StartAtBranch = %+v, want %+v", started, want)
	}
}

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
		return "origin|1|1|0|" + merged + "|" + pushed, nil
	}
	started, err := startAtBranch(run, f.jj, f.ws, nextBranch, "main", f.mergedHead, "", nil)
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

const nextTaskBranch = nextBranch + ".implement.2"

func (f *branchFixture) startTask(base string) (started StartedAt, created []string, err error) {
	f.t.Helper()
	clock := newTestClock()
	start := WorkingCopyStart{
		Branch: nextTaskBranch, Base: base, MergedHead: f.mergedHead,
		AuthorizedRepository: ghrepo.MustParse("acme/widgets"), AuthorizedOrigin: f.remote,
		Clock: clock, Log: func(line string) { f.logged = append(f.logged, line) }, Deadline: clock.Now().Add(time.Minute),
	}
	create := func(repo, ref, commit string) (bool, error) {
		created = append(created, repo+" "+ref+" "+commit)
		f.git("push", "--quiet", "origin", commit+":"+ref)
		return false, nil
	}
	started, err = start.Prepare(f.t.Context(), f.runner(), create, "git", f.jj, f.ws)
	return started, created, err
}

func (f *branchFixture) originTip(branch string) string {
	f.t.Helper()
	id, _, _ := strings.Cut(f.git("ls-remote", "origin", "refs/heads/"+branch), "\t")
	return id
}

// TestPrepareStartsAMissingTaskBranchAtTheBasesHead starts a next change's task branch that origin
// does not hold: Prepare creates it at the head of the merge's base, and leaves the issue's working
// copy where it was.
func TestPrepareStartsAMissingTaskBranchAtTheBasesHead(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	before := f.workingCopy()
	merged := f.squashMerge()

	started, created, err := f.startTask("main")
	if err != nil {
		t.Fatalf("Prepare of the missing task branch %s: %v", nextTaskBranch, err)
	}
	if want := []string{"acme/widgets refs/heads/" + nextTaskBranch + " " + merged}; !slices.Equal(created, want) {
		t.Fatalf("Prepare created %q, want %q: the task branch at main's head", created, want)
	}
	if want := (StartedAt{At: merged, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v", started, want)
	}
	if got := f.originTip(nextTaskBranch); got != merged {
		t.Fatalf("origin's %s is at %q after Prepare, want main's head %s", nextTaskBranch, got, merged)
	}
	if got := f.workingCopy(); got != before {
		t.Fatalf("the issue's working copy is %s after the task branch's start, want %s unmoved", got, before)
	}
}

// TestPrepareMovesATaskBranchAtItsReviewedHeadToTheBasesHead starts a next change's task branch
// that still stands at the merged pull request's final head, or behind it: Prepare moves it on
// origin to the head of the merge's base.
func TestPrepareMovesATaskBranchAtItsReviewedHeadToTheBasesHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   func(f *branchFixture) string
	}{
		{name: "at the merged head", at: func(f *branchFixture) string { return f.mergedHead }},
		{name: "behind the merged head", at: func(f *branchFixture) string { return f.git("rev-parse", f.mergedHead+"~1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBranchFixture(t)
			reviewed := tc.at(f)
			f.git("push", "--quiet", "origin", reviewed+":refs/heads/"+nextTaskBranch)
			merged := f.squashMerge()

			started, created, err := f.startTask("main")
			if err != nil {
				t.Fatalf("Prepare of the task branch %s at %s: %v", nextTaskBranch, reviewed, err)
			}
			if got := f.originTip(nextTaskBranch); got != merged {
				t.Fatalf("origin's %s is at %q after Prepare, want main's head %s", nextTaskBranch, got, merged)
			}
			if want := (StartedAt{Moved: true, From: reviewed, At: merged, Base: "main"}); started != want {
				t.Fatalf("Prepare = %+v, want %+v", started, want)
			}
			if len(created) != 0 {
				t.Fatalf("Prepare created %q, want the existing branch moved", created)
			}
		})
	}
}

// TestPrepareKeepsATaskBranchsLaterCommitsAndSaysTheBaseMovedOn starts a next change's task branch
// that holds a commit after the merged head: Prepare leaves the branch on origin where it is, and
// says that the base holds commits the branch does not, which the brief tells the agent to merge.
func TestPrepareKeepsATaskBranchsLaterCommitsAndSaysTheBaseMovedOn(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.git("switch", "--quiet", "--detach", f.mergedHead)
	f.writeIn(f.seed, "later.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "feat: work after the review")
	later := f.git("rev-parse", "HEAD")
	f.git("push", "--quiet", "origin", later+":refs/heads/"+nextTaskBranch)
	f.git("switch", "--quiet", "main")
	f.squashMerge()

	started, created, err := f.startTask("main")
	if err != nil {
		t.Fatalf("Prepare of the task branch %s with a later commit: %v", nextTaskBranch, err)
	}
	if want := (StartedAt{From: later, At: later, BehindBase: true, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v: the branch kept and main ahead of it", started, want)
	}
	if got := f.originTip(nextTaskBranch); got != later {
		t.Fatalf("origin's %s is at %q after Prepare, want %s, its later commit", nextTaskBranch, got, later)
	}
	if len(created) != 0 {
		t.Fatalf("Prepare created %q, want the existing branch kept", created)
	}
}

// TestPrepareStartsATaskBranchAtTheRecordedDefaultBranchWhereTheBaseIsGone starts a next change's
// task branch from a merge whose base origin no longer holds: Prepare creates the branch at the
// head of the clone's recorded default branch, and names that branch as the base.
func TestPrepareStartsATaskBranchAtTheRecordedDefaultBranchWhereTheBaseIsGone(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	merged := f.squashMerge()

	started, created, err := f.startTask("release")
	if err != nil {
		t.Fatalf("Prepare of %s from the gone base release: %v", nextTaskBranch, err)
	}
	if want := (StartedAt{At: merged, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v: the start at the recorded default branch", started, want)
	}
	if want := []string{"acme/widgets refs/heads/" + nextTaskBranch + " " + merged}; !slices.Equal(created, want) {
		t.Fatalf("Prepare created %q, want %q", created, want)
	}
	if got := f.originTip(nextTaskBranch); got != merged {
		t.Fatalf("origin's %s is at %q after Prepare, want main's head %s", nextTaskBranch, got, merged)
	}
}

// TestPrepareLeavesATaskBranchTheRecordedDefaultBranchDoesNotHoldWhereTheBaseIsGone starts a next
// change's task branch that stands at the final head of a pull request merged into release, whose
// file only release held, after origin deleted release: the recorded default branch does not hold
// that head, so Prepare leaves the branch on origin where it is and says so.
func TestPrepareLeavesATaskBranchTheRecordedDefaultBranchDoesNotHoldWhereTheBaseIsGone(t *testing.T) {
	t.Parallel()
	f := newBranchFixture(t)
	f.git("switch", "--quiet", "--detach", "main")
	f.writeIn(f.seed, "release.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "chore: release only")
	f.writeIn(f.seed, "fix.txt")
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", "fix: the change on release (#3)")
	f.mergedHead = f.git("rev-parse", "HEAD")
	f.git("push", "--quiet", "origin", f.mergedHead+":refs/heads/release", f.mergedHead+":refs/heads/"+nextTaskBranch)
	f.git("push", "--quiet", "origin", ":refs/heads/release")
	f.git("switch", "--quiet", "main")
	tip := f.git("rev-parse", "main")

	started, created, err := f.startTask("release")
	if err != nil {
		t.Fatalf("Prepare of %s from the gone base release: %v", nextTaskBranch, err)
	}
	if got := f.originTip(nextTaskBranch); got != f.mergedHead {
		t.Fatalf("origin's %s is at %q after Prepare, want %s left in place: main at %s does not hold it", nextTaskBranch, got, f.mergedHead, tip)
	}
	if want := (StartedAt{From: f.mergedHead, At: f.mergedHead, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v", started, want)
	}
	if len(created) != 0 {
		t.Fatalf("Prepare created %q, want the existing branch kept", created)
	}
	if want := "Branch " + nextTaskBranch + " stays at " + f.mergedHead + ": origin no longer holds release, and the recorded default branch main, at " + tip + ", does not hold that commit."; !slices.Contains(f.logged, want) {
		t.Fatalf("Prepare logged %q, want %q", f.logged, want)
	}
}
