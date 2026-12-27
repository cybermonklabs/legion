package sandbox

import (
	"cmp"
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
			if presented := f.origin.Presented(); !slices.Equal(presented, []string{provisionToken, provisionToken}) {
				t.Errorf("origin was presented %q, want one read, its two requests (the advertisement and ls-refs) each with the provisioning token of the pod's repository", presented)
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

func TestALauncherReadAfterAFetchWithADepthCountsNoneOfMainsHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range depthFetchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDepthFetchFixture(t, tc)
			var want []string
			if tc.unpushed {
				want = []string{f.commit("not on origin")}
			}
			g := newRig(t, nil, withOriginTips(f), withWorkspaceReading(f.launcherRead))
			loc := g.spawn(workerSpec(t))
			work, err := g.r.PodWorkspaceWork(g.ctx, testTree, nil)
			if err != nil {
				t.Fatalf("the read: %v", err)
			}
			if !slices.Equal(work.Commits, want) || work.Count != len(want) || work.PodUID != loc.Sandbox.PodUID {
				t.Errorf("the launcher read = %+v, want the work %v in pod %s", work, want, loc.Sandbox.PodUID)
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
	if _, _, work, err := f.readWork(nil); err == nil || !strings.Contains(err.Error(), "git fetch --unshallow origin") {
		t.Errorf("the workspace answered work %v and %v, want a failure that names `git fetch --unshallow origin`", work, err)
	}
	g := newRig(t, nil, withWorkspaceReading(f.launcherRead))
	loc := g.spawn(workerSpec(t))
	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, nil)
	if err == nil || !strings.Contains(err.Error(), "git fetch --unshallow origin") || work.HoldsWork() || work.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the launcher read = %+v, %v; want a failure that names `git fetch --unshallow origin` and pod %s", work, err, loc.Sandbox.PodUID)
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

func TestAReadThroughThePodsLauncherLeavesOutTheWorkATagAtOriginHolds(t *testing.T) {
	t.Parallel()
	f := newOriginFixture(t)
	preserved := f.commit("preserved")
	unpushed := f.commit("unpushed")
	f.git(f.clone, "push", "--quiet", "origin", preserved+":refs/tags/preserve/"+testTree+"/keep")
	merged := strings.Repeat("a", 40)
	g := newRig(t, nil, withOriginTips(f), withWorkspaceReading(f.launcherRead))
	loc := g.spawn(workerSpec(t))

	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, []string{merged})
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
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, first, func(heads []string) (runtime.WorkspaceWork, error) {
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
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, first, read)
	if reads != 1 || work.Changed || work.Count != 0 || !slices.Equal(work.OriginHeld, []string{published}) {
		t.Errorf("the published working copy read = %+v, after %d new reads; want no work", work, reads)
	}
	f.write(f.ws, "a-new-edit.txt")
	work = g.r.leaveOutOriginHeld(g.ctx, testTree, first, read)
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
	work := g.r.leaveOutOriginHeld(g.ctx, testTree, first, func(heads []string) (runtime.WorkspaceWork, error) {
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
	work := g.r.leaveOutOriginHeld(ctx, testTree, first, func([]string) (runtime.WorkspaceWork, error) {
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

func (f *originFixture) launcherRead(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
	answer, _ := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
		return f.readWork(request.MergedHeads)
	})
	return answer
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

// A pod of a SHA-256 repository answers 64-digit commits; the read again that leaves out a commit
// origin holds sends that commit as a merged head, so the request takes the width the answer took.
func TestAReadOfASHA256WorkspaceLeavesOutTheCommitOriginHolds(t *testing.T) {
	t.Parallel()
	published, unpushed, head := strings.Repeat("ab", 32), strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
				return map[string]bool{published: true}, nil
			}
		}),
		withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
			answer, _ := shimwire.AnswerWorkspaceWork(request, func() (string, bool, []string, error) {
				work := []string{published, unpushed}
				if slices.Contains(request.MergedHeads, published) {
					work = []string{unpushed}
				}
				return head, false, work, nil
			})
			return answer
		}))
	loc := g.spawn(workerSpec(t))

	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, nil)
	if err != nil {
		t.Fatalf("the read through the launcher: %v", err)
	}
	if !slices.Equal(work.Commits, []string{unpushed}) || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID || !slices.Equal(work.OriginHeld, []string{published}) {
		t.Fatalf("the read of a SHA-256 workspace = %+v, want the work %s alone in pod %s and %s held by origin", work, unpushed, loc.Sandbox.PodUID, published)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 2 || len(sent[0].MergedHeads) != 0 || !slices.Equal(sent[1].MergedHeads, []string{published}) {
		t.Fatalf("the launcher was sent %+v, want a read with no merged head, then one with the 64-digit %s", sent, published)
	}
}

