package mailrules

import (
	"math"
	"testing"
)

func TestAnImplausibleListBaseCountsAsNullWithoutHoldingTheLog(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "saved", Kind: "list"}
	facts := ListBaseFacts{LogID: "l", Finished: &entry, LogLast: 20, Base: &LogPosition{"l", 1000021}, Start: true}
	got := ClassifyListBase(facts)
	if got.Status != "changed" || got.Base != nil || !got.NumberTooHigh || !got.Gap || got.Lost || got.WholeWanted != nil {
		t.Fatalf("implausible number became a lost list or a wait: %+v", got)
	}
	facts.Start = false
	got = ClassifyListBase(facts)
	if got.Status != "changed" || !got.NumberTooHigh || got.Gap || got.Base != nil {
		t.Fatalf("ordinary call did not alarm with a null base and no gap: %+v", got)
	}
	facts.Start, facts.Base = true, &LogPosition{"old", math.MaxUint64}
	facts.AtBase = &ListBaseRead{LogID: "l", Number: math.MaxUint64, Leader: true, NothingForTenMinutes: true}
	got = ClassifyListBase(facts)
	if got.Status != "changed" || got.NumberTooHigh || !got.Gap || !got.OpenStart || !got.BaseLost || got.Base != nil {
		t.Fatalf("another log's lost list used the present log's number bound or hid its gap: %+v", got)
	}
	reconciled := ReconcileList(ReconcileFacts{LogID: "l", LogLast: 20, Finished: &entry, Newest: &entry, NewestRead: true, AtFinished: &entry, Base: &LogPosition{"l", 1000021}, Start: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if reconciled.Status != "take" || !reconciled.Gap || !reconciled.NumberTooHigh || reconciled.Base != nil || reconciled.Above.LogSeq != 10 {
		t.Fatalf("recovery waited for an implausible base: %+v", reconciled)
	}
	list := List{LogID: "l", Name: 10, Kind: "list", ContextID: "rights"}
	changed := ChangeList(ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true}, ListChange{Base: reconciled.Base, Start: true}, nil)
	if changed.Status != "changed" || changed.ContextID != "rights" {
		t.Fatalf("change did not use the judged null base: %+v", changed)
	}
	write := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: entry, LogLast: 20, WriteID: "whole", Kind: "list", Base: reconciled.Base})
	if send := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 20}); !send.Send || send.LogBehind != 0 || send.Write.Above != 10 {
		t.Fatalf("discarded base still held the sending: %+v", send)
	}
}

func TestTheListBaseCeilingUsesEveryKnownCurrentLogNumber(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*ListBaseFacts)
	}{
		{"log", func(f *ListBaseFacts) { f.LogLast = 40 }},
		{"fanout", func(f *ListBaseFacts) { f.Fanout = LogPosition{"l", 40} }},
		{"row", func(f *ListBaseFacts) { f.Row = LogPosition{"l", 40} }},
		{"copy", func(f *ListBaseFacts) { f.CopyNumbers = []LogPosition{{"old", math.MaxUint64}, {"l", 40}} }},
		{"mark", func(f *ListBaseFacts) { f.WholeWanted = &WholeWanted{Above: LogPosition{"l", 40}} }},
		{"renewal", func(f *ListBaseFacts) { f.Finished = &ListEntry{LogID: "l", Number: 40, FirstNumber: 10, Kind: "list"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := ListEntry{LogID: "l", Number: 10, Kind: "list"}
			f := ListBaseFacts{LogID: "l", Finished: &entry, NewestRead: true, Start: true, Base: &LogPosition{"l", 1000040}}
			tc.set(&f)
			got := ClassifyListBase(f)
			if got.Status != "no_list" || got.NumberTooHigh || !got.Lost || got.Base != f.Base || got.WholeWanted == nil {
				t.Fatalf("exactly one million was discarded: %+v", got)
			}
			f.Base = &LogPosition{"l", 1000041}
			if got := ClassifyListBase(f); got.Status != "changed" || !got.NumberTooHigh || got.Lost || got.Base != nil {
				t.Fatalf("one above the bound counted: %+v", got)
			}
		})
	}
	entry := ListEntry{LogID: "l", Number: 10, Kind: "list"}
	got := ClassifyListBase(ListBaseFacts{LogID: "l", Finished: &entry, NewestRead: true, Start: true, Base: &LogPosition{"l", 1000011}, Fanout: LogPosition{"old", math.MaxUint64}, Row: LogPosition{"old", math.MaxUint64}, CopyNumbers: []LogPosition{{"old", math.MaxUint64}}})
	if !got.NumberTooHigh || got.Base != nil {
		t.Fatalf("old-log evidence lifted the ceiling: %+v", got)
	}
}

