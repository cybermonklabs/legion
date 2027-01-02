package mailrules

import (
	"reflect"
	"testing"
)

func TestAWholeLostListReplacesOnlyAnOlderList(t *testing.T) {
	wanted := &WholeWanted{Above: LogPosition{"l", 20}, Since: 100}
	for _, tc := range []struct {
		name         string
		newest, base uint64
		status       string
		write        bool
	}{
		{"still lost", 10, 20, "stored", true},
		{"in force", 20, 20, "changed", false},
		{"another program came first", 30, 20, "changed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := List{LogID: "l", Name: tc.newest, Kind: "list", TopicList: TopicList{Topics: []string{"newest"}}}
			got := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: wanted, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", tc.base}, Start: true, Whole: true, Add: []string{"host"}}, []TopicVerdict{{Topic: "host"}})
			if got.Status != tc.status || got.Write != tc.write {
				t.Fatalf("whole lost base: %+v", got)
			}
			if tc.write && !reflect.DeepEqual(got.List.Topics, []string{"host"}) {
				t.Fatalf("whole did not replace the list: %+v", got)
			}
			if !reflect.DeepEqual(list.Topics, []string{"newest"}) || wanted.Above.LogSeq != 20 {
				t.Fatal("whole changed its input")
			}
		})
	}
}

func TestAMarkWithoutANumberStillComparesSameLogBases(t *testing.T) {
	wanted := &WholeWanted{Above: LogPosition{LogID: "l"}, Every: true, Since: 100}
	list := List{LogID: "l", Name: 20, Kind: "list", TopicList: TopicList{Topics: []string{"backup"}}}
	facts := ListFacts{Current: &list, LogID: "l", WholeWanted: wanted, AllSlicesPlaced: true}
	for _, tc := range []struct {
		name            string
		base            *LogPosition
		ordinary, whole string
	}{
		{"null", nil, "no_list", "stored"},
		{"another log", &LogPosition{"old", 99}, "no_list", "stored"},
		{"lower", &LogPosition{"l", 10}, "changed", "changed"},
		{"equal", &LogPosition{"l", 20}, "stored", "changed"},
		{"higher", &LogPosition{"l", 30}, "no_list", "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := ListChange{Base: tc.base, Start: true, Add: []string{"host"}}
			if got := ChangeList(facts, request, []TopicVerdict{{Topic: "host"}}); got.Status != tc.ordinary {
				t.Fatalf("ordinary: %+v", got)
			}
			request.Whole = true
			got := ChangeList(facts, request, []TopicVerdict{{Topic: "host"}})
			if got.Status != tc.whole {
				t.Fatalf("whole: %+v", got)
			}
			if got.Write && !reflect.DeepEqual(got.List.Topics, []string{"host"}) {
				t.Fatalf("whole kept the backup's topics: %+v", got)
			}
		})
	}
}

func TestAnInForceChangeKeepsTheMarkUntilItsFinishedWrite(t *testing.T) {
	list := List{LogID: "l", Name: 10, Kind: "list", TopicList: TopicList{Topics: []string{"U"}}}
	wanted := &WholeWanted{Above: LogPosition{"l", 20}, Every: true, Since: 100}
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 5, Kind: "list"}
	got := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: wanted, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 10}, Add: []string{"T"}}, []TopicVerdict{{Topic: "T"}})
	if !got.Write || !reflect.DeepEqual(got.List.Topics, []string{"U", "T"}) {
		t.Fatalf("in-force change was blocked: %+v", got)
	}
	write := BeginListWrite(NewListWriteFacts{Finished: finished, LogID: "l", WriteID: "change", Kind: "list", Above: &wanted.Above})
	if wanted.Above.LogSeq != 20 || write.Above != 20 {
		t.Fatalf("beginning changed the mark or lost its fence: %+v, %+v", wanted, write)
	}
	next := write.Entry
	next.Number = 21
	if mark, gap := WholeWantedAfterList(wanted, finished, next, true); mark != nil || gap == nil || *gap != 100 {
		t.Fatal("finishing a proved program list kept the mark or omitted its gap")
	}
}

