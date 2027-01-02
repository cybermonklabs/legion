package actors

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A role launcher whose hello does not say it can look a session up by its id is sent no resume of
// an Oh My Pi session by its id, as a pod's is not (sandbox relaunch): the resume is refused with
// ErrSessionLookupUnavailable and starts nothing. The control is the same resume to a launcher that
// can, which starts.
func TestAnActorsRoleLauncherThatCannotLookASessionUpIsSentNoResume(t *testing.T) {
	t.Parallel()
	for _, lookup := range []bool{false, true} {
		g := newRig(t)
		g.mu.Lock()
		g.roleLacks.sessionLookup = !lookup
		g.mu.Unlock()
		first, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
		if err != nil {
			t.Fatal(err)
		}
		resumed := g.spec(testIssue, claim.RoleTester, 2)
		resumed.ResumeSession = "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10"
		_, err = g.r.Resume(g.ctx, &first, resumed)
		_, started := g.launcherStart(resumed.Claim, 2)
		if lookup {
			if err != nil || !started {
				t.Fatalf("control: the resume to a launcher that looks sessions up = %v, started %t; want it started", err, started)
			}
			continue
		}
		if !errors.Is(err, runtime.ErrSessionLookupUnavailable) || !errors.Is(err, runtime.ErrNoProcessStarted) {
			t.Fatalf("the resume = %v, want ErrSessionLookupUnavailable with no process started", err)
		}
		if started {
			t.Fatal("the launcher that cannot look a session up was sent the resume")
		}
	}
}

// A role launcher whose hello does not say it opens a task's own worktree is sent no start in one:
// the start is refused as the task's checkout being unavailable, naming its revision.
func TestAnActorsRoleLauncherThatCannotOpenATaskWorktreeIsSentNoStart(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.mu.Lock()
	g.roleLacks.taskWorktrees = true
	g.mu.Unlock()
	spec := g.spec(testIssue, claim.RoleImplementer, 1)
	spec.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(testIssue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
	_, err := g.r.Spawn(g.ctx, spec)
	var unavailable *workspace.TaskCheckoutUnavailable
	if !errors.As(err, &unavailable) || unavailable.Revision != spec.TaskWorktree.Revision {
		t.Fatalf("the start in a task worktree = %v, want TaskCheckoutUnavailable of its revision", err)
	}
	if _, started := g.launcherStart(spec.Claim, 1); started {
		t.Fatal("the launcher that cannot open a task worktree was sent the start")
	}
}

// A start whose agent program the role launcher does not run is refused before it is sent, and
// waits (supervise.ErrLaunchWaits) rather than fails; PodLacksProgram then names the actor, so the
// daemon's next start takes the launch without the program. An issue with no actor lacks nothing.
func TestAnActorsRoleLauncherWithoutTheAgentProgramWaitsAndIsNamed(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleTester, 1)
	spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
	_, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, supervise.ErrLaunchWaits) || !errors.Is(err, runtime.ErrProgramMissing) || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("the start of a program the launcher does not run = %v, want ErrLaunchWaits and ErrProgramMissing with no process started", err)
	}
	if _, started := g.launcherStart(spec.Claim, 1); started {
		t.Fatal("the launcher was sent the start of a program it does not run")
	}
	owner := g.owner(testIssue)
	if actor, lacks := g.r.PodLacksProgram(spec.Claim, shimwire.AgentProgramClaudeCode); !lacks || actor != owner.Name {
		t.Fatalf("PodLacksProgram = %q, %t; want the actor %s", actor, lacks, owner.Name)
	}
	other := g.spec(otherIssue, claim.RoleTester, 1)
	if actor, lacks := g.r.PodLacksProgram(other.Claim, shimwire.AgentProgramClaudeCode); lacks {
		t.Fatalf("PodLacksProgram of an issue with no actor names %q", actor)
	}
}
