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
	t.Parallel()
	held := fullNames()
	got := TakeNames("own", held, []TakenNames{{Session: "a", Since: 3000, Behind: Names{Sessions: []Name{{Session: "b", Since: 2000, BackBy: 7}}}}}, nil)
	if !got.Open || !got.Write || !slices.Equal(got.Out, []string{"s2", "s1"}) || got.Names.LeftOut != 2 || got.Names.LeftOutSince != 2 {
		t.Fatalf("1,002 names: %v left out, %d since %d, open %v", got.Out, got.Names.LeftOut, got.Names.LeftOutSince, got.Open)
	}
	want := append([]Name{{Session: "a", Since: 3000}, {Session: "b", Since: 2000, BackBy: 7}}, held.Sessions[:NamesMax-2]...)
	if !slices.Equal(got.Names.Sessions, want) || len(held.Sessions) != NamesMax || held.LeftOut != 0 {
		t.Fatalf("the newest names are not first: %+v", got.Names.Sessions[:3])
	}
	got = TakeNames("own", got.Names, []TakenNames{{Session: "c", Since: 4000}}, nil)
	if !got.Write || !slices.Equal(got.Out, []string{"s3"}) || got.Names.LeftOut != 3 || got.Names.LeftOutSince != 3 {
		t.Fatalf("one name more: %v left out, %d since %d", got.Out, got.Names.LeftOut, got.Names.LeftOutSince)
	}
	again := TakeNames("own", got.Names, []TakenNames{{Session: "c", Since: 4000}, {Session: "a", Since: 3000}}, nil)
	if !again.Open || again.Write || len(again.Out) != 0 || !reflect.DeepEqual(again.Names, got.Names) {
		t.Fatalf("names that stand there are written again: %v left out, %d of them", again.Out, again.Names.LeftOut)
	}
}

func TestARepeatedRequestCountsNobodyTwice(t *testing.T) {
	t.Parallel()
	request := []TakenNames{{Session: "a", Since: 3000}, {Session: "s1", Since: 1}}
	got := TakeNames("own", fullNames(), request, nil)
	if names := got.Names; !got.Write || len(names.Sessions) != NamesMax || names.Sessions[NamesMax-1].Session != "s1" || !slices.Equal(got.Out, []string{"s2"}) || names.LeftOut != 1 || names.LeftOutSince != 2 {
		t.Fatalf("the oldest name is stated: %d names, %v left out, %d since %d", len(names.Sessions), got.Out, names.LeftOut, names.LeftOutSince)
	}
	again := TakeNames("own", got.Names, request, []string{"s2", "s3"})
	if again.Write || !reflect.DeepEqual(again.Names, got.Names) {
		t.Fatalf("the repeat: %d left out, written %v", again.Names.LeftOut, again.Write)
	}
}

func TestANameBehindAHandoverThatStandsIsCountedOnce(t *testing.T) {
	t.Parallel()
	taken := TakenNames{Session: "a", Since: 3000, Behind: Names{Sessions: []Name{{Session: "b", Since: 2000}, {Session: "old", Since: 0}}, LeftOut: 4, LeftOutSince: 11}}
	first := TakeNames("own", fullNames(), []TakenNames{taken}, nil)
	if !slices.Equal(first.Out, []string{"s2", "s1", "old"}) || first.Names.LeftOut != 7 || first.Names.LeftOutSince != 11 {
		t.Fatalf("before the handover: %v left out, %d since %d", first.Out, first.Names.LeftOut, first.Names.LeftOutSince)
	}
	taken.Stands = true
	again := TakeNames("own", first.Names, []TakenNames{taken}, nil)
	if again.Write || !slices.Equal(again.Out, []string{"old"}) || !reflect.DeepEqual(again.Names, first.Names) {
		t.Fatalf("after it: %v left out, %d of them, written %v", again.Out, again.Names.LeftOut, again.Write)
	}
	restored := TakeNames("own", fullNames(), []TakenNames{taken}, nil)
	if !restored.Write || !slices.Equal(restored.Out, []string{"s2", "s1", "old"}) || restored.Names.LeftOut != 2 || restored.Names.LeftOutSince != 2 {
		t.Fatalf("what stood there before counts: %v left out, %d since %d", restored.Out, restored.Names.LeftOut, restored.Names.LeftOutSince)
	}
}

func TestAStatedNameKeepsItsTime(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "b", Since: 10, BackBy: 7}}}
	stated := StatedNames(held, []string{"c", "b"}, 20)
	if want := []TakenNames{{Session: "c", Since: 20}, {Session: "b", Since: 10}}; !reflect.DeepEqual(stated, want) {
		t.Fatalf("got %+v", stated)
	}
	got := TakeNames("own", held, stated, nil)
	if want := []Name{{Session: "c", Since: 20}, {Session: "b", Since: 10, BackBy: 7}}; !slices.Equal(got.Names.Sessions, want) {
		t.Fatalf("got %+v", got.Names.Sessions)
	}
	if again := TakeNames("own", got.Names, StatedNames(got.Names, []string{"c", "b"}, 30), nil); again.Write {
		t.Fatalf("the repeat wrote %+v", again.Names)
	}
}

