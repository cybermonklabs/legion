package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// The lines a run reports of a tip it did not save, and of a working copy no git worktree names.
const (
	unsavedLine = ": origin lacks it and no saved working copy holds it; not saved"
	unnamedLine = ": not read: no git worktree of a clone on the disk names it, so the run cannot say which commit it stands on or compare its files"
)

// wantLines fails the test unless the run exited want and its report holds each of lines.
func wantLines(t *testing.T, code int, stdout, stderr string, want int, lines ...string) {
	t.Helper()
	var missing []string
	for _, line := range lines {
		if !hasLine(stdout, line) {
			missing = append(missing, line)
		}
	}
	if code != want || len(missing) > 0 {
		t.Fatalf("save-workspaces exited %d, want %d; report:\n%s\nwant the lines:\n%s\nstderr:\n%s", code, want, stdout, strings.Join(missing, "\n"), stderr)
	}
}

// jjPod is WID-1's pod made with the jj the worker image runs: a colocated jj clone of origin, and
// the jj workspace wid-1 at main, a git worktree of the clone at the place the layout gives WID-1's
// own copy, named as Legion names it, for its directory. run runs that jj in a directory and
// answers what it printed.
func jjPod(t *testing.T, f *saveFixture) (run func(dir string, args ...string) string, one *fakePod, copied string) {
	t.Helper()
	jj := fixturegit.PinnedJJ(t)
	run = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(jj, args...)
		cmd.Dir, cmd.Env = dir, f.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("jj %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	one = &fakePod{name: "legion-widgets-wid-1", issue: "WID-1", phase: "Running", root: realDir(t, t.TempDir()), checker: f.checker}
	f.pods.add(one)
	run(one.root, "git", "clone", "--quiet", "--colocate", f.origin, one.clone())
	copied = filepath.Join(one.root, "legion", "workspaces", "acme", "widgets", "wid-1")
	if err := os.MkdirAll(filepath.Dir(copied), 0o755); err != nil {
		t.Fatal(err)
	}
	run(one.clone(), "workspace", "add", "--quiet", "--name", "wid-1", "-r", "main", copied)
	return run, one, copied
}

// A commit origin lacks that a ref of the clone holds is reported by what names it, whatever the
// ref: the clone's own HEAD, a ref of no common name, refs/notes, refs/stash and the stash before
// it in its reflog, an annotated tag and a plain one, and a ref of a git worktree's own. None is
// pushed, and the run exits 1. After `git stash` the copy's files match its HEAD, so the copy
// itself reads as clean.
func TestProjectSaveWorkspacesListsEachRefWhoseCommitsOriginLacks(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	copied := f.copyOf(one, "wid-1", "legion/WID-1")
	clone := one.clone()
	clean := f.git(copied, "rev-parse", "HEAD")
	tree := f.git(clone, "rev-parse", clean+"^{tree}")
	work := func(message string) string { return f.git(clone, "commit-tree", tree, "-p", clean, "-m", message) }

	f.write(copied, "README.md", "the first stashed edit\n")
	f.git(copied, "stash", "-q")
	older := f.git(copied, "rev-parse", "refs/stash")
	f.write(copied, "README.md", "the second stashed edit\n")
	f.git(copied, "stash", "-q")
	newer := f.git(copied, "rev-parse", "refs/stash")
	tagged := work("work only a tag holds")
	f.git(clone, "tag", "local-tag", tagged)
	f.git(clone, "tag", "-a", "-m", "an annotated tag", "annotated", work("work only an annotated tag holds"))
	annotated := f.git(clone, "rev-parse", "refs/tags/annotated")
	f.git(clone, "notes", "add", "-m", "a note only the pod holds", clean)
	notes := f.git(clone, "rev-parse", "refs/notes/commits")
	kept := work("work only a ref of another name holds")
	f.git(clone, "update-ref", "refs/kept/work", kept)
	bisect := work("work only a worktree's own ref holds")
	f.write(filepath.Join(clone, ".git", "worktrees", "wid-1", "refs", "bisect"), "bad", bisect+"\n")
	head := work("work only the clone's HEAD names")
	f.write(filepath.Join(clone, ".git"), "HEAD", head+"\n")
	one.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		"  acme/widgets wid-1 at "+clean+": nothing origin lacks; no uncommitted change to a tracked file",
		"  acme/widgets HEAD at "+head+unsavedLine,
		"  acme/widgets ref refs/kept/work at "+kept+unsavedLine,
		"  acme/widgets ref refs/notes/commits at "+notes+unsavedLine,
		"  acme/widgets ref refs/stash at "+newer+unsavedLine,
		"  acme/widgets tag annotated at "+annotated+unsavedLine,
		"  acme/widgets tag local-tag at "+tagged+unsavedLine,
		"  acme/widgets worktree wid-1's ref refs/bisect/bad at "+bisect+unsavedLine,
		"  acme/widgets stash@{1} at "+older+unsavedLine,
		"saved 0 working copies to branches; not saved: 0 uncommitted changes in 0 working copies, 8 refs or jj heads; failed: 0",
	)
	if got := f.legionBranches(); got != branches {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s", got, branches)
	}
}

