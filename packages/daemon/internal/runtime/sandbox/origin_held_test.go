package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type slowReadingConn struct {
	*fake.Conn
	fixture *originFixture
}

func (c *slowReadingConn) WorkspaceWork(ctx context.Context, _ string, timeout time.Duration, heads []string) (runtime.WorkspaceWork, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return runtime.WorkspaceWork{}, ctx.Err()
	case <-timer.C:
	}
	head, changed, commits, err := c.fixture.readWork(heads)
	return runtime.WorkspaceWork{Head: head, Changed: changed, Commits: commits, Count: len(commits)}, err
}

func TestRoundReadBudgetReachesTheRoleShim(t *testing.T) {
	t.Parallel()
	for _, dirty := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "dirty"}[dirty], func(t *testing.T) {
			f := newOriginFixture(t)
			if dirty {
				if err := os.WriteFile(filepath.Join(f.ws, "seed.txt"), []byte("uncommitted edit\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			recordClaims(t, g, loc)
			g.r.slowCommandTimeout = 10 * time.Millisecond
			g.conns.Register(workerToken, &slowReadingConn{Conn: fake.NewConn(), fixture: f})
			ctx := runtime.WithWorkspaceReadBudget(g.ctx, 10*time.Second)
			work, err := g.r.WorkspaceWork(ctx, testTree, workerToken, nil)
			if err != nil {
				t.Fatalf("the slow workspace read failed: %v", err)
			}
			if work.HoldsWork() != dirty {
				t.Fatalf("the read returned %+v for dirty=%t", work, dirty)
			}
		})
	}
}

// The workspace read in a pod counts as work each commit the pod clone's own view of origin does
// not hold, and that view is the clone's last fetch. A role that keeps a commit with
// `git push origin <commit>:refs/tags/preserve/<issue>/<name>` writes no ref in the clone, so until
// the next fetch the read lists that commit as work no branch or tag on origin holds, and a
// replacement of the pod tells the issue's architect it is lost. The runtime weighs the read's
// answer against origin's branches and tags as they stand when it reads them: each listed commit
// one of them names, it leaves out with its ancestors by a second read (Options.OriginTips,
// leaveOutOriginHeld). The commit above it, which no ref holds, is still work. The control is the
// same workspace with no tag pushed: both commits are work, and the read is made once.
//
// The read is the real one (workspace.ReadWork, with real jj and git) on a pod's clone, answered as
// a shim answers it, and origin is a real git http-backend that takes the provisioning token the
// runtime mints for the pod's repository.
func TestAReadLeavesOutTheWorkAPreserveTagPushedAfterTheLastFetchHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		tag  bool
	}{
		{name: "a commit a tag pushed after the last fetch holds is no work", tag: true},
		{name: "control: with no tag pushed, both commits are work", tag: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOriginFixture(t)
			preserved := f.commit("preserved")
			unpushed := f.commit("unpushed")
			if tc.tag {
				f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
			}
			if own := f.read(nil); !slices.Equal(own.Commits, []string{unpushed, preserved}) {
				t.Fatalf("the pod clone's own read lists %v, want %v: the clone's view must miss the tag for the test to mean anything", own.Commits, []string{unpushed, preserved})
			}
			g := newRig(t, nil, withOriginTips(f))
			loc := g.spawn(workerSpec(t))
			g.store.mu.Lock()
			g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
			g.store.mu.Unlock()
			shim := &readingConn{Conn: fake.NewConn(), read: f.read}
			g.conns.Register(workerToken, shim)

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
			if err != nil {
				t.Fatalf("the read: %v", err)
			}
			wantCommits, wantHeld, wantAsked := []string{unpushed, preserved}, []string(nil), [][]string{nil}
			if tc.tag {
				wantCommits, wantHeld, wantAsked = []string{unpushed}, []string{preserved}, [][]string{nil, {preserved}}
			}
			if !slices.Equal(work.Commits, wantCommits) || work.Count != len(wantCommits) || work.PodUID != loc.Sandbox.PodUID {
				t.Errorf("the read = %+v, want the work %v in pod %s", work, wantCommits, loc.Sandbox.PodUID)
			}
			if !slices.Equal(work.OriginHeld, wantHeld) {
				t.Errorf("the read names %v as held by origin, want %v", work.OriginHeld, wantHeld)
			}
			if asked := shim.asked(); !slices.EqualFunc(asked, wantAsked, slices.Equal) {
				t.Errorf("the shim was asked reads with the heads %q, want %q", asked, wantAsked)
			}
			if presented := f.origin.Presented(); len(presented) != 1 || presented[0] != provisionToken {
				t.Errorf("origin was presented %q, want one read with the provisioning token of the pod's repository", presented)
			}
		})
	}
}

