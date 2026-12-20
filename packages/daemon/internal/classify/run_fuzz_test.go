package classify

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Random histories, delivered in random orders, give the judgement the pushes arriving first give,
// remember the same fences of the heads they settled, and leave no head run open. A history moves
// a red h2 along h3..h(2+n), each push the implementer's code or the review App's; some heads are
// skipped (followHead past them); red and green settlements of the current or an earlier head
// arrive between the heads, with a reopen at a head; and half the histories reset the branch to a
// commit it held before, then push once more. A settlement reports one to three checks, each
// check's run numbered by GitHub apart from the generation and run again at times; each head's
// listener record numbers its settlements, and at times numbers them afresh, lower, reporting its
// last runs again (a record the bucket's TTL removed and the reconcile wrote again). Settlements
// arrive before the head they settle and again after it, and the listener redelivers some. A push
// webhook is sometimes lost for good, in both orders; the run it leaves open then stays open, its
// judgement the same. Each push arrives at a random position in a random order, sometimes twice,
// and the record goes through the store's round trip after every fact.
// LEGION_RUN_FUZZ_ITERS sets the number of histories, LEGION_RUN_FUZZ_SEED the seed. CI's test
// step sets the first to a reduced count on a pull request's run (.github/workflows/ci.yaml) and
// leaves it empty on every other run, which is the full count in the source below; a value
// neither empty nor a positive number fails the test rather than running none of it.
func TestEveryRandomOrderOfThePushesGivesThePushesFirstJudgement(t *testing.T) {
	iters, seed := 20000, uint64(1)
	if s := os.Getenv("LEGION_RUN_FUZZ_ITERS"); s != "" {
		value, err := strconv.Atoi(s)
		if err != nil || value <= 0 {
			t.Fatalf("LEGION_RUN_FUZZ_ITERS=%q is no count: %v", s, err)
		}
		iters = value
	}
	if s := os.Getenv("LEGION_RUN_FUZZ_SEED"); s != "" {
		parsed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("LEGION_RUN_FUZZ_SEED=%q is no seed: %v", s, err)
		}
		seed = parsed
	}
	t.Logf("%d histories from seed %d", iters, seed)
	rng := rand.New(rand.NewPCG(seed, 7))
	failures := 0
	for it := 0; it < iters && failures < 3; it++ {
		pushes, facts := randomHistory(rng)
		// A push webhook lost for good: neither order delivers it, and the run it leaves waiting
		// stays open in both, its judgement the same.
		lost := rng.IntN(5) == 0
		if lost {
			drop := rng.IntN(len(pushes))
			pushes = append(pushes[:drop:drop], pushes[drop+1:]...)
		}
		red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
			CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
		want := red
		for _, p := range pushes {
			want = stored(t, ApplyPush(want, p))
		}
		for _, f := range facts {
			want = stored(t, deliver(f, want))
		}
		order := append([]record.ClassifiedPush{}, pushes...)
		if len(order) == 0 {
			continue
		}
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		if rng.IntN(4) == 0 {
			order = append(order, order[rng.IntN(len(order))])
		}
		var seq []runFact
		for f, p := 0, 0; f < len(facts) || p < len(order); {
			if p < len(order) && (f == len(facts) || rng.IntN(2) == 0) {
				seq, p = append(seq, pushed(order[p])), p+1
			} else {
				seq, f = append(seq, facts[f]), f+1
			}
		}
		got := red
		for _, fact := range seq {
			got = stored(t, deliver(fact, got))
		}
		if (!lost && (want.Run != nil || got.Run != nil)) || JudgementChanged(want, got) || !sameSettled(want.SettledHeads, got.SettledHeads) {
			failures++
			t.Errorf("history %d, pushes %+v\n order %v\n got  checked=%q failing=%v generation=%d snapshot=%q run open=%v\n want checked=%q failing=%v generation=%d snapshot=%q run open=%v\n settled heads %+v\n pushes first %+v",
				it, pushes, seq, got.CheckedHead, got.Failing, got.Generation, got.Snapshot, got.Run != nil,
				want.CheckedHead, want.Failing, want.Generation, want.Snapshot, want.Run != nil, got.SettledHeads, want.SettledHeads)
		}
	}
}

