package mailrules

import (
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func placeAt(seq uint64) Position { return Position{seq, "l", 10 * seq} }

func TestAPageAddsTheCopiesThatItHidAsRanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		place, others uint64
		stands        []NumberRange
		hidden, seen  []uint64
		want          []NumberRange
	}{
		{"the_first_one", 4, 0, nil, []uint64{8}, nil, []NumberRange{{8, 8}}},
		{"without_a_seen_one_between_them", 4, 0, nil, []uint64{6, 8}, []uint64{5, 9}, []NumberRange{{6, 8}}},
		{"with_a_seen_one_between_them", 4, 0, nil, []uint64{6, 8, 9}, []uint64{7}, []NumberRange{{6, 6}, {8, 9}}},
		{"above_a_lower_range", 4, 0, []NumberRange{{6, 6}}, []uint64{8}, []uint64{7}, []NumberRange{{6, 6}, {8, 8}}},
		{"below_a_higher_range", 4, 0, []NumberRange{{8, 8}}, []uint64{6}, nil, []NumberRange{{6, 6}, {8, 8}}},
		{"next_to_a_range", 4, 0, []NumberRange{{6, 6}}, []uint64{7}, nil, []NumberRange{{6, 7}}},
		{"of_two_ranges_with_other_rights", 4, 0, []NumberRange{{6, 6}, {8, 8}}, []uint64{6, 7, 8}, nil, []NumberRange{{6, 8}}},
		{"the_same_again", 4, 0, []NumberRange{{8, 8}}, []uint64{8}, nil, []NumberRange{{8, 8}}},
		{"inside_a_range", 4, 0, []NumberRange{{6, 9}}, []uint64{7}, []uint64{6, 8}, []NumberRange{{6, 9}}},
		{"at_the_place", 8, 0, nil, []uint64{8}, nil, nil},
		{"below_and_above_the_place", 6, 0, nil, []uint64{5, 8}, nil, []NumberRange{{8, 8}}},
		{"below_the_place_of_others_alone", 4, 10, nil, []uint64{8}, nil, []NumberRange{{8, 8}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := MailboxNumbers{Place: placeAt(tc.place), OthersPlace: placeAt(tc.others), Withheld: slices.Clone(tc.stands)}
			want := record
			want.Withheld = tc.want
			got, write := NoteWithheld(record, tc.hidden, tc.seen)
			if write == slices.Equal(tc.stands, tc.want) || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, write %v, want %+v", got, write, want)
			}
			if !slices.Equal(record.Withheld, tc.stands) {
				t.Fatalf("the record that was read has changed to %+v", record)
			}
		})
	}
}

func TestOneRangeTooManyJoinsTheTwoLowestAndForgetsNone(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{Place: placeAt(4)}
	var hidden, seen []uint64
	for number := uint64(10); number <= 74; number += 2 {
		hidden, seen = append(hidden, number), append(seen, number+1)
	}
	record, write := NoteWithheld(record, hidden[:32], seen)
	if !write || len(record.Withheld) != 32 || record.Withheld[0] != (NumberRange{10, 10}) {
		t.Fatalf("32 ranges have room: %v", record.Withheld)
	}
	full, write := NoteWithheld(record, hidden[32:], seen[32:])
	if !write || len(full.Withheld) != 32 || full.Withheld[0] != (NumberRange{10, 12}) || full.Withheld[31] != (NumberRange{74, 74}) {
		t.Fatalf("got %v", full.Withheld)
	}
	if again, write := NoteWithheld(full, hidden, seen); write || !slices.Equal(again.Withheld, full.Withheld) {
		t.Fatalf("the same pages wrote again: %v", again.Withheld)
	}
	for _, by := range []string{"", "n"} {
		moved := MovePlace(full, placeAt(11), by)
		unseen := moved.PassedUnseen
		if by != "" {
			unseen = moved.OthersPassedUnseen
		}
		if unseen == nil || *unseen != (UnseenCopy{Seq: 11, By: by}) {
			t.Fatalf("by %q: a place inside a range is the unseen number, got %+v", by, unseen)
		}
		if first := moved.Withheld[0]; by == "" && first != (NumberRange{12, 12}) || by != "" && first != full.Withheld[0] {
			t.Fatalf("by %q: left %v", by, moved.Withheld)
		}
	}
}

