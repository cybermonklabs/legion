package mailrules

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestTheNewest1000NamesCount(t *testing.T) {
	var held Names
	for since := int64(NamesMax); since > 0; since-- {
		held.Sessions = append(held.Sessions, Name{Session: fmt.Sprintf("s%d", since), Since: since})
	}
	got := TakeNames("own", held, []TakenNames{{Session: "a", Since: 3000, Behind: Names{Sessions: []Name{{Session: "b", Since: 2000, BackBy: 7}}}}})
	if !got.Open || !got.Write || !slices.Equal(got.Out, []string{"s2", "s1"}) || got.Names.LeftOut != 2 || got.Names.LeftOutSince != 2 {
		t.Fatalf("1,002 names: %v left out, %d since %d, open %v", got.Out, got.Names.LeftOut, got.Names.LeftOutSince, got.Open)
	}
	want := append([]Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}}, held.Sessions[:NamesMax-2]...)
	if !slices.Equal(got.Names.Sessions, want) || len(held.Sessions) != NamesMax || held.LeftOut != 0 {
		t.Fatalf("the newest names are not first: %+v", got.Names.Sessions[:3])
	}
	got = TakeNames("own", got.Names, []TakenNames{{Session: "c", Since: 4000}})
	if !got.Write || !slices.Equal(got.Out, []string{"s3"}) || got.Names.LeftOut != 3 || got.Names.LeftOutSince != 3 {
		t.Fatalf("one name more: %v left out, %d since %d", got.Out, got.Names.LeftOut, got.Names.LeftOutSince)
	}
	again := TakeNames("own", got.Names, []TakenNames{{Session: "c", Since: 4000}, {Session: "a", Since: 3000}})
	if !again.Open || again.Write || len(again.Out) != 0 || !reflect.DeepEqual(again.Names, got.Names) {
		t.Fatalf("names that stand there are written again: %v left out, %d of them", again.Out, again.Names.LeftOut)
	}
}

func TestOfTwoNamesOfASessionTheNewerCounts(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50, BackBy: 3}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 4}, {Session: "own", Since: 20}}}
	got := TakeNames("own", held, []TakenNames{
		{Session: "a", Since: 60},
		{Session: "own", Since: 70},
		{Session: "d", Since: 60, Behind: Names{Sessions: []Name{{Session: "own", Since: 45}, {Session: "b", Since: 35, BackBy: 9}, {Session: "c", Since: 30, BackBy: 5}, {Session: "e", Since: 45}}}},
	})
	want := []Name{{Session: "a", Since: 60}, {Session: "d", Since: 60}, {Session: "e", Since: 45}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 5}}
	if !got.Open || !got.Write || got.Out != nil || !slices.Equal(got.Names.Sessions, want) || got.Names.LeftOut != 0 || got.Names.LeftOutSince != 0 {
		t.Fatalf("got %+v", got)
	}

	behind := []TakenNames{{Session: "f", Since: 80, Behind: Names{LeftOut: 4, LeftOutSince: 11}}}
	got = TakeNames("own", Names{LeftOut: 2, LeftOutSince: 9}, behind)
	again := TakeNames("own", got.Names, behind)
	if got.Names.LeftOut != 6 || got.Names.LeftOutSince != 11 || again.Write || again.Names.LeftOut != 6 {
		t.Fatalf("what a taken session had left out: %+v, then %+v", got, again)
	}
}

func TestClosedNamesTakeNothing(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50}}, LeftOut: 1, LeftOutSince: 5}
	taken := []TakenNames{{Session: "b", Since: 60}}
	closed := CloseNames(held, 12)
	if got := TakeNames("own", closed, taken); got.Open || got.Write || got.Out != nil || closed.ClosedAt != 12 || held.ClosedAt != 0 || !reflect.DeepEqual(got.Names, closed) {
		t.Fatalf("closed names took one more: %+v", got)
	}
	opened, write := OpenNames(closed)
	if !write || !reflect.DeepEqual(opened, held) {
		t.Fatalf("a sign-in did not open the names: %+v", opened)
	}
	if _, write := OpenNames(held); write {
		t.Fatal("open names are written again")
	}
	if got := TakeNames("own", opened, taken); !got.Open || !got.Write || got.Names.Sessions[0].Session != "b" {
		t.Fatalf("opened names took nothing: %+v", got)
	}
}

func TestANameThatWentBackKeepsTheChange(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 30}, {Session: "b", Since: 20, BackBy: 8}, {Session: "c", Since: 10}}, LeftOut: 1, ClosedAt: 5}
	next, write := NamesWentBack(held, 12, []string{"a", "b", "z"})
	want := held
	want.Sessions = []Name{{Session: "a", Since: 30, BackBy: 12}, {Session: "b", Since: 20, BackBy: 12}, {Session: "c", Since: 10}}
	if !write || !reflect.DeepEqual(next, want) || held.Sessions[0].BackBy != 0 {
		t.Fatalf("got %+v from %+v", next, held)
	}
	for _, change := range []uint64{11, 12} {
		if again, write := NamesWentBack(next, change, []string{"a", "b"}); write || !reflect.DeepEqual(again, next) {
			t.Fatalf("change %d after 12: %+v", change, again)
		}
	}
	if _, write := NamesWentBack(held, 12, []string{"z"}); write {
		t.Fatal("a name that does not stand there was written")
	}
}

func TestNoNameGoesOutOverAHandover(t *testing.T) {
	if KeepsNames(nil) {
		t.Fatal("a session without an entry can never be suspended")
	}
	for kind, want := range map[string]bool{"list": false, "session_end": false, "handover": true, "move_end": true} {
		if got := KeepsNames(&ListEntry{LogID: "l", Number: 10, WriteID: "last", Kind: kind}); got != want {
			t.Fatalf("%s: keeps its names %v, want %v", kind, got, want)
		}
	}
}