// A fetch with a depth in a pod's whole clone, such as a role's `git fetch --depth=1 origin main`,
// writes main's new tip into .git/shallow, and jj, which reads that file, records the tip with no
// parent. Legion's own fetches ask for no depth. jj then reads every older commit of main as one no
// remote branch reaches, so the read listed main's own history under the local bookmark main as
// work, and origin's tips (Options.OriginTips) name none of those commits, so the runtime's
// weighing against origin left them listed. The read leaves out each listed commit that origin's
// refs reach in Git, which reads each commit's own parents. The control is the same clone after a
// fetch with no depth, which lists nothing; and a commit of the workspace that origin does not
// hold is still listed after a fetch with a depth. jj keeps its record after a fetch brings the
// history back and Git's clone is whole again, so that state reads the same.
func TestAReadAfterAFetchWithADepthCountsNoneOfMainsHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range depthFetchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDepthFetchFixture(t, tc)
			var want []string
			if tc.unpushed {
				want = []string{f.commit("not on origin")}
			}
			g := newRig(t, nil, withOriginTips(f))
			loc := g.spawn(workerSpec(t))
			g.store.mu.Lock()
			g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
			g.store.mu.Unlock()
			g.conns.Register(workerToken, &readingConn{Conn: fake.NewConn(), read: f.read})

			work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
			if err != nil {
				t.Fatalf("the read: %v", err)
			}
			if !slices.Equal(work.Commits, want) || work.Count != len(want) || len(work.OriginHeld) != 0 {
				t.Errorf("the read = %+v, want the work %v and nothing held by origin's tips", work, want)
			}
		})
	}
}

// The read of a disk a project's pause holds (workspace.ReadAllWork) counts every visible commit
// that origin's branches and tags do not reach, and its jj half read main's history as work after a
// fetch with a depth in the same way. It leaves out what origin's refs reach in Git, with the same
// controls.
func TestAPausedDisksReadAfterAFetchWithADepthCountsNoneOfMainsHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range depthFetchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDepthFetchFixture(t, tc)
			var want []string
			if tc.unpushed {
				want = []string{f.commit("not on origin")}
			}
			_, _, work, err := f.readAllWork()
			if err != nil {
				t.Fatalf("the read: %v", err)
			}
			if !slices.Equal(work, want) {
				t.Errorf("the read lists %v as work, want %v", work, want)
			}
		})
	}
}

// depthFetchCases are the states of the reads after a fetch with a depth: the fetch with no depth,
// its control; the fetch with a depth; the fetch with a depth under a commit of the workspace that
// origin does not hold; and the fetch with a depth that a fetch of the whole history followed.
var depthFetchCases = []depthFetchCase{
	{name: "control: after a fetch with no depth, main's history is no work"},
	{name: "after a fetch with a depth, main's history is no work", depth: true},
	{name: "after a fetch with a depth, a commit origin does not hold is still work", depth: true, unpushed: true},
	{name: "after a fetch with a depth and one that unshallows, main's history is no work", depth: true, unshallow: true},
}

// depthFetchCase is one state of depthFetchCases: whether the clone fetched main's new tip with a
// depth, whether a fetch of the whole history followed, and whether the workspace holds a commit
// origin does not hold.
type depthFetchCase struct {
	name                       string
	depth, unshallow, unpushed bool
}

