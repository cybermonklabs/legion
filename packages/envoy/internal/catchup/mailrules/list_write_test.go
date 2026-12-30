package mailrules

import (
	"reflect"
	"testing"
)

func TestEveryListWriteWaitsAboveKnownNumbers(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 9, WriteID: "finished", Count: 4}
	landing := ListEntry{LogID: "l", Number: 3, WriteID: "old", Count: 8}
	attempt := BeginListWrite(NewListWriteFacts{Finished: finished, Landing: &landing, LastCount: 6, LogID: "l", WriteID: "next", Kind: "session_end", Fanout: LogPosition{"l", 11}, Row: LogPosition{"l", 12}, Base: &LogPosition{"l", 13}})
	if attempt.Entry.Count != 9 || attempt.After != 9 || attempt.Entry.BeforeID != "finished" || attempt.Above != 13 {
		t.Fatalf("new writing: %+v", attempt)
	}
	for _, kind := range []string{"list", "session_end", "handover", "renewal"} {
		attempt.Entry.Kind = kind
		for range 10 {
			got := BeforeListSend(ListSendFacts{Write: attempt, LogID: "l", LogLast: 12, Now: 20000, Since: 1, Takeover: true, Lost: true, GapNoted: true})
			if got.Send || got.TakeUp || got.NoteGap || got.LogBehind != 1 || got.Write.Above != 13 {
				t.Fatalf("%s was taken up while waiting: %+v", kind, got)
			}
		}
		got := BeforeListSend(ListSendFacts{Write: attempt, LogID: "l", LogLast: 13, Now: 20000, Since: 1, Takeover: true, Lost: true, GapNoted: true})
		if !got.Send || !got.TakeUp || got.NoteGap || got.LogBehind != 0 {
			t.Fatalf("%s did not continue: %+v", kind, got)
		}
	}
	for _, count := range []struct{ finished, last, landing, want uint64 }{{9, 2, 3, 10}, {2, 9, 3, 10}, {2, 3, 9, 10}, {0, 0, 0, 1}} {
		got := BeginListWrite(NewListWriteFacts{Finished: ListEntry{Count: count.finished}, LastCount: count.last, Landing: &ListEntry{Count: count.landing}})
		if got.Entry.Count != count.want {
			t.Fatalf("counts %+v: %+v", count, got)
		}
	}
}

func TestListNumbersCountOnlyUnderTheirLogIdentity(t *testing.T) {
	old := ListEntry{LogID: "old", Number: 99, WriteID: "saved", Count: 3}
	recovery := BeforeListRewrite(LandingFacts{LogID: "new", Finished: old, Fanout: LogPosition{"old", 100}, Row: LogPosition{"old", 101}, Base: &LogPosition{"old", 102}})
	if recovery.Rewrite == nil || recovery.Rewrite.Above != 0 {
		t.Fatalf("old numbers held a new log: %+v", recovery)
	}
	attempt := *recovery.Rewrite
	attempt.LogID, attempt.After, attempt.Above = "old", 199, 200
	got := BeforeListSend(ListSendFacts{Write: attempt, LogID: "new", LogLast: 0})
	if got.Send || !got.Recover || !reflect.DeepEqual(got.Write, attempt) {
		t.Fatalf("a sending crossed log identities: %+v", got)
	}
	if _, ok := RowEntry(LogPosition{"old", 2}, "saved", &ListEntry{LogID: "new", Number: 2, WriteID: "saved"}); ok {
		t.Fatal("a row from another log counted")
	}
}

func TestACompletedWritingCannotFallBelowTheCopy(t *testing.T) {
	attempt := ListWrite{LogID: "l", Entry: ListEntry{WriteID: "next"}, After: 2, Above: 9}
	for _, tc := range []struct {
		log    string
		number uint64
		want   bool
	}{{"l", 2, false}, {"l", 3, false}, {"l", 8, false}, {"l", 9, false}, {"l", 10, true}, {"other", 10, false}} {
		if got := ListWriteLanded(attempt, ListEntry{LogID: tc.log, Number: tc.number, WriteID: "next"}); got != tc.want {
			t.Fatalf("%s at %d: %v", tc.log, tc.number, got)
		}
	}
}

