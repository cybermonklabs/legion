package sandbox

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/testport"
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
			t.Parallel()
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

var depthFetchCases = []depthFetchCase{
	{name: "control: after a fetch with no depth, main's history is no work"},
	{name: "after a fetch with a depth, main's history is no work", depth: true},
	{name: "after a fetch with a depth, a commit origin does not hold is still work", depth: true, unpushed: true},
	{name: "after a fetch with a depth and one that unshallows, main's history is no work", depth: true, unshallow: true},
}

type depthFetchCase struct {
	name                       string
	depth, unshallow, unpushed bool
}

func TestLiveOriginReadHonorsMergedGitAncestry(t *testing.T) {
	t.Parallel()
	f := newDepthFetchFixture(t, depthFetchCase{depth: true})
	merged := f.git(f.clone, "rev-parse", "refs/remotes/origin/main")
	parent := f.git(f.clone, "--shallow-file", "", "rev-parse", merged+"^")
	base := f.git(f.clone, "--shallow-file", "", "rev-list", "--max-parents=0", parent)
	f.git(f.remote, "update-ref", "refs/heads/main", base)
	g := newRig(t, nil, withOriginTips(f), withOriginComparison(), withWorkspaceReading(f.readLauncherWork))
	g.spawn(workerSpec(t))

	for _, allHeads := range []bool{false, true} {
		work, err := g.r.PodWorkspaceWork(g.ctx, testTree, allHeads, []string{merged})
		if err != nil || work.HoldsWork() || len(work.Commits) != 0 || len(work.OriginHeld) != 0 {
			t.Errorf("read %s = %+v, %v, want the Git ancestry of merged commit %s left out of work and the origin-held sample", shimwire.ReadScope(allHeads), work, err, merged)
		}
	}
}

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

func TestAPausedWorkspaceIsReleasableWhenOriginTagsHoldItsWork(t *testing.T) {
	t.Parallel()
	const (
		tagCount          = 519
		preservedBranches = "refs/heads/preserved"
		preserveTags      = "refs/tags/preserve"
		mergedBranches    = "refs/heads/merged"
	)
	f := newOriginFixture(t)
	base := f.git(f.clone, "rev-parse", "refs/remotes/origin/main")
	var stream strings.Builder
	addSibling := func(ref, change string) {
		fmt.Fprintf(&stream, "commit %s\ncommitter Tester <tester@example.test> 1700000000 +0000\ndata %d\n%s\nfrom %s\n", ref, len(change), change, base)
		fmt.Fprintf(&stream, "M 100644 inline change.txt\ndata %d\n%s\n\n", len(change), change)
	}
	addSibling(mergedBranches+"/1", "first merged change")
	addSibling(mergedBranches+"/2", "second merged change")
	for i := range tagCount {
		number := strconv.Itoa(i + 1)
		addSibling(preservedBranches+"/"+number, "preserved change "+number)
	}
	importer := exec.CommandContext(t.Context(), "git", "fast-import", "--quiet")
	importer.Dir, importer.Env, importer.Stdin = f.clone, f.env, strings.NewReader(stream.String())
	if output, err := importer.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, output)
	}
	f.run.Run(f.clone, "jj", "git", "import", "-R", f.clone)
	f.git(f.clone, "push", "--quiet", f.remote, preservedBranches+"/*:"+preserveTags+"/*")

	const objectNames = "--format=%(objectname)"
	tagged := strings.Fields(f.git(f.remote, "for-each-ref", objectNames, preserveTags))
	local := strings.Fields(f.git(f.clone, "for-each-ref", objectNames, preservedBranches))
	if len(tagged) != tagCount || len(slices.Compact(slices.Sorted(slices.Values(tagged)))) != tagCount || !slices.Equal(tagged, local) {
		t.Fatalf("origin has %d preserve tags, want %d tags each pointing to a different preserved commit in the pod clone", len(tagged), tagCount)
	}
	fetched := strings.Fields(f.git(f.clone, "for-each-ref", objectNames, "refs/remotes/origin", "refs/tags"))
	if slices.ContainsFunc(fetched, func(id string) bool { return slices.Contains(tagged, id) }) {
		t.Fatal("the pod already has a fetched ref pointing to a preserved commit")
	}
	merged := strings.Fields(f.git(f.clone, "for-each-ref", objectNames, mergedBranches))
	if len(merged) != 2 || merged[0] == merged[1] {
		t.Fatalf("merged heads = %q, want two distinct commits", merged)
	}

	g := newRig(t, nil, withOriginTips(f), withOriginComparison(), withWorkspaceReading(f.readLauncherWork))
	loc := g.spawn(workerSpec(t))
	check := func(t *testing.T, want ...string) {
		t.Helper()
		_, changed, listed, err := f.readAllWork(merged...)
		if err != nil {
			t.Fatalf("initial all-head workspace read: %v", err)
		}
		initial := slices.Concat(tagged, want)
		if changed || !slices.Equal(slices.Sorted(slices.Values(listed)), slices.Sorted(slices.Values(initial))) {
			t.Fatalf("initial all-head read found %d commits and changed=%t, want exactly the %d tagged commits and %d unpushed commits in a clean working copy", len(listed), changed, len(tagged), len(want))
		}
		work, err := g.r.PodWorkspaceWork(g.ctx, testTree, true, merged)
		if err != nil || work.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("launcher read reported pod %q and error %v, want pod %q and no error", work.PodUID, err, loc.Sandbox.PodUID)
		}
		t.Logf("launcher read reports originHeld=%d count=%d holdsWork=%t", len(work.OriginHeld), work.Count, work.HoldsWork())
		if held := work.HoldsWork(); held != (len(want) != 0) {
			t.Errorf("launcher read reports holdsWork=%t, want %t", held, len(want) != 0)
		}
		if work.Changed || work.Count != len(want) || !slices.Equal(work.Commits, want) {
			t.Errorf("launcher read counted %d commits and changed=%t, want exactly %q and a clean working copy", work.Count, work.Changed, want)
		}
	}
	unpushed := f.commit("unpublished change")
	if slices.Contains(strings.Fields(f.git(f.remote, "rev-list", "--all")), unpushed) {
		t.Fatalf("origin already reaches the control commit %s", unpushed)
	}
	t.Run("one unpushed commit keeps the workspace", func(t *testing.T) { check(t, unpushed) })
	f.run.Run(f.ws, "jj", "abandon", "-R", f.ws, unpushed)
	t.Run("origin tags alone release the workspace", func(t *testing.T) { check(t) })
}

