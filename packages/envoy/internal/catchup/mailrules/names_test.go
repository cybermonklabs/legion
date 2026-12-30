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
	got, write := TakeNames("own", held, []Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}})
	if !write || got.LeftOut != 2 || got.LeftOutSince != 2 {
		t.Fatalf("1,002 names: %d left out since %d, written %v", got.LeftOut, got.LeftOutSince, write)
	}
	want := append([]Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}}, held.Sessions[:NamesMax-2]...)
	if !slices.Equal(got.Sessions, want) || len(held.Sessions) != NamesMax || held.LeftOut != 0 {
		t.Fatalf("the newest names are not first: %+v", got.Sessions[:3])
	}
	got, write = TakeNames("own", got, []Name{{Session: "c", Since: 4000}})
	if !write || got.LeftOut != 3 || got.LeftOutSince != 3 {
		t.Fatalf("one name more: %d left out since %d", got.LeftOut, got.LeftOutSince)
	}
	again, write := TakeNames("own", got, []Name{{Session: "c", Since: 4000}, {Session: "a", Since: 3000}})
	if write || !reflect.DeepEqual(again, got) {
		t.Fatalf("names that stand there are written again: %d left out", again.LeftOut)
	}
}

func TestARepeatedRequestCountsNobodyTwice(t *testing.T) {
	request := []Name{{Session: "a", Since: 3000}, {Session: "s1", Since: 1}}
	got, write := TakeNames("own", fullNames(), request)
	if !write || len(got.Sessions) != NamesMax || got.Sessions[NamesMax-1].Session != "s1" || got.LeftOut != 1 || got.LeftOutSince != 2 {
		t.Fatalf("the oldest name is stated: %d names, %d left out since %d", len(got.Sessions), got.LeftOut, got.LeftOutSince)
	}
	again, write := TakeNames("own", got, request)
	if write || !reflect.DeepEqual(again, got) {
		t.Fatalf("the repeat: %d left out, written %v", again.LeftOut, write)
	}
}

func TestAStatedNameIsNoNewerThanTheOneBeforeIt(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "c", Since: 10}, {Session: "b", Since: 10}}}
	got, _ := TakeNames("own", held, []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "a", Since: 20}, {Session: "e", Since: 20}})
	want := []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "b", Since: 10}, {Session: "a", Since: 10}, {Session: "e", Since: 10}}
	if !slices.Equal(got.Sessions, want) {
		t.Fatalf("got %+v", got.Sessions)
	}
}

func TestOfTwoNamesOfASessionTheNewerCounts(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50, BackBy: 3}, {Session: "b", Since: 40}, {Session: "own", Since: 20}}}
	got, write := TakeNames("own", held, []Name{{Session: "own", Since: 70}, {Session: "a", Since: 60}, {Session: "b", Since: 35, BackBy: 9}})
	want := []Name{{Session: "a", Since: 60}, {Session: "b", Since: 40}}
	if !write || !slices.Equal(got.Sessions, want) || got.LeftOut != 0 || got.LeftOutSince != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestClosedNamesTakeNothing(t *testing.T) {
	closed := Names{Sessions: []Name{{Session: "a", Since: 50}}, LeftOut: 1, LeftOutSince: 5, ClosedAt: 12}
	if got, write := TakeNames("own", closed, []Name{{Session: "b", Since: 60}}); write || !reflect.DeepEqual(got, closed) {
		t.Fatalf("closed names took one more: %+v", got)
	}
}
