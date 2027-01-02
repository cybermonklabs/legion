package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// jjOut runs jj on the repository at dir with no snapshot of a working copy and returns its
// standard output.
func jjOut(t testing.TB, dir string, args ...string) string {
	t.Helper()
	argv := slices.Concat([]string{"jj"}, args, []string{"--ignore-working-copy", "-R", dir})
	return strings.TrimSpace(fixturegit.Runner{TB: t, Env: setupEnvironment()}.Out(dir, argv...))
}

// unreached lists the commits of the history of commit that refs do not reach in the clone's Git.
// The read takes no shallow graft and fetches nothing, so a history the clone lacks fails the test.
func unreached(t *testing.T, clone, commit string, refs ...string) []string {
	t.Helper()
	argv := slices.Concat([]string{"git", "--no-pager", "--no-lazy-fetch", "--shallow-file", "", "--git-dir=" + filepath.Join(clone, ".git"),
		"rev-list", commit, "--not"}, refs)
	return strings.Fields(fixturegit.Runner{TB: t, Env: setupEnvironment()}.Out(clone, argv...))
}

// requireOneCommitPastOrigin fails the test unless the clone's Git holds the commit and origin's
// branches reach all of its history but the commit itself.
func requireOneCommitPastOrigin(t *testing.T, clone, commit, what string) {
	t.Helper()
	if got := unreached(t, clone, commit, "--remotes=origin"); !slices.Equal(got, []string{commit}) {
		t.Errorf("origin's branches leave %q of the history of %s, %s, unreached in the clone's Git; want %s alone", got, what, commit, commit)
	}
}

// requireStartsAt fails the test unless the workspace's working copy is an empty commit with no
// description whose one parent is the commit want, the repository has no visible head that no
// working copy, bookmark or tag reaches, and every local bookmark is at the commit origin's branch
// of its name is at.
func requireStartsAt(t testing.TB, working Workspace, want, what string) {
	t.Helper()
	requireEmptyWorkingCopy(t, working.Dir, what)
	if got := jjOut(t, working.Dir, "log", "-r", "parents(@)", "--no-graph", "-T", `commit_id ++ "\n"`); got != want {
		t.Errorf("%s's working copy stands on %q, want %s", what, got, want)
	}
	if heads := unreachedHeads(t, working.Dir); len(heads) != 0 {
		t.Errorf("%s leaves side heads %q that no working copy, bookmark or tag reaches, want none", what, heads)
	}
	if stray := strayBookmarks(t, working.Dir); len(stray) != 0 {
		t.Errorf("%s holds local bookmarks %q that origin holds at no commit or at another one, want none", what, stray)
	}
}

// requireEmptyWorkingCopy fails the test unless the working copy of the workspace at dir is an
// empty commit with no description.
func requireEmptyWorkingCopy(t testing.TB, dir, what string) {
	t.Helper()
	if empty := jjOut(t, dir, "log", "-r", `@ & empty() & description(exact:"")`, "--no-graph", "-T", "commit_id"); empty == "" {
		t.Errorf("%s's working copy holds a change or a description, want an empty commit", what)
	}
}

// unreachedHeads lists, sorted, the visible heads of the repository at dir that no working copy,
// bookmark, remote bookmark or tag reaches.
func unreachedHeads(t testing.TB, dir string) []string {
	t.Helper()
	heads := strings.Fields(jjOut(t, dir, "log", "-r", "heads(visible() ~ ::(working_copies() | bookmarks() | remote_bookmarks() | tags()))",
		"--no-graph", "-T", `commit_id ++ "\n"`))
	slices.Sort(heads)
	return heads
}

// strayBookmarks lists, sorted, the local bookmarks of the repository at dir that origin holds at
// no commit or at other commits.
func strayBookmarks(t testing.TB, dir string) []string {
	t.Helper()
	local, origin := map[string]string{}, map[string]string{}
	rows := jjOut(t, dir, "bookmark", "list", "--all-remotes", "-T", `if(remote, remote, "local") ++ "|" ++ name ++ "|" ++ added_targets.map(|c| c.commit_id()).join(",") ++ "\n"`)
	for _, row := range strings.Split(rows, "\n") {
		fields := strings.Split(row, "|")
		if len(fields) != 3 || fields[2] == "" {
			continue
		}
		switch fields[0] {
		case "local":
			local[fields[1]] = fields[2]
		case "origin":
			origin[fields[1]] = fields[2]
		}
	}
	var stray []string
	for name, targets := range local {
		if origin[name] != targets {
			stray = append(stray, name)
		}
	}
	slices.Sort(stray)
	return stray
}

