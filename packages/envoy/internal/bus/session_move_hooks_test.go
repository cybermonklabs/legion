//go:build testhooks

package bus

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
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

func TestStandingLeavesAReplacementOpenWithItsStart(t *testing.T) {
	t.Parallel()
	const session, added = "ses_move_replacement_open", "notifications.slack.C1"
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx, own := testwait.Context(t), contracts.LegacyAgentSubject(session)
	wanted := []string{own, added}
	old, err := consumers.Ensure(ctx, session, []string{own}, 0)
	if err != nil {
		t.Fatal(err)
	}
	pull := pullSessionNamed(t, consumers, session, old.Name)
	defer pull.Stop()
	first := publishStored(t, owner, own, "before the restart")
	unconfirmed := requireNext(t, pull, first, "the message that the restart finds unconfirmed")
	waitForAckPending(t, consumers, session, 1)
	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	if _, err := consumers.RestartAtFloor(ctx, session, wanted); err == nil {
		t.Fatal("the restart whose create faulted succeeded")
	}
	consumers.SetCreateFault(nil)
	if saved := selectionRecord(t, store, session); saved.Op == nil || saved.Start != first {
		t.Fatalf("record %+v, want the replacement open at %d", saved, first)
	}
	missed := publishStored(t, owner, added, "on the added topic")
	last := publishStored(t, owner, own, "after the restart")
	for _, msg := range []SessionMessage{unconfirmed, requireNext(t, pull, last, "the consumer follows only the session's own subject")} {
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the old consumer to have everything confirmed", func() (bool, string) {
		info, err := consumers.InfoByName(ctx, old.Name)
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream >= last, fmt.Sprintf("it confirmed up to %d", info.AckFloor.Stream)
	})

	if start, serves, err := consumers.Standing(ctx, session, wanted); err != nil || start.Name != old.Name || serves {
		t.Fatalf("Standing = %+v, serves %t, %v; want the consumer %s, which lacks a topic", start, serves, err, old.Name)
	}
	if restarted, err := consumers.RestartAtFloor(ctx, session, wanted); err != nil || restarted.StartSeq > missed {
		t.Fatalf("the restart = %+v, %v; want a start at %d or before it", restarted, err, missed)
	}
}

func TestStandingIsNotSettledWhileAnotherProcessMakesTheConsumerAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_move_made_elsewhere"
	owner, consumers, _ := freshSessionConsumersOnStream(t)
	ctx, filters := testwait.Context(t), []string{contracts.LegacyAgentSubject(session)}
	first, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.JS().DeleteConsumer(Stream, first.Name); err != nil {
		t.Fatal(err)
	}
	other, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	consumers.SetInfoFault(func(string) error {
		consumers.SetInfoFault(nil)
		if made, err := other.Ensure(ctx, session, filters, 0); err != nil || !made.Created {
			t.Errorf("the plant did not take: the other process's consumer = %+v, %v", made, err)
		}
		return nil
	})
	if _, _, err := consumers.Standing(ctx, session, filters); !errors.Is(err, ErrSessionConsumerUnsettled) {
		t.Fatalf("Standing = %v, want %v", err, ErrSessionConsumerUnsettled)
	}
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
