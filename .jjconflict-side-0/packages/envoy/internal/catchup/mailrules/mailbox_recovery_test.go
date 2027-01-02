package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func TestAMailboxRecoveryCutsNumbersWithItsGap(t *testing.T) {
	open := Gap{Kind: "lost", Session: "a", MailboxID: "old", LastLost: 99, Since: 100}
	next := Gap{Kind: "lost", Session: "a", MailboxID: "new", LastLost: 8, Since: 200}
	record := MailboxNumbers{MailboxID: "old", Place: Position{12, "l", 90}, OthersPlace: Position{6, "l", 80}, Gaps: []Gap{open}, Refused: []RefusalReservation{{Seq: 4, Notice: "kept", Told: true}, {Seq: 8, Notice: "edge"}, {Seq: 9, Notice: "gone"}}, Late: []LateCopy{{Position: Position{7, "l", 70}, GivenAt: 1}, {Position: Position{8, "l", 80}, GivenAt: 2}, {Position: Position{10, "l", 100}, GivenAt: 3}}, GivenAgain: &ReplayStretch{Session: "a", MailboxID: "old", Next: 5, To: 12, Since: 1, GivenAt: 2}}
	got := RecoverMailbox(record, MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{"store-old", "store-old", 8}}, Gap: next})
	if !got.Write || got.GapsFull || got.Record.MailboxID != "new" || got.Record.Place != (Position{8, "l", 90}) || got.Record.OthersPlace != (Position{6, "l", 80}) {
		t.Fatalf("identity and places were not cut together: %+v", got)
	}
	if !reflect.DeepEqual(got.Record.Gaps, []Gap{open, next}) || !reflect.DeepEqual(got.Record.Refused, []RefusalReservation{{Seq: 4, Notice: "kept", Told: true}, {Seq: 8, Notice: "edge"}}) || !reflect.DeepEqual(got.Record.Late, []LateCopy{{Position: Position{7, "l", 70}, GivenAt: 1}, {Position: Position{8, "l", 80}, GivenAt: 2}}) {
		t.Fatalf("cuts lost retained copies or renamed an open gap: %+v", got.Record)
	}
	if got.Record.GivenAgain == nil || got.Record.GivenAgain.Next != 5 || got.Record.GivenAgain.To != 8 || got.Record.GivenAgain.MailboxID != "new" || got.Record.GivenAgain.GivenAt != 2 {
		t.Fatalf("replay was not cut under the new identity: %+v", got.Record.GivenAgain)
	}
	if record.Place.Seq != 12 || len(record.Refused) != 3 || len(record.Late) != 3 || record.GivenAgain.To != 12 || len(record.Gaps) != 1 {
		t.Fatal("recovery changed its input")
	}
	repeated := RecoverMailbox(got.Record, MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{"store-old", "store-old", 1}}, Gap: next})
	if repeated.Write || repeated.GapsFull || !reflect.DeepEqual(repeated.Record, got.Record) {
		t.Fatalf("same identity cut twice or repeated its gap: %+v", repeated)
	}
	record.GivenAgain.Next = 9
	ended := RecoverMailbox(record, MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{"store-old", "store-old", 8}}, Gap: next})
	if ended.Record.GivenAgain != nil {
		t.Fatalf("replay above the cut survived: %+v", ended.Record.GivenAgain)
	}
}