// A pod made before 64-digit merged heads refuses the read again as malformed. Its first answer
// still shows the clean case: every listed commit an origin tip, the list whole, the working copy
// unchanged. Any other first answer stands as the pod read it.
func TestAnOlderLaunchersWholeAnswerOfCommitsOriginHoldsReadsAsNoWork(t *testing.T) {
	t.Parallel()
	published, other, unpushed, head := strings.Repeat("ab", 32), strings.Repeat("12", 32), strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	recorded := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name    string
		merged  []string
		work    []string
		count   int
		changed bool
		refusal string
		partial bool
		clean   bool
	}{
		{name: "every commit an origin tip", work: []string{published, other}, count: 2, clean: true},
		{name: "control: one commit origin lacks", work: []string{published, unpushed}, count: 2},
		{name: "control: a changed working copy", work: []string{published}, count: 1, changed: true},
		{name: "control: a list cut short of its count", work: []string{published}, count: 2},
		{name: "control: a read again that fails for another reason", work: []string{published, other}, count: 2, refusal: "jj: the workspace is locked by another operation"},
		{name: "control: an answer that does not affirm it read the side heads", work: []string{published, other}, count: 2, partial: true},
		{name: "control: a refusal of the head, not of a merged head", work: []string{published, other}, count: 2, refusal: "workspace-work head is not a commit id"},
		{name: "control: a refusal of the merged heads for another reason", work: []string{published, other}, count: 2, refusal: "workspace-work mergedHeads 0 could not be read"},
		{name: "every commit an origin tip, one of them a recorded merged head", merged: []string{recorded, published}, work: []string{published, other}, count: 2, clean: true},
		{name: "control: a recorded merged head at an origin tip beside a commit origin lacks", merged: []string{recorded, published}, work: []string{published, unpushed}, count: 2},
		{name: "control: a recorded merged head at an origin tip under a changed working copy", merged: []string{recorded, published}, work: []string{published}, count: 1, changed: true},
		{name: "control: a recorded merged head at an origin tip in a list cut short of its count", merged: []string{recorded, published}, work: []string{published}, count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil,
				withOptions(func(o *Options) {
					o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
						return map[string]bool{published: true, other: true, head: tc.changed}, nil
					}
				}),
				withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
					for i, merged := range request.MergedHeads {
						if len(merged) != 40 {
							refusal := cmp.Or(tc.refusal, "shimwire: malformed frame: workspace-work mergedHeads "+strconv.Itoa(i)+", "+strconv.Quote(merged)+", is not a commit id")
							return shimwire.WorkspaceWorkResult{ID: request.ID, Error: refusal}
						}
					}
					return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head, Changed: tc.changed, Count: tc.count, Commits: tc.work, SideHeads: !tc.partial}
				}))
			loc := g.spawn(workerSpec(t))

			work, err := g.r.PodWorkspaceWork(g.ctx, testTree, tc.merged)
			if err != nil {
				t.Fatalf("the read through the older launcher: %v", err)
			}
			if work.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the read read pod %s, want %s", work.PodUID, loc.Sandbox.PodUID)
			}
			asks, sent := 2, []string(nil)
			if tc.merged != nil {
				asks, sent = 3, []string{recorded}
			}
			if reads := g.workspaceReadsSent(); len(reads) != asks || !slices.Equal(reads[asks-2].MergedHeads, sent) || !slices.Equal(work.MergedHeads, sent) {
				t.Fatalf("the launcher was sent %+v and the read names the merged heads %q, want %d reads, the one before the last answered with %q", reads, work.MergedHeads, asks, sent)
			}
			if tc.clean {
				if len(work.Commits) != 0 || work.Count != 0 || !slices.Equal(work.OriginHeld, tc.work) {
					t.Fatalf("the read = %+v, want no work and %v held by origin", work, tc.work)
				}
				return
			}
			if !slices.Equal(work.Commits, tc.work) || work.Count != tc.count || len(work.OriginHeld) != 0 {
				t.Fatalf("the read = %+v, want the first answer %v (count %d) as work and nothing held by origin", work, tc.work, tc.count)
			}
		})
	}
}

