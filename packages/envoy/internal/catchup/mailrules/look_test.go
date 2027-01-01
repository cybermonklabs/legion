package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

const lookNow = int64(1_000_000_000_000)

func lookOf(sessions ...string) Look {
	return Look{For: sessions[0], Since: lookNow - 7200000, Also: sessions[1:]}
}

func lookToHandOver(look Look) LookFacts {
	f := LookFacts{
		Now: lookNow, WrittenAt: lookNow - 60000, Look: look, Move: "closed",
		LastRead: true, Last: &ListEntry{LogID: "l", Number: 10, WriteID: "own", Kind: "list"}, Way: ChainEnd{Known: true},
		Where: "gone", GoneSince: lookNow - 60000,
	}
	for _, session := range look.Sessions() {
		f.Askers = append(f.Askers, LookAsker{Session: session, Way: ChainEnd{Known: true}, Where: "there", Kept: true})
	}
	return f
}

func handedOverTo(to string) func(*LookFacts) {
	return func(f *LookFacts) {
		f.Last = &ListEntry{LogID: "l", Number: 20, WriteID: "handover", Kind: "handover"}
		f.Way = ChainEnd{Known: true, End: to, Nowhere: to == "", Places: []uint64{20, 15}}
	}
}

func TestALookEndsInOneOfThreeWays(t *testing.T) {
	t.Parallel()
	const wait, over, end = "wait", "hand_over", "end"
	both := func(changes ...func(*LookFacts)) func(*LookFacts) {
		return func(f *LookFacts) {
			for _, change := range changes {
				change(f)
			}
		}
	}
	noEntry := func(f *LookFacts) { f.Last = nil }
	oldPath := func(f *LookFacts) { f.OldPath = true }
	here := func(f *LookFacts) { f.Where = "there" }
	noReader := func(f *LookFacts) {
		for i := range f.Askers {
			f.Askers[i].Where = "gone"
		}
	}
	for _, tc := range []struct {
		name     string
		change   func(*LookFacts)
		do       string
		kind, to string
	}{
		{"a move is open", both(func(f *LookFacts) { f.Move = "open" }, oldPath), wait, "", ""},
		{"a move is unread", both(func(f *LookFacts) { f.Move = "unread" }, oldPath), wait, "", ""},
		{"the last entry is unread", func(f *LookFacts) { f.LastRead, f.Last = false, nil }, wait, "", ""},
		{"the way is unread", both(handedOverTo("n"), func(f *LookFacts) { f.Way = ChainEnd{} }), wait, "", ""},
		{"an end by a move", func(f *LookFacts) { f.Last.Kind, f.Way.Nowhere = "move_end", true }, end, "went_back", ""},
		{"a move to the old path", oldPath, end, "went_back", ""},
		{"a move to the old path over a handover", both(handedOverTo("n"), oldPath), end, "went_back", ""},
		{"a move to the old path without an entry", both(noEntry, oldPath), end, "went_back", ""},
		{"it leads to the first", handedOverTo("n"), end, "went_to", "n"},
		{"it leads to the second", handedOverTo("x"), end, "went_to", "x"},
		{"it leads to the third", handedOverTo("y"), end, "went_to", "y"},
		{"it leads to one that never asked", handedOverTo("z"), end, "went_to", "z"},
		{"it leads to one of them and is there", both(handedOverTo("x"), here), end, "went_to", "x"},
		{"it is there", here, wait, "", ""},
		{"it is there without an entry", both(noEntry, here), wait, "", ""},
		{"whether it is there is unread", func(f *LookFacts) { f.Where = "unread" }, wait, "", ""},
		{"it has no entry any more", noEntry, end, "lost", ""},
		{"it has no entry any more and nobody is there", both(noEntry, noReader), end, "lost", ""},
		{"it is gone", func(*LookFacts) {}, over, "", ""},
		{"it is gone and has never moved", func(f *LookFacts) { f.Move = "missing" }, over, "", ""},
		{"its handover leads nowhere", handedOverTo(""), over, "", ""},
		{"nobody is there", noReader, wait, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range [][]string{{"n", "x", "y"}, {"n", "y", "x"}, {"x", "n", "y"}, {"x", "y", "n"}, {"y", "n", "x"}, {"y", "x", "n"}} {
				f := lookToHandOver(lookOf(order...))
				tc.change(&f)
				want := LookDecision{Do: tc.do, Reader: tc.to, Back: tc.kind == "went_back"}
				if tc.do == over {
					want.Reader = order[0]
				}
				if tc.do == end {
					for _, session := range order {
						if session != tc.to {
							want.Gaps = append(want.Gaps, WayGap{Session: session, Kind: tc.kind, To: tc.to})
						}
						if tc.kind == "lost" {
							want.Gaps[len(want.Gaps)-1].Since = f.Look.Since
						}
					}
				}
				if got := JudgeLook(f); !reflect.DeepEqual(got, want) {
					t.Fatalf("asked in the order %v: got %+v, want %+v", order, got, want)
				}
			}
		})
	}
}