func TestAMailboxRecoveryCutsEveryCopyField(t *testing.T) {
	for _, through := range []uint64{0, 8} {
		record := MailboxNumbers{
			MailboxID: "old", Place: Position{12, "l", 90}, OthersPlace: Position{14, "l", 100},
			NotedLost: []NumberRange{{2, 4}, {7, 10}, {12, 13}},
			MustAsk:   []CopyQuestion{{4, 10}, {8, 20}, {9, 30}},
			Withheld:  []NumberRange{{3, 3}, {6, 9}, {11, 11}}, PassedUnseen: &UnseenCopy{Seq: 8, Told: true}, OthersPassedUnseen: &UnseenCopy{Seq: 7, By: "n"},
		}
		got := RecoverMailbox(record, MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{"loss-old", "loss-old", through}}, Gap: Gap{Kind: "lost", Session: "a", MailboxID: "new", Since: 100}})
		if !got.Write {
			t.Fatalf("through %d did not recover: %+v", through, got)
		}
		if through == 0 {
			if got.Record.Place.Seq != 0 || got.Record.Place.LogSeq != 0 || got.Record.OthersPlace.Seq != 0 || got.Record.OthersPlace.LogSeq != 0 || len(got.Record.NotedLost) != 0 || len(got.Record.MustAsk) != 0 || len(got.Record.Withheld) != 0 || got.Record.PassedUnseen != nil || got.Record.OthersPassedUnseen != nil {
				t.Fatalf("zero boundary retained copy evidence: %+v", got.Record)
			}
			continue
		}
		t.Run("noted_lost", func(t *testing.T) {
			if !reflect.DeepEqual(got.Record.NotedLost, []NumberRange{{2, 4}, {7, 8}}) {
				t.Fatalf("loss ranges survived above recovery: %v", got.Record.NotedLost)
			}
		})
		t.Run("must_ask", func(t *testing.T) {
			if !reflect.DeepEqual(got.Record.MustAsk, []CopyQuestion{{4, 10}, {8, 20}}) {
				t.Fatalf("copy questions survived above recovery: %v", got.Record.MustAsk)
			}
		})
		t.Run("withheld", func(t *testing.T) {
			if !reflect.DeepEqual(got.Record.Withheld, []NumberRange{{3, 3}, {6, 8}}) {
				t.Fatalf("hidden ranges survived above recovery: %v", got.Record.Withheld)
			}
		})
		t.Run("passed_unseen", func(t *testing.T) {
			if got.Record.PassedUnseen == nil || *got.Record.PassedUnseen != (UnseenCopy{Seq: 8, Told: true}) {
				t.Fatalf("unseen copy at recovery was lost: %+v", got.Record.PassedUnseen)
			}
		})
		t.Run("others_passed_unseen", func(t *testing.T) {
			if got.Record.OthersPassedUnseen == nil || *got.Record.OthersPassedUnseen != (UnseenCopy{Seq: 7, By: "n"}) {
				t.Fatalf("other reader's unseen copy below recovery was lost: %+v", got.Record.OthersPassedUnseen)
			}
		})
		if record.NotedLost[1].To != 10 || len(record.MustAsk) != 3 || record.Withheld[1].To != 9 {
			t.Fatal("clipping changed its input")
		}
	}
}

func TestAnUnrelatedMailboxRecoveryOwesEveryRetainedCopy(t *testing.T) {
	for _, recovery := range []struct{ before, previousPart string }{{"", "store-old"}, {"intermediate", "store-old"}, {"store-old", ""}} {
		record := MailboxNumbers{
			MailboxID: "old", Place: Position{12, "l", 90}, OthersPlace: Position{14, "l", 100},
			Refused: []RefusalReservation{{Seq: 4, Notice: "old"}}, Late: []LateCopy{{Position: Position{4, "l", 70}, GivenAt: 1}}, GivenAgain: &ReplayStretch{MailboxID: "old", Next: 1, To: 10},
			NotedLost: []NumberRange{{2, 4}}, MustAsk: []CopyQuestion{{4, 10}},
			Withheld: []NumberRange{{4, 4}}, PassedUnseen: &UnseenCopy{Seq: 3}, OthersPassedUnseen: &UnseenCopy{Seq: 2, By: "n"},
		}
		got := RecoverMailbox(record, MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{recovery.previousPart, recovery.before, 8}}, Gap: Gap{Kind: "lost", Session: "a", MailboxID: "new", Since: 100}})
		if !got.Write || got.Record.MailboxID != "new" || got.Record.Place.Seq != 0 || got.Record.OthersPlace.Seq != 0 || len(got.Record.Refused) != 0 || len(got.Record.Late) != 0 || got.Record.GivenAgain != nil || len(got.Record.NotedLost) != 0 || len(got.Record.MustAsk) != 0 || len(got.Record.Withheld) != 0 || got.Record.PassedUnseen != nil || got.Record.OthersPassedUnseen != nil {
			t.Fatalf("recovery %+v passed retained copies unread: %+v", recovery, got)
		}
		if got.Record.Place.LogSeq != 0 || got.Record.OthersPlace.LogSeq != 0 {
			t.Fatalf("zero place kept a log number: %+v", got.Record)
		}
	}
}