// The reviewer's jj fixture, with the jj the worker image runs: in a jj workspace that is a git
// worktree of a colocated clone, `jj commit` and then `jj new main` leave a side head that no
// working copy, bookmark or git branch reaches, which git holds only under refs/jj/keep; an edit
// stashed with git is in refs/stash alone; and a new file jj then snapshotted is in the
// workspace's working-copy commit, a child of the copy's HEAD. That commit is a commit like any
// other: the run pushes it in place of the copy's HEAD, by its id, to the copy's branch, and the
// file it holds counts as saved. The run reads jj's visible heads from its operation log and view,
// lists the side head and the stash, and exits 1 for them. It does not list the clone's own empty
// working-copy commit, which is a visible head too but holds no work.
func TestProjectSaveWorkspacesListsAHeadOnlyJJShows(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	run, one, copied := jjPod(t, f)
	f.write(copied, "side.txt", "side work\n")
	run(copied, "commit", "--quiet", "-m", "side work only jj keeps")
	side := run(copied, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
	run(copied, "new", "--quiet", "main")
	f.write(copied, "README.md", "an edit git stashed\n")
	f.git(copied, "stash", "-q")
	stash := f.git(copied, "rev-parse", "refs/stash")
	f.write(copied, "wip.txt", "work jj snapshotted\n")
	run(copied, "status")
	wip := run(copied, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	main := f.git(f.origin, "rev-parse", "main")
	one.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	branch := "legion/WID-1.cutover-" + saveDate
	wantLines(t, code, stdout, stderr, 1,
		"  acme/widgets wid-1 at "+main+": 1 commit origin lacks up to jj's working-copy commit "+wip+", pushed to "+branch+
			" (new branch); no uncommitted change to a tracked file (a file that matches jj's working-copy commit "+wip+", which origin holds, counts as saved)",
		"  acme/widgets ref refs/stash at "+stash+unsavedLine,
		"  acme/widgets jj head at "+side+unsavedLine,
		"saved 1 working copy to branches; not saved: 0 uncommitted changes in 0 working copies, 2 refs or jj heads; failed: 0",
	)
	if strings.Contains(stdout, "jj working copy of workspace") {
		t.Fatalf("report:\n%s\nwant no line of the working-copy commit the run pushed", stdout)
	}
	if got, want := f.legionBranches(), strings.Join(slices.Sorted(slices.Values(append(strings.Split(branches, "\n"), branch+" "+wip))), "\n"); got != want {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant:\n%s", got, want)
	}
}

// A working-copy commit that origin already holds, as after a role's `jj git push --change @`, is
// saved though the run pushes nothing: the copy has nothing origin lacks, and a file that matches
// the commit counts as saved, though neither the copy's HEAD nor its git index holds the file.
func TestProjectSaveWorkspacesCountsAWorkingCopyCommitOriginHoldsAsSaved(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	run, one, copied := jjPod(t, f)
	f.write(copied, "wip.txt", "work jj snapshotted\n")
	run(copied, "status")
	wip := run(copied, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	f.git(one.clone(), "push", "-q", "origin", wip+":refs/heads/wip")
	main := f.git(f.origin, "rev-parse", "main")
	one.asMounted(t)

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 0,
		"  acme/widgets wid-1 at "+main+": nothing origin lacks; no uncommitted change to a tracked file (a file that matches jj's working-copy commit "+wip+
			", which origin holds, counts as saved)")
}

// The git worktree's HEAD can be stale after a jj rewrite. It must not prevent saving the
// working-copy commit; an unrelated HEAD with work origin lacks remains separately reported.
func TestProjectSaveWorkspacesSavesJJWorkingCopyWithUnrelatedGitHead(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	run, pod, copied := jjPod(t, f)
	f.write(copied, "wip.txt", "snapshotted work\n")
	run(copied, "status")
	wip := run(copied, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	main := f.git(f.origin, "rev-parse", "main")
	stale := f.git(pod.clone(), "commit-tree", main+"^{tree}", "-p", main, "-m", "unrelated git work")
	pod.asMounted(t)
	f.write(filepath.Join(pod.clone(), ".git", "worktrees", "wid-1"), "HEAD", stale+"\n")

	code, stdout, stderr := f.run(f.daemon(true))
	branch := "legion/WID-1.cutover-" + saveDate
	wantLines(t, code, stdout, stderr, 1,
		"  acme/widgets wid-1 at "+stale+": 1 commit origin lacks up to jj's working-copy commit "+wip+", pushed to "+branch+
			" (new branch); no uncommitted change to a tracked file (a file that matches jj's working-copy commit "+wip+", which origin holds, counts as saved)",
		"  acme/widgets worktree wid-1's HEAD at "+stale+unsavedLine)
	if got := f.git(f.origin, "rev-parse", branch); got != wip {
		t.Fatalf("origin's %s = %s; want working-copy commit %s", branch, got, wip)
	}
}

// An unborn git HEAD does not prevent saving a real jj working-copy commit.
func TestProjectSaveWorkspacesSavesJJWorkingCopyWithUnbornGitHead(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	run, pod, copied := jjPod(t, f)
	f.write(copied, "wip.txt", "snapshotted work\n")
	run(copied, "status")
	wip := run(copied, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	pod.asMounted(t)
	f.write(filepath.Join(pod.clone(), ".git", "worktrees", "wid-1"), "HEAD", "ref: refs/jj/root\n")

	code, stdout, stderr := f.run(f.daemon(true))
	if code != 0 {
		t.Fatalf("save-workspaces exited %d, want 0; report:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	branch := "legion/WID-1.cutover-" + saveDate
	if got := f.git(f.origin, "rev-parse", branch); got != wip {
		t.Fatalf("origin's %s = %s; want working-copy commit %s", branch, got, wip)
	}
}

// A directory of the workspaces layout that holds a .git or a .jj and that no git worktree of a
// clone on the disk names is reported as not read: a jj workspace with no .git and no worktree
// record beside the issue's own copy, and a working copy of a repository the disk holds no clone
// of. So is a copy whose jj pointer climbs into another clone's jj repository, whose commits are in
// no view the run reads. The run exits 1.
func TestProjectSaveWorkspacesListsAWorkingCopyNoWorktreeNames(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	copied := f.copyOf(one, "wid-1", "legion/WID-1")
	clean := f.git(copied, "rev-parse", "HEAD")
	one.asMounted(t)
	elsewhere := "../../../../../repos/github.com/acme/widgets/../gizmos/.jj/repo"
	f.write(filepath.Join(copied, ".jj"), "repo", elsewhere)
	workspaces := filepath.Join(one.root, "legion", "workspaces")
	f.write(filepath.Join(workspaces, "acme", "widgets", "wid-1.docs", ".jj"), "repo", "../../../../../repos/github.com/acme/widgets/.jj/repo")
	f.write(filepath.Join(workspaces, "acme", "gizmos", "wid-1"), ".git", "gitdir: /legion/repos/github.com/acme/gizmos/.git/worktrees/wid-1\n")

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		"  acme/widgets wid-1 at "+clean+": not read: its .jj/repo names "+elsewhere+", not the clone's own jj repository, so jj's commits there are in no view the run reads",
		"  working copy /legion/workspaces/acme/gizmos/wid-1"+unnamedLine,
		"  working copy /legion/workspaces/acme/widgets/wid-1.docs"+unnamedLine,
	)
}

// A clone whose origin the run could not fetch is reported as not read, though it holds no
// working copy, and the run exits 1.
func TestProjectSaveWorkspacesReportsAClonesOriginItCouldNotFetch(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	f.pod("legion-widgets-wid-1", "WID-1")
	gone := filepath.Join(realDir(t, t.TempDir()), "gone.git")
	f.remote = func(ghrepo.Repository) string { return gone }

	code, stdout, stderr := f.run(f.daemon(true))
	prefix := "  acme/widgets: not read: its origin could not be fetched, so none of its refs and jj heads was compared with origin: "
	if code != 1 || !slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool { return strings.HasPrefix(line, prefix) }) {
		t.Fatalf("save-workspaces exited %d, want 1; report:\n%s\nwant a line that begins:\n%s\nstderr:\n%s", code, stdout, prefix, stderr)
	}
}

// A kept volume of the project that no running issue pod mounts is reported as not read, by its
// claim and its issue, and the run exits 1; one a running pod mounts is that pod's to read.
func TestProjectSaveWorkspacesReportsAKeptVolumeNoRunningPodMounts(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	one.claims = []string{"issue-legion-widgets-wid-1"}
	f.copyOf(one, "wid-1", "legion/WID-1")
	one.asMounted(t)
	f.pods.kept = []keptVolume{{name: "issue-legion-widgets-wid-1", issue: "WID-1"}, {name: "issue-legion-widgets-wid-3", issue: "WID-3"}}

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		"kept volume issue-legion-widgets-wid-3 (WID-3): not read: no running issue pod of the project mounts it, so what its issue's roles left on it is on no disk the run read")
	if strings.Contains(stdout, "kept volume issue-legion-widgets-wid-1 ") {
		t.Fatalf("report:\n%s\nwant no line of the kept volume the running pod of WID-1 mounts", stdout)
	}
}

// The repository a push goes to is the one the daemon's record of the pod's issue names, never one
// a directory of the pod's disk names: a clone a role planted at repos/github.com/acme/gadgets,
// with a git worktree at the place the layout gives WID-1's copy of acme/gadgets, is fetched from
// nowhere and pushed nowhere. The run lists the planted copy's commit, pushes the issue's own copy
// to acme/widgets, and exits 1.
func TestProjectSaveWorkspacesPushesNothingOfAClonesOfAnotherRepository(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	gadgets := filepath.Join(realDir(t, t.TempDir()), "gadgets.git")
	f.git(filepath.Dir(gadgets), "clone", "-q", "--bare", f.origin, gadgets)
	f.remote = func(repo ghrepo.Repository) string {
		if repo.String() == "acme/gadgets" {
			return gadgets
		}
		return f.origin
	}
	one := f.pod("legion-widgets-wid-1", "WID-1")
	own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
	planted := filepath.Join(one.root, "legion", "repos", "github.com", "acme", "gadgets")
	f.git(one.root, "clone", "-q", "--no-hardlinks", gadgets, planted)
	dir := filepath.Join(one.root, "legion", "workspaces", "acme", "gadgets", "wid-1")
	f.git(planted, "worktree", "add", "-q", "--detach", dir, "origin/main")
	role := f.commit(dir, "role.txt", "a commit a role made for another repository\n")
	one.asMounted(t)

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		"  acme/gadgets: not read: the daemon's record of WID-1 names acme/widgets, not this one, so the run fetched and pushed nothing of this clone; read what is listed below it and push what you keep by hand",
		"  acme/gadgets wid-1 at "+role+": not compared with origin, and not pushed",
		"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file",
	)
	if got := f.git(gadgets, "for-each-ref", "--format=%(refname)", "refs/heads/legion/"); got != "refs/heads/legion/WID-1\nrefs/heads/legion/WID-2" {
		t.Fatalf("acme/gadgets holds the branches\n%s\nafter the run; want only the two it was cloned with", got)
	}
	held := exec.Command("git", "cat-file", "-e", role+"^{commit}")
	held.Dir, held.Env = gadgets, f.env
	if held.Run() == nil {
		t.Fatalf("acme/gadgets holds %s, the commit a role planted, after the run", role)
	}
}

// A PR head does not grant permission to push a workflow to the base repository.
func TestProjectSaveWorkspacesWithholdsWorkflowOnlyOnPullRequestHead(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	dir := f.copyOf(one, "wid-1", "legion/WID-1")
	workflow := f.commit(dir, ".github/workflows/ci.yaml", "on: [push, workflow_dispatch]\n")
	f.git(one.clone(), "push", "-q", f.origin, workflow+":refs/pull/5/head")
	head := f.commit(dir, "work.txt", "work after the pull request head\n")
	one.asMounted(t)
	code, stdout, stderr := f.run(f.daemon(true))
	if code != 1 || !strings.Contains(stdout, "its commits change .github/workflows/ci.yaml") {
		t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant workflow refusal", code, stdout, stderr)
	}
	if f.originHas(head) {
		t.Fatalf("origin holds %s after the refused push", head)
	}
}

// A pod carries the digest of a shared leak check the operator's machine resolves: the push runs
// under that check and proceeds, with no "no shared leak check" note on its line.
func TestProjectSaveWorkspacesPushesUnderThePodsResolvedChecker(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	head := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "work.txt", "work\n")
	one.asMounted(t)
	// An operator's inherited digest must not override the issue pod's digest.
	f.gitEnv = append(slices.Clone(f.env), leakguard.CheckerVar+"="+strings.Repeat("cd", 32))
	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 0,
		"  acme/widgets wid-1 at "+head+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file")
	if !f.originHas(head) {
		t.Fatalf("origin lacks %s after the push under the pod's checker", head)
	}
	if strings.Contains(stdout, "no shared leak check") {
		t.Fatalf("the report notes no shared check, but the pod carries a resolvable checker:\n%s", stdout)
	}
}

// A pod carries a checker the operator's machine cannot resolve to: the shared check it finds has
// another manifest digest, so the guard refuses the push, names it, and origin does not hold the
// commit.
func TestProjectSaveWorkspacesRefusesWhenThePodsCheckerIsNotTheResolvedCheck(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("check_missing_%t", missing), func(t *testing.T) {
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			one.checker = strings.Repeat("ab", 32)
			head := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "work.txt", "work\n")
			one.asMounted(t)
			want := "is not the one the deployment names"
			if missing {
				f.gitEnv = append(slices.Clone(f.env), "PATH=/usr/bin:/bin", leakguard.CheckVar+"=", "XDG_CONFIG_HOME="+t.TempDir())
				want = leakguard.WhyNoCheck
			}
			code, stdout, stderr := f.run(f.daemon(true))
			if code != 1 || !strings.Contains(stdout, want) || f.originHas(head) {
				t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant %q and no push", code, stdout, stderr, want)
			}
		})
	}
}

