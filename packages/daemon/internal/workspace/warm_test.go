package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The tests below provision a warm fill (Provision for WarmIssue) and then an issue on the same
// state directory, as an issue pod whose volume was made from the fill's snapshot does, with the
// real git and jj against a local bare remote standing in for GitHub.

// warmTree is main's tree as the warm fill finds it: files at the top, in a directory and one
// directory deeper, so the move of the warm workspace's entries, one rename for each entry at its
// top, carries nested files with it.
var warmTree = map[string]string{
	"alpha.txt":             "alpha on main\n",
	"beta.txt":              "beta on main\n",
	"kept.txt":              "kept on main\n",
	"nested/gamma.txt":      "gamma on main\n",
	"nested/deep/delta.txt": "delta on main\n",
}

// warmVolume is a state directory a warm fill provisions and an issue then provisions on, and the
// remote both fetch from, whose main holds warmTree at main.
type warmVolume struct {
	run *recordingRunner
	// req is the issue's request (WIDGETS-42); the warm fill's is the same for WarmIssue.
	req  Request
	warm Workspace
	main string

	mu     sync.Mutex
	logged []string
}

// newWarmVolume is a volume no provision has touched yet. Its provisions reach the repository as
// the host's do (GitHub alone), or, with issuePod, as an issue pod's and a warm fill's do: the
// repository cache's tar, which holds main as newWarmVolume leaves it, then GitHub.
func newWarmVolume(t *testing.T, issuePod bool) *warmVolume {
	t.Helper()
	run := newLocalRunner(t)
	v := &warmVolume{run: run, main: pushWarmCommit(t, run.remote, "main", "origin/main", warmTree, nil)}
	v.req = provisionRequest(t)
	v.req.Log = func(line string) {
		t.Logf("provisioning logged: %s", line)
		v.mu.Lock()
		defer v.mu.Unlock()
		v.logged = append(v.logged, line)
	}
	if issuePod {
		cache := &fakeCache{body: cacheTar(t, cacheOf(t, run.remote))}
		v.req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), cache.serve(t), testCacheToken, newTestClock(), 0, nil, v.req.Log)
	}
	warm, err := Location(v.req.StateDir, v.req.Repo, WarmIssue)
	if err != nil {
		t.Fatal(err)
	}
	v.warm = warm
	return v
}

// provisioned is what one provision of the volume answered: the workspace, the steps it began in
// their order, the lines it logged, and its error.
type provisioned struct {
	working Workspace
	steps   []string
	logged  []string
	err     error
}

// provisionAs runs req's Provision on the volume.
func (v *warmVolume) provisionAs(t *testing.T, req Request) provisioned {
	t.Helper()
	var steps []string
	req.Steps = NewStepsReportedTo(func(name string) { steps = append(steps, name) })
	v.mu.Lock()
	from := len(v.logged)
	v.mu.Unlock()
	working, err := Provision(context.Background(), v.run, req)
	v.mu.Lock()
	defer v.mu.Unlock()
	return provisioned{working: working, steps: steps, logged: slices.Clone(v.logged[from:]), err: err}
}

// fill is the warm fill, Provision for WarmIssue, which must succeed.
func (v *warmVolume) fill(t *testing.T) provisioned {
	t.Helper()
	req := v.req
	req.Issue = WarmIssue
	p := v.provisionAs(t, req)
	if p.err != nil {
		t.Fatalf("the warm fill: %v", p.err)
	}
	return p
}

// provision is the issue's Provision, which must succeed.
func (v *warmVolume) provision(t *testing.T) provisioned {
	t.Helper()
	p := v.provisionAs(t, v.req)
	if p.err != nil {
		t.Fatalf("the issue's provision: %v", p.err)
	}
	return p
}

// stamp is the path of the warm workspace's stamp (warmStampFile).
func (v *warmVolume) stamp() string { return filepath.Join(v.warm.Dir, ".jj", warmStampFile) }

// warmHeld is which of the warm workspace's four traces the volume holds: its directory, its
// registration in the clone, its git worktree entry and its bookmark.
type warmHeld struct{ dir, registered, worktree, bookmark bool }