func TestAGapGoesToWhoeverReadsForTheAsker(t *testing.T) {
	t.Parallel()
	replacedBy := func(to string) ChainEnd { return ChainEnd{Known: true, End: to} }
	f := lookToHandOver(lookOf("n", "x", "y", "z", "v"))
	f.Askers[1].Way = replacedBy("c")
	f.Askers[2].Way = replacedBy("c")
	f.Askers[3].Way = ChainEnd{Known: true, Nowhere: true}
	f.Askers[4].Way = replacedBy("n")
	handedOverTo("n")(&f)
	want := LookDecision{Do: "end", Reader: "n", Gaps: []WayGap{{Session: "c", Kind: "went_to", To: "n"}, {Session: "z", Kind: "went_to", To: "n"}}}
	if got := JudgeLook(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("it leads to the first: got %+v, want %+v", got, want)
	}
	handedOverTo("c")(&f)
	want = LookDecision{Do: "end", Reader: "c", Gaps: []WayGap{{Session: "n", Kind: "went_to", To: "c"}, {Session: "z", Kind: "went_to", To: "c"}}}
	if got := JudgeLook(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("it leads to a successor: got %+v, want %+v", got, want)
	}
	lost := func(session string) WayGap {
		return WayGap{Session: session, Kind: "lost", Since: f.Look.Since}
	}
	f.Last, f.Way = nil, ChainEnd{Known: true}
	want = LookDecision{Do: "end", Gaps: []WayGap{lost("n"), lost("c"), lost("z")}}
	if got := JudgeLook(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("it has no entry any more: got %+v, want %+v", got, want)
	}
	for _, ended := range []func(*LookFacts){handedOverTo("n"), func(f *LookFacts) { f.OldPath = true }, func(*LookFacts) {}} {
		unread := f
		unread.Askers = slices.Clone(f.Askers)
		unread.Askers[4].Way = ChainEnd{}
		ended(&unread)
		if got := JudgeLook(unread); got.Do != "wait" {
			t.Fatalf("the look goes and one of its sessions is not told: %+v", got)
		}
	}
}

func TestALookNeverNamesAnotherPersonsSession(t *testing.T) {
	t.Parallel()
	since := lookNow - 7200000
	for name, tc := range map[string]struct {
		ends func(*LookFacts)
		gap  WayGap
		back bool
	}{
		"handed over":      {handedOverTo("w"), WayGap{Session: "x", Kind: "went_to", To: "w"}, false},
		"on the old path":  {func(f *LookFacts) { f.OldPath = true }, WayGap{Session: "x", Kind: "went_back"}, true},
		"without an entry": {func(f *LookFacts) { f.Last = nil }, WayGap{Session: "x", Kind: "lost", Since: since}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := lookToHandOver(lookOf("n", "x", "m"))
			f.Askers[0].Other, f.Askers[2].Other = true, true
			f.Askers[2].Way.End = "r"
			tc.ends(&f)
			want := []WayGap{{Session: "n", Kind: "lost", Since: since}, tc.gap, {Session: "r", Kind: "lost", Since: since}}
			if got := JudgeLook(f); got.Do != "end" || got.Reader != tc.gap.To || got.Back != tc.back || !slices.Equal(got.Gaps, want) {
				t.Fatalf("got %+v, want the gaps %+v", got, want)
			}
		})
	}
}