func TestAMailboxRecoveryNotesTheCopiesThatOthersMayHaveHandled(t *testing.T) {
	record := MailboxNumbers{MailboxID: "old", Place: Position{4, "l", 40}, OthersPlace: Position{9, "l", 90}, MaybeUpTo: MailboxSeq{"older", 99}}
	facts := MailboxRecoveryFacts{MailboxID: "new", Parts: []MailboxRecoveryPart{{"store-old", "store-old", 6}}, Gap: Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "new", Since: 100}, Newest: 11}
	got := RecoverMailbox(record, facts)
	if !got.Write || got.Record.MailboxID != "new" || got.Record.OthersPlace.Seq != 6 || len(got.Record.Gaps) != 1 || got.Record.MaybeUpTo != (MailboxSeq{"new", 11}) {
		t.Fatalf("the identity, gap, cut and uncertain number were not one write: %+v", got)
	}
	neverReplaced := got.Record
	neverReplaced.OthersPlace = Position{}
	for _, tc := range []struct {
		record MailboxNumbers
		seq    uint64
		own    bool
		want   string
	}{
		{got.Record, 7, false, "maybe"}, {got.Record, 11, false, "maybe"}, {got.Record, 12, false, "no"},
		{got.Record, 5, true, "maybe"}, {got.Record, 11, true, "maybe"}, {got.Record, 12, true, "no"},
		{neverReplaced, 7, true, "no"}, {record, 7, true, "yes"}, {record, 7, false, "no"},
	} {
		if word := HandledElsewhere(tc.record, Position{Seq: tc.seq}, tc.own, false, func() bool { return false }); word != tc.want {
			t.Fatalf("copy %d, own %v, others at %d: %q, want %q", tc.seq, tc.own, tc.record.OthersPlace.Seq, word, tc.want)
		}
	}
	facts.Newest = 40
	repeated := RecoverMailbox(got.Record, facts)
	if repeated.Write || repeated.Record.MaybeUpTo != (MailboxSeq{"new", 11}) {
		t.Fatalf("a repeat under the same identity moved the uncertain number: %+v", repeated)
	}
	facts.MailboxID, facts.Gap.MailboxID, facts.Gap.ID, facts.Newest = "newer", "newer", gapTwo, 8
	next := RecoverMailbox(got.Record, facts)
	if !next.Write || len(next.Record.Gaps) != 2 || next.Record.MaybeUpTo != (MailboxSeq{"newer", 8}) {
		t.Fatalf("a later recovery kept a number of the mailbox before it: %+v", next)
	}
}