func (v *warmVolume) held(t *testing.T) warmHeld {
	t.Helper()
	var held warmHeld
	if _, err := os.Lstat(v.warm.Dir); err == nil {
		held.dir = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	listed := runSetup(t, v.warm.Clone, "jj", "workspace", "list", "--ignore-working-copy", "--color=never", "-R", v.warm.Clone)
	for _, line := range OutputLines(listed) {
		if name, _, _ := strings.Cut(line, ":"); name == filepath.Base(v.warm.Dir) {
			held.registered = true
		}
	}
	worktrees := runSetup(t, v.warm.Clone, "git", "worktree", "list", "--porcelain")
	held.worktree = slices.Contains(OutputLines(worktrees), "worktree "+v.warm.Dir)
	held.bookmark = commitOf(t, v.warm.Clone, `bookmarks(exact:"`+Bookmark(WarmIssue)+`")`) != ""
	return held
}

// requireWarmHeld fails t unless the volume holds all four of the warm workspace's traces: what a
// warm fill leaves, and what shows requireWarmGone's reads can see each one.
func (v *warmVolume) requireWarmHeld(t *testing.T) {
	t.Helper()
	if held := v.held(t); held != (warmHeld{true, true, true, true}) {
		t.Fatalf("the volume holds the warm workspace's directory, registration, git worktree entry and bookmark as %+v, want all four", held)
	}
}

// requireWarmGone fails t unless the volume holds none of the warm workspace's traces.
func (v *warmVolume) requireWarmGone(t *testing.T) {
	t.Helper()
	if held := v.held(t); held != (warmHeld{}) {
		t.Errorf("the volume holds the warm workspace's directory, registration, git worktree entry and bookmark as %+v, want none of them", held)
	}
}

// pushWarmCommit pushes one commit to branch on the bare remote, from a clone of its own: on top of
// from (a branch of the clone's origin, or a commit id), with each file of write written and each
// path of remove removed. It returns the commit's id.
func pushWarmCommit(t *testing.T, remote, branch, from string, write map[string]string, remove []string) string {
	t.Helper()
	scratch := t.TempDir()
	runSetup(t, scratch, "git", "clone", "--quiet", remote, "other")
	other := filepath.Join(scratch, "other")
	runSetup(t, other, "git", "checkout", "--quiet", "-B", branch, from)
	writeFiles(t, other, write)
	for _, rel := range remove {
		runSetup(t, other, "git", "rm", "--quiet", rel)
	}
	runSetup(t, other, "git", "add", "--all")
	runSetup(t, other, "git", "commit", "--quiet", "-m", "change "+branch)
	runSetup(t, other, "git", "push", "--quiet", "--force", "origin", branch)
	return strings.TrimSpace(runSetup(t, other, "git", "rev-parse", "HEAD"))
}

// treeWith is tree with each file of write written and each path of remove removed.
func treeWith(tree, write map[string]string, remove ...string) map[string]string {
	out := maps.Clone(tree)
	maps.Copy(out, write)
	for _, rel := range remove {
		delete(out, rel)
	}
	return out
}

// fileStamp tells a file moved from one written since: its inode, which a rename keeps, and its
// modification time to the nanosecond, which a write moves.
type fileStamp struct {
	inode uint64
	mtime int64
}

// fileStamps is the stamp of each regular file under dir, by its slash path, outside dir's .jj and
// .git. A dir that holds no such file fails t: a comparison of nothing would pass whatever was
// written.
func fileStamps(t *testing.T, dir string) map[string]fileStamp {
	t.Helper()
	stamps := map[string]fileStamp{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == ".jj" || rel == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s: lstat answered no stat_t", path)
		}
		stamps[filepath.ToSlash(rel)] = fileStamp{inode: stat.Ino, mtime: info.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(stamps) == 0 {
		t.Fatalf("%s holds no file to stamp", dir)
	}
	return stamps
}

// writtenSince is each file of after that before does not hold with the same stamp, sorted: each
// file written since before was read, and each new one.
func writtenSince(before, after map[string]fileStamp) []string {
	var written []string
	for rel, stamp := range after {
		if was, ok := before[rel]; !ok || was != stamp {
			written = append(written, rel)
		}
	}
	slices.Sort(written)
	return written
}

// onlyWritten is nil where the files written between before and after are exactly want, and names
// the files written otherwise.
func onlyWritten(before, after map[string]fileStamp, want ...string) error {
	want = slices.Sorted(slices.Values(want))
	if got := writtenSince(before, after); !slices.Equal(got, want) {
		return fmt.Errorf("the files written since the warm fill are %q, want only %q", got, want)
	}
	return nil
}

// gitChanges is what `git status` reports changed among the tracked files of dir, and jjChanges
// what `jj diff --summary` reports changed in dir's working-copy commit.
func gitChanges(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(runSetup(t, dir, "git", "status", "--porcelain", "--untracked-files=no"))
}

func jjChanges(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(runSetup(t, dir, "jj", "diff", "--summary", "-R", dir))
}

// requireSteps fails t unless steps holds each of want, in that order, and none of refuse.
func requireSteps(t *testing.T, what string, steps, want, refuse []string) {
	t.Helper()
	at := 0
	for _, name := range steps {
		if at < len(want) && name == want[at] {
			at++
		}
	}
	if at < len(want) {
		t.Errorf("%s began the steps %q, want %q among them in that order", what, steps, want)
	}
	for _, name := range refuse {
		if slices.Contains(steps, name) {
			t.Errorf("%s began the steps %q, want no %s", what, steps, name)
		}
	}
}

// requireNoMarker fails t while dir's .jj holds the marker name.
func requireNoMarker(t *testing.T, dir, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, ".jj", name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf(".jj/%s in %s: lstat = %v, want none", name, dir, err)
	}
}

// requireNotAdoptedLine fails t unless logged holds no line that says a warm workspace was not
// adopted.
func requireNotAdoptedLine(t *testing.T, v *warmVolume, logged []string) {
	t.Helper()
	for _, line := range logged {
		if strings.Contains(line, "The volume holds the warm workspace") || strings.Contains(line, v.warm.Dir+": ") {
			t.Errorf("the provision logged %q, want no line of a warm workspace it did not adopt", line)
		}
	}
}

// requireAdopted fails t unless p adopted the volume's warm workspace for an issue that starts at
// start with tree: it began its warm-adoption and no checkout and said so; the workspace stands on
// start, holds tree, checked out whole, with nothing changed for jj or git, and carries neither
// marker but its creation record; and the warm workspace is gone from the volume.
func (v *warmVolume) requireAdopted(t *testing.T, p provisioned, start string, tree map[string]string) {
	t.Helper()
	requireSteps(t, "the issue's provision", p.steps, []string{"workspace-registration", "warm-adoption", "configuration"}, []string{"checkout", "workspace-reset"})
	said := "Workspace " + p.working.Dir + " holds the files of the warm workspace the volume held at " + v.warm.Dir + " (" + v.main
	if !slices.ContainsFunc(p.logged, func(line string) bool { return strings.HasPrefix(line, said) }) {
		t.Errorf("the issue's provision logged %q, want a line beginning %q", p.logged, said)
	}
	requireNotAdoptedLine(t, v, p.logged)
	if parent := commitOf(t, p.working.Dir, "@-"); parent != start {
		t.Errorf("the adopted workspace stands on %s, want %s", parent, start)
	}
	requireWholeTree(t, p.working, tree)
	if changed := gitChanges(t, p.working.Dir); changed != "" {
		t.Errorf("git status in the adopted workspace = %q, want nothing changed", changed)
	}
	requireNoMarker(t, p.working.Dir, adoptMarkerFile)
	requireNoMarker(t, p.working.Dir, checkoutMarkerFile)
	if _, err := os.Lstat(filepath.Join(p.working.Dir, ".jj", createdFile)); err != nil {
		t.Errorf("the adopted workspace's creation record: %v", err)
	}
	v.requireWarmGone(t)
}

// A warm workspace becomes the workspace of an issue whose branch is ahead of main: the files of
// the fill move in, and only the files the branch writes are written (a file it changes and one it
// adds; one it deletes is gone). The workspace stands on the branch's commit, with the issue's
// bookmark there, holds the branch's tree with nothing changed for jj or git, checked out whole
// (sparse pattern `.`); the warm workspace's directory, registration, git worktree entry and
// bookmark are gone; the provision began its warm-adoption and no checkout, and left no adoption
// marker. A change written after it shows both reads of change can see one. Each row runs on one
// source: the host's, and the issue pod's, which a warm fill and the issue pod made from its
// snapshot use.
func TestAWarmWorkspaceBecomesTheIssuesAndOnlyTheFilesItsBranchChangesAreWritten(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"host", "issue pod"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			v := newWarmVolume(t, source == "issue pod")
			v.fill(t)
			v.requireWarmHeld(t)
			before := fileStamps(t, v.warm.Dir)
			change := map[string]string{"alpha.txt": "alpha on the branch\n", "nested/added.txt": "added on the branch\n"}
			head := pushWarmCommit(t, v.run.remote, Bookmark(v.req.Issue), "origin/main", change, []string{"beta.txt"})

			p := v.provision(t)
			if err := onlyWritten(before, fileStamps(t, p.working.Dir), "alpha.txt", "nested/added.txt"); err != nil {
				t.Error(err)
			}
			v.requireAdopted(t, p, head, treeWith(warmTree, change, "beta.txt"))
			if bookmark := commitOf(t, p.working.Clone, p.working.Bookmark); bookmark != head {
				t.Errorf("the issue's bookmark is on %s, want origin's branch %s", bookmark, head)
			}

			writeFiles(t, p.working.Dir, map[string]string{"kept.txt": "a role's edit\n"})
			if gitChanges(t, p.working.Dir) == "" || jjChanges(t, p.working.Dir) == "" {
				t.Errorf("an edit of kept.txt reads as no change to git (%q) or jj (%q)", gitChanges(t, p.working.Dir), jjChanges(t, p.working.Dir))
			}
		})
	}
}