// randomHistory is one history for the order fuzz: its pushes, and its other facts in the order
// they happen.
func randomHistory(rng *rand.Rand) ([]record.ClassifiedPush, []runFact) {
	n := 2 + rng.IntN(4)
	var pushes []record.ClassifiedPush
	for i := 3; i < 3+n; i++ {
		p := record.ClassifiedPush{SHA: fmt.Sprintf("h%d", i), Before: fmt.Sprintf("h%d", i-1), ByReviewApp: rng.IntN(2) == 0}
		pushes = append(pushes, p)
	}
	var facts []runFact
	// GitHub numbers every check run, next the last number it gave; a check's run on a head is
	// reported until it runs again. Each head's listener record numbers its settlements from the
	// generation gens holds for it, and lastRuns holds the runs of its last report.
	checks := []string{"ci", "lint", "e2e"}
	next, current := int64(1), map[string]int64{}
	run := func(head, name string) record.AttemptRun {
		key := head + "/" + name
		if current[key] == 0 || rng.IntN(4) == 0 {
			next += 1 + int64(rng.IntN(3))
			current[key] = next
		}
		return ran(name, current[key])
	}
	gens, lastRuns := map[string]int64{}, map[string][]record.AttemptRun{}
	report := func(head string) runFact {
		generation := gens[head] + 1 + int64(rng.IntN(2))
		var reported []record.AttemptRun
		if prior := lastRuns[head]; len(prior) > 0 && rng.IntN(3) == 0 {
			// The record written again numbers afresh, no higher than before, and reports the
			// runs it reported last, with another check's at times.
			generation = 1 + int64(rng.IntN(int(gens[head])))
			reported = append(reported, prior...)
			if name := checks[rng.IntN(len(checks))]; !slices.ContainsFunc(reported, func(r record.AttemptRun) bool { return r.Name == name }) {
				reported = append(reported, run(head, name))
			}
		} else {
			for _, i := range rng.Perm(len(checks))[:1+rng.IntN(len(checks))] {
				reported = append(reported, run(head, checks[i]))
			}
		}
		gens[head], lastRuns[head] = generation, reported
		var failing []string
		for _, r := range reported {
			if rng.IntN(2) == 0 {
				failing = append(failing, r.Name)
			}
		}
		return reports(head, generation, reported, failing...)
	}
	settle := func(head string) { facts = append(facts, report(head)) }
	for i := 3; i < 3+n; i++ {
		if i == 3+n-1 || rng.IntN(4) != 0 {
			facts = append(facts, arrives(fmt.Sprintf("h%d", i)))
		}
		for k := rng.IntN(3); k > 0; k-- {
			settle(fmt.Sprintf("h%d", 2+rng.IntN(i-1)))
		}
	}
	if rng.IntN(2) == 0 {
		last, back := fmt.Sprintf("h%d", 2+n), fmt.Sprintf("h%d", 2+rng.IntN(n))
		pushes = append(pushes, record.ClassifiedPush{SHA: back, Before: last, ByReviewApp: rng.IntN(2) == 0})
		facts = append(facts, arrives(back))
		if rng.IntN(2) == 0 {
			settle(back)
		}
		pushes = append(pushes, record.ClassifiedPush{SHA: "hx", Before: back, ByReviewApp: rng.IntN(2) == 0})
		facts = append(facts, arrives("hx"))
		if rng.IntN(2) == 0 {
			settle("hx")
		}
	}
	if rng.IntN(3) == 0 {
		var heads []int
		for i, f := range facts {
			if f.head != "" {
				heads = append(heads, i)
			}
		}
		at := heads[rng.IntN(len(heads))]
		facts[at] = runFact{reopen: facts[at].head}
	}
	// A settlement of a head delivered before that head arrives, and redelivered after it.
	var heads []int
	for i, f := range facts {
		if f.head != "" {
			heads = append(heads, i)
		}
	}
	if len(heads) > 0 && rng.IntN(3) == 0 {
		at := heads[rng.IntN(len(heads))]
		early := report(facts[at].head)
		before, after := rng.IntN(at+1), at+1+rng.IntN(len(facts)-at)
		facts = append(facts[:after], append([]runFact{early}, facts[after:]...)...)
		facts = append(facts[:before], append([]runFact{early}, facts[before:]...)...)
	}
	// The listener's redelivery of a settlement, later in the history.
	for k := rng.IntN(3); k > 0; k-- {
		var settled []int
		for i, f := range facts {
			if f.settlement != nil {
				settled = append(settled, i)
			}
		}
		if len(settled) == 0 {
			break
		}
		from := settled[rng.IntN(len(settled))]
		at := from + 1 + rng.IntN(len(facts)-from)
		facts = append(facts[:at], append([]runFact{facts[from]}, facts[at:]...)...)
	}
	return pushes, facts
}