func TestOnlyAProvedProgramListClearsTheWholeListMark(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 5, Kind: "list"}
	wanted := &WholeWanted{Above: LogPosition{"l", 20}, Every: true, Since: 100}
	for _, tc := range []struct {
		name           string
		latest         ListEntry
		program, clear bool
	}{
		{"proved change", ListEntry{LogID: "l", Number: 30, WriteID: "change", Count: 6, Kind: "list"}, true, true},
		{"unproved takeover", ListEntry{LogID: "l", Number: 30, WriteID: "change", Count: 6, Kind: "list"}, false, false},
		{"closed topic", ListEntry{LogID: "l", Number: 30, WriteID: "closed", Count: 6, Kind: "list"}, false, false},
		{"renewal", ListEntry{LogID: "l", Number: 30, FirstNumber: 10, WriteID: "renewal", Count: 6, Kind: "list"}, true, false},
		{"write back", ListEntry{LogID: "l", Number: 30, WriteID: "old", Count: 5, Kind: "list"}, true, false},
		{"handover", ListEntry{LogID: "l", Number: 30, OfList: 10, WriteID: "handover", Count: 6, Kind: "handover"}, true, false},
		{"own end", ListEntry{LogID: "l", Number: 30, WriteID: "end", Count: 6, Kind: "session_end"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &finished, Newest: &tc.latest, NewestRead: true, WholeWanted: wanted, ProgramList: tc.program, Base: &LogPosition{"l", 10}, BaseWrite: "old", AtBase: &ListBaseRead{LogID: "l", Number: 10, Leader: true, SessionMatches: true, Entry: &finished}, Row: LogPosition{"l", tc.latest.Number}, RowID: tc.latest.WriteID, AtRow: &tc.latest, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
			if got.Status != "take_over" || (got.WholeWanted == nil) != tc.clear || tc.clear && (!got.Gap || got.GapSince != 100 || got.OpenStart) {
				t.Fatalf("mark lifetime: %+v", got)
			}
		})
	}
}

func TestANewLogDropsOnlyTheMarkNumberUntilWholeRecovery(t *testing.T) {
	old := &WholeWanted{Above: LogPosition{"old", 20}, Since: 100}
	finished := ListEntry{LogID: "old", Number: 30, WriteID: "saved", Count: 5, Kind: "list"}
	got := ReconcileList(ReconcileFacts{LogID: "new", Finished: &finished, WholeWanted: old, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 200})
	if got.Status != "repair" || !got.Gap || got.WholeWanted == nil || got.WholeWanted.Above != (LogPosition{}) || !got.WholeWanted.Every {
		t.Fatalf("old log number survived: %+v", got)
	}
	list := List{LogID: "new", Name: 2, Kind: "list", TopicList: TopicList{Topics: []string{"backup"}}}
	facts := ListFacts{Current: &list, LogID: "new", WholeWanted: got.WholeWanted, AllSlicesPlaced: true}
	if ordinary := ChangeList(facts, ListChange{Base: &LogPosition{"old", 30}}, nil); ordinary.Status != "no_list" || ordinary.Write {
		t.Fatalf("old-log base counted: %+v", ordinary)
	}
	whole := ChangeList(facts, ListChange{Start: true, Whole: true, Base: &LogPosition{"old", 30}, Add: []string{"host"}}, []TopicVerdict{{Topic: "host"}})
	if !whole.Write || !reflect.DeepEqual(whole.List.Topics, []string{"host"}) {
		t.Fatalf("new log blocked whole recovery: %+v", whole)
	}
	if old.Above != (LogPosition{"old", 20}) {
		t.Fatal("recovery changed input mark")
	}
}

