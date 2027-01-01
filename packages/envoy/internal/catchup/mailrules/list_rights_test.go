package mailrules

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestLacksNamesTheProjectThatReturnedBeforeTheOtherProgramLooked(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	narrow := ListRights{Others: 1}
	returned := CameBack(nil, wide, 3, narrow, true, false)
	returned = CameBack(returned, narrow, 4, wide, true, false)
	entry := List{LogID: "l", Rights: wide, CameBack: returned}
	got := Lacks(wide, &entry, &LogPosition{"l", 3}, false)
	if got == nil || !slices.Equal(got.Projects, []string{"R"}) || got.Others {
		t.Fatalf("the restored list hid its narrower predecessor: %+v", got)
	}
	if got := Lacks(wide, &entry, &LogPosition{"l", 4}, false); got != nil {
		t.Fatalf("the program that knew the narrower entry got a repeated notice: %+v", got)
	}
}

func TestASecondReturnedProjectKeepsBothNamesAtTheLaterNumber(t *testing.T) {
	first := ListRights{Projects: []string{"A"}, Others: 1}
	both := ListRights{Projects: []string{"A", "B"}, Others: 1}
	returned := CameBack(nil, ListRights{Others: 1}, 10, first, true, false)
	returned = CameBack(returned, first, 20, both, true, false)
	entry := List{LogID: "l", Rights: both, CameBack: returned}
	got := Lacks(both, &entry, &LogPosition{"l", 15}, false)
	if returned.After != 20 || got == nil || !slices.Equal(got.Projects, []string{"A", "B"}) {
		t.Fatalf("the later return lost an earlier project: returned=%+v lacks=%+v", returned, got)
	}
	dropped := CameBack(returned, both, 30, first, true, false)
	if dropped == nil || dropped.After != 20 || !slices.Equal(dropped.Projects, []string{"A"}) {
		t.Fatalf("a lost project remained in came_back: %+v", dropped)
	}
	if got := CameBack(dropped, first, 40, ListRights{Others: 1}, true, false); got != nil {
		t.Fatalf("an empty return was retained: %+v", got)
	}
}

func TestReturnedRightsForgetNumbersUnderANewLogIdentity(t *testing.T) {
	rights := ListRights{Projects: []string{"A"}, Others: 1}
	before := &RightsReturn{After: 100, Projects: []string{"A"}}
	got := CameBack(before, rights, 200, rights, false, false)
	if got == nil || got.After != 0 || !slices.Equal(got.Projects, before.Projects) || before.After != 100 {
		t.Fatalf("old numbers survived a new log or input changed: before=%+v after=%+v", before, got)
	}
	entry := List{LogID: "new", Rights: rights, CameBack: got}
	for _, base := range []*LogPosition{nil, {"old", 200}} {
		if missing := Lacks(rights, &entry, base, false); missing == nil || !slices.Equal(missing.Projects, []string{"A"}) {
			t.Fatalf("an incomparable base lost the old return: %+v", missing)
		}
	}
	if missing := Lacks(rights, &entry, &LogPosition{"new", 1}, false); missing != nil {
		t.Fatalf("a comparable new-log base used old history: %+v", missing)
	}
}

func TestReturnedRightsKeepSixteenNamesAndAnOverflowWord(t *testing.T) {
	rights := ListRights{Others: 1}
	for i := range 17 {
		rights.Projects = append(rights.Projects, fmt.Sprintf("P%02d", i))
	}
	returned := CameBack(nil, ListRights{Others: 1}, 5, rights, true, false)
	if returned == nil || len(returned.Projects) != 16 || !returned.Others || returned.After != 5 {
		t.Fatalf("seventeen names were not bounded: %+v", returned)
	}
	entry := List{LogID: "l", Rights: rights, CameBack: returned}
	got := Lacks(rights, &entry, nil, false)
	if got == nil || len(got.Projects) != 16 || !got.Others {
		t.Fatalf("the unnamed returned project was hidden: %+v", got)
	}
	got.Projects[0] = "changed"
	if rights.Projects[0] != "P00" || returned.Projects[0] != "P00" {
		t.Fatal("an answer changed its caller or stored entry")
	}
}