func TestPodWorkspaceChecksLiveOrigin(t *testing.T) {
	t.Parallel()
	const branch = "refs/heads/topic"
	const tracking = "refs/remotes/origin/topic"
	deleteBranch := func(f *originFixture, _ string) string {
		f.git(f.seed, "push", "--quiet", f.remote, ":"+branch)
		return ""
	}
	moveBranch := func(f *originFixture, base string) string {
		f.git(f.seed, "reset", "--hard", base)
		f.commitMain("replacement.txt")
		replacement := f.git(f.seed, "rev-parse", "HEAD")
		f.git(f.seed, "push", "--quiet", "--force", f.remote, replacement+":"+branch)
		return replacement
	}
	for _, tc := range []struct {
		name              string
		update            func(*originFixture, string) string
		unreachable       bool
		legacy            bool
		checkDisconnected bool
	}{
		{name: "deleted", update: deleteBranch, checkDisconnected: true},
		{name: "force-moved", update: moveBranch},
		{name: "unreachable", unreachable: true},
		{name: "published"},
		{name: "legacy-deleted", update: deleteBranch, legacy: true, checkDisconnected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOriginFixture(t)
			base := f.git(f.seed, "rev-parse", "HEAD")
			f.commitMain("branch-only.txt")
			old := f.git(f.seed, "rev-parse", "HEAD")
			f.git(f.seed, "push", "--quiet", f.remote, old+":"+branch)
			f.git(f.clone, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", branch+":"+tracking)

			wantTip := old
			if tc.update != nil {
				wantTip = tc.update(f, base)
			}
			if tip := f.git(f.remote, "for-each-ref", "--format=%(objectname)", branch); tip != wantTip {
				t.Fatalf("live branch points to %q, want %q", tip, wantTip)
			}
			live := strings.Fields(f.git(f.remote, "rev-list", "--all"))
			if !slices.Contains(live, base) || slices.Contains(live, old) != (tc.update == nil) {
				t.Fatalf("live origin reaches %v, want base %s and reachability of %s to be %t", live, base, old, tc.update == nil)
			}
			if tip := f.git(f.clone, "rev-parse", tracking); tip != old {
				t.Fatalf("pod tracking ref points to %s, want %s", tip, old)
			}
			holders := strings.Fields(f.git(f.clone, "for-each-ref", "--format=%(refname)", "--contains="+old))
			if !slices.Equal(holders, []string{tracking}) {
				t.Fatalf("pod refs reaching %s = %q, want only %s", old, holders, tracking)
			}
			gitHead := strings.Fields(f.git(f.clone, "rev-list", "HEAD"))
			jjLocal := strings.Fields(f.run.Out(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "--no-graph",
				"-r", "::(working_copies() | bookmarks() | tags())", "-T", `commit_id ++ "\n"`))
			if !slices.Contains(gitHead, base) || slices.Contains(gitHead, old) || !slices.Contains(jjLocal, base) || slices.Contains(jjLocal, old) {
				t.Fatalf("pod HEAD reaches %v and jj local roots reach %v, want both to reach base %s without reaching %s", gitHead, jjLocal, base, old)
			}

			var failedOriginRead atomic.Bool
			opts := []rigOption{withOriginTips(f), withWorkspaceReading(f.readLauncherWork)}
			if tc.unreachable {
				f.origin.Base = "https://" + testport.Refused(t)
				opts = append(opts, withOptions(func(o *Options) {
					read := o.OriginTips
					o.OriginTips = func(ctx context.Context, repo ghrepo.Repository) (map[string]bool, error) {
						tips, err := read(ctx, repo)
						if err != nil {
							failedOriginRead.Store(true)
						}
						return tips, err
					}
				}))
			}
			if !tc.legacy {
				opts = append(opts, withOriginComparison())
			}
			g := newRig(t, nil, opts...)
			loc := g.spawn(workerSpec(t))
			for _, allHeads := range []bool{false, true} {
				t.Run(shimwire.ReadScope(allHeads), func(t *testing.T) {
					work, err := g.r.PodWorkspaceWork(g.ctx, testTree, allHeads, nil)
					if work.PodUID != loc.Sandbox.PodUID {
						t.Errorf("workspace read identified pod %q, want %q", work.PodUID, loc.Sandbox.PodUID)
					}
					if tc.unreachable {
						if err == nil || work.HoldsWork() {
							t.Fatalf("workspace read returned %+v, %v, want a failed read", work, err)
						}
						if !failedOriginRead.Swap(false) {
							t.Fatalf("workspace read failed with %v without an origin read failure", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("workspace read: %v", err)
					}
					var want []string
					if !tc.legacy && !slices.Contains(live, old) {
						want = []string{old}
					}
					if work.Changed || work.Count != len(want) || !slices.Equal(work.Commits, want) || work.HoldsWork() != (len(want) > 0) {
						t.Errorf("workspace read = %+v, want exactly %q and a clean working copy", work, want)
					}
				})
			}
			if tc.checkDisconnected {
				t.Run("disconnected-launcher", func(t *testing.T) {
					recordClaims(t, g, loc)
					shim := &readingConn{Conn: fake.NewConn(), read: f.read}
					g.conns.Register(workerToken, shim)
					launcherSessionOf(g, workerToken).close()
					if reader, _ := g.r.launchers.podLaunchers(testTree, loc.Sandbox.PodUID); reader != nil {
						t.Fatal("the pod still has a connected workspace launcher")
					}
					if cached := f.read(nil); cached.HoldsWork() {
						t.Fatalf("the shim's cached read = %+v, want it to appear clean after the deletion", cached)
					}
					work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
					if len(shim.asked()) != 1 || work.PodUID != loc.Sandbox.PodUID || work.HoldsWork() {
						t.Fatalf("workspace read = %+v, %v after %d shim reads; want the cached answer tested for pod %s", work, err, len(shim.asked()), loc.Sandbox.PodUID)
					}
					if tc.legacy {
						if err != nil {
							t.Fatalf("a known legacy pod could no longer use its shim's clean read: %v", err)
						}
					} else if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) {
						t.Fatalf("comparison-capable pod was reported as %+v, %v; want an ordinary failed read to keep it", work, err)
					}
				})
			}
		})
	}
}

func (f *originFixture) readLauncherWork(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
	var held []string
	answer, _ := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		budget := time.Duration(request.TimeoutMs) * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		started := time.Now()
		head, changed, work, originHeld, err := workspace.ReadWorkWithOrigin(func(input []byte, args ...string) (string, error) {
			return workspace.RunCommand(ctx, procgroup.NoReaper, budget, started, f.env, f.ws, input, args)
		}, "jj", f.ws, f.t.TempDir(), request.AllHeads, request.MergedHeads, request.OriginTips, shimwire.MaxWorkspaceWorkCommits)
		held = originHeld
		return head, changed, work, err
	})
	answer.AllHeads = request.AllHeads && answer.OK
	if answer.OK && request.OriginTips != nil {
		answer.OriginCompared = true
		answer.OriginHeld = held
	}
	return answer
}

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

