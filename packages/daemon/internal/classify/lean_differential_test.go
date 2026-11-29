//go:build leanclassify

package classify

import (
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// goDeliver is deliver (the workflow's pullRequestSynchronized glue) on the Go implementation.
func goDeliver(f runFact, pr record.PullRequest) (record.PullRequest, string) {
	switch {
	case f.head != "" && (goLateLifecycle(f.at, pr.HeadUpdatedAt) || !goMovesBy(pr, f.head)):
		got := goNameMove(pr, record.Named{Before: f.before, SHA: f.head, Sender: f.sender, At: f.at})
		same := got.Run == pr.Run
		got.HeadUpdatedAt = goLatestClock(got.HeadUpdatedAt, f.at)
		return got, fmt.Sprintf("same=%v", same)
	case f.head != "":
		got := goAdvancePullRequestHead(pr, Arrival{Before: f.before, Sender: f.sender, At: f.at}, f.head)
		got.HeadUpdatedAt = goLatestClock(got.HeadUpdatedAt, f.at)
		return got, ""
	case f.settlement != nil:
		got, changed := goApplyCheckSettlement(pr, *f.settlement)
		return got, fmt.Sprintf("changed=%v", changed)
	case f.reopen != "":
		return goReopen(pr, f.reopen), ""
	default:
		got, dropped := goApplyPushDropping(pr, *f.push)
		return got, fmt.Sprintf("dropped=%+v", dropped)
	}
}

// leanDeliver is deliver on the exported functions, which this build serves from Lean.
func leanDeliver(f runFact, pr record.PullRequest) (record.PullRequest, string) {
	switch {
	case f.head != "" && (LateLifecycle(f.at, pr.HeadUpdatedAt) || !MovesBy(pr, f.head)):
		got := NameMove(pr, record.Named{Before: f.before, SHA: f.head, Sender: f.sender, At: f.at})
		same := got.Run == pr.Run
		got.HeadUpdatedAt = LatestClock(got.HeadUpdatedAt, f.at)
		return got, fmt.Sprintf("same=%v", same)
	case f.head != "":
		got := AdvancePullRequestHead(pr, Arrival{Before: f.before, Sender: f.sender, At: f.at}, f.head)
		got.HeadUpdatedAt = LatestClock(got.HeadUpdatedAt, f.at)
		return got, ""
	case f.settlement != nil:
		got, changed := ApplyCheckSettlement(pr, *f.settlement)
		return got, fmt.Sprintf("changed=%v", changed)
	case f.reopen != "":
		return Reopen(pr, f.reopen), ""
	default:
		got, dropped := ApplyPushDropping(pr, *f.push)
		return got, fmt.Sprintf("dropped=%+v", dropped)
	}
}

// predicates is every read of the record the fold's callers make, on the Go side or the Lean side.
func predicates(pr record.PullRequest, heads []string, lean bool) string {
	if lean {
		s := fmt.Sprintf("settled=%v runs=%#v concluded=%v onItsWay=%v", Settled(pr), HeadRuns(pr), ChecksConcludedOnHead(pr), CodeOnItsWay(pr))
		for _, h := range heads {
			s += fmt.Sprintf(" stands(%s)=%v moves(%s)=%v", h, ApprovalStands(pr, h), h, MovesBy(pr, h))
		}
		return s
	}
	s := fmt.Sprintf("settled=%v runs=%#v concluded=%v onItsWay=%v", goSettled(pr), goHeadRuns(pr), goChecksConcludedOnHead(pr), goCodeOnItsWay(pr))
	for _, h := range heads {
		s += fmt.Sprintf(" stands(%s)=%v moves(%s)=%v", h, goApprovalStands(pr, h), h, goMovesBy(pr, h))
	}
	return s
}

// settlementReads is what the classifiers say of a settlement before it is applied.
func settlementReads(pr record.PullRequest, c SettlementCandidate, lean bool) string {
	if lean {
		stood, stands := SettlementFor(pr, c)
		applied, ok := ApplySettlement(pr, c)
		return fmt.Sprintf("class=%s stands=%v stood=%#v outcome=%#v applied=%v %#v", ClassifySettlement(pr, c), stands,
			shown(stood), EffectiveOutcome(pr, c), ok, shown(applied))
	}
	stood, stands := goSettlementFor(pr, c)
	applied, ok := goApplySettlement(pr, c)
	return fmt.Sprintf("class=%s stands=%v stood=%#v outcome=%#v applied=%v %#v", goClassifySettlement(pr, c), stands,
		shown(stood), goEffectiveOutcome(pr, c), ok, shown(applied))
}

// shown is pr's judgement as text, with the review-request count by value rather than by pointer.
func shown(pr record.PullRequest) string {
	j := judgementOf(pr)
	count := "nil"
	if j.ReviewsRequested != nil {
		count = fmt.Sprint(*j.ReviewsRequested)
	}
	j.ReviewsRequested = nil
	return fmt.Sprintf("%#v reviewsRequested=%s", j, count)
}

func headsOf(facts []runFact) []string {
	seen := map[string]bool{"": true}
	var heads []string
	for _, f := range facts {
		for _, h := range []string{f.head, f.before, f.reopen} {
			if !seen[h] {
				seen[h], heads = true, append(heads, h)
			}
		}
	}
	return heads
}

// firstDiff is where two renderings first differ, with some context on each side.
func firstDiff(g, l string) string {
	i := 0
	for i < len(g) && i < len(l) && g[i] == l[i] {
		i++
	}
	from := max(0, i-160)
	return fmt.Sprintf("at byte %d:\n go   …%s\n lean …%s", i, g[from:min(len(g), i+160)], l[from:min(len(l), i+160)])
}

// diffFact is one fact of a differential history: a fact the workflow applies through the fold, or
// a read of GitHub's merge verdict for the head (workflow's mergeability), which writes the verdict
// fields alone and which a later replay of the head run keeps or puts back.
type diffFact struct {
	runFact
	read *record.PullRequest
	// roundTrip is whether the record goes through the store's round trip (stored) after the fact.
	roundTrip bool
}

func plain(facts []runFact) []diffFact {
	out := make([]diffFact, len(facts))
	for i, f := range facts {
		out[i] = diffFact{runFact: f}
	}
	return out
}

// randomSettlementHistory is a history the classify fuzzes never draw: settlements of random heads
// with runs that are skipped, failed or cancelled, names failing or cancelled with no run, a name
// in both lists, commit statuses of two contexts with created_at in the same second or not, nil
// and empty lists, redeliveries; between them synchronizes, pushes, reopens and merge-verdict reads.
func randomSettlementHistory(rng *rand.Rand) (record.PullRequest, []diffFact) {
	heads := []string{"h0", "h1", "h2", "h3"}
	names := []string{"ci", "lint", "e2e"}
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	pick := func(xs []string) string { return xs[rng.IntN(len(xs))] }
	subset := func(xs []string) []string {
		if rng.IntN(5) == 0 {
			return nil
		}
		out := []string{}
		for _, x := range xs {
			if rng.IntN(3) == 0 {
				out = append(out, x)
			}
		}
		return out
	}
	start := redAtH0()
	if rng.IntN(3) == 0 {
		start = record.PullRequest{HeadSHA: "h0"}
	}
	roundTrip := rng.IntN(2) == 0
	var facts []diffFact
	var settled []*SettlementCandidate
	head := "h0"
	for i, n := 0, 5+rng.IntN(20); i < n; i++ {
		var f diffFact
		switch r := rng.IntN(20); {
		case r < 7:
			c := &SettlementCandidate{Head: pick(heads), Generation: int64(1 + rng.IntN(6)), Snapshot: fmt.Sprintf("s%d", rng.IntN(3)),
				Failing: subset(append(names, "agg")), Cancelled: subset(append(names, "agg"))}
			if rng.IntN(6) != 0 {
				c.CheckRuns = []record.AttemptRun{}
				for _, name := range names {
					if rng.IntN(2) == 0 {
						run := record.AttemptRun{Name: name, ID: int64(1 + rng.IntN(6)), GitHubConclusion: pick([]string{"", "success", "skipped", "neutral"})}
						if rng.IntN(3) == 0 {
							run.Conclusion = record.RunSkipped
						}
						c.CheckRuns = append(c.CheckRuns, run)
					}
				}
			}
			for _, context := range []string{"deploy", "docs"} {
				if rng.IntN(2) == 0 {
					at := base.Add(time.Duration(rng.IntN(4)) * time.Second)
					if rng.IntN(4) == 0 {
						at = at.Add(time.Duration(rng.IntN(1000)) * time.Millisecond)
					}
					c.Statuses = append(c.Statuses, record.CommitStatus{Context: context,
						State: []record.CommitStatusState{record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError}[rng.IntN(3)], CreatedAt: at})
				}
			}
			settled = append(settled, c)
			f.settlement = c
		case r < 9 && len(settled) > 0:
			f.settlement = settled[rng.IntN(len(settled))]
		case r < 13:
			to := pick(heads)
			f.head, f.before, f.sender = to, head, pick([]string{"dev", "app", ""})
			if rng.IntN(4) == 0 {
				f.before = pick(heads)
			}
			f.at = base.Add(time.Duration(i/2) * time.Second)
			if rng.IntN(5) == 0 {
				f.at = time.Time{}
			}
			head = to
		case r < 17:
			before := pick(heads)
			p := record.ClassifiedPush{Before: before, SHA: pick(heads), Sender: pick([]string{"dev", "app", ""})}
			p.ByReviewApp = p.Sender == "app"
			f.push = &p
		case r < 18:
			f.reopen = pick(heads)
			head = f.reopen
		default:
			one := 1
			state := []record.MergeState{record.MergeStateClean, record.MergeStateBlocked, record.MergeStateBehind}[rng.IntN(3)]
			f.read = &record.PullRequest{Mergeability: record.MergeabilityMergeable, MergeState: state,
				ReviewsRequested: &one, HeadChecks: record.HeadChecksConcluded, StateReadAt: base.Add(time.Duration(i) * time.Second)}
		}
		if f.settlement == nil && f.head == "" && f.push == nil && f.reopen == "" && f.read == nil {
			continue
		}
		f.roundTrip = roundTrip
		facts = append(facts, f)
	}
	return start, facts
}

// TestLeanMatchesGoAfterEveryFact delivers the histories of the classify fuzzes - the run's own
// (pushes lost, delivered twice, settlements, reopens), the moves made again, and the senders'
// clocked moves - and randomSettlementHistory's to the Go implementation and to the Lean one side
// by side, and requires the whole record, every result and every predicate to be the same after
// every fact: reflect's equality, which tells a nil slice from an empty one. LEAN_DIFF_ITERS sets
// the histories per generator.
func TestLeanMatchesGoAfterEveryFact(t *testing.T) {
	iters := 300
	if s := os.Getenv("LEAN_DIFF_ITERS"); s != "" {
		value, err := strconv.Atoi(s)
		if err != nil || value <= 0 {
			t.Fatalf("LEAN_DIFF_ITERS=%q is no count: %v", s, err)
		}
		iters = value
	}
	generators := map[string]func(rng *rand.Rand) (record.PullRequest, []diffFact){
		"run": func(rng *rand.Rand) (record.PullRequest, []diffFact) {
			pushes, facts := randomHistory(rng)
			order := append([]record.ClassifiedPush{}, pushes...)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			var seq []runFact
			for f, p := 0, 0; f < len(facts) || p < len(order); {
				if p < len(order) && (f == len(facts) || rng.IntN(2) == 0) {
					seq, p = append(seq, pushed(order[p])), p+1
				} else {
					seq, f = append(seq, facts[f]), f+1
				}
			}
			return record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
				CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}, plain(seq)
		},
		"moves": func(rng *rand.Rand) (record.PullRequest, []diffFact) {
			return redAtH0(), plain(deliveries(rng, movesMadeAgain(rng), rng.IntN(2) == 0).order)
		},
		"senders": func(rng *rand.Rand) (record.PullRequest, []diffFact) {
			return redAtH0(), plain(sentFacts(rng, sentHistory(rng, rng.IntN(3) == 0), rng.IntN(2) == 0).order)
		},
		"settlements": randomSettlementHistory,
	}
	for name, generate := range generators {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(20261129, uint64(len(name))))
			facts, failures := 0, 0
			for it := 0; it < iters && failures < 3; it++ {
				start, history := generate(rng)
				var plainFacts []runFact
				for _, f := range history {
					plainFacts = append(plainFacts, f.runFact)
				}
				heads := headsOf(plainFacts)
				goPR, leanPR := start, start
				for i, f := range history {
					facts++
					if f.read != nil {
						for _, pr := range []*record.PullRequest{&goPR, &leanPR} {
							pr.Mergeability, pr.MergeState, pr.ReviewsRequested = f.read.Mergeability, f.read.MergeState, f.read.ReviewsRequested
							pr.HeadChecks, pr.StateReadAt, pr.EvidenceReadAt = f.read.HeadChecks, f.read.StateReadAt, f.read.StateReadAt
						}
						continue
					}
					if f.settlement != nil {
						if g, l := settlementReads(goPR, *f.settlement, false), settlementReads(leanPR, *f.settlement, true); g != l {
							failures++
							t.Errorf("history %d, fact %d %v: the settlement reads %s", it, i, f.runFact, firstDiff(g, l))
							break
						}
					}
					var goSays, leanSays string
					goPR, goSays = goDeliver(f.runFact, goPR)
					leanPR, leanSays = leanDeliver(f.runFact, leanPR)
					if goSays != leanSays || !reflect.DeepEqual(goPR, leanPR) {
						failures++
						t.Errorf("history %d, fact %d %v: the record %s", it, i, f.runFact,
							firstDiff(fmt.Sprintf("%s %#v", goSays, goPR), fmt.Sprintf("%s %#v", leanSays, leanPR)))
						break
					}
					if g, l := predicates(goPR, heads, false), predicates(leanPR, heads, true); g != l {
						failures++
						t.Errorf("history %d, fact %d %v: the predicates %s", it, i, f.runFact, firstDiff(g, l))
						break
					}
					if f.roundTrip {
						goPR, leanPR = stored(t, goPR), stored(t, leanPR)
					}
				}
			}
			t.Logf("%s: %d histories, %d facts compared", name, iters, facts)
		})
	}
}
