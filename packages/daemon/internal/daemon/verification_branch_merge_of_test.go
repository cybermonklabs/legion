package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

// In an explicit plan, work implements on its own branch and next needs a task. A person approves a
// Verification whose check names the branch of work. Where deliver has merge_of work, work merges
// separately, so the architect is told nothing, whether next needs work or deliver. The same plan
// without deliver tells the architect once that work does not merge separately.
func TestAnApprovedCheckOnTheBranchOfWorkANamedMergeDeliversTellsTheArchitectNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merger bool
		needs  string
		told   int
	}{
		{name: "next needs work and deliver merges it", merger: true, needs: "work"},
		{name: "next needs work and no task merges it", needs: "work", told: 1},
		{name: "next needs deliver, which merges work", merger: true, needs: "deliver"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			told := deliveredBranchEntryNotices(t, tc.merger, tc.needs)
			if len(told) != tc.told {
				t.Fatalf("the architect was told %d branch notices, want %d: %+v", len(told), tc.told, told)
			}
			if tc.told != 0 {
				want := `A person approved Verification version 1 for LEGION-1. Check "check-work" names branch "` +
					taskbranch.Of("LEGION-1", "work", 0) + `". Task "work" uses that branch and does not merge separately.`
				if told[0].Reason != want {
					t.Fatalf("the architect was told %q, want %q", told[0].Reason, want)
				}
			}
		})
	}
}

func deliveredBranchEntryNotices(t *testing.T, merger bool, needs string) []record.Notice {
	t.Helper()
	const key, artifact = "LEGION-1", "verification"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	board := &sharedEventBoard{
		nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
			1001: issueEvent(key, 1, "artifact.approved", person, map[string]any{"artifact_id": artifact, "version": 1, "kind": "person"}),
		}},
		artifacts: []dispatch.Artifact{{ID: artifact, Role: dispatch.ArtifactRoleVerification}},
		blocks: []dispatch.DocumentBlock{{ID: "check-work", Type: record.CheckBlockType,
			Attributes: map[string]string{"branches": taskbranch.Of(key, "work", 0)}}},
	}
	tasks := []dispatch.WorkflowTask{
		{ID: "work", Role: "implementer"},
		{ID: "next", Role: "implementer", Needs: []string{needs}},
	}
	slots := []dispatch.WorkflowTaskSlot{
		{ID: "work", Key: "default/work", Role: "implementer"},
		{ID: "next", Key: "default/next", Role: "implementer"},
	}
	if merger {
		tasks = append(tasks, dispatch.WorkflowTask{ID: "deliver", Role: "merger", MergeOf: "work"})
		slots = append(slots, dispatch.WorkflowTaskSlot{ID: "deliver", Key: "default/deliver", Role: "merger"})
	}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	queue := nativeStopQueue(t, pool, records, board)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: 1,
		Plan:  &dispatch.WorkflowPlan{MergeMode: dispatch.ExplicitMerges, Tasks: tasks},
		Tasks: slots}
	queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: key, Revision: 1, Event: 1001, Kind: "artifact.approved"}); err != nil {
		t.Fatalf("reconcile the approval of the Verification: %v", err)
	}

	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, key, supervise.StateWorking)
	publisher := &holderPublisher{}
	clock := time.Now()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		trees: outboxTreeStore(t, pool), project: "legion", now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	for run := 0; run < 5 && outboxRowsOfKind(t, pool, key, record.OutboxKindNotice) > 0; run++ {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("deliver the notices of %s: %v", key, err)
		}
		clock = clock.Add(time.Hour)
	}
	if left := outboxRowsOfKind(t, pool, key, record.OutboxKindNotice); left != 0 {
		t.Fatalf("%d notices of %s are still queued, want each one delivered", left, key)
	}
	_, delivered := publisher.snapshot()
	var told []record.Notice
	for _, published := range delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == architectTopic(t, key) &&
			notice.Kind == record.VerificationBranchEntryNotice {
			told = append(told, notice)
		}
	}
	return told
}