func TestTheFirstOneThatIsThereGetsTheMail(t *testing.T) {
	t.Parallel()
	const gone, there, unread = "gone", "there", "unread"
	at := func(where string, way ChainEnd) LookAsker { return LookAsker{Way: way, Where: where} }
	itself, nowhere, to := ChainEnd{Known: true}, ChainEnd{Known: true, Nowhere: true}, func(end string) ChainEnd { return ChainEnd{Known: true, End: end} }
	for _, tc := range []struct {
		name          string
		first, second LookAsker
		want          string
	}{
		{"both_are_there", at(there, itself), at(there, itself), "n"},
		{"the_first_one_is_gone", at(gone, itself), at(there, itself), "x"},
		{"the_first_one_was_replaced", at(there, to("c")), at(there, itself), "c"},
		{"the_first_one_was_replaced_by_one_that_is_gone", at(gone, to("c")), at(there, itself), "x"},
		{"the_first_one_was_replaced_by_the_second", at(there, to("x")), at(there, itself), "x"},
		{"the_first_one_leads_nowhere", at(there, nowhere), at(there, itself), "x"},
		{"the_first_one_is_unread", at(unread, itself), at(there, itself), "x"},
		{"the_way_of_the_first_one_is_unread", at(there, ChainEnd{}), at(there, itself), "x"},
		{"both_are_gone", at(gone, itself), at(gone, itself), ""},
		{"one_is_gone_and_one_is_unread", at(gone, itself), at(unread, itself), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := lookToHandOver(lookOf("n", "x"))
			tc.first.Session, tc.second.Session = "n", "x"
			f.Askers = []LookAsker{tc.first, tc.second}
			want := LookDecision{Do: "hand_over", Reader: tc.want}
			if tc.want == "" {
				want.Do = "wait"
			}
			if got := JudgeLook(f); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestALookIsWrittenAgainWhileSomebodyInItIsKnown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		age  int64
		kept []bool
		want bool
	}{
		{21599999, []bool{true, true}, false},
		{21600000, []bool{true, true}, true},
		{21600000, []bool{false, true}, true},
		{21600000, []bool{true, false}, true},
		{21600000, []bool{false, false}, false},
	} {
		f := lookToHandOver(lookOf("n", "x"))
		f.Where, f.WrittenAt = "there", f.Now-tc.age
		for i := range f.Askers {
			f.Askers[i].Kept = tc.kept[i]
		}
		if got := JudgeLook(f); got.Do != "wait" || got.Again != tc.want {
			t.Fatalf("written %d ms ago, records %v: %+v", tc.age, tc.kept, got)
		}
		f.Where = "gone"
		if got := JudgeLook(f); got.Do != "hand_over" || got.Again {
			t.Fatalf("a look that is over is written again: %+v", got)
		}
	}
}

func TestAWakingSessionKeepsItsLookFiveMinutes(t *testing.T) {
	t.Parallel()
	once := ListEntry{LogID: "l", Number: 10, WriteID: "handover", Kind: "handover"}
	renewed := ListEntry{LogID: "l", Number: 30, FirstNumber: 10, WriteID: "renewal", FirstWrite: "handover", Kind: "handover"}
	again := ListEntry{LogID: "l", Number: 54, FirstNumber: 10, WriteID: "another-renewal", FirstWrite: "handover", Kind: "handover"}
	judge := func(look Look, last ListEntry, way, where string, goneFor int64) LookDecision {
		f := lookToHandOver(look)
		f.Last, f.Way.End, f.Where, f.GoneSince = &last, way, where, f.Now-goneFor
		return JudgeLook(f)
	}
	type at struct {
		where string
		ago   int64
		want  string
	}
	for _, tc := range []struct {
		name       string
		over, last ListEntry
	}{
		{"never_renewed", once, once},
		{"renewed_before_the_sign-in", renewed, renewed},
		{"renewed_after_the_sign-in", once, renewed},
		{"renewed_before_and_after_the_sign-in", renewed, again},
	} {
		t.Run(tc.name, func(t *testing.T) {
			look := WakingLook(nil, "e", tc.over, lookNow)
			for _, row := range []at{{"there", lookNow, "wait"}, {"unread", lookNow, "wait"}, {"gone", 0, "wait"}, {"gone", 299000, "wait"}, {"gone", 299999, "wait"}, {"gone", 300000, "end"}, {"gone", lookNow, "end"}} {
				if got := judge(look, tc.last, "e", row.where, row.ago); got.Do != row.want || len(got.Gaps) != 0 || got.Do == "end" && got.Reader != "e" {
					t.Fatalf("%s for %d ms: %+v, want %s", row.where, row.ago, got, row.want)
				}
			}
		})
	}
	own := ListEntry{LogID: "l", Number: 31, WriteID: "own", Kind: "list"}
	alone := WakingLook(nil, "e", renewed, lookNow)
	for _, row := range []at{{"there", 0, "wait"}, {"gone", 299999, "wait"}, {"gone", 300000, "hand_over"}} {
		if got := judge(alone, own, "", row.where, row.ago); got.Do != row.want || got.Do == "hand_over" && got.Reader != "e" {
			t.Fatalf("its own list stands, %s for %d ms: %+v, want %s", row.where, row.ago, got, row.want)
		}
	}
	newer := ListEntry{LogID: "l", Number: 40, WriteID: "newer", Kind: "handover"}
	if got := judge(alone, newer, "e", "gone", 0); got.Do != "end" || len(got.Gaps) != 0 {
		t.Fatalf("a newer handover held the look: %+v", got)
	}
	held := lookOf("x", "e", "y")
	look := WakingLook(&held, "e", once, lookNow)
	if got := judge(look, own, "", "gone", 0); got.Do != "hand_over" || got.Reader != "x" {
		t.Fatalf("one that has asked waited as long as a former reader: %+v", got)
	}
	want := []WayGap{{Session: "x", Kind: "went_to", To: "e"}, {Session: "y", Kind: "went_to", To: "e"}}
	if got := judge(look, once, "e", "gone", 300000); got.Do != "end" || !slices.Equal(got.Gaps, want) {
		t.Fatalf("the others did not hear who kept the mail: %+v", got)
	}
}

func named(prefix string, n int) (sessions []string) {
	for i := range n {
		sessions = append(sessions, prefix+string(rune('A'+i)))
	}
	return sessions
}

func TestAFormerReaderComesLastAndOnce(t *testing.T) {
	t.Parallel()
	over := ListEntry{LogID: "l", Number: 10, WriteID: "handover", Kind: "handover"}
	for _, tc := range []struct {
		name   string
		held   []string
		former bool
		want   []string
		last   bool
	}{
		{"nobody stands there", nil, false, []string{"e"}, true},
		{"it stands there alone", []string{"e"}, true, []string{"e"}, true},
		{"others have asked", []string{"x", "y"}, false, []string{"x", "y", "e"}, true},
		{"it had asked before them", []string{"e", "x", "y"}, false, []string{"x", "y", "e"}, true},
		{"it stood behind them", []string{"x", "e"}, true, []string{"x", "e"}, true},
		{"an earlier former reader stands there", []string{"x", "d"}, true, []string{"x", "d", "e"}, true},
		{"sixteen others", named("x", 16), false, append(named("x", 16), "e"), true},
		{"seventeen others", named("x", 17), false, named("x", 17), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var held *Look
			since := lookNow
			if tc.held != nil {
				look := lookOf(tc.held...)
				look.Former = tc.former
				held = &look
				if !slices.Equal(tc.want, []string{"e"}) {
					since = look.Since
				}
			}
			got := WakingLook(held, "e", over, lookNow)
			if !slices.Equal(got.Sessions(), tc.want) || got.Former != tc.last || got.Over != 10 || got.Since != since {
				t.Fatalf("got %+v", got)
			}
			if held != nil && !slices.Equal(held.Sessions(), tc.held) {
				t.Fatalf("the look that was read has changed: %+v", *held)
			}
		})
	}
}

