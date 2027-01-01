//go:build testhooks

package bus

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const trailingFor = 400 * time.Millisecond

const trailBy = 2

func setTrailingReads(consumers *SessionConsumers, d time.Duration) {
	consumers.streamMu.Lock()
	defer consumers.streamMu.Unlock()
	consumers.trailUntil = consumers.client.ownClock().Now().Add(d)
	consumers.trailBy = trailBy
}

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

func restartAtFloor(t *testing.T, consumers *SessionConsumers, session string) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, []string{contracts.LegacyAgentSubject(session)})
		return err
	}); err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	return start
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestARestartStartsAConsumerAwaitingAnAckAtItsFloorPastOnlyATrailingRead(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	const session = "ses_trailing_awaiting"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 2)

	setTrailingReads(consumers, trailingFor)
	start := restartAtFloor(t, consumers, session)
	if start.StartSeq != stored[2] || start.Clamped {
		t.Errorf("RestartAtFloor of a consumer awaiting an ack on %d = %+v; want it at %d, not clamped", stored[2], start, stored[2])
	}
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, stored[2],
		"the message the session never acked; a consumer created at the stream's first sequence hands over the acked ones first")
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestADeleteRecordsAFloorPastOnlyATrailingRead(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	ctx := testwait.Context(t)
	const session = "ses_trailing_delete"
	stored := storeThree(t, owner, consumers, session)
	takeAndAck(t, owner, consumers, session, stored, 3)

	setTrailingReads(consumers, trailingFor)
	var deleted SessionConsumerDelete
	if err := madeAgainOnceBack(ctx, func() (err error) {
		deleted, err = consumers.Delete(ctx, session, nil)
		return err
	}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if deleted.Floor != stored[2] {
		t.Errorf("Delete of a consumer that acked through the stream's last sequence %d recorded the floor %d; want %d", stored[2], deleted.Floor, stored[2])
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
