package mailrules

import "testing"

func TestAListBaseComparesOnlyTheNewestFirstNumber(t *testing.T) {
	newest := ListEntry{LogID: "l", Number: 70, FirstNumber: 40, WriteID: "list", Count: 5, Kind: "list"}
	for _, tc := range []struct {
		name      string
		base      *LogPosition
		want      string
		gap       bool
		olderLost bool
	}{
		{"in force", &LogPosition{"l", 40}, "take", false, false},
		{"higher", &LogPosition{"l", 41}, "no_list", true, false},
		{"lower", &LogPosition{"l", 39}, "changed", false, false},
		{"another log", &LogPosition{"old", 90}, "changed", true, true},
		{"another log below first", &LogPosition{"old", 39}, "changed", false, false},
		{"null", nil, "changed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := &ListBaseRead{LogID: "l", Leader: true, First: 40, NothingForTenMinutes: true}
			if tc.base != nil {
				read.Number = tc.base.LogSeq
			}
			got := ClassifyListBase(ListBaseFacts{LogID: "l", Base: tc.base, BaseWrite: "list", Finished: &newest, NewestRead: true, Now: 100, AtBase: read})
			if got.Status != tc.want || got.Gap != tc.gap {
				t.Fatalf("base %+v: %+v", tc.base, got)
			}
			if tc.base != nil && tc.base.LogID != "l" && (got.Base != nil || got.BaseLost != tc.olderLost || got.OpenStart != tc.olderLost) {
				t.Fatalf("older base lost its recovery evidence: %+v", got)
			}
		})
	}
}

func TestAHigherBaseReadsTheLastEntryBeforeCountingLoss(t *testing.T) {
	old := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 2, Kind: "list"}
	ended := ListEntry{LogID: "l", Number: 30, WriteID: "end", Count: 4, Kind: "session_end"}
	facts := ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 20}, Finished: &old, Newest: &ended, Now: 100, AtBase: &ListBaseRead{LogID: "l", Number: 20, Leader: true, First: 30}}
	if got := ClassifyListBase(facts); got.Status != "read_last" || got.Gap || got.WholeWanted != nil {
		t.Fatalf("higher counted before reading: %+v", got)
	}
	facts.NewestRead = true
	got := ClassifyListBase(facts)
	if got.Status != "no_list" || got.Gap || got.Entry != &ended {
		t.Fatalf("the newer own end became a counting empty list: %+v", got)
	}
	ended.Number, ended.FirstNumber, ended.Count, ended.Kind = 90, 5, 1, "list"
	got = ClassifyListBase(facts)
	if got.Status != "no_list" || !got.Gap || got.Entry != &old || got.WholeWanted == nil || got.WholeWanted.Above.LogSeq != 20 {
		t.Fatalf("an older renewal hid the loss: %+v", got)
	}
}

func TestAHigherLostListIsNotHiddenByAnOwnEnd(t *testing.T) {
	for _, kind := range []string{"session_end", "move_end", "handover"} {
		t.Run(kind, func(t *testing.T) {
			entry := ListEntry{LogID: "l", Number: 30, OfList: 10, WriteID: "end", Count: 2, Kind: kind, OwnEnd: true}
			if kind != "handover" {
				entry.Number = 10
			}
			facts := ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 20}, Finished: &entry, NewestRead: true, Now: 100}
			got := ClassifyListBase(facts)
			if got.Status != "no_list" || !got.Gap || got.WholeWanted == nil || got.WholeWanted.Above.LogSeq != 20 {
				t.Fatalf("no counting list hid a higher lost number: %+v", got)
			}
			facts.WholeWanted = got.WholeWanted
			if again := ClassifyListBase(facts); !again.Gap || again.WholeWanted.Since != 100 {
				t.Fatalf("a repeated call naming the lost base omitted its gap or changed the mark: %+v", again)
			}
		})
	}
}