func TestAnyOtherAskerTakesAFormerLook(t *testing.T) {
	t.Parallel()
	const later, unknown = "later", "unknown"
	sixteen := named("x", 16)
	for _, tc := range []struct {
		name   string
		held   []string
		former bool
		asks   string
		want   []string
		write  bool
		status string
	}{
		{"the first asker", nil, false, "n", []string{"n"}, true, ""},
		{"it alone again", []string{"n"}, false, "n", []string{"n"}, false, ""},
		{"a second one", []string{"n"}, false, "x", []string{"n", "x"}, true, later},
		{"the first one while a second one waits", []string{"n", "x"}, false, "n", []string{"n", "x"}, false, later},
		{"the second one again", []string{"n", "x"}, false, "x", []string{"n", "x"}, false, later},
		{"the seventeenth", sixteen, false, "n", append(slices.Clone(sixteen), "n"), true, later},
		{"the eighteenth", append(slices.Clone(sixteen), "n"), false, "y", append(slices.Clone(sixteen), "n"), false, unknown},
		{"one of the seventeen again", append(slices.Clone(sixteen), "n"), false, "n", append(slices.Clone(sixteen), "n"), false, later},
		{"one before a former reader", []string{"e"}, true, "n", []string{"n", "e"}, true, ""},
		{"it alone before a former reader again", []string{"n", "e"}, true, "n", []string{"n", "e"}, false, ""},
		{"a second one before a former reader", []string{"n", "e"}, true, "x", []string{"n", "x", "e"}, true, later},
		{"one more before a former reader than there is room for", append(slices.Clone(sixteen), "e"), true, "y", append(slices.Clone(sixteen), "e"), false, unknown},
		{"the former reader alone", []string{"e"}, true, "e", []string{"e"}, false, later},
		{"the former reader behind another one", []string{"n", "e"}, true, "e", []string{"n", "e"}, false, later},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var held *Look
			since := lookNow
			if tc.held != nil {
				look := lookOf(tc.held...)
				look.Former, look.Over = tc.former, 10
				held, since = &look, look.Since
			}
			got := AskLook(held, tc.asks, lookNow)
			if got.Write != tc.write || got.Status != tc.status || !slices.Equal(got.Look.Sessions(), tc.want) || got.Look.Former != tc.former || got.Look.Since != since {
				t.Fatalf("got %+v", got)
			}
			if held != nil && (got.Look.Over != 10 || !slices.Equal(held.Sessions(), tc.held)) {
				t.Fatalf("got %+v over %+v", got, *held)
			}
		})
	}
}

