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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A child's task worker comes back in the tree the child moves to while the task launches. The worker may
// be one that an earlier task of the child left ready, which the launch keeps, or a new one. When the child
// moved before the launch, the launch ends the kept worker in the tree the child left before it confirms
// anything, and its next pass starts the task's first launch in the child's tree. When the child moves while
// Dispatch confirms the launch, the launch starts nothing and gives the kept worker nothing in the tree the
// child left, and it charges no failed launch. The move ends a worker still there (outbox.stopElsewhere), and
// the next passes start the task in the child's tree: for the kept worker, after Dispatch retired its launch.
func TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task, moved = "test-provider/model", "acme/widgets", "same-worker", "next", "LEGION-210"
	for _, row := range []struct {
		name   string
		kept   bool
		before bool
		moveAt int
		launch uint64
	}{
		{name: "a kept worker, the child not moved", kept: true},
		{name: "a kept worker, the child moved before the launch", kept: true, before: true, launch: 1},
		{name: "a kept worker, the child moved during the confirmation", kept: true, moveAt: 1, launch: 2},
		{name: "a new worker, the child moved at the last confirmation", moveAt: 2, launch: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
				Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			conn := fake.NewConn()
			r.conns.Register(worker, conn)
			place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, Current: true,
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			if row.kept {
				prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
				if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
					t.Fatal(err)
				}
				r.sayReady(worker, m)
				if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: model}); err != nil {
					t.Fatal(err)
				}
				snapshot.Attempts = append(snapshot.Attempts, recordReadyTaskLaunch(t, st, m.Claim(), prior, &place))
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved); err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			next.TeamRun = take.TeamRun
			snapshot.Attempts = append([]dispatch.WorkflowAttempt{next}, snapshot.Attempts...)
			client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
			if row.before {
				if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
					t.Fatal(err)
				}
			}
			if row.moveAt > 0 {
				client.moveAt, client.moveTo = row.moveAt, moved
			}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}
			prompts, earlier := len(conn.Prompts()), movedTaskMark(r.rt)

			err = w.launchSelectedTask(ctx, snapshot, slot)
			testwait.Returns(t, "the first launch to settle", m.Wait)
			first := movedTaskStarts(r.rt, earlier)
			t.Logf("the first launch answered %v after %d confirmations, started workers in trees %v and gave the worker %d prompts",
				err, client.count(), movedTaskTrees(first), len(conn.Prompts())-prompts)
			if !row.before && row.moveAt == 0 {
				testwait.Returns(t, "the kept worker to take the task", m.Wait)
				if got := len(conn.Prompts()) - prompts; err != nil || got != 1 || len(first) != 0 || m.Claim().Tree != custodyTestIssue {
					t.Errorf("with the child in its own tree the launch answered %v, gave the kept worker %d prompts, started workers in trees %v and left it in tree %s, want <nil>, 1, none and %s",
						err, got, movedTaskTrees(first), m.Claim().Tree, custodyTestIssue)
				}
				return
			}
			if row.before && (len(first) != 0 || len(conn.Prompts()) != prompts || len(r.rt.CallsOf("Stop")) != 1) {
				t.Errorf("with the child moved before the launch the first launch started workers in trees %v, gave the kept worker %d prompts and stopped %d processes, want no start, no prompt and the kept worker stopped",
					movedTaskTrees(first), len(conn.Prompts())-prompts, len(r.rt.CallsOf("Stop")))
			}
			if row.kept && row.moveAt == 1 && len(conn.Prompts()) != prompts {
				t.Errorf("with the child moved during the confirmation the kept worker got %d prompts in the tree the child left, want none", len(conn.Prompts())-prompts)
			}
			if row.moveAt == 2 && (len(first) != 0 || m.Claim().Budgets.LaunchFailures != 0) {
				t.Errorf("with the child moved at the last confirmation the first launch started workers in trees %v and charged %d launch failures, want no start and no charge",
					movedTaskTrees(first), m.Claim().Budgets.LaunchFailures)
			}
			if len(first) > 0 {
				r.sayReady(worker, m)
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := ob.stopElsewhere(ctx, record.Issue{Key: custodyTestIssue, Tree: moved}); err != nil {
				t.Logf("the move's stop in the tree the child left: %v", err)
			}
			testwait.Returns(t, "the worker in the tree the child left to end", m.Wait)
			t.Logf("after the move the worker is %s in tree %s, its process ended %t", m.Claim().State, m.Claim().Tree, !m.Claim().ProcessEndedAt().IsZero())
			before := movedTaskMark(r.rt)
			for pass := 1; pass <= 4; pass++ {
				snapshot.Attempts[0].Launches = client.launches(agent, &place)
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				err := w.launchSelectedTask(ctx, snapshot, slot)
				saved, _, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
				starts := movedTaskStarts(r.rt, before)
				t.Logf("pass %d answered %v; workers started in trees %v, the claim is %s in tree %s; launch %d at process generation %d with session %q (%v); Dispatch launches %+v",
					pass, err, movedTaskTrees(starts), m.Claim().State, m.Claim().Tree, saved.Launch, saved.ProcessGeneration, saved.Session, readErr, client.launches(agent, nil))
				if len(starts) == 0 {
					continue
				}
				var stored string
				if err := st.Pool().QueryRow(ctx, `select tree from claims where token = $1`, worker).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if trees := movedTaskTrees(starts); slices.ContainsFunc(trees, func(tree string) bool { return tree != moved }) ||
					m.Claim().Tree != moved || stored != moved {
					t.Errorf("after the move workers started in trees %v and the claim is in tree %s, stored in tree %s, want each in the tree %s that the child moved to",
						trees, m.Claim().Tree, stored, moved)
				}
				if launches := client.launches(agent, nil); readErr != nil || saved.Launch != row.launch || uint64(len(launches)) != row.launch ||
					launches[0].Retired != (row.launch == 2) || launches[len(launches)-1].Retired {
					t.Errorf("the worker started for launch %d (%v) with Dispatch's launches %+v, want launch %d, with launch 1 retired only when launch 2 starts", saved.Launch, readErr, launches, row.launch)
				}
				if m.Claim().Budgets.LaunchFailures != 0 {
					t.Errorf("the claim has %d launch failures, want none", m.Claim().Budgets.LaunchFailures)
				}
				return
			}
			t.Errorf("four passes after the move ended the worker in the tree the child left started no worker for the task")
		})
	}
}