func TestAPassedCopyThatWasWithheldIsRemembered(t *testing.T) {
	t.Parallel()
	ranges := []NumberRange{{6, 6}, {8, 9}, {12, 12}}
	for _, tc := range []struct {
		name   string
		record MailboxNumbers
		place  uint64
		by     string
		want   MailboxNumbers
	}{
		{"below_a_part_of_the_page", MailboxNumbers{Place: placeAt(4), Withheld: ranges}, 7, "",
			MailboxNumbers{Place: placeAt(7), Withheld: ranges[1:], PassedUnseen: &UnseenCopy{Seq: 6}}},
		{"the_highest_of_two", MailboxNumbers{Place: placeAt(4), Withheld: ranges}, 10, "",
			MailboxNumbers{Place: placeAt(10), Withheld: ranges[2:], PassedUnseen: &UnseenCopy{Seq: 9}}},
		{"at_the_place", MailboxNumbers{Place: placeAt(4), Withheld: ranges[:1]}, 6, "",
			MailboxNumbers{Place: placeAt(6), PassedUnseen: &UnseenCopy{Seq: 6}}},
		{"inside_a_range", MailboxNumbers{Place: placeAt(7), Withheld: ranges[1:]}, 8, "",
			MailboxNumbers{Place: placeAt(8), Withheld: []NumberRange{{9, 9}, {12, 12}}, PassedUnseen: &UnseenCopy{Seq: 8}}},
		{"above_the_place", MailboxNumbers{Place: placeAt(4), Withheld: ranges}, 5, "",
			MailboxNumbers{Place: placeAt(5), Withheld: ranges}},
		{"above_an_older_one_that_was_told", MailboxNumbers{Place: placeAt(4), PassedUnseen: &UnseenCopy{Seq: 3, Told: true}, Withheld: ranges[:1]}, 7, "",
			MailboxNumbers{Place: placeAt(7), PassedUnseen: &UnseenCopy{Seq: 6}}},
		{"none_withheld", MailboxNumbers{Place: placeAt(4), PassedUnseen: &UnseenCopy{Seq: 3, Told: true}}, 10, "",
			MailboxNumbers{Place: placeAt(10), PassedUnseen: &UnseenCopy{Seq: 3, Told: true}}},
		{"a_lower_place", MailboxNumbers{Place: placeAt(7), Withheld: ranges[1:]}, 6, "",
			MailboxNumbers{Place: placeAt(7), Withheld: ranges[1:]}},
		{"by_the_first_other_reader", MailboxNumbers{Place: placeAt(4), PassedUnseen: &UnseenCopy{Seq: 3}, Withheld: ranges}, 10, "n",
			MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), Withheld: ranges, PassedUnseen: &UnseenCopy{Seq: 3}, OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n"}}},
		{"by_the_next_reader", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), Withheld: ranges, OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n", Told: true}}, 12, "m",
			MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(12), Withheld: ranges, OthersPassedUnseen: &UnseenCopy{Seq: 12, By: "m"}}},
		{"that_others_had_passed_before", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), Withheld: ranges[:2], OthersPassedUnseen: &UnseenCopy{Seq: 10, By: "n"}}, 12, "m",
			MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(12), Withheld: ranges[:2], OthersPassedUnseen: &UnseenCopy{Seq: 10, By: "n"}}},
		{"that_the_session_itself_had_passed", MailboxNumbers{Place: placeAt(10), Withheld: ranges[:2]}, 11, "n",
			MailboxNumbers{Place: placeAt(10), OthersPlace: placeAt(11), Withheld: ranges[:2]}},
		{"a_lower_place_of_others", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(9), Withheld: ranges}, 7, "n",
			MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(9), Withheld: ranges}},
		{"woken_below_what_others_passed_unseen", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n"}}, 8, "",
			MailboxNumbers{Place: placeAt(8), OthersPlace: placeAt(10), OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n"}}},
		{"woken_and_past_what_others_passed_unseen", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n"}}, 9, "",
			MailboxNumbers{Place: placeAt(9), OthersPlace: placeAt(10)}},
		{"woken_with_the_receipt_of_its_last_page", MailboxNumbers{Place: placeAt(4), OthersPlace: placeAt(10), Withheld: ranges[1:2], OthersPassedUnseen: &UnseenCopy{Seq: 9, By: "n"}}, 10, "",
			MailboxNumbers{Place: placeAt(10), OthersPlace: placeAt(10), PassedUnseen: &UnseenCopy{Seq: 9}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.record
			before.Withheld = slices.Clone(tc.record.Withheld)
			if got := MovePlace(tc.record, placeAt(tc.place), tc.by); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(tc.record, before) {
				t.Fatalf("the record that was read has changed to %+v", tc.record)
			}
		})
	}
}

func TestARefusedNumberGoesOnceThePlaceHasPassedIt(t *testing.T) {
	t.Parallel()
	refused := []RefusalReservation{{Seq: 9, Notice: "nine"}, {Seq: 6, Notice: "six", Told: true}, {Seq: 12, Notice: "twelve", Told: true}, {Seq: 10, Notice: "ten"}}
	read := slices.Clone(refused)
	for _, by := range []string{"", "n"} {
		record := MailboxNumbers{Place: placeAt(4), Refused: refused}
		for _, tc := range []struct {
			place uint64
			want  []RefusalReservation
		}{
			{5, read},
			{9, []RefusalReservation{{Seq: 12, Notice: "twelve", Told: true}, {Seq: 10, Notice: "ten"}}},
			{12, nil},
		} {
			if got := MovePlace(record, placeAt(tc.place), by); !slices.Equal(got.Refused, tc.want) {
				t.Fatalf("by %q, place %d: %+v, want %+v", by, tc.place, got.Refused, tc.want)
			}
		}
	}
	if !slices.Equal(refused, read) {
		t.Fatalf("the record that was read has changed to %+v", refused)
	}
}

