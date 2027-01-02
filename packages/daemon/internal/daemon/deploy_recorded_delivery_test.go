package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The issue worker hands a deploy.recorded notification to the workflow before its read of the issue,
// as it does a merge's, and the architect that owns the issue gets one notice of the deploy however
// often the notification comes. The worker queues nothing else: a deploy starts no agent.
func TestTheIssueWorkerTellsTheArchitectOfARecordedDeployOnce(t *testing.T) {
	t.Parallel()
	const root, child, revision, eventID = "LEGION-1", "LEGION-2", 9, 50
	rootKey := root
	deployedAt := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	deploy := lateFailEvent{ID: eventID, IssueKey: child, Seq: revision, Type: intake.DeployRecordedEventType, Notify: true, CreatedAt: deployedAt,
		Actor:   dispatch.Actor{Kind: "system", ID: "deploy-fan-out"},
		Payload: map[string]any{"repo": "acme/widgets", "program": "widgets-api", "commit": lateFailHead, "deployed_at": deployedAt, "source": "route"}}
	rig := newLateFailRig(t, []record.Issue{
		{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root,
			Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1},
		{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root, Parent: &rootKey,
			Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: revision - 1},
	}, []dispatch.WorkflowSnapshot{
		{Issue: child, Project: lateFailProject, Revision: revision, Status: "in_progress", Open: true, Labeled: true,
			Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "child-task"}},
	}, []lateFailEvent{deploy})
	work := rig.queue.work
	work.taskIssues = rig.queue

	before := rig.lastRow()
	hint := intake.IssueHint{Issue: child, Revision: revision, Event: eventID, Kind: intake.DeployRecordedEventType}
	for delivery := range 2 {
		done := make(chan error, 1)
		if !work.offerIssueWithVerification(t.Context(), hint, nil, func(err error) { done <- err }) {
			t.Fatalf("the issue worker refused delivery %d of the deploy notification", delivery+1)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("delivery %d of the deploy notification: %v", delivery+1, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("delivery %d of the deploy notification did not settle", delivery+1)
		}
	}
	written := rig.rowsAfter(before)
	if len(written) != 1 || written[0].Kind != record.OutboxKindNotice || written[0].Issue != child {
		t.Fatalf("two deliveries of the deploy notification wrote the outbox rows %+v, want one notice row of %s alone", written, child)
	}
	payload, err := record.DecodeOutboxPayload(written[0])
	notice, ok := payload.(record.Notice)
	if err != nil || !ok || notice.Kind != record.DeployRecordedNotice || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "widgets-api") || !strings.Contains(notice.Reason, lateFailHead) || !strings.Contains(notice.Reason, "2027-01-02T10:00:00Z") {
		t.Fatalf("the notice row of %s reads %#v (%v), want a %s notice to the architect that names the program, commit and time", child, payload, err, record.DeployRecordedNotice)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, root, supervise.StateWorking)
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: rig.pool, dispatch: rig.client, dispatchProject: lateFailProject, records: rig.records,
		notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		coreNow: time.Now, now: time.Now}
	if err := runner.execute(t.Context(), rig.lease(written[0].ID)); err != nil {
		t.Fatalf("deliver the deploy notice of %s: %v", child, err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, root) {
		t.Fatalf("the deploy notice of %s was published as %+v, want one publish to the architect of %s, which owns it", child, delivered, root)
	}
}
