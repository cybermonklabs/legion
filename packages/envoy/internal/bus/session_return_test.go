package bus

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASessionThatCameBackStartsWhereItsRecordSays holds the consumer and the note of an earlier stay to nothing,
// and those of this one to their word.
func TestASessionThatCameBackStartsWhereItsRecordSays(t *testing.T) {
	t.Parallel()
	for _, left := range []string{"consumer", "note", "failed restart", "nothing"} {
		for _, asked := range []uint64{0, 2, 6} {
			t.Run(left, func(t *testing.T) {
				t.Parallel()
				inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
					const session = "ses_back"
					ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(session)
					for range 6 {
						publishStored(t, owner, subject, "mail")
					}
					if left == "failed restart" {
						consumers.setPendingStart(fixedName(t, session), 6)
					} else if left != "nothing" {
						if _, err := prepareAt(t, consumers, session, 1, AtOwnStart); err != nil {
							t.Fatal(err)
						}
					}
					if left == "note" {
						if _, err := consumers.Delete(ctx, session, nil); err != nil {
							t.Fatal(err)
						}
					}
					back := SessionReturn{Stay: 8, Start: 3, Log: streamIDOf(t, consumers)}
					consumers.SetReturns(func(string) SessionReturn { return back })
					owner.ReadSessionConsumersThrough(consumers)
					requireReadUpTo(t, owner, session, 3)
					if left == "consumer" {
						if _, err := consumers.RestartAtFloor(ctx, session, []string{subject}); !errors.Is(err, ErrSessionConsumerNotFound) {
							t.Fatalf("a restart over the consumer of an earlier stay = %v, want %v", err, ErrSessionConsumerNotFound)
						}
					}

					start, err := prepareAt(t, consumers, session, asked, AtOwnStart)
					if err != nil || !start.Created || start.StartSeq != 4 || start.Unplaced || start.Gap {
						t.Fatalf("the first registration of this stay = %+v, %v; want a new consumer that starts at 4 without a gap", start, err)
					}
					made := consumerInfo(t, consumers, session)
					if _, err := prepareAt(t, consumers, session, 2, AtOwnStart); err != nil {
						t.Fatal(err)
					}
					requireSameConsumer(t, made, consumerInfo(t, consumers, session))
					if _, err := consumers.EnsureNoLater(ctx, session, []string{subject}, 2); err != nil {
						t.Fatal(err)
					}
					requireSameConsumer(t, made, consumerInfo(t, consumers, session))

					back = SessionReturn{}
					if _, err := prepareAt(t, consumers, session, 0, AtOwnStart); err != nil {
						t.Fatal(err)
					}
					requireSameConsumer(t, made, consumerInfo(t, consumers, session))
					back = SessionReturn{Stay: 8, Start: 1, Log: streamIDOf(t, consumers)}
					if _, err := consumers.Delete(ctx, session, nil); err != nil {
						t.Fatal(err)
					}
					if start, err = prepareAt(t, consumers, session, 0, AtOwnStart); err != nil || start.StartSeq != 4 {
						t.Fatalf("after a delete in this stay = %+v, %v; want the place of its note, 4", start, err)
					}
					back.Start = 3
					if _, err := consumers.Delete(ctx, session, nil); err != nil {
						t.Fatal(err)
					}
					if start, err = prepareAt(t, consumers, session, 2, AtOwnStart); err != nil || start.StartSeq != 4 {
						t.Fatalf("a program that names a place before this stay = %+v, %v; want the start of the stay, 4", start, err)
					}
				})
			})
		}
	}
}

func requireReadUpTo(t *testing.T, owner *Client, session string, floor uint64) {
	t.Helper()
	if read, known, err := owner.SessionReadFloor(testwait.Context(t), session); err != nil || !known || read != floor {
		t.Fatalf("the session has read up to %d, known %t, %v; want %d", read, known, err, floor)
	}
}

func TestASessionThatCameBackInAnotherLogStartsAtTheOldestMessage(t *testing.T) {
	t.Parallel()
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		const session = "ses_back_other_log"
		subject := contracts.LegacyAgentSubject(session)
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's")
		publishStored(t, owner, subject, "mail")
		consumers.SetReturns(func(string) SessionReturn { return SessionReturn{Stay: 8, Start: 1, Log: "another"} })
		owner.ReadSessionConsumersThrough(consumers)
		requireReadUpTo(t, owner, session, 0)
		if _, err := consumers.Ensure(testwait.Context(t), session, []string{subject}, 0); !errors.Is(err, ErrPlaceUnknown) {
			t.Fatalf("a repair, which can tell nobody of the gap = %v, want %v", err, ErrPlaceUnknown)
		}
		start, err := prepareAt(t, consumers, session, 2, AtOwnStart)
		if err != nil || start.StartSeq != 1 || !start.Unplaced {
			t.Fatalf("a registration = %+v, %v; want it to start at 1 and to tell of the gap", start, err)
		}
	})
}
