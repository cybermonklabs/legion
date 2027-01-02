package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

type countedProcessFinder struct {
	*fake.Runtime
	finds atomic.Int32
}

func (r *countedProcessFinder) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.finds.Add(1)
	return r.Runtime.FindTaskProcess(ctx, token, generation)
}

func TestAProjectReleaseSettlesTheTaskStartItCutAndEndsThatStartByItsAttempt(t *testing.T) {
	t.Parallel()
	f := newProjectReleaseCustodyFixture(t, false, false)
	ctx := t.Context()
	finder := &countedProcessFinder{Runtime: f.rig.rt}
	f.launch.SandboxWorktree = claim.TaskBranch(custodyTestIssue, "assigned")
	var mu sync.Mutex
	var ends []supervise.RequestEnd
	f.rig.sup.deps.Runtime = finder
	f.rig.sup.deps.BeforeStartCut = func(_ context.Context, request supervise.RequestEnd) {
		mu.Lock()
		defer mu.Unlock()
		ends = append(ends, request)
	}
	if _, err := f.store.OpenTreeLifecycle(ctx, f.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: f.launch.Claim, Project: f.rig.project, Tree: custodyTestIssue,
		Issue: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued}
	if _, err := f.store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, f.rig.sup, ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	f.rig.rt.OnSpawn = func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		return runtime.NoProcessStarted(fmt.Errorf("wait for its role launcher: %w", ctx.Err()))
	}
	started := make(chan error, 1)
	go func() {
		started <- m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, func(ctx context.Context, generation uint64, _ string) error {
			return f.store.BindTaskProcess(ctx, f.launch, generation)
		})
	}()
	testwait.Receive(t, "the task start to reach the runtime", entered)
	bound, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || bound.ProcessGeneration != 1 || bound.ProcessLocator != nil || bound.SandboxWorktree != f.launch.SandboxWorktree {
		t.Fatalf("the start in flight left its launch at %+v, %v, want it bound to generation 1 with no locator", bound, err)
	}

	f.start()
	f.result()

	if err := testwait.Receive(t, "the start the release cut", started); !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("the start the release cut returned %v, want it cut before any process", err)
	}
	if n := finder.finds.Load(); n != 0 {
		t.Errorf("the release asked the runtime %d times for a process of %s, want none: its own cut proved the launch made no process", n, c.Token)
	}
	mu.Lock()
	sent := slices.Clone(ends)
	mu.Unlock()
	released := slices.DeleteFunc(sent, func(request supervise.RequestEnd) bool { return !request.ProjectRelease })
	if len(released) == 0 || slices.ContainsFunc(released, func(request supervise.RequestEnd) bool { return request.StartAttempt == "" }) {
		t.Errorf("the project release's ends of %s = %+v, want each to name the start attempt the release cut", c.Token, released)
	}
	saved, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || !f.opened.Load() || saved.EndedAt == nil || saved.ProcessGeneration != 0 ||
		saved.BindingID != f.launch.BindingID || saved.SandboxWorktree != f.launch.SandboxWorktree {
		t.Fatalf("the cut launch reads %+v, %v, task opened %t; want its binding and worktree kept, its process generation cleared and its end recorded before the task opened",
			saved, err, f.opened.Load())
	}
	after, found, err := f.store.ReadClaim(ctx, c.Token)
	if err != nil || !found || after.Generation != 1 || after.State != supervise.StateQueued || !after.ProjectReleased() {
		t.Fatalf("the claim reads %+v, found %t, %v; want it queued at generation 1 with the project release's stop", after, found, err)
	}
}
