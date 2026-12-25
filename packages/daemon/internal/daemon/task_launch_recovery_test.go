package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskLaunchBootAdoptsTheProcessWhoseLocatorWasNotRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newIssueRig(t)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r.sup.store, r.sup.deps.Store = st, st
	const issue, task = "LEGION-209", "test-build"
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Recover an existing worker', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(r.project, issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	const attempt = "209db86a-35ed-4f17-a283-25dc38cccd76"
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskConfirmation(ctx, launch, report.Placement{Workspace: "issue", PlaceKey: issue}, ""); err != nil {
		t.Fatal(err)
	}
	const boot = "original-task-process-boot"
	c := supervise.Claim{Token: token, Project: r.project, Tree: issue, TreeEpoch: lifecycle.Epoch, Issue: issue,
		Role: claim.RoleTester, State: supervise.StateLaunching, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		t.Fatal(err)
	}
	original, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Project: r.project, Tree: issue, Issue: issue, Role: c.Role,
		Generation: c.Generation, BootToken: boot})
	if err != nil {
		t.Fatal(err)
	}
	unfinished, err := r.sup.restore(ctx, []supervise.Claim{c})
	if err != nil || len(unfinished) != 1 {
		t.Fatalf("restore missing locator: %v, %v", unfinished, err)
	}
	s := &supervision{log: quietLogger(), supervisor: r.sup, runtime: r.rt}
	if refused := s.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("the boot could not recover the process: %v", refused)
	}
	recovered, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || recovered.Locator == nil || recovered.Locator.Incarnation != original.Incarnation || recovered.Generation != c.Generation {
		t.Fatalf("read recovered process = %+v, found %v, %v, want original incarnation %s and generation %d", recovered, found, err, original.Incarnation, c.Generation)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("runtime spawned %d processes, want only the original", len(calls))
	}
}
