package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type namingMode struct {
	name string
	open func(t *testing.T) (*Client, *SessionConsumers)
}

var namingModes = []namingMode{
	{"fixed names", sessionConsumersOnStream},
	{"fresh names", func(t *testing.T) (*Client, *SessionConsumers) {
		owner, consumers, _ := freshSessionConsumersOnStream(t)
		return owner, consumers
	}},
}

func inEachNamingMode(t *testing.T, check func(t *testing.T, owner *Client, consumers *SessionConsumers)) {
	t.Helper()
	for _, mode := range namingModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := mode.open(t)
			check(t, owner, consumers)
		})
	}
}

func prepareAt(t *testing.T, consumers *SessionConsumers, sessionID string, startSeq, kept uint64, unplaced Unplaced) (SessionConsumerStart, error) {
	t.Helper()
	ctx := testwait.Context(t)
	start, create, err := consumers.PrepareAt(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, startSeq, kept, false, unplaced)
	if err != nil || create == nil {
		return start, err
	}
	planned := create.Start
	start, err = create.Send(ctx)
	if err == nil && start.StartSeq != planned.StartSeq {
		t.Fatalf("the create landed at %d, planned at %d", start.StartSeq, planned.StartSeq)
	}
	start.Unplaced = planned.Unplaced
	return start, err
}

func requireNoConsumer(t *testing.T, consumers *SessionConsumers, sessionID string) {
	t.Helper()
	if _, err := consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the read of the session's consumer = %v, want %v", err, ErrSessionConsumerNotFound)
	}
}

func TestASessionWithoutAPlaceGetsNoConsumerWhereTheCallerAllowsNone(t *testing.T) {
	t.Parallel()
	const session = "ses_move_unplaced_none"
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		owed := publishStored(t, owner, contracts.LegacyAgentSubject(session), "before")
		consumers.SetOwed(func(context.Context, string, string, uint64) (uint64, error) { return owed, nil })
		for _, asked := range []uint64{0, 1} {
			if _, err := prepareAt(t, consumers, session, asked, 0, NotCreated); !errors.Is(err, ErrPlaceUnknown) {
				t.Fatalf("a create asked at %d = %v, want %v", asked, err, ErrPlaceUnknown)
			}
			requireNoConsumer(t, consumers, session)
		}
	})
}

func TestASessionWithoutAPlaceStartsAtTheOldestKeptMessage(t *testing.T) {
	t.Parallel()
	const session = "ses_move_unplaced_oldest"
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_move_other"), "another session's")
		newest := publishStored(t, owner, contracts.LegacyAgentSubject(session), "its own")
		start, err := prepareAt(t, consumers, session, newest, 0, AtOldestKept)
		if err != nil {
			t.Fatal(err)
		}
		if start.StartSeq != 1 || !start.Unplaced {
			t.Fatalf("start %d, unplaced %t; want the stream's first sequence 1, unplaced", start.StartSeq, start.Unplaced)
		}
	})
}

// The session's record of names holds the start of its last consumer, which is a number of the stream
// that was lost.
func TestASessionWithoutAPlaceStartsAtTheOldestMessageOfAStreamThatWasMadeAnew(t *testing.T) {
	t.Parallel()
	const began = 4
	for _, mode := range []namingMode{namingModes[0], {"fresh names", func(t *testing.T) (*Client, *SessionConsumers) {
		owner, consumers, conn := freshSessionConsumersWithoutBucket(t)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: began}); err != nil {
			t.Fatal(err)
		}
		return owner, consumers
	}}} {
		for _, c := range []struct {
			name    string
			deleted bool
			asked   uint64
		}{
			{"deleted before", true, 0},
			{"deleted before, the client names a start", true, 5},
			{"lost with the stream", false, 0},
			{"lost with the stream, the client names a start", false, 5},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				const session = "ses_move_new_stream"
				ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(session)
				owner, consumers := mode.open(t)
				for range began {
					publishStored(t, owner, subject, "old")
				}
				if made, err := consumers.Ensure(ctx, session, []string{subject}, began); err != nil || made.StartSeq != began {
					t.Fatalf("the first consumer = %+v, %v; want it to start at %d", made, err, began)
				}
				if c.deleted {
					if _, err := consumers.Delete(ctx, session, nil); err != nil {
						t.Fatal(err)
					}
				}
				if err := owner.JS().DeleteStream(Stream); err != nil {
					t.Fatal(err)
				}
				again, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(again.Close)
				for range began + 2 {
					publishStored(t, again, subject, "new")
				}
				if _, err := prepareAt(t, consumers, session, c.asked, 0, NotCreated); !errors.Is(err, ErrPlaceUnknown) {
					t.Fatalf("a create that needs a place = %v, want %v", err, ErrPlaceUnknown)
				}
				requireNoConsumer(t, consumers, session)
				start, err := prepareAt(t, consumers, session, c.asked, 0, AtOldestKept)
				if err != nil {
					t.Fatal(err)
				}
				if start.StartSeq != 1 || !start.Unplaced {
					t.Errorf("start %d, unplaced %t; want the new stream's first message, unplaced", start.StartSeq, start.Unplaced)
				}
			})
		}
	}
}

