package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestAnArchitectsExitLeavesWorkOpenOnlyWhileSomethingWouldStartItAgain(t *testing.T) {
	t.Parallel()
	plan := &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{
		{ID: "accept", Role: string(claim.RoleArchitect)},
		{ID: "merge", Role: string(claim.RoleMerger), Needs: []string{"accept"}},
		{ID: "test", Role: string(claim.RoleTester)},
	}}
	slot := func(id, role string) dispatch.WorkflowTaskSlot {
		return dispatch.WorkflowTaskSlot{ID: id, Key: id, Role: role}
	}
	closed := time.Now()
	for _, tc := range []struct {
		name     string
		edit     func(*dispatch.WorkflowSnapshot)
		children []record.DispatchIssueRow
		open     bool
	}{
		{name: "nothing", edit: func(*dispatch.WorkflowSnapshot) {}},
		{name: "a closed issue", edit: func(s *dispatch.WorkflowSnapshot) { s.Open = false }, open: true},
		{name: "a parked issue", edit: func(s *dispatch.WorkflowSnapshot) { s.Status = dispatch.ParkedStatuses[0] }, open: true},
		{name: "an issue moved to triage", edit: func(s *dispatch.WorkflowSnapshot) { s.Status = "triage" }, open: true},
		{name: "a running task of another role", edit: func(s *dispatch.WorkflowSnapshot) {
			running := slot("test", string(claim.RoleTester))
			running.Attempt = "attempt-1"
			s.Tasks = []dispatch.WorkflowTaskSlot{running}
		}, open: true},
		{name: "a task held for an approval never asked", edit: func(s *dispatch.WorkflowSnapshot) {
			s.Tasks = []dispatch.WorkflowTaskSlot{slot("test", string(claim.RoleTester))}
		}},
		{name: "a merge waiting on the architect's own acceptance", edit: func(s *dispatch.WorkflowSnapshot) {
			s.Tasks = []dispatch.WorkflowTaskSlot{slot("accept", string(claim.RoleArchitect)), slot("merge", string(claim.RoleMerger))}
		}},
		{name: "an architect's task ready for a new take", edit: func(s *dispatch.WorkflowSnapshot) {
			accept := slot("accept", string(claim.RoleArchitect))
			accept.Ready = true
			s.Tasks = []dispatch.WorkflowTaskSlot{accept}
		}, open: true},
		{name: "an architect's reported task still launch-ready", edit: func(s *dispatch.WorkflowSnapshot) {
			accept := slot("accept", string(claim.RoleArchitect))
			accept.Attempt, accept.LaunchReady = "attempt-1", true
			s.Tasks = []dispatch.WorkflowTaskSlot{accept}
			s.Attempts = []dispatch.WorkflowAttempt{{ID: "attempt-1", Report: &report.Receipt{}}}
		}},
		{name: "a closed task", edit: func(s *dispatch.WorkflowSnapshot) {
			done := slot("test", string(claim.RoleTester))
			done.ClosedAt, done.Ready = &closed, true
			s.Tasks = []dispatch.WorkflowTaskSlot{done}
		}},
		{name: "an open child", edit: func(s *dispatch.WorkflowSnapshot) {
			s.Children = []dispatch.WorkflowChild{{WorkflowIssueState: dispatch.WorkflowIssueState{Issue: "LEGION-2", Status: "in_progress", Open: true}}}
		}, open: true},
		{name: "a child only the local mirror knows", edit: func(*dispatch.WorkflowSnapshot) {},
			children: []record.DispatchIssueRow{{Key: "LEGION-2", Status: "in_progress", Parent: "LEGION-1"}}, open: true},
		{name: "a parked child", edit: func(*dispatch.WorkflowSnapshot) {},
			children: []record.DispatchIssueRow{{Key: "LEGION-2", Status: "backlog", Parent: "LEGION-1"}}},
		{name: "an open ask", edit: func(s *dispatch.WorkflowSnapshot) {
			s.People = &dispatch.WorkflowPeople{Asks: []dispatch.WorkflowAsk{{ID: "ask", State: "open"}}}
		}, open: true},
		{name: "a current wait of the architect's", edit: func(s *dispatch.WorkflowSnapshot) {
			s.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: "wait", Current: true}}}
		}, open: true},
		{name: "a current wait of a worker's task alone", edit: func(s *dispatch.WorkflowSnapshot) {
			task := "test"
			s.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: "wait", Current: true, TaskKey: &task}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-1", Open: true, Labeled: true, Status: "in_progress", Plan: plan}
			tc.edit(&snapshot)
			if got := exitLeavesOpen(snapshot, tc.children); got != tc.open {
				t.Fatalf("the exit leaves work open = %v, want %v", got, tc.open)
			}
		})
	}
}

func TestANoticeQueuedBeforeAnArchitectsExitReachesItsSuccessorUnderItsFirstDate(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateLaunching)
	queued := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-3",
		record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, queued))
	if _, err := pool.Exec(context.Background(), `update outbox set created_at = $2 where id = $1`, row.ID, queued); err != nil {
		t.Fatal(err)
	}
	row.CreatedAt = rowCreatedAt(t, pool, row.ID)
	if !row.CreatedAt.Equal(queued) {
		t.Fatalf("the row was queued at %s, want %s: this proves nothing", row.CreatedAt, queued)
	}
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute notice: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-2") || delivered[0].key != record.OutboxPublishKey(row.ID, queued) {
		t.Fatalf("delivered %+v, want the notice once to the relaunched architect of LEGION-2 under its row and the time it was queued, %s", delivered, queued)
	}
}
