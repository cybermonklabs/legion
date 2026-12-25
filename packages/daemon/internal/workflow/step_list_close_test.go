package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheLastTaskToFinishAsksDispatchToCloseAndTheIssueLeavesOnDispatchsClose(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"x"}, state: record.TaskDone,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	taskMoves(t, f.pool, f.engine, f.issue.Key, "x", TriggerImplementationReady, "")

	asked := issueRecord(t, f.pool, f.issue.Key)
	if asked.Phase != phase.Done || asked.Status == record.DoneStatus || asked.DispatchStatus == record.DoneStatus || asked.LingerUntil != nil {
		t.Fatalf("%s after its last task finished = phase %s, status %s, Dispatch at %q, linger %v; want done, its status kept and no linger until Dispatch closes it",
			f.issue.Key, asked.Phase, asked.Status, asked.DispatchStatus, asked.LingerUntil)
	}
	if writes := statusWrites(t, f.pool, f.issue.Key); len(writes) != 1 || writes[0].Kind != record.CloseStatusRow || writes[0].Status != record.DoneStatus {
		t.Fatalf("%s's status rows after its last task finished = %+v, want the one close request", f.issue.Key, writes)
	}
	assertOutboxCount(t, f.pool, string(record.OutboxKindLingerClose), 0)

	dispatchClosed(t, f.pool, applyFacts(t, f.pool, f.engine), f.issue.Key)
	closed := issueRecord(t, f.pool, f.issue.Key)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LingerUntil == nil {
		t.Fatalf("%s after Dispatch's close = phase %s, status %s, linger %v; want done, status done and its tree lingering",
			f.issue.Key, closed.Phase, closed.Status, closed.LingerUntil)
	}
	assertOutboxCount(t, f.pool, string(record.OutboxKindLingerClose), 1)
}
