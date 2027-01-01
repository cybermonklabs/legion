package mailrules

import (
	"reflect"
	"testing"
)

func TestAWholeListFromBeforeAnOwnEndCannotUndoIt(t *testing.T) {
	renewed := List{LogID: "l", Name: 4, WriteID: "renewal", FirstWrite: "list", Kind: "list", ListID: "program", TopicList: TopicList{Topics: []string{"kept"}}}
	end := ChangeList(ListFacts{Current: &renewed, LogID: "l", LastWrite: "list", AllSlicesPlaced: true}, ListChange{End: true, ListID: "program"}, nil)
	if !end.Write || end.Status != "ended" || end.List == nil || end.List.FirstWrite != "" {
		t.Fatalf("own end carried the renewed list's first writing: %+v", end)
	}
	end.List.Name, end.List.WriteID = 8, "end"
	entry := end.List.entry()
	facts := ListFacts{Current: end.List, LogID: "l", LastWrite: LastListWrite(&entry), AllSlicesPlaced: true, NewListID: "new"}
	request := ListChange{Start: true, Whole: true, LastWrite: "list", Base: &LogPosition{"l", 4}, BaseWrite: "list", Add: []string{"restored"}}
	got := ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
	if got.Write || got.Status != "no_list" || got.LastWrite != "end" || got.List != nil {
		t.Fatalf("the late whole list undid the own end: %+v", got)
	}
	request.LastWrite = got.LastWrite
	fresh := ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
	if !fresh.Write || fresh.Status != "stored" || !reflect.DeepEqual(fresh.List.Topics, []string{"restored"}) || fresh.List.FirstWrite != "" {
		t.Fatalf("the whole retry on the own end was not taken: %+v", fresh)
	}
	if len(end.List.Topics) != 0 || renewed.FirstWrite != "list" || !reflect.DeepEqual(renewed.Topics, []string{"kept"}) {
		t.Fatal("the late request changed a standing entry")
	}
}

func TestAWholeListFromBeforeAHandoverRepeatingAnOwnEndCannotUndoIt(t *testing.T) {
	for _, renewed := range []bool{false, true} {
		list := List{LogID: "l", Name: 12, WriteID: "handover", Kind: "handover", OwnEnd: true, OfList: 8, OfWrite: "end"}
		if renewed {
			list.WriteID, list.FirstWrite = "handover-renewal", "handover"
		}
		entry := list.entry()
		facts := ListFacts{Current: &list, LogID: "l", LastWrite: LastListWrite(&entry), AllSlicesPlaced: true}
		request := ListChange{Start: true, Whole: true, LastWrite: "end", Add: []string{"restored"}}
		got := ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
		if got.Write || got.Status != "no_list" || got.LastWrite != "handover" || got.List != nil {
			t.Fatalf("the handover used of_write or its renewal id (renewed %t): %+v", renewed, got)
		}
		request.LastWrite = got.LastWrite
		fresh := ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
		if !fresh.Write || fresh.Status != "stored" || fresh.List.Kind != "list" || !reflect.DeepEqual(fresh.List.Topics, []string{"restored"}) {
			t.Fatalf("the whole retry on the handover was not taken (renewed %t): %+v", renewed, fresh)
		}
	}
}

func TestWholeListLastWriteNullMatchesOnlyNoEntry(t *testing.T) {
	for _, tc := range []struct {
		name, current, request string
		write                  bool
	}{
		{"both null", "", "", true},
		{"new entry after null", "end", "", false},
		{"entry disappeared", "", "end", false},
		{"matching entry without counting list", "end", "end", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ChangeList(ListFacts{LogID: "l", LastWrite: tc.current, AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, LastWrite: tc.request}, nil)
			if got.Write != tc.write || tc.write && got.Status != "stored" || !tc.write && (got.Status != "no_list" || got.LastWrite != tc.current) {
				t.Fatalf("nullable last writing comparison: %+v", got)
			}
		})
	}
	if got := LastListWrite(nil); got != "" {
		t.Fatalf("no entry named a last writing: %q", got)
	}
}

func TestAWholeListNamesTheFirstWritingAcrossRenewalAndRewrite(t *testing.T) {
	for _, logID := range []string{"l", "recovered"} {
		list := List{LogID: logID, Name: 2, WriteID: "copy", FirstWrite: "first", Kind: "list"}
		entry := list.entry()
		facts := ListFacts{Current: &list, LogID: logID, LastWrite: LastListWrite(&entry), AllSlicesPlaced: true}
		request := ListChange{Start: true, Whole: true, LastWrite: "first", Base: &LogPosition{logID, 5}, Add: []string{"restored"}}
		got := ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
		if !got.Write || got.Status != "stored" || got.List.FirstWrite != "" || got.List.WriteID != "" {
			t.Fatalf("a service copy invalidated the whole response (%s): %+v", logID, got)
		}
		request.LastWrite = "stale"
		got = ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
		if got.Write || got.Status != "no_list" || got.LastWrite != "first" {
			t.Fatalf("the lost-base no_list did not name the first writing: %+v", got)
		}
		request.Base, request.BaseWrite = &LogPosition{logID, 2}, "first"
		got = ChangeList(facts, request, []TopicVerdict{{Topic: "restored"}})
		if got.Write || got.Status != "changed" || got.List == nil || got.List.WriteID != "first" || HeartbeatListWrite(&list) != "first" {
			t.Fatalf("a late whole changed a counting renewed list: %+v", got)
		}
	}
}