func TestAnOlderLaunchersSecondReadKeepsOutTheSHA256HeadItRefused(t *testing.T) {
	t.Parallel()
	published, unpushed, head := strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	g := newRig(t, nil,
		withOptions(func(o *Options) {
			o.OriginTips = func(context.Context, ghrepo.Repository) (map[string]bool, error) {
				return map[string]bool{published: true}, nil
			}
		}),
		withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
			work := []string{published, unpushed}
			if slices.Contains(request.MergedHeads, published) {
				work = []string{unpushed}
			}
			return olderReaderCase{}.launcher(shimwire.WorkspaceWorkResult{OK: true, Head: head, Count: len(work), Commits: work, SideHeads: true})(request)
		}))
	g.spawn(workerSpec(t))

	work, err := g.r.PodWorkspaceWork(g.ctx, testTree, mixedFormatHeads)
	answered := slices.Concat(sha1FormatHeads, []string{published})
	if err != nil || !slices.Equal(work.Commits, []string{unpushed}) || work.Count != 1 || !slices.Equal(work.OriginHeld, []string{published}) || !slices.Equal(work.MergedHeads, answered) {
		t.Fatalf("the read = %+v, %v; want the work %s alone, %s held by origin and the heads %q of the request the launcher answered last", work, err, unpushed, published, answered)
	}
	asks := [][]string{mixedFormatHeads, sha1FormatHeads, answered}
	if sent, _ := launcherAsks(g); !slices.EqualFunc(sent, asks, slices.Equal) {
		t.Fatalf("the launcher was sent reads with the merged heads %q, want %q", sent, asks)
	}
}

