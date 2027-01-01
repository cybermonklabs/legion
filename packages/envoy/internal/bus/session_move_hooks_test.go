//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

// A replacement that a failed restart left open holds the only start before the mail that the old consumer
// passed for lack of a topic. Each call here leaves it open, also once the topic is on the old consumer,
// and no relay starts on that consumer meanwhile.
func TestOnlyACallThatCreatesEndsAnOpenReplacement(t *testing.T) {
	t.Parallel()
	const session, added = "ses_open_replacement", "notifications.slack.C1"
	wanted := []string{contracts.LegacyAgentSubject(session), added}
	for name, call := range map[string]func(ctx context.Context, consumers *SessionConsumers, old string) error{
		"Standing": func(ctx context.Context, consumers *SessionConsumers, old string) error {
			return standsUnserved(ctx, consumers, session, wanted, old)
		},
		"Info": func(ctx context.Context, consumers *SessionConsumers, old string) error {
			info, err := consumers.Info(ctx, session)
			if err == nil && info.Name != old {
				err = fmt.Errorf("it read %s, want %s", info.Name, old)
			}
			return err
		},
		"UpdateFilter, then Standing": func(ctx context.Context, consumers *SessionConsumers, old string) error {
			if err := consumers.UpdateFilter(ctx, session, wanted); err != nil {
				return err
			}
			return standsUnserved(ctx, consumers, session, wanted, old)
		},
		"UpdateFilter, then KeepListed": func(ctx context.Context, consumers *SessionConsumers, old string) error {
			if err := consumers.UpdateFilter(ctx, session, wanted); err != nil {
				return err
			}
			listed, err := consumers.InfoByName(ctx, old)
			if err != nil {
				return err
			}
			if start, kept, err := consumers.KeepListed(ctx, session, wanted, listed); err != nil || kept {
				return fmt.Errorf("KeepListed = %+v, %t, %w; want the consumer not kept", start, kept, err)
			}
			return nil
		},
		"CleanRetired": func(ctx context.Context, consumers *SessionConsumers, _ string) error {
			_, err := consumers.CleanRetired(ctx, session)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owner, consumers, store := freshSessionConsumersOnStream(t)
			ctx, own := testwait.Context(t), wanted[0]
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

			if err := call(ctx, consumers, old.Name); err != nil {
				t.Error(err)
			}
			if restarted, err := consumers.RestartAtFloor(ctx, session, wanted); err != nil || restarted.StartSeq > missed {
				t.Fatalf("the restart = %+v, %v; want a start at %d or before it", restarted, err, missed)
			}
		})
	}
}

func standsUnserved(ctx context.Context, consumers *SessionConsumers, session string, wanted []string, old string) error {
	if start, serves, err := consumers.Standing(ctx, session, wanted); err != nil || start.Name != old || serves {
		return fmt.Errorf("Standing = %+v, serves %t, %w; want the consumer %s, which does not serve", start, serves, err, old)
	}
	return nil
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
