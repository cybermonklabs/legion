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

func TestSavedAndLaterTopics(t *testing.T) {
	list := List{LogID: "l", Name: 1, Kind: "list", TopicList: TopicList{Topics: []string{"keep"}, TakenOff: []TopicRefusal{{"closed", "no_right", ""}}, Waiting: []WaitingTopic{{"wait", 100}}}}
	got := ChangeList(ListFacts{Current: &list, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 1}, Saved: []string{"closed"}, Add: []string{"wait", "new"}}, []TopicVerdict{{Topic: "wait"}, {Topic: "new", Later: true}})
	if got.Status != "stored" || len(got.List.TakenOff) != 0 || !reflect.DeepEqual(got.Later, []string{"new"}) || got.GapSince != 100 {
		t.Fatalf("got %+v", got)
	}
	if len(got.List.Waiting) != 0 {
		t.Fatalf("resolved waiting topic retained: %+v", got)
	}
	if got := ChangeList(ListFacts{Current: &list}, ListChange{}, nil); got.Status != "unavailable" {
		t.Fatalf("unplaced slices accepted: %+v", got)
	}
}

func TestTheFirstListAfterAMoveTakesTheOldTopics(t *testing.T) {
	facts := ListFacts{LogID: "l", AllSlicesPlaced: true, FirstAfterMove: true, CameBy: 7, At: 9, OldTopics: []string{"kept", "asked", "ended", "saved", "ci", "unread", "own", "kept"}}
	request := ListChange{Start: true, Whole: true, CameBy: 7, Add: []string{"new", "asked"}, Remove: []string{"ended"}, Saved: []string{"saved"}}
	verdicts := []TopicVerdict{{Topic: "new"}, {Topic: "asked"}, {Topic: "kept"}, {Topic: "saved"}, {Topic: "ci", Reason: "raw_ci", Instead: "ci.>"}, {Topic: "unread", Later: true}, {Topic: "own", Omit: true}}
	got := ChangeList(facts, request, verdicts)
	if got.Status != "stored" || !reflect.DeepEqual(got.List.TopicList, TopicList{Topics: []string{"new", "asked", "kept", "saved"}, Waiting: []WaitingTopic{{"unread", 9}}}) {
		t.Fatalf("the first list did not take the permitted old topics: %+v", got)
	}
	if !reflect.DeepEqual(got.Added, []string{"kept", "saved"}) || !reflect.DeepEqual(got.Refused, []TopicRefusal{{"ci", "raw_ci", "ci.>"}}) || !reflect.DeepEqual(got.Later, []string{"unread"}) {
		t.Fatalf("the first list named the old topics wrongly: added %v, refused %v, later %v", got.Added, got.Refused, got.Later)
	}
	if got := ChangeList(facts, request, verdicts[:len(verdicts)-1]); got.Status != "unavailable" || got.Write {
		t.Fatalf("an old topic without a verdict was passed over: %+v", got)
	}
}

func TestALaterListNamesTheOldTopicsAndTakesNone(t *testing.T) {
	standing := List{LogID: "l", Name: 5, WriteID: "w", Kind: "list", CameBy: 7, TopicList: TopicList{Topics: []string{"kept", "other"}, TakenOff: []TopicRefusal{{"closed", "private_project", ""}}, Waiting: []WaitingTopic{{"waits", 3}}}}
	missing := func(topic string) []TopicRefusal { return []TopicRefusal{{topic, "not_taken_over", ""}} }
	for _, tc := range []struct {
		name    string
		old     string
		verdict *TopicVerdict
		request ListChange
		added   []string
		later   []string
		refused []TopicRefusal
	}{
		{name: "followed", old: "kept", added: []string{"kept"}},
		{name: "waiting", old: "waits", verdict: &TopicVerdict{}, later: []string{"waits"}},
		{name: "missing", old: "gone", verdict: &TopicVerdict{}, refused: missing("gone")},
		{name: "missing_and_closed_now", old: "gone", verdict: &TopicVerdict{Reason: "raw_ci", Instead: "ci.>"}, refused: []TopicRefusal{{"gone", "raw_ci", "ci.>"}}},
		{name: "missing_and_not_judged", old: "gone", verdict: &TopicVerdict{Later: true}, refused: missing("gone")},
		{name: "taken_off", old: "closed", verdict: &TopicVerdict{}},
		{name: "own_name", old: "own", verdict: &TopicVerdict{Omit: true}},
		{name: "asked_for", old: "kept", verdict: &TopicVerdict{}, request: ListChange{Add: []string{"kept"}}},
		{name: "asked_for_and_refused", old: "gone", verdict: &TopicVerdict{Reason: "no_right"}, request: ListChange{Add: []string{"gone"}}, refused: []TopicRefusal{{"gone", "no_right", ""}}},
		{name: "ended", old: "gone", request: ListChange{Remove: []string{"gone"}}},
		{name: "saved_and_followed", old: "kept", request: ListChange{Saved: []string{"kept"}}, added: []string{"kept"}},
		{name: "saved_and_missing", old: "gone", verdict: &TopicVerdict{}, request: ListChange{Saved: []string{"gone"}}, refused: missing("gone")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := tc.request
			request.Start, request.Base, request.BaseWrite = true, &LogPosition{"l", 5}, "w"
			var verdicts []TopicVerdict
			if tc.verdict != nil {
				verdict := *tc.verdict
				verdict.Topic = tc.old
				verdicts = append(verdicts, verdict)
			}
			got := ChangeList(ListFacts{LogID: "l", Current: &standing, AllSlicesPlaced: true, OldTopics: []string{tc.old, tc.old}}, request, verdicts)
			if got.Status != "stored" || !reflect.DeepEqual(got.List.TopicList, standing.TopicList) {
				t.Fatalf("a later list took or dropped an old topic: %+v", got)
			}
			if !reflect.DeepEqual(got.Added, tc.added) || !reflect.DeepEqual(got.Later, tc.later) || !reflect.DeepEqual(got.Refused, tc.refused) {
				t.Fatalf("added %v, later %v, refused %v", got.Added, got.Later, got.Refused)
			}
		})
	}
}