// Where the clone lacks the history under its shallow boundary, Git cannot read whether origin
// holds a commit jj lists, since Git's walk from origin passes over a commit it lacks without a
// word. The clone here is made with a depth, so it lacks the commit between main's tip and an older
// branch that it fetched whole and that the workspace starts at; origin then deleted that branch.
// jj lists the older branch's commits as work, which origin holds under main. Both reads fail and
// name the fetch that brings the history in, so the pod is kept for a read that could not be made,
// with no commit answered as held by origin or as work. The control, jj's own listing, shows the
// commits each read had to decide.
func TestAReadWhoseCloneLacksTheHistoryUnderItsShallowTipFails(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t, "first", "older")
	f.git(f.seed, "branch", "older")
	f.pushMain("middle")
	f.pushMain("tip")
	f.git(f.seed, "push", "--quiet", f.remote, "older")
	f.cloneAndAdd("main", "--depth", "1")
	f.git(f.clone, "fetch", "--quiet", "origin", "refs/heads/older:refs/remotes/origin/older")
	f.run.Run(f.clone, "jj", "git", "import", "-R", f.clone)
	f.run.Run(f.ws, "jj", "new", "-R", f.ws, "older@origin")
	f.git(f.clone, "update-ref", "-d", "refs/remotes/origin/older")
	f.run.Run(f.clone, "jj", "git", "import", "-R", f.clone)
	if f.git(f.clone, "rev-parse", "--is-shallow-repository") != "true" {
		t.Fatal("the clone made with a depth is not shallow, so this test proves nothing")
	}
	listed := f.run.Out(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "-r", workspace.WorkRevset, "--no-graph", "-T", `description.first_line() ++ "\n"`)
	if listed = strings.TrimSpace(listed); listed != "older\nfirst" {
		t.Fatalf("jj lists %q as work, want the older branch's commits, older and first, for the read to decide", listed)
	}
	for name, read := range map[string]func() (string, bool, []string, error){
		"the read":               func() (string, bool, []string, error) { return f.readWork(nil) },
		"the paused disk's read": func() (string, bool, []string, error) { return f.readAllWork() },
	} {
		if _, _, work, err := read(); err == nil || !strings.Contains(err.Error(), "git fetch --unshallow origin") {
			t.Errorf("%s answered the work %v and %v, want a failure that names `git fetch --unshallow origin`", name, work, err)
		}
	}
}

// newDepthFetchFixture is the pod's whole clone of a main of three commits, the workspace on main,
// and then a fourth commit merged into origin's main, which the clone fetches with a depth of one
// where tc.depth is set, and with no depth otherwise, before jj imports it as every jj command a
// role runs does; where tc.unshallow is set, a fetch of the whole history and jj's import follow.
// The clone's local bookmark main stays at the third commit, where the clone made it, as a pod's
// clone keeps it (workspace's setIssueHeads). The fixture holds that the fetch with a depth leaves
// jj with main's tip as a commit with no parent, and the clone shallow until the whole history is
// fetched, and that the fetch with no depth leaves neither, so each case reads the state it names.
func newDepthFetchFixture(t *testing.T, tc depthFetchCase) *originFixture {
	t.Helper()
	f := newRemoteFixture(t, "first", "second", "third")
	f.cloneAndAdd("")
	f.pushMain("fourth")
	fetch := []string{"fetch", "--quiet"}
	if tc.depth {
		fetch = append(fetch, "--depth=1")
	}
	f.git(f.clone, append(fetch, "origin", "main")...)
	f.run.Run(f.clone, "jj", "git", "import", "-R", f.clone)
	if tc.unshallow {
		f.git(f.clone, "fetch", "--quiet", "--unshallow", "origin")
		f.run.Run(f.clone, "jj", "git", "import", "-R", f.clone)
	}
	shallow := f.git(f.clone, "rev-parse", "--is-shallow-repository")
	parent := f.run.Out(f.clone, "jj", "log", "-R", f.clone, "--ignore-working-copy", "-r", "main@origin-", "--no-graph", "-T", "commit_id")
	if root := strings.Repeat("0", 40); (shallow == "true") != (tc.depth && !tc.unshallow) || (parent == root) != tc.depth {
		t.Fatalf("%s: the clone reads shallow %s and jj reads main's tip's parent as %s, so this case does not read the state it names", tc.name, shallow, parent)
	}
	return f
}

// readAllWork is the read of a disk a project's pause holds (workspace.ReadAllWork) in the
// fixture's workspace.
func (f *originFixture) readAllWork(heads ...string) (string, bool, []string, error) {
	return workspace.ReadAllWork(func(args ...string) (string, error) {
		return workspace.RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), f.env, f.ws, nil, args)
	}, "jj", f.ws, f.t.TempDir(), heads)
}