func TestLacksDistinguishesAllThreeNonProjectMailLevels(t *testing.T) {
	for caller := uint8(0); caller <= 2; caller++ {
		for current := uint8(0); current <= 2; current++ {
			entry := List{LogID: "l", Rights: ListRights{Others: current}}
			got := Lacks(ListRights{Others: caller}, &entry, nil, false)
			if (got != nil && got.Others) != (caller > current) {
				t.Fatalf("caller level %d, entry level %d: %+v", caller, current, got)
			}
			returned := CameBack(nil, ListRights{Others: current}, 7, ListRights{Others: caller}, true, false)
			if (returned != nil && returned.Others) != (caller > current) {
				t.Fatalf("return from level %d to %d: %+v", current, caller, returned)
			}
		}
	}
}

func TestLacksNeverNamesAnotherCallersProject(t *testing.T) {
	entry := List{LogID: "l", Rights: ListRights{Projects: []string{"A"}, Others: 1}, CameBack: &RightsReturn{After: 20, Projects: []string{"A", "secret"}, Others: true}}
	got := Lacks(ListRights{Projects: []string{"A", "B"}, Others: 1}, &entry, &LogPosition{"l", 10}, false)
	if got == nil || !reflect.DeepEqual(got.Projects, []string{"A", "B"}) || !got.Others {
		t.Fatalf("missing rights leaked another project or hid an own one: %+v", got)
	}
	if got := Lacks(ListRights{}, nil, nil, false); got != nil {
		t.Fatalf("an absent entry invented missing rights: %+v", got)
	}
}

func TestNoListAfterAnOwnEndNamesTheRightsMissingInBetween(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	narrow := ListRights{Others: 1}
	returned := CameBack(nil, narrow, 4, wide, true, false)
	for _, kind := range []string{"session_end", "handover"} {
		entry := List{LogID: "l", Name: 6, Kind: kind, OwnEnd: true, Rights: wide, CameBack: returned}
		got := ChangeList(ListFacts{Current: &entry, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 3}}, nil)
		if got.Status != "no_list" || got.Lacks == nil || !slices.Equal(got.Lacks.Projects, []string{"R"}) {
			t.Fatalf("%s hid the narrower list: %+v", kind, got)
		}
	}
}

func TestProgramWritesSetReturnedRightsAndOwnEndsCarryThem(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	entry := List{LogID: "l", Name: 4, Kind: "list", ListID: "id", Rights: ListRights{Others: 1}}
	stored := ChangeList(ListFacts{Current: &entry, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 4}}, nil)
	if !stored.Write || stored.List.CameBack == nil || stored.List.CameBack.After != 4 || !slices.Equal(stored.List.CameBack.Projects, []string{"R"}) {
		t.Fatalf("the program write did not keep its return: %+v", stored)
	}
	stored.List.Name = 5
	ended := ChangeList(ListFacts{Current: stored.List, LogID: "l", AllSlicesPlaced: true}, ListChange{End: true, ListID: "id"}, nil)
	if !ended.Write || !reflect.DeepEqual(ended.List.CameBack, stored.List.CameBack) || !reflect.DeepEqual(ended.List.Rights, wide) {
		t.Fatalf("an own end changed its rights history: %+v", ended)
	}
}

func TestReturnedRightsUseTheListNumberOverAHandover(t *testing.T) {
	narrow := ListRights{Others: 1}
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	entry := List{LogID: "l", Name: 40, OfList: 12, Kind: "handover", Rights: narrow}
	got := ChangeList(ListFacts{Current: &entry, LogID: "l", Rights: wide, NewListID: "new", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 12}, Start: true}, nil)
	if !got.Write || got.List.CameBack == nil || got.List.CameBack.After != 12 {
		t.Fatalf("a handover used its own number for returned rights: %+v", got)
	}
}

