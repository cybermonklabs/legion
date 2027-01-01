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
	got, write := TakeNames("own", held, []Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}}, nil)
	if !write || got.LeftOut != 2 || got.LeftOutSince != 2 {
		t.Fatalf("1,002 names: %d left out since %d, written %v", got.LeftOut, got.LeftOutSince, write)
	}
	want := append([]Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}}, held.Sessions[:NamesMax-2]...)
	if !slices.Equal(got.Sessions, want) || len(held.Sessions) != NamesMax || held.LeftOut != 0 {
		t.Fatalf("the newest names are not first: %+v", got.Sessions[:3])
	}
	got, write = TakeNames("own", got, []Name{{Session: "c", Since: 4000}}, nil)
	if !write || got.LeftOut != 3 || got.LeftOutSince != 3 {
		t.Fatalf("one name more: %d left out since %d", got.LeftOut, got.LeftOutSince)
	}
	again, write := TakeNames("own", got, []Name{{Session: "c", Since: 4000}, {Session: "a", Since: 3000}}, nil)
	if write || !reflect.DeepEqual(again, got) {
		t.Fatalf("names that stand there are written again: %d left out", again.LeftOut)
	}
}

func TestARepeatedRequestCountsNobodyTwice(t *testing.T) {
	request := []Name{{Session: "a", Since: 3000}, {Session: "s1", Since: 1}}
	got, write := TakeNames("own", fullNames(), request, nil)
	if !write || len(got.Sessions) != NamesMax || got.Sessions[NamesMax-1].Session != "s1" || got.LeftOut != 1 || got.LeftOutSince != 2 {
		t.Fatalf("the oldest name is stated: %d names, %d left out since %d", len(got.Sessions), got.LeftOut, got.LeftOutSince)
	}
	again, write := TakeNames("own", got, request, []string{"s2", "s3"})
	if write || !reflect.DeepEqual(again, got) {
		t.Fatalf("the repeat: %d left out, written %v", again.LeftOut, write)
	}
}

func TestAStatedNameIsNoNewerThanTheOneBeforeIt(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "c", Since: 10}, {Session: "b", Since: 10}}}
	got, _ := TakeNames("own", held, []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "a", Since: 20}, {Session: "e", Since: 20}}, nil)
	want := []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "b", Since: 10}, {Session: "a", Since: 10}, {Session: "e", Since: 10}}
	if !slices.Equal(got.Sessions, want) {
		t.Fatalf("got %+v", got.Sessions)
	}
}

func TestOfTwoNamesOfASessionTheNewerCounts(t *testing.T) {
	held := Names{Sessions: []Name{{Session: "a", Since: 50, BackBy: 3}, {Session: "b", Since: 40}, {Session: "own", Since: 20}}}
	got, write := TakeNames("own", held, []Name{{Session: "own", Since: 70}, {Session: "a", Since: 60}, {Session: "b", Since: 35, BackBy: 9}}, nil)
	want := []Name{{Session: "a", Since: 60}, {Session: "b", Since: 40}}
	if !write || !slices.Equal(got.Sessions, want) || got.LeftOut != 0 || got.LeftOutSince != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestAnUnfinishedNameComesBackAsTheOldest(t *testing.T) {
	unfinished := []string{"x", "b", "own", "y"}
	for _, tc := range []struct {
		name string
		held []Name
		want []Name
	}{
		{"beside_others", []Name{{Session: "b", Since: 40, BackBy: 3}}, []Name{{Session: "a", Since: 60}, {Session: "b", Since: 40, BackBy: 3}, {Session: "x", Since: 40}, {Session: "y", Since: 40}}},
		{"the_value_is_gone", nil, []Name{{Session: "a", Since: 60}, {Session: "x", Since: 60}, {Session: "b", Since: 60}, {Session: "y", Since: 60}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, write := TakeNames("own", Names{Sessions: tc.held}, []Name{{Session: "a", Since: 60}}, unfinished)
			if !write || !slices.Equal(got.Sessions, tc.want) || got.LeftOut != 0 {
				t.Fatalf("got %+v", got)
			}
			again, write := TakeNames("own", got, []Name{{Session: "a", Since: 60}}, unfinished)
			if write || !reflect.DeepEqual(again, got) {
				t.Fatalf("the repeat wrote %+v", again)
			}
		})
	}
}

func TestAnUnfinishedNameBeyondTheNewest1000IsCounted(t *testing.T) {
	held := fullNames()
	held.Sessions = held.Sessions[:NamesMax-2]
	got, _ := TakeNames("own", held, []Name{{Session: "a", Since: 3000}}, []string{"x", "y", "z"})
	if len(got.Sessions) != NamesMax || got.Sessions[NamesMax-1] != (Name{Session: "x", Since: 3}) || got.LeftOut != 2 || got.LeftOutSince != 3 {
		t.Fatalf("%d names, the last %+v, %d left out since %d", len(got.Sessions), got.Sessions[len(got.Sessions)-1], got.LeftOut, got.LeftOutSince)
	}
}

func TestClosedNamesTakeNothing(t *testing.T) {
	closed := Names{Sessions: []Name{{Session: "a", Since: 50}}, LeftOut: 1, LeftOutSince: 5, ClosedAt: 12}
	if got, write := TakeNames("own", closed, []Name{{Session: "b", Since: 60}}, []string{"c"}); write || !reflect.DeepEqual(got, closed) {
		t.Fatalf("closed names took one more: %+v", got)
	}
}

func TestANameKeepsThatItsWayWasSeen(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "a", Since: 50, Led: true}, {Session: "b", Since: 40, Led: true}}, LeftOut: 3, LeftOutSince: 5}
	got, write := TakeNames("own", held, []Name{{Session: "a", Since: 60}, {Session: "c", Since: 60, Led: true}}, []string{"d"})
	want := []Name{{Session: "a", Since: 60, Led: true}, {Session: "c", Since: 60}, {Session: "b", Since: 40, Led: true}, {Session: "d", Since: 40}}
	if !write || !slices.Equal(got.Sessions, want) || got.LeftOut != 3 {
		t.Fatalf("got %+v", got)
	}
	again, write := TakeNames("own", got, []Name{{Session: "a", Since: 60}, {Session: "c", Since: 60}}, []string{"d"})
	if write || !reflect.DeepEqual(again, got) {
		t.Fatalf("the repeat wrote %+v", again)
	}
}