func TestOriginRechecksAPublishedWorkingCopyMissingFromTheCommitList(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	published := f.commit("published working copy")
	f.run.Run(f.ws, "jj", "edit", "-R", f.ws, published)
	f.git(f.clone, "push", "--quiet", f.remote, published+":refs/heads/legion/"+testTree)
	g := newRig(t, nil, withOriginTips(f))
	loc := g.spawn(workerSpec(t))
	first := runtime.WorkspaceWork{Head: published, Changed: true, PodUID: loc.Sandbox.PodUID}
	reads := 0
	read := func(heads []string) (runtime.WorkspaceWork, error) {
		reads++
		if !slices.Equal(heads, []string{published}) {
			t.Fatalf("read again with %v, want the verified head %s", heads, published)
		}
		again := f.read(heads)
		again.PodUID = first.PodUID
		return again, nil
	}
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, nil, first, read)
	if reads != 1 || work.Changed || work.Count != 0 || !slices.Equal(work.OriginHeld, []string{published}) {
		t.Errorf("the published working copy read = %+v, after %d new reads; want no work", work, reads)
	}
	f.write(f.ws, "a-new-edit.txt")
	work = g.r.leaveOutOriginHeld(g.ctx, testTree, nil, first, read)
	if reads != 2 || !work.Changed || work.Count == 0 || work.Head == published {
		t.Errorf("the working copy edited between reads = %+v, after %d new reads; want the new unpublished work", work, reads)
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

var provisionToken = func() string {
	token, _ := staticTokens{}.Token(context.Background(), testRepository)
	return token
}()

var testRepository = ghrepo.MustParse("sjawhar/legion-smoke")

func withOriginTips(f *originFixture) rigOption {
	return withOptions(func(o *Options) {
		read, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: f.origin.Base}, f.origin.CA, o.Tokens.Token)
		if err != nil {
			f.t.Fatal(err)
		}
		o.OriginTips = read
	})
}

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
		f.commitMain(file)
	}
	if len(files) != 0 {
		f.git(f.seed, "push", "--quiet", f.remote, "main")
	}
	return f
}