func TestRestoredRecordsNoteTheCopiesThatOthersMayHaveHandled(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{4, "l", 40}, OthersPlace: Position{6, "l", 60}, MaybeUpTo: MailboxSeq{"m", 3}, Refused: []RefusalReservation{{Seq: 5, Notice: "notice"}}, NotedLost: []NumberRange{{7, 8}}, Withheld: []NumberRange{{9, 9}}}
	facts := MailboxRecoveryFacts{MailboxID: "m", RecordsRestored: true, Gap: Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}, Newest: 11}
	got := RecoverMailbox(record, facts)
	want := record
	want.MaybeUpTo, want.Gaps = MailboxSeq{"m", 11}, []Gap{facts.Gap}
	if !got.Write || !reflect.DeepEqual(got.Record, want) {
		t.Fatalf("got %+v, want only the gap and the uncertain number beside %+v", got, record)
	}
	if word := HandledElsewhere(got.Record, Position{Seq: 11}, false, false, func() bool { return false }); word != "maybe" {
		t.Fatalf("a copy that others may have handled after the backup is %q", word)
	}
	facts.RecordsRestored, facts.Newest = false, 40
	if repeated := RecoverMailbox(got.Record, facts); repeated.Write || repeated.Record.MaybeUpTo != (MailboxSeq{"m", 11}) {
		t.Fatalf("the record under its present identities moved the uncertain number: %+v", repeated)
	}
}

func TestTwoMailboxRecoveryPartsUseTheirLowestProvenBoundary(t *testing.T) {
	for _, parts := range [][]MailboxRecoveryPart{
		{{"store-old", "store-old", 8}, {"loss-old", "loss-old", 6}},
		{{"loss-old", "loss-old", 6}, {"store-old", "store-old", 8}},
	} {
		record := MailboxNumbers{MailboxID: "old", Place: Position{12, "l", 90}, OthersPlace: Position{14, "l", 100}, Refused: []RefusalReservation{{Seq: 6, Notice: "edge"}, {Seq: 7, Notice: "gone"}}}
		facts := MailboxRecoveryFacts{MailboxID: "new", Parts: parts, Gap: Gap{Kind: "lost", MailboxID: "new", Session: "a", Since: 100}}
		got := RecoverMailbox(record, facts)
		if !got.Write || got.Record.Place.Seq != 6 || got.Record.OthersPlace.Seq != 6 || !reflect.DeepEqual(got.Record.Refused, []RefusalReservation{{Seq: 6, Notice: "edge"}}) {
			t.Fatalf("did not use both proven boundaries: %+v", got)
		}
		facts.Parts[1].Before = "another"
		reset := RecoverMailbox(record, facts)
		if !reset.Write || reset.Record.Place.Seq != 0 || reset.Record.OthersPlace.Seq != 0 || len(reset.Record.Refused) != 0 {
			t.Fatalf("one mismatched part kept copy numbers: %+v", reset)
		}
		facts.Parts = nil
		reset = RecoverMailbox(record, facts)
		if !reset.Write || reset.Record.Place.Seq != 0 || reset.Record.OthersPlace.Seq != 0 {
			t.Fatalf("unproved recovery kept copy numbers: %+v", reset)
		}
	}
}

func TestAnUnchangedMailboxPartCapsNothing(t *testing.T) {
	record := MailboxNumbers{MailboxID: "store.same-loss", Place: Position{12, "l", 90}, OthersPlace: Position{14, "l", 100}, Refused: []RefusalReservation{{Seq: 8, Notice: "kept"}, {Seq: 9, Notice: "gone"}}}
	facts := MailboxRecoveryFacts{MailboxID: "recovered.same-loss", Parts: []MailboxRecoveryPart{{"store", "store", 8}}, Gap: Gap{Kind: "lost", Session: "a", MailboxID: "recovered.same-loss", Since: 100}}
	got := RecoverMailbox(record, facts)
	if !got.Write || got.Record.Place.Seq != 8 || got.Record.OthersPlace.Seq != 8 || !reflect.DeepEqual(got.Record.Refused, []RefusalReservation{{Seq: 8, Notice: "kept"}}) {
		t.Fatalf("the unchanged loss part capped the store recovery: %+v", got)
	}
	facts.MailboxID = "store.new-loss"
	facts.Parts = []MailboxRecoveryPart{{"same-loss", "same-loss", 10}}
	got = RecoverMailbox(record, facts)
	if !got.Write || got.Record.Place.Seq != 10 || got.Record.OthersPlace.Seq != 10 || len(got.Record.Refused) != 2 {
		t.Fatalf("the unchanged store part capped the fan-out loss: %+v", got)
	}
}

