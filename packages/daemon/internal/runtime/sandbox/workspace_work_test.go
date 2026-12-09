package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The workspace read is asked of the shim of the named claim, over that claim's connection, and
// only where the claim's recorded process runs in the issue's own running pod: a claim with no
// process, one whose recorded pod is not the running one, and one with no connection are each a
// refusal naming why, never an answer of no work, and no shim is asked. The answer the shim gives
// is the runtime's, asked within the runtime's slow-command budget (Options.SlowCommandTimeout).
func TestWorkspaceWorkAsksTheRoleOfTheRunningPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	stale := sandboxLocator(workerToken, "uid-pod-stale")
	stored := func(locator *runtime.Locator) {
		g.store.mu.Lock()
		defer g.store.mu.Unlock()
		g.store.claims = []supervise.Claim{{
			Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: locator,
		}}
	}
	conn := fake.NewConn()
	want := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Changed: true, Commits: []string{strings.Repeat("b", 40)}, Count: 1}
	conn.SetWorkspaceWork(want)

	for _, refusal := range []struct {
		name     string
		locator  *runtime.Locator
		register bool
		says     string
	}{
		{name: "a claim with no process", locator: nil, register: true, says: "holds no role process to read it"},
		{name: "a claim whose recorded pod is not the running one", locator: &stale, register: true, says: "is not in its running issue pod"},
		{name: "a claim with no connection", locator: &loc, register: false, says: "has no connection to ask over"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			stored(refusal.locator)
			g.conns.Remove(workerToken)
			if refusal.register {
				g.conns.Register(workerToken, conn)
			}
			got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
			if err == nil || !strings.Contains(err.Error(), refusal.says) {
				t.Fatalf("WorkspaceWork = %+v, %v; want a refusal saying %q", got, err, refusal.says)
			}
			if reads := conn.WorkspaceWorkReads(); len(reads) != 0 {
				t.Fatalf("the shim was asked %+v for a claim the runtime refuses", reads)
			}
		})
	}

	stored(&loc)
	g.conns.Register(workerToken, conn)
	got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.Changed != want.Changed || !slices.Equal(got.Commits, want.Commits) || got.Count != want.Count {
		t.Fatalf("WorkspaceWork = %+v, want the shim's reading %+v", got, want)
	}
	reads := conn.WorkspaceWorkReads()
	if len(reads) != 1 || reads[0].Issue != testTree || reads[0].Timeout != testSlowCommandTimeout {
		t.Fatalf("the shim was asked %+v, want one read of %s within %v, the runtime's SlowCommandTimeout", reads, testTree, testSlowCommandTimeout)
	}
}

// A read through the reviewer uses its own shim, as the tester's does. The reviewer has local edits
// in the issue workspace, while the launcher's stand-in would report no change. Reading through
// the reviewer must count its edits so a release does not discard them.
func TestAReadThroughTheReviewerCountsItsLocalWorkspaceEdits(t *testing.T) {
	t.Parallel()
	issueHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: issueHead}))
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the reviewer runs in pod %s and the tester in %s, want the issue's one pod", reviewer.Sandbox.PodUID, tester.Sandbox.PodUID)
	}
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester, PluginContract: testContracts.Daemon},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: testContracts.Daemon},
	}
	g.store.mu.Unlock()
	reviewerShim, shared := fake.NewConn(), fake.NewConn()
	reviewerShim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead, Changed: true})
	shared.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, reviewerShim)
	g.conns.Register(workerToken, shared)

	work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, nil)
	if err != nil {
		t.Fatalf("the read through the reviewer: %v", err)
	}
	if !work.HoldsWork() || !work.Changed || work.Head != shimHead {
		t.Fatalf("the read through the reviewer = %+v, want its local change at %s", work, shimHead)
	}
	if reads := reviewerShim.WorkspaceWorkReads(); len(reads) != 1 {
		t.Fatalf("the reviewer's shim was asked %+v, want one read", reads)
	}
	if sent := g.workspaceReadsSent(); len(sent) != 0 {
		t.Fatalf("the launcher was sent %+v, want no read through it while the reviewer runs", sent)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil || !work.Changed || work.Head != issueHead {
		t.Fatalf("control: the read through the tester = %+v, %v; want its shim's reading of the change at %s", work, err, issueHead)
	}
	if reads := shared.WorkspaceWorkReads(); len(reads) != 1 {
		t.Fatalf("control: the tester's shim was asked %+v, want one read", reads)
	}
}