// A pod with no recorded checker uses the operator's check when one resolves.
func TestProjectSaveWorkspacesUsesTheOperatorCheckWhenThePodRecordsNoDigest(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("operator_check_named_%t", named), func(t *testing.T) {
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			one.checker = ""
			clean := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "work.txt", "work\n")
			one.asMounted(t)
			check := ""
			if named {
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses)
			}
			f.gitEnv = append(slices.Clone(f.env), leakguard.CheckVar+"="+check, "XDG_CONFIG_HOME="+t.TempDir())
			code, stdout, stderr := f.run(f.daemon(true))
			if named {
				if code != 1 || !strings.Contains(stdout, "the leak guard refused the push") || f.originHas(clean) {
					t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant the operator's rejecting check to refuse the push", code, stdout, stderr)
				}
				return
			}
			line := "  acme/widgets wid-1 at " + clean + ": 1 commit origin lacks, pushed to legion/WID-1.cutover-" + saveDate + " (new branch), pod records no shared checker digest; no uncommitted change to a tracked file"
			wantLines(t, code, stdout, stderr, 0, line)
			if !f.originHas(clean) {
				t.Fatalf("origin lacks clean commit %s", clean)
			}
		})
	}
	t.Run("private rules still refuse", func(t *testing.T) {
		f := newSaveFixture(t)
		one := f.pod("legion-widgets-wid-1", "WID-1")
		one.checker = ""
		leaked := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "notes.md", "the build box is "+leakguardtest.RulesHost+"\n")
		one.asMounted(t)
		f.gitEnv = append(slices.Clone(f.env), leakguard.CheckVar+"=", "XDG_CONFIG_HOME="+t.TempDir())
		code, stdout, stderr := f.run(f.daemon(true))
		if code != 1 || !strings.Contains(stdout, leakguardtest.RulesHostClass) || f.originHas(leaked) {
			t.Fatalf("exit %d; stdout:\n%s\nstderr:\n%s\nwant private-name refusal and no push", code, stdout, stderr)
		}
	})
}

