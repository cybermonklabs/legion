package mailrules

import "testing"

func TestANewProgramListDoesNotKeepTheRenewalsFirstWriting(t *testing.T) {
	list := List{LogID: "l", Name: 4, WriteID: "renewal", FirstWrite: "first", Kind: "list", ListID: "old"}
	got := ChangeList(ListFacts{Current: &list, LogID: "l", LastWrite: "first", AllSlicesPlaced: true, NewListID: "new"}, ListChange{Start: true, Base: &LogPosition{"l", 4}, BaseWrite: "first"}, nil)
	if !got.Write || got.Status != "stored" || got.List == nil {
		t.Fatalf("a sign-in on the renewed list was not stored: %+v", got)
	}
	got.List.Name, got.List.WriteID = 8, "new-write"
	if write := HeartbeatListWrite(got.List); write != "new-write" || list.FirstWrite != "first" {
		t.Fatalf("a new program kept the renewal's first writing: %q, %+v", write, got.List)
	}
}