func movedTaskMark(rt *fake.Runtime) [2]int {
	return [2]int{len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))}
}

func movedTaskStarts(rt *fake.Runtime, after [2]int) []fake.Call {
	return slices.Concat(rt.CallsOf("Spawn")[after[0]:], rt.CallsOf("Resume")[after[1]:])
}

func movedTaskTrees(starts []fake.Call) []string {
	trees := make([]string, 0, len(starts))
	for _, start := range starts {
		trees = append(trees, start.Spec.Tree)
	}
	return trees
}

type movedTaskClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	dispatch.RunReports
	st            *store.Store
	team          string
	revision      int64
	moveAt        int
	moveTo        string
	mu            sync.Mutex
	confirmations int
	numbers       []uint64
	sessions      map[uint64]string
	retired       map[uint64]bool
}

func (*movedTaskClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *movedTaskClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, bound := c.sessions[number]
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number == 0 || c.retired[number] || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.revision || bound && binding.Session != "" && binding.Session != held {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	for _, earlier := range c.numbers {
		if earlier < number && !c.retired[earlier] {
			return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
		}
	}
	if !slices.Contains(c.numbers, number) {
		c.numbers = append(c.numbers, number)
	}
	if binding.Session != "" {
		c.sessions[number] = binding.Session
	}
	c.confirmations++
	if c.moveTo != "" && c.confirmations == c.moveAt {
		if _, err := c.st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, issue, c.moveTo); err != nil {
			return report.Confirmation{}, err
		}
	}
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *movedTaskClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if issue != custodyTestIssue || attempt != custodyTestAttempt || !slices.Contains(c.numbers, number) {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.retired[number] = true
	return report.Retirement{}, nil
}

func (c *movedTaskClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.confirmations
}

func (c *movedTaskClient) launches(agent string, place *report.Placement) []dispatch.WorkflowLaunch {
	c.mu.Lock()
	defer c.mu.Unlock()
	launches := make([]dispatch.WorkflowLaunch, 0, len(c.numbers))
	for _, number := range c.numbers {
		launches = append(launches, dispatch.WorkflowLaunch{Number: number, Session: c.sessions[number], Agent: agent, Placement: place,
			Retired: c.retired[number]})
	}
	return launches
}
