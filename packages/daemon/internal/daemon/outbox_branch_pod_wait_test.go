package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// earlierImagePodRuntime is the fake runtime whose issue pod, pod-1, a daemon below the
// task-branch-adoption entry (api.DaemonAPITaskBranchAdoption) made, so its shim adopts no task's
// branch (PodLacksTaskBranch). It has every role and every slot.
type earlierImagePodRuntime struct {
	*fake.Runtime
}

// PodLacksTaskBranch says that the issue's live pod, pod-1, was made below the
// task-branch-adoption entry.
func (r *earlierImagePodRuntime) PodLacksTaskBranch(issue string) (string, bool) {
	pod, _ := r.IssuePod(issue)
	return pod, pod != ""
}

// A start of a step of a task on its own branch starts at once in a pod a daemon below the
// task-branch-adoption entry made: the daemon changes no working copy for the task, so the pod
// lacks nothing the start needs. The start makes its claim on its first try, and the task is sent
// once the claim is ready, on its branch, to the agent, whose task offers `legion working-copy`
// for the copy.
func TestAStepOfATaskOnItsOwnBranchStartsInAPodOfAnEarlierImage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := taskBranchIssue
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = outboxTreeStore(t, pool, issue.Key)
	rt.ScriptIssuePod(issue.Key, "pod-1")
	sup.deps.Runtime = &earlierImagePodRuntime{Runtime: rt}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(issue.Key)}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	const branch = "legion/LEGION-208.b"
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Task: "Implement it.", Generation: issue.Generation, Phase: phase.Implementing, Branch: branch}, time.Now())
	start.ID = 41
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the start of a step on %s in pod-1, which a daemon below the task-branch-adoption entry made, = %v; want it to start at once", branch, err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start made no claim in pod-1")
	}
	testwait.Eventually(t, "the task's delivery", func() bool {
		pending := machine.Claim().Pending
		return pending != nil && pending.Branch == branch
	})
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	delivery := machine.Claim().Pending.ID
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	launch := machine.Claim().Generation
	handleAll(t, machine,
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-implementer",
			SessionFile: "/sessions/implementer.jsonl", PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-implementer"})
	testwait.Eventually(t, "the task published to the agent", func() bool {
		return len(tasksOf(sup).to(token)) != 0
	})
	if sent := tasksOf(sup).to(token); len(sent) != 1 || sent[0].DeliveryID != delivery {
		t.Fatalf("the agent was sent %+v, want the one task %s on %s", sent, delivery, branch)
	}
}