// A read through any role's claim sends the merged heads to its shim, which leaves them out with
// their ancestors (fake.WorkspaceWorkRead, the stream's frame). More heads than
// shimwire.MaxWorkspaceWorkMergedHeads is the read's error, the frame's own refusal, and neither
// shim is sent a frame. Dropping the heads through either role fails this test.
func TestAReadThroughARoleSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	issueHead := strings.Repeat("a", 40)
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{
		{Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: &tester, PluginContract: testContracts.Daemon},
		{Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: testContracts.Daemon},
	}
	g.store.mu.Unlock()
	shim := fake.NewConn()
	shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(workerToken, shim)
	reviewerShim := fake.NewConn()
	reviewerShim.SetWorkspaceWork(runtime.WorkspaceWork{Head: issueHead, Changed: true})
	g.conns.Register(otherToken, reviewerShim)
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}

	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads)
	if err != nil || !work.Changed {
		t.Fatalf("the read through the tester = %+v, %v; want its shim's change", work, err)
	}
	if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the tester's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}

	work, err = g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
	if err != nil || !work.Changed || work.Head != issueHead {
		t.Fatalf("the read through the reviewer = %+v, %v; want its shim's reading", work, err)
	}
	if reads := reviewerShim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the reviewer's shim was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}

	over := headsOverTheBound()
	for _, token := range []claim.Token{workerToken, otherToken} {
		if work, err := g.r.WorkspaceWork(g.ctx, testTree, token, over); !errors.Is(err, shimwire.ErrMalformedFrame) || work.HoldsWork() {
			t.Fatalf("a read through %s with %d merged heads = %+v, %v; want the frame's own refusal and no work", token, len(over), work, err)
		}
	}
	if reads, reviewerReads := shim.WorkspaceWorkReads(), reviewerShim.WorkspaceWorkReads(); len(reads) != 1 || len(reviewerReads) != 1 {
		t.Fatalf("after the reads over the bound the tester was asked %d reads and the reviewer %d, want the one each before", len(reads), len(reviewerReads))
	}
}