func TestAPausedDiskLeavesOutPublishedNotesButKeepsUnpublishedWork(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t, "first", "second")
	f.git(f.remote, "config", "uploadpack.allowFilter", "true")
	const progress = "refs/notes/progress"
	f.git(f.seed, "notes", "--ref=progress", "add", "-m", "first grade", "HEAD~")
	f.git(f.seed, "notes", "--ref=progress", "add", "-m", "second grade", "HEAD")
	f.git(f.seed, "push", "--quiet", f.remote, progress)
	f.cloneAndAdd("")
	f.git(f.clone, "fetch", "--quiet", "origin", progress+":"+progress)

	g := newRig(t, nil, withOriginTips(f), withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		answer, _ := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
			return f.readAllWork(request.MergedHeads...)
		})
		answer.AllHeads = request.AllHeads && answer.OK
		return answer
	}))
	g.spawn(workerSpec(t))
	check := func(state string, want ...string) {
		t.Helper()
		work, err := g.r.PodWorkspaceWork(g.ctx, testTree, true, nil)
		if err != nil {
			t.Fatalf("%s: the all-head read failed: %v", state, err)
		}
		if work.Changed || work.Count != len(want) || !slices.Equal(slices.Sorted(slices.Values(work.Commits)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: the all-head read listed %v (count %d, changed %t), want %v and no working-copy change", state, work.Commits, work.Count, work.Changed, want)
		}
	}
	check("only published notes")
	f.git(f.seed, "notes", "--ref=progress", "append", "-m", "the remote grade", "HEAD")
	f.git(f.seed, "push", "--quiet", f.remote, progress)
	check("only published notes, behind origin's notes tip")

	branch := f.git(f.clone, "commit-tree", "origin/main^{tree}", "-p", "origin/main", "-m", "an unpublished branch commit")
	f.git(f.clone, "update-ref", "refs/heads/unpublished", branch)
	check("with an unpublished branch", branch)

	f.git(f.clone, "notes", "--ref=progress", "append", "-m", "an unpublished grade", "origin/main")
	localNote := f.git(f.clone, "rev-parse", progress)
	check("with an unpublished branch and a local note over the published chain", branch, localNote)
}

// The read through a pod's launcher, where no role process runs (PodWorkspaceWork), is weighed
// against origin as a role's read is: the commit a tag pushed after the last fetch holds is left
// out by a second read through the launcher, whose frame carries the merged heads the caller gave,
// in their order, and then that commit. A read through the launcher of a launch's own replacement
// goes through the same path (launcherWorkspaceWork).
func TestAReadThroughThePodsLauncherLeavesOutTheWorkATagAtOriginHolds(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved")
	unpushed := f.commit("unpushed")
	f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
	merged := strings.Repeat("a", 40)
	g := newRig(t, nil, withOriginTips(f), withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		answer, _ := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) { return f.readWork(request.MergedHeads) })
		return answer
	}))
	loc := g.spawn(workerSpec(t))

	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, false, []string{merged})
	if err != nil {
		t.Fatalf("the read through the launcher: %v", err)
	}
	if !slices.Equal(work.Commits, []string{unpushed}) || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.OriginHeld, []string{preserved}) {
		t.Fatalf("the read through the launcher = %+v, want the work %s alone in pod %s, %s held by origin", work, unpushed, loc.Sandbox.PodUID, preserved)
	}
	sent := g.workspaceReadsSent()
	if len(sent) != 2 || !slices.Equal(sent[0].MergedHeads, []string{merged}) || !slices.Equal(sent[1].MergedHeads, []string{merged, preserved}) {
		t.Fatalf("the launcher was sent %+v, want a read with the merged head %s, then one with it and %s", sent, merged, preserved)
	}
}

// A read of origin that fails, here a token origin refuses, leaves the read's answer as the pod
// gave it: every commit it listed stays work, and no second read is made. A work commit counted
// as held would let a release take the pod with it, so an origin the runtime cannot read holds
// nothing.
func TestAReadOfOriginThatFailsLeavesTheWorkAsThePodRead(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved")
	f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
	g := newRig(t, nil, withOptions(func(o *Options) {
		read, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: f.origin.Base}, f.origin.CA, func(context.Context, ghrepo.Repository) (string, error) {
			return "ghs_refused", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		o.OriginTips = read
	}))
	loc := g.spawn(workerSpec(t))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
	g.store.mu.Unlock()
	shim := &readingConn{Conn: fake.NewConn(), read: f.read}
	g.conns.Register(workerToken, shim)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil || !slices.Equal(work.Commits, []string{preserved}) || work.Count != 1 || len(work.OriginHeld) != 0 {
		t.Fatalf("the read with origin refusing the token = %+v, %v; want the pod's own answer, %s as work", work, err, preserved)
	}
	if asked := shim.asked(); len(asked) != 1 {
		t.Fatalf("the shim was asked %d reads, want one: no read of origin left anything out", len(asked))
	}
}