func TestOfTooManyQuestionsTheLowestGo(t *testing.T) {
	t.Parallel()
	full := make([]CopyQuestion, 256)
	for i := range full {
		full[i] = CopyQuestion{uint64(i + 10), 1}
	}
	backwards := slices.Clone(full)
	slices.Reverse(backwards)
	for _, each := range []struct {
		name    string
		saved   []CopyQuestion
		numbers []uint64
		want    []CopyQuestion
	}{
		{"nothing_new", full, nil, full},
		{"there_is_room", full[1:], []uint64{300}, slices.Concat(full[1:], []CopyQuestion{{300, 2}})},
		{"each_stands_already", full, []uint64{12, 265}, full},
		{"a_newer_one_comes", full, []uint64{300}, slices.Concat(full[1:], []CopyQuestion{{300, 2}})},
		{"several_newer_ones_come", full, []uint64{300, 301, 302}, slices.Concat(full[3:], []CopyQuestion{{300, 2}, {301, 2}, {302, 2}})},
		{"the_newest_stands_first", backwards, []uint64{300}, slices.Concat(backwards[:255], []CopyQuestion{{300, 2}})},
		{"the_page_waits_at_the_lowest", full, []uint64{300, 10}, slices.Concat(full[:1], full[2:], []CopyQuestion{{300, 2}})},
		{"the_page_comes_to_wait_at_the_lowest", full, []uint64{5}, slices.Concat(full[1:], []CopyQuestion{{5, 2}})},
	} {
		t.Run(each.name, func(t *testing.T) {
			read := slices.Clone(each.saved)
			if got := AskFor(each.saved, each.numbers, 2); !slices.Equal(got, each.want) {
				t.Fatalf("got %v, want %v", got, each.want)
			}
			if !slices.Equal(each.saved, read) {
				t.Fatalf("the questions that were read have changed to %v", each.saved)
			}
		})
	}
}

