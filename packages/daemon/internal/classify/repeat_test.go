package classify

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func redAtH0() record.PullRequest {
	return record.PullRequest{HeadSHA: "h0", CheckedHead: "h0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
}

func delivered(t *testing.T, pr record.PullRequest, facts ...runFact) record.PullRequest {
	t.Helper()
	for _, f := range facts {
		pr = stored(t, deliver(f, pr))
	}
	return pr
}

func judged(pr record.PullRequest, fresh, again string) string {
	head, checked := pr.HeadSHA, pr.CheckedHead
	if fresh != "" {
		if head == fresh {
			head = again
		}
		if checked == fresh {
			checked = again
		}
	}
	return fmt.Sprintf("head=%q checked=%q failing=%v run=%v", head, checked, pr.Failing, pr.Run != nil)
}

func moveAgain(by [3]bool, late bool, again string) []runFact {
	var facts []runFact
	for i, s := range []struct {
		push record.ClassifiedPush
		head string
	}{
		{record.ClassifiedPush{SHA: "h1", Before: "h0", ByReviewApp: by[0]}, "h1"},
		{record.ClassifiedPush{SHA: "h0", Before: "h1", ByReviewApp: by[1]}, "h0"},
		{record.ClassifiedPush{SHA: again, Before: "h0", ByReviewApp: by[2]}, again},
	} {
		settle := settles(s.head, int64(i+2), "ci")
		if late {
			facts = append(facts, arrivesFrom(s.push.Before, s.head), settle, pushed(s.push))
		} else {
			facts = append(facts, pushed(s.push), arrivesFrom(s.push.Before, s.head), settle)
		}
	}
	return facts
}

func TestAMoveMadeAgainIsJudgedByThePushThatMadeItAgain(t *testing.T) {
	for mask := range 8 {
		by := [3]bool{mask&1 != 0, mask&2 != 0, mask&4 != 0}
		for _, late := range []bool{false, true} {
			got := delivered(t, redAtH0(), moveAgain(by, late, "h1")...)
			control := delivered(t, redAtH0(), moveAgain(by, late, "h1b")...)
			if g, w := judged(got, "", ""), judged(control, "h1b", "h1"); g != w || got.Run != nil {
				t.Errorf("review App's pushes %v, pushes late %v: h1 made again %s, a fresh commit %s", by, late, g, w)
			}
		}
	}
}

func TestARepeatStandsOnlyForTheMoveItsSynchronizeNames(t *testing.T) {
	code, back := record.ClassifiedPush{SHA: "h1", Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: "h1"}
	tests, onto := record.ClassifiedPush{SHA: "hx", Before: "h0", ByReviewApp: true}, record.ClassifiedPush{SHA: "h1", Before: "hx", ByReviewApp: true}
	const want = `head="h1" checked="h1" failing=[ci] run=false`
	for _, start := range []struct {
		name  string
		facts []runFact
	}{
		{"delivered twice", []runFact{pushed(code), arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(code), pushed(back), arrivesFrom("h1", "h0"), settles("h0", 3, "ci")}},
		{"pushed again, its synchronizes stale", []runFact{pushed(code), arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(back), pushed(code), pushed(back),
			arrivesFrom("h1", "h0"), settles("h0", 3, "ci")}},
	} {
		for _, tail := range []struct {
			name  string
			facts []runFact
		}{
			{"the review App's pushes before h1", []runFact{pushed(tests), pushed(onto), arrivesFrom("hx", "h1"), settles("h1", 4, "ci")}},
			{"h1, its red, then the review App's pushes", []runFact{arrivesFrom("hx", "h1"), settles("h1", 4, "ci"), pushed(tests), pushed(onto)}},
			{"h1, the review App's pushes, then its red", []runFact{arrivesFrom("hx", "h1"), pushed(tests), pushed(onto), settles("h1", 4, "ci")}},
		} {
			if got := judged(delivered(t, redAtH0(), append(append([]runFact{}, start.facts...), tail.facts...)...), "", ""); got != want {
				t.Errorf("%s, %s: %s, want %s", start.name, tail.name, got, want)
			}
		}
	}
}

func TestAnArrivalThatNamesNoMoveTakesNoRepeat(t *testing.T) {
	first, back, again := record.ClassifiedPush{SHA: "h1", Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: "h1"}, record.ClassifiedPush{SHA: "h1", Before: "h0"}
	start := []runFact{pushed(first), arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(back), arrivesFrom("h1", "h0"), settles("h0", 3, "ci"), pushed(again)}
	if named := delivered(t, redAtH0(), append(append([]runFact{}, start...), arrivesFrom("h0", "h1"))...); named.Run != nil {
		t.Errorf("h1 arriving by the move h0..h1: the run is open (%d steps), want the repeat taken for its push", len(named.Run.Steps))
	}
	if unnamed := delivered(t, redAtH0(), append(append([]runFact{}, start...), arrives("h1"))...); unnamed.Run == nil {
		t.Error("h1 arriving by no move it names: the run is closed, want it open, the repeat not taken")
	}
	if reopened := Reopen(delivered(t, redAtH0(), start...), "h1"); reopened.Run == nil {
		t.Error("a reopen at h1: the run is closed, want it open, the repeat not taken")
	}
}

func TestARepeatCompletesTheMovesASynchronizeSkipped(t *testing.T) {
	first, back := record.ClassifiedPush{SHA: "h1", Before: "h0", ByReviewApp: true}, record.ClassifiedPush{SHA: "h0", Before: "h1"}
	history := func(again string, late bool) []runFact {
		redo, on := record.ClassifiedPush{SHA: again, Before: "h0", ByReviewApp: true}, record.ClassifiedPush{SHA: "h2", Before: again}
		facts := []runFact{pushed(first), arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(back), arrivesFrom("h1", "h0"), settles("h0", 3, "ci")}
		if late {
			return append(facts, arrivesFrom(again, "h2"), settles("h2", 4, "ci"), pushed(redo), pushed(on))
		}
		return append(facts, pushed(redo), pushed(on), arrivesFrom(again, "h2"), settles("h2", 4, "ci"))
	}
	for _, late := range []bool{false, true} {
		got, control := delivered(t, redAtH0(), history("h1", late)...), delivered(t, redAtH0(), history("h1b", late)...)
		if g, w := judged(got, "", ""), judged(control, "h1b", "h1"); g != w || got.Run != nil {
			t.Errorf("pushes late %v: h1 made again %s, a fresh commit %s", late, g, w)
		}
	}
}

func TestAMoveMadeAgainInsideAHeadRun(t *testing.T) {
	start := record.PullRequest{HeadSHA: "c0", CheckedHead: "c0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	opening := record.ClassifiedPush{SHA: "h0", Before: "c0", ByReviewApp: true}
	first, back := record.ClassifiedPush{SHA: "h1", Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: "h1"}
	history := func(again string) []runFact {
		redo := record.ClassifiedPush{SHA: again, Before: "h0", ByReviewApp: true}
		return []runFact{arrivesFrom("c0", "h0"), settles("h0", 2, "ci"), pushed(first), arrivesFrom("h0", "h1"), settles("h1", 3, "ci"),
			pushed(back), arrivesFrom("h1", "h0"), settles("h0", 4, "ci"), pushed(redo), arrivesFrom("h0", again), settles(again, 5, "ci")}
	}
	for _, tc := range []struct {
		name string
		with func([]runFact) []runFact
		open bool
	}{
		{"every push first", func(f []runFact) []runFact { return append([]runFact{pushed(opening)}, f...) }, false},
		{"c0..h0 delivered last", func(f []runFact) []runFact { return append(f, pushed(opening)) }, false},
		{"c0..h0 lost", func(f []runFact) []runFact { return f }, true},
	} {
		got, control := delivered(t, start, tc.with(history("h1"))...), delivered(t, start, tc.with(history("h1b"))...)
		if g, w := judged(got, "", ""), judged(control, "h1b", "h1"); g != w || (got.Run != nil) != tc.open {
			t.Errorf("%s: h1 made again %s, a fresh commit %s, want the same and a run open %v", tc.name, g, w, tc.open)
		}
	}
}

func TestTheSameMoveMadeThreeTimesInAHeadRun(t *testing.T) {
	start := record.PullRequest{HeadSHA: "c0", CheckedHead: "c0", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	opening := record.ClassifiedPush{SHA: "h0", Before: "c0", ByReviewApp: true}
	history := func(heads [3]string) []runFact {
		facts := []runFact{arrivesFrom("c0", "h0"), settles("h0", 2, "ci")}
		id := int64(3)
		for i, h := range heads {
			there, back := record.ClassifiedPush{SHA: h, Before: "h0"}, record.ClassifiedPush{SHA: "h0", Before: h}
			facts = append(facts, pushed(there), arrivesFrom("h0", h), settles(h, id, "ci"))
			id++
			if i < 2 {
				facts = append(facts, pushed(back), arrivesFrom(h, "h0"), settles("h0", id, "ci"))
				id++
			}
		}
		return facts
	}
	for _, lost := range []bool{false, true} {
		with := func(f []runFact) []runFact {
			if lost {
				return f
			}
			return append(f, pushed(opening))
		}
		got := delivered(t, start, with(history([3]string{"h1", "h1", "h1"}))...)
		control := delivered(t, start, with(history([3]string{"h1", "h1b", "h1c"}))...)
		if g, w := judged(got, "", ""), judged(control, "h1c", "h1"); g != w || (got.Run != nil) != lost {
			t.Errorf("c0..h0 lost %v: h1 made three times %s, fresh commits %s, want the same and a run open %v", lost, g, w, lost)
		}
	}
}

func TestEveryOrderOfAMoveMadeAgainIsJudgedAsOnAFreshCommit(t *testing.T) {
	t.Parallel()
	truth := func(by [3]bool) string {
		return judged(delivered(t, redAtH0(), moveAgain(by, false, "h1b")...), "h1b", "h1")
	}
	for mask := range 8 {
		by := [3]bool{mask&1 != 0, mask&2 != 0, mask&4 != 0}
		var facts []runFact
		var pushes []record.ClassifiedPush
		for _, f := range moveAgain(by, false, "h1") {
			if f.push != nil {
				pushes = append(pushes, *f.push)
			} else {
				facts = append(facts, f)
			}
		}
		want, swapped := truth(by), truth([3]bool{by[2], by[1], by[0]})
		r1 := by[0] != by[2]
		wrong := 0
		for _, order := range interleavings(facts, pushes) {
			got := judged(delivered(t, redAtH0(), order...), "", "")
			if got == want || (r1 && got == swapped) {
				continue
			}
			if wrong++; wrong <= 3 {
				t.Errorf("review App's pushes %v (R1 %v), order %v: %s, want %s", by, r1, order, got, want)
			}
		}
		if wrong > 3 {
			t.Errorf("review App's pushes %v: %d orders misjudged in all", by, wrong)
		}
	}
}

func TestAPushTheRecordLetsGoIsLetGoByItsHeadRun(t *testing.T) {
	lost := record.ClassifiedPush{SHA: "h1", Before: "h0"}
	facts := []runFact{arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(record.ClassifiedPush{SHA: "x", Before: "h1", ByReviewApp: true}),
		pushed(record.ClassifiedPush{SHA: "h2", Before: "h1"}), arrivesFrom("h1", "h2"), settles("h2", 3, "ci")}
	for i := 1; i <= maxWaitingPushes; i++ {
		facts = append(facts, pushed(record.ClassifiedPush{SHA: fmt.Sprintf("w%d", i), Before: fmt.Sprintf("w%d", i-1)}))
	}
	facts = append(facts, pushed(record.ClassifiedPush{SHA: "h1", Before: "h2"}), arrivesFrom("h2", "h1"), settles("h1", 4, "ci"), arrivesFrom("h1", "x"))
	const want = `head="x" checked="h1" failing=[ci]`
	for _, tc := range []struct {
		name  string
		facts []runFact
	}{
		{"h0..h1 first", append([]runFact{pushed(lost)}, facts...)},
		{"h0..h1 last", append(append([]runFact{}, facts...), pushed(lost))},
		{"h0..h1 lost", facts},
	} {
		got := delivered(t, redAtH0(), tc.facts...)
		if g := strings.TrimSuffix(judged(got, "", ""), fmt.Sprintf(" run=%v", got.Run != nil)); g != want {
			t.Errorf("%s: %s, want %s", tc.name, g, want)
		}
		if got.Run != nil && len(got.Run.Pushes) > maxWaitingPushes+2 {
			t.Errorf("%s: the run holds %d pushes, want no more than the record's bound lets it", tc.name, len(got.Run.Pushes))
		}
	}
}

func TestAHeadRunHoldsNoMorePushesThanTheRecordsBound(t *testing.T) {
	opened := func() record.PullRequest {
		return delivered(t, redAtH0(), arrivesFrom("h0", "h1"), pushed(record.ClassifiedPush{SHA: "h2", Before: "h1"}), arrivesFrom("h1", "h2"))
	}
	pr := opened()
	for i := 1; i <= 300; i++ {
		before := "h1"
		if i > 1 {
			before = fmt.Sprintf("a%d", i-1)
		}
		pr = delivered(t, pr, pushed(record.ClassifiedPush{SHA: fmt.Sprintf("a%d", i), Before: before}))
	}
	if pr.Run == nil || len(pr.Run.Pushes) > maxWaitingPushes+1 || len(pr.Pushes) > maxWaitingPushes {
		t.Errorf("a line of 300 pushes: the record holds %d pushes and the run %v, want at most %d and %d", len(pr.Pushes), pr.Run, maxWaitingPushes, maxWaitingPushes+1)
	}
	pr = opened()
	for i := 1; i <= 100; i++ {
		pr = delivered(t, pr, pushed(record.ClassifiedPush{SHA: "h2", Before: "h1", ByReviewApp: i%2 == 0}))
	}
	if pr.Run == nil || len(pr.Run.Pushes) > maxRepeats+1 {
		t.Errorf("100 pushes of h1..h2 again: the run %v, want at most %d pushes", pr.Run, maxRepeats+1)
	}
	for _, m := range pr.Moves {
		if len(m.Repeats) > maxRepeats {
			t.Errorf("the move %s..%s queues %d repeats, want at most %d", m.Before, m.SHA, len(m.Repeats), maxRepeats)
		}
	}
}

func TestAMoveMadeByAChainAndMadeAgainByAPush(t *testing.T) {
	tests, onto := record.ClassifiedPush{SHA: "hx", Before: "h0", ByReviewApp: true}, record.ClassifiedPush{SHA: "h1", Before: "hx", ByReviewApp: true}
	backByApp := record.ClassifiedPush{SHA: "h0", Before: "h1", ByReviewApp: true}
	back := record.ClassifiedPush{SHA: "h0", Before: "h1"}
	for _, late := range []bool{false, true} {
		tail := func(push record.ClassifiedPush, id int64) []runFact {
			if late {
				return []runFact{arrivesFrom("h0", push.SHA), settles(push.SHA, id, "ci"), pushed(push)}
			}
			return []runFact{pushed(push), arrivesFrom("h0", push.SHA), settles(push.SHA, id, "ci")}
		}
		chained := []runFact{pushed(tests), pushed(onto), arrivesFrom("hx", "h1"), settles("h1", 2, "ci"), pushed(backByApp), arrivesFrom("h1", "h0"), settles("h0", 3, "ci")}
		got := delivered(t, redAtH0(), append(append([]runFact{}, chained...), tail(record.ClassifiedPush{SHA: "h1", Before: "h0"}, 4)...)...)
		control := delivered(t, redAtH0(), append(append([]runFact{}, chained...), tail(record.ClassifiedPush{SHA: "h1b", Before: "h0"}, 4)...)...)
		if g, w := judged(got, "", ""), judged(control, "h1b", "h1"); g != w || got.Run != nil {
			t.Errorf("made by a chain, then by a push, late %v: %s, a fresh commit %s", late, g, w)
		}
		twice := []runFact{pushed(record.ClassifiedPush{SHA: "h1", Before: "h0"}), arrivesFrom("h0", "h1"), settles("h1", 2, "ci"), pushed(back), arrivesFrom("h1", "h0"), settles("h0", 3, "ci"),
			pushed(record.ClassifiedPush{SHA: "h1", Before: "h0"}), arrivesFrom("h0", "h1"), settles("h1", 4, "ci"), pushed(backByApp), arrivesFrom("h1", "h0"), settles("h0", 5, "ci")}
		got = delivered(t, redAtH0(), append(append([]runFact{}, twice...), tail(record.ClassifiedPush{SHA: "h1", Before: "h0", ByReviewApp: true}, 6)...)...)
		control = delivered(t, redAtH0(), append(append([]runFact{}, twice...), tail(record.ClassifiedPush{SHA: "h1b", Before: "h0", ByReviewApp: true}, 6)...)...)
		if g, w := judged(got, "", ""), judged(control, "h1b", "h1"); g != w || got.Run != nil {
			t.Errorf("made a third time by the review App, late %v: %s, a fresh commit %s", late, g, w)
		}
	}
}
