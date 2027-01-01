package mailrules

import "testing"

func TestEachAnswerNamesTheStayThatOwnsItsList(t *testing.T) {
	old := List{LogID: "l", Name: 4, WriteID: "old", Kind: "list", CameBy: 2, BeforeMove: true}
	facts := ListFacts{LogID: "l", Current: &old, LastWrite: "old", AllSlicesPlaced: true, CameBy: 9, FirstAfterMove: true}
	request := ListChange{Base: &LogPosition{"l", 4}, BaseWrite: "old", Start: true}
	noList := ChangeList(facts, request, nil)
	if noList.Status != "no_list" || noList.CameBy != 9 || noList.Lacks != nil {
		t.Fatalf("no_list named the preceding stay: %+v", noList)
	}
	request.Whole = true
	request.LastWrite, request.CameBy = noList.LastWrite, noList.CameBy
	stored := ChangeList(facts, request, nil)
	if !stored.Write || stored.List.CameBy != 9 || stored.List.CameBack != nil {
		t.Fatalf("the first list did not name its own stay: %+v", stored)
	}
	stored.List.Name, stored.List.WriteID = 7, "new"
	facts.Current, facts.LastWrite, facts.FirstAfterMove = stored.List, "new", false
	changed := ChangeList(facts, request, nil)
	if changed.Status != "changed" || changed.List.CameBy != 9 || changed.List.WriteID != "new" {
		t.Fatalf("a restart with an unsaved first list lost the stay: %+v", changed)
	}
	if old.CameBy != 2 || !old.BeforeMove {
		t.Fatal("answer construction changed the preceding stay")
	}
}

func TestAWholeListOfAnEarlierStayIsNotTaken(t *testing.T) {
	for _, tc := range []struct {
		name             string
		stay, made, want uint64
		status           string
	}{
		{"made_for_an_earlier_stay", 9, 7, 9, "no_list"},
		{"made_before_the_first_move", 7, 0, 7, "no_list"},
		{"made_for_this_stay", 9, 9, 0, "stored"},
		{"never_moved", 0, 0, 0, "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := ListFacts{LogID: "l", NewListID: "new", AllSlicesPlaced: true, FirstAfterMove: tc.stay != 0, CameBy: tc.stay}
			got := ChangeList(facts, ListChange{Start: true, Whole: true, CameBy: tc.made, Add: []string{"kept"}}, []TopicVerdict{{Topic: "kept"}})
			if got.Status != tc.status || got.Write != (tc.status == "stored") || got.CameBy != tc.want {
				t.Fatalf("stay %d, list made for %d: %+v", tc.stay, tc.made, got)
			}
			if got.Write && got.List.CameBy != tc.stay {
				t.Fatalf("the stored list names stay %d, want %d", got.List.CameBy, tc.stay)
			}
		})
	}
}

func TestAnAbsentStayNumberDoesNotInheritThePreviousStay(t *testing.T) {
	old := List{LogID: "l", Name: 4, Kind: "list", CameBy: 2, BeforeMove: true}
	got := ChangeList(ListFacts{LogID: "l", Current: &old, AllSlicesPlaced: true, FirstAfterMove: true}, ListChange{Start: true, Whole: true}, nil)
	if !got.Write || got.List.CameBy != 0 {
		t.Fatalf("an absent stay number was treated as unknown: %+v", got)
	}
}