// deliver applies f as the daemon does (workflow's pullRequestSynchronized): a synchronize is late,
// and only names its move while a head run is open, when GitHub's clock puts it before the newest
// applied (LateLifecycle, the workflow's rule) or it moves no head (MovesBy) - whatever the history
// that drew it marked.
func deliver(f runFact, pr record.PullRequest) record.PullRequest {
	if f.head != "" {
		f.late = LateLifecycle(f.at, pr.HeadUpdatedAt) || !MovesBy(pr, f.head)
	}
	return f.apply(pr)
}

// A branch that returns to a commit it held before is judged the same in every order: the push
// that returns it, h4 to h3, is a different push from the one that first reached h3, and is not
// spent by h3's first arrival.
func TestABranchThatReturnsToACommitIsJudgedTheSameInEveryOrder(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	reach := record.ClassifiedPush{SHA: "h3", Before: "h2"}
	tests := record.ClassifiedPush{SHA: "h4", Before: "h3", ByReviewApp: true}
	reset := record.ClassifiedPush{SHA: "h3", Before: "h4"}
	fix := record.ClassifiedPush{SHA: "hx", Before: "h3"}
	facts := []runFact{arrives("h3"), arrives("h4"), settles("h3", 2, "ci"), arrives("h3"), settles("h3", 3, "ci"), arrives("hx"), settles("hx", 4, "ci")}
	want := red
	for _, p := range []record.ClassifiedPush{reach, tests, reset, fix} {
		want = stored(t, ApplyPush(want, p))
	}
	for _, f := range facts {
		want = stored(t, deliver(f, want))
	}
	got := red
	for _, f := range []runFact{pushed(reset), arrives("h3"), arrives("h4"), pushed(fix), pushed(reach), pushed(tests), settles("h3", 2, "ci"),
		arrives("h3"), settles("h3", 3, "ci"), arrives("hx"), settles("hx", 4, "ci")} {
		got = stored(t, deliver(f, got))
	}
	if want.Run != nil || got.Run != nil || JudgementChanged(want, got) {
		t.Fatalf("pushes first: checked=%q failing=%v run open=%v; interleaved: checked=%q failing=%v run open=%v",
			want.CheckedHead, want.Failing, want.Run != nil, got.CheckedHead, got.Failing, got.Run != nil)
	}
}

