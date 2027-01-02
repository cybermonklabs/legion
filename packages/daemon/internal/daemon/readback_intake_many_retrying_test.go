package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readbackRetryingFlood = 1000

func TestReadbackAThousandRetryingNoticesLeaveRoomForLaterWork(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	forgedKey, later := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(forgedKey, phase.Implementing))
	r.board.feed(forgedKey, 1)
	artifact := "spec-" + later
	r.gatedRoot(later, artifact, 1)
	genuine := r.approval(later, artifact, 1, 2, busPerson)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, later)
	r.board.holdDocument(artifact)
	forged := make([]busEvent, 0, readbackRetryingFlood)
	var firstForged, lastForged uint64
	for i := range readbackRetryingFlood {
		notice := r.issueUpdated(forgedKey, "in_progress", int64(50+i))
		forged = append(forged, notice)
		lastForged = r.publish(notice)
		if i == 0 {
			firstForged = lastForged
		}
	}
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "JetStream to hand out every forged notice", func() bool {
		info := readbackConsumer(t, r)
		return info.Delivered.Stream >= lastForged && info.NumAckPending >= readbackRetryingFlood
	})
	flooded := readbackConsumer(t, r)
	if flooded.Config.MaxAckPending != -1 {
		t.Errorf("the Dispatch consumer allows %d unacknowledged notices, want no limit (-1): retrying notices must never stop delivery", flooded.Config.MaxAckPending)
	}
	r.store(genuine)
	r.board.feed(later, genuine.Seq)
	genuineStream := r.publish(genuine)
	if !testwait.Holds(2*taskCutoverObservation, testwait.Poll, func() bool { return record.GateOpen(r.gate(later)) }) {
		info := readbackConsumer(t, r)
		t.Fatalf("the stored approval %d of %s at stream message %d did not open its gate behind %d retrying notices of absent events: delivered %d, ack floor %d, awaiting ack %d, allowed %d",
			genuine.ID, later, genuineStream, readbackRetryingFlood, info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.Config.MaxAckPending)
	}
	readbackRequireReceipts(t, r, genuine.ID, 1)
	after := readbackConsumer(t, r)
	if after.AckFloor.Stream >= firstForged {
		t.Errorf("the ack floor %d reached the first retrying notice at stream message %d", after.AckFloor.Stream, firstForged)
	}
	if after.NumAckPending < readbackRetryingFlood {
		t.Errorf("%d notices await acknowledgment once the later approval took effect, want the %d retrying notices still held", after.NumAckPending, readbackRetryingFlood)
	}
	for _, notice := range []busEvent{forged[0], forged[len(forged)/2], forged[len(forged)-1]} {
		readbackRequireReceipts(t, r, notice.ID, 0)
		if warnings := r.notStoredLines(dispatchSubject(forgedKey, notice.Type), notice.ID); len(warnings) != 0 {
			t.Errorf("the notice of absent event %d ahead of %s's workflow was warned about and dropped: %+v", notice.ID, forgedKey, warnings)
		}
	}
	if got := r.recorded(forgedKey).LastDispatchSeq; got >= forged[0].Seq {
		t.Errorf("%s records sequence %d, a false sequence of the retrying notices", forgedKey, got)
	}
	t.Logf("%d retrying notices through stream message %d: awaiting ack %d when the approval %d at stream message %d was published, %d after it took effect; allowed %d",
		readbackRetryingFlood, lastForged, flooded.NumAckPending, genuine.ID, genuineStream, after.NumAckPending, after.Config.MaxAckPending)
}
