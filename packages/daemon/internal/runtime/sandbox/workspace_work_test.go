package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestWorkspaceWorkAsksTheLauncherOfTheRolesRunningPod(t *testing.T) {
	t.Parallel()
	want := runtime.WorkspaceWork{Head: strings.Repeat("a", 40), Changed: true, Commits: []string{strings.Repeat("b", 40)}, Count: 1}
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: want.Head, Changed: true, Commits: want.Commits, Count: 1, SideHeads: true}))
	loc := g.spawn(workerSpec(t))
	stale := sandboxLocator(workerToken, "uid-pod-stale")
	stored := func(locator *runtime.Locator) {
		g.store.mu.Lock()
		defer g.store.mu.Unlock()
		g.store.claims = []supervise.Claim{{
			Token: workerToken, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.RoleTester, Locator: locator,
		}}
	}
	for _, refusal := range []struct {
		name    string
		locator *runtime.Locator
		says    string
	}{
		{name: "a claim with no process", locator: nil, says: "holds no role process"},
		{name: "a claim whose recorded pod is not the running one", locator: &stale, says: "is not in its running issue pod"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			stored(refusal.locator)
			got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
			if err == nil || !strings.Contains(err.Error(), refusal.says) {
				t.Fatalf("WorkspaceWork = %+v, %v; want a refusal saying %q", got, err, refusal.says)
			}
			if reads := launcherReads(g, workerToken); len(reads) != 0 {
				t.Fatalf("the launcher was asked %+v for a claim the runtime refuses", reads)
			}
		})
	}

	stored(&loc)
	got, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != want.Head || got.Changed != want.Changed || !slices.Equal(got.Commits, want.Commits) || got.Count != want.Count ||
		got.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("WorkspaceWork = %+v, want the launcher's reading %+v in pod %s", got, want, loc.Sandbox.PodUID)
	}
	reads := launcherReads(g, workerToken)
	if len(reads) != 1 || reads[0].Issue != testTree || int64(reads[0].TimeoutMs) != testSlowCommandTimeout.Milliseconds() {
		t.Fatalf("the launcher was asked %+v, want one read of %s within %v, the runtime's SlowCommandTimeout", reads, testTree, testSlowCommandTimeout)
	}
}

func recordClaims(t *testing.T, g *rig, locs ...runtime.Locator) {
	t.Helper()
	claims := make([]supervise.Claim, 0, len(locs))
	for _, loc := range locs {
		slot, ok := loc.Claim.Slot()
		if !ok {
			t.Fatalf("%s names no role", loc.Claim)
		}
		claims = append(claims, supervise.Claim{Token: loc.Claim, Project: testProject, Tree: testTree, Issue: testTree, Role: claim.Role(slot), Locator: &loc})
	}
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	g.store.claims = claims
}

func launcherReads(g *rig, token claim.Token) []shimwire.WorkspaceWork {
	var reads []shimwire.WorkspaceWork
	for _, frame := range g.sent(token) {
		if read, ok := frame.(shimwire.WorkspaceWork); ok {
			reads = append(reads, read)
		}
	}
	return reads
}

func TestAnUnknownLauncherStateIsAnOrdinaryFailedRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWorkspaceReading(func(request shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		return shimwire.WorkspaceWorkResult{ID: request.ID, Error: "jj: the working copy is stale"}
	}))
	tester := g.spawn(workerSpec(t))
	recordClaims(t, g, tester)
	work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err == nil || !strings.Contains(err.Error(), "jj: the working copy is stale") || errors.Is(err, runtime.ErrNoWorkspaceReader) || work.HoldsWork() {
		t.Fatalf("the read = %+v, %v; want the launcher's failed read, not ErrNoWorkspaceReader", work, err)
	}

	launcherSessionOf(g, workerToken).Close()
	work, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") ||
		work.HoldsWork() || work.PodUID != tester.Sandbox.PodUID {
		t.Fatalf("the read with no launcher of the pod connected = %+v, %v; want an ordinary error that names pod %s",
			work, err, tester.Sandbox.PodUID)
	}
}

func TestAReadCannotUseAnotherPodsLauncher(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := g.spawn(workerSpec(t))
	pod := tester.Sandbox.PodUID
	recordClaims(t, g, tester)
	other := readingLauncher(t, g, rootToken, "uid-another-pod")

	_, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	var noReader *runtime.NoWorkspaceReaderError
	if !errors.As(err, &noReader) || noReader.PodUID != pod {
		t.Fatalf("the read = %v, want a NoWorkspaceReaderError of pod %s", err, pod)
	}
	if strings.Contains(err.Error(), string(rootToken)) || strings.Contains(err.Error(), "uid-another-pod") {
		t.Fatalf("the read = %v, which names the launcher of another pod", err)
	}

	launcherSessionOf(g, workerToken).Close()
	_, err = g.r.WorkspaceWork(g.ctx, testTree, workerToken, nil)
	if err == nil || errors.Is(err, runtime.ErrNoWorkspaceReader) || !strings.Contains(err.Error(), "cannot tell yet") {
		t.Fatalf("the read with no launcher of pod %s connected = %v, want an ordinary error", pod, err)
	}
	if reads := other.Load(); reads != 0 {
		t.Fatalf("the launcher of another pod was sent %d reads, want none", reads)
	}
}

func TestAReadThroughARoleSendsTheMergedHeadsItIsGiven(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: strings.Repeat("a", 40), SideHeads: true}))
	recordClaims(t, g, g.spawn(workerSpec(t)))
	heads := []string{strings.Repeat("b", 40)}
	if work, err := g.r.WorkspaceWork(g.ctx, testTree, workerToken, heads); err != nil || work.HoldsWork() {
		t.Fatalf("the read through the tester = %+v, %v; want its launcher's clean answer", work, err)
	}
	if reads := launcherReads(g, workerToken); len(reads) != 1 || !slices.Equal(reads[0].MergedHeads, heads) {
		t.Fatalf("the launcher was asked %+v, want one read that carries the merged heads %q", reads, heads)
	}
}