func TestAReadUsesVerifiedOriginTipsWhenNotesFetchFails(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved by a tag")
	unpushed := f.commit("unpushed")
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
			return map[string]bool{preserved: true}, errors.New("the notes fetch failed after reading refs")
		}
	}))
	loc := g.spawn(workerSpec(t))
	first := f.read(nil)
	first.PodUID = loc.Sandbox.PodUID
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, nil, first, func(heads []string) (runtime.WorkspaceWork, error) {
		again := f.read(heads)
		again.PodUID = first.PodUID
		return again, nil
	})
	if work.Count != 1 || !slices.Equal(work.Commits, []string{unpushed}) || !slices.Equal(work.OriginHeld, []string{preserved}) {
		t.Fatalf("the read with a failed notes fetch = %+v, want only %s as work and %s held by origin", work, unpushed, preserved)
	}
}

// A read again that fails leaves the read as the pod first gave it: every commit the first answer
// listed stays work, the one a tag at origin holds included, and none is named as held by origin.
// A slow read of origin can use up the caller's bound before the read again, which then fails the
// same way, so a failed read again taken as the pod's answer would read a workspace that holds work
// as one that holds none.
func TestAReadAgainThatFailsLeavesTheWorkAsThePodFirstRead(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved")
	unpushed := f.commit("unpushed")
	f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
	g := newRig(t, nil, withOriginTips(f))
	loc := g.spawn(workerSpec(t))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &loc}}
	g.store.mu.Unlock()
	shim := &readingConn{Conn: fake.NewConn(), read: f.read, again: errors.New("the read again ran out of its bound")}
	g.conns.Register(workerToken, shim)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil || !slices.Equal(work.Commits, []string{unpushed, preserved}) || work.Count != 2 || work.PodUID != loc.Sandbox.PodUID || len(work.OriginHeld) != 0 {
		t.Fatalf("the read whose read again failed = %+v, %v; want the pod's first answer, %s and %s as work in pod %s", work, err, unpushed, preserved, loc.Sandbox.PodUID)
	}
	if asked := shim.asked(); !slices.EqualFunc(asked, [][]string{nil, {preserved}}, slices.Equal) {
		t.Fatalf("the shim was asked reads with the heads %q, want the first read and a read again with %s", asked, preserved)
	}
}

// A read again that reads another pod than the first read is no answer for the first pod: a pod
// that took its place holds another disk, so the first read stands, every commit it listed stays
// work, and none is named as held by origin. Neither reader answers so today, since each read again
// goes to the first read's pod, so the weighing is driven directly with a read again that names
// another pod.
func TestAReadAgainOfAnotherPodLeavesTheWorkAsThePodFirstRead(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved")
	unpushed := f.commit("unpushed")
	f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
	g := newRig(t, nil, withOriginTips(f))
	loc := g.spawn(workerSpec(t))
	first := f.read(nil)
	first.PodUID = loc.Sandbox.PodUID
	var asked [][]string
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, nil, first, func(heads []string) (runtime.WorkspaceWork, error) {
		asked = append(asked, heads)
		again := f.read(heads)
		again.PodUID = "uid-pod-that-took-its-place"
		return again, nil
	})
	if !slices.Equal(work.Commits, []string{unpushed, preserved}) || work.Count != 2 || work.PodUID != loc.Sandbox.PodUID || len(work.OriginHeld) != 0 {
		t.Fatalf("the read whose read again read another pod = %+v; want the first read, %s and %s as work in pod %s", work, unpushed, preserved, loc.Sandbox.PodUID)
	}
	if !slices.EqualFunc(asked, [][]string{{preserved}}, slices.Equal) {
		t.Fatalf("the workspace was read again with the heads %q, want one read again with %s", asked, preserved)
	}
}