func TestAnOldTopicTakenOffAndSavedIsNamedNowhere(t *testing.T) {
	standing := List{LogID: "l", Name: 5, WriteID: "w", Kind: "list", CameBy: 7, TopicList: TopicList{Topics: []string{"kept"}, TakenOff: []TopicRefusal{{"closed", "private_project", ""}}}}
	got := ChangeList(ListFacts{LogID: "l", Current: &standing, AllSlicesPlaced: true, OldTopics: []string{"closed"}}, ListChange{Start: true, Base: &LogPosition{"l", 5}, BaseWrite: "w", Saved: []string{"closed"}}, []TopicVerdict{{Topic: "closed"}})
	if got.Status != "stored" || !reflect.DeepEqual(got.List.Topics, []string{"kept"}) || len(got.List.TakenOff) != 0 || got.Added != nil || got.Later != nil || got.Refused != nil {
		t.Fatalf("an old topic whose reason the host has saved was told again: %+v", got)
	}
}

func TestALaterListNeedsAVerdictForAMissingOldTopic(t *testing.T) {
	standing := List{LogID: "l", Name: 5, WriteID: "w", Kind: "list", CameBy: 7}
	got := ChangeList(ListFacts{LogID: "l", Current: &standing, AllSlicesPlaced: true, OldTopics: []string{"gone"}}, ListChange{Start: true, Base: &LogPosition{"l", 5}, BaseWrite: "w"}, nil)
	if got.Status != "unavailable" || got.Write || got.Refused != nil {
		t.Fatalf("an old topic was refused without a verdict: %+v", got)
	}
}

func TestALaterWholeListTakesNoOldTopic(t *testing.T) {
	ended := List{LogID: "l", Name: 5, WriteID: "end", Kind: "session_end", CameBy: 7, TopicList: TopicList{TakenOff: []TopicRefusal{{"gone", "private_project", ""}}}}
	for _, tc := range []struct {
		name    string
		saved   []string
		refused []TopicRefusal
	}{
		{"reason_not_saved", nil, []TopicRefusal{{"gone", "not_taken_over", ""}}},
		{"reason_saved", []string{"gone"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ChangeList(ListFacts{LogID: "l", Current: &ended, LastWrite: "end", AllSlicesPlaced: true, OldTopics: []string{"kept", "gone"}}, ListChange{Start: true, Whole: true, LastWrite: "end", CameBy: 7, Add: []string{"kept"}, Saved: tc.saved}, []TopicVerdict{{Topic: "kept"}, {Topic: "gone"}})
			if got.Status != "stored" || !reflect.DeepEqual(got.List.Topics, []string{"kept"}) || got.Added != nil || !reflect.DeepEqual(got.Refused, tc.refused) {
				t.Fatalf("a whole list after the first one took an old topic, hid it, or told it again: %+v", got)
			}
		})
	}
}

func TestOnlyAStoredSignInNamesOldTopics(t *testing.T) {
	standing := List{LogID: "l", Name: 5, WriteID: "w", Kind: "list", CameBy: 7, TopicList: TopicList{Topics: []string{"kept"}}}
	for _, tc := range []struct {
		name    string
		current *List
		old     []string
		request ListChange
		status  string
	}{
		{"change", &standing, []string{"kept", "gone"}, ListChange{Base: &LogPosition{"l", 5}, BaseWrite: "w"}, "stored"},
		{"sign_in_with_the_word_of_this_move", &standing, nil, ListChange{Start: true, Base: &LogPosition{"l", 5}, BaseWrite: "w"}, "stored"},
		{"changed", &standing, []string{"kept", "gone"}, ListChange{Start: true, Base: &LogPosition{"l", 4}}, "changed"},
		{"no_list", nil, []string{"kept", "gone"}, ListChange{Start: true}, "no_list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ChangeList(ListFacts{LogID: "l", Current: tc.current, AllSlicesPlaced: true, OldTopics: tc.old}, tc.request, []TopicVerdict{{Topic: "kept"}, {Topic: "gone"}})
			if got.Status != tc.status || got.Added != nil || got.Refused != nil || got.Later != nil {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestASignInGetsTheOldTopicsUntilItsWordNamesTheMove(t *testing.T) {
	for _, tc := range []struct {
		name  string
		move  uint64
		saved *MoveSaved
		want  bool
	}{
		{"no_word", 7, nil, true},
		{"word_of_an_earlier_move", 7, &MoveSaved{5, "l"}, true},
		{"word_of_this_move", 7, &MoveSaved{7, "l"}, false},
		{"word_of_this_move_under_an_older_log", 7, &MoveSaved{7, "old"}, false},
		{"never_moved", 0, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := FirstListAfterMove(MoveFacts{Move: tc.move, LogID: "l", LastMove: tc.move, Saved: tc.saved})
			if got.First || got.GetsOldTopics != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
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
