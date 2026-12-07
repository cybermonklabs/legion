package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTheStartExecutorGivesTheDeliveryItsRowsOrigin(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	runner, issue := taskOutbox(t, rig.sup, phase.Testing, "testing")
	token, machine := rig.ready(claim.RoleTester, fake.NewConn())
	req := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Phase: phase.Testing,
		Generation: issue.Generation, Task: "Test the head.", Origin: supervise.OriginSilence}
	row := mustOutboxRow(t, issue.Key, req, time.Now())
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	machine.Wait()
	if delivery := machine.Claim().Pending; delivery == nil || delivery.Task != req.Task || delivery.Origin != row.Origin {
		t.Fatalf("claim %s holds %+v, want %q with origin %q", token, delivery, req.Task, row.Origin)
	}
}

func taskOutbox(t *testing.T, sup *supervisor, at phase.Phase, status string) (*outbox, record.Issue) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := record.Issue{Key: "LEGION-209", Tree: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Phase: at, Generation: 1, Status: status, Rank: "U"}
	root := issue
	root.Key, root.Phase, root.Status = issue.Tree, phase.Admitted, "in_progress"
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, issue.Project, issue.Tree)
	holdSlot(t, pool, issue.Key)
	return &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), now: time.Now, log: quietLogger(),
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-209"}, nil
		}}, issue
}

func TestACancelledReleaseKeepsTheWakeOriginOffThePayload(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := t.Context()
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	holdTeardownBack(t, rig)
	rig.drain(t)
	if !rig.machine.Claim().Released() || !rig.marked(t) {
		t.Fatal("the running release did not record that it stopped the implementer")
	}
	if taken, err := rig.st.TakePodWake(ctx, "legion", rig.issue.Key, rig.token, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), 0); err != nil || !taken {
		t.Fatalf("take the settlement's wake = %t, %v", taken, err)
	}
	wake := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleImplementer,
		Generation: 1, Task: workflow.WakeTask(pods.WakeChecks, "head1 failed build", workflow.StoppedByRelease),
		WakeKind: pods.WakeChecks, WakeDetail: "head1 failed build", Origin: supervise.OriginWake}, time.Now())
	enqueueOutbox(t, rig.pool, rig.issues, wake)
	if _, err := rig.pool.Exec(ctx, `update issues set generation = 2 where key = $1`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	rig.runRow(t, "issue_release", "")
	var origin, task string
	var inPayload bool
	if err := rig.pool.QueryRow(ctx, `select origin, payload->>'task', payload ? 'origin' from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'generation' = '2'`, rig.issue.Key).
		Scan(&origin, &task, &inPayload); err != nil {
		t.Fatal(err)
	}
	if origin != supervise.OriginWake || task == "" || inPayload {
		t.Fatalf("cancel's start has origin %q, task %q and payload has origin %t; want a task with the wake origin only on the row", origin, task, inPayload)
	}
}
