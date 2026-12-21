package bus

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// trailingFor is how long a case's stream reads trail: long enough that the restart, delete or
// create the case makes right after it is set reads only trailing answers on a loaded runner, and
// well short of pastEndWait, so a wait outlasts it and catches up.
const trailingFor = 400 * time.Millisecond

// trailBy is how far a trailing read's last sequence falls short of the stream's: two, as in the
// production signature, where a position was two or three past a fresh read of the stream's end.
const trailBy = 2

// setTrailingReads makes every stream read of consumers that answers within d on its client's
// clock report the stream's last sequence trailBy lower (trailed), as a server whose copy of the
// stream trails the consumer's leader's answers.
func setTrailingReads(consumers *SessionConsumers, d time.Duration) {
	consumers.streamMu.Lock()
	defer consumers.streamMu.Unlock()
	consumers.trailUntil = consumers.client.ownClock().Now().Add(d)
	consumers.trailBy = trailBy
}

// storeThree stores three messages on session's agent subject after two bystanders' messages, so
// the stream's first sequence lies below them, and returns their sequences; the third is the
// stream's last.
func storeThree(t *testing.T, owner *Client, consumers *SessionConsumers, session string) [3]uint64 {
	t.Helper()
	for i := range 2 {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_trailing_bystander"), fmt.Sprintf("bystander %d", i))
	}
	var stored [3]uint64
	for i := range stored {
		stored[i] = publishStored(t, owner, contracts.LegacyAgentSubject(session), fmt.Sprintf("stored %d", i))
	}
	if last := lastSeqOf(t, consumers); last != stored[2] {
		t.Fatalf("the stream's last sequence is %d, want %d, the third message stored", last, stored[2])
	}
	return stored
}

// takeAndAck creates session's consumer at the first of stored, takes all three in a pull, acks
// the first acked of them, stops the pull and waits for the server's ack floor to reach the last
// one acked. The ones not acked await an ack when it returns.
func takeAndAck(t *testing.T, owner *Client, consumers *SessionConsumers, session string, stored [3]uint64, acked int) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, stored[0])
		return err
	}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)
	for i, seq := range stored {
		msg := requireNext(t, pull, seq, "the messages stored for the session, in stream order")
		if i < acked {
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack %d: %v", seq, err)
			}
		}
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, stored[acked-1])
	waitForStoredState(t, owner, session)
}

// restartAtFloor is RestartAtFloor of session on its agent subject, made again once the
// connection is back where it sent nothing (madeAgainOnceBack).
func restartAtFloor(t *testing.T, consumers *SessionConsumers, session string) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, []string{contracts.LegacyAgentSubject(session)}, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	return start
}

// A relay's restart of a consumer that has taken and acked every message, the last of them the
// stream's last, keeps the consumer at its next sequence, the sequence after the stream's last,
// when the restart's stream reads trail the consumer's copy by two (setTrailingReads): those reads
// put the next sequence past the stream's end, and the restart reads the stream again until a read
// catches it up (pastStreamEnd). A restart that took the trailing reads as the stream's end would
// delete the consumer and create it again at the stream's first sequence, and the session would be
// handed again the three messages it acked, ahead of the marker stored after the restart.
func TestARestartKeepsAConsumerWhoseNextSequenceIsPastOnlyATrailingRead(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	const session = "ses_trailing_kept"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 3)

	setTrailingReads(consumers, trailingFor)
	start := restartAtFloor(t, consumers, session)
	if start.StartSeq != stored[2]+1 || start.Created || start.Clamped {
		t.Errorf("RestartAtFloor of a consumer that acked through the stream's last sequence %d = %+v; want it kept at %d, neither created again nor clamped", stored[2], start, stored[2]+1)
	}
	requireMarkerNext(t, owner, pullSession(t, consumers, session), contracts.LegacyAgentSubject(session))
}