// A commit the leak guard refuses is not pushed: the copy's line says the guard refused its commits
// and the guard's own report follows it, naming the rule that matched, and the run exits 1. Every
// push passes the guard first, so another copy's clean commit still goes to its branch.
func TestProjectSaveWorkspacesPushesNoCommitTheLeakGuardRefuses(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	leaked := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "notes.md", "the build box is "+leakguardtest.RulesHost+"\n")
	clean := f.commit(f.copyOf(one, "wid-1.impl", "legion/WID-1"), "impl.txt", "a task's work\n")
	one.asMounted(t)
	clean1 := f.git(f.origin, "rev-parse", "legion/WID-1")

	code, stdout, stderr := f.run(f.daemon(true))
	line := "  acme/widgets wid-1 at " + leaked + ": 1 commit origin lacks, not pushed: the leak guard refused the push, so read its report and retry once it clears the commits; no uncommitted change to a tracked file"
	wantLines(t, code, stdout, stderr, 1, line)
	lines := strings.Split(stdout, "\n")
	at := slices.Index(lines, line)
	if at+1 >= len(lines) || !strings.HasPrefix(lines[at+1], "    ") || !strings.Contains(stdout, leakguardtest.RulesHostClass) {
		t.Fatalf("report:\n%s\nwant the guard's report below the copy's line, naming %q", stdout, leakguardtest.RulesHostClass)
	}
	want := strings.Join([]string{
		"legion/WID-1 " + clean1,
		"legion/WID-1.cutover-" + saveDate + ".impl " + clean,
		"legion/WID-2 " + clean1,
	}, "\n")
	if got := f.legionBranches(); got != want || f.originHas(leaked) {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant:\n%s\nand origin without %s", got, want, leaked)
	}
}