// A warm workspace becomes the workspace of an issue GitHub has no branch of: it starts at main,
// with the issue's bookmark on its working-copy commit, as an added workspace starts. Where main is
// where the fill found it, no file is written; where main moved on since the fill, only the files
// main's move writes are.
func TestAWarmWorkspaceBecomesTheWorkspaceOfAnIssueGitHubHasNoBranchOf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// move is what main's move after the fill writes, and removes what it deletes; none for
		// main where the fill found it.
		move    map[string]string
		removes []string
	}{
		{name: "main where the fill found it"},
		{name: "main moved on since the fill", move: map[string]string{"kept.txt": "kept, moved on\n", "epsilon.txt": "epsilon on main\n"}, removes: []string{"nested/gamma.txt"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v := newWarmVolume(t, false)
			v.fill(t)
			before := fileStamps(t, v.warm.Dir)
			start := v.main
			if row.move != nil {
				start = pushWarmCommit(t, v.run.remote, "main", "origin/main", row.move, row.removes)
			}

			p := v.provision(t)
			if err := onlyWritten(before, fileStamps(t, p.working.Dir), slices.Collect(maps.Keys(row.move))...); err != nil {
				t.Error(err)
			}
			v.requireAdopted(t, p, start, treeWith(warmTree, row.move, row.removes...))
			if bookmark, at := commitOf(t, p.working.Clone, p.working.Bookmark), commitOf(t, p.working.Dir, "@"); bookmark != at {
				t.Errorf("the issue's bookmark is on %s, want the adopted workspace's working-copy commit %s", bookmark, at)
			}
		})
	}
}