// A relay's restart of a consumer awaiting an ack on the stream's last message resets it at its
// floor, so it delivers from that message, its floor plus one, when the restart's stream reads
// trail by two: they put that sequence past the stream's end, and the restart reads the stream
// again until a read catches it up (pastStreamEnd). A restart that took the trailing reads as the
// stream's end would repair the consumer at the stream's first sequence, and the session would be
// handed again the two messages it acked before the one it awaits.
func TestARestartCreatesAConsumerAwaitingAnAckAtItsFloorPastOnlyATrailingRead(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	const session = "ses_trailing_awaiting"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 2)

	setTrailingReads(consumers, trailingFor)
	start := restartAtFloor(t, consumers, session)
	if start.StartSeq != stored[2] || start.Clamped {
		t.Errorf("RestartAtFloor of a consumer awaiting an ack on %d = %+v; want it created again at %d, not clamped", stored[2], start, stored[2])
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, stored[2],
		"the message the session never acked; a consumer created at the stream's first sequence hands over the acked ones first")
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
}

// Two restarts in a row, each with its stream reads trailing by two, hand the session nothing it
// acked: the first resets the consumer awaiting an ack at its floor, which it delivers from the
// sequence after, and the second, which finds that consumer with nothing delivered, keeps it
// there, though its next sequence is past each trailing read too.
func TestTwoRestartsInARowPastOnlyTrailingReadsHandOverNothingAcked(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	const session = "ses_trailing_twice"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 2)

	for i := range 2 {
		setTrailingReads(consumers, trailingFor)
		if start := restartAtFloor(t, consumers, session); start.StartSeq != stored[2] || start.Clamped {
			t.Errorf("restart %d = %+v; want the consumer at %d, not clamped", i+1, start, stored[2])
		}
		if i == 0 {
			waitForStoredState(t, owner, session)
		}
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, stored[2],
		"the message the session never acked; a consumer either restart put at the stream's first sequence hands over the acked ones first")
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
}

// A registration's create of a missing consumer at a caller's start one past a trailing stream
// read, and inside the stream's real end, creates it at that start: the read that put it past the
// end is read again until one catches it up. A create that took the trailing read as the stream's
// end would start the consumer at the stream's first sequence and hand the session the messages
// stored before its start.
func TestACreateAtAStartPastOnlyATrailingReadStartsThere(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	ctx := testwait.Context(t)
	const session = "ses_trailing_create"
	stored := storeThree(t, owner, consumers, session)

	setTrailingReads(consumers, trailingFor)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, stored[2])
		return err
	}); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if start.StartSeq != stored[2] || start.Clamped {
		t.Errorf("Ensure at the caller's start %d, the stream's last sequence = %+v; want the consumer created there, not clamped", stored[2], start)
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, stored[2],
		"the message at the caller's start; a consumer created at the stream's first sequence hands over the ones before it first")
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
}

// A delete of a consumer whose floor is the stream's last sequence records that floor, when the
// delete's stream reads trail by two: they put the floor past the stream's end, and the delete
// reads the stream again until a read catches it up (recordResumeFloorAt). The session's next
// create starts at the floor plus one and hands it nothing it acked. A delete that took the
// trailing reads as the stream's end would record the sequence before the stream's first, and the
// next create would hand the session again every message it acked.
func TestADeleteRecordsAFloorPastOnlyATrailingRead(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	ctx := testwait.Context(t)
	const session = "ses_trailing_delete"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 3)

	setTrailingReads(consumers, trailingFor)
	var floor uint64
	if err := madeAgainOnceBack(ctx, func() (err error) {
		floor, err = consumers.Delete(ctx, session, nil)
		return err
	}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if floor != stored[2] {
		t.Errorf("Delete of a consumer that acked through the stream's last sequence %d recorded the floor %d; want %d", stored[2], floor, stored[2])
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure after the delete: %v", err)
	}
	requireConsumerStart(t, consumers, session, stored[2]+1, "the floor the delete recorded, plus one")
	requireMarkerNext(t, owner, pullSession(t, consumers, session), contracts.LegacyAgentSubject(session))
}