// The names a role chose reach the operator's terminal escaped: the id of a git worktree record,
// which names a directory of the workspaces that is no working copy of the issue, and a directory
// no worktree names, each with an escape and a newline in it. No ESC or BEL of theirs is in the
// report, and neither forges a line.
func TestProjectSaveWorkspacesEscapesTheNamesARoleChose(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	one := f.pod("legion-widgets-wid-1", "WID-1")
	clean := f.git(one.clone(), "rev-parse", "origin/legion/WID-1")
	f.copyOf(one, "wid-1", "legion/WID-1")
	one.asMounted(t)
	record := filepath.Join(one.clone(), ".git", "worktrees", "odd\x1b[31m\nforged line")
	f.write(record, "HEAD", clean+"\n")
	f.write(record, "gitdir", "/legion/workspaces/acme/widgets/elsewhere/.git\n")
	f.write(filepath.Join(one.root, "legion", "workspaces", "acme", "widgets", "stray\x1b]0;title\a\nforged"), ".git", "gitdir: /legion/nowhere\n")

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		`  acme/widgets worktree odd\x1b[31m\nforged line at `+clean+`: not read: its record names /legion/workspaces/acme/widgets/elsewhere/.git, which is no working copy of WID-1, so the run did not read it`,
		`  working copy /legion/workspaces/acme/widgets/stray\x1b]0;title\a\nforged`+unnamedLine,
	)
	if strings.ContainsAny(stdout, "\x1b\a") || hasLine(stdout, "forged line") || slices.ContainsFunc(strings.Split(stdout, "\n"), func(line string) bool { return strings.HasPrefix(line, "forged") }) {
		t.Fatalf("the report holds a role's control character or a line it forged:\n%q", stdout)
	}
}