// A warm workspace becomes the workspace of an issue whose branch started from an older main than
// the fill found: every file that differs between the two is written — the branch's own change, the
// file main's move changed back to the branch's, the file main's move deleted back — and none else;
// the file main's move added is gone. The workspace holds the branch's tree.
func TestAWarmWorkspaceBecomesTheWorkspaceOfABranchFromAnOlderMain(t *testing.T) {
	t.Parallel()
	v := newWarmVolume(t, false)
	branch := map[string]string{"alpha.txt": "alpha on the branch\n", "branch.txt": "added on the branch\n"}
	head := pushWarmCommit(t, v.run.remote, Bookmark(v.req.Issue), v.main, branch, nil)
	v.main = pushWarmCommit(t, v.run.remote, "main", "origin/main", map[string]string{"nested/gamma.txt": "gamma, moved on\n", "moved.txt": "added on main\n"}, []string{"beta.txt"})
	v.fill(t)
	before := fileStamps(t, v.warm.Dir)

	p := v.provision(t)
	if err := onlyWritten(before, fileStamps(t, p.working.Dir), "alpha.txt", "beta.txt", "branch.txt", "nested/gamma.txt"); err != nil {
		t.Error(err)
	}
	v.requireAdopted(t, p, head, treeWith(warmTree, branch))
}

// A provision of an issue whose workspace was adopted, as each start of its pod runs one, keeps the
// workspace as it stands: it runs the workspace's update-stale and begins no reset, adoption or
// checkout, writes no file, and the working copy keeps its commit, on the branch's.
func TestAnAdoptedWarmWorkspaceIsKeptByTheNextProvision(t *testing.T) {
	t.Parallel()
	v := newWarmVolume(t, false)
	v.fill(t)
	change := map[string]string{"alpha.txt": "alpha on the branch\n"}
	head := pushWarmCommit(t, v.run.remote, Bookmark(v.req.Issue), "origin/main", change, nil)
	first := v.provision(t)
	requireSteps(t, "the first provision", first.steps, []string{"warm-adoption"}, nil)
	adopted := fileStamps(t, first.working.Dir)
	at := commitOf(t, first.working.Dir, "@")

	again := v.provision(t)
	requireSteps(t, "the provision again", again.steps, []string{"update-stale", "checkout-check", "workspace-registration"}, []string{"workspace-reset", "warm-adoption", "checkout"})
	if again.working.Dir != first.working.Dir {
		t.Fatalf("the provision again answered %s, want %s", again.working.Dir, first.working.Dir)
	}
	if err := onlyWritten(adopted, fileStamps(t, again.working.Dir)); err != nil {
		t.Error(err)
	}
	if now := commitOf(t, again.working.Dir, "@"); now != at {
		t.Errorf("the working copy moved from %s to %s", at, now)
	}
	if parent := commitOf(t, again.working.Dir, "@-"); parent != head {
		t.Errorf("the workspace stands on %s, want the branch's %s", parent, head)
	}
	requireWholeTree(t, again.working, treeWith(warmTree, change))
	if changed := gitChanges(t, again.working.Dir); changed != "" {
		t.Errorf("git status = %q, want nothing changed", changed)
	}
}