// A launcher built before 64-digit commit ids refuses an ordinary read whose side head has 64
// digits. Its all-head read, which reads no side head, still answers; the read takes it. Any other
// refusal of the ordinary read stands.
func TestAnOlderLaunchersSideHeadRefusalIsReadAgainWithEveryHead(t *testing.T) {
	t.Parallel()
	side, head := strings.Repeat("cd", 32), strings.Repeat("ef", 32)
	for _, tc := range []struct {
		name    string
		refusal string
		allRead bool
	}{
		{name: "a 64-digit side head", refusal: "jj answered " + strconv.Quote(side) + " for a side head, not a commit id", allRead: true},
		{name: "a side head followed by one hex digit", refusal: "jj answered " + strconv.Quote(side+" a") + " for a side head, not a commit id", allRead: true},
		{name: "a side head followed by 65 hex digits", refusal: "jj answered " + strconv.Quote(side+" "+strings.Repeat("a", 65)) + " for a side head, not a commit id", allRead: true},
		{name: "a side head's evolution", refusal: "jj answered " + strconv.Quote(side) + " for a side head's evolution, not a commit id", allRead: true},
		{name: "a wrapped side head's evolution with a second token", refusal: "read workspace: jj answered " + strconv.Quote(side+" abc") + " for a side head's evolution, not a commit id: command failed", allRead: true},
		{name: "control: an empty side head", refusal: `jj answered "" for a side head, not a commit id`},
		{name: "control: a 40-digit side head", refusal: "jj answered " + strconv.Quote(strings.Repeat("c", 40)) + " for a side head, not a commit id"},
		{name: "control: a 63-digit side head", refusal: "jj answered " + strconv.Quote(side[:63]) + " for a side head, not a commit id"},
		{name: "control: a 65-digit side head", refusal: "jj answered " + strconv.Quote(side+"c") + " for a side head, not a commit id"},
		{name: "control: an uppercase side head", refusal: "jj answered " + strconv.Quote(strings.ToUpper(side)) + " for a side head, not a commit id"},
		{name: "control: a nonhex side head", refusal: "jj answered " + strconv.Quote(strings.Repeat("g", 64)) + " for a side head, not a commit id"},
		{name: "control: an empty second token", refusal: "jj answered " + strconv.Quote(side+" ") + " for a side head, not a commit id"},
		{name: "control: an uppercase second token", refusal: "jj answered " + strconv.Quote(side+" AB") + " for a side head, not a commit id"},
		{name: "control: a nonhex second token", refusal: "jj answered " + strconv.Quote(side+" gh") + " for a side head, not a commit id"},
		{name: "control: a third token", refusal: "jj answered " + strconv.Quote(side+" ab cd") + " for a side head, not a commit id"},
		{name: "control: a second token separated by two spaces", refusal: "jj answered " + strconv.Quote(side+"  ab") + " for a side head, not a commit id"},
		{name: "control: a different answer verb", refusal: "jj returned " + strconv.Quote(side) + " for a side head, not a commit id"},
		{name: "control: an unquoted side head", refusal: "jj answered " + side + " for a side head, not a commit id"},
		{name: "control: a missing article", refusal: "jj answered " + strconv.Quote(side) + " for side head, not a commit id"},
		{name: "control: a malformed evolution suffix", refusal: "jj answered " + strconv.Quote(side) + " for a side head evolution, not a commit id"},
		{name: "control: a missing comma", refusal: "jj answered " + strconv.Quote(side) + " for a side head not a commit id"},
		{name: "control: a different refusal suffix", refusal: "jj answered " + strconv.Quote(side) + " for a side head, not a commit hash"},
		{name: "control: another refusal", refusal: "jj: the workspace is locked by another operation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
				if !request.AllHeads {
					return shimwire.WorkspaceWorkResult{ID: request.ID, Error: tc.refusal}
				}
				return shimwire.WorkspaceWorkResult{ID: request.ID, OK: true, Head: head, Count: 1, Commits: []string{side}, AllHeads: true}
			}))
			loc := g.spawn(workerSpec(t))

			work, err := g.r.PodWorkspaceWork(g.ctx, testTree, nil)
			if !tc.allRead {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("the read = %+v, %v; want the launcher's refusal %q", work, err, tc.refusal)
				}
				if sent := g.workspaceReadsSent(); len(sent) != 1 || sent[0].AllHeads {
					t.Fatalf("the launcher was sent %+v, want only the refused ordinary read", sent)
				}
				return
			}
			if err != nil || !slices.Equal(work.Commits, []string{side}) || work.Count != 1 || work.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the read = %+v, %v; want the all-head answer, %s as work in pod %s", work, err, side, loc.Sandbox.PodUID)
			}
			if sent := g.workspaceReadsSent(); len(sent) != 2 || sent[0].AllHeads || !sent[1].AllHeads {
				t.Fatalf("the launcher was sent %+v, want an ordinary read, then an all-head read", sent)
			}
		})
	}
}