// An already-running reviewer generation from an earlier own-clone deployment can still hold
// LEGION_WORKSPACE pointed at its private clone, so a clean reply from its shim cannot clear the
// pod without the launcher also reading the ordinary issue workspace in the same recorded pod. A
// work-bearing or failed read keeps the pod directly without fabricating counts across stores, and
// a known-current reviewer stays on the ordinary one-read shim path.
func TestAStaleReviewerCannotHideIssueWorkspaceWork(t *testing.T) {
	t.Parallel()
	issueHead, shimHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
	issueCommit, localCommit := strings.Repeat("b", 40), strings.Repeat("e", 40)
	heads := []string{strings.Repeat("d", 40)}
	staleContract := testContracts.Daemon - 1

	setup := func(t *testing.T, contract int, launcherAnswer shimwire.WorkspaceWorkResult) (*rig, runtime.Locator, *fake.Conn) {
		t.Helper()
		g := newRig(t, nil, withWorkspaceRead(launcherAnswer))
		reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
		g.store.mu.Lock()
		g.store.claims = []supervise.Claim{{
			Token: otherToken, Project: testProject, Tree: testTree, Issue: testTree,
			Role: claim.RoleReviewer, Locator: &reviewer, PluginContract: contract,
		}}
		g.store.mu.Unlock()
		shim := fake.NewConn()
		g.conns.Register(otherToken, shim)
		return g, reviewer, shim
	}

	t.Run("clean legacy shim plus dirty issue copy", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true, Commits: []string{issueCommit}, Count: 1,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the dirty issue workspace read", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != issueHead || work.Count != 1 ||
			!slices.Equal(work.Commits, []string{issueCommit}) || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want dirty issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
			t.Fatalf("the reviewer's shim was asked %+v, want one read carrying %q", reads, heads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 1 || sent[0].AllHeads || !slices.Equal(sent[0].MergedHeads, heads) {
			t.Fatalf("the launcher was sent %+v, want one ordinary read carrying %q", sent, heads)
		}
	})

	t.Run("clean unrecorded-contract shim plus dirty issue copy", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, 0, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the dirty issue workspace read", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want dirty issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("legacy reviewer-local work plus clean issue copy", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead, Changed: true, Commits: []string{localCommit}, Count: 1})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want the reviewer's local work", err)
		}
		if !work.HoldsWork() || !work.Changed || work.Head != shimHead || work.Count != 1 || !slices.Equal(work.Commits, []string{localCommit}) {
			t.Fatalf("WorkspaceWork = %+v, want reviewer-local work at %s", work, shimHead)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 {
			t.Fatalf("the reviewer's shim was asked %+v, want one read", reads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v, want no supplement read when the shim already reported work", sent)
		}
	})

	t.Run("legitimate all-clean legacy reviewer", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want clean read", err)
		}
		if work.HoldsWork() || work.Changed || work.Count != 0 || work.Head != issueHead || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, want clean issue workspace at %s in pod %s", work, issueHead, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("failed legacy shim read", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: true, Head: issueHead})
		shim.FailWorkspaceWork(errors.New("shim jj failed"))

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err == nil || !strings.Contains(err.Error(), "shim jj failed") || work.HoldsWork() {
			t.Fatalf("WorkspaceWork = %+v, %v; want shim read failure", work, err)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v after a shim failure, want none", sent)
		}
	})

	t.Run("failed launcher supplement read", func(t *testing.T) {
		t.Parallel()
		g, reviewer, shim := setup(t, staleContract, shimwire.WorkspaceWorkResult{OK: false, Error: "launcher jj failed"})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err == nil || !strings.Contains(err.Error(), "launcher jj failed") || work.HoldsWork() || work.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("WorkspaceWork = %+v, %v; want launcher refusal naming pod %s", work, err, reviewer.Sandbox.PodUID)
		}
		if reads, sent := shim.WorkspaceWorkReads(), g.workspaceReadsSent(); len(reads) != 1 || len(sent) != 1 {
			t.Fatalf("shim reads %d, launcher reads %d; want one each", len(reads), len(sent))
		}
	})

	t.Run("current reviewer uses ordinary shim read", func(t *testing.T) {
		t.Parallel()
		g, _, shim := setup(t, testContracts.Daemon, shimwire.WorkspaceWorkResult{
			OK: true, Head: issueHead, Changed: true,
		})
		shim.SetWorkspaceWork(runtime.WorkspaceWork{Head: shimHead})

		work, err := g.r.WorkspaceWork(g.ctx, testTree, otherToken, heads)
		if err != nil {
			t.Fatalf("WorkspaceWork = %v, want ordinary clean shim read", err)
		}
		if work.HoldsWork() || work.Head != shimHead {
			t.Fatalf("WorkspaceWork = %+v, want clean shim read at %s", work, shimHead)
		}
		if reads := shim.WorkspaceWorkReads(); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
			t.Fatalf("the reviewer's shim was asked %+v, want one read carrying %q", reads, heads)
		}
		if sent := g.workspaceReadsSent(); len(sent) != 0 {
			t.Fatalf("the launcher was sent %+v for a known-current reviewer, want none", sent)
		}
	})
}