func TestOnlyFullNamesHaveLeftSomebodyOut(t *testing.T) {
	t.Parallel()
	full := fullNames()
	sessions := []string{"s1", "gone", "s1000", "older", "gone"}
	for _, tc := range []struct {
		name string
		held Names
		want []string
	}{
		{"full", full, []string{"gone", "older"}},
		{"room for one", Names{Sessions: full.Sessions[1:]}, nil},
		{"closed", CloseNames(full, 12), nil},
	} {
		if got := LeftOutOf(tc.held, sessions); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestARepeatedTakeoverCountsNobodyTwice(t *testing.T) {
	t.Parallel()
	behind := Names{Sessions: []Name{{Session: "b", Since: 2000, Led: true}, {Session: "old", Since: 0}}, LeftOut: 4, LeftOutSince: 11}
	held := fullNames()
	held.Sessions = append([]Name{{Session: "a", Since: 2999}}, held.Sessions[:NamesMax-1]...)
	first := TakeNames("own", held, []TakenNames{{Session: "a", Since: 3000, Behind: behind}}, nil)
	if !slices.Equal(first.Out, []string{"s2", "old"}) || first.Names.LeftOut != 6 || first.Names.LeftOutSince != 11 {
		t.Fatalf("a name that stood there before its takeover: %v left out, %d since %d", first.Out, first.Names.LeftOut, first.Names.LeftOutSince)
	}
	again := TakeNames("own", first.Names, []TakenNames{{Session: "a", Since: 4000, Behind: behind}}, nil)
	if !slices.Equal(again.Out, []string{"old"}) || again.Names.Sessions[0] != (Name{Session: "a", Since: 4000}) || again.Names.LeftOut != 6 {
		t.Fatalf("the repeat: %v left out, %d of them, first %+v", again.Out, again.Names.LeftOut, again.Names.Sessions[0])
	}
	behind.Sessions = append([]Name{{Session: "newer", Since: 3500}}, behind.Sessions...)
	if later := TakeNames("own", first.Names, []TakenNames{{Session: "a", Since: 4000, Behind: behind}}, nil); later.Names.LeftOut < 6+behind.LeftOut {
		t.Fatalf("a session that took others since: %d left out", later.Names.LeftOut)
	}
}

func TestAnUnfinishedNameComesBackAsTheOldest(t *testing.T) {
	t.Parallel()
	unfinished := []string{"x", "b", "own", "y"}
	taken := []TakenNames{{Session: "a", Since: 60}}
	for _, tc := range []struct {
		name string
		held []Name
		want []Name
	}{
		{"beside_others", []Name{{Session: "b", Since: 40, BackBy: 3}}, []Name{{Session: "a", Since: 60}, {Session: "b", Since: 40, BackBy: 3}, {Session: "x", Since: 40}, {Session: "y", Since: 40}}},
		{"the_value_is_gone", nil, []Name{{Session: "a", Since: 60}, {Session: "x", Since: 60}, {Session: "b", Since: 60}, {Session: "y", Since: 60}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TakeNames("own", Names{Sessions: tc.held}, taken, unfinished)
			if !got.Write || got.Out != nil || !slices.Equal(got.Names.Sessions, tc.want) || got.Names.LeftOut != 0 {
				t.Fatalf("got %+v", got)
			}
			again := TakeNames("own", got.Names, taken, unfinished)
			if again.Write || !reflect.DeepEqual(again.Names, got.Names) {
				t.Fatalf("the repeat wrote %+v", again.Names)
			}
		})
	}
}

func TestAnUnfinishedNameBeyondTheNewest1000IsCounted(t *testing.T) {
	t.Parallel()
	held := fullNames()
	held.Sessions = held.Sessions[:NamesMax-2]
	got := TakeNames("own", held, []TakenNames{{Session: "a", Since: 3000}}, []string{"x", "y", "z"})
	if names := got.Names; len(names.Sessions) != NamesMax || names.Sessions[NamesMax-1] != (Name{Session: "x", Since: 3}) || !slices.Equal(got.Out, []string{"y", "z"}) || names.LeftOut != 2 || names.LeftOutSince != 3 {
		t.Fatalf("%d names, the last %+v, %v out, %d since %d", len(names.Sessions), names.Sessions[len(names.Sessions)-1], got.Out, names.LeftOut, names.LeftOutSince)
	}
}

func TestAStatedNameIsNoNewerThanTheOneBeforeIt(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "c", Since: 10}, {Session: "b", Since: 10}}}
	got := TakeNames("own", held, []TakenNames{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "a", Since: 20}, {Session: "e", Since: 20}}, nil)
	want := []Name{{Session: "d", Since: 20}, {Session: "c", Since: 10}, {Session: "b", Since: 10}, {Session: "a", Since: 10}, {Session: "e", Since: 10}}
	if !slices.Equal(got.Names.Sessions, want) {
		t.Fatalf("got %+v", got.Names.Sessions)
	}
}