// A settlement of h4 delivered before h4 arrives stands nowhere; its redelivery after h4 arrives
// stands for h4. The redelivery is a step of its own while the run is open, so h4 is red in both
// orders. A redelivery that changes nothing takes no step.
func TestARedeliveredSettlementAfterItsHeadArrivesStandsInEveryOrder(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	p3, p4 := record.ClassifiedPush{SHA: "h3", Before: "h2"}, record.ClassifiedPush{SHA: "h4", Before: "h3"}
	h4red := settles("h4", 3, "ci")
	want := red
	for _, f := range []runFact{pushed(p3), pushed(p4), arrives("h3"), h4red, arrives("h4"), h4red} {
		want = stored(t, deliver(f, want))
	}
	got := red
	for _, f := range []runFact{arrives("h3"), h4red, arrives("h4"), h4red} {
		got = stored(t, deliver(f, got))
	}
	steps := len(got.Run.Steps)
	if again := stored(t, deliver(h4red, got)); len(again.Run.Steps) != steps {
		t.Fatalf("a redelivery that changes nothing took a step: %d steps, want %d", len(again.Run.Steps), steps)
	}
	for _, p := range []record.ClassifiedPush{p3, p4} {
		got = stored(t, deliver(pushed(p), got))
	}
	if want.CheckedHead != "h4" || len(want.Failing) != 1 || got.Run != nil || JudgementChanged(want, got) {
		t.Fatalf("pushes first: checked=%q failing=%v; pushes last: checked=%q failing=%v run open=%v",
			want.CheckedHead, want.Failing, got.CheckedHead, got.Failing, got.Run != nil)
	}
}

// A reopen at the same head starts its settlement afresh, so a settlement redelivered after the
// reopen is a step of its own, as it is after a head's arrival: h3's settlement, a reopen at h3 and
// the listener's redelivery leave h3 red whether h3's push came first or last.
func TestASettlementRedeliveredAfterAReopenStandsInEveryOrder(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	p3, h3red, reopen := record.ClassifiedPush{SHA: "h3", Before: "h2"}, settles("h3", 3, "ci"), runFact{reopen: "h3"}
	want := red
	for _, f := range []runFact{pushed(p3), arrives("h3"), h3red, reopen, h3red} {
		want = stored(t, deliver(f, want))
	}
	got := red
	for _, f := range []runFact{arrives("h3"), h3red, reopen, h3red, pushed(p3)} {
		got = stored(t, deliver(f, got))
	}
	if want.CheckedHead != "h3" || len(want.Failing) != 1 || got.Run != nil || JudgementChanged(want, got) {
		t.Fatalf("pushes first: checked=%q failing=%v; pushes last: checked=%q failing=%v run open=%v",
			want.CheckedHead, want.Failing, got.CheckedHead, got.Failing, got.Run != nil)
	}
}

// A settlement delivered again after a settlement of the same head that a renumbered listener
// record sent - a record the bucket's TTL removed and the reconcile wrote again numbers its
// settlements afresh, so its first one reports A's run and B's at generation 3 - is newer than that
// one: it reports A's same run, B counting for nothing as a check only the fence holds
// (CompareAttemptSets), at generation 5 (ClassifySettlement). So it stands wherever h2's push falls
// among the three, as it stands with the push first: h2's fence ends at generation 5 with the first
// settlement's snapshot, holding A's and B's runs. A copy is no step only when it changes nothing
// (redundantSettlement).
func TestASettlementDeliveredAgainAfterARenumberedOneStandsInEveryOrder(t *testing.T) {
	first := reports("h2", 5, []record.AttemptRun{ran("A", 1)})
	renumbered := reports("h2", 3, []record.AttemptRun{ran("A", 1), ran("B", 1)})
	facts := []runFact{arrives("h2"), first, renumbered, first}
	push := record.ClassifiedPush{SHA: "h2", Before: "h1"}
	start := record.PullRequest{HeadSHA: "h1"}
	want := delivered(t, start, pushed(push))
	want = delivered(t, want, facts...)
	if want.Run != nil || want.CheckedHead != "h2" || want.Generation != 5 || want.Snapshot != first.settlement.Snapshot || len(want.CheckRuns) != 2 {
		t.Fatalf("pushes first: checked=%q generation=%d snapshot=%q runs=%+v run open=%v, want h2's fence at generation 5 with the first settlement's snapshot and A's and B's runs",
			want.CheckedHead, want.Generation, want.Snapshot, want.CheckRuns, want.Run != nil)
	}
	for _, order := range interleavings(facts, []record.ClassifiedPush{push}) {
		got := delivered(t, start, order...)
		if got.Run != nil || JudgementChanged(want, got) || !sameSettled(want.SettledHeads, got.SettledHeads) {
			t.Errorf("%v: checked=%q generation=%d snapshot=%q run open=%v; pushes first: checked=%q generation=%d snapshot=%q",
				order, got.CheckedHead, got.Generation, got.Snapshot, got.Run != nil, want.CheckedHead, want.Generation, want.Snapshot)
		}
	}
}