func TestAGoneSessionIsOneOfWhichEverythingIsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		f    PresenceFacts
		want string
	}{
		{PresenceFacts{}, "gone"},
		{PresenceFacts{Live: true}, "there"},
		{PresenceFacts{Unread: true}, "unread"},
	} {
		if got := Whereabouts(tc.f); got != tc.want {
			t.Fatalf("%+v: %s, want %s", tc.f, got, tc.want)
		}
	}
}

func TestAGapOfTheWayIsNotedOnce(t *testing.T) {
	t.Parallel()
	open := []Gap{{ID: "1", Kind: "lost", Session: "n", Since: 50}, {ID: "2", Kind: "went_to", Session: "s", To: "e"}, {ID: "3", Kind: "went_back", Session: "s"}}
	for _, tc := range []struct {
		name string
		of   string
		gap  WayGap
		want bool
	}{
		{"the same", "s", WayGap{Session: "n", Kind: "went_to", To: "e"}, true},
		{"to another session", "s", WayGap{Session: "n", Kind: "went_to", To: "x"}, false},
		{"of another session", "a", WayGap{Session: "n", Kind: "went_to", To: "e"}, false},
		{"back", "s", WayGap{Session: "n", Kind: "went_back"}, true},
		{"back, of another session", "a", WayGap{Session: "n", Kind: "went_back"}, false},
		{"a loss from then on", "s", WayGap{Session: "n", Kind: "lost", Since: 50}, true},
		{"a loss that began earlier", "s", WayGap{Session: "n", Kind: "lost", Since: 49}, false},
		{"a loss of another mailbox", "s", WayGap{Session: "x", Kind: "lost", Since: 60}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WayGapNoted(open, tc.gap, tc.of); got != tc.want {
				t.Fatalf("noted %v, want %v", got, tc.want)
			}
		})
	}
}