func TestALastFloorOfThisStreamIsThePlaceOfASessionWhoseConsumerIsLost(t *testing.T) {
	t.Parallel()
	const session = "ses_move_last_floor"
	for _, c := range []struct {
		name        string
		asked, want uint64
	}{
		{"the client names no start", 0, 3},
		{"the client names an earlier start", 2, 2},
		{"the client names a later start", 4, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(session)
			owner, consumers, _ := freshSessionConsumersOnStream(t)
			for range 3 {
				publishStored(t, owner, subject, "one")
			}
			made, err := consumers.Ensure(ctx, session, []string{subject}, 0)
			if err != nil {
				t.Fatal(err)
			}
			state, err := consumers.streamState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := consumers.RecordLastFloor(ctx, session, made.Name, 2, state.id); err != nil {
				t.Fatal(err)
			}
			if err := owner.JS().DeleteConsumer(Stream, made.Name); err != nil {
				t.Fatal(err)
			}
			start, err := prepareAt(t, consumers, session, c.asked, 0, AtOldestKept)
			if err != nil || start.StartSeq != c.want || start.Unplaced {
				t.Fatalf("the consumer = %+v, %v; want it to start at %d, placed", start, err, c.want)
			}
		})
	}
}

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

func TestAPlaceThatIsKnownWinsOverTheRuleForNone(t *testing.T) {
	t.Parallel()
	for _, unplaced := range []Unplaced{AtOldestKept, NotCreated} {
		session := fmt.Sprintf("ses_move_placed_%d", unplaced)
		owner, consumers := sessionConsumersOnStream(t)
		subject := contracts.LegacyAgentSubject(session)
		publishStored(t, owner, subject, "read")
		second := publishStored(t, owner, subject, "not read")
		if _, err := consumers.recordResumeFloorAt(testwait.Context(t), session, second-1, time.Time{}); err != nil {
			t.Fatal(err)
		}
		start, err := prepareAt(t, consumers, session, 0, 0, unplaced)
		if err != nil {
			t.Fatal(err)
		}
		if start.StartSeq != second || start.Unplaced {
			t.Fatalf("rule %d: from its note, start %d, unplaced %t; want %d, placed", unplaced, start.StartSeq, start.Unplaced, second)
		}

		keptSession := session + "_kept"
		start, err = prepareAt(t, consumers, keptSession, 0, second, unplaced)
		if err != nil {
			t.Fatal(err)
		}
		if start.StartSeq != second || start.Unplaced {
			t.Fatalf("rule %d: from the kept start, start %d, unplaced %t; want %d, placed", unplaced, start.StartSeq, start.Unplaced, second)
		}
	}
}

func TestStandingAnswersTheConsumerAndChangesNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_move_standing"
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		ctx := testwait.Context(t)
		const slack, github = "notifications.slack.C1", "notifications.github.example.app.pull.7"
		own := []string{contracts.LegacyAgentSubject(session)}
		if _, _, err := consumers.Standing(ctx, session, own); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("Standing of a session without a consumer = %v, want %v", err, ErrSessionConsumerNotFound)
		}
		publishStored(t, owner, own[0], "one")
		if _, err := prepareAt(t, consumers, session, 0, 0, AtOwnStart); err != nil {
			t.Fatal(err)
		}
		if _, err := consumers.Ensure(ctx, session, []string{own[0], slack}, 0); err != nil {
			t.Fatal(err)
		}
		before := consumerInfo(t, consumers, session)
		for _, c := range []struct {
			subjects []string
			serves   bool
		}{{own, true}, {[]string{own[0], slack}, true}, {[]string{own[0], github}, false}} {
			start, serves, err := consumers.Standing(ctx, session, c.subjects)
			if err != nil {
				t.Fatal(err)
			}
			if serves != c.serves || start.Name != before.Name || start.Created {
				t.Fatalf("Standing(%v) = %+v, serves %t; want the consumer %s, serves %t", c.subjects, start, serves, before.Name, c.serves)
			}
		}
		requireSameConsumer(t, before, consumerInfo(t, consumers, session))
	})
}

func requireSameConsumer(t *testing.T, before, after *jetstream.ConsumerInfo) {
	t.Helper()
	if after.Name != before.Name || !after.Created.Equal(before.Created) || after.Config.FilterSubject != before.Config.FilterSubject ||
		len(after.Config.FilterSubjects) != len(before.Config.FilterSubjects) || after.Config.AckWait != before.Config.AckWait {
		t.Fatalf("the consumer after the read %+v, want it as it stood %+v", after.Config, before.Config)
	}
}

