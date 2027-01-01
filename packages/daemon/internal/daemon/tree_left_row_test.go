package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTreeLeftRowAMovedChildsWorkerThatDiesStartsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		reopened bool
	}{
		{name: "a the old tree stayed open"},
		{name: "b the old tree was cleaned and opened again before the move", reopened: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const model, repo, agent, task, moved = "test-provider/model", "acme/widgets", "same-worker", "next", "LEGION-210"
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
			r.sup.deps.SessionLost = func(supervise.Claim, supervise.SessionLoss, string) {}
			open := func(tree string) {
				t.Helper()
				if _, err := st.OpenTreeLifecycle(ctx, r.project, tree, treelifecycle.AuthorityWorkflow); err != nil {
					t.Fatal(err)
				}
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			open(custodyTestIssue)
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
				Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			r.conns.Register(worker, fake.NewConn())
			place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
			if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
				t.Fatal(err)
			}
			r.sayReady(worker, m)
			previous := recordReadyTaskLaunch(t, st, m.Claim(), prior, &place)
			if err := m.Handle(ctx, supervise.RequestEnd{Claim: worker, Reason: "the earlier task is over"}); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the earlier worker to end", m.Wait)
			if c := m.Claim(); !c.RunsNothing() {
				t.Fatalf("the earlier worker is %s after its end, want it to run nothing", c.State)
			}

			marked := func() string {
				t.Helper()
				var mark string
				if err := st.Pool().QueryRow(ctx, `select coalesce(to_jsonb(c)->>'tree_left', 'no column') || ', tree ' || tree || ', epoch ' || tree_epoch
					from claims c where token = $1`, worker).Scan(&mark); err != nil {
					t.Fatal(err)
				}
				return mark
			}
			if row.reopened {
				exec(`update tree_lifecycles set cleanup_started = true, cleanup_confirmed_at = now() where tree = $1`, custodyTestIssue)
				open(custodyTestIssue)
			}
			t.Logf("before the move the claim's stored tree_left is %s", marked())
			exec(`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved)
			open(moved)
			exec(`update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved)

			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			client := &treeLeftRowClient{team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
			ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}
			next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}

			count := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
			passes := func(when string, n int) int {
				t.Helper()
				before := count()
				for pass := 1; pass <= n && count() == before; pass++ {
					snapshot.Attempts[0].Launches = client.launches(agent, &place)
					err := w.launchSelectedTask(ctx, snapshot, slot)
					testwait.Returns(t, "the worker to settle", m.Wait)
					t.Logf("%s, pass %d answered %v; the claim is %s in tree %s, %d starts", when, pass, err, m.Claim().State, m.Claim().Tree, count()-before)
				}
				return count() - before
			}
			check := func(when string) error {
				err := st.CheckLaunch(ctx, m.Claim())
				t.Logf("%s, the stored tree_left is %s, and CheckLaunch answers %v", when, marked(), err)
				return err
			}

			if got := passes("the task's first start", 4); got != 1 || m.Claim().Tree != moved {
				t.Fatalf("the moved child's task started %d workers and its claim is in tree %s, want one in tree %s", got, m.Claim().Tree, moved)
			}
			r.sayReady(worker, m)
			if err := check("after the first start"); err != nil {
				t.Errorf("a launch of the worker that runs in tree %s is refused: %v", moved, err)
			}
			if got := passes("while the worker lives", 2); got != 0 {
				t.Fatalf("control: with its worker alive the task started %d workers, want none", got)
			}

			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := m.Handle(ctx, supervise.StreamClosed{Claim: worker}); err != nil {
				t.Errorf("the death of the worker answered %v", err)
			}
			testwait.Returns(t, "the dead worker to settle", m.Wait)
			c := m.Claim()
			t.Logf("after its death the claim is %s in tree %s, its process ended %t, %d deaths charged", c.State, c.Tree, !c.ProcessEndedAt().IsZero(), c.Budgets.Deaths)
			if c.ProcessEndedAt().IsZero() {
				t.Fatal("control: the worker did not die")
			}
			if got := passes("after the death", 6); got != 1 || m.Claim().Tree != moved {
				t.Errorf("after its worker died the task started %d workers and its claim is in tree %s, want one in tree %s", got, m.Claim().Tree, moved)
			}
			if err := check("after the second start"); err != nil {
				t.Errorf("a launch of the worker that runs again in tree %s is refused: %v", moved, err)
			}
			exec(`update tree_lifecycles set cleanup_started = true where tree = $1`, moved)
			if err := check("with the cleanup of the new tree begun"); err == nil {
				t.Error("control: a launch in a tree whose cleanup has begun is not refused")
			}
		})
	}
}

type treeLeftRowClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	dispatch.RunReports
	team     string
	revision int64
	numbers  []uint64
	sessions map[uint64]string
	retired  map[uint64]bool
}

func (*treeLeftRowClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *treeLeftRowClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	held, bound := c.sessions[number]
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number == 0 || c.retired[number] || binding.TeamRun != c.team ||
		binding.ReadinessRevision != c.revision || bound && binding.Session != "" && binding.Session != held {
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
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *treeLeftRowClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || !slices.Contains(c.numbers, number) {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.retired[number] = true
	return report.Retirement{}, nil
}

func (c *treeLeftRowClient) launches(agent string, place *report.Placement) []dispatch.WorkflowLaunch {
	launches := make([]dispatch.WorkflowLaunch, 0, len(c.numbers))
	for _, number := range c.numbers {
		launches = append(launches, dispatch.WorkflowLaunch{Number: number, Session: c.sessions[number], Agent: agent, Placement: place,
			Retired: c.retired[number]})
	}
	return launches
}