func TestWaitingPreservesTheHighestKnownNumber(t *testing.T) {
	attempt := ListWrite{LogID: "l", Above: 9}
	first := BeforeListSend(ListSendFacts{Write: attempt, LogID: "l", LogLast: 5, Base: &LogPosition{"l", 20}})
	second := BeforeListSend(ListSendFacts{Write: first.Write, LogID: "l", LogLast: 19, Base: &LogPosition{"l", 7}})
	if first.LogBehind != 15 || second.LogBehind != 1 || second.Write.Above != 20 || second.Send {
		t.Fatalf("first %+v, second %+v", first, second)
	}
}

func TestALateSendingKeepsThePredecessorItWasBuiltOn(t *testing.T) {
	base := ListEntry{LogID: "l", Number: 2, WriteID: "B", Count: 2, Kind: "list"}
	late := BeginListWrite(NewListWriteFacts{Finished: base, LogID: "l", WriteID: "late", Kind: "list"})
	late.Entry.Number = 3
	newer := ListEntry{LogID: "l", Number: 3, WriteID: "D", Count: 4, Kind: "list"}
	renewal := BeginListWrite(NewListWriteFacts{Finished: newer, Landing: &late.Entry, LogID: "l", WriteID: "renewal", Kind: "list"})
	renewal.Entry.Number = 4
	if late.Entry.BeforeID != "B" || renewal.After != 3 || renewal.Entry.BeforeID != "D" {
		t.Fatalf("a sending named the entry that later occupied its condition: late %+v, renewal %+v", late, renewal)
	}
	began := LogPosition{"l", 1}
	if !ListPredecessorLost("l", "B", began, renewal.Entry) {
		t.Fatal("fan-out did not find the missing D between B and its renewal")
	}
	if ListPredecessorLost("l", "renewal", began, renewal.Entry) {
		t.Fatal("a list written back reported its loss twice")
	}
	if ListPredecessorLost("old", "B", began, renewal.Entry) {
		t.Fatal("a row of another log proved a loss")
	}
}

func TestAMissingFanoutRowNeedsAFirstEntryWitness(t *testing.T) {
	for _, tc := range []struct {
		name string
		next ListEntry
		want bool
	}{
		{"first list", ListEntry{LogID: "l", WriteID: "first"}, false},
		{"writing predecessor", ListEntry{LogID: "l", WriteID: "next", BeforeID: "before"}, true},
		{"renewal", ListEntry{LogID: "l", WriteID: "renewed", FirstNumber: 10}, true},
		{"both witnesses", ListEntry{LogID: "l", WriteID: "renewed", BeforeID: "before", FirstNumber: 10}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, logID := range []string{"", "l", "old"} {
				if got := ListPredecessorLost(logID, "", LogPosition{}, tc.next); got != tc.want {
					t.Fatalf("missing row under %q: %v", logID, got)
				}
			}
		})
	}
}

func TestAMissingFanoutRowIsLostOnlyOnceItsSliceHadPassedTheEntryBefore(t *testing.T) {
	first := ListEntry{LogID: "l", WriteID: "initial"}
	next := ListEntry{LogID: "l", WriteID: "next", Before: 20, BeforeID: "before"}
	renewal := ListEntry{LogID: "l", FirstNumber: 5, WriteID: "renewal", FirstWrite: "first", Before: 20, BeforeID: "before"}
	for _, tc := range []struct {
		name  string
		began LogPosition
		next  ListEntry
		want  bool
	}{
		{"the_entry_before_above_began", LogPosition{"l", 19}, next, true},
		{"the_entry_before_at_began", LogPosition{"l", 20}, next, true},
		{"the_entry_before_below_began", LogPosition{"l", 21}, next, false},
		{"began_missing", LogPosition{}, next, true},
		{"began_unread_in_the_current_log", LogPosition{"l", 0}, next, true},
		{"began_in_another_log", LogPosition{"old", 21}, next, true},
		{"a_renewal_first_written_below_began", LogPosition{"l", 20}, renewal, true},
		{"a_renewal_of_an_entry_below_began", LogPosition{"l", 21}, renewal, false},
		{"a_first_entry_after_began", LogPosition{"l", 1}, first, false},
		{"a_first_entry_with_began_missing", LogPosition{}, first, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ListPredecessorLost("", "", tc.began, tc.next); got != tc.want {
				t.Fatalf("began %+v, next %+v: %v, want %v", tc.began, tc.next, got, tc.want)
			}
		})
	}
}

