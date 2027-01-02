package mailrules

import (
	"fmt"
	"reflect"
	"testing"
)

func TestAnOlderRowWaitsForFanoutWithoutAnotherRewrite(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 9, WriteID: "new", Count: 3, Kind: "list"}
	old := ListEntry{LogID: "l", Number: 3, WriteID: "old", Count: 2, Kind: "list"}
	for _, present := range []bool{false, true} {
		facts := ReconcileFacts{LogID: "l", Finished: &finished, Row: LogPosition{"l", 3}, RowID: "old", Fanout: LogPosition{"l", 8}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
		if present {
			facts.AtRow = &old
		}
		for range 10 {
			got := ReconcileList(facts)
			if got.Status != "take" || got.Gap || got.Entry.WriteID != "new" {
				t.Fatalf("fan-out behind, row present %v: %+v", present, got)
			}
		}
		facts.Fanout.LogSeq = 9
		got := ReconcileList(facts)
		if got.Status != "repair" || !got.Gap {
			t.Fatalf("fan-out reached the missing entry, row present %v: %+v", present, got)
		}
	}
}

func TestAListLostFromBothStoresWantsTheWholeOne(t *testing.T) {
	old := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2, Kind: "list"}
	for _, by := range []string{"row", "base"} {
		t.Run(by, func(t *testing.T) {
			facts := ReconcileFacts{LogID: "l", Finished: &old, AtFinished: &old, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 77}
			if by == "row" {
				facts.Row = LogPosition{"l", 5}
				facts.RowID = "lost"
				facts.Fanout = LogPosition{"l", 5}
			} else {
				facts.Base = &LogPosition{"l", 5}
			}
			if got := ReconcileList(facts); got.Status != "read_last" || got.WholeWanted != nil || got.Gap {
				t.Fatalf("did not read the last entry first: %+v", got)
			}
			facts.NewestRead = true
			facts.Newest = &old
			wantStatus := "no_list"
			if by == "row" {
				wantStatus = "take"
			}
			got := ReconcileList(facts)
			if got.Status != wantStatus || !got.Gap || got.WholeWanted == nil || got.WholeWanted.Above != (LogPosition{"l", 5}) || got.Entry == nil || got.Entry.WriteID != "old" {
				t.Fatalf("did not retain the older list while asking for the whole one: %+v", got)
			}
			list := List{LogID: "l", Name: 2, Kind: "list", TopicList: TopicList{Topics: []string{"old"}}}
			change := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: got.WholeWanted, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 2}, Add: []string{"only-change"}}, []TopicVerdict{{Topic: "only-change"}})
			if change.Status != "stored" || !change.Write || !reflect.DeepEqual(change.List.Topics, []string{"old", "only-change"}) {
				t.Fatalf("change on the in-force list did not stand: %+v", change)
			}
			whole := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: got.WholeWanted, AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Base: &LogPosition{"l", 5}, Add: []string{"restored"}}, []TopicVerdict{{Topic: "restored"}})
			if whole.Status != "stored" || !whole.Write || !reflect.DeepEqual(whole.List.Topics, []string{"restored"}) || !reflect.DeepEqual(list.Topics, []string{"old"}) {
				t.Fatalf("whole list replacement or retained input: %+v, %+v", whole, list)
			}
			write := BeginListWrite(NewListWriteFacts{Finished: old, LogID: "l", WriteID: "whole", LastCount: got.LastCount, Base: &got.WholeWanted.Above})
			wait := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 4})
			ready := BeforeListSend(ListSendFacts{Write: wait.Write, LogID: "l", LogLast: 5})
			if wait.Send || wait.LogBehind != 1 || !ready.Send || ready.Write.Above != 5 {
				t.Fatalf("whole list below the lost number: %+v, %+v", wait, ready)
			}
			newest := ListEntry{LogID: "l", Number: 6, WriteID: "found", Count: 4, Kind: "session_end"}
			facts.Newest = &newest
			facts.AtBase = &ListBaseRead{LogID: "l", Number: 5, Leader: true, First: 6}
			got = ReconcileList(facts)
			if got.Status != "take_over" || got.WholeWanted != nil || got.Entry.Kind != "session_end" {
				t.Fatalf("a last entry that is new enough was ignored: %+v", got)
			}
		})
	}
}