// A warm workspace provisioning does not adopt is logged with the reason, removed — its directory,
// registration, git worktree entry and bookmark — and the issue's workspace is added and checked
// out whole as on a volume that holds none: the provision begins its checkout and no warm-adoption,
// and the workspace stands on main, with the issue's bookmark on its working-copy commit, holding
// main's tree with nothing changed for jj or git. A volume that holds no warm workspace logs no
// such line. Each row holds one reason: none on the volume; no stamp, a stamp of another jj, one
// that is a directory, one nobody may read; a fill stopped before its checkout, and a whole one that
// kept its checkout marker; a working-copy commit that holds a change, and one with two parents.
func TestAWarmWorkspaceThatIsNotAdoptedIsRemovedAndTheIssueCheckedOutWhole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// prepare leaves the volume as the row holds it, and answers what the line that the warm
		// workspace is not adopted names, or "" where no such line is logged.
		prepare func(t *testing.T, v *warmVolume) string
	}{
		{name: "a volume that holds no warm workspace", prepare: func(*testing.T, *warmVolume) string { return "" }},
		{name: "a warm workspace no warm fill stamped", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			if err := os.Remove(v.stamp()); err != nil {
				t.Fatal(err)
			}
			return "no warm fill stamped it"
		}},
		{name: "a warm workspace another jj stamped", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			stamped, err := os.ReadFile(v.stamp())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(v.stamp(), []byte("jj 0.1.0-other\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return "jj 0.1.0-other wrote its working-copy state, and " + strings.TrimSpace(string(stamped)) + " runs here"
		}},
		{name: "a warm workspace whose stamp is a directory", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			if err := os.Remove(v.stamp()); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(v.stamp(), 0o755); err != nil {
				t.Fatal(err)
			}
			return "read " + v.stamp() + ": is a directory"
		}},
		{name: "a warm workspace whose stamp nobody may read", prepare: func(t *testing.T, v *warmVolume) string {
			if os.Geteuid() == 0 {
				t.Skip("root reads a file of mode 0")
			}
			v.fill(t)
			if err := os.Chmod(v.stamp(), 0); err != nil {
				t.Fatal(err)
			}
			return "open " + v.stamp() + ": permission denied"
		}},
		{name: "a warm fill stopped before its checkout", prepare: func(t *testing.T, v *warmVolume) string {
			req := v.req
			req.Issue = WarmIssue
			req.CheckoutSlot = func(context.Context) (func(), error) { return nil, context.Canceled }
			if p := v.provisionAs(t, req); !errors.Is(p.err, context.Canceled) {
				t.Fatalf("the warm fill whose wait for a checkout's place ended = %v, want context.Canceled", p.err)
			}
			if _, err := os.Lstat(v.stamp()); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the warm fill stopped before its checkout left a stamp: lstat = %v", err)
			}
			v.requireWarmHeld(t)
			return "not checked out"
		}},
		{name: "a whole warm workspace that kept its checkout marker", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			if err := writeCheckoutMarker(v.warm.Dir); err != nil {
				t.Fatal(err)
			}
			return "checkout marker left"
		}},
		{name: "a warm workspace whose working-copy commit holds a change", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			writeFiles(t, v.warm.Dir, map[string]string{"stray.txt": "written after the fill\n"})
			runSetup(t, v.warm.Dir, "jj", "status", "-R", v.warm.Dir)
			return `its working-copy commit is not an empty commit with one parent: ""`
		}},
		{name: "a warm workspace whose working-copy commit has two parents", prepare: func(t *testing.T, v *warmVolume) string {
			v.fill(t)
			runSetup(t, v.warm.Clone, "jj", "new", "root()", "--no-edit", "-m", "a second parent", "--ignore-working-copy", "-R", v.warm.Clone)
			second := commitOf(t, v.warm.Clone, `description(substring:"a second parent")`)
			runSetup(t, v.warm.Dir, "jj", "new", v.main, second, "-R", v.warm.Dir)
			return fmt.Sprintf("its working-copy commit is not an empty commit with one parent: %q", v.main+" "+second+"\n")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v := newWarmVolume(t, false)
			why := row.prepare(t, v)

			p := v.provision(t)
			requireSteps(t, "the issue's provision", p.steps, []string{"workspace-registration", "configuration", "checkout"}, []string{"warm-adoption"})
			if why == "" {
				requireNotAdoptedLine(t, v, p.logged)
			} else {
				line := "The volume holds the warm workspace " + v.warm.Dir + "; it is not adopted (" + why + "), so it is removed and workspace " + p.working.Dir + " is checked out whole"
				if !slices.Contains(p.logged, line) {
					t.Errorf("the issue's provision logged %q, want %q", p.logged, line)
				}
			}
			for _, line := range p.logged {
				for _, failed := range []string{"Forget the warm workspace", "Remove the git worktree entry of the warm workspace", "Remove the warm workspace", "Delete the bookmark"} {
					if strings.HasPrefix(line, failed) {
						t.Errorf("the removal of the warm workspace failed a step: %q", line)
					}
				}
			}
			v.requireWarmGone(t)
			if parent := commitOf(t, p.working.Dir, "@-"); parent != v.main {
				t.Errorf("the issue's workspace stands on %s, want main's %s", parent, v.main)
			}
			if bookmark, at := commitOf(t, p.working.Clone, p.working.Bookmark), commitOf(t, p.working.Dir, "@"); bookmark != at {
				t.Errorf("the issue's bookmark is on %s, want its working-copy commit %s", bookmark, at)
			}
			requireWholeTree(t, p.working, warmTree)
			if changed := gitChanges(t, p.working.Dir); changed != "" {
				t.Errorf("git status = %q, want nothing changed", changed)
			}
			requireNoMarker(t, p.working.Dir, checkoutMarkerFile)
		})
	}
}