func TestANewHandoverKeepsTheRepeatedListIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		entry  ListEntry
		number uint64
		write  string
		ownEnd bool
	}{
		{"list", ListEntry{LogID: "l", Number: 10, WriteID: "first", Kind: "list"}, 10, "first", false},
		{"renewed list", ListEntry{LogID: "l", Number: 20, FirstNumber: 10, WriteID: "renewal", FirstWrite: "first", Kind: "list"}, 10, "first", false},
		{"own end", ListEntry{LogID: "l", Number: 10, WriteID: "end", Kind: "session_end"}, 10, "end", true},
		{"handover", ListEntry{LogID: "l", Number: 30, OfList: 10, WriteID: "handover", OfWrite: "first", Kind: "handover", OwnEnd: true}, 10, "first", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: tc.entry, Kind: "handover", WriteID: "next"})
			if got.Entry.OfList != tc.number || got.Entry.OfWrite != tc.write || got.Entry.OwnEnd != tc.ownEnd {
				t.Fatalf("handover identity: %+v", got)
			}
		})
	}
}

func TestAnEndOrNewHandoverOfARenewedListIsItsOwnFirstWriting(t *testing.T) {
	renewed := ListEntry{LogID: "l", Number: 20, FirstNumber: 10, WriteID: "renewal", FirstWrite: "first", Kind: "list"}
	for _, kind := range []string{"session_end", "move_end", "handover"} {
		t.Run(kind, func(t *testing.T) {
			for _, renewal := range []bool{false, true} {
				got := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: renewed, Kind: kind, WriteID: "next", Renewal: renewal}).Entry
				if got.WriteID != "next" || got.FirstWrite != "" || got.FirstNumber != 0 || got.BeforeID != "renewal" {
					t.Fatalf("renewal=%v carried on the repeated list's first writing: %+v", renewal, got)
				}
				if kind == "handover" && (got.OfWrite != "first" || got.OfList != 10) {
					t.Fatalf("renewal=%v forgot the repeated list: %+v", renewal, got)
				}
			}
		})
	}
	handover := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: renewed, Kind: "handover", WriteID: "handover"}).Entry
	handover.Number = 21
	again := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: handover, Kind: "handover", WriteID: "again", Renewal: true}).Entry
	if again.FirstWrite != "handover" || again.FirstNumber != 21 || again.OfWrite != "first" || again.OfList != 10 {
		t.Fatalf("a handover written again for its age lost its own first writing: %+v", again)
	}
}

func TestAHandoverPreservesWhetherItsRepeatedListCounts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		entry  ListEntry
		counts bool
	}{
		{"list", ListEntry{Kind: "list"}, true},
		{"list before move", ListEntry{Kind: "list", BeforeMove: true}, false},
		{"session end", ListEntry{Kind: "session_end"}, false},
		{"session end before move", ListEntry{Kind: "session_end", BeforeMove: true}, false},
		{"move end", ListEntry{Kind: "move_end"}, false},
		{"move end before move", ListEntry{Kind: "move_end", BeforeMove: true}, false},
		{"handover", ListEntry{Kind: "handover"}, true},
		{"handover without topics", ListEntry{Kind: "handover", TopicsMissing: true}, false},
		{"handover of own end", ListEntry{Kind: "handover", OwnEnd: true}, false},
		{"handover before move", ListEntry{Kind: "handover", BeforeMove: true}, false},
		{"handover without topics of own end", ListEntry{Kind: "handover", TopicsMissing: true, OwnEnd: true}, false},
		{"handover without topics before move", ListEntry{Kind: "handover", TopicsMissing: true, BeforeMove: true}, false},
		{"handover of own end before move", ListEntry{Kind: "handover", OwnEnd: true, BeforeMove: true}, false},
		{"handover without topics of own end before move", ListEntry{Kind: "handover", TopicsMissing: true, OwnEnd: true, BeforeMove: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finished := tc.entry
			finished.LogID, finished.Number, finished.WriteID = "l", 10, "finished"
			if got := listCounts(&finished); got != tc.counts {
				t.Fatalf("finished entry counts %v, want %v: %+v", got, tc.counts, finished)
			}
			handover := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: finished, Kind: "handover", WriteID: "handover"})
			if got := listCounts(&handover.Entry); got != tc.counts {
				t.Fatalf("handover counts %v, want %v: %+v", got, tc.counts, handover)
			}
			if handover.Entry.TopicsMissing != finished.TopicsMissing || handover.Entry.BeforeMove != (finished.BeforeMove || finished.Kind == "move_end") {
				t.Fatalf("handover changed the repeated entry's flags: %+v", handover)
			}
			handover.Entry.Number = 11
			renewal := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: handover.Entry, Kind: "handover", WriteID: "renewal", Renewal: true})
			if got := listCounts(&renewal.Entry); got != tc.counts {
				t.Fatalf("renewed handover counts %v, want %v: %+v", got, tc.counts, renewal)
			}
			if renewal.Entry.TopicsMissing != handover.Entry.TopicsMissing || renewal.Entry.BeforeMove != handover.Entry.BeforeMove || renewal.Entry.OwnEnd != handover.Entry.OwnEnd {
				t.Fatalf("renewal changed the handover's flags: %+v", renewal)
			}
		})
	}
}