func (f *originFixture) pushMain(file string) {
	f.t.Helper()
	f.commitMain(file)
	f.git(f.seed, "push", "--quiet", f.remote, "main")
}

func (f *originFixture) commitMain(file string) {
	f.t.Helper()
	f.write(f.seed, file)
	f.git(f.seed, "add", "-A")
	f.git(f.seed, "commit", "--quiet", "-m", file)
}

func (f *originFixture) cloneAndAdd(rev string, args ...string) {
	f.t.Helper()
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

func (f *originFixture) commit(message string) string {
	f.t.Helper()
	f.commits++
	f.write(f.ws, "file"+strconv.Itoa(f.commits)+".txt")
	f.run.Run(f.ws, "jj", "commit", "-R", f.ws, "-m", message)
	return f.run.Out(f.ws, "jj", "log", "-R", f.ws, "--ignore-working-copy", "-r", "@-", "--no-graph", "-T", "commit_id")
}

func (f *originFixture) readWork(heads []string) (string, bool, []string, error) {
	return workspace.ReadWork(func(args ...string) (string, error) {
		return workspace.RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), f.env, f.ws, nil, args)
	}, "jj", f.ws, f.t.TempDir(), heads)
}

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

func (c *readingConn) asked() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.heads)
}

func TestTheLegacyOriginLimitReportsIncompleteWorkBeyondTheSample(t *testing.T) {
	t.Parallel()
	first, last := strings.Repeat("b", 40), strings.Repeat("c", 40)
	var merged []string
	for i := range 99 {
		merged = append(merged, fmt.Sprintf("%040x", i+1))
	}
	visible := make([]string, 20)
	for i := range visible {
		visible[i] = fmt.Sprintf("%040x", 200+i)
	}
	for _, tc := range []struct {
		name     string
		tips     map[string]bool
		sample   []string
		count    int
		merged   int
		wantFlag bool
	}{
		{"origin holds a sampled commit", map[string]bool{first: true, last: true}, []string{last}, 1, 99, true},
		{"origin holds only an unsampled commit", map[string]bool{first: true, last: true}, visible, 21, 99, true},
		{"the final read was clean", map[string]bool{first: true}, nil, 0, 99, false},
		{"the comparison stopped before the cap", map[string]bool{first: true}, []string{last}, 1, 98, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) { return tc.tips, nil }
			}), withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				sample, count := append([]string{first}, tc.sample...), tc.count+1
				sample = sample[:min(len(sample), 20)]
				if slices.Contains(request.MergedHeads, first) {
					sample, count = tc.sample, tc.count
				}
				return shimwire.WorkspaceWorkResult{OK: true, AllHeads: true, Head: last, Count: count, Commits: sample}
			}))
			loc := g.spawn(workerSpec(t))
			got, err := g.r.PodWorkspaceWork(g.ctx, testTree, true, merged[:tc.merged])
			if err != nil || got.PodUID != loc.Sandbox.PodUID || got.Count != tc.count || !slices.Equal(got.Commits, tc.sample) ||
				!slices.Equal(got.OriginHeld, []string{first}) {
				t.Fatalf("legacy read = %+v, %v, want %d remaining commits in pod %s", got, err, tc.count, loc.Sandbox.PodUID)
			}
			attrs := fmt.Sprint(runtime.ReadAttrs("launcher", true, got.PodUID, got, nil))
			if strings.Contains(attrs, "workspaceOriginComparisonLimit 100") != tc.wantFlag {
				t.Errorf("legacy read attributes = %s, want the 100-head cap reported: %t", attrs, tc.wantFlag)
			}
		})
	}
}