// The read of origin takes at most half of what is left of the caller's bound, so a slow origin
// leaves the read again the other half: origin's reader is handed a context that ends no later than
// halfway to the caller's end. A reader that fails leaves the read as the pod first gave it, and
// the workspace is not read again.
func TestAReadOfOriginLeavesTheReadAgainHalfTheCallersBound(t *testing.T) {
	t.Parallel()
	var originEnd time.Time
	var bounded bool
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.OriginTips = func(ctx context.Context, _ ghrepo.Repository) (map[string]bool, error) {
			originEnd, bounded = ctx.Deadline()
			return nil, errors.New("origin answered nothing in its share of the bound")
		}
	}))
	loc := g.spawn(workerSpec(t))
	ctx, cancel := context.WithTimeout(g.ctx, 10*time.Minute)
	defer cancel()
	callerEnd, _ := ctx.Deadline()
	first := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Commits: []string{strings.Repeat("b", 40)}, Count: 1, PodUID: loc.Sandbox.PodUID}
	asked := time.Now()
	work := g.r.leaveOutOriginHeld(ctx, testTree, nil, first, func([]string) (runtime.WorkspaceWork, error) {
		t.Fatal("the workspace was read again after the read of origin failed")
		return runtime.WorkspaceWork{}, nil
	})
	half := callerEnd.Sub(asked) / 2
	if !bounded || originEnd.After(asked.Add(half+time.Second)) {
		t.Fatalf("origin's reader was handed a context ending at %s (bounded %t), want no later than %s, halfway to the caller's end at %s",
			originEnd, bounded, asked.Add(half), callerEnd)
	}
	if !slices.Equal(work.Commits, first.Commits) || work.Count != 1 || len(work.OriginHeld) != 0 {
		t.Fatalf("the read whose read of origin failed = %+v, want the first read %+v", work, first)
	}
}

// provisionToken is the provisioning token the rig's runtime mints for the repository its specs
// clone (staticTokens), which the fixture's origin takes.
var provisionToken = func() string {
	token, _ := staticTokens{}.Token(context.Background(), testRepository)
	return token
}()

// testRepository is the repository the rig's specs clone (testSpec), which the pod's workspace-init
// names.
var testRepository = ghrepo.MustParse("sjawhar/legion-smoke")

// withOriginTips gives the rig's runtime the read of f's origin, made with the rig's provisioning
// tokens and trusting the origin's certificate.
func withOriginTips(f *originFixture) rigOption {
	return withOptions(func(o *Options) {
		read, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: f.origin.Base}, f.origin.CA, o.Tokens.Token)
		if err != nil {
			f.t.Fatal(err)
		}
		o.OriginTips = read
	})
}

// originFixture is an issue pod's workspace on a remote that a git origin serves: a bare remote
// holding main, which the seed writes, the pod's colocated clone of it with Legion's
// git.abandon-unreachable-commits = false, and the issue workspace added to that clone, which a
// role commits in. The clone and the workspace are where workspace.Location lays them out, from
// which the read derives the clone's Git directory. The origin serves the remote as the rig's
// repository and takes the rig's provisioning token. No command fetches after the clone unless a
// test runs one, so the clone's view of origin is the clone's.
type originFixture struct {
	t                       *testing.T
	run                     fixturegit.Runner
	env                     []string
	remote, seed, clone, ws string
	origin                  *fixturegit.HTTPOrigin
	commits                 int
}

func newOriginFixture(t *testing.T) *originFixture {
	t.Helper()
	f := newRemoteFixture(t, "seed.txt")
	f.cloneAndAdd("")
	return f
}

// newRemoteFixture is an originFixture with its remote alone, whose main holds one commit for each
// of files, in order; it makes no clone and no workspace.
func newRemoteFixture(t *testing.T, files ...string) *originFixture {
	t.Helper()
	for _, tool := range []string{"jj", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required: %v", tool, err)
		}
	}
	root := t.TempDir()
	located, err := workspace.Location(filepath.Join(root, "state"), testRepository, testTree)
	if err != nil {
		t.Fatal(err)
	}
	env := append(fixtureenv.Isolated(filepath.Join(root, "home")), "JJ_USER=tester", "JJ_EMAIL=tester@example.test")
	f := &originFixture{t: t, run: fixturegit.Runner{TB: t, Env: env}, env: env, remote: filepath.Join(root, "remote.git"),
		seed: filepath.Join(root, "seed"), clone: located.Clone, ws: located.Dir}
	for _, dir := range []string{filepath.Dir(f.clone), filepath.Dir(f.ws)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.run.Run(root, fixturegit.InitBare(f.remote, "main")...)
	f.run.Run(root, fixturegit.InitWorkTree(f.seed, "main")...)
	for _, file := range files {
		f.pushMain(file)
	}
	return f
}