func TestAWaitingWritingIsNotTakenUpOrGivenAnotherGap(t *testing.T) {
	write := ListWrite{LogID: "l", Above: 10}
	for range 10 {
		got := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 9, Takeover: true, Lost: true, GapNoted: true, Now: 6000})
		if got.Send || got.TakeUp || got.NoteGap {
			t.Fatalf("waiting: %+v", got)
		}
	}
	young := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 10, Takeover: true, Lost: true, GapNoted: true, Now: 4999})
	if young.Send || young.TakeUp || young.NoteGap {
		t.Fatalf("young writing: %+v", young)
	}
	ready := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 10, Takeover: true, Lost: true, GapNoted: true, Now: 5000})
	if !ready.Send || !ready.TakeUp || ready.NoteGap {
		t.Fatalf("taken-up writing repeated its persisted gap: %+v", ready)
	}
}

func TestARenewalReadsTheLogIdentityBeforeSending(t *testing.T) {
	saved := ListEntry{LogID: "old", Number: 1, WriteID: "C", Count: 3, Kind: "list"}
	renewal := BeginListWrite(NewListWriteFacts{Finished: saved, LogID: "old", WriteID: "renewal", Kind: "list"})
	retained := saved
	retained.LogID = "new"
	blocked := BeforeListSend(ListSendFacts{Write: renewal, Finished: &saved, LogID: "new", LogLast: 1})
	if blocked.Send || blocked.TakeUp || blocked.NoteGap || !blocked.Recover || !reflect.DeepEqual(blocked.Write, renewal) {
		t.Fatalf("renewal crossed the restore before the gap: %+v", blocked)
	}
	unreconciled := BeginListWrite(NewListWriteFacts{Finished: saved, LogID: "new", WriteID: "another-renewal", Kind: "list"})
	if got := BeforeListSend(ListSendFacts{Write: unreconciled, Finished: &saved, LogID: "new", LogLast: 1}); got.Send || !got.Recover {
		t.Fatalf("the attempt's new identity hid the copy's old identity: %+v", got)
	}
	recovery := ReconcileFacts{LogID: "new", Finished: &saved, Newest: &retained, NewestRead: true, AtFinished: &retained, RowKnown: true, RecordsCurrent: true, AllSlicesPlaced: true}
	recovered := ReconcileList(recovery)
	if recovered.Status != "take_over" || !recovered.Gap || recovered.Entry == nil || recovered.Entry.LogID != "new" || recovered.Entry.WriteID != "C" {
		t.Fatalf("retained C at 1 hid the restore: %+v", recovered)
	}
	recovery.Finished, recovery.AtFinished, recovery.RecordLogID = recovered.Entry, recovered.Entry, "new"
	if ready := ReconcileList(recovery); ready.Status != "take" || ready.Gap {
		t.Fatalf("persisted restore did not permit an answer: %+v", ready)
	}
	rewrite := BeforeListRewrite(LandingFacts{LogID: "new", Finished: saved, Landing: &retained, LogLast: 1})
	if rewrite.Take == nil || !rewrite.Gap || rewrite.Rewrite != nil {
		t.Fatalf("recovery skipped the gap because C still stood: %+v", rewrite)
	}
	newer := retained
	newer.WriteID, newer.Count, newer.Number = "D", 4, 2
	recovered = ReconcileList(ReconcileFacts{LogID: "new", Finished: &saved, Newest: &newer, NewestRead: true, RowKnown: true, RecordsCurrent: true, AllSlicesPlaced: true})
	if recovered.Status != "take_over" || !recovered.Gap || recovered.Entry == nil || recovered.Entry.LogID != "new" {
		t.Fatalf("a newer retained entry hid the restore: %+v", recovered)
	}
	recovery.Finished, recovery.AtFinished, recovery.Newest, recovery.RecordLogID = recovered.Entry, recovered.Entry, &newer, "new"
	if ready := ReconcileList(recovery); ready.Status != "take" || ready.Gap {
		t.Fatalf("persisted newer entry did not permit an answer: %+v", ready)
	}
}