func TestAnOriginSizeLimitStaysWithTheWork(t *testing.T) {
	t.Parallel()
	const local = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name string
		size string
		read func(*testing.T) workspace.OriginTips
	}{
		{"ref listing bound", "32 MiB", func(t *testing.T) workspace.OriginTips { return originListingAtLimit(t, local, "0000") }},
		{"origin ended before its flush", "", func(t *testing.T) workspace.OriginTips { return originListingAtLimit(t, local, "") }},
		{"launcher frame bound", "64 MiB", func(*testing.T) workspace.OriginTips {
			return func(context.Context, ghrepo.Repository) (map[string]bool, error) {
				tips := make(map[string]bool, 1_010_000)
				for i := range 1_010_000 {
					tips[fmt.Sprintf("%064x", i+1)] = true
				}
				return tips, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := tc.read(t)
			g := newRig(t, nil, withOriginComparison(), withOptions(func(o *Options) {
				o.OriginTips = read
			}), withWorkspaceReading(func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				t.Error("the launcher received a workspace read before it could receive a verified snapshot")
				return shimwire.WorkspaceWorkResult{Error: "unexpected read"}
			}))
			loc := g.spawn(workerSpec(t))
			got, err := g.r.PodWorkspaceWork(g.ctx, testTree, true, nil)
			if err == nil || got.PodUID != loc.Sandbox.PodUID || got.HoldsWork() {
				t.Fatalf("workspace read = %+v, %v, want a failed read for pod %s", got, err, loc.Sandbox.PodUID)
			}
			if tc.size == "" {
				if got.OriginComparisonLimit != "" || !strings.Contains(err.Error(), "before its flush") {
					t.Fatalf("workspace read = %+v, %v, want a truncated listing error without a size limit", got, err)
				}
			} else if !strings.Contains(got.OriginComparisonLimit, tc.size) || !strings.Contains(err.Error(), tc.size) {
				t.Errorf("workspace read = %+v, %v, want the %s origin comparison limit", got, err, tc.size)
			}
		})
	}
}