// A jj workspace that `jj sparse set` narrowed to docs/ holds no README.md on its disk, and jj
// writes the git index of the workspace with each file outside its patterns marked skip-worktree,
// which the comparison reads as no deletion: the copy reads as clean, and the run exits 0.
func TestProjectSaveWorkspacesReadsASparseJJWorkspaceAsClean(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	run, one, copied := jjPod(t, f)
	run(copied, "sparse", "set", "--clear", "--add", "docs")
	if _, err := os.Lstat(filepath.Join(copied, "README.md")); !os.IsNotExist(err) {
		t.Fatalf("README.md in the sparse workspace: %v; the case needs it off the disk", err)
	}
	main := f.git(f.origin, "rev-parse", "main")
	one.asMounted(t)

	code, stdout, stderr := f.run(f.daemon(true))
	prefix := "  acme/widgets wid-1 at " + main + ": nothing origin lacks; "
	lines := strings.Split(stdout, "\n")
	if code != 0 || !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, prefix) }) ||
		slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, "    D ") }) {
		t.Fatalf("save-workspaces exited %d, want 0; report:\n%s\nwant a line that begins %q, and no file listed as deleted\nstderr:\n%s", code, stdout, prefix, stderr)
	}
}

// A git worktree whose record names a directory outside the workspaces layout, as the record of
// the pre-push step's scratch checkout below TMPDIR does where a kill or its cleanup's bound left
// it, is no working copy of the issue, and does not fail the pod: the run pushes nothing of it,
// compares its HEAD with origin as it compares a ref, and its tracked files as it compares a
// copy's. One whose directory is gone and whose HEAD origin holds leaves the run's exit 0; one
// with a commit and an edit of its own has both listed, and the run exits 1.
func TestProjectSaveWorkspacesReadsAWorktreeOutsideTheWorkspacesAsNoCopy(t *testing.T) {
	t.Parallel()
	scratch := filepath.Join("legion", "scratch", "tmp", "tmp.prepush", "scratch", "c0ffee", "prepush.1", "worktrees", "check")
	outside := "  acme/widgets worktree check at "
	words := ": outside the workspaces, so nothing of it is pushed; its HEAD is compared with origin as a ref is; "
	t.Run("its record alone", func(t *testing.T) {
		t.Parallel()
		f := newSaveFixture(t)
		one := f.pod("legion-widgets-wid-1", "WID-1")
		clean := f.git(one.clone(), "rev-parse", "origin/legion/WID-1")
		f.copyOf(one, "wid-1", "legion/WID-1")
		dir := filepath.Join(one.root, scratch)
		f.git(one.clone(), "worktree", "add", "-q", "--detach", dir, "origin/legion/WID-1")
		one.asMounted(t)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := f.run(f.daemon(true))
		wantLines(t, code, stdout, stderr, 0,
			"  acme/widgets wid-1 at "+clean+": nothing origin lacks; no uncommitted change to a tracked file",
			outside+clean+words+"its directory is gone, so no uncommitted change was read")
	})
	t.Run("work of its own", func(t *testing.T) {
		t.Parallel()
		f := newSaveFixture(t)
		one := f.pod("legion-widgets-wid-1", "WID-1")
		f.copyOf(one, "wid-1", "legion/WID-1")
		dir := filepath.Join(one.root, scratch)
		f.git(one.clone(), "worktree", "add", "-q", "--detach", dir, "origin/legion/WID-1")
		own := f.commit(dir, "scratch.txt", "work only the scratch checkout holds\n")
		f.write(dir, "README.md", "widgets, edited in the scratch checkout\n")
		one.asMounted(t)
		branches := f.legionBranches()

		code, stdout, stderr := f.run(f.daemon(true))
		wantLines(t, code, stdout, stderr, 1,
			outside+own+words+"1 uncommitted change to a tracked file, not saved:",
			"    M README.md",
			"  acme/widgets worktree check's HEAD at "+own+unsavedLine)
		if got := f.legionBranches(); got != branches || f.originHas(own) {
			t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s", got, branches)
		}
	})
}