func TestTheListBaseCeilingDoesNotOverflow(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, Kind: "list"}
	for _, last := range []uint64{math.MaxUint64 - 1, math.MaxUint64 - 999999, math.MaxUint64 - 1000000} {
		got := ClassifyListBase(ListBaseFacts{LogID: "l", Finished: &entry, NewestRead: true, LogLast: last, Base: &LogPosition{"l", math.MaxUint64}, Start: true})
		if got.NumberTooHigh || got.Base == nil || !got.Lost {
			t.Fatalf("valid high number overflowed at %d: %+v", last, got)
		}
	}
}

func TestChangedNamesTheCountingListsRights(t *testing.T) {
	for _, kind := range []string{"list", "handover"} {
		list := List{LogID: "l", Name: 30, OfList: 10, Kind: kind, ContextID: "counting-rights"}
		got := ChangeList(ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 9}, Start: true}, nil)
		if got.Status != "changed" || got.ContextID != "counting-rights" || got.List.ContextID != got.ContextID {
			t.Fatalf("%s changed lost its rights: %+v", kind, got)
		}
	}
}

func TestAnImplausibleBaseDoesNotRepeatAnOpenGapOrAWholeSignIn(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "saved", Kind: "list"}
	for _, whole := range []bool{false, true} {
		for _, open := range []bool{false, true} {
			facts := ListBaseFacts{LogID: "l", LogLast: 20, Finished: &entry, Base: &LogPosition{"l", 1000021}, Start: true, Whole: whole, OpenLostGap: open}
			got := ClassifyListBase(facts)
			if got.Status != "changed" || got.Base != nil || !got.NumberTooHigh || got.Gap != (!whole && !open) {
				t.Fatalf("whole %v open lost %v: %+v", whole, open, got)
			}
			recovered := ReconcileList(ReconcileFacts{LogID: "l", LogLast: 20, Finished: &entry, AtFinished: &entry, Newest: &entry, NewestRead: true, Base: facts.Base, Start: true, Whole: whole, OpenLostGap: open, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
			if recovered.Status != "take" || recovered.Base != nil || !recovered.NumberTooHigh || recovered.Gap != (!whole && !open) {
				t.Fatalf("recovery whole %v open lost %v: %+v", whole, open, recovered)
			}
		}
	}
}

func TestAJudgedBaseKeepsItsFenceWhenOnlyTheCopyKnowsItsCeiling(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "saved", Kind: "list"}
	recovered := ReconcileList(ReconcileFacts{LogID: "l", LogLast: 10, Finished: &entry, AtFinished: &entry, Newest: &entry, NewestRead: true, Base: &LogPosition{"l", 2000040}, CopyNumbers: []LogPosition{{"l", 1000040}}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if recovered.Status != "no_list" || recovered.Base == nil || recovered.NumberTooHigh || !recovered.Gap || recovered.WholeWanted == nil || recovered.WholeWanted.Above.LogSeq != 2000040 {
		t.Fatalf("the second judgement discarded a valid base: %+v", recovered)
	}
	list := List{LogID: "l", Name: 10, Kind: "list"}
	changed := ChangeList(ListFacts{LogID: "l", Current: &list, WholeWanted: recovered.WholeWanted, AllSlicesPlaced: true}, ListChange{Base: recovered.Base, Start: true, Whole: true}, nil)
	if !changed.Write {
		t.Fatalf("whole list on the judged base was not taken: %+v", changed)
	}
	write := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: entry, LogLast: 10, WriteID: "whole", Kind: "list", Base: recovered.Base})
	send := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 10})
	if send.Send || send.Write.Above != 2000040 || send.LogBehind != 2000030 {
		t.Fatalf("sending discarded the copy-proved fence: %+v", send)
	}
}