func TestAQuestionLeavesOnceItsCopyHasEnded(t *testing.T) {
	t.Parallel()
	asked := []CopyQuestion{{9, 1}, {4, 1}, {5, 2}, {6, 1}, {3, 2}}
	read := slices.Clone(asked)
	for _, tc := range []struct {
		name  string
		ended []uint64
		now   int64
		want  []CopyQuestion
	}{
		{"each_is_younger_than_72_hours", nil, mailKeptMS, read},
		{"those_up_to_the_place_after_72_hours", nil, mailKeptMS + 1, []CopyQuestion{{9, 1}, {5, 2}, {3, 2}}},
		{"each_up_to_the_place_a_moment_later", nil, mailKeptMS + 2, []CopyQuestion{{9, 1}}},
		{"those_that_the_mailbox_has_lost", []uint64{3, 9}, mailKeptMS, []CopyQuestion{{4, 1}, {5, 2}, {6, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StillToAsk(asked, tc.ended, 6, tc.now); !slices.Equal(got, tc.want) || !slices.Equal(asked, read) {
				t.Fatalf("got %v, want %v and the input as it was", got, tc.want)
			}
		})
	}
}

func TestALateCopyLeavesByTheRuleOfAQuestion(t *testing.T) {
	t.Parallel()
	at := func(seq uint64, givenAt int64) LateCopy {
		return LateCopy{Position: Position{Seq: seq}, GivenAt: givenAt}
	}
	saved := []LateCopy{at(9, 1), at(4, 1), at(5, 2), at(3, 3)}
	read := slices.Clone(saved)
	for _, tc := range []struct {
		name  string
		ended []uint64
		now   int64
		want  []LateCopy
	}{
		{"each_is_younger_than_72_hours", nil, mailKeptMS, read},
		{"those_of_72_hours", nil, mailKeptMS + 1, []LateCopy{at(5, 2), at(3, 3)}},
		{"one_that_no_server_has", []uint64{3, 8}, mailKeptMS, []LateCopy{at(9, 1), at(4, 1), at(5, 2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StillLate(saved, tc.ended, tc.now); !slices.Equal(got, tc.want) || !slices.Equal(saved, read) {
				t.Fatalf("got %v, want %v and the input as it was", got, tc.want)
			}
		})
	}
}

func TestACopyComesLateOnlyForANumberThatWasToldAsMissing(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{
		Place: Position{Seq: 6}, OthersPlace: Position{Seq: 8}, NotedLost: []NumberRange{{From: 4, To: 5}, {From: 7, To: 9}},
		MustAsk: []CopyQuestion{{3, 2}, {4, 1}, {5, 2}, {6, 2}, {7, 2}, {8, 1}, {9, 2}},
	}
	for _, tc := range []struct {
		name     string
		replaced bool
		now      int64
		want     []uint64
	}{
		{"up_to_the_own_place", false, mailKeptMS, []uint64{4, 5}},
		{"up_to_the_place_of_those_who_read_on", true, mailKeptMS, []uint64{4, 5, 7, 8}},
		{"younger_than_72_hours", true, mailKeptMS + 1, []uint64{5, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := record.MayComeLate(tc.replaced, tc.now); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestALateCopyIsDatedAfterEachOneThatTheRecordNames(t *testing.T) {
	t.Parallel()
	at := func(seq uint64) Position { return Position{Seq: seq, LogID: "log", LogSeq: 10 * seq} }
	asked := []CopyQuestion{{4, 1}, {5, 1}, {7, 1}}
	for _, tc := range []struct {
		name   string
		record MailboxNumbers
		now    int64
		dates  []int64
	}{
		{"by_the_clock", MailboxNumbers{}, 100, []int64{100, 101}},
		{"after_a_late_copy", MailboxNumbers{Late: []LateCopy{{at(2), 200}, {at(3), 150}}}, 100, []int64{201, 202}},
		{"after_a_showing", MailboxNumbers{GivenAgain: &ReplayStretch{GivenAt: 300}, Late: []LateCopy{{at(2), 200}}}, 100, []int64{301, 302}},
		{"after_a_showing_that_has_ended", MailboxNumbers{LastEndedGivenAt: 400, GivenAgain: &ReplayStretch{GivenAt: 300}}, 100, []int64{401, 402}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.record.MustAsk = asked
			before := slices.Clone(tc.record.Late)
			got := NoteLate(tc.record, []Position{at(4), at(7)}, tc.now)
			want := append(slices.Clone(before), LateCopy{at(4), tc.dates[0]}, LateCopy{at(7), tc.dates[1]})
			if !slices.Equal(got.Late, want) || !slices.Equal(got.MustAsk, []CopyQuestion{{5, 1}}) {
				t.Fatalf("got %v and %v, want %v and the number 5", got.Late, got.MustAsk, want)
			}
			if !slices.Equal(asked, []CopyQuestion{{4, 1}, {5, 1}, {7, 1}}) || !slices.Equal(tc.record.Late, before) {
				t.Fatal("the record that came in has changed")
			}
		})
	}

	full := MailboxNumbers{Late: make([]LateCopy, lateMax-1), MustAsk: asked}
	got := NoteLate(full, []Position{at(4), at(7)}, 100)
	if len(got.Late) != lateMax || !slices.Equal(got.MustAsk, []CopyQuestion{{5, 1}, {7, 1}}) {
		t.Fatalf("a full record has %d late copies and asks for %v", len(got.Late), got.MustAsk)
	}
	got = NoteLate(got, []Position{at(7)}, 100)
	if len(got.Late) != lateMax || !slices.Equal(got.MustAsk, []CopyQuestion{{5, 1}, {7, 1}}) {
		t.Fatalf("a full record has taken a copy more, and asks for %v", got.MustAsk)
	}
}