func TestAReturnedNonProjectRightStaysUntilItsNoticeIsComparable(t *testing.T) {
	returned := CameBack(nil, ListRights{Others: 1}, 10, ListRights{Others: 2}, true, false)
	returned = CameBack(returned, ListRights{Others: 2}, 20, ListRights{Others: 1}, true, false)
	if returned == nil || !returned.Others || returned.After != 10 {
		t.Fatalf("a narrower list forgot an earlier non-project return: %+v", returned)
	}
	entry := List{LogID: "l", Rights: ListRights{Others: 1}, CameBack: returned}
	if got := Lacks(ListRights{Others: 1}, &entry, &LogPosition{"l", 5}, false); got == nil || !got.Others {
		t.Fatalf("an older caller lost the non-project notice: %+v", got)
	}
	if got := Lacks(ListRights{Others: 1}, &entry, &LogPosition{"l", 10}, false); got != nil {
		t.Fatalf("a comparable caller repeated the non-project notice: %+v", got)
	}
}

func TestATopicOnlyChangeKeepsTheReturnedProjectsAndTheirNumber(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	narrow := List{LogID: "l", Name: 4, Kind: "list", ListID: "id", Rights: ListRights{Others: 1}}
	restored := ChangeList(ListFacts{Current: &narrow, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 4}}, nil)
	if !restored.Write || restored.List.CameBack == nil {
		t.Fatalf("the restored project was not stored: %+v", restored)
	}
	restored.List.Name = 5
	changed := ChangeList(ListFacts{Current: restored.List, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 5}, Add: []string{"notifications.example"}}, []TopicVerdict{{Topic: "notifications.example"}})
	if !changed.Write || !slices.Contains(changed.List.Topics, "notifications.example") {
		t.Fatalf("the topic-only change was not stored: %+v", changed)
	}
	changed.List.Name = 6
	answer := ChangeList(ListFacts{Current: changed.List, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 3}}, nil)
	if changed.List.CameBack == nil || changed.List.CameBack.After != 4 || !slices.Equal(changed.List.CameBack.Projects, []string{"R"}) || answer.Status != "changed" || answer.Lacks == nil || !slices.Equal(answer.Lacks.Projects, []string{"R"}) {
		t.Fatalf("a topic-only change hid the earlier missing project: stored=%+v answer=%+v", changed, answer)
	}
}

func TestTheFirstListOfAStayDoesNotCarryReturnedRightsFromThePreviousStay(t *testing.T) {
	narrow := ListRights{Others: 1}
	wide := ListRights{Projects: []string{"R"}, Others: 2}
	for _, kind := range []string{"move_end", "session_end", "handover", "list"} {
		t.Run(kind, func(t *testing.T) {
			entry := List{LogID: "l", Name: 6, Kind: kind, BeforeMove: true, Rights: narrow, CameBack: &RightsReturn{After: 4, Projects: []string{"R"}, Others: true}}
			if got := CameBack(entry.CameBack, entry.Rights, entry.Name, wide, true, true); got != nil {
				t.Fatalf("the first list carried rights from the previous stay: %+v", got)
			}
			got := ChangeList(ListFacts{Current: &entry, LogID: "l", Rights: wide, FirstAfterMove: true, AllSlicesPlaced: true}, ListChange{Whole: true, Start: true}, nil)
			if !got.Write || got.List.CameBack != nil || !reflect.DeepEqual(got.List.Rights, wide) {
				t.Fatalf("the first list did not begin its own rights history: %+v", got)
			}
			got.List.Name = 7
			later := ChangeList(ListFacts{Current: got.List, LogID: "l", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 7}}, nil)
			if !later.Write || later.List.CameBack != nil {
				t.Fatalf("the next list invented returned rights: %+v", later)
			}
		})
	}
}

