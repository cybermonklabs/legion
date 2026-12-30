package mailrules

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func fullNames() (held Names) {
	for since := int64(NamesMax); since > 0; since-- {
		held.Sessions = append(held.Sessions, Name{Session: fmt.Sprintf("s%d", since), Since: since})
	}
	return held
}

func TestTheNewest1000NamesCount(t *testing.T) {
	held := fullNames()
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

func TestARepeatedRequestCountsNobodyTwice(t *testing.T) {
	request := []TakenNames{{Session: "a", Since: 3000}, {Session: "s1", Since: 1}}
	got := TakeNames("own", fullNames(), request)
	if names := got.Names; !got.Write || len(names.Sessions) != NamesMax || names.Sessions[NamesMax-1].Session != "s1" || !slices.Equal(got.Out, []string{"s2"}) || names.LeftOut != 1 || names.LeftOutSince != 2 {
		t.Fatalf("the oldest name is stated: %d names, %v left out, %d since %d", len(names.Sessions), got.Out, names.LeftOut, names.LeftOutSince)
	}
	again := TakeNames("own", got.Names, request)
	if again.Write || !reflect.DeepEqual(again.Names, got.Names) {
		t.Fatalf("the repeat: %d left out, written %v", again.Names.LeftOut, again.Write)
	}
}

func TestANameBehindAHandoverThatStandsIsCountedOnce(t *testing.T) {
	taken := TakenNames{Session: "a", Since: 3000, Behind: Names{Sessions: []Name{{Session: "b", Since: 2000}, {Session: "old", Since: 0}}, LeftOut: 4, LeftOutSince: 11}}
	first := TakeNames("own", fullNames(), []TakenNames{taken})
	if !slices.Equal(first.Out, []string{"s2", "s1", "old"}) || first.Names.LeftOut != 7 || first.Names.LeftOutSince != 11 {
		t.Fatalf("before the handover: %v left out, %d since %d", first.Out, first.Names.LeftOut, first.Names.LeftOutSince)
	}
	taken.Stands = true
	again := TakeNames("own", first.Names, []TakenNames{taken})
	if again.Write || !slices.Equal(again.Out, []string{"old"}) || !reflect.DeepEqual(again.Names, first.Names) {
		t.Fatalf("after it: %v left out, %d of them, written %v", again.Out, again.Names.LeftOut, again.Write)
	}
	restored := TakeNames("own", fullNames(), []TakenNames{taken})
	if !restored.Write || !slices.Equal(restored.Out, []string{"s2", "s1", "old"}) || restored.Names.LeftOut != 2 || restored.Names.LeftOutSince != 2 {
		t.Fatalf("what stood there before counts: %v left out, %d since %d", restored.Out, restored.Names.LeftOut, restored.Names.LeftOutSince)
	}
}

func TestAStatedNameIsNoNewerThanTheOneBeforeIt(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "c", Since: 10}, {Session: "b", Since: 10}}}
	got := TakeNames("own", held, []TakenNames{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "a", Since: 20}, {Session: "e", Since: 20}})
	want := []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "b", Since: 10}, {Session: "a", Since: 10}, {Session: "e", Since: 10}}
	if !slices.Equal(got.Names.Sessions, want) {
		t.Fatalf("got %+v", got.Names.Sessions)
	}
}

func TestOfTwoNamesOfASessionTheNewerCounts(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50, BackBy: 3}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 4}, {Session: "own", Since: 20}}}
	got := TakeNames("own", held, []TakenNames{
		{Session: "own", Since: 70},
		{Session: "a", Since: 60},
		{Session: "d", Since: 60, Behind: Names{Sessions: []Name{{Session: "own", Since: 45}, {Session: "b", Since: 35, BackBy: 9}, {Session: "c", Since: 30, BackBy: 5}, {Session: "e", Since: 45}}}},
	})
	want := []Name{{Session: "a", Since: 60}, {Session: "d", Since: 60}, {Session: "e", Since: 45}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 5}}
	if !got.Open || !got.Write || got.Out != nil || !slices.Equal(got.Names.Sessions, want) || got.Names.LeftOut != 0 || got.Names.LeftOutSince != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestClosedNamesTakeNothing(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50}}, LeftOut: 1, LeftOutSince: 5}
	taken := []TakenNames{{Session: "b", Since: 60}}
	closed := CloseNames(held, 12)
	if got := TakeNames("own", closed, taken); got.Open || got.Write || got.Out != nil || closed.ClosedAt != 12 || held.ClosedAt != 0 || !reflect.DeepEqual(got.Names, closed) {
		t.Fatalf("closed names took one more: %+v", got)
	}
	opened, out, write := OpenNames("own", closed, []string{"a", "own"}, nil, 99)
	if !write || out != nil || !reflect.DeepEqual(opened, held) {
		t.Fatalf("a sign-in did not open the names: %+v", opened)
	}
	if _, _, write := OpenNames("own", held, []string{"z"}, nil, 99); write {
		t.Fatal("open names are written again")
	}
	if got := TakeNames("own", opened, taken); !got.Open || !got.Write || got.Names.Sessions[0].Session != "b" {
		t.Fatalf("opened names took nothing: %+v", got)
	}
}

func TestOpenedNamesCountWhatCameMeanwhile(t *testing.T) {
	full := fullNames()
	for _, row := range []struct {
		name               string
		held               []Name
		unfinished, stated []string
		want               []Name
		out                []string
		leftOut            uint64
		since              int64
	}{
		{"no room", full.Sessions, []string{"s7", "late", "own", "late"}, nil, full.Sessions, []string{"late"}, 5, 3},
		{"room for one", full.Sessions[1:], []string{"late", "later"}, nil, append(slices.Clone(full.Sessions[1:]), Name{Session: "late", Since: 1}), []string{"later"}, 5, 3},
		{"none before", nil, []string{"late"}, nil, []Name{{Session: "late", Since: 99}}, nil, 4, 3},
		{"no room for a stated name", full.Sessions, []string{"late", "later"}, []string{"late"}, full.Sessions, []string{"later"}, 5, 3},
	} {
		closed := CloseNames(Names{Sessions: row.held, LeftOut: 4, LeftOutSince: 3}, 12)
		next, out, write := OpenNames("own", closed, row.unfinished, row.stated, 99)
		if !write || next.ClosedAt != 0 || !slices.Equal(next.Sessions, row.want) || !slices.Equal(out, row.out) || next.LeftOut != row.leftOut || next.LeftOutSince != row.since {
			t.Fatalf("%s: %d names, %v out, %d since %d", row.name, len(next.Sessions), out, next.LeftOut, next.LeftOutSince)
		}
		if again, out, write := OpenNames("own", next, row.unfinished, row.stated, 99); write || out != nil || !reflect.DeepEqual(again, next) {
			t.Fatalf("%s, opened twice: %v out, %d of them", row.name, out, again.LeftOut)
		}
	}
	next, _, _ := OpenNames("own", CloseNames(full, 12), []string{"late"}, nil, 99)
	if next.LeftOut != 1 || next.LeftOutSince != 1 {
		t.Fatalf("the first one that is left out: %d since %d", next.LeftOut, next.LeftOutSince)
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