func TestAWholeListWriteWaitsAboveItsBaseAndTheMarkedNumber(t *testing.T) {
	for _, base := range []uint64{15, 25} {
		wanted := LogPosition{"l", 20}
		write := BeginListWrite(NewListWriteFacts{Finished: ListEntry{LogID: "l", Number: 10, Count: 5, WriteID: "old"}, LogID: "l", WriteID: "whole", Kind: "list", Base: &LogPosition{"l", base}, Above: &wanted})
		highest := max(uint64(20), base)
		if send := BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: highest - 1}); send.Send || send.LogBehind != 1 {
			t.Fatalf("whole did not wait above both numbers: %+v", send)
		}
		write = BeforeListSend(ListSendFacts{Write: write, LogID: "l", LogLast: highest}).Write
		found := write.Entry
		found.Number = highest
		if ListWriteLanded(write, found) {
			t.Fatalf("whole landed at its fence: %+v", found)
		}
		found.Number++
		if !ListWriteLanded(write, found) {
			t.Fatalf("whole above both fences was refused: %+v", found)
		}
	}
}

func TestALostNumberDoesNotReplaceTheEveryFact(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 1, Kind: "list"}
	wanted := &WholeWanted{Every: true, Since: 100}
	facts := ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 20}, Finished: &entry, NewestRead: true, WholeWanted: wanted, Now: 200}
	lost := ClassifyListBase(facts)
	if !lost.Gap || lost.WholeWanted == nil || !lost.WholeWanted.Every || lost.WholeWanted.Above != (LogPosition{"l", 20}) {
		t.Fatalf("number replaced every: %+v", lost)
	}
	facts.Base, facts.WholeWanted = nil, lost.WholeWanted
	if got := ClassifyListBase(facts); got.Status != "no_list" || got.Gap {
		t.Fatalf("null base ignored every beside above: %+v", got)
	}
	facts.Base = &LogPosition{"l", 10}
	facts.BaseWrite = entry.WriteID
	if got := ClassifyListBase(facts); got.Status != "take" || got.Gap {
		t.Fatalf("every rejected the base in force: %+v", got)
	}
	if wanted.Above != (LogPosition{}) || !wanted.Every {
		t.Fatal("classification changed its input mark")
	}
}

func TestOnlyEveryAsksANullBaseForAWholeList(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, Kind: "list"}
	for _, every := range []bool{false, true} {
		for _, above := range []uint64{0, 20} {
			wanted := &WholeWanted{Above: LogPosition{"l", above}, Every: every, Since: 100}
			got := ClassifyListBase(ListBaseFacts{LogID: "l", Finished: &entry, NewestRead: true, WholeWanted: wanted})
			want := "changed"
			if every {
				want = "no_list"
			}
			if got.Status != want {
				t.Fatalf("every %v above %d: %+v", every, above, got)
			}
		}
	}
}

func TestABothStoreRestoreKeepsEveryBesideALaterLostNumber(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "backup", Count: 1, Kind: "list"}
	facts := ReconcileFacts{LogID: "l", Newest: &entry, NewestRead: true, BothStoresChanged: true, BackupReached: true, RowKnown: true, AllSlicesPlaced: true, Now: 100}
	restored := ReconcileList(facts)
	if restored.Status != "take_over" || !restored.Gap || restored.WholeWanted == nil || !restored.WholeWanted.Every {
		t.Fatalf("restore did not ask every program: %+v", restored)
	}
	facts.Finished, facts.AtFinished, facts.RecordsCurrent, facts.BothStoresChanged = &entry, &entry, true, false
	facts.Row, facts.RowID = LogPosition{"l", 20}, "lost"
	facts.WholeWanted, facts.Now = restored.WholeWanted, 200
	lost := ReconcileList(facts)
	if lost.Status != "no_list" || !lost.Gap || lost.WholeWanted == nil || !lost.WholeWanted.Every || lost.WholeWanted.Above != facts.Row {
		t.Fatalf("row loss replaced every: %+v", lost)
	}
	facts.WholeWanted, facts.NotedListLost = lost.WholeWanted, lost.NotedListLost
	again := ReconcileList(facts)
	if again.Gap || again.WholeWanted == nil || !again.WholeWanted.Every || again.WholeWanted.Since != 200 {
		t.Fatalf("row loss repeated or dropped every: %+v", again)
	}
	facts.Row, facts.RowID = LogPosition{}, ""
	facts.Base = &LogPosition{"l", 10}
	facts.BaseWrite = facts.Finished.WriteID
	if got := ReconcileList(facts); got.Status != "take" || got.Gap || !got.WholeWanted.Every {
		t.Fatalf("base in force stopped counting after recovery: %+v", got)
	}
}