func TestNoListBeforeTheFirstListOfAStayHasNoMissingRights(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 2}
	for _, kind := range []string{"move_end", "session_end", "handover", "list"} {
		t.Run(kind, func(t *testing.T) {
			entry := List{LogID: "l", Name: 6, Kind: kind, BeforeMove: true, Rights: ListRights{Others: 1}, CameBack: &RightsReturn{After: 4, Projects: []string{"R"}, Others: true}}
			base := &LogPosition{"l", 3}
			if got := Lacks(wide, &entry, base, false); got == nil || !slices.Equal(got.Projects, []string{"R"}) || !got.Others {
				t.Fatalf("the fixture has no previous-stay missing rights: %+v", got)
			}
			if got := Lacks(wide, &entry, base, true); got != nil {
				t.Fatalf("the first no_list carried missing rights from the previous stay: %+v", got)
			}
			got := ChangeList(ListFacts{Current: &entry, LogID: "l", Rights: wide, FirstAfterMove: true, AllSlicesPlaced: true}, ListChange{Base: base}, nil)
			if got.Status != "no_list" || got.Lacks != nil {
				t.Fatalf("the first no_list did not discard previous-stay rights: %+v", got)
			}
		})
	}
}

func TestServiceWritesKeepReturnedRightsBeforeAnOldLogRequest(t *testing.T) {
	wide := ListRights{Projects: []string{"R"}, Others: 1}
	narrow := List{LogID: "old", Name: 4, Kind: "list", ListID: "id", Rights: ListRights{Others: 1}, TopicList: TopicList{Topics: []string{"closed", "kept"}}}
	restored := ChangeList(ListFacts{Current: &narrow, LogID: "old", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"old", 4}}, nil)
	if !restored.Write || restored.List.CameBack == nil {
		t.Fatalf("the restored project was not stored: %+v", restored)
	}
	restored.List.Name, restored.List.WriteID = 5, "restored"
	for _, renewal := range []bool{true, false} {
		t.Run(fmt.Sprintf("renewal=%v", renewal), func(t *testing.T) {
			service := *restored.List
			service.CameBack = CameBack(service.CameBack, service.Rights, service.Name, service.Rights, true, false)
			if !renewal {
				service.TopicList = TakeOff(service.TopicList, []TopicVerdict{{Topic: "closed", Reason: "private_project"}})
			}
			attempt := BeginListWrite(NewListWriteFacts{LogID: "old", Finished: ListEntry{LogID: "old", Number: 5, WriteID: "restored", Count: 2, Kind: "list"}, WriteID: "service", Kind: "list", Renewal: renewal, LogLast: 5})
			service.Name = 6
			if attempt.Entry.FirstNumber != 0 {
				service.Name = attempt.Entry.FirstNumber
			}
			service.WriteID = "service"
			if service.CameBack == nil || service.CameBack.After != 4 || !slices.Equal(service.CameBack.Projects, []string{"R"}) {
				t.Fatalf("the service write forgot the narrower stretch: %+v", service)
			}
			if renewal && !slices.Equal(service.Topics, []string{"closed", "kept"}) || !renewal && !slices.Equal(service.Topics, []string{"kept"}) {
				t.Fatalf("the service write changed the wrong topics: %+v", service)
			}
			answer := ChangeList(ListFacts{Current: &service, LogID: "old", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"old", 3}}, nil)
			if answer.Status != "changed" || answer.Lacks == nil || !slices.Equal(answer.Lacks.Projects, []string{"R"}) {
				t.Fatalf("the running program did not hear of the narrower stretch: %+v", answer)
			}
			service.CameBack = CameBack(service.CameBack, service.Rights, service.Name, service.Rights, false, false)
			service.LogID, service.Name = "new", 8
			answer = ChangeList(ListFacts{Current: &service, LogID: "new", Rights: wide, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"old", 100}}, nil)
			if service.CameBack == nil || service.CameBack.After != 0 || answer.Status != "changed" || answer.Lacks == nil || !slices.Equal(answer.Lacks.Projects, []string{"R"}) {
				t.Fatalf("an old-log number hid the return after the service write: entry=%+v answer=%+v", service, answer)
			}
		})
	}
}
