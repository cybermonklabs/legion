package workflow

// The hold of a relaunched worker for a merge-forward ask sent before a person's wait began
// (holdStartedWorker, askAtWaitEnd), driven end to end across the wait.

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A relaunch during a person's wait, of a worker held for an ask sent before the wait began, is
// held once at its ready and not again at the wait's end. On the default steps the implementer is
// asked in testing and the tester held; both rows are delivered, the ask to launch 1, which is
// still the implementer's. The question opens; the ready of the tester's launch 2 queues exactly
// one row, the tester's hold, and logs no held line: the ask reached its role, so its merge may be
// in progress in the shared workspace and the new launch must stop writing it. The question
// closes; the wait's end queues nothing: the tester's launch 2 holds the hold, and the
// implementer's launch 1 was told the ask. The rows are compared whole, so a hold or an ask of any
// role counts.
func TestARelaunchForASentAskIsHeldOnceAndNotAgainAtTheEnd(t *testing.T) {
	t.Parallel()
	why := record.ConflictRequiresCurrent
	pool := testerHeldWhileTheImplementerMerges(t)
	asksDelivered(t, pool, 1)
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1 and payload->>'step' = $2`,
		string(record.OutboxKindMergeForward), string(record.MergeForwardHold)); err != nil {
		t.Fatalf("deliver the tester's hold: %v", err)
	}
	seedLaunch(t, pool, 1)
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Unsent || asked.SentLaunch != 1 {
		t.Fatalf("the record's ask = %+v, want the implementer's ask sent to launch 1: this test proves nothing without it", asked)
	}
	waitsOnThePerson(t, pool)

	var logged bytes.Buffer
	applyRefusingNothing(t, pool, loggingEngine(3*time.Minute, &logged),
		intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Launch: 2})
	held := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, held) {
		t.Fatalf("the ready of the tester's launch 2 during the wait queued %+v, want the tester's one hold %+v", got, held)
	}
	if lines := heldLines(t, &logged); lines != 0 {
		t.Fatalf("log %s holds %d held sends at the ready, want none: the hold of a sent ask goes out", logged.String(), lines)
	}

	closesTheQuestion(t, pool, readsAfter(4*time.Minute))
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, held) {
		t.Fatalf("after the wait's end the merge-forward rows are %+v, want only the ready's hold %+v: no second hold, no ask", got, held)
	}
}
