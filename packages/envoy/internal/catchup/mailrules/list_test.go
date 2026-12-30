package mailrules

import (
	"reflect"
	"strings"
	"testing"
)

func TestALateRequestUndoesNoNewerOne(t *testing.T) {
	list := List{LogID: "l", Name: 8, ListID: "program", Kind: "list", TopicList: TopicList{Topics: []string{"a"}}}
	for _, tc := range []struct {
		name    string
		current *List
		r       ListChange
		status  string
		write   bool
	}{
		{"on base", &list, ListChange{Base: &LogPosition{"l", 8}}, "stored", true},
		{"late base", &list, ListChange{Base: &LogPosition{"l", 7}, Remove: []string{"a"}}, "changed", false},
		{"other log", &list, ListChange{Base: &LogPosition{"old", 8}}, "changed", false},
		{"start unknown base", &list, ListChange{Start: true}, "changed", false},
		{"no list", nil, ListChange{Start: true}, "no_list", false},
		{"whole", nil, ListChange{Start: true, Whole: true}, "stored", true},
		{"whole over list", &list, ListChange{Start: true, Whole: true}, "changed", false},
		{"late end", &list, ListChange{End: true, ListID: "old"}, "ended", false},
		{"end", &list, ListChange{End: true, ListID: "program"}, "ended", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ChangeList(ListFacts{Current: tc.current, LogID: "l", NewListID: "new", AllSlicesPlaced: true}, tc.r, nil)
			if got.Status != tc.status || got.Write != tc.write {
				t.Fatalf("got %+v", got)
			}
		})
	}
	list.Kind = "handover"
	list.OfList = 6
	if got := ChangeList(ListFacts{Current: &list, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 6}}, nil); got.Status != "unavailable" {
		t.Fatalf("change took back handover: %+v", got)
	}
	if got := ChangeList(ListFacts{Current: &list, LogID: "l", NewListID: "new", AllSlicesPlaced: true}, ListChange{Start: true, Base: &LogPosition{"l", 6}}, nil); got.Status != "stored" || got.List.Kind != "list" || got.List.ListID != "new" {
		t.Fatalf("sign-in failed: %+v", got)
	}
	if got := ChangeList(ListFacts{Current: &list, AllSlicesPlaced: true}, ListChange{End: true, ListID: "program"}, nil); got.Write {
		t.Fatal("late end overwrote handover")
	}
}

func TestAListAboveTheLimit(t *testing.T) {
	huge := strings.Repeat("x", 64001)
	got := ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Add: []string{huge, "small"}}, []TopicVerdict{{Topic: huge}, {Topic: "small"}})
	if got.Status != "stored" || !reflect.DeepEqual(got.List.Topics, []string{"small"}) || len(got.Refused) != 1 || got.Refused[0].Reason != "list_full" {
		t.Fatalf("whole: %+v", got)
	}
	list := List{LogID: "l", Name: 1, Kind: "list", TopicList: TopicList{Topics: []string{"old"}}}
	got = ChangeList(ListFacts{Current: &list, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 1}, Add: []string{huge}}, []TopicVerdict{{Topic: huge}})
	if got.Status != "list_too_large" || got.Write || !reflect.DeepEqual(list.Topics, []string{"old"}) {
		t.Fatalf("change: %+v", got)
	}
	at := strings.Repeat("x", 63996)
	got = ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Add: []string{at}}, []TopicVerdict{{Topic: at}})
	if got.Status != "stored" || len(got.List.Topics) != 1 {
		t.Fatalf("exact bound: %+v", got)
	}
	wildcard := "notifications." + strings.Repeat("x", 63980) + ".>"
	got = ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Add: []string{wildcard}}, []TopicVerdict{{Topic: wildcard}})
	if got.Status != "stored" || len(got.List.Topics) != 1 {
		t.Fatalf("HTML escaping changed topic size: %+v", got)
	}
}

func TestSavedAddedAndLaterTopics(t *testing.T) {
	list := List{LogID: "l", Name: 1, Kind: "list", TopicList: TopicList{Topics: []string{"keep"}, Added: []string{"old"}, TakenOff: []TopicRefusal{{"closed", "no_right", ""}}, Waiting: []WaitingTopic{{"wait", 100}}}}
	got := ChangeList(ListFacts{Current: &list, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 1}, Saved: []string{"old", "closed"}, Add: []string{"wait", "new"}}, []TopicVerdict{{Topic: "wait"}, {Topic: "new", Later: true}})
	if got.Status != "stored" || len(got.List.Added) != 0 || len(got.List.TakenOff) != 0 || !reflect.DeepEqual(got.Later, []string{"new"}) || got.GapSince != 100 {
		t.Fatalf("got %+v", got)
	}
	if len(got.List.Waiting) != 0 {
		t.Fatalf("resolved waiting topic retained: %+v", got)
	}
	if got := ChangeList(ListFacts{Current: &list}, ListChange{}, nil); got.Status != "unavailable" {
		t.Fatalf("unplaced slices accepted: %+v", got)
	}
}

func TestAListLivesAsLongAsItsSession(t *testing.T) {
	const hour = int64(3600000)
	for _, tc := range []struct {
		name string
		f    RenewalFacts
		want bool
	}{
		{"present ten days", RenewalFacts{Now: 240 * hour, LastWritten: 234 * hour, Present: true}, true},
		{"mark", RenewalFacts{Now: 6 * hour, Mark: "standing"}, true},
		{"unknown mark", RenewalFacts{Now: 6 * hour, Mark: "unknown"}, true},
		{"just before renewal", RenewalFacts{Now: 6*hour - 1, Present: true}, false},
		{"left before renewal", RenewalFacts{Now: 6 * hour, LastPresent: 6*hour - 1}, true},
		{"written after gone", RenewalFacts{Now: 77 * hour, LastWritten: 6 * hour, LastPresent: 6*hour - 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenewList(tc.f); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestAChangeNeverAnswersFromAnUnfinishedList(t *testing.T) {
	list := List{LogID: "l", Name: 1, Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}
	got := ChangeList(ListFacts{Current: &list, LogID: "l", AllSlicesPlaced: true, Writing: true}, ListChange{Base: &LogPosition{"l", 1}, Remove: []string{"kept"}}, nil)
	if got.Status != "unavailable" || got.Write || !reflect.DeepEqual(list.Topics, []string{"kept"}) {
		t.Fatalf("unfinished entry counted: %+v", got)
	}
}

func TestAWholeListKeepsTheMoveOfThisStay(t *testing.T) {
	from := LogPosition{"l", 5}
	old := List{LogID: "l", Name: 10, ListID: "old", Kind: "list", CameBy: 7, From: &from, TopicList: TopicList{Topics: []string{"old"}}}
	whole := ChangeList(ListFacts{LogID: "l", Current: &old, AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, CameBy: 7, Base: &LogPosition{"l", 20}, Add: []string{"new"}}, []TopicVerdict{{Topic: "new"}})
	if !whole.Write || whole.List.CameBy != 7 || whole.List.From == nil || *whole.List.From != from || !reflect.DeepEqual(whole.List.Topics, []string{"new"}) {
		t.Fatalf("whole lost this stay's move: %+v", whole)
	}
	old.Kind = "session_end"
	back := ChangeList(ListFacts{LogID: "l", Current: &old, AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, CameBy: 7, Add: []string{"new"}}, []TopicVerdict{{Topic: "new"}})
	if !back.Write || back.List.CameBy != 7 || back.List.From != nil {
		t.Fatalf("return over own end reused the move's old start: %+v", back)
	}
}
