package record

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func failureOf(t *testing.T, st *store.Store, id int64) (IntakeFailure, bool) {
	t.Helper()
	var failure IntakeFailure
	found := true
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		failure, err = scanIntakeFailure(tx.QueryRow(context.Background(), `select `+intakeFailureColumns+` from intake_failures where id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			found = false
			return
		}
		must(t, err)
	})
	return failure, found
}

func holds(t *testing.T, st *store.Store, statement string, want IntakeFailure) {
	t.Helper()
	got, found := failureOf(t, st, want.ID)
	if !found {
		t.Fatalf("after %s the table holds no row %d, want %#v", statement, want.ID, want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after %s row %d reads\n%#v\nwant\n%#v", statement, want.ID, got, want)
	}
}

func wholeMessage(project string, seq uint64) IntakeMessage {
	message := failingMessage(project, seq)
	message.Subject += "\x00\xff"
	message.Headers = IntakeHeaders(map[string][]string{"Nats-Msg-Id": {"dispatch-\x00\xff"}, "Content-Type": {"application/json"}})
	message.Payload = []byte("{\"body\":\"\x00\xff\"}")
	return message
}

func asAnswered(failure IntakeFailure) IntakeFailure {
	failure.Headers, failure.Payload = nil, nil
	return failure
}

func noteFailureAt(t *testing.T, st *store.Store, message IntakeMessage, delivered int, lastError string, now time.Time) IntakeFailure {
	t.Helper()
	var answered IntakeFailure
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		answered, err = NewStore().NoteFailure(context.Background(), tx, message, delivered, lastError, now)
		must(t, err)
	})
	whole, found := failureOf(t, st, answered.ID)
	if !found || !reflect.DeepEqual(answered, asAnswered(whole)) {
		t.Fatalf("NoteFailure answered\n%#v\nwant the row it wrote without the message's bytes\n%#v", answered, asAnswered(whole))
	}
	return whole
}

func TestEveryIntakeFailuresStatementKeepsItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	later := at.Add(5 * time.Minute)
	const failure = "apply the fact: the database refused the write"

	opened := func(t *testing.T, st *store.Store, message IntakeMessage, delivered int, now time.Time) IntakeFailure {
		t.Helper()
		return noteFailureAt(t, st, message, delivered, failure, now)
	}
	givenUp := func(t *testing.T, st *store.Store, message IntakeMessage) IntakeFailure {
		t.Helper()
		return giveUpAt(t, st, message, at)
	}

	for _, row := range []struct {
		statement string
		run       func(t *testing.T, st *store.Store)
	}{
		{"NoteRedelivery of a message with no row", func(t *testing.T, st *store.Store) {
			message := wholeMessage("LEGION", 41)
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteRedelivery(ctx, tx, message, 2, at)
				must(t, err)
			})
			want := IntakeFailure{ID: got.ID, IntakeMessage: message, FirstFailedAt: at, UpdatedAt: at, Deliveries: 2}
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("NoteRedelivery answered %#v, want %#v", got, want)
			}
			holds(t, st, "NoteRedelivery", want)
		}},
		{"NoteRedelivery of an open failure", func(t *testing.T, st *store.Store) {
			message := failingMessage("LEGION", 41)
			first := opened(t, st, message, 1, at)
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteRedelivery(ctx, tx, message, 2, later)
				must(t, err)
			})
			want := first
			want.UpdatedAt, want.Deliveries = later, 2
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("NoteRedelivery answered %#v, want %#v: the first failure's time and its ended delivery kept", got, want)
			}
			holds(t, st, "NoteRedelivery", want)
		}},
		{"NoteRedelivery of a given-up record", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteRedelivery(ctx, tx, failingMessage("LEGION", 41), 22, later)
				must(t, err)
			})
			if !reflect.DeepEqual(got, asAnswered(gave)) {
				t.Fatalf("NoteRedelivery of a given-up record answered %#v, want the record as it stood, %#v", got, gave)
			}
			holds(t, st, "NoteRedelivery", gave)
		}},
		{"NoteFailure at the first delivery", func(t *testing.T, st *store.Store) {
			message := wholeMessage("LEGION", 41)
			got := opened(t, st, message, 1, at)
			want := IntakeFailure{ID: got.ID, IntakeMessage: message, FirstFailedAt: at, UpdatedAt: at, Deliveries: 1, EndedDelivery: 1,
				LastError: failure}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("NoteFailure wrote %#v, want %#v", got, want)
			}
			holds(t, st, "NoteFailure", want)
		}},
		{"NoteFailure of an open failure, with a far side's error past its bound", func(t *testing.T, st *store.Store) {
			message := failingMessage("LEGION", 41)
			first := opened(t, st, message, 1, at)
			long := "GitHub answered: " + strings.Repeat("rate limit exceeded; ", 200) + "\x00"
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteFailure(ctx, tx, message, 3, long, later)
				must(t, err)
			})
			want := first
			want.UpdatedAt, want.Deliveries, want.EndedDelivery, want.LastError = later, 3, 3, storetext.FarSideError(long)
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("NoteFailure answered %#v, want %#v", got, want)
			}
			holds(t, st, "NoteFailure", want)
		}},
		{"NoteFailure of a given-up record", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteFailure(ctx, tx, failingMessage("LEGION", 41), 1, "a later failure", later)
				must(t, err)
			})
			if !reflect.DeepEqual(got, asAnswered(gave)) {
				t.Fatalf("NoteFailure of a given-up record answered %#v, want the record as it stood, %#v", got, gave)
			}
			holds(t, st, "NoteFailure", gave)
		}},
		{"NoteOpenFailure of a message with no row", func(t *testing.T, st *store.Store) {
			message := failingMessage("LEGION", 41)
			other := opened(t, st, failingMessage("LEGION", 42), 1, at)
			inTx(t, st, func(tx pgx.Tx) {
				got, err := records.NoteOpenFailure(ctx, tx, message, 2, failure, later)
				must(t, err)
				if !reflect.DeepEqual(got, IntakeFailure{}) {
					t.Errorf("NoteOpenFailure of a message with no row answered %#v, want the zero record", got)
				}
				var rows int
				must(t, tx.QueryRow(ctx, `select count(*) from intake_failures`).Scan(&rows))
				if rows != 1 {
					t.Errorf("after NoteOpenFailure of a message with no row the table holds %d rows, want the other message's one", rows)
				}
			})
			holds(t, st, "NoteOpenFailure", other)
		}},
		{"NoteOpenFailure of an open failure", func(t *testing.T, st *store.Store) {
			message := failingMessage("LEGION", 41)
			first := opened(t, st, message, 1, at)
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteOpenFailure(ctx, tx, message, 3, "a later failure", later)
				must(t, err)
			})
			want := first
			want.UpdatedAt, want.Deliveries, want.EndedDelivery, want.LastError = later, 3, 3, "a later failure"
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("NoteOpenFailure answered %#v, want %#v", got, want)
			}
			holds(t, st, "NoteOpenFailure", want)
		}},
		{"NoteOpenFailure of a given-up record", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.NoteOpenFailure(ctx, tx, failingMessage("LEGION", 41), 22, "a later failure", later)
				must(t, err)
			})
			if !reflect.DeepEqual(got, asAnswered(gave)) {
				t.Fatalf("NoteOpenFailure of a given-up record answered %#v, want the record as it stood, %#v", got, gave)
			}
			holds(t, st, "NoteOpenFailure", gave)
		}},
		{"GiveUpIntakeMessage", func(t *testing.T, st *store.Store) {
			first := opened(t, st, failingMessage("LEGION", 41), 21, at)
			const sentence = "delivery 22 did not end in a recorded failure: the daemon stopped or crashed while it ran, or the record of its failure was not written; " + failure
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var ok bool
				var err error
				got, ok, err = records.GiveUpIntakeMessage(ctx, tx, "LEGION", first.ID, GiveUpDidNotEnd, sentence, later)
				must(t, err)
				if !ok {
					t.Fatalf("the give-up of open failure %d gave nothing up", first.ID)
				}
				if _, again, err := records.GiveUpIntakeMessage(ctx, tx, "LEGION", first.ID, GiveUpBound, failure, later); err != nil || again {
					t.Fatalf("a second give-up of %d = %t, %v; want nothing given up twice", first.ID, again, err)
				}
			})
			want := first
			want.GivenUpAt, want.GiveUpReason, want.LastError, want.UpdatedAt = later, GiveUpDidNotEnd, sentence, later
			want.NoticeID = max(got.NoticeID, 1)
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("GiveUpIntakeMessage answered %#v, want %#v", got, want)
			}
			holds(t, st, "GiveUpIntakeMessage", want)
		}},
		{"RecordUndecodable", func(t *testing.T, st *store.Store) {
			message := wholeMessage("LEGION", 41)
			const decode = "Envoy envelope payload is not JSON"
			var got IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var ok bool
				var err error
				got, ok, err = records.RecordUndecodable(ctx, tx, message, 1, decode, at)
				must(t, err)
				if !ok {
					t.Fatalf("RecordUndecodable of a message with no row recorded nothing")
				}
			})
			undecoded := message
			undecoded.EventSource, undecoded.EventID = "", ""
			want := IntakeFailure{ID: got.ID, IntakeMessage: undecoded, FirstFailedAt: at, UpdatedAt: at, Deliveries: 1, EndedDelivery: 1,
				LastError: decode, GivenUpAt: at, GiveUpReason: GiveUpUndecodable, NoticeID: max(got.NoticeID, 1)}
			if !reflect.DeepEqual(got, asAnswered(want)) {
				t.Fatalf("RecordUndecodable answered %#v, want %#v", got, want)
			}
			holds(t, st, "RecordUndecodable", want)
			inTx(t, st, func(tx pgx.Tx) {
				if _, ok, err := records.RecordUndecodable(ctx, tx, message, 2, decode, later); err != nil || ok {
					t.Fatalf("RecordUndecodable of a message it recorded = %t, %v; want nothing recorded again", ok, err)
				}
			})
			holds(t, st, "a second RecordUndecodable", want)
		}},
		{"ClearIntakeFailure", func(t *testing.T, st *store.Store) {
			open := opened(t, st, failingMessage("LEGION", 41), 1, at)
			gave := givenUp(t, st, failingMessage("LEGION", 42))
			inTx(t, st, func(tx pgx.Tx) {
				for _, failure := range []IntakeFailure{open, gave} {
					cleared, err := records.ClearIntakeFailure(ctx, tx, "LEGION", failure.Consumer, failure.StreamSeq, failure.StoredAt)
					must(t, err)
					if cleared != !failure.GivenUp() {
						t.Fatalf("ClearIntakeFailure of record %d (given up %t) cleared %t, want the open failure alone cleared", failure.ID, failure.GivenUp(), cleared)
					}
				}
			})
			if _, found := failureOf(t, st, open.ID); found {
				t.Fatalf("the open failure %d stands after ClearIntakeFailure", open.ID)
			}
			holds(t, st, "ClearIntakeFailure", gave)
		}},
		{"ListPassedFailures", func(t *testing.T, st *store.Store) {
			below := opened(t, st, failingMessage("LEGION", 41), 1, at)
			at42 := opened(t, st, failingMessage("LEGION", 42), 1, later)
			opened(t, st, failingMessage("LEGION", 43), 1, at)
			givenUp(t, st, failingMessage("LEGION", 40))
			var got []OpenFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.ListPassedFailures(ctx, tx, "LEGION", below.Consumer, 42)
				must(t, err)
			})
			want := []OpenFailure{{ID: below.ID, StreamSeq: 41}, {ID: at42.ID, StreamSeq: 42}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("ListPassedFailures through 42 = %#v, want the open failures at or below it in stream order, %#v", got, want)
			}
		}},
		{"SweepPassedFailures", func(t *testing.T, st *store.Store) {
			listed := at.Add(time.Minute)
			passed := opened(t, st, failingMessage("LEGION", 41), 3, at)
			touched := opened(t, st, failingMessage("LEGION", 42), 3, listed.Add(time.Second))
			var got []IntakeFailure
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.SweepPassedFailures(ctx, tx, "LEGION", []int64{passed.ID, touched.ID}, listed, later)
				must(t, err)
			})
			want := passed
			want.GivenUpAt, want.GiveUpReason, want.LastError, want.UpdatedAt = later, GiveUpConsumerMovedPast, ConsumerMovedPastError, later
			if len(got) == 1 && got[0].NoticeID != 0 {
				want.NoticeID = got[0].NoticeID
			}
			if !reflect.DeepEqual(got, []IntakeFailure{asAnswered(want)}) {
				t.Fatalf("SweepPassedFailures answered %#v, want the one record no statement touched since the listing, %#v", got, want)
			}
			holds(t, st, "SweepPassedFailures", want)
			holds(t, st, "SweepPassedFailures", touched)
		}},
		{"OpenIntakeGiveUps", func(t *testing.T, st *store.Store) {
			dispatch := givenUp(t, st, failingMessage("LEGION", 41))
			wake := failingMessage("LEGION", 7)
			wake.Consumer = intakeConsumers("LEGION")[2]
			newest := giveUpAt(t, st, wake, later)
			newer := giveUpAt(t, st, failingMessage("LEGION", 44), at.Add(time.Minute))
			opened(t, st, failingMessage("LEGION", 50), 1, at)
			closed := givenUp(t, st, failingMessage("LEGION", 60))
			inTx(t, st, func(tx pgx.Tx) {
				if ok, err := records.CloseIntakeGiveUp(ctx, tx, "LEGION", closed.ID, IntakeApplied, "operator", later); err != nil || !ok {
					t.Fatalf("close record %d = %t, %v", closed.ID, ok, err)
				}
			})
			var got IntakeGiveUps
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.OpenIntakeGiveUps(ctx, tx, "LEGION", 2)
				must(t, err)
			})
			wantCounts := []IntakeGiveUpCount{{Consumer: dispatch.Consumer, Open: 2, NewestSeq: 44}, {Consumer: wake.Consumer, Open: 1, NewestSeq: 7}}
			if !reflect.DeepEqual(got.Consumers, wantCounts) {
				t.Errorf("OpenIntakeGiveUps counts %#v, want %#v", got.Consumers, wantCounts)
			}
			var ids []int64
			for _, failure := range got.Newest {
				ids = append(ids, failure.ID)
				if failure.Headers != nil || failure.Payload != nil {
					t.Errorf("OpenIntakeGiveUps read the message bytes of record %d, which the state does not show", failure.ID)
				}
			}
			if want := []int64{newest.ID, newer.ID}; !reflect.DeepEqual(ids, want) {
				t.Errorf("OpenIntakeGiveUps lists %v, want the two newest open give-ups %v", ids, want)
			}
			if len(got.Newest) == 2 {
				want := newest
				want.Headers, want.Payload = nil, nil
				if !reflect.DeepEqual(got.Newest[0], want) {
					t.Errorf("OpenIntakeGiveUps lists %#v, want %#v", got.Newest[0], want)
				}
			}
		}},
		{"ClaimIntakeReplay", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var got IntakeReplayClaim
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				got, err = records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, 100, time.Minute, later)
				must(t, err)
			})
			want := gave
			want.ReplayClaimedAt, want.UpdatedAt = later, later
			if !reflect.DeepEqual(got, IntakeReplayClaim{Records: []IntakeFailure{want}}) {
				t.Fatalf("ClaimIntakeReplay answered %#v, want %#v", got, want)
			}
			holds(t, st, "ClaimIntakeReplay", want)
		}},
		{"CloseIntakeGiveUp", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			inTx(t, st, func(tx pgx.Tx) {
				_, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, 100, time.Minute, later)
				must(t, err)
				if ok, err := records.CloseIntakeGiveUp(ctx, tx, "LEGION", gave.ID, IntakeAlreadyApplied, "controller session ses-1", later); err != nil || !ok {
					t.Fatalf("CloseIntakeGiveUp = %t, %v", ok, err)
				}
				if ok, err := records.CloseIntakeGiveUp(ctx, tx, "LEGION", gave.ID, IntakeApplied, "operator", later); err != nil || ok {
					t.Fatalf("a second CloseIntakeGiveUp = %t, %v; want a record a replay closed closed once", ok, err)
				}
			})
			want := gave
			want.ClosedAt, want.ClosedHow, want.ClosedBy, want.UpdatedAt = later, IntakeAlreadyApplied, "controller session ses-1", later
			holds(t, st, "CloseIntakeGiveUp", want)
		}},
		{"FailIntakeReplay", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			inTx(t, st, func(tx pgx.Tx) {
				_, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, 100, time.Minute, later)
				must(t, err)
				if ok, err := records.FailIntakeReplay(ctx, tx, "LEGION", gave.ID, "the handler failed again", later); err != nil || !ok {
					t.Fatalf("FailIntakeReplay = %t, %v", ok, err)
				}
			})
			want := gave
			want.LastError, want.UpdatedAt = "the handler failed again", later
			holds(t, st, "FailIntakeReplay", want)
		}},
		{"DiscardIntakeGiveUps", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var ids []int64
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				ids, err = records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", "the event is of an issue deleted since", time.Minute, later)
				must(t, err)
			})
			if !reflect.DeepEqual(ids, []int64{gave.ID}) {
				t.Fatalf("DiscardIntakeGiveUps answered %v, want [%d]", ids, gave.ID)
			}
			want := gave
			want.ClosedAt, want.ClosedHow, want.ClosedBy, want.UpdatedAt = later, IntakeDiscarded, "operator", later
			want.DiscardedAt, want.DiscardedBy, want.DiscardReason = later, "operator", "the event is of an issue deleted since"
			holds(t, st, "DiscardIntakeGiveUps", want)
		}},
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		{"FollowIntakeDiscard", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			inTx(t, st, func(tx pgx.Tx) {
				_, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{Consumer: gave.Consumer, ThroughSeq: 41}, 100, time.Minute, later)
				must(t, err)
				for _, row := range []struct {
					project string
					closed  bool
				}{{"OTHER", false}, {"LEGION", true}, {"LEGION", false}} {
					if ok, err := records.FollowIntakeDiscard(ctx, tx, row.project, gave.ID, 7, "operator", later); err != nil || ok != row.closed {
						t.Fatalf("FollowIntakeDiscard for %s = %t, %v; want %t", row.project, ok, err, row.closed)
					}
				}
			})
			want := gave
			want.ClosedAt, want.ClosedHow, want.ClosedBy, want.UpdatedAt = later, IntakeDiscarded, "operator", later
			want.DiscardedAt, want.DiscardedBy, want.DiscardReason = later, "operator", "another copy of this message was discarded with give-up 7"
			holds(t, st, "FollowIntakeDiscard", want)
		}},
		{"tellGiveUp", func(t *testing.T, st *store.Store) {
			gave := givenUp(t, st, failingMessage("LEGION", 41))
			var id int64
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				id, err = records.tellGiveUp(ctx, tx, "LEGION-208", gave.ID, later)
				must(t, err)
			})
			notices := intakeNotices(t, st)
			if id != gave.NoticeID || len(notices) != 1 || notices[0].row.ID != id {
				t.Fatalf("tellGiveUp answered row %d for the record that names %d, and the outbox holds %#v, want that one row", id, gave.NoticeID, notices)
			}
			if want := architectGiveUps("LEGION-208", 1, gave); !reflect.DeepEqual(notices[0].notice, want) {
				t.Fatalf("the notice reads %#v, want %#v", notices[0].notice, want)
			}
			holds(t, st, "tellGiveUp", gave)
		}},
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	} {
		t.Run(row.statement, func(t *testing.T) {
			st := migratedStore(t)
			seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
			row.run(t, st)
		})
	}
}

func TestIntakeFailuresReplayClaimsGoStaleAtTheCallersBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	const bound = 15 * time.Minute
	claimed := giveUpAt(t, st, failingMessage("LEGION", 41), at)
	other := giveUpAt(t, st, failingMessage("LEGION", 42), at)

	claim := func(id int64, now time.Time) error {
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: id}, 100, bound, now)
			return err
		})
	}
	must(t, claim(claimed.ID, at))
	if err := claim(claimed.ID, at.Add(bound-time.Second)); !errors.Is(err, ErrIntakeGiveUpBeingReplayed) {
		t.Fatalf("a second claim within the bound = %v, want %v", err, ErrIntakeGiveUpBeingReplayed)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: claimed.ID}, "operator", "not wanted", bound, at.Add(time.Minute)); !errors.Is(err, ErrIntakeGiveUpBeingReplayed) {
			t.Fatalf("a discard of the claimed id = %v, want %v", err, ErrIntakeGiveUpBeingReplayed)
		}
		ids, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{Consumer: claimed.Consumer, ThroughSeq: 50}, "operator", "not wanted", bound, at.Add(time.Minute))
		must(t, err)
		if !reflect.DeepEqual(ids, []int64{other.ID}) {
			t.Fatalf("a bulk discard closed %v, want the unclaimed record %d alone", ids, other.ID)
		}
	})
	if err := claim(claimed.ID, at.Add(bound+time.Second)); err != nil {
		t.Fatalf("a claim past the bound of a stale claim = %v, want it taken", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if ok, err := records.FailIntakeReplay(ctx, tx, "LEGION", claimed.ID, "still failing", at.Add(bound+2*time.Second)); err != nil || !ok {
			t.Fatalf("FailIntakeReplay = %t, %v", ok, err)
		}
	})
	if err := claim(claimed.ID, at.Add(bound+3*time.Second)); err != nil {
		t.Fatalf("a claim after a failed replay gave the claim back = %v, want it taken", err)
	}
}

func TestIntakeFailuresDiscardClosesAnOpenRecordAndRefusesAClosedOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	discardAt, replayAt := at.Add(time.Minute), at.Add(2*time.Minute)
	const reason = "the issue was deleted"
	gave := giveUpAt(t, st, failingMessage("LEGION", 41), at)
	var open IntakeFailure
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		open, err = records.NoteFailure(ctx, tx, failingMessage("LEGION", 42), 1, "the handler failed", at)
		must(t, err)
	})

	closedAs := func(err error, how IntakeClosedHow, when time.Time) bool {
		var closed *IntakeGiveUpClosedError
		return errors.As(err, &closed) && closed.ID == gave.ID && closed.How == how && closed.At.Equal(when) &&
			strings.Contains(err.Error(), string(how)) && strings.Contains(err.Error(), when.Format(time.RFC3339))
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", "", time.Minute, discardAt); err == nil {
			t.Fatalf("a discard with no reason was taken")
		}
		for _, selector := range []IntakeSelector{{ID: open.ID}, {ID: gave.ID + open.ID + 100}} {
			if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", selector, "operator", reason, time.Minute, discardAt); !errors.Is(err, ErrIntakeGiveUpNotFound) {
				t.Fatalf("a discard of %#v = %v, want %v: an open failure is no give-up", selector, err, ErrIntakeGiveUpNotFound)
			}
			if _, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", selector, 100, time.Minute, discardAt); !errors.Is(err, ErrIntakeGiveUpNotFound) {
				t.Fatalf("a replay of %#v = %v, want %v", selector, err, ErrIntakeGiveUpNotFound)
			}
		}
		ids, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", reason, time.Minute, discardAt)
		must(t, err)
		if !reflect.DeepEqual(ids, []int64{gave.ID}) {
			t.Fatalf("the discard closed %v, want [%d]", ids, gave.ID)
		}
		if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", reason, time.Minute, replayAt); !closedAs(err, IntakeDiscarded, discardAt) {
			t.Fatalf("a second discard = %v, want it refused as discarded at %s", err, discardAt)
		}
		bulk, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{Consumer: gave.Consumer, ThroughSeq: 100}, 100, time.Minute, replayAt)
		must(t, err)
		if len(bulk.Records) != 0 || bulk.Unclaimed != 0 {
			t.Fatalf("a bulk replay took %#v, want no discarded record", bulk)
		}
		one, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, 100, time.Minute, replayAt)
		must(t, err)
		if len(one.Records) != 1 || one.Records[0].ID != gave.ID {
			t.Fatalf("a replay of the discarded record by its id took %#v, want it", one)
		}
		if ok, err := records.CloseIntakeGiveUp(ctx, tx, "LEGION", gave.ID, IntakeApplied, "operator", replayAt); err != nil || !ok {
			t.Fatalf("the replay's close of the discarded record = %t, %v", ok, err)
		}
	})
	want := gave
	want.ClosedAt, want.ClosedHow, want.ClosedBy, want.UpdatedAt = replayAt, IntakeApplied, "operator", replayAt
	want.DiscardedAt, want.DiscardedBy, want.DiscardReason = discardAt, "operator", reason
	holds(t, st, "the replay of a discarded record", want)
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, 100, time.Minute, replayAt.Add(time.Minute)); !closedAs(err, IntakeApplied, replayAt) {
			t.Fatalf("a replay of a replayed record = %v, want it refused as applied at %s", err, replayAt)
		}
		if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", reason, time.Minute, replayAt.Add(time.Minute)); !closedAs(err, IntakeApplied, replayAt) {
			t.Fatalf("a discard of a replayed record = %v, want it refused as applied at %s", err, replayAt)
		}
	})
}

func TestAnEventEndsByItsMarkOrByADiscardOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	gave := giveUpAt(t, st, failingMessage("LEGION", 41), at)
	inTx(t, st, func(tx pgx.Tx) {
		wantEnd := func(when string, marked bool, own int64) {
			t.Helper()
			for project, want := range map[string]int64{"LEGION": own, "OTHER": 0} {
				processed, discarded, err := records.EventEnd(ctx, tx, project, []string{"another-consumer", gave.Consumer}, gave.EventSource, gave.EventID)
				must(t, err)
				if processed != marked || discarded != want {
					t.Errorf("%s the event is processed for %s: %t, and discarded with give-up %d; want %t and %d", when, project, processed, discarded, marked, want)
				}
			}
			for source, id := range map[string]string{gave.EventSource: "another-event", "another-source": gave.EventID} {
				if processed, discarded, err := records.EventEnd(ctx, tx, "LEGION", []string{gave.Consumer}, source, id); err != nil || processed || discarded != 0 {
					t.Errorf("%s the event %s of %s is processed: %t, discarded with %d, %v; want it open", when, id, source, processed, discarded, err)
				}
			}
		}
		wantEnd("with an open give-up", false, 0)
		_, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: gave.ID}, "operator", "nobody waits for it", time.Minute, at)
		must(t, err)
		wantEnd("after LEGION's discard", false, gave.ID)
		_, err = records.MarkProcessed(ctx, tx, gave.EventSource, gave.EventID)
		must(t, err)
		wantEnd("after its mark", true, 0)
		must(t, records.ForgetProcessed(ctx, tx, gave.EventSource, gave.EventID))
		_, err = records.CloseIntakeGiveUp(ctx, tx, "LEGION", gave.ID, IntakeApplied, "operator", at)
		must(t, err)
		wantEnd("after a replay that left no mark", false, 0)
	})
}

func TestTheReadOfADiscardReadsNoGiveUpOfAnotherConsumer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	for _, statement := range []string{
		`insert into intake_failures (project, consumer, subject, stream_seq, stored_at, payload, event_source, event_id, first_failed_at, updated_at,
			deliveries, given_up_at, give_up_reason, closed_at, closed_how, closed_by, discarded_at, discarded_by, discard_reason)
			select 'LEGION', case when n <= 3 then 'legion-go-LEGION-wake' else 'legion-go-LEGION-dispatch' end, 'a.subject', n, now(), 'x', 'envoy', 'event-' || n,
			now(), now(), 21, now(), 'bound', now(), 'discarded', 'the operator', now(), 'the operator', 'nobody waits for it' from generate_series(1, 5000) n`,
		`analyze intake_failures`,
	} {
		_, err := st.Pool().Exec(ctx, statement)
		must(t, err)
	}
	readers := []string{"legion-go-LEGION-wake", "legion-go-LEGION-wake-project"}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, "set local plan_cache_mode = auto")
		must(t, err)
		for range 10 {
			if processed, discarded, err := NewStore().EventEnd(ctx, tx, "LEGION", readers, "envoy", "a new wake"); err != nil || processed || discarded != 0 {
				t.Fatalf("a new wake is processed: %t, discarded with %d, %v; want it open", processed, discarded, err)
			}
		}
		var generic, custom int64
		must(t, tx.QueryRow(ctx, `select coalesce(sum(generic_plans), 0), coalesce(sum(custom_plans), 0) from pg_prepared_statements
			where position($1 in statement) > 0`, "from intake_failures").Scan(&generic, &custom))
		if generic != 0 || custom != 10 {
			t.Fatalf("ten reads took %d generic plans and %d custom ones, want each planned for its consumers", generic, custom)
		}

		meter := pgplan.New(t, "intake_failures")
		if processed, discarded, err := NewStore().EventEnd(ctx, meter.Tx(tx), "LEGION", readers, "envoy", "event-2"); err != nil || processed || discarded == 0 {
			t.Fatalf("the discarded wake is processed: %t, discarded with %d, %v; want its discard", processed, discarded, err)
		}
		if _, _, err := NewStore().EventEnd(ctx, meter.Tx(tx), "LEGION", readers, "envoy", "a new wake"); err != nil {
			t.Fatal(err)
		}
		read := 0
		for _, statement := range meter.Statements() {
			for _, measured := range statement.Measured {
				if measured.Form != pgplan.Custom {
					continue
				}
				read++
				if scans := pgplan.SeqScans(t, measured.Plan, "intake_failures"); len(scans) != 0 || measured.RowsRead > 3 {
					t.Errorf("the read of a discard reads %d give-ups, want at most the 3 of its readers:\n%s", measured.RowsRead, pgplan.Outline(t, measured.Plan))
				}
			}
		}
		if read != 2 {
			t.Errorf("measured %d custom plans, want one of each read", read)
		}
	})
}

func TestIntakeFailuresBulkSelectorTakesAConsumersOpenRecordsInStreamOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	var bySeq []IntakeFailure
	for _, seq := range []uint64{44, 41, 43, 42} {
		bySeq = append(bySeq, giveUpAt(t, st, failingMessage("LEGION", seq), at))
	}
	giveUpAt(t, st, failingMessage("LEGION", 90), at)
	wake := failingMessage("LEGION", 10)
	wake.Consumer = intakeConsumers("LEGION")[2]
	giveUpAt(t, st, wake, at)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.NoteFailure(ctx, tx, failingMessage("LEGION", 40), 1, "the handler failed", at)
		must(t, err)
	})

	var claim IntakeReplayClaim
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		claim, err = records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{Consumer: bySeq[0].Consumer, ThroughSeq: 44}, 3, time.Minute, at)
		must(t, err)
	})
	var seqs []uint64
	for _, record := range claim.Records {
		seqs = append(seqs, record.StreamSeq)
	}
	if !reflect.DeepEqual(seqs, []uint64{41, 42, 43}) || claim.Unclaimed != 1 {
		t.Fatalf("a bulk claim of three through 44 took the sequences %v and left %d, want [41 42 43] and 1", seqs, claim.Unclaimed)
	}
}

func TestOpenIntakeFailuresMoveToTheConsumerThatTakesTheirSubjects(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	const from, to, subject = "legion-go-LEGION-dispatch", "legion-go-LEGION-project", "notifications.dispatch.project.ACME.project.updated"
	message := func(consumer string, seq uint64) IntakeMessage {
		message := failingMessage("LEGION", seq)
		message.Consumer, message.Subject = consumer, subject
		return message
	}
	note := func(message IntakeMessage) IntakeFailure {
		return noteFailureAt(t, st, message, 1, "the read failed", at)
	}
	moved, both, givenUp := note(message(from, 41)), note(message(from, 42)), note(message(from, 43))
	held := noteFailureAt(t, st, message(to, 42), 3, "the read failed again", at)
	gaveUp := giveUpAt(t, st, message(to, 43), at)
	outside := note(func() IntakeMessage {
		message := message(from, 44)
		message.Subject = "notifications.dispatch.issue.ACME-1.issue.updated"
		return message
	}())

	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().MoveOpenIntakeFailures(context.Background(), tx, "LEGION", from, to,
			`^notifications\.dispatch\.project\.[^.]+\.project\.updated$`))
	})

	moved.Consumer = to
	for _, want := range []IntakeFailure{moved, both, givenUp, held, gaveUp, outside} {
		holds(t, st, "MoveOpenIntakeFailures", want)
	}
}

// A stream made again numbers its messages from 1, so an open failure of the earlier stream can stand
// at the sequence of a current message. The time the stream stored each message keeps their records
// apart: a move takes both, what happens to the current message leaves the earlier record as it was,
// and the sweep gives the earlier one up once the consumer is past its sequence.
func TestAFailureOfAnEarlierStreamStaysApartFromTheMessageNowAtItsSequence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	later := at.Add(time.Minute)
	const from, to, subject = "legion-go-LEGION-dispatch", "legion-go-LEGION-project", "notifications.dispatch.project.ACME.project.updated"
	const seq, heldSeq = 41, 42
	of := func(consumer string, seq uint64, stored time.Time, event string) IntakeMessage {
		message := failingMessage("LEGION", seq)
		message.Consumer, message.Subject, message.StoredAt, message.EventID = consumer, subject, stored, event
		message.Payload = []byte(event)
		return message
	}
	remade := at.Add(-time.Hour)
	earlier := noteFailureAt(t, st, of(from, seq, remade.Add(-time.Hour), "dispatch-1"), 3, "the read failed", at)
	current := noteFailureAt(t, st, of(from, seq, remade.Add(time.Minute), "dispatch-2"), 1, "the read failed", at)
	earlierHeld := noteFailureAt(t, st, of(to, heldSeq, remade.Add(-time.Hour), "dispatch-3"), 3, "the read failed", at)
	currentMoved := noteFailureAt(t, st, of(from, heldSeq, remade.Add(time.Minute), "dispatch-4"), 1, "the read failed", at)
	streamOf := func(id int64) (created *time.Time) {
		must(t, st.Pool().QueryRow(ctx, `select stream_created from intake_failures where id = $1`, id).Scan(&created))
		return created
	}
	oldStream := remade.Add(-72 * time.Hour)
	if _, err := st.Pool().Exec(ctx, `update intake_failures set stream_created = $2 where id = $1`, earlier.ID, oldStream); err != nil {
		t.Fatal(err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.MoveOpenIntakeFailures(ctx, tx, "LEGION", from, to, `^notifications\.dispatch\.project\.[^.]+\.project\.updated$`))
	})
	earlier.Consumer, current.Consumer, currentMoved.Consumer = to, to, to
	for _, want := range []IntakeFailure{earlier, current, earlierHeld, currentMoved} {
		holds(t, st, "MoveOpenIntakeFailures", want)
	}
	if created := streamOf(earlier.ID); created == nil || !created.Equal(oldStream) {
		t.Errorf("the move left the earlier record's stream_created at %v, want %s", created, oldStream)
	}

	inTx(t, st, func(tx pgx.Tx) {
		again, err := records.NoteRedelivery(ctx, tx, current.IntakeMessage, 2, later)
		must(t, err)
		if again.ID != current.ID || again.EndedDelivery != current.EndedDelivery {
			t.Errorf("the current message's redelivery read record %+v, want its own, %d", again, current.ID)
		}
	})
	holds(t, st, "the current message's redelivery", earlier)
	inTx(t, st, func(tx pgx.Tx) {
		for _, cleared := range []struct {
			message IntakeMessage
			want    bool
		}{{current.IntakeMessage, true}, {current.IntakeMessage, false}, {currentMoved.IntakeMessage, true}} {
			got, err := records.ClearIntakeFailure(ctx, tx, "LEGION", to, cleared.message.StreamSeq, cleared.message.StoredAt)
			must(t, err)
			if got != cleared.want {
				t.Errorf("the clear of the current message %d = %t, want %t", cleared.message.StreamSeq, got, cleared.want)
			}
		}
	})
	for _, gone := range []IntakeFailure{current, currentMoved} {
		if left, found := failureOf(t, st, gone.ID); found {
			t.Errorf("the current message's cleared record stands: %#v", left)
		}
	}
	holds(t, st, "the clear of the current messages", earlier)
	holds(t, st, "the clear of the current messages", earlierHeld)

	inTx(t, st, func(tx pgx.Tx) {
		passed, err := records.ListPassedFailures(ctx, tx, "LEGION", to, heldSeq)
		must(t, err)
		if want := []OpenFailure{{earlier.ID, seq}, {earlierHeld.ID, heldSeq}}; !reflect.DeepEqual(passed, want) {
			t.Fatalf("the open failures through %d are %+v, want the earlier stream's, %+v", heldSeq, passed, want)
		}
		given, err := records.SweepPassedFailures(ctx, tx, "LEGION", []int64{earlier.ID, earlierHeld.ID}, later, later)
		must(t, err)
		if len(given) != 2 || given[0].GiveUpReason != GiveUpConsumerMovedPast || given[1].GiveUpReason != GiveUpConsumerMovedPast {
			t.Errorf("the sweep gave up %+v, want both of the earlier stream's as moved past", given)
		}
	})
}

func TestAClearWithNoOpenFailureSendsNoDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	open := noteFailureAt(t, st, failingMessage("LEGION", 41), 1, "the handler failed", at)
	gave := giveUpAt(t, st, failingMessage("LEGION", 42), at)
	theirs := noteFailureAt(t, st, failingMessage("OTHER", 43), 1, "the handler failed", at)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `create function refuse_deletes() returns trigger language plpgsql as $$
			begin raise exception 'a delete reached intake_failures'; end $$;
			create trigger refuse_deletes before delete on intake_failures for each statement execute function refuse_deletes()`)
		must(t, err)
	})
	clearOf := func(message IntakeMessage) (bool, error) {
		cleared := false
		err := store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			cleared, err = records.ClearIntakeFailure(ctx, tx, "LEGION", message.Consumer, message.StreamSeq, message.StoredAt)
			return err
		})
		return cleared, err
	}

	for name, message := range map[string]IntakeMessage{
		"a message with no record":         failingMessage("LEGION", 44),
		"a message given up":               gave.IntakeMessage,
		"another project's open failure":   theirs.IntakeMessage,
		"a message stored at another time": {Consumer: open.Consumer, StreamSeq: open.StreamSeq, StoredAt: open.StoredAt.Add(time.Second)},
	} {
		if cleared, err := clearOf(message); err != nil || cleared {
			t.Errorf("the clear of %s = %t, %v; want nothing cleared and no delete sent", name, cleared, err)
		}
	}
	if cleared, err := clearOf(open.IntakeMessage); err == nil || !strings.Contains(err.Error(), "a delete reached intake_failures") {
		t.Errorf("control: the clear of an open failure = %t, %v; want its delete refused", cleared, err)
	}
}

func TestIntakeFailuresOfAnotherProjectAreNeitherReadNorWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	theirs := giveUpAt(t, st, failingMessage("OTHER", 41), at)
	open := noteFailureAt(t, st, failingMessage("OTHER", 42), 1, "the handler failed", at)

	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: theirs.ID}, 100, time.Minute, later); !errors.Is(err, ErrIntakeGiveUpNotFound) {
			t.Errorf("LEGION's replay of OTHER's record = %v, want %v", err, ErrIntakeGiveUpNotFound)
		}
		if _, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{ID: theirs.ID}, "operator", "not ours", time.Minute, later); !errors.Is(err, ErrIntakeGiveUpNotFound) {
			t.Errorf("LEGION's discard of OTHER's record = %v, want %v", err, ErrIntakeGiveUpNotFound)
		}
		if ids, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", IntakeSelector{Consumer: theirs.Consumer, ThroughSeq: 100}, "operator", "not ours", time.Minute, later); err != nil || len(ids) != 0 {
			t.Errorf("LEGION's bulk discard of OTHER's consumer = %v, %v; want nothing closed", ids, err)
		}
		if ok, err := records.CloseIntakeGiveUp(ctx, tx, "LEGION", theirs.ID, IntakeApplied, "operator", later); err != nil || ok {
			t.Errorf("LEGION's close of OTHER's record = %t, %v; want nothing closed", ok, err)
		}
		if ok, err := records.FailIntakeReplay(ctx, tx, "LEGION", theirs.ID, "not ours", later); err != nil || ok {
			t.Errorf("LEGION's failed replay of OTHER's record = %t, %v; want nothing written", ok, err)
		}
		if listed, err := records.ListPassedFailures(ctx, tx, "LEGION", open.Consumer, 100); err != nil || len(listed) != 0 {
			t.Errorf("LEGION's list of OTHER's consumer = %v, %v; want none", listed, err)
		}
		if swept, err := records.SweepPassedFailures(ctx, tx, "LEGION", []int64{open.ID}, later, later); err != nil || len(swept) != 0 {
			t.Errorf("LEGION's sweep of OTHER's open failure = %v, %v; want none given up", swept, err)
		}
		if _, ok, err := records.GiveUpIntakeMessage(ctx, tx, "LEGION", open.ID, GiveUpBound, "not ours", later); err != nil || ok {
			t.Errorf("LEGION's give-up of OTHER's open failure = %t, %v; want nothing given up", ok, err)
		}
		if cleared, err := records.ClearIntakeFailure(ctx, tx, "LEGION", open.Consumer, open.StreamSeq, open.StoredAt); err != nil || cleared {
			t.Errorf("LEGION's clear of OTHER's open failure = %t, %v; want nothing cleared", cleared, err)
		}
		ours := open.IntakeMessage
		ours.Project = "LEGION"
		if noted, err := records.NoteOpenFailure(ctx, tx, ours, 2, "not ours", later); err != nil || !reflect.DeepEqual(noted, IntakeFailure{}) {
			t.Errorf("LEGION's later failure of OTHER's message = %#v, %v; want nothing noted", noted, err)
		}
		giveUps, err := records.OpenIntakeGiveUps(ctx, tx, "LEGION", 50)
		must(t, err)
		if len(giveUps.Consumers) != 0 || len(giveUps.Newest) != 0 {
			t.Errorf("LEGION's state counts %#v, want none of OTHER's", giveUps)
		}
	})
	holds(t, st, "LEGION's statements", theirs)
	holds(t, st, "LEGION's statements", open)
}

func TestIntakeFailuresSelectorNamesExactlyOneForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		selector IntakeSelector
		valid    bool
	}{
		{IntakeSelector{ID: 41}, true},
		{IntakeSelector{Consumer: "legion-go-LEGION-dispatch", ThroughSeq: 1}, true},
		{IntakeSelector{}, false},
		{IntakeSelector{ID: 41, Consumer: "legion-go-LEGION-dispatch", ThroughSeq: 1}, false},
		{IntakeSelector{ID: -1}, false},
		{IntakeSelector{Consumer: "legion-go-LEGION-dispatch"}, false},
		{IntakeSelector{ThroughSeq: 5}, false},
		{IntakeSelector{ID: 41, ThroughSeq: 5}, false},
	} {
		if err := tc.selector.Validate(); (err == nil) != tc.valid {
			t.Errorf("Validate(%#v) = %v, want valid %t", tc.selector, err, tc.valid)
		}
	}
}

func TestIntakeFailuresKeepTheHeaderBlockInTheNATSForm(t *testing.T) {
	t.Parallel()
	got := IntakeHeaders(map[string][]string{"Nats-Msg-Id": {"dispatch-\x00\xff"}, "B": {"2", "1"}, "A": {"x"}})
	want := "NATS/1.0\r\nA: x\r\nB: 2\r\nB: 1\r\nNats-Msg-Id: dispatch-\x00\xff\r\n\r\n"
	if string(got) != want {
		t.Errorf("IntakeHeaders = %q, want %q", got, want)
	}
	if got := IntakeHeaders(nil); got != nil {
		t.Errorf("IntakeHeaders of no header = %q, want nil, which the column keeps as null", got)
	}
}