// A reopen that names no head moves none (MovesBy), as a close or a merge that names none leaves
// the recorded head (workflow's closed and merged): it empties the fence of the head the record
// holds. So a push that names no head either changes nothing wherever it falls: h2 stays the head,
// its fence emptied, whether the push from h2 came before the reopen or after it.
func TestAReopenThatNamesNoHeadMovesNoneInEveryOrder(t *testing.T) {
	reach, nowhere := record.ClassifiedPush{SHA: "h2", Before: "h1"}, record.ClassifiedPush{SHA: "", Before: "h2"}
	at := delivered(t, record.PullRequest{HeadSHA: "h1"}, pushed(reach), arrives("h2"), settles("h2", 2, "ci"))
	if at.Run != nil || at.CheckedHead != "h2" {
		t.Fatalf("setup: checked=%q run open=%v, want h2 settled with no run open", at.CheckedHead, at.Run != nil)
	}
	pushFirst := stored(t, Reopen(stored(t, ApplyPush(at, nowhere)), ""))
	pushLast := stored(t, ApplyPush(stored(t, Reopen(at, "")), nowhere))
	for _, got := range []record.PullRequest{pushFirst, pushLast} {
		if got.HeadSHA != "h2" || got.CheckedHead != "" || got.CheckRuns != nil || got.Run != nil {
			t.Errorf("head=%q checked=%q runs=%v run open=%v, want the head h2 with its fence emptied and no run open",
				got.HeadSHA, got.CheckedHead, got.CheckRuns, got.Run != nil)
		}
	}
	if JudgementChanged(pushFirst, pushLast) || !sameSettled(pushFirst.SettledHeads, pushLast.SettledHeads) {
		t.Errorf("push first: %+v; push last: %+v", judgementOf(pushFirst), judgementOf(pushLast))
	}
}

// A push redelivered while a head run is open, whose move was judged before the run opened, is
// spent at the run's anchor as it is spent when it arrives with no run open: h2..h3 (the review
// App's code) and h3..h4 bring the branch to h4; it returns to h3 by a push never delivered, which
// opens a run; then h2..h3 is delivered again. It left h3 long ago and settles nothing there.
func TestAPushRedeliveredIntoARunAfterItsMoveIsSpent(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	p3, p4 := record.ClassifiedPush{SHA: "h3", Before: "h2", ByReviewApp: true}, record.ClassifiedPush{SHA: "h4", Before: "h3"}
	want := red
	for _, f := range []runFact{pushed(p3), pushed(p4), arrives("h4"), arrives("h3")} {
		want = stored(t, deliver(f, want))
	}
	got := red
	for _, f := range []runFact{pushed(p4), pushed(p3), arrives("h4"), arrives("h3"), pushed(p3)} {
		got = stored(t, deliver(f, got))
	}
	if got.Run == nil || JudgementChanged(want, got) {
		t.Fatalf("delivered once: checked=%q failing=%v; redelivered into the run: checked=%q failing=%v run open=%v",
			want.CheckedHead, want.Failing, got.CheckedHead, got.Failing, got.Run != nil)
	}
}