// failures records the failures a check reports in place of failing the test, so that a control
// can show the check reports one. A fatal failure still ends the test.
type failures struct {
	testing.TB
	seen []string
}

func (f *failures) Helper() {}

func (f *failures) Errorf(format string, args ...any) {
	f.seen = append(f.seen, fmt.Sprintf(format, args...))
}

// requireVisible fails the test unless the commit is a visible commit of the repository at dir.
func requireVisible(t *testing.T, dir, commit, what string) {
	t.Helper()
	if got := jjOut(t, dir, "log", "-r", "present(commit_id("+commit+")) & ::visible_heads()", "--no-graph", "-T", "commit_id"); got != commit {
		t.Errorf("%s %s is no visible commit of %s", what, commit, dir)
	}
}

// heldBy lists the commits of the given ones that a working copy, a bookmark or a tag of the
// repository at dir reaches.
func heldBy(t *testing.T, dir string, commits ...string) string {
	t.Helper()
	named := make([]string, len(commits))
	for i, commit := range commits {
		named[i] = "present(commit_id(" + commit + "))"
	}
	revset := "(" + strings.Join(named, " | ") + ") & ::(working_copies() | bookmarks() | tags())"
	return jjOut(t, dir, "log", "-r", revset, "--no-graph", "-T", `commit_id ++ "\n"`)
}

func checkoutOf(t *testing.T, r *virtualRig, state string) Workspace {
	t.Helper()
	request := r.request
	request.StateDir = state
	request.Source = r.checkoutSource()
	working, err := Provision(testwait.Context(t), r.run, request)
	if err != nil {
		t.Fatalf("the control's checkout: %v", err)
	}
	return working
}

func TestAVirtualProvisionFollowsARenamedDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newVirtualRig(t)
	r.history.write(map[string]*string{"file.txt": new("contents\n")}, "main work")
	r.history.git("branch", "legion/WIDGETS-42", "main")
	r.history.push("legion/WIDGETS-42")
	r.history.git("branch", "-m", "main", "trunk")
	r.history.push("trunk")
	r.history.git("--git-dir="+r.run.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	r.history.git("push", "--quiet", "origin", ":main")
	ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
	trunk := r.history.git("rev-parse", "trunk")
	requireStartsAt(t, ordinary, trunk, "control: the checkout")
	working, err := r.try()
	if err != nil {
		t.Fatalf("the virtual provision with the recorded default main, which GitHub renamed to trunk: %v", err)
	}
	if got := runSetup(t, working.Clone, "git", "rev-parse", "--abbrev-ref", "refs/remotes/origin/HEAD"); strings.TrimSpace(got) != "origin/trunk" {
		t.Errorf("the virtual clone's origin/HEAD is %q, want origin/trunk, GitHub's HEAD", got)
	}
	requireStartsAt(t, working, trunk, "the virtual workspace")
	// control: the same check reports a local bookmark and a side head that the provision did not
	// make, each on the control's checkout, which held neither above.
	runSetup(t, ordinary.Dir, "jj", "bookmark", "create", "planted", "-r", trunk, "--ignore-working-copy", "-R", ordinary.Dir)
	planted := &failures{TB: t}
	requireStartsAt(planted, ordinary, trunk, "control: the checkout with a planted bookmark")
	if len(planted.seen) != 1 || !strings.Contains(planted.seen[0], `["planted"]`) {
		t.Errorf("control: the check of a checkout that holds a planted local bookmark reported %q, want one failure naming it", planted.seen)
	}
	runSetup(t, ordinary.Dir, "jj", "bookmark", "delete", "planted", "--ignore-working-copy", "-R", ordinary.Dir)
	runSetup(t, ordinary.Dir, "jj", "new", "--no-edit", trunk, "-m", "a planted side head", "--ignore-working-copy", "-R", ordinary.Dir)
	side := jjOut(t, ordinary.Dir, "log", "-r", `description(substring:"a planted side head")`, "--no-graph", "-T", "commit_id")
	sided := &failures{TB: t}
	requireStartsAt(sided, ordinary, trunk, "control: the checkout with a planted side head")
	if len(sided.seen) != 1 || side == "" || !strings.Contains(sided.seen[0], side) {
		t.Errorf("control: the check of a checkout that holds the planted side head %q reported %q, want one failure naming it", side, sided.seen)
	}
}