// pushMain commits file in the seed, with the file's name as its message, pushes main to the
// remote, as a merge into origin's main moves it, and answers the commit's id.
func (f *originFixture) pushMain(file string) string {
	f.t.Helper()
	f.write(f.seed, file)
	f.git(f.seed, "add", "-A")
	f.git(f.seed, "commit", "--quiet", "-m", file)
	f.git(f.seed, "push", "--quiet", f.remote, "main")
	return f.git(f.seed, "rev-parse", "HEAD")
}

// cloneAndAdd makes the pod's clone of the remote, with args added to its git clone, and adds the
// issue workspace to it at rev, or where jj adds one where rev is empty: on the clone's main.
func (f *originFixture) cloneAndAdd(rev string, args ...string) {
	f.t.Helper()
	// --no-local, and a file:// URL, which a fetch with a depth honours: a pod clones over the
	// network and gets only what the remote's refs reach.
	f.git(filepath.Dir(f.remote), slices.Concat([]string{"clone", "--quiet", "--no-local"}, args, []string{"file://" + f.remote, f.clone})...)
	f.run.Run(f.clone, fixturegit.JJInit(f.clone, true)...)
	f.run.Run(f.clone, "jj", "config", "set", "-R", f.clone, "--repo", "git.abandon-unreachable-commits", "false")
	add := []string{"jj", "workspace", "add", "-R", f.clone, "--name", filepath.Base(f.ws)}
	if rev != "" {
		add = append(add, "-r", rev)
	}
	f.run.Run(f.clone, append(add, f.ws)...)
	f.origin = fixturegit.NewHTTPOrigin(f.t, f.remote, testRepository.String(), provisionToken)
}

// commit commits a file of its own in the workspace with message and answers the commit's id.
func (f *originFixture) commit(message string) string {
	f.t.Helper()
	f.commits++
	f.write(f.ws, "file"+strconv.Itoa(f.commits)+".txt")
	f.run.Run(f.ws, "jj", "commit", "-R", f.ws, "-m", message)
	return f.run.Out(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "commit_id")
}

// readWork is the workspace read a role's shim and the pod's launcher make (workspace.ReadWork),
// leaving out heads and their ancestors.
func (f *originFixture) readWork(heads []string) (string, bool, []string, error) {
	return workspace.ReadWork(func(args ...string) (string, error) {
		return workspace.RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), f.env, f.ws, nil, args)
	}, "jj", f.ws, f.t.TempDir(), heads)
}

// read is readWork answered as a shim answers it (shimwire.AnswerWorkspaceWork): the first
// shimwire.MaxWorkspaceWorkCommits work commits listed and all of them counted.
func (f *originFixture) read(heads []string) runtime.WorkspaceWork {
	f.t.Helper()
	answer, refused := shimwire.AnswerWorkspaceWork(shimwire.WorkspaceWork{ID: "read", Issue: testTree, TimeoutMs: 60_000, MergedHeads: heads},
		func() (string, bool, []string, error) { return f.readWork(heads) })
	if refused != nil || !answer.OK {
		f.t.Fatalf("the workspace read with the heads %q: %v %s", heads, refused, answer.Error)
	}
	return runtime.WorkspaceWork{Head: answer.Head, Changed: answer.Changed, Commits: answer.Commits, Count: answer.Count}
}

func (f *originFixture) write(dir, name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *originFixture) git(dir string, args ...string) string {
	f.t.Helper()
	return f.run.Run(dir, append([]string{"git"}, args...)...)
}

// readingConn is a role's connection whose shim answers each workspace read with read, given the
// read's merged heads, and records the heads of each. Where again is set, every read after the
// first fails with it.
type readingConn struct {
	*fake.Conn
	read  func(heads []string) runtime.WorkspaceWork
	again error
	mu    sync.Mutex
	heads [][]string
}

func (c *readingConn) WorkspaceWork(_ context.Context, _ string, _ time.Duration, mergedHeads []string) (runtime.WorkspaceWork, error) {
	c.mu.Lock()
	c.heads = append(c.heads, slices.Clone(mergedHeads))
	fails := c.again != nil && len(c.heads) > 1
	c.mu.Unlock()
	if fails {
		return runtime.WorkspaceWork{}, c.again
	}
	return c.read(mergedHeads), nil
}

// asked is the merged heads of each read the shim was asked, in order.
func (c *readingConn) asked() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.heads)
}
