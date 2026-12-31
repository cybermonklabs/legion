package daemon

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A task launch reads the tree its issue is placed in once, near its start, and puts the task's queued worker
// in that tree before it starts it. Between the two the launch asks Dispatch to retire the task's ended launch,
// and a person can move the issue in that time. The launch then puts the worker in the tree it read only while
// the issue is still placed there: a worker put back in the tree the issue left would be started there, or, held
// there, ended by the next start for the issue as a worker left in another tree. With the issue still in the
// tree the launch read, the launch moves the worker there and starts it.
func TestATaskLaunchPutsItsWorkerInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, row := range []struct {
		name    string
		moveTo  string
		claimIn string
		spawned bool
	}{
		{name: "the issue stays in the tree the launch read", claimIn: root, spawned: true},
		{name: "the issue moves to a tree of its own while Dispatch retires its ended launch", moveTo: custodyTestIssue, claimIn: custodyTestIssue},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'A', 1)`, root); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $2, $2, 'LEGION', 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, custodyTestIssue, root); err != nil {
				t.Fatal(err)
			}
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Specs = custodyPlacementSpecs{}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			// The worker is queued in the child's own tree, where an earlier run of the child left it, and its
			// first launch of the task ended there.
			worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: worker, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued}); err != nil {
				t.Fatal(err)
			}
			first, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_generation = 1, ended_at = now() where binding_id = $1::uuid`,
				first.BindingID); err != nil {
				t.Fatal(err)
			}
			client := &staleRetreeClient{st: st, team: take.TeamRun, moveTo: row.moveTo}
			starts := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: starts}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "implementer"}, Current: true}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

			err = w.launchSelectedTask(ctx, snapshot, slot)
			retired, confirmed := client.calls()
			t.Logf("the launch answered %v; Dispatch retired launches %v and confirmed launches %v", err, retired, confirmed)
			if !slices.Equal(retired, []uint64{1}) {
				t.Fatalf("Dispatch retired launches %v, want the ended launch 1", retired)
			}
			m, found := r.sup.Machine(worker)
			if !found {
				t.Fatalf("no machine for the worker %s", worker)
			}
			var stored string
			if err := st.Pool().QueryRow(ctx, `select tree from claims where token = $1`, worker).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if m.Claim().Tree != row.claimIn || stored != row.claimIn {
				t.Fatalf("the worker %s is in tree %s, stored in tree %s, after the launch; want tree %s", worker, m.Claim().Tree, stored, row.claimIn)
			}
			spawns := r.rt.CallsOf("Spawn")
			switch {
			case row.spawned && (err != nil || len(spawns) != 1 || spawns[0].Spec.Tree != root):
				t.Fatalf("the launch answered %v and started %+v, want the worker started in tree %s", err, spawns, root)
			case !row.spawned && (err != nil || len(spawns) != 0):
				t.Fatalf("the launch answered %v and started %+v, want nothing started and the issue read again", err, spawns)
			}
		})
	}
}

// staleRetreeClient is Dispatch for one task of custodyTestIssue: it confirms each launch and retires each ended
// one, and at a retirement it moves the issue to moveTo when that is set.
type staleRetreeClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	dispatch.RunReports
	st        *store.Store
	team      string
	moveTo    string
	mu        sync.Mutex
	retired   []uint64
	confirmed []uint64
}

func (*staleRetreeClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *staleRetreeClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != c.team || binding.BindingID == "" || slices.Contains(c.retired, number) {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.confirmed = append(c.confirmed, number)
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *staleRetreeClient) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if issue != custodyTestIssue || attempt != custodyTestAttempt {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.retired = append(c.retired, number)
	if c.moveTo != "" {
		if _, err := c.st.Pool().Exec(ctx, `update issues set tree = $2, parent = nullif($2, key) where key = $1`, issue, c.moveTo); err != nil {
			return report.Retirement{}, err
		}
	}
	return report.Retirement{}, nil
}

func (c *staleRetreeClient) calls() (retired, confirmed []uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.retired), slices.Clone(c.confirmed)
}
