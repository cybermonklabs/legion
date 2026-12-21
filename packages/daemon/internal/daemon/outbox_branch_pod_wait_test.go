package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workingCopyPodRuntime is the fake runtime whose issue pod records its maker's contract, the pod's
// uid by recorded's key (runtime.IssuePodWorkingCopy), read against this daemon's contracts as the
// Sandbox runtime reads it (sandboxContracts, sandbox.Contracts.BelowWorkingCopy): a pod recorded
// below the working-copy-command entry, or recording none, has a `legion` that cannot run `legion
// working-copy`. A pod recorded does not name, as the one a launch builds, was made by this daemon.
// It reads no image.
type workingCopyPodRuntime struct {
	*fake.Runtime
	recorded map[string]sandbox.PodContract
}

func (r *workingCopyPodRuntime) PodLacksWorkingCopy(issue string) (string, bool) {
	pod, _ := r.IssuePod(issue)
	made, named := r.recorded[pod]
	if !named || !sandboxContracts().BelowWorkingCopy(made) {
		return "", false
	}
	return pod, true
}

// Every phase task's role runs `legion working-copy`, in a working copy of its session's own: each
// such start waits on its row, with no claim, no spawn and no resume, while the issue's live pod
// records a maker below the session-working-copies entry or none, and starts once that pod is
// replaced; where the pod records the entry, the same row starts at once. Three such starts: a
// step on the issue's own branch, a step of a task on its own branch, and a next change's task
// that names a start at the issue's branch. A start of no phase carries no `legion working-copy`
// line (supervise's workingCopyLine), so it starts at once in any pod.
func TestAStartThatRunsTheWorkingCopyCommandWaitsForAPodBelowItsEntry(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPISessionWorkingCopies()
	for _, start := range []struct {
		name    string
		branch  string
		startAt *record.StartAt
		phase   phase.Phase
	}{
		{name: "a step on the issue's own branch", phase: phase.Implementing},
		{name: "a step of a task on its own branch", branch: "legion/LEGION-208.b", phase: phase.Implementing},
		{name: "a next change's task that names a start at the issue's branch", phase: phase.Implementing,
			startAt: &record.StartAt{Bookmark: claim.IssueBranch(taskBranchIssue.Key), Base: "main", MergedHead: strings.Repeat("d", 40)}},
		{name: "a start of no phase"},
	} {
		for _, tc := range []struct {
			name  string
			made  sandbox.PodContract
			waits bool
		}{
			{"a pod recorded below the session-working-copies entry", sandbox.PodContract{Recorded: strconv.Itoa(entry - 1), Present: true}, true},
			{"a pod that records no maker", sandbox.PodContract{}, true},
			{"a pod recorded at the session-working-copies entry", sandbox.PodContract{Recorded: strconv.Itoa(entry), Present: true}, false},
		} {
			t.Run(start.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				startInPodMadeAt(t, tc.made, tc.waits && start.phase != "", start.branch, start.startAt, start.phase)
			})
		}
	}
}

// startInPodMadeAt runs the implementer's start of startPhase ("" for none), on branch ("" for
// the issue's own) and naming startAt (nil for none), in a pod made at made, replacing the pod
// first when waits is true, and checks that the started claim holds the task with its branch and
// its start at the branch.
func startInPodMadeAt(t *testing.T, made sandbox.PodContract, waits bool, branch string, startAt *record.StartAt, startPhase phase.Phase) {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := taskBranchIssue
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = outboxTreeStore(t, pool, issue.Key)
	rt.ScriptIssuePod(issue.Key, "pod-1")
	sup.deps.Runtime = &workingCopyPodRuntime{Runtime: rt, recorded: map[string]sandbox.PodContract{"pod-1": made}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(issue.Key)}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Task: "Implement it.", Generation: issue.Generation, Phase: startPhase, Branch: branch, StartAt: startAt}, time.Now())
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
			t.Fatalf("start in a pod recorded at %+v = %v, want a wait that is runtime.ErrAwaitsPodUpdate, begins %q and names pod-1 and %q", made, err, begins, branch)
		}
		if _, found := sup.Machine(token); found {
			t.Error("the start created a claim before the pod was replaced")
		}
		if n := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); n != 0 {
			t.Errorf("the runtime made %d spawns or resumes before replacement, want none", n)
		}
		if err := rt.ReplaceIssuePod(ctx, issue.Key, "pod-1", func(context.Context) error { return nil }); err != nil {
			t.Fatalf("replace the pod: %v", err)
		}
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start in a pod whose `legion` runs `legion working-copy`: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start made no claim in a pod whose `legion` runs `legion working-copy`")
	}
	want := supervise.StartAt{}
	if startAt != nil {
		want = supervise.StartAt{StartAt: runtime.StartAt{Bookmark: startAt.Bookmark, Base: startAt.Base, MergedHead: startAt.MergedHead}}
	}
	testwait.Eventually(t, "the claim to hold the task with its branch and its start at the branch", func() bool {
		pending := machine.Claim().Pending
		return pending != nil && pending.Branch == branch && pending.StartAt == want
	})
}
