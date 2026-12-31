package mailrules

import "testing"

func TestAHandoverFromARenewedListHasItsOwnLastWriting(t *testing.T) {
	renewed := ListEntry{LogID: "l", Number: 7, FirstNumber: 4, WriteID: "renewal", FirstWrite: "list", Count: 2, Kind: "list"}
	write := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: renewed, Kind: "handover", WriteID: "handover"})
	write.Entry.Number = 8
	list := List{LogID: "l", Name: 8, WriteID: write.Entry.WriteID, FirstWrite: write.Entry.FirstWrite, Kind: "handover", OfList: write.Entry.OfList, OfWrite: write.Entry.OfWrite}
	facts := ListFacts{LogID: "l", Current: &list, LastWrite: LastListWrite(&write.Entry), AllSlicesPlaced: true}
	request := ListChange{Start: true, Whole: true, LastWrite: "list", Base: &LogPosition{"l", 6}, BaseWrite: "lost"}
	got := ChangeList(facts, request, nil)
	if got.Write || got.Status != "no_list" || got.LastWrite != "handover" {
		t.Fatalf("a handover kept the renewed list's writing: %+v", got)
	}
	request.LastWrite = got.LastWrite
	if fresh := ChangeList(facts, request, nil); !fresh.Write || fresh.Status != "stored" {
		t.Fatalf("the matching whole retry on the handover did not stand: %+v", fresh)
	}
}