func TestOfTwoNamesOfASessionTheNewerCounts(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "a", Since: 50, BackBy: 3}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 4}, {Session: "own", Since: 20}}}
	got := TakeNames("own", held, []TakenNames{
		{Session: "own", Since: 70},
		{Session: "a", Since: 60},
		{Session: "d", Since: 60, Behind: Names{Sessions: []Name{{Session: "own", Since: 45}, {Session: "b", Since: 35, BackBy: 9}, {Session: "c", Since: 30, BackBy: 5}, {Session: "e", Since: 45}}}},
	}, nil)
	want := []Name{{Session: "a", Since: 60}, {Session: "d", Since: 60}, {Session: "e", Since: 45}, {Session: "b", Since: 40}, {Session: "c", Since: 30, BackBy: 5}}
	if !got.Open || !got.Write || got.Out != nil || !slices.Equal(got.Names.Sessions, want) || got.Names.LeftOut != 0 || got.Names.LeftOutSince != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestClosedNamesTakeNothing(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "a", Since: 50}}, LeftOut: 1, LeftOutSince: 5}
	taken := []TakenNames{{Session: "b", Since: 60}}
	closed := CloseNames(held, 12)
	if got := TakeNames("own", closed, taken, []string{"c"}); got.Open || got.Write || got.Out != nil || closed.ClosedAt != 12 || held.ClosedAt != 0 || !reflect.DeepEqual(got.Names, closed) {
		t.Fatalf("closed names took one more: %+v", got)
	}
	opened, out, write := OpenNames("own", closed, []string{"a", "own"}, nil, 99)
	if !write || out != nil || !reflect.DeepEqual(opened, held) {
		t.Fatalf("a sign-in did not open the names: %+v", opened)
	}
	if _, _, write := OpenNames("own", held, []string{"z"}, nil, 99); write {
		t.Fatal("open names are written again")
	}
	if got := TakeNames("own", opened, taken, nil); !got.Open || !got.Write || got.Names.Sessions[0].Session != "b" {
		t.Fatalf("opened names took nothing: %+v", got)
	}
}

func TestNamesAreLeftClosedOnceNoTakeoverCanRun(t *testing.T) {
	t.Parallel()
	const now = int64(1_000_000)
	closed := CloseNames(Names{}, 12)
	at := func(kind string) *ListEntry { return &ListEntry{LogID: "l", Number: 12, WriteID: "w", Kind: kind} }
	for _, row := range []struct {
		name      string
		names     Names
		last      *ListEntry
		writtenAt int64
		want      bool
	}{
		{"more than a minute ago", closed, at("list"), now - 60001, true},
		{"a minute ago", closed, at("list"), now - 60000, false},
		{"its handover has come", closed, at("handover"), 0, false},
		{"the session has ended", closed, at("session_end"), 0, true},
		{"a move has ended the session", closed, at("move_end"), 0, true},
		{"no entry stands", closed, nil, 0, true},
		{"open names", Names{}, at("list"), 0, false},
	} {
		if got := LeftClosed(row.names, row.last, row.writtenAt, now); got != row.want {
			t.Fatalf("%s: left closed %v", row.name, got)
		}
	}
}

func TestOpenedNamesCountWhatCameMeanwhile(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	if KeepsNames(nil) {
		t.Fatal("a session without an entry keeps its names")
	}
	for kind, want := range map[string]bool{"list": false, "session_end": false, "handover": true, "move_end": true} {
		if got := KeepsNames(&ListEntry{LogID: "l", Number: 10, WriteID: "last", Kind: kind}); got != want {
			t.Fatalf("%s: keeps its names %v, want %v", kind, got, want)
		}
	}
}

func TestANameKeepsThatItsWayWasSeen(t *testing.T) {
	t.Parallel()
	held := Names{Sessions: []Name{{Session: "a", Since: 50, Led: true}, {Session: "b", Since: 40, Led: true}}, LeftOut: 3, LeftOutSince: 5}
	got := TakeNames("own", held, []TakenNames{
		{Session: "a", Since: 60},
		{Session: "c", Since: 60, Behind: Names{Sessions: []Name{{Session: "e", Since: 45, Led: true}}}},
	}, []string{"d"})
	want := []Name{{Session: "a", Since: 60, Led: true}, {Session: "c", Since: 60}, {Session: "e", Since: 45}, {Session: "b", Since: 40, Led: true}, {Session: "d", Since: 40}}
	if !got.Write || !slices.Equal(got.Names.Sessions, want) || got.Names.LeftOut != 3 {
		t.Fatalf("got %+v", got)
	}
	again := TakeNames("own", got.Names, []TakenNames{{Session: "a", Since: 60}, {Session: "c", Since: 60}}, []string{"d"})
	if again.Write || !reflect.DeepEqual(again.Names, got.Names) {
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