func TestVirtualProvisionRestoresAgentMaintenanceOnItsExistingClone(t *testing.T) {
	t.Parallel()
	rig := newVirtualRig(t)
	working := rig.provision()
	checkLocalMaintenance(t, working.Clone, "gc.auto", "")
	checkLocalMaintenance(t, working.Clone, "maintenance.auto", "")
	runSetup(t, working.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	runSetup(t, working.Clone, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, working.Clone, "git", "config", "--local", "maintenance.auto", "false")

	if again := rig.provision(); again.Clone != working.Clone {
		t.Fatalf("second provision used %s, want the existing clone %s", again.Clone, working.Clone)
	}
	checkLocalMaintenance(t, working.Clone, "gc.auto", "")
	checkLocalMaintenance(t, working.Clone, "maintenance.auto", "")
}

func TestVirtualFallbackRestoresAgentMaintenanceOnItsExistingClone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		partial        bool
		defaultOnly    bool
		unreadable     bool
		needsRecord    bool
		decisionExists bool
		wantGC         string
		wantAuto       string
	}{
		{name: "complete refspec"},
		{name: "partial refspec", partial: true},
		{name: "default-only refspec with retained issue clone", defaultOnly: true},
		{name: "unreadable record during partial fallback", partial: true, unreadable: true, needsRecord: true},
		{name: "unreadable record with complete refspec", unreadable: true},
		{name: "unreadable record after decision", partial: true, unreadable: true, decisionExists: true, wantGC: "0\n", wantAuto: "false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newVirtualRig(t)
			virtual := rig.provision()
			if !tc.decisionExists {
				runSetup(t, virtual.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
			}
			runSetup(t, virtual.Clone, "git", "config", "--local", "gc.auto", "0")
			runSetup(t, virtual.Clone, "git", "config", "--local", "maintenance.auto", "false")
			if tc.partial {
				runSetup(t, virtual.Clone, "git", "config", "--local", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
				runSetup(t, virtual.Clone, "git", "config", "--local", "--add", "remote.origin.fetch", "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*")
			}
			if tc.defaultOnly {
				stop := stopBeforeIssueFetchRule{Runner: rig.run}
				err := configureIssueOrigin(t.Context(), stop, virtual.Clone, "https://github.com/acme/widgets", issuePodRefspecs("main", virtual.Bookmark))
				if !errors.Is(err, errStopBeforeIssueFetchRule) {
					t.Fatalf("the virtual clone did not stop after writing the default refspec: %v", err)
				}
			}
			rig.mu.Lock()
			rig.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "fixture lost its mount service")
			rig.mu.Unlock()
			if tc.unreadable {
				allowRead := makeCreationRecordUnreadable(t, virtual.Dir)
				if tc.needsRecord {
					_, err := rig.try()
					if !errors.Is(err, ErrAgentMaintenanceMigration) || !errors.Is(err, os.ErrPermission) {
						t.Errorf("fallback with an unreadable creation record = %v, want volume-preserving refusal", err)
					}
					allowRead()
				}
			}

			checkout := rig.provision()
			if checkout.Dir == virtual.Dir || checkout.Clone != virtual.Clone {
				t.Fatalf("fallback returned %+v, want a physical workspace using the retained clone %s", checkout, virtual.Clone)
			}
			if target, err := os.Readlink(virtual.Dir); err != nil || target != checkout.Dir {
				t.Fatalf("virtual fallback link = %q, %v, want %s", target, err, checkout.Dir)
			}
			checkLocalMaintenance(t, checkout.Clone, "gc.auto", tc.wantGC)
			checkLocalMaintenance(t, checkout.Clone, "maintenance.auto", tc.wantAuto)
		})
	}
}