func originListingAtLimit(t *testing.T, commit, trailing string) workspace.OriginTips {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		prefix := "8000" + commit + " refs/tags/"
		packet := prefix + strings.Repeat("x", 32768-len(prefix)-1) + "\n"
		for range 1024 {
			if _, err := io.WriteString(w, packet); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, trailing)
	}))
	t.Cleanup(server.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	read, err := workspace.NewOriginTips(procgroup.NoReaper, workspace.GitOrigin{Base: server.URL}, ca, func(context.Context, ghrepo.Repository) (string, error) {
		return "test-token", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func TestTheSandboxRequiresAnAffirmedOriginComparison(t *testing.T) {
	t.Parallel()
	head, published, merged := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name          string
		roleRead      string
		emptyOrigin   bool
		listingFailed bool
		notesFailed   bool
		unaffirmed    bool
		differentHead bool
		wantError     string
	}{
		{name: "launcher"},
		{name: "role fallback", roleRead: "older shim"},
		{name: "role follow-up", roleRead: "work"},
		{name: "clean role follow-up", roleRead: "clean"},
		{name: "missing affirmation", unaffirmed: true, wantError: "did not match the requested origin comparison"},
		{name: "notes failed after refs", notesFailed: true},
		{name: "remote listing failed despite a returned map", listingFailed: true, wantError: "origin unavailable"},
		{name: "remote listing failed after a clean role read", roleRead: "clean", listingFailed: true, wantError: "origin unavailable"},
		{name: "verified empty origin", emptyOrigin: true},
		{name: "role and launcher read different heads", roleRead: "clean", differentHead: true, wantError: "the role read head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOriginComparison(), withOptions(func(o *Options) {
				o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
					tips := map[string]bool{published: true, merged: false}
					switch {
					case tc.listingFailed:
						return tips, errors.New("origin unavailable")
					case tc.notesFailed:
						return tips, fmt.Errorf("%w: origin disconnected", workspace.ErrOriginNotes)
					case tc.emptyOrigin:
						return map[string]bool{}, nil
					default:
						return tips, nil
					}
				}
			}), withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				answer := shimwire.WorkspaceWorkResult{OK: true, Head: head, AllHeads: request.AllHeads, SideHeads: true}
				answer.OriginCompared = request.OriginTips != nil && !tc.unaffirmed
				if tc.differentHead {
					answer.Head = merged
				}
				return answer
			}))
			loc := g.spawn(workerSpec(t))
			var got runtime.WorkspaceWork
			var err error
			if tc.roleRead != "" {
				recordClaims(t, g, loc)
				shim := fake.NewConn()
				switch tc.roleRead {
				case "older shim":
					shim.FailWorkspaceWork(runtime.ErrWorkspaceSideHeadsNotRead)
				case "work":
					shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: head, Count: 1, Commits: []string{published}})
				case "clean":
					shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: head})
				}
				g.conns.Register(workerToken, shim)
				got, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, []string{merged})
			} else {
				got, err = g.r.PodWorkspaceWork(g.ctx, testTree, true, []string{merged})
			}
			if got.PodUID != loc.Sandbox.PodUID || got.HoldsWork() {
				t.Fatalf("read = %+v, %v, want no work reported for pod %s", got, err, loc.Sandbox.PodUID)
			}
			if tc.wantError == "" {
				if err != nil || got.Head != head {
					t.Fatalf("read = %+v, %v, want a clean read at %s", got, err, head)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("read = %+v, %v, want a failed read naming %q", got, err, tc.wantError)
			}
			sent := g.workspaceReadsSent()
			if tc.listingFailed {
				if len(sent) != 0 {
					t.Fatalf("a failed listing sent %+v, want no launcher read", sent)
				}
				return
			}
			wantSnapshot := []string{published}
			if tc.emptyOrigin {
				wantSnapshot = []string{}
			}
			allHeads := tc.roleRead == "" || tc.roleRead == "older shim"
			if len(sent) != 1 || sent[0].OriginTips == nil || !slices.Equal(sent[0].OriginTips, wantSnapshot) ||
				sent[0].AllHeads != allHeads || !slices.Equal(sent[0].MergedHeads, []string{merged}) {
				t.Fatalf("sent %+v, want one read with allHeads=%t, merged head %s and origin tips %v", sent, allHeads, merged, wantSnapshot)
			}
		})
	}
}

func TestAnOlderReviewersWorkStaysWithItsWorkspaceReader(t *testing.T) {
	t.Parallel()
	head, published, local := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	g := newRig(t, nil, withOriginComparison(), withOptions(func(o *Options) {
		o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
			return map[string]bool{published: true}, nil
		}
	}), withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		return shimwire.WorkspaceWorkResult{OK: true, Head: head, SideHeads: true, OriginCompared: request.OriginTips != nil}
	}))
	loc := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	recordClaims(t, g, loc)
	shim := &readingConn{Conn: fake.NewConn(), read: func(heads []string) runtime.WorkspaceWork {
		work := []string{local, published}
		if slices.Contains(heads, published) {
			work = []string{local}
		}
		return runtime.WorkspaceWork{Head: head, Count: len(work), Commits: work}
	}}
	g.conns.Register(otherToken, shim)
	got, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if err != nil || got.PodUID != loc.Sandbox.PodUID || got.Head != head || got.Count != 1 || !slices.Equal(got.Commits, []string{local}) {
		t.Fatalf("reviewer's read = %+v, %v, want its unpublished commit %s", got, err, local)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 0 {
		t.Fatalf("the reviewer's read sent %+v to the launcher, want it to stay with the shim", sent)
	}
}