// An issue's workspace whose adoption of the warm workspace was cut short carries the adoption
// marker, so the next provision resets it (workspace-reset), adopts nothing, and adds it again and
// checks it out whole (checkout): it stands on the branch's commit, holds the branch's tree with
// nothing changed for jj or git, and carries no marker, nothing is left renamed aside, and the warm
// workspace is gone. Each row cuts the adoption short at one point: once it ended, with the marker
// written again by hand; at its `jj workspace update-stale`; at its `jj new`, both once the warm
// workspace is gone; at its delete of the warm workspace's bookmark, the warm workspace forgotten
// and its directory, with no file left in it, still there; and once it moved the warm workspace's
// files into the issue's workspace and copied its state, at the `jj workspace forget` of the warm
// workspace, which is still registered and checked out by its sparse patterns but holds no file,
// the reset then deleting the files it moved. Where the warm workspace is still there, the next
// provision logs why it is not adopted and removes it, bookmark and all; where it is gone, it logs
// no such line.
func TestAnIssueWorkspaceWhoseWarmWorkspaceAdoptionWasCutShortIsAddedAgainWhole(t *testing.T) {
	t.Parallel()
	// stopAt provisions the issue with a jj whose commands that arm matches fail, and requires the
	// provision to fail there with the workspace marked.
	stopAt := func(arm string) func(t *testing.T, v *warmVolume) {
		return func(t *testing.T, v *warmVolume) {
			v.fill(t)
			tools := v.run.tools
			v.run.tools = jjTools(t, arm+") echo 'the test stops the adoption here' >&2; exit 1 ;;\n")
			p := v.provisionAs(t, v.req)
			v.run.tools = tools
			if p.err == nil || !strings.Contains(p.err.Error(), "the test stops the adoption here") {
				t.Fatalf("the provision whose adoption was stopped = %v, want the stop", p.err)
			}
			location, err := Location(v.req.StateDir, v.req.Repo, v.req.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if marked, err := hasMarker(location.Dir, adoptMarkerFile, "adoption marker"); err != nil || !marked {
				t.Fatalf("the workspace whose adoption was stopped carries the adoption marker: %v (%v), want it", marked, err)
			}
		}
	}
	checkedOut := []string{"checkout-check", "workspace-reset", "workspace-registration", "workspace-delete", "checkout"}
	const holdsNoFile = "it holds no file: an adoption moved them out and stopped before it forgot the warm workspace"
	for _, row := range []struct {
		name string
		stop func(t *testing.T, v *warmVolume)
		// why is what the next provision's line that the warm workspace is not adopted names, or
		// "" where the warm workspace is gone by then and no such line is logged.
		why string
	}{
		{name: "an adoption that ended, its marker written again", stop: func(t *testing.T, v *warmVolume) {
			v.fill(t)
			p := v.provision(t)
			requireSteps(t, "the issue's provision", p.steps, []string{"warm-adoption"}, nil)
			if err := writeMarker(p.working.Dir, adoptMarkerFile, "adoption marker"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an adoption stopped at its jj workspace update-stale", stop: stopAt("*' workspace update-stale '*")},
		{name: "an adoption stopped at its jj new", stop: stopAt("*' new '*")},
		{name: "an adoption stopped at the delete of the warm workspace's bookmark", stop: func(t *testing.T, v *warmVolume) {
			stopAt("*' bookmark delete '*")(t, v)
			if held := v.held(t); held != (warmHeld{dir: true, bookmark: true}) {
				t.Fatalf("the adoption stopped at the bookmark's delete left the warm workspace's directory, registration, git worktree entry and bookmark as %+v, want its directory and bookmark alone", held)
			}
		}, why: holdsNoFile},
		{name: "an adoption stopped once it moved the warm files, at the forget of the warm workspace", stop: func(t *testing.T, v *warmVolume) {
			stopAt("*' workspace forget "+filepath.Base(v.warm.Dir)+" '*")(t, v)
			v.requireWarmHeld(t)
			entries, err := os.ReadDir(v.warm.Dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if name := entry.Name(); name != ".jj" && name != ".git" {
					t.Fatalf("the warm workspace still holds %s, want its files moved", name)
				}
			}
		}, why: holdsNoFile},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			v := newWarmVolume(t, false)
			change := map[string]string{"alpha.txt": "alpha on the branch\n", "nested/added.txt": "added on the branch\n"}
			head := pushWarmCommit(t, v.run.remote, Bookmark(v.req.Issue), "origin/main", change, nil)
			row.stop(t, v)

			p := v.provision(t)
			requireSteps(t, "the provision after the cut-short adoption", p.steps, checkedOut, []string{"warm-adoption"})
			if row.why == "" {
				requireNotAdoptedLine(t, v, p.logged)
			} else {
				said := "The volume holds the warm workspace " + v.warm.Dir + "; it is not adopted ("
				if !slices.ContainsFunc(p.logged, func(line string) bool {
					return strings.HasPrefix(line, said) && strings.Contains(line, row.why)
				}) {
					t.Errorf("the provision after the cut-short adoption logged %q, want a line beginning %q that names %q", p.logged, said, row.why)
				}
			}
			if parent := commitOf(t, p.working.Dir, "@-"); parent != head {
				t.Errorf("the workspace stands on %s, want the branch's %s", parent, head)
			}
			requireWholeTree(t, p.working, treeWith(warmTree, change))
			if changed := gitChanges(t, p.working.Dir); changed != "" {
				t.Errorf("git status = %q, want nothing changed", changed)
			}
			requireNoMarker(t, p.working.Dir, adoptMarkerFile)
			requireNoMarker(t, p.working.Dir, checkoutMarkerFile)
			if _, err := os.Lstat(removingPath(p.working.Dir)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the reset left %s: lstat = %v, want it deleted", removingPath(p.working.Dir), err)
			}
			v.requireWarmGone(t)
		})
	}
}

// A warm fill provisions the warm workspace as any workspace is provisioned, checked out whole, and
// stamps it last with the version of the jj that runs (warm-stamp); its provision again, as a
// restarted fill runs one, keeps it, writing no file. Neither it nor a task's working copy
// (ProvisionTask) takes the warm workspace the volume holds: warmWorkspace answers none for either
// and logs nothing, and a task's working copy beside the warm workspace is checked out whole, the
// warm workspace kept as it was. An issue then adopts that same warm workspace, so it was there to
// take.
func TestAWarmFillAndATasksWorkingCopyNeverAdoptTheWarmWorkspace(t *testing.T) {
	t.Parallel()
	// notTaken requires warmWorkspace to answer none for working, log nothing, and leave the warm
	// workspace on the volume.
	notTaken := func(t *testing.T, v *warmVolume, working Workspace) {
		t.Helper()
		var logged []string
		_, _, ok, err := warmWorkspace(context.Background(), v.run, v.req.StateDir, working, func(line string) { logged = append(logged, line) })
		if err != nil || ok || len(logged) != 0 {
			t.Errorf("warmWorkspace for %s = %v, %v, logging %q, want none, no error and nothing logged", working.Dir, ok, err, logged)
		}
		v.requireWarmHeld(t)
	}
	// adoptedByAnotherIssue requires an issue's provision to adopt the warm workspace.
	adoptedByAnotherIssue := func(t *testing.T, v *warmVolume) {
		t.Helper()
		req := v.req
		req.Issue = "WIDGETS-43"
		p := v.provisionAs(t, req)
		if p.err != nil {
			t.Fatalf("the provision of WIDGETS-43: %v", p.err)
		}
		requireSteps(t, "the provision of WIDGETS-43", p.steps, []string{"warm-adoption"}, []string{"checkout"})
	}

	t.Run("the warm fill", func(t *testing.T) {
		t.Parallel()
		v := newWarmVolume(t, false)
		p := v.fill(t)
		requireSteps(t, "the warm fill", p.steps, []string{"workspace-registration", "checkout", "warm-stamp"}, []string{"warm-adoption"})
		if last := p.steps[len(p.steps)-1]; last != "warm-stamp" {
			t.Errorf("the warm fill's last step is %s, want warm-stamp", last)
		}
		version := strings.TrimSpace(runSetup(t, t.TempDir(), "jj", "--version"))
		if stamped, err := os.ReadFile(v.stamp()); err != nil || string(stamped) != version+"\n" {
			t.Errorf("the warm fill's stamp holds %q (%v), want %q", stamped, err, version+"\n")
		}
		if p.working.Dir != v.warm.Dir || p.working.Bookmark != Bookmark(WarmIssue) {
			t.Errorf("the warm fill made %s on %s, want %s on %s", p.working.Dir, p.working.Bookmark, v.warm.Dir, Bookmark(WarmIssue))
		}
		requireWholeTree(t, p.working, warmTree)
		v.requireWarmHeld(t)
		filled := fileStamps(t, v.warm.Dir)

		again := v.fill(t)
		requireSteps(t, "the warm fill again", again.steps, []string{"update-stale", "warm-stamp"}, []string{"warm-adoption", "checkout", "workspace-reset"})
		requireNotAdoptedLine(t, v, again.logged)
		if err := onlyWritten(filled, fileStamps(t, v.warm.Dir)); err != nil {
			t.Error(err)
		}
		notTaken(t, v, again.working)
		adoptedByAnotherIssue(t, v)
	})

	t.Run("a task's working copy", func(t *testing.T) {
		t.Parallel()
		v := newWarmVolume(t, false)
		v.fill(t)
		issue := v.provision(t)
		requireSteps(t, "the issue's provision", issue.steps, []string{"warm-adoption"}, nil)
		// A second fill on the volume, which then holds a warm workspace beside the issue's.
		v.fill(t)
		v.requireWarmHeld(t)
		filled := fileStamps(t, v.warm.Dir)

		const branch = "legion/WIDGETS-42.d"
		head := pushRemoteBranch(t, v.run.remote, branch, "d.txt")
		task, err := ProvisionTask(context.Background(), context.Background(), v.run, issue.working.Dir, branch, v.req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask(%s): %v", branch, err)
		}
		if parent := commitOf(t, task.Dir, "@-"); parent != head {
			t.Errorf("the task's working copy stands on %s, want the branch's %s", parent, head)
		}
		requireWholeTree(t, task, treeWith(warmTree, map[string]string{"d.txt": "pushed from another clone\n"}))
		if err := onlyWritten(filled, fileStamps(t, v.warm.Dir)); err != nil {
			t.Error(err)
		}
		notTaken(t, v, task)
		adoptedByAnotherIssue(t, v)
	})
}

// The check that only the files a branch changes are written (onlyWritten) can fail, for the reason
// it exists: on a volume whose warm workspace is removed before the issue's provision, the issue's
// workspace is added and checked out whole, every file of it written, and the check, run as the
// adoption's first test runs it, fails, naming every file.
func TestTheWarmWorkspaceRewriteCheckFailsOnAWholeCheckout(t *testing.T) {
	t.Parallel()
	v := newWarmVolume(t, false)
	v.fill(t)
	before := fileStamps(t, v.warm.Dir)
	change := map[string]string{"alpha.txt": "alpha on the branch\n", "nested/added.txt": "added on the branch\n"}
	head := pushWarmCommit(t, v.run.remote, Bookmark(v.req.Issue), "origin/main", change, []string{"beta.txt"})
	runSetup(t, v.warm.Clone, "jj", "workspace", "forget", filepath.Base(v.warm.Dir), "--ignore-working-copy", "-R", v.warm.Clone)
	if err := os.RemoveAll(v.warm.Dir); err != nil {
		t.Fatal(err)
	}

	p := v.provision(t)
	requireSteps(t, "the issue's provision", p.steps, []string{"checkout"}, []string{"warm-adoption"})
	tree := treeWith(warmTree, change, "beta.txt")
	requireWholeTree(t, p.working, tree)
	if parent := commitOf(t, p.working.Dir, "@-"); parent != head {
		t.Errorf("the workspace stands on %s, want the branch's %s", parent, head)
	}
	after := fileStamps(t, p.working.Dir)
	err := onlyWritten(before, after, "alpha.txt", "nested/added.txt")
	if err == nil {
		t.Fatal("the check that only the branch's files are written passed on a workspace checked out whole")
	}
	t.Logf("on a workspace checked out whole the check fails, as it must: %v", err)
	if written, every := writtenSince(before, after), slices.Sorted(maps.Keys(tree)); !slices.Equal(written, every) {
		t.Errorf("the files written into the workspace checked out whole are %q, want every file %q", written, every)
	}
}