func TestNoCountingListTakesAWholeListOnEveryBase(t *testing.T) {
	for _, entry := range []*List{
		nil,
		{LogID: "l", Name: 10, Kind: "session_end"},
		{LogID: "l", Name: 10, Kind: "move_end"},
		{LogID: "l", Name: 30, OfList: 10, Kind: "handover", TopicsMissing: true},
		{LogID: "l", Name: 30, OfList: 10, Kind: "handover", OwnEnd: true},
		{LogID: "l", Name: 10, Kind: "list", BeforeMove: true},
	} {
		for _, base := range []*LogPosition{nil, {"l", 5}, {"l", 10}, {"l", 20}, {"old", 99}} {
			facts := ListFacts{LogID: "l", Current: entry, AllSlicesPlaced: true}
			request := ListChange{Base: base, Start: true, Add: []string{"T"}}
			if got := ChangeList(facts, request, []TopicVerdict{{Topic: "T"}}); got.Status != "no_list" || got.Write {
				t.Fatalf("entry %+v base %+v counted: %+v", entry, base, got)
			}
			request.Whole = true
			got := ChangeList(facts, request, []TopicVerdict{{Topic: "T"}})
			if !got.Write || got.List.Kind != "list" || len(got.List.Topics) != 1 || got.List.Topics[0] != "T" {
				t.Fatalf("entry %+v base %+v blocked whole recovery: %+v", entry, base, got)
			}
		}
	}
}

func TestAHandoverNamesTheListItRepeats(t *testing.T) {
	list := List{LogID: "l", Name: 90, OfList: 40, Kind: "handover", TopicList: TopicList{Topics: []string{"T"}}}
	facts := ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true}
	if seq := HeartbeatListSequence(&list); seq == nil || *seq != 40 {
		t.Fatalf("heartbeat named the handover instead of its list: %v", seq)
	}
	got := ChangeList(facts, ListChange{Base: &LogPosition{"l", 39}, Start: true}, nil)
	if got.Status != "changed" || got.List == nil || got.List.Name != 40 || list.Name != 90 {
		t.Fatalf("changed named the handover or changed its input: %+v", got)
	}
	got = ChangeList(facts, ListChange{Base: &LogPosition{"l", 40}, Start: true}, nil)
	if !got.Write || got.List.Kind != "list" {
		t.Fatalf("of_list did not count as the base in force: %+v", got)
	}
	got = ChangeList(facts, ListChange{Base: &LogPosition{"l", 50}, Start: true}, nil)
	if got.Status != "no_list" {
		t.Fatalf("handover's own number hid a lost list: %+v", got)
	}
}

func TestAHandoverUnderANewLogNamesItsNewNumber(t *testing.T) {
	old := ListEntry{LogID: "old", Number: 30, OfList: 10, WriteID: "handover", Count: 4, Kind: "handover"}
	got := BeforeListRewrite(LandingFacts{LogID: "new", Finished: old, PreviousRead: true, PreviousLogID: "old", Through: 4})
	if !got.Send {
		t.Fatalf("handover was not written back: %+v", got)
	}
	landed := got.Writing.Entry
	landed.Number = 5
	if listName(landed) != 5 || old.OfList != 10 {
		t.Fatalf("new-log handover named the old list: %+v", landed)
	}
	list := List{LogID: "new", Name: landed.Number, OfList: landed.OfList, Kind: "handover"}
	if seq := HeartbeatListSequence(&list); seq == nil || *seq != 5 {
		t.Fatalf("heartbeat named the old-log handover: %v", seq)
	}
	changed := ChangeList(ListFacts{LogID: "new", Current: &list, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"new", 4}, Start: true}, nil)
	if changed.Status != "changed" || changed.List == nil || changed.List.Name != 5 {
		t.Fatalf("changed named the old-log handover: %+v", changed)
	}
}

func TestAHandoverRenewalKeepsBothItsOwnNameAndOfList(t *testing.T) {
	old := ListEntry{LogID: "l", Number: 30, OfList: 10, WriteID: "handover", Count: 4, Kind: "handover"}
	write := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: old, Kind: "handover", WriteID: "renewal", Renewal: true})
	if write.Entry.FirstNumber != 30 || write.Entry.OfList != 10 || listName(write.Entry) != 10 {
		t.Fatalf("renewal confused the handover's name with its list: %+v", write)
	}
}