func TestAChangedListKeepsItsRightsAndANewWriteUsesItsOwn(t *testing.T) {
	list := List{LogID: "l", Name: 10, Kind: "list", ContextID: "old-rights"}
	facts := ListFacts{LogID: "l", Current: &list, ContextID: "new-rights", AllSlicesPlaced: true}
	changed := ChangeList(facts, ListChange{Base: &LogPosition{"l", 9}}, nil)
	if changed.Status != "changed" || changed.ContextID != "old-rights" {
		t.Fatalf("changed used the caller's rights: %+v", changed)
	}
	stored := ChangeList(facts, ListChange{Base: &LogPosition{"l", 10}}, nil)
	if !stored.Write || stored.List.ContextID != "new-rights" || list.ContextID != "old-rights" {
		t.Fatalf("a program's new list kept the prior writer's rights: %+v", stored)
	}
}

func TestAnImplausibleBaseRaisesAnAlarmWithoutAStart(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "saved", Kind: "list"}
	for _, tc := range []struct {
		name        string
		whole, open bool
	}{
		{"ordinary", false, false},
		{"whole", true, false},
		{"open", false, true},
		{"whole_open", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &LogPosition{"l", 1000021}
			t.Run("classification", func(t *testing.T) {
				got := ClassifyListBase(ListBaseFacts{LogID: "l", LogLast: 20, Finished: &entry, Base: base, Whole: tc.whole, OpenLostGap: tc.open})
				if got.Status != "changed" || !got.NumberTooHigh || got.Gap || got.Base != nil {
					t.Fatalf("ordinary call hid an implausible base or noted a gap: %+v", got)
				}
			})
			t.Run("reconciliation", func(t *testing.T) {
				got := ReconcileList(ReconcileFacts{LogID: "l", LogLast: 20, Finished: &entry, AtFinished: &entry, Newest: &entry, NewestRead: true, Base: base, Whole: tc.whole, OpenLostGap: tc.open, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
				if got.Status != "take" || !got.NumberTooHigh || got.Gap || got.Base != nil {
					t.Fatalf("ordinary recovery hid an implausible base or noted a gap: %+v", got)
				}
			})
		})
	}
}

func TestAnImplausibleStartGapHasAnOpenSeventyTwoHourStart(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "saved", Kind: "list"}
	for _, present := range []bool{false, true} {
		var current *ListEntry
		if present {
			current = &entry
		}
		classified := ClassifyListBase(ListBaseFacts{LogID: "l", LogLast: 20, Finished: current, Base: &LogPosition{"l", 1000021}, Start: true, Now: 900000000})
		if !classified.Gap || classified.GapSince != 640800000 || !classified.OpenStart || !classified.NumberTooHigh || classified.BaseLost {
			t.Fatalf("classification omitted the possible loss start: %+v", classified)
		}
		reconciled := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 20, Finished: current, AtFinished: current, Newest: current, NewestRead: true, Base: &LogPosition{"l", 1000021}, Start: true, Now: 900000000, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
		if !reconciled.Gap || reconciled.GapSince != 640800000 || !reconciled.OpenStart || !reconciled.NumberTooHigh || reconciled.BaseLost {
			t.Fatalf("reconciliation omitted the possible loss start: %+v", reconciled)
		}
	}
}