func TestVirtualFallbackUsesItsReadablePriorCreationRecord(t *testing.T) {
	t.Parallel()
	rig := newVirtualRig(t)
	virtual := rig.provision()
	physical, err := Location(rig.request.StateDir, rig.request.Repo, rig.request.Issue)
	if err != nil {
		t.Fatal(err)
	}
	jj := filepath.Join(physical.Dir, ".jj")
	if err := os.MkdirAll(jj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jj, "repo"), []byte(filepath.Join(virtual.Clone, ".jj", "repo")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := guardWorkspace(physical.Dir, virtual.Clone, true); err != nil {
		t.Fatalf("control: provide a guarded physical checkout: %v", err)
	}
	created, ok, err := Created(virtual.Dir)
	if err != nil || !ok {
		t.Fatalf("control: prior virtual checkout creation record = %v, %v, %v", created, ok, err)
	}
	if err := RecordCreated(physical.Dir, created); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(makeCreationRecordUnreadable(t, physical.Dir))
	runSetup(t, virtual.Clone, "git", "config", "--local", "--unset", "legion.agentMaintenanceMigration")
	runSetup(t, virtual.Clone, "git", "config", "--local", "gc.auto", "0")
	runSetup(t, virtual.Clone, "git", "config", "--local", "maintenance.auto", "false")
	runSetup(t, virtual.Clone, "git", "config", "--local", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	runSetup(t, virtual.Clone, "git", "config", "--local", "--add", "remote.origin.fetch", "+refs/heads/legion/WIDGETS-42*:refs/remotes/origin/legion/WIDGETS-42*")
	if err := clearVirtualPath(t.Context(), rig.run, virtual.Dir, virtual.Clone, physical, true); err != nil {
		t.Fatalf("virtual fallback with a readable alternate ownership record: %v", err)
	}
	checkLocalMaintenance(t, virtual.Clone, "gc.auto", "")
	checkLocalMaintenance(t, virtual.Clone, "maintenance.auto", "")
	if _, err := os.Lstat(virtual.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guarded prior virtual checkout still present: %v", err)
	}
}

func TestAVirtualCloneHoldsTheIssuesTaskBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on the git cache", newVirtualRig}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			working := r.provision()
			runSetup(t, working.Dir, "jj", "describe", "-m", "task work already on origin")
			at := commitOf(t, working.Dir, "@")
			const task = "legion/WIDGETS-42.d"
			runSetup(t, working.Dir, "jj", "bookmark", "set", task, "-r", "@")
			runSetup(t, working.Clone, "git", "push", "--quiet", "file://"+r.run.remote, at+":refs/heads/"+task)
			r.history.git("fetch", "--quiet", "origin", task)
			r.history.on(task, "FETCH_HEAD")
			moved := r.history.write(map[string]*string{"next.txt": new("next\n")}, "the task moved on")
			r.history.push(task)
			if _, err := r.try(); err != nil {
				t.Fatal(err)
			}
			ordinary := checkoutOf(t, r, filepath.Join(t.TempDir(), "ordinary"))
			for _, clone := range []struct{ name, dir string }{{"control: the checkout's clone", ordinary.Clone}, {"the virtual clone", working.Clone}} {
				if got := strings.TrimSpace(runSetup(t, clone.dir, "git", "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/"+task)); got != moved {
					t.Errorf("%s holds origin's %s at %q, want %s, where GitHub's task branch is", clone.name, task, got, moved)
					continue
				}
				if got := unreached(t, clone.dir, at, "refs/remotes/origin/"+task); len(got) != 0 {
					t.Errorf("%s's origin/%s does not reach %q of the history of %s", clone.name, task, got, at)
				}
			}
		})
	}
}

func TestAVirtualProvisionDropsADeletedIssueBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *virtualRig
	}{{"on the git cache", newVirtualRig}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.rig(t)
			base := r.history.git("rev-parse", "HEAD")
			r.history.on("legion/WIDGETS-42", base)
			issue := r.history.write(map[string]*string{"issue.txt": new("pushed once\n")}, "issue commit")
			r.history.push("legion/WIDGETS-42")
			working := r.provision()
			r.history.git("push", "--quiet", "origin", ":legion/WIDGETS-42")
			if _, err := r.try(); err != nil {
				t.Fatal(err)
			}
			if listed := runSetup(t, working.Clone, "git", "for-each-ref", "refs/remotes/origin/legion/WIDGETS-42"); strings.TrimSpace(listed) != "" {
				t.Errorf("the virtual clone still holds %q, a ref of the branch GitHub deleted (commit %s)", listed, issue)
			}
		})
	}
}