// legion/WID-1.cutover-<date> is also the branch of a task of WID-1 whose slug is cutover-<date>,
// which a person can delete with its task. Where origin's branch of that name already holds the
// copy's commit, at a tip no run in this work directory pushed, the run does not count the commit
// as saved: it refuses the copy, leaves the branch where it is, and exits 1.
func TestProjectSaveWorkspacesCountsNoBranchItDidNotPushAsSavingACopy(t *testing.T) {
	t.Parallel()
	f := newSaveFixture(t)
	branch := "legion/WID-1.cutover-" + saveDate
	one := f.pod("legion-widgets-wid-1", "WID-1")
	copied := f.copyOf(one, "wid-1", "legion/WID-1")
	own := f.commit(copied, "own.txt", "the issue's own work\n")
	f.git(copied, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	one.asMounted(t)
	branches := f.legionBranches()

	code, stdout, stderr := f.run(f.daemon(true))
	wantLines(t, code, stdout, stderr, 1,
		"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, not pushed: origin already holds "+branch+" at "+own+
			", which no run in this work directory pushed: it can be the branch of a task of that slug, so push the commits by hand to a branch of another name; no uncommitted change to a tracked file")
	if got := f.legionBranches(); got != branches {
		t.Fatalf("origin's legion/ branches after the run:\n%s\nwant them unchanged:\n%s", got, branches)
	}
}

// Two pods can hold one commit origin lacks, and the fetch of the other pod can store it in
// origin's clone after this pod's read of what the clone lacks and before this pod's bundle, which
// then leaves it out, or holds nothing at all. The clone holds the commit either way, checked as it
// entered, so the copy is saved as any other. Here the commits of a pod of WID-9 are stored just
// before the bundle of WID-1's pod is made: one of its two copies' commits, and then both.
func TestProjectSaveWorkspacesSavesACommitAnotherPodsFetchStoredFirst(t *testing.T) {
	t.Parallel()
	for name, both := range map[string]bool{"one of the pod's commits": false, "each commit of the pod": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newSaveFixture(t)
			one := f.pod("legion-widgets-wid-1", "WID-1")
			own := f.commit(f.copyOf(one, "wid-1", "legion/WID-1"), "own.txt", "the issue's own work\n")
			task := f.commit(f.copyOf(one, "wid-1.impl", "legion/WID-1"), "impl.txt", "a task's work\n")
			other := filepath.Join(realDir(t, t.TempDir()), "other.git")
			f.git(filepath.Dir(other), "init", "-q", "--bare", other)
			stored := []string{own}
			if both {
				stored = append(stored, task)
			}
			for i, commit := range stored {
				f.git(one.clone(), "push", "-q", other, fmt.Sprintf("%s:refs/heads/stored-%d", commit, i))
			}
			one.asMounted(t)
			clone := filepath.Join(f.work, "clones", "acme", "widgets.git")
			var once sync.Once
			f.aroundBundle = func(_ string, bundle func() ([]byte, error)) ([]byte, error) {
				once.Do(func() {
					for i := range stored {
						cmd := exec.Command("git", "fetch", "-q", other, fmt.Sprintf("refs/heads/stored-%d:refs/legion-cutover/legion-widgets-wid-9/save-%d", i, i))
						cmd.Dir, cmd.Env = clone, f.env
						if out, err := cmd.CombinedOutput(); err != nil {
							t.Errorf("store the other pod's commit in origin's clone: %v: %s", err, out)
						}
					}
				})
				return bundle()
			}

			code, stdout, stderr := f.run(f.daemon(true))
			wantLines(t, code, stdout, stderr, 0,
				"  acme/widgets wid-1 at "+own+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+" (new branch); no uncommitted change to a tracked file",
				"  acme/widgets wid-1.impl at "+task+": 1 commit origin lacks, pushed to legion/WID-1.cutover-"+saveDate+".impl (new branch); no uncommitted change to a tracked file")
		})
	}
}
