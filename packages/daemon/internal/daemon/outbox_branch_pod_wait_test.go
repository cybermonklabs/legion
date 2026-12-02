package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type branchPodRuntime struct {
	*fake.Runtime
	old string
}

func (r *branchPodRuntime) TaskBranchPod(issue string) (string, bool) {
	pod, _ := r.IssuePod(issue)
	return pod, pod != "" && pod == r.old
}

func TestAStepOfASecondTaskWaitsForAPodOfAnEarlierImage(t *testing.T) {
	t.Parallel()
	t.Run("old image", func(t *testing.T) { startTaskBranchWithImage(t, true) })
	t.Run("configured image", func(t *testing.T) { startTaskBranchWithImage(t, false) })
}

func startTaskBranchWithImage(t *testing.T, older bool) {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := taskBranchIssue
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = outboxTreeStore(t, pool, issue.Key)
	rt.ScriptIssuePod(issue.Key, "pod-1")
	pod := &branchPodRuntime{Runtime: rt}
	if older {
		pod.old = "pod-1"
	}
	sup.deps.Runtime = pod
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(issue.Key)}, nil
		},
	}
	const branch = "legion/LEGION-208.b"
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Task: "Implement it.", Generation: issue.Generation, Phase: phase.Implementing, Branch: branch}, time.Now())
	start.ID = 41
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if older {
		err := runner.execute(ctx, start)
		if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitingPodRound) || !strings.HasPrefix(err.Error(), taskBranchPodWaitPrefix) || !strings.Contains(err.Error(), "pod-1") {
			t.Fatalf("start in old pod = %v, want a wait naming pod-1", err)
		}
		if _, found := sup.Machine(token); found {
			t.Error("the start created a claim before the pod was replaced")
		}
		if n := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) + len(rt.CallsOf("AdoptWorkingCopy")); n != 0 {
			t.Errorf("the runtime made %d spawns, resumes or adoptions before replacement, want none", n)
		}
		if err := rt.ReplaceIssuePod(ctx, issue.Key, "pod-1", func(context.Context) error { return nil }); err != nil {
			t.Fatalf("replace the old pod: %v", err)
		}
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start in configured image: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the waiting start made no claim after replacement")
	}
	testwait.Eventually(t, "the task's delivery", func() bool {
		pending := machine.Claim().Pending
		return pending != nil && pending.Branch == branch
	})
}