func TestAnInflightListAnswerKeepsItsSendingIdentity(t *testing.T) {
	saved := ListEntry{LogID: "old", Number: 1, WriteID: "C", Count: 3}
	attempt := BeginListWrite(NewListWriteFacts{Finished: saved, LogID: "old", WriteID: "next"})
	answer := attempt.Entry
	answer.Number = 2
	if !ListWriteLanded(attempt, answer) || answer.LogID != "old" {
		t.Fatalf("old sending's answer was not judged under its old identity: %+v", answer)
	}
	answer.LogID = "new"
	if ListWriteLanded(attempt, answer) {
		t.Fatal("old sending's answer was relabelled under the restored log")
	}
	for _, lost := range []bool{false, true} {
		got := BeforeListSend(ListSendFacts{Write: attempt, LogID: "new", LogLast: 100, Lost: lost, Takeover: true, Now: 6000})
		if got.Send || got.TakeUp || got.NoteGap || !got.Recover || !reflect.DeepEqual(got.Write, attempt) {
			t.Fatalf("old attempt was sent again after restore, lost %v: %+v", lost, got)
		}
	}
}

func TestEveryListSendingReadsTheCurrentIdentity(t *testing.T) {
	saved := ListEntry{LogID: "old", Number: 1, WriteID: "C", Count: 3}
	for _, kind := range []string{"list", "session_end", "handover", "renewal"} {
		attempt := BeginListWrite(NewListWriteFacts{Finished: saved, LogID: "old", WriteID: "next", Kind: kind})
		for _, lost := range []bool{false, true} {
			got := BeforeListSend(ListSendFacts{Write: attempt, Finished: &saved, LogID: "new", LogLast: 100, Lost: lost})
			if got.Send || !got.Recover || !reflect.DeepEqual(got.Write, attempt) {
				t.Fatalf("%s crossed the log identity, lost %v: %+v", kind, lost, got)
			}
		}
	}
}

func TestALostWritingNotesItsGapBeforeWaiting(t *testing.T) {
	write := ListWrite{LogID: "l", Above: 10}
	first := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 2, Lost: true, Takeover: true, Now: 6000})
	if !first.NoteGap || first.Send || first.TakeUp || first.LogBehind != 8 {
		t.Fatalf("unnoted loss hid behind the numeric wait: %+v", first)
	}
	for range 10 {
		noted := BeforeListSend(ListSendFacts{Write: first.Write, LogID: "l", LogLast: 2, Lost: true, GapNoted: true, Takeover: true, Now: 6000})
		if noted.NoteGap || noted.Send || noted.TakeUp || noted.LogBehind != 8 {
			t.Fatalf("persisted noted flag was ignored: %+v", noted)
		}
	}
	again := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 10, Lost: true, Takeover: true, Now: 6000})
	if !again.NoteGap || again.Send || again.TakeUp {
		t.Fatalf("stop before writing noted allowed sending: %+v", again)
	}
	ready := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 10, Lost: true, GapNoted: true, Takeover: true, Now: 6000})
	if !ready.Send || !ready.TakeUp || ready.NoteGap {
		t.Fatalf("persisted gap did not permit sending: %+v", ready)
	}
}
