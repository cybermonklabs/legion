package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func unseenAt(seq uint64) *Position { return &Position{seq, "l", 10 * seq} }

func TestOnlyTheNewestWithheldCopyAboveThePlaceIsNoted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record MailboxNumbers
		write  bool
	}{
		{"the_first_one", MailboxNumbers{Place: *unseenAt(4)}, true},
		{"above_a_lower_one", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(6)}, true},
		{"the_same_again", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(8)}, false},
		{"below_a_higher_one", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(9)}, false},
		{"at_the_place", MailboxNumbers{Place: *unseenAt(8)}, false},
		{"below_the_place", MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(3)}, false},
		{"below_the_place_of_others_alone", MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(10)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, want := tc.record, tc.record
			if tc.write {
				want.WithheldNewest = unseenAt(8)
			}
			got, write := NoteWithheld(tc.record, *unseenAt(8))
			if write != tc.write || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, write %v, want %+v", got, write, want)
			}
			if !reflect.DeepEqual(tc.record, before) {
				t.Fatalf("the record that was read has changed to %+v", tc.record)
			}
		})
	}
}

func TestAPassedCopyThatWasWithheldIsRemembered(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record MailboxNumbers
		place  uint64
		others bool
		want   MailboxNumbers
	}{
		{"passed", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(8)}, 10, false,
			MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(8)}},
		{"at_the_place", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(8)}, 8, false,
			MailboxNumbers{Place: *unseenAt(8), PassedUnseen: unseenAt(8)}},
		{"above_the_place", MailboxNumbers{Place: *unseenAt(4), WithheldNewest: unseenAt(8)}, 7, false,
			MailboxNumbers{Place: *unseenAt(7), WithheldNewest: unseenAt(8)}},
		{"above_an_older_one", MailboxNumbers{Place: *unseenAt(4), PassedUnseen: unseenAt(3), WithheldNewest: unseenAt(8)}, 10, false,
			MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(8)}},
		{"none_withheld", MailboxNumbers{Place: *unseenAt(4), PassedUnseen: unseenAt(3)}, 10, false,
			MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(3)}},
		{"a_lower_place", MailboxNumbers{Place: *unseenAt(9), WithheldNewest: unseenAt(10)}, 7, false,
			MailboxNumbers{Place: *unseenAt(9), WithheldNewest: unseenAt(10)}},
		{"by_the_first_other_reader", MailboxNumbers{Place: *unseenAt(4), PassedUnseen: unseenAt(3), WithheldNewest: unseenAt(8)}, 10, true,
			MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(10), PassedUnseen: unseenAt(3), OthersPassedUnseen: unseenAt(8)}},
		{"above_the_place_of_others", MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(5), WithheldNewest: unseenAt(8)}, 7, true,
			MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(7), WithheldNewest: unseenAt(8)}},
		// Others have read 8 already. Only the session itself, which came back, could not see it.
		{"that_others_had_passed_before", MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(9), WithheldNewest: unseenAt(8)}, 12, true,
			MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(12), WithheldNewest: unseenAt(8)}},
		{"a_lower_place_of_others", MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(9)}, 7, true,
			MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(9)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.record
			if got := MovePlace(tc.record, *unseenAt(tc.place), tc.others); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(tc.record, before) {
				t.Fatalf("the record that was read has changed to %+v", tc.record)
			}
		})
	}
}

func TestARefusedNumberGoesOnceThePlaceHasPassedIt(t *testing.T) {
	refused := []RefusalReservation{{Seq: 9, Notice: "nine"}, {Seq: 6, Notice: "six", Told: true}, {Seq: 12, Notice: "twelve", Told: true}, {Seq: 10, Notice: "ten"}}
	read := slices.Clone(refused)
	for _, others := range []bool{false, true} {
		record := MailboxNumbers{Place: *unseenAt(4), Refused: refused}
		for _, tc := range []struct {
			place uint64
			want  []RefusalReservation
		}{
			{5, read},
			{9, []RefusalReservation{{Seq: 12, Notice: "twelve", Told: true}, {Seq: 10, Notice: "ten"}}},
			{12, nil},
		} {
			if got := MovePlace(record, *unseenAt(tc.place), others); !slices.Equal(got.Refused, tc.want) {
				t.Fatalf("others %v, place %d: %+v, want %+v", others, tc.place, got.Refused, tc.want)
			}
		}
	}
	if !slices.Equal(refused, read) {
		t.Fatalf("the record that was read has changed to %+v", refused)
	}
}

func TestTheFirstReaderIsToldWhatTheSessionCouldNotSee(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts UnseenFacts
		want  []uint64
		known bool
	}{
		{"the_first_reader", UnseenFacts{Record: MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(8)}}, []uint64{8}, true},
		{"the_session_itself", UnseenFacts{Own: true, Record: MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(8)}}, nil, true},
		{"the_session_itself_after_others", UnseenFacts{Own: true, Record: MailboxNumbers{Place: *unseenAt(10), OthersPlace: *unseenAt(12), OthersPassedUnseen: unseenAt(11)}}, nil, true},
		{"nothing_unseen", UnseenFacts{Record: MailboxNumbers{Place: *unseenAt(10), OthersPlace: *unseenAt(12)}}, nil, true},
		{"after_the_first_receipt_of_others", UnseenFacts{Record: MovePlace(MailboxNumbers{Place: *unseenAt(10), PassedUnseen: unseenAt(8)}, *unseenAt(10), true)}, nil, true},
		{"passed_after_the_session_came_back", UnseenFacts{Record: MailboxNumbers{Place: *unseenAt(10), OthersPlace: *unseenAt(6), PassedUnseen: unseenAt(8)}}, []uint64{8}, true},
		{"a_later_reader_who_sees_it", UnseenFacts{SeesOthers: "allow", Record: MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(12), OthersPassedUnseen: unseenAt(11)}}, []uint64{11}, true},
		{"a_later_reader_who_does_not", UnseenFacts{SeesOthers: "deny", Record: MailboxNumbers{Place: *unseenAt(4), OthersPlace: *unseenAt(12), OthersPassedUnseen: unseenAt(11)}}, nil, true},
		{"a_later_reader_before_the_copy_is_read", UnseenFacts{Record: MailboxNumbers{Place: *unseenAt(10), OthersPlace: *unseenAt(6), PassedUnseen: unseenAt(8), OthersPassedUnseen: unseenAt(5)}}, nil, false},
		{"both", UnseenFacts{SeesOthers: "allow", Record: MailboxNumbers{Place: *unseenAt(10), OthersPlace: *unseenAt(6), PassedUnseen: unseenAt(8), OthersPassedUnseen: unseenAt(5)}}, []uint64{5, 8}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, known := UnseenLosses(tc.facts)
			if known != tc.known || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, known %v, want %v, %v", got, known, tc.want, tc.known)
			}
		})
	}
}