func TestABothStoreRestoreDoesNotReuseAnOldMarkOrRepeatItsRecordGap(t *testing.T) {
	entry := ListEntry{LogID: "new", Number: 10, WriteID: "backup", Count: 1, Kind: "list"}
	old := &WholeWanted{Above: LogPosition{"old", 30}, Every: true, Since: 50}
	facts := ReconcileFacts{LogID: "new", RecordLogID: "old", Newest: &entry, NewestRead: true, BothStoresChanged: true, BackupReached: true, RowKnown: true, AllSlicesPlaced: true, WholeWanted: old, Now: 100}
	first := ReconcileList(facts)
	if first.Status != "take_over" || !first.Gap || first.WholeWanted == nil || !first.WholeWanted.Every || first.WholeWanted.Above != (LogPosition{}) || first.WholeWanted.Since != 100 {
		t.Fatalf("restore reused the old mark as its gap evidence: %+v", first)
	}
	facts.RecordLogID, facts.WholeWanted, facts.Now = "new", first.WholeWanted, 200
	second := ReconcileList(facts)
	if second.Gap || !reflect.DeepEqual(second.WholeWanted, first.WholeWanted) {
		t.Fatalf("record-first retry repeated its gap or moved the renewal: %+v", second)
	}
	facts.WholeWanted = nil
	if got := ReconcileList(facts); got.Gap || got.WholeWanted == nil || !got.WholeWanted.Every {
		t.Fatalf("stop before the first copy write lost every or repeated the gap: %+v", got)
	}
}

func TestAWholeListIsTakenOnlyWhereTheOrdinaryCallHasNoList(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current *List
		base    *LogPosition
		write   string
		wanted  *WholeWanted
	}{
		{"matching list", &List{LogID: "l", Name: 10, WriteID: "list", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}, &LogPosition{"l", 10}, "list", nil},
		{"empty matching list", &List{LogID: "l", Name: 10, WriteID: "list", Kind: "list"}, &LogPosition{"l", 10}, "list", nil},
		{"matching handover", &List{LogID: "l", Name: 20, OfList: 10, WriteID: "handover", OfWrite: "list", Kind: "handover", TopicList: TopicList{Topics: []string{"kept"}}}, &LogPosition{"l", 10}, "list", nil},
		{"matching list with whole wanted", &List{LogID: "l", Name: 10, WriteID: "list", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}, &LogPosition{"l", 10}, "list", &WholeWanted{Above: LogPosition{"l", 15}, Since: 77}},
		{"null base with counting list", &List{LogID: "l", Name: 10, WriteID: "list", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}, nil, "", nil},
		{"equal replaced write", &List{LogID: "l", Name: 10, WriteID: "list", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}, &LogPosition{"l", 10}, "lost", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ListFacts{LogID: "l", Current: tc.current, WholeWanted: tc.wanted, AllSlicesPlaced: true}
			ordinary := ChangeList(f, ListChange{Base: tc.base, BaseWrite: tc.write, Start: true}, nil)
			if ordinary.Status == "no_list" {
				t.Fatalf("fixture does not have a counting list: %+v", ordinary)
			}
			whole := ChangeList(f, ListChange{Base: tc.base, BaseWrite: tc.write, Start: true, Whole: true, Add: []string{"replacement"}, Remove: []string{"kept"}}, []TopicVerdict{{Topic: "replacement"}})
			if whole.Status != "changed" || whole.Write || whole.List == nil || !reflect.DeepEqual(whole.List.Topics, tc.current.Topics) || whole.List.WriteID != "list" {
				t.Fatalf("whole overwrote a list that the ordinary call could use: %+v", whole)
			}
		})
	}
}