func TestAQuestionGoesOnceAPlaceHasPassedItsNumber(t *testing.T) {
	t.Parallel()
	asked := []CopyQuestion{{9, 1}, {6, 2}, {12, 3}}
	read := slices.Clone(asked)
	for _, by := range []string{"", "n"} {
		record := MailboxNumbers{Place: placeAt(4), MustAsk: asked}
		for place, want := range map[uint64][]CopyQuestion{4: read, 5: read, 6: {{9, 1}, {12, 3}}, 11: {{12, 3}}, 12: nil} {
			if got := MovePlace(record, placeAt(place), by); !slices.Equal(got.MustAsk, want) {
				t.Fatalf("by %q, place %d: %v, want %v", by, place, got.MustAsk, want)
			}
		}
		owed := record
		owed.NotedLost = []NumberRange{{5, 7}}
		if got := MovePlace(owed, placeAt(11), by); !slices.Equal(got.MustAsk, []CopyQuestion{{6, 2}, {12, 3}}) {
			t.Fatalf("by %q: %v, but a session was told that 6 is missing, and its copy can still come", by, got.MustAsk)
		}
	}
	if !slices.Equal(asked, read) {
		t.Fatalf("the record that was read has changed to %v", asked)
	}
}

func TestTheNextReaderIsToldWhatTheOneBeforeCouldNotSee(t *testing.T) {
	t.Parallel()
	both := MailboxNumbers{PassedUnseen: &UnseenCopy{Seq: 8}, OthersPassedUnseen: &UnseenCopy{Seq: 5, By: "n"}}
	for _, tc := range []struct {
		name   string
		record MailboxNumbers
		reader string
		want   []uint64
	}{
		{"the_first_reader", MailboxNumbers{PassedUnseen: &UnseenCopy{Seq: 8}}, "n", []uint64{8}},
		{"after_the_places_of_others", MailboxNumbers{Place: placeAt(10), OthersPlace: placeAt(12), PassedUnseen: &UnseenCopy{Seq: 8}}, "n", []uint64{8}},
		{"once_it_was_told", MailboxNumbers{PassedUnseen: &UnseenCopy{Seq: 8, Told: true}, OthersPassedUnseen: &UnseenCopy{Seq: 11, By: "n", Told: true}}, "m", nil},
		{"the_one_that_passed_it", MailboxNumbers{OthersPassedUnseen: &UnseenCopy{Seq: 11, By: "n"}}, "n", nil},
		{"the_next_one", MailboxNumbers{OthersPassedUnseen: &UnseenCopy{Seq: 11, By: "n"}}, "m", []uint64{11}},
		{"both", both, "m", []uint64{5, 8}},
		{"the_session_itself", both, "p", nil},
		{"nothing_unseen", MailboxNumbers{Place: placeAt(10), Withheld: []NumberRange{{11, 11}}}, "n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnseenLosses(tc.record, "p", tc.reader); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnUnseenCopyIsToldByItsMarkAlone(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{
		MailboxID: "m", Place: placeAt(10), NotedLost: []NumberRange{{5, 9}},
		PassedUnseen: &UnseenCopy{Seq: 12}, OthersPassedUnseen: &UnseenCopy{Seq: 8, By: "n"},
	}
	since, open := LostGapStart(mailKeptMS+100, nil)
	unseen := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: since, OpenStart: open}, Previous: 7, LostThrough: 8, Unseen: true}
	facts := MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{unseen}}
	got := NoteMailboxLoss(record, placeAt(10), facts)
	want := record
	want.Gaps, want.OthersPassedUnseen = []Gap{unseen.Gap}, &UnseenCopy{Seq: 8, By: "n", Told: true}
	want.Gaps[0].ID = gapOne
	if !got.Write || !reflect.DeepEqual(got.Record, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if record.OthersPassedUnseen.Told {
		t.Fatal("the record that was read has changed")
	}

	record.Gaps = make([]Gap, native.SessionMailPageMaxGaps)
	for i := range record.Gaps {
		record.Gaps[i] = Gap{ID: gapThree, Kind: "went_back", Session: "a"}
	}
	if full := NoteMailboxLoss(record, placeAt(10), facts); !full.GapsFull || full.Write || full.Record.OthersPassedUnseen != nil {
		t.Fatalf("a record without room was marked: %+v", full)
	}
}
