package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

// branchPodRuntime is the fake runtime whose issue pod records its maker's contract, the pod's
// uid by recorded's key (runtime.IssuePodTaskBranches), read against this daemon's contracts as
// the Sandbox runtime reads it (sandboxContracts, sandbox.Contracts.BelowTaskBranch): a pod
// recorded below the task-branch adoption entry, or recording none, has a shim that cannot adopt a
// task's branch. A pod recorded does not name, as the one a launch builds, was made by this
// daemon. It reads no image.
type branchPodRuntime struct {
	*fake.Runtime
	recorded map[string]sandbox.PodContract
}

func (r *branchPodRuntime) PodLacksTaskBranch(issue string) (string, bool) {
	pod, _ := r.IssuePod(issue)
	made, named := r.recorded[pod]
	if !named || !sandboxContracts().BelowTaskBranch(made) {
		return "", false
	}
	return pod, true
}

// A start of a step of a task on its own branch waits on its row, with no claim, no spawn and no
// adoption, while the issue's live pod records a maker below the task-branch adoption entry or
// none, and starts once that pod is replaced; where the pod records the entry, the same row starts
// the step at once.
func TestAStepOfASecondTaskWaitsForAPodOfAnEarlierImage(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPITaskBranchAdoption()
	for _, tc := range []struct {
		name  string
		made  sandbox.PodContract
		waits bool
	}{
		{"a pod recorded below the task-branch adoption entry", sandbox.PodContract{Recorded: strconv.Itoa(entry - 1), Present: true}, true},
		{"a pod that records no maker", sandbox.PodContract{}, true},
		{"a pod recorded at the task-branch adoption entry", sandbox.PodContract{Recorded: strconv.Itoa(entry), Present: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { startTaskBranchInPodMadeAt(t, tc.made, tc.waits) })
	}
}

func startTaskBranchInPodMadeAt(t *testing.T, made sandbox.PodContract, waits bool) {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := taskBranchIssue
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = outboxTreeStore(t, pool, issue.Key)
	rt.ScriptIssuePod(issue.Key, "pod-1")
	sup.deps.Runtime = &branchPodRuntime{Runtime: rt, recorded: map[string]sandbox.PodContract{"pod-1": made}}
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
	if waits {
		err := runner.execute(ctx, start)
		// The words the start row's last error begins with, as the wait of a role the pod lacks
		// writes them (TestAStartOfARoleThePodLacksWaitsAndMakesNoClaim), written out rather than
		// built from the constant that writes them.
		const begins = "the start waits for its issue's pod: "
		if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(err.Error(), begins) ||
			!strings.Contains(err.Error(), "pod-1") || !strings.Contains(err.Error(), branch) {
			t.Fatalf("start in a pod recorded at %+v = %v, want a wait that is runtime.ErrAwaitsPodUpdate, begins %q and names pod-1 and %s", made, err, begins, branch)
		}
		if _, found := sup.Machine(token); found {
			t.Error("the start created a claim before the pod was replaced")
		}
		if n := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) + len(rt.CallsOf("AdoptWorkingCopy")); n != 0 {
			t.Errorf("the runtime made %d spawns, resumes or adoptions before replacement, want none", n)
		}
		if err := rt.ReplaceIssuePod(ctx, issue.Key, "pod-1", func(context.Context) error { return nil }); err != nil {
			t.Fatalf("replace the pod: %v", err)
		}
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start in a pod whose shim adopts a task's branch: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start made no claim in a pod whose shim adopts a task's branch")
	}
	testwait.Eventually(t, "the task's delivery", func() bool {
		pending := machine.Claim().Pending
		return pending != nil && pending.Branch == branch
	})
}