func pushIssueAndKeptBranches(r *virtualRig, kept string) (issue, tip string) {
	r.t.Helper()
	base := r.history.git("rev-parse", "HEAD")
	r.history.on("legion/WIDGETS-42", base)
	issue = r.history.write(map[string]*string{"issue.txt": new("issue\n")}, "issue commit")
	r.history.push("legion/WIDGETS-42")
	r.history.on(kept, base)
	tip = r.history.write(map[string]*string{"kept.txt": new("kept\n")}, "kept commit")
	r.history.push(kept)
	return issue, tip
}

func originLegionRefs(t *testing.T, working Workspace) string {
	t.Helper()
	return strings.TrimSpace(runSetup(t, working.Clone, "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/remotes/origin/legion/"))
}

func TestAVirtualCloneHoldsNoKeptCopyOfTheIssuesBranch(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	r := newVirtualRig(t)
	issue, tip := pushIssueAndKeptBranches(r, kept)
	want := "refs/remotes/origin/legion/WIDGETS-42 " + issue
	working := r.provision()
	if got := originLegionRefs(t, working); got != want || holdsCommit(working.Clone, tip) {
		t.Errorf("the first provision left the virtual clone holding %q (the kept commit %s held: %t), want the issue branch alone", got, tip, holdsCommit(working.Clone, tip))
	}
	if got, want := originFetchConfig(t, working.Clone), issueRefspecsWritten("legion/WIDGETS-42", true); !slices.Equal(got, want) {
		t.Errorf("the virtual clone's remote.origin.fetch is %q, want %q, which leaves the kept branches out", got, want)
	}
	moved := r.history.write(map[string]*string{"kept.txt": new("kept again\n")}, "kept commit moved")
	r.history.push(kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got := originLegionRefs(t, working); got != want || holdsCommit(working.Clone, moved) {
		t.Errorf("a later provision left the virtual clone holding %q (the kept branch's new tip %s held: %t), want the issue branch alone", got, moved, holdsCommit(working.Clone, moved))
	}
}

func TestAVirtualCloneThatHoldsAKeptBranchFollowsGitHubForIt(t *testing.T) {
	t.Parallel()
	const kept = "legion/WIDGETS-42-kept-20261229"
	r := newVirtualRig(t)
	issue, _ := pushIssueAndKeptBranches(r, kept)
	working := r.provision()
	readableVirtual(t, working)
	runSetup(t, working.Clone, "git", "fetch", "--quiet", "file://"+r.run.remote, "+refs/heads/"+kept+":refs/remotes/origin/"+kept)
	moved := r.history.write(map[string]*string{"kept.txt": new("kept again\n")}, "kept commit moved")
	r.history.push(kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got, want := originLegionRefs(t, working), "refs/remotes/origin/legion/WIDGETS-42 "+issue+"\nrefs/remotes/origin/"+kept+" "+moved; got != want {
		t.Errorf("after GitHub moved %s a provision left the virtual clone that held it holding %q, want %q, as before kept branches were left out", kept, got, want)
	}
	if got, want := originFetchConfig(t, working.Clone), issueRefspecsWritten("legion/WIDGETS-42", false); !slices.Equal(got, want) {
		t.Errorf("the remote.origin.fetch of a virtual clone that holds a kept branch is %q, want %q, the list from before kept branches were left out", got, want)
	}

	runSetup(t, working.Dir, "jj", "new", `"`+kept+`"@origin`)
	parent := commitOf(t, working.Dir, "@-")
	r.history.git("push", "--quiet", "origin", ":"+kept)
	if _, err := r.try(); err != nil {
		t.Fatal(err)
	}
	if got, want := originLegionRefs(t, working), "refs/remotes/origin/legion/WIDGETS-42 "+issue; got != want {
		t.Errorf("after GitHub deleted %s a provision left the virtual clone that held it holding %q, want %q", kept, got, want)
	}
	_, _, work, err := ReadWork(readsIn(working.Dir), "jj", working.Dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(work, parent) {
		t.Errorf("the read of the workspace's work found %v, want %s, the working copy's parent, which no branch on GitHub holds any more", work, parent)
	}
}
