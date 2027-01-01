//go:build testhooks

package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionHearsOnceOfTheGapOfACreateWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	const session = "ses_move_lost_answer"
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(session)
		publishStored(t, owner, subject, "before")
		consumers.createFault = func(name string) error {
			if _, err := consumers.upsert(ctx, name, consumers.freshConfig(name, session, 1, []string{subject}), "create"); err != nil {
				return err
			}
			consumers.infoFault = func(string) error { return nats.ErrTimeout }
			return ErrConsumerWriteUnconfirmed
		}
		if _, err := prepareAt(t, consumers, session, 0, 0, AtOldestKept); err == nil {
			t.Fatal("the create whose answer was lost succeeded")
		}
		consumers.createFault, consumers.infoFault = nil, nil
		if _, err := consumers.EnsurePlaced(ctx, session, []string{subject}); err != nil {
			t.Fatalf("the repair of the consumer that landed = %v", err)
		}
		for call, untold := range []bool{true, false} {
			start, err := prepareAt(t, consumers, session, 0, 0, AtOldestKept)
			if err != nil || start.StartSeq != 1 || start.Unplaced != untold {
				t.Fatalf("registration %d = %+v, %v; want the consumer at 1, unplaced %t", call+2, start, err, untold)
			}
		}
	})
}

func TestANoteThatWasNotWrittenLeavesTheStartHeld(t *testing.T) {
	t.Parallel()
	const session = "ses_move_note_failed"
	_, consumers := sessionConsumersOnStream(t)
	consumers.setPendingStart(fixedName(t, session), 1)
	lost := errors.New("the write was lost")
	consumers.pendingMu.Lock()
	consumers.recordFault = func(string) error { return lost }
	consumers.pendingMu.Unlock()
	if noted, err := consumers.NoteStart(testwait.Context(t), session, 0); noted || !errors.Is(err, lost) {
		t.Fatalf("NoteStart = %t, %v; want the lost write", noted, err)
	}
	if !consumers.HoldsStart(session) {
		t.Fatal("the start is gone, and no note holds it")
	}
}
