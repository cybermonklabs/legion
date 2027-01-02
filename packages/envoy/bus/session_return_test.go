package bus

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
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
						if asked == 6 {
							if steps, err := consumers.UpdateFilter(ctx, session, []string{subject, "notifications.team.followed-there"}); !errors.Is(err, ErrSessionConsumerNotFound) || foundAConsumer(steps) {
								t.Fatalf("a new filter for the consumer of an earlier stay = %+v, %v; want %v and no consumer found", steps, err, ErrSessionConsumerNotFound)
							}
						}
					}

					start, err := prepareAt(t, consumers, session, asked, AtOwnStart)
					if err != nil || !start.Created || start.StartSeq != 4 || start.Unplaced || start.Gap {
						t.Fatalf("the first registration of this stay = %+v, %v; want a new consumer that starts at 4 without a gap", start, err)
					}
					if foundAConsumer(start.Steps) {
						t.Fatalf("the first registration of this stay found %+v, want the consumer of an earlier stay to count as none", start.Steps)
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

func foundAConsumer(steps []SessionConsumerStep) bool {
	return slices.ContainsFunc(steps, func(step SessionConsumerStep) bool { return step.Kind == ConsumerFound })
}

func TestAListenerThatMissedARoundTripKeepsTheNewerConsumer(t *testing.T) {
	t.Parallel()
	const session = "ses_went_round_again"
	owner, consumers := sessionConsumersOnStream(t)
	ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(session)
	publishStored(t, owner, subject, "mail")
	back := SessionReturn{Stay: 4, Start: 1, Log: streamIDOf(t, consumers)}
	consumers.SetReturns(func(string) SessionReturn { return back })
	if _, err := prepareAt(t, consumers, session, 0, AtOwnStart); err != nil {
		t.Fatal(err)
	}
	made := consumerInfo(t, consumers, session)

	behind := anotherListener(t)
	behind.SetReturns(func(string) SessionReturn { return SessionReturn{Stay: 2, Log: back.Log} })
	if _, err := behind.UpdateFilter(ctx, session, []string{subject, "notifications.team.followed"}); err != nil {
		t.Fatalf("a listener that knows only the earlier stay writes a filter: %v", err)
	}
	if stands := consumerInfo(t, consumers, session); !stands.Created.Equal(made.Created) || ConsumerStay(stands) != back.Stay {
		t.Fatalf("the consumer is of %v and the stay %d, want the one of %v and the stay %d", stands.Created, ConsumerStay(stands), made.Created, back.Stay)
	}
}

func TestAReturnThatBecomesKnownWhileAConsumerIsPlannedIsNotOnIt(t *testing.T) {
	t.Parallel()
	const session = "ses_back_while_planned"
	owner, consumers := sessionConsumersOnStream(t)
	for range 6 {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's")
	}
	back := SessionReturn{Stay: 8, Start: 3, Log: streamIDOf(t, consumers)}
	for unknown, asked := 0, 1; unknown < asked; unknown++ {
		asked = 0
		consumers.SetReturns(func(string) SessionReturn {
			if asked++; asked <= unknown {
				return SessionReturn{}
			}
			return back
		})
		if _, err := prepareAt(t, consumers, session, 0, AtOwnStart); err != nil {
			t.Fatal(err)
		}
		if made := consumerInfo(t, consumers, session); ConsumerStay(made) == 8 && made.Config.OptStartSeq != 4 {
			t.Fatalf("with the return known from question %d on, the consumer bears the stay 8 and starts at %d, want 4", unknown+1, made.Config.OptStartSeq)
		}
		if err := owner.JS().DeleteConsumer(Stream, fixedName(t, session)); err != nil {
			t.Fatal(err)
		}
	}
}

// A return that becomes known between two steps of a registration must not leave a consumer that bears the number of
// the new stay and starts where an earlier one ended.
func TestAReturnThatBecomesKnownDuringARegistrationCountsAtTheNext(t *testing.T) {
	t.Parallel()
	inEachNamingMode(t, func(t *testing.T, owner *Client, consumers *SessionConsumers) {
		for range 6 {
			publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's")
		}
		back := SessionReturn{Stay: 8, Start: 3, Log: streamIDOf(t, consumers)}
		returns := func(unknown int64) *atomic.Int64 {
			asked := new(atomic.Int64)
			consumers.SetReturns(func(string) SessionReturn {
				if asked.Add(1) <= unknown {
					return SessionReturn{}
				}
				return back
			})
			return asked
		}
		for unknown, asked := int64(0), int64(1); unknown <= asked; unknown++ {
			session := fmt.Sprintf("ses_back_meanwhile_%d", unknown)
			returns(1 << 32)
			if _, err := prepareAt(t, consumers, session, 1, AtOwnStart); err != nil {
				t.Fatal(err)
			}
			if _, err := consumers.Delete(testwait.Context(t), session, nil); err != nil {
				t.Fatal(err)
			}
			during := returns(unknown)
			if _, err := prepareAt(t, consumers, session, 0, AtOwnStart); err != nil {
				t.Fatalf("with the return known from question %d on: %v", unknown+1, err)
			}
			asked = during.Load()
			returns(0)
			if _, err := prepareAt(t, consumers, session, 0, AtOwnStart); err != nil {
				t.Fatal(err)
			}
			if made := consumerInfo(t, consumers, session); made.Config.OptStartSeq != 4 || ConsumerStay(made) != 8 {
				t.Fatalf("with the return known from question %d of %d on, the next registration leaves a consumer of the stay %d that starts at %d; want stay 8 and start 4", unknown+1, asked, ConsumerStay(made), made.Config.OptStartSeq)
			}
		}
	})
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