func TestABackupListNeverPassesForTheWholeList(t *testing.T) {
	entry := ListEntry{LogID: "new", Number: 3, WriteID: "backup", Count: 3, Kind: "handover"}
	got := ReconcileList(ReconcileFacts{LogID: "new", Newest: &entry, NewestRead: true, BackupReached: true, BothStoresChanged: true, RowKnown: true, AllSlicesPlaced: true, Now: 99})
	if got.Status != "take_over" || got.Entry == nil || got.Entry.Kind != "handover" || got.WholeWanted == nil || !got.Gap {
		t.Fatalf("backup passed for the whole list: %+v", got)
	}
	for day := int64(1); day <= 4; day++ {
		if !RenewList(RenewalFacts{Now: day * 86400000, LastWritten: (day - 1) * 86400000, Present: true}) {
			t.Fatalf("backup list not renewed on day %d", day)
		}
	}
}

func TestAnAgedOutListKeepsItsRunningCount(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 3, WriteID: "old", Count: 10}
	got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &entry, Row: LogPosition{"l", 3}, RowID: "old", Fanout: LogPosition{"l", 4}, RowExpired: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if got.Status != "no_list" || got.LastCount != 10 || got.Entry != nil || !got.Gap {
		t.Fatalf("aged-out list: %+v", got)
	}
	write := BeginListWrite(NewListWriteFacts{LastCount: got.LastCount, LogID: "l", WriteID: "new"})
	if write.Entry.Count != 11 {
		t.Fatalf("count restarted: %+v", write)
	}
}

func TestAnAgedOutListSaysNothingOfTheEntryAfterIt(t *testing.T) {
	t.Parallel()
	before := ListEntry{LogID: "l", Number: 10, WriteID: "P", Count: 5, Kind: "list"}
	for _, kind := range []string{"handover", "list"} {
		for _, aged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, aged=%t", kind, aged), func(t *testing.T) {
				t.Parallel()
				lost := ListEntry{LogID: "l", Number: 90, WriteID: "Q", Count: 6, Kind: kind}
				f := ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 99, Finished: &lost, Before: &before, NewestRead: true, Row: LogPosition{"l", 10}, RowID: "P", RowExpired: aged, Fanout: LogPosition{"l", 95}, Copied: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 900000000}
				if !aged {
					f.Newest, f.AtRow = &before, &before
				}
				got := ReconcileList(f)
				if got.Status != "repair" || got.Entry == nil || got.Entry.WriteID != "Q" || !got.Gap || got.GapSince != 640800000 {
					t.Fatalf("the log has lost the entry after the list of the row: %+v", got)
				}
			})
		}
	}
}

func TestWholeWantedStaysAcrossAnOwnEnd(t *testing.T) {
	wanted := &WholeWanted{Above: LogPosition{"l", 12}, Since: 77}
	old := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2}
	got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &old, Newest: &old, NewestRead: true, WholeWanted: wanted, Base: &LogPosition{"l", 10}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 99})
	if got.Status != "no_list" || !got.Gap || got.WholeWanted.Above.LogSeq != 12 || got.WholeWanted.Since != 77 {
		t.Fatalf("the lost-base call omitted its gap or changed the whole-list mark: %+v", got)
	}
	list := List{LogID: "l", Name: 2, ListID: "program", Kind: "list"}
	end := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: wanted, AllSlicesPlaced: true}, ListChange{End: true, ListID: "program"}, nil)
	if !end.Write || end.List.Kind != "session_end" {
		t.Fatalf("end did not stand: %+v", end)
	}
	finished := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2, Kind: "list"}
	ended := ListEntry{LogID: "l", Number: 13, WriteID: "end", Count: 3, Kind: "session_end"}
	if mark, gap := WholeWantedAfterList(wanted, finished, ended, true); mark != wanted || gap != nil {
		t.Fatal("own end cleared the mark or invented a finishing gap")
	}
}

func TestANewerLowRowIsWrittenAboveTheOldKnownNumber(t *testing.T) {
	saved := ListEntry{LogID: "l", Number: 9, WriteID: "saved", Count: 2}
	row := ListEntry{LogID: "l", Number: 3, WriteID: "newer", Count: 3, Kind: "handover"}
	late := ListEntry{LogID: "l", Number: 4, WriteID: "late", Count: 1}
	seen := ReconcileList(ReconcileFacts{LogID: "l", Finished: &saved, Row: LogPosition{"l", 3}, RowID: "newer", AtRow: &row, Newest: &late, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if seen.Status != "repair" || seen.Entry.WriteID != "newer" || seen.Above.LogSeq != 9 {
		t.Fatalf("newer row: %+v", seen)
	}
	got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: saved, Recovered: seen.Entry, Landing: &late, Above: &seen.Above, LogLast: 9, AtFirst: &ListBaseRead{LogID: "l", Number: 3, First: 1, Leader: true, SessionMatches: true, Entry: &row}})
	if !got.Send || got.Take != nil || got.Writing.Entry.WriteID != "newer" || got.Writing.Entry.Kind != "handover" || got.Writing.Above != 9 || got.Writing.After != 4 {
		t.Fatalf("newer row was replaced by the late list: %+v", got)
	}
}

