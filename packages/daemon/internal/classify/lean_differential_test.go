//go:build leanclassify

package classify

import (
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"testing"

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
			judgementOf(stood), EffectiveOutcome(pr, c), ok, judgementOf(applied))
	}
	stood, stands := goSettlementFor(pr, c)
	applied, ok := goApplySettlement(pr, c)
	return fmt.Sprintf("class=%s stands=%v stood=%#v outcome=%#v applied=%v %#v", goClassifySettlement(pr, c), stands,
		judgementOf(stood), goEffectiveOutcome(pr, c), ok, judgementOf(applied))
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

// TestLeanMatchesGoAfterEveryFact delivers the histories of the classify fuzzes - the run's own
// (pushes lost, delivered twice, settlements, reopens), the moves made again, and the senders'
// clocked moves - to the Go implementation and to the Lean one side by side, and requires the
// whole record, every result and every predicate to be the same after every fact: reflect's
// equality, which tells a nil slice from an empty one. LEAN_DIFF_ITERS sets the histories per
// generator.
func TestLeanMatchesGoAfterEveryFact(t *testing.T) {
	iters := 300
	if s := os.Getenv("LEAN_DIFF_ITERS"); s != "" {
		value, err := strconv.Atoi(s)
		if err != nil || value <= 0 {
			t.Fatalf("LEAN_DIFF_ITERS=%q is no count: %v", s, err)
		}
		iters = value
	}
	generators := map[string]func(rng *rand.Rand) (record.PullRequest, []runFact){
		"run": func(rng *rand.Rand) (record.PullRequest, []runFact) {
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
				CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}, seq
		},
		"moves": func(rng *rand.Rand) (record.PullRequest, []runFact) {
			return redAtH0(), deliveries(rng, movesMadeAgain(rng), rng.IntN(2) == 0).order
		},
		"senders": func(rng *rand.Rand) (record.PullRequest, []runFact) {
			return redAtH0(), sentFacts(rng, sentHistory(rng, rng.IntN(3) == 0), rng.IntN(2) == 0).order
		},
	}
	for name, generate := range generators {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(20261129, uint64(len(name))))
			facts, failures := 0, 0
			for it := 0; it < iters && failures < 3; it++ {
				start, history := generate(rng)
				heads := headsOf(history)
				goPR, leanPR := start, start
				for i, f := range history {
					facts++
					if f.settlement != nil {
						if g, l := settlementReads(goPR, *f.settlement, false), settlementReads(leanPR, *f.settlement, true); g != l {
							failures++
							t.Errorf("history %d, fact %d %v: the settlement reads\n go   %s\n lean %s", it, i, f, g, l)
							break
						}
					}
					var goSays, leanSays string
					goPR, goSays = goDeliver(f, goPR)
					leanPR, leanSays = leanDeliver(f, leanPR)
					if goSays != leanSays || !reflect.DeepEqual(goPR, leanPR) {
						failures++
						t.Errorf("history %d, fact %d %v:\n go   %s %#v\n lean %s %#v", it, i, f, goSays, goPR, leanSays, leanPR)
						break
					}
					if g, l := predicates(goPR, heads, false), predicates(leanPR, heads, true); g != l {
						failures++
						t.Errorf("history %d, fact %d %v: the predicates\n go   %s\n lean %s", it, i, f, g, l)
						break
					}
				}
			}
			t.Logf("%s: %d histories, %d facts compared", name, iters, facts)
		})
	}
}