func TestTheDeleteAfterAMoveWritesNoNote(t *testing.T) {
	t.Parallel()
	const session = "ses_move_delete"
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	publishStored(t, owner, contracts.LegacyAgentSubject(session), "one")
	if _, err := prepareAt(t, consumers, session, 0, 0, AtOwnStart); err != nil {
		t.Fatal(err)
	}
	consumers.setPendingStart(fixedName(t, session), 1)
	deleted, err := consumers.DeleteHandedOver(ctx, session)
	if err != nil || !deleted {
		t.Fatalf("DeleteHandedOver = %t, %v; want the consumer deleted", deleted, err)
	}
	requireNoConsumer(t, consumers, session)
	if consumers.HoldsStart(session) {
		t.Fatal("this process still holds a start for the session's next consumer")
	}
	if floor, recorded, err := consumers.resumeFloor(ctx, session, streamIDOf(t, consumers)); err != nil || recorded {
		t.Fatalf("the session's note = %d, recorded %t, %v; want none", floor, recorded, err)
	}
	if deleted, err = consumers.DeleteHandedOver(ctx, session); err != nil || deleted {
		t.Fatalf("a second DeleteHandedOver = %t, %v; want nothing left to delete", deleted, err)
	}
}

func TestADoubtAboutTheEndGoesWithTheConsumerOfASessionThatMoved(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		r.copies.NameEnd(r.stored[1], 0)
		start, _, err := r.consumers.Standing(ctx, r.session, r.filters)
		if err != nil || !start.Unsettled {
			t.Fatalf("Standing over an old end = %+v, %v; want the consumer, unsettled", start, err)
		}
		requireSameConsumer(t, r.made, consumerInfo(t, r.consumers, r.session))
		if mode == consumernames.ModeFresh {
			if deleted, err := r.consumers.DeleteHandedOver(ctx, r.session); !errors.Is(err, ErrOldStreamEnd) || deleted {
				t.Fatalf("DeleteHandedOver over an old end = %t, %v; want %v, since the delete notes the place", deleted, err, ErrOldStreamEnd)
			}
			if info, err := r.owner.JS().ConsumerInfo(Stream, r.made.Name); err != nil || !info.Created.Equal(r.made.Created) {
				t.Fatalf("after the refused delete the consumer is %+v, %v; want the one created at %s", info, err, r.made.Created)
			}
			r.copies.StoreLaterFrom(r.stored[1])
			r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
		}
		if deleted, err := r.consumers.DeleteHandedOver(ctx, r.session); err != nil || !deleted {
			t.Fatalf("DeleteHandedOver = %t, %v; want the consumer deleted", deleted, err)
		}
		if r.consumers.unsettledEnd(r.session) {
			t.Fatal("the doubt about the deleted consumer's position is left for the session's next consumer")
		}
	})
}

func TestTheDeleteAfterAMoveTakesAFreshlyNamedConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_move_delete_fresh"
	_, consumers, _ := freshSessionConsumersOnStream(t)
	if _, err := prepareAt(t, consumers, session, 0, 0, AtOwnStart); err != nil {
		t.Fatal(err)
	}
	if deleted, err := consumers.DeleteHandedOver(testwait.Context(t), session); err != nil || !deleted {
		t.Fatalf("DeleteHandedOver = %t, %v; want the consumer deleted", deleted, err)
	}
	requireNoConsumer(t, consumers, session)
}

func TestAStartThatOnlyTheProcessHoldsBecomesTheNote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		pending, kept uint64
		want          uint64
		noted         bool
	}{
		{"none", 0, 0, 0, false},
		{"of a failed create", 0, 2, 2, true},
		{"of a restart", 3, 0, 3, true},
		{"the lower of the two is the restart's", 1, 3, 1, true},
		{"the lower of the two is the create's", 3, 2, 2, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses_move_note"
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			for range 4 {
				publishStored(t, owner, contracts.LegacyAgentSubject(session), "message")
			}
			name, shown := fixedName(t, session), uint64(0)
			consumers.setPendingStart(name, c.pending)
			if c.pending > 0 {
				shown = 4
				consumers.setHandedOut(name, handedOut{last: shown})
			}
			noted, err := consumers.NoteStart(ctx, session, c.kept)
			if err != nil || noted != c.noted {
				t.Fatalf("NoteStart = %t, %v; want %t", noted, err, c.noted)
			}
			note, recorded, err := consumers.resumeRecordBy(ctx, session, streamIDOf(t, consumers), consumers.client.LastStoredMessage)
			if err != nil || recorded != c.noted || recorded && note.Floor+1 != c.want || note.HandedOut != shown {
				t.Fatalf("the note = %+v, recorded %t, %v; want the start %d, and mail handed out through %d", note, recorded, err, c.want, shown)
			}
			if consumers.HoldsStart(session) {
				t.Fatal("this process still holds the start that it wrote down")
			}
		})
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