func TestAWayThatWasSeenIsNotedWithItsName(t *testing.T) {
	t.Parallel()
	const now = 70
	full := fullNames()
	almostFull := fullNames()
	almostFull.Sessions = almostFull.Sessions[:NamesMax-1]
	for _, tc := range []struct {
		name  string
		held  Names
		led   []string
		last  []Name
		left  uint64
		waits []string
		write bool
	}{
		{"it_stands", Names{Sessions: []Name{{Session: "a", Since: 50}, {Session: "b", Since: 40, BackBy: 3}}}, []string{"b"}, []Name{{Session: "a", Since: 50}, {Session: "b", Since: 40, BackBy: 3, Led: true}}, 0, nil, true},
		{"it_is_noted_already", Names{Sessions: []Name{{Session: "a", Since: 50, Led: true}}}, []string{"a"}, []Name{{Session: "a", Since: 50, Led: true}}, 0, nil, false},
		{"it_is_missing", Names{Sessions: []Name{{Session: "a", Since: 50}, {Session: "b", Since: 40}}}, []string{"x", "y"}, []Name{{Session: "x", Since: 40, Led: true}, {Session: "y", Since: 40, Led: true}}, 0, nil, true},
		{"the_value_is_gone", Names{}, []string{"x", "y"}, []Name{{Session: "x", Since: now, Led: true}, {Session: "y", Since: now, Led: true}}, 0, nil, true},
		{"the_value_is_full", full, []string{"x"}, []Name{{Session: "s1", Since: 1}}, 0, nil, false},
		{"one_has_room", almostFull, []string{"x", "y"}, []Name{{Session: "x", Since: 2, Led: true}}, 1, nil, true},
		{"closed_and_it_stands", Names{Sessions: []Name{{Session: "a", Since: 50}}, ClosedAt: 9}, []string{"a"}, []Name{{Session: "a", Since: 50, Led: true}}, 0, nil, true},
		{"closed_and_it_is_missing", Names{Sessions: []Name{{Session: "a", Since: 50}}, ClosedAt: 9}, []string{"x"}, []Name{{Session: "a", Since: 50}}, 0, []string{"x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := slices.Clone(tc.held.Sessions)
			got, waits, write := NoteLed("own", tc.held, tc.led, now)
			if write != tc.write || !slices.Equal(waits, tc.waits) || got.LeftOut != tc.left || got.ClosedAt != tc.held.ClosedAt || !slices.Equal(got.Sessions[len(got.Sessions)-len(tc.last):], tc.last) {
				t.Fatalf("got %d names, the last %+v, %d left out, %v wait, written %v", len(got.Sessions), got.Sessions[len(got.Sessions)-len(tc.last):], got.LeftOut, waits, write)
			}
			if !slices.Equal(tc.held.Sessions, before) {
				t.Fatal("the names that were read have changed")
			}
			if again, _, write := NoteLed("own", got, tc.led, now+1); write || !reflect.DeepEqual(again, got) {
				t.Fatalf("the repeat wrote %+v", again)
			}
		})
	}
}
