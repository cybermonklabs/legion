package mailrules

import (
	"reflect"
	"testing"
)

func TestAnOlderRenewalAboveTheLostNumberIsNotANewerList(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, FirstNumber: 10, WriteID: "current", Count: 5, Kind: "list"}
	for _, latest := range []ListEntry{
		{LogID: "l", Number: 30, FirstNumber: 25, WriteID: "older", Count: 4, Kind: "list"},
		{LogID: "l", Number: 30, FirstNumber: 25, WriteID: "cancelled", Count: 5, Kind: "list"},
	} {
		got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &finished, Newest: &latest, NewestRead: true, Base: &LogPosition{"l", 20}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 100})
		if got.Status != "no_list" || !got.Gap || got.WholeWanted == nil || got.WholeWanted.Above.LogSeq != 20 || got.Entry.WriteID != "current" {
			t.Fatalf("physical renewal hid a lost logical list: %+v", got)
		}
	}
}

func TestANewerRunningCountIsTakenBeforeTheBaseIsCompared(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 5, Kind: "list"}
	latest := ListEntry{LogID: "l", Number: 15, WriteID: "new", Count: 6, Kind: "list"}
	facts := ReconcileFacts{LogID: "l", Finished: &finished, Newest: &latest, NewestRead: true, Base: &LogPosition{"l", 15}, BaseWrite: "new", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
	got := ReconcileList(facts)
	if got.Status != "take_over" || got.Gap || got.WholeWanted != nil || got.Entry.WriteID != "new" {
		t.Fatalf("new running count counted as another lost list: %+v", got)
	}
	latest.Number, latest.FirstNumber = 30, 15
	got = ReconcileList(facts)
	if got.Status != "take_over" || got.Gap || got.WholeWanted != nil || got.Entry.WriteID != "new" {
		t.Fatalf("renewed new list was not compared by its first number: %+v", got)
	}
}

func TestAFanoutLossTakesAChangeOnTheListInForce(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 5, Kind: "list"}
	facts := ReconcileFacts{LogID: "l", Finished: &finished, Newest: &finished, NewestRead: true, Base: &LogPosition{"l", 10}, BaseWrite: "old", Row: LogPosition{"l", 20}, RowID: "lost", Fanout: LogPosition{"l", 20}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 100}
	got := ReconcileList(facts)
	if got.Status != "take" || !got.Gap || got.Entry.WriteID != "old" {
		t.Fatalf("fan-out loss demanded a whole list on the base in force: %+v", got)
	}
	list := List{LogID: "l", Name: 10, Kind: "list", TopicList: TopicList{Topics: []string{"U"}}}
	change := ChangeList(ListFacts{Current: &list, LogID: "l", WholeWanted: got.WholeWanted, AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 10}, Add: []string{"T"}}, []TopicVerdict{{Topic: "T"}})
	if !change.Write || !reflect.DeepEqual(change.List.Topics, []string{"U", "T"}) {
		t.Fatalf("gap prevented an in-force change: %+v", change)
	}
}

func TestACoveredFanoutNumberNeverNotesAnotherGap(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 2, Kind: "list"}
	for _, number := range []uint64{5, 10, 12} {
		wanted := &WholeWanted{Above: LogPosition{"l", 12}, Since: 77}
		got := ReconcileList(ReconcileFacts{LogID: "l", Finished: &finished, Newest: &finished, NewestRead: true, WholeWanted: wanted, NotedListLost: 12, Row: LogPosition{"l", number}, RowID: "lost", Fanout: LogPosition{"l", number}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 99})
		if got.Gap || got.WholeWanted == nil || !reflect.DeepEqual(got.WholeWanted, wanted) {
			t.Fatalf("covered row %d noted another gap: %+v", number, got)
		}
	}
}