func TestTheLastLogEntryWinsATieWithoutAFinishedOneAtThatCount(t *testing.T) {
	saved := ListEntry{LogID: "l", Number: 1, WriteID: "saved", Count: 1}
	row := ListEntry{LogID: "l", Number: 3, WriteID: "row", Count: 3}
	last := ListEntry{LogID: "l", Number: 4, WriteID: "last", Count: 3}
	got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &saved, Newest: &last, Row: LogPosition{"l", 3}, RowID: "row", AtRow: &row, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if got.Status != "take_over" || got.Entry.WriteID != "last" {
		t.Fatalf("row won the tie without a finished copy at its count: %+v", got)
	}
}

func TestWholeWantedNamesTheHeartbeatListAndRenewsTheOlderOne(t *testing.T) {
	list := List{LogID: "l", Name: 2, Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}
	wanted := &WholeWanted{Above: LogPosition{"l", 9}, Since: 1000}
	if seq := HeartbeatListSequence(&list); seq == nil || *seq != 2 {
		t.Fatalf("older in-force list number: %v", seq)
	}
	if seq := HeartbeatListSequence(nil); seq != nil {
		t.Fatalf("missing list advertised as %d", *seq)
	}
	for _, tc := range []struct {
		now, written int64
		want         bool
	}{{60999, 500, false}, {61000, 500, true}, {61000, 1000, true}, {61000, 61000, false}} {
		facts := RenewalFacts{Now: tc.now, LastWritten: tc.written, WholeWanted: wanted}
		got := RenewList(facts)
		if got != tc.want {
			t.Fatalf("at %d written %d: %v", tc.now, tc.written, got)
		}
	}
	entry := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2, Kind: "list"}
	write := BeginListWrite(NewListWriteFacts{Finished: entry, LogID: "l", WriteID: "renewal", Base: &wanted.Above})
	if send := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 8}); send.Send || send.LogBehind != 1 {
		t.Fatalf("renewal went below the loss: %+v", send)
	}
	if send := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: 9}); !send.Send || send.Write.Above != 9 {
		t.Fatalf("renewal did not go above the loss: %+v", send)
	}
	if !reflect.DeepEqual(list.Topics, []string{"kept"}) || wanted.Above.LogSeq != 9 {
		t.Fatal("renewal changed the older topics or cleared whole_wanted")
	}
}

func TestABackupAndNewLogAlwaysWantTheWholeList(t *testing.T) {
	old := ListEntry{LogID: "old", Number: 2, WriteID: "C", Count: 3, Kind: "list"}
	restored := old
	restored.LogID = "new"
	for _, current := range []bool{false, true} {
		got := ReconcileList(ReconcileFacts{LogID: "new", Finished: &old, Newest: &restored, NewestRead: true, AtFinished: &restored, Row: LogPosition{"new", 2}, RowID: "C", AtRow: &restored, RecordsCurrent: current, BackupReached: true, BothStoresChanged: true, RowKnown: true, AllSlicesPlaced: true, Now: 77})
		if got.Status != "take_over" || got.WholeWanted == nil || !got.Gap || got.Entry == nil || got.Entry.WriteID != "C" || got.Entry.LogID != "new" {
			t.Fatalf("same copy, row and log, current %v: %+v", current, got)
		}
	}
}

func TestWholeWantedKeepsItsFenceWhileEachLostBaseCallNotesAGap(t *testing.T) {
	for _, base := range []uint64{10, 12} {
		wanted := &WholeWanted{Above: LogPosition{"l", 12}, Since: 77}
		old := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2}
		got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &old, Newest: &old, NewestRead: true, WholeWanted: wanted, Base: &LogPosition{"l", base}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 99})
		if got.Status != "no_list" || !got.Gap || got.WholeWanted.Above.LogSeq != 12 || got.WholeWanted.Since != 77 {
			t.Fatalf("same or lower lost base omitted its call's gap or changed the mark: %+v", got)
		}
		if seq := HeartbeatListSequence(&List{Name: 2}); seq == nil || *seq != 2 {
			t.Fatalf("older list was hidden after repeated loss: %v", seq)
		}
	}
}
