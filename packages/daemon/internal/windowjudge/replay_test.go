package windowjudge

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// plantFunc is a faulty evaluator a test plants in a rule: it answers the evaluation of in at at
// as the fault would change it.
type plantFunc = func(in bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation

// judgedRun runs w under the recorded-window rule merge names, its evaluations passed through
// plant (nil for none), and answers the run, which holds the rule's judgement.
func judgedRun(t *testing.T, w window.Window, merge string, plant plantFunc) sim.Result {
	t.Helper()
	built, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, merge)
	if err != nil {
		t.Fatal(err)
	}
	r := built.(*Rule)
	r.plant = plant
	result, err := sim.Run(w, sim.Options{Rules: hookRegistry(t, func() sim.MergeRule { return r }),
		Admission: "main", Merge: "hook", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.RuleJudgement == nil {
		t.Fatal("the run holds no rule judgement")
	}
	return result
}

// checkedCount is how many times j checked predicate of rule.
func checkedCount(j *sim.RuleJudgement, rule, predicate string) int {
	for _, c := range j.Checked {
		if c.Rule == rule && c.Predicate == predicate {
			return c.Count
		}
	}
	return 0
}

// gapCount is how many times j left predicate of rule unjudged for reason.
func gapCount(j *sim.RuleJudgement, rule, predicate, reason string) int {
	for _, g := range j.Unjudged {
		if g.Rule == rule && g.Predicate == predicate && g.Reason == reason {
			return g.Count
		}
	}
	return 0
}

// judgedBreaks is each of j's breaks as "<rule> <predicate> #<pull>".
func judgedBreaks(j *sim.RuleJudgement) []string {
	keys := make([]string, 0, len(j.Breaks))
	for _, b := range j.Breaks {
		keys = append(keys, fmt.Sprintf("%s %s #%d", b.Rule, b.Predicate, b.PullRequest))
	}
	return keys
}

// kindOf is #n's verdict kind in e, and whether e gives #n one.
func kindOf(e bridge.Evaluation, n int) (bridge.VerdictKind, bool) {
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Number == n && v.Kind != bridge.MergeGroup {
				return v.Kind, true
			}
		}
	}
	return 0, false
}

// rewritten is a copy of e in which change rewrote #n's verdict: the fault a test plants.
func rewritten(e bridge.Evaluation, n int, change func(*bridge.PullRequestVerdict)) bridge.Evaluation {
	out := bridge.Evaluation{Heads: make([]bridge.HeadVerdict, len(e.Heads)), Admissions: slices.Clone(e.Admissions)}
	for i, h := range e.Heads {
		h.PullRequests = slices.Clone(h.PullRequests)
		for k := range h.PullRequests {
			if h.PullRequests[k].Number == n && h.PullRequests[k].Kind != bridge.MergeGroup {
				change(&h.PullRequests[k])
			}
		}
		out.Heads[i] = h
	}
	return out
}

// dropped is a copy of e that gives #n no verdict.
func dropped(e bridge.Evaluation, n int) bridge.Evaluation {
	out := bridge.Evaluation{Admissions: slices.Clone(e.Admissions)}
	for _, h := range e.Heads {
		h.PullRequests = slices.DeleteFunc(slices.Clone(h.PullRequests), func(v bridge.PullRequestVerdict) bool {
			return v.Number == n && v.Kind != bridge.MergeGroup
		})
		if len(h.PullRequests) > 0 {
			out.Heads = append(out.Heads, h)
		}
	}
	return out
}

// The canonical evaluator's verdicts over rule-judge.json break no rule: the judge judges every
// moment of the replay, the moments before a step and those after the last among them, the end
// of the window included, each evaluation once and each instant as one moment, and checks the
// predicates the window's queued entry, its shared head and its pull requests outside the queue
// exercise. R8's give-way and recovery are unjudged, never a pass, since the record holds no
// complete read; R5's and R9's facts are unrecorded; the bridge's evaluator raises no rank by
// blocked_by, so the run does not prove full conformance; and the caps are the replay's settings.
func TestTheRuleJudgeFindsNoBreakInTheCanonicalVerdictsOfARecordedWindow(t *testing.T) {
	t.Parallel()
	evaluations, instants := 0, map[string]bool{}
	result := judgedRun(t, fixture(t, "rule-judge"), "recorded-window", func(_ bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation {
		evaluations++
		instants[at.UTC().Format(time.RFC3339Nano)] = true
		return e
	})
	j := result.RuleJudgement
	if len(j.Breaks) != 0 || j.Failure() != nil {
		t.Fatalf("the canonical verdicts break %q", judgedBreaks(j))
	}
	if len(result.EntryVerdicts) != 2 {
		t.Fatalf("rows %+v; want one for each of the two stays that enter", result.EntryVerdicts)
	}
	if j.Judgements != evaluations || j.Moments != len(instants) || j.Moments <= len(result.EntryVerdicts) || j.Between == 0 || j.AfterSteps == 0 {
		t.Fatalf("judged %d moments, %d before a step, %d after the last, %d judgements; the evaluator answered %d evaluations at %d instants",
			j.Moments, j.Between, j.AfterSteps, j.Judgements, evaluations, len(instants))
	}
	if end := moment(t, "14:00:00").Format(time.RFC3339Nano); !instants[end] {
		t.Errorf("the end of the window, %s, was not judged: %v", end, instants)
	}
	if q := result.Questions; len(q) != 1 || q[0].Steps != j.Judgements || q[0].Between != j.Between+j.AfterSteps {
		t.Errorf("questions %+v; want %d judgements, %d of them at recorded moments", q, j.Judgements, j.Between+j.AfterSteps)
	}
	for _, key := range [][2]string{
		{"R4", "queuedKeepsItsStay"}, {"R6", "highestNeverHeld"}, {"R8", "noSuccessOnUnread"}, {"R25", "queuedConflictNeverFree"},
	} {
		if checkedCount(j, key[0], key[1]) == 0 {
			t.Errorf("%s %s was never checked: %+v", key[0], key[1], j.Checked)
		}
	}
	for _, gap := range []Unjudged{
		{Rule: "R8", Predicate: "giveWayOnlyPastReadGap", Reason: gapReadTimes},
		{Rule: "R8", Predicate: "judgedAgainOnRecovery", Reason: gapReadTimes},
		{Rule: "R5", Predicate: "recomputedOnEachEvent", Reason: gapEvents},
		{Rule: "R9", Predicate: "noLabelTitleOrBranchPasses", Reason: gapSignals},
	} {
		if gapCount(j, gap.Rule, gap.Predicate, gap.Reason) == 0 {
			t.Errorf("no gap of %s %s for %q among %+v", gap.Rule, gap.Predicate, gap.Reason, j.Unjudged)
		}
	}
	if checkedCount(j, "R8", "giveWayOnlyPastReadGap") != 0 {
		t.Error("R8's give-way was checked on a record that holds no complete read")
	}
	if !j.Base.BlockedBy || !j.OneRank || !j.FullConformance {
		t.Errorf("canonical rank did not close its former allowances: %+v", j.Base)
	}
	if len(j.Known) != 0 {
		t.Errorf("canonical rank retains known-failure allowances: %+v", j.Known)
	}
	if !slices.Equal(j.Caps, []sim.QueueCapSetting{{Repo: repository, Cap: 0}}) || j.BreakBound != sim.MaxRuleBreaks {
		t.Errorf("caps %+v, bound %d", j.Caps, j.BreakBound)
	}
	for _, v := range result.EntryVerdicts {
		if v.QueueCap != 0 || !slices.Contains(v.Missing, "repository_read_times") {
			t.Errorf("row %+v", v)
		}
	}
}

// give-way.json's complete reads leave a gap from 10:30 to 11:00: the judge judges the moment the
// window gives way, past 10:45, where the verdicts give way, a row that gives way at 10:50, and
// the read at 11:00 that ends the gap, where the window judges every head again. The canonical
// verdicts break no rule, and R8's give-way is checked, not unjudged.
func TestTheRuleJudgeJudgesTheGiveWayAndTheRecoveryOfRecordedReads(t *testing.T) {
	t.Parallel()
	type seen struct {
		at, read time.Time
		kind     bridge.VerdictKind
	}
	var of30 []seen
	result := judgedRun(t, fixture(t, "give-way"), "recorded-window", func(in bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation {
		if kind, held := kindOf(e, 30); held && in.ReadAt != nil {
			of30 = append(of30, seen{at: at, read: *in.ReadAt, kind: kind})
		}
		return e
	})
	j := result.RuleJudgement
	if len(j.Breaks) != 0 {
		t.Fatalf("the canonical verdicts break %q", judgedBreaks(j))
	}
	for _, key := range [][2]string{
		{"R8", "giveWayOnlyPastReadGap"}, {"R8", "noSuccessOnUnread"}, {"R8", "judgedAgainOnRecovery"}, {"R4", "queuedKeepsItsStay"},
	} {
		if checkedCount(j, key[0], key[1]) == 0 {
			t.Errorf("%s %s was never checked: %+v", key[0], key[1], j.Checked)
		}
	}
	for _, g := range j.Unjudged {
		if g.Reason == gapReadTimes {
			t.Errorf("a record of complete reads left %s %s unjudged for its read times", g.Rule, g.Predicate)
		}
	}
	begins, read, ends := moment(t, "10:45:00").Add(time.Nanosecond), moment(t, "10:30:00"), moment(t, "11:00:00")
	gaveWay, judgedAgain := false, false
	for _, s := range of30 {
		switch {
		case s.at.Equal(begins):
			gaveWay = s.kind == bridge.GivesWay && s.read.Equal(read)
		case s.at.Equal(ends):
			judgedAgain = s.kind == bridge.NotJudged && s.read.Equal(ends)
		}
		if s.kind == bridge.GivesWay && s.at.Sub(s.read) <= readGap {
			t.Errorf("#30 gives way at %s, within 15 minutes of the read at %s", s.at, s.read)
		}
	}
	if !gaveWay || !judgedAgain {
		t.Errorf("#30's verdicts %+v; want it to give way at %s and be judged again at %s", of30, begins, ends)
	}
	rows := 0
	for _, v := range result.EntryVerdicts {
		if slices.Contains(v.Missing, "repository_read_times") {
			t.Errorf("row %+v names read times the record holds", v)
		}
		if v.PullRequest == 20 && v.At == moment(t, "10:50:00").Format(time.RFC3339Nano) && v.Kind == bridge.Name(bridge.GivesWay) {
			rows++
		}
	}
	if rows != 1 {
		t.Errorf("rows %+v; want #20 to give way as it asks to enter at 10:50", result.EntryVerdicts)
	}
}

// plantedHold is a fault that holds #n, at each evaluation that gives it a verdict, for #n's own
// change by #q, its verdict naming #n's state, which a recorded window never reads.
func plantedHold(n, q int) plantFunc {
	return func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
		if _, held := kindOf(e, n); !held {
			return e
		}
		return rewritten(e, n, func(v *bridge.PullRequestVerdict) {
			v.Kind, v.Holders, v.Unread = bridge.Held, []bridge.Holder{{Number: q, Layer: n}}, []string{fmt.Sprintf("the state of #%d", n)}
		})
	}
}

// Each fault a test plants in the evaluations, as a faulty evaluator would return them, is a rule
// break of its rule and predicate, printed whole, and fails the run (RuleJudgement.Failure). Where a
// row names at, the break stands at that moment; where it names open, the fault stays unjudged at
// that moment, for the reason gap.
func TestPlantedFaultsAreRuleBreaksThatFailTheRun(t *testing.T) {
	t.Parallel()
	recovered := moment(t, "11:00:00")
	for _, row := range []struct {
		name, window  string
		plant         plantFunc
		want          string
		at, open, gap string
	}{
		{
			name: "a queued success withdrawn", window: "rule-judge",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if kind, _ := kindOf(e, 10); kind != bridge.Queued {
					return e
				}
				return rewritten(e, 10, func(v *bridge.PullRequestVerdict) { v.Kind, v.Unread = bridge.NotJudged, []string{"the state of #10"} })
			},
			want: "R4 queuedKeepsItsStay #10",
		},
		{
			name: "a success on an issue link not read", window: "rule-judge",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				return rewritten(e, 20, func(v *bridge.PullRequestVerdict) { v.Kind, v.Unread = bridge.Free, nil })
			},
			want: "R8 noSuccessOnUnread #20",
		},
		{
			name: "a hold by the queued entry at the same head", window: "rule-judge",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if kind, _ := kindOf(e, 10); kind != bridge.Queued {
					return e
				}
				return rewritten(e, 11, func(v *bridge.PullRequestVerdict) {
					v.Kind, v.Holders = bridge.Held, []bridge.Holder{{Number: 10, Layer: 11}}
				})
			},
			want: "R7 stackNeverHoldsItself #11",
		},
		{
			// #10 and #11 are of ACME-1, so they rank equal, and #11 is outside the merge queue. No
			// pull request's base branch or stack is recorded, so #11 may be a layer that inherits the
			// rank of an upper layer (R7). At 10:00 #40 of ACME-4, which ranks above ACME-1, is open,
			// and #11 may inherit its rank: the hold stays unjudged. #40 closes at 10:30; from then no
			// open pull request ranks above #10, so nothing lifts #11 above it, and the hold breaks R3
			// at 10:30, 11:00 and every later moment the replay judges.
			name: "an equal-rank conflict holder outside the merge queue", window: "rule-judge-rank",
			plant: plantedHold(10, 11),
			want:  "R3 holdersHigher #10", at: "10:30:00", open: "10:00:00", gap: gapBaseBranch,
		},
		{
			// #20 is of ACME-2, of ACME-1's project and priority at board rank a2, below ACME-1's a1, so
			// its hold of #10 reverses the board order (code-board-order-reversed), which the old rank,
			// priority first, orders the same way and no known cause explains. On this old-rank base
			// the priority-first plant cannot bite, and this one stands in for it. As in the row above,
			// #40 leaves the hold unjudged at 10:00, and it breaks R3 from 10:30.
			name: "a board-order reversal of two issues of one project and one priority", window: "rule-judge-rank",
			plant: plantedHold(10, 20),
			want:  "R3 holdersHigher #10", at: "10:30:00", open: "10:00:00", gap: gapBaseBranch,
		},
		{
			name: "a failure more than 15 minutes after the last complete read", window: "give-way",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if kind, _ := kindOf(e, 30); kind != bridge.GivesWay {
					return e
				}
				return rewritten(e, 30, func(v *bridge.PullRequestVerdict) { v.Kind, v.Unread = bridge.NotJudged, []string{"the state of #30"} })
			},
			want: "R8 giveWayOnlyPastReadGap #30",
		},
		{
			// From the first instant past 10:45 the window has read nothing for more than 15 minutes,
			// and R8 gives every head way, holds and all; the faulty evaluator keeps #30 held.
			name: "a hold retained after 15 minutes without a complete read", window: "give-way",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if kind, _ := kindOf(e, 30); kind != bridge.GivesWay {
					return e
				}
				return rewritten(e, 30, func(v *bridge.PullRequestVerdict) {
					v.Kind, v.Holders, v.Unread = bridge.Held, []bridge.Holder{{Number: 20, Layer: 30}}, []string{"the state of #30"}
				})
			},
			want: "R8 giveWayOnlyPastReadGap #30",
		},
		{
			name: "a give-way within 15 minutes of a complete read", window: "give-way",
			plant: func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if kind, _ := kindOf(e, 30); kind != bridge.NotJudged {
					return e
				}
				return rewritten(e, 30, func(v *bridge.PullRequestVerdict) { v.Kind = bridge.GivesWay })
			},
			want: "R8 giveWayOnlyPastReadGap #30",
		},
		{
			name: "a head the reads that came back do not judge again", window: "give-way",
			plant: func(in bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
				if in.ReadAt == nil || !in.ReadAt.Equal(recovered) {
					return e
				}
				return dropped(e, 30)
			},
			want: "R8 judgedAgainOnRecovery #30",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			j := judgedRun(t, fixture(t, row.window), "recorded-window", row.plant).RuleJudgement
			if !slices.Contains(judgedBreaks(j), row.want) {
				t.Fatalf("breaks %q; want %q among them", judgedBreaks(j), row.want)
			}
			var failed *sim.RuleBreaksError
			if err := j.Failure(); !errors.As(err, &failed) || failed.Breaks != len(j.Breaks) {
				t.Fatalf("the run's failure %v; want one naming its %d breaks", err, len(j.Breaks))
			}
			for _, b := range j.Breaks {
				if b.Repo != repository || b.At == "" || b.Head == "" || b.Line == "" {
					t.Errorf("a break is not whole: %+v", b)
				}
			}
			if row.at == "" {
				return
			}
			brokeAt := func(clock string) bool {
				at := moment(t, clock).Format(time.RFC3339Nano)
				return slices.ContainsFunc(j.Breaks, func(b sim.RuleBreak) bool {
					return fmt.Sprintf("%s %s #%d", b.Rule, b.Predicate, b.PullRequest) == row.want && b.At == at
				})
			}
			if !brokeAt(row.at) || brokeAt(row.open) {
				t.Errorf("breaks %+v; want %q at %s and none at %s", j.Breaks, row.want, row.at, row.open)
			}
			key := strings.Fields(row.want)
			if gapCount(j, key[0], key[1], row.gap) == 0 {
				t.Errorf("no gap of %s %s for %q at %s among %+v", key[0], key[1], row.gap, row.open, j.Unjudged)
			}
		})
	}
}

// ACME-2 is explicitly missing its immutable creation fact at ACME-1's board place.
// Its raw rank is unread, so the planted hold cannot be ranked at any moment.
// The missing source is named as a creation gap, before any possible stack inheritance.
func TestAHoldAtOneBoardPlaceIsUnjudgedNeverAPassNorABreak(t *testing.T) {
	t.Parallel()
	if j := judgedRun(t, fixture(t, "rule-judge-rank"), "recorded-window", nil).RuleJudgement; len(j.Breaks) != 0 {
		t.Fatalf("the canonical verdicts of rule-judge-rank break %q", judgedBreaks(j))
	}
	w := fixture(t, "rule-judge-rank")
	w.Issues["ACME-2"].Rank = []window.RankAt{{At: w.From, Rank: "a1"}}
	w.Issues["ACME-2"].Created = time.Time{}
	j := judgedRun(t, w, "recorded-window", plantedHold(10, 20)).RuleJudgement
	if len(j.Breaks) != 0 {
		t.Errorf("breaks %q of a hold the record cannot rank", judgedBreaks(j))
	}
	if n := checkedCount(j, "R3", "holdersHigher"); n != 0 {
		t.Errorf("R3 holdersHigher counted %d times as checked, a pass or a known failure, of a hold only creation times rank", n)
	}
	if gapCount(j, "R3", "holdersHigher", gapCreation) == 0 {
		t.Errorf("the hold is not named unjudged for the creation fact it needs: %+v", j.Unjudged)
	}
	for _, known := range j.Known {
		if known.Count != 0 {
			t.Errorf("known failures %+v of a hold the record cannot rank", known)
		}
	}
}

// The queue of give-way.json steps for the last time when it merges #30, before 11:30. The judge
// still judges each complete read after that step, from 11:30 to 14:00, and the end of the
// window (ObserveEnd). #40 of ACME-1, added open and in no queue, stands in each of those
// snapshots, so a give-way planted from 12:00 on, within 15 minutes of a read, breaks R8 at 12:00
// and at the end, and at no moment before 12:00, where the plant changes nothing.
func TestTheJudgeJudgesTheMomentsAfterTheLastStep(t *testing.T) {
	t.Parallel()
	w := fixture(t, "give-way")
	repo := w.Repositories[repository]
	repo.PullRequests = append(repo.PullRequests, window.PullRequest{
		Number: 40, Issue: "ACME-1", State: "open", Base: "main", Created: moment(t, "10:00:00"),
		Heads: []window.PRHead{{SHA: "h0000040", At: moment(t, "10:00:00"), Tip: "h0000040", MergeBase: "b0000001"}},
	})
	from := moment(t, "12:00:00")
	j := judgedRun(t, w, "recorded-window", func(_ bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation {
		if at.Before(from) {
			return e
		}
		return rewritten(e, 40, func(v *bridge.PullRequestVerdict) { v.Kind = bridge.GivesWay })
	}).RuleJudgement
	var at []string
	for _, b := range j.Breaks {
		if b.Rule == "R8" && b.Predicate == "giveWayOnlyPastReadGap" && b.PullRequest == 40 {
			at = append(at, b.At)
		}
	}
	for _, clock := range []string{"12:00:00", "14:00:00"} {
		if !slices.Contains(at, moment(t, clock).Format(time.RFC3339Nano)) {
			t.Errorf("give-ways of #40 broke R8 at %v; want a break at %s, after the last step", at, clock)
		}
	}
	if j.AfterSteps == 0 || j.Failure() == nil {
		t.Errorf("judged %d moments after the last step, failure %v", j.AfterSteps, j.Failure())
	}
}

// A repository whose queue never steps, acme/repo-2 beside rule-judge.json's acme/repo-1 with a
// base commit at 12:00 and one open pull request of no issue, is judged at every recorded moment
// once the run has ended: the replay's first moment, the base commit and the end of the window.
// A success planted on #5, whose issue link is not read, breaks R8 there.
func TestTheJudgeJudgesARepositoryWhoseQueueNeverSteps(t *testing.T) {
	t.Parallel()
	const other = "acme/repo-2"
	w := fixture(t, "rule-judge")
	w.Repositories[other] = &window.Repository{
		BaseBranch:  "main",
		BaseCommits: []window.BaseCommit{{SHA: "c0000001", At: moment(t, "09:00:00")}, {SHA: "c0000002", At: moment(t, "12:00:00")}},
		PullRequests: []window.PullRequest{{
			Number: 5, State: "open", Base: "main", Created: moment(t, "10:00:00"),
			Heads: []window.PRHead{{SHA: "h0000005", At: moment(t, "10:00:00"), Tip: "h0000005", MergeBase: "c0000001"}},
		}},
	}
	var judged []time.Time
	j := judgedRun(t, w, "recorded-window", func(in bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation {
		if in.Repo != other {
			return e
		}
		judged = append(judged, at)
		return rewritten(e, 5, func(v *bridge.PullRequestVerdict) { v.Kind, v.Unread = bridge.Free, nil })
	}).RuleJudgement
	if want := []time.Time{moment(t, "10:00:00"), moment(t, "12:00:00"), moment(t, "14:00:00")}; !slices.EqualFunc(judged, want, time.Time.Equal) {
		t.Errorf("%s judged at %v; want %v", other, judged, want)
	}
	if !slices.ContainsFunc(j.Breaks, func(b sim.RuleBreak) bool {
		return b.Repo == other && b.Rule == "R8" && b.Predicate == "noSuccessOnUnread" && b.PullRequest == 5
	}) {
		t.Errorf("breaks %+v; want #5's success on an unread issue link in %s", j.Breaks, other)
	}
}

// pullsAt reads a moment between two steps by the work clock in force then. The run plays a piece
// of #1's work from 10:00, its recorded start 09:00, to 10:40, its recorded end 09:40, and the
// record pushes h2 at 09:35. Steps at 10:20 and 10:50 read #1, and the record's merge at 10:30
// falls between them. At 10:30 the work had reached 09:30, so #1 stands at h1, though the clock
// the step at 10:50 reads, from 09:40 at 10:40, would put it at h2; from 10:35 it stands at h2.
// Where no step before says the clock of then, or the clock now does not run on from it, the head
// at 10:30 is not read.
func TestPullsAtReadsAMomentByTheWorkClockOfThen(t *testing.T) {
	t.Parallel()
	record := &window.Repository{PullRequests: []window.PullRequest{{Number: 1, Heads: []window.PRHead{
		{SHA: "h1", At: moment(t, "08:00:00")}, {SHA: "h2", At: moment(t, "09:35:00")},
	}}}}
	running := sim.QueuePull{Number: 1, WorkAt: moment(t, "09:00:00"), WorkSince: moment(t, "10:00:00"), WorkStops: moment(t, "09:40:00")}
	ended := sim.QueuePull{Number: 1, WorkAt: moment(t, "09:40:00"), WorkSince: moment(t, "10:40:00")}
	stopped := sim.QueuePull{Number: 1, WorkAt: moment(t, "09:20:00"), WorkStill: true}
	resumed := sim.QueuePull{Number: 1, WorkAt: moment(t, "09:10:00"), WorkSince: moment(t, "10:30:00"), WorkStops: moment(t, "09:40:00")}
	stepped := clocksOf(nil, []sim.QueuePull{running})
	for _, row := range []struct {
		name   string
		prev   []workClock
		now    sim.QueuePull
		clock  string
		head   string
		unread bool
	}{
		{"before the piece ended, by the clock of the step at 10:20", stepped, ended, "10:30:00", "h1", false},
		{"as the run's work reaches h2's push", stepped, ended, "10:35:00", "h2", false},
		{"after the piece ended, by the clock of the step at 10:50", stepped, ended, "10:45:00", "h2", false},
		{"a clock that did not change", stepped, running, "10:15:00", "h1", false},
		{"no step before to say the clock of then", nil, ended, "10:30:00", "h2", true},
		{"work that stands still since a moment not known", stepped, stopped, "10:30:00", "h1", true},
		{"work cut and resumed since the step at 10:20", stepped, resumed, "10:25:00", "h1", true},
	} {
		then, unread, err := pullsAt(record, []sim.QueuePull{row.now}, row.prev, moment(t, row.clock))
		if err != nil {
			t.Fatal(err)
		}
		if then[0].Head != row.head || unread[1] != row.unread {
			t.Errorf("%s: #1 at %s stands at %q, unread %t; want %q, unread %t", row.name, row.clock, then[0].Head, unread[1], row.head, row.unread)
		}
	}
}

// A pull request whose work clock does not place it at a moment (pullsAt's unread) keeps its
// place in the snapshot with its head, whether it is open and its queue head not read: #40 of
// rule-judge-rank.json closed at 10:30, and the snapshot at 11:00 leaves it out only where its
// clock places it.
func TestASnapshotKeepsAPullRequestItsClockDoesNotPlaceUnread(t *testing.T) {
	t.Parallel()
	w := fixture(t, "rule-judge-rank")
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	q := sim.Queue{Repo: repository}
	pulls := []sim.QueuePull{{Number: 40, Head: "h0000040"}}
	at := moment(t, "11:00:00")
	if in, _ := r.snapshot(q, pulls, nil, at, nil); len(in.PullRequests) != 0 {
		t.Fatalf("the closed #40 stands in the snapshot: %+v", in.PullRequests)
	}
	in, missing := r.snapshot(q, pulls, nil, at, map[int]bool{40: true})
	if len(in.PullRequests) != 1 || in.PullRequests[0].FactsHead != "" || !slices.Contains(in.PullRequests[0].Unread, bridge.UnreadState) {
		t.Fatalf("an unplaced #40: %+v", in.PullRequests)
	}
	for _, field := range []string{"head_sha", "open", "queue_head_sha"} {
		if !slices.Contains(missing[40], field) {
			t.Errorf("an unplaced #40 does not name %s missing: %v", field, missing[40])
		}
	}
}

// merge-window.json's first step is #10's entry at 11:10, and the work clocks the run reads there
// took effect after 10:00, when ACME-1's and ACME-2's merging began, so at the replay's first
// moment, 10:00, no step before says where #10's or #20's work stood (pullsAt). Each stays in the
// snapshot with its head, whether it is open and its queue head not read, which leaves its base
// branch unread, so the window has not established its trunk: the canonical evaluator names its
// stack alone, which names what it could not read (namesFacts), and the run finds no rule break.
func TestAPullRequestItsClockDoesNotPlaceIsNotJudgedOnItsStack(t *testing.T) {
	t.Parallel()
	first := moment(t, "10:00:00")
	named := map[int][]string{}
	j := judgedRun(t, fixture(t, "merge-window"), "recorded-window", func(_ bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation {
		if at.Equal(first) {
			for _, h := range e.Heads {
				for _, v := range h.PullRequests {
					if v.Kind == bridge.NotJudged {
						named[v.Number] = v.Unread
					}
				}
			}
		}
		return e
	}).RuleJudgement
	for _, n := range []int{10, 20} {
		if want := []string{fmt.Sprintf("the stack of #%d", n)}; !slices.Equal(named[n], want) {
			t.Errorf("at 10:00 #%d is not judged on %q; want %q", n, named[n], want)
		}
	}
	if len(j.Breaks) != 0 || j.Failure() != nil {
		t.Fatalf("the canonical verdicts of merge-window.json break %q", judgedBreaks(j))
	}
	if checkedCount(j, "R8", "noSuccessOnUnread") == 0 {
		t.Errorf("R8 noSuccessOnUnread was never checked: %+v", j.Checked)
	}
}

// The replay prepares each snapshot with its repository's cap (judge): under a cap of 1 the queue
// holding #1 leaves #2, ready and clean against #1's head, waiting for the cap, and with no cap
// the same snapshot frees #2. The verdicts differ only by the cap the evaluator was prepared with.
func TestTheJudgePreparesEachSnapshotWithItsRepositorysCap(t *testing.T) {
	t.Parallel()
	in := ruleRepo(queuedPull(1, "ACME-4"), readyPull(2, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head2", "head1"})
	for _, row := range []struct {
		cap    uint
		checks []string
		want   bridge.VerdictKind
	}{
		{1, []string{"ci", "approval", windowCheck}, bridge.WaitsForCap},
		{0, []string{"ci", "approval", windowCheck}, bridge.Free},
		{1, []string{"ci", "approval"}, bridge.Free},
		{1, nil, bridge.NotJudged},
	} {
		input := in
		input.RequiredChecks = row.checks
		r := &Rule{caps: map[string]uint{in.Repo: row.cap}, readers: map[string]*gitReader{in.Repo: {conflicts: answers}}}
		e, _ := r.judge(input, ruleNow, false)
		if r.err != nil {
			t.Fatal(r.err)
		}
		if got, _ := kindOf(e, 2); got != row.want {
			t.Errorf("under a cap of %d #2 is %s; want %s", row.cap, bridge.Name(got), bridge.Name(row.want))
		}
	}
	optional := in
	optional.RequiredChecks = []string{"ci", "approval"}
	conflict := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head2", "head1"})
	r := &Rule{caps: map[string]uint{in.Repo: 1}, readers: map[string]*gitReader{in.Repo: {conflicts: conflict}}}
	e, _ := r.judge(optional, ruleNow, false)
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantVerdict(t, e, 2, bridge.Held, 1)
}

// Caps are explicit replay settings, never fixed deployment defaults or inferred history.
// The cap applies only while the recorded base requires merge-window, with its one trim
// at first known enforcement. Malformed settings and unrecorded repositories are refused.
func TestTheReplayAppliesTheConfiguredCapsAsSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		merge string
		repo  string
		cap   uint
	}{
		{"recorded-window+caps=" + repository + ":1", repository, 1},
		{"recorded-window+caps=none", repository, 0},
		{"recorded-window", repository, 0},
		{"recorded-window", "cybermonklabs/legion", 0},
		{"recorded-window", "theorem-labs/agent-infra", 0},
	} {
		w := fixture(t, "rule-judge")
		repo := w.Repositories[repository]
		repo.RequiredChecks = []window.RequiredChecksAt{{Branch: "main", From: w.From, Contexts: []string{windowCheck}, Read: true}}
		repo.RecordedFacts = append(repo.RecordedFacts, window.RecordedFact{Kind: window.FactRequiredChecks, From: w.From, To: w.To})
		if row.repo != repository {
			w.Repositories[row.repo] = w.Repositories[repository]
			delete(w.Repositories, repository)
		}
		result := judgedRun(t, w, row.merge, nil)
		j := result.RuleJudgement
		if !slices.Equal(j.Caps, []sim.QueueCapSetting{{Repo: row.repo, Cap: row.cap}}) || len(j.Breaks) != 0 {
			t.Errorf("%s over %s: caps %+v, breaks %q", row.merge, row.repo, j.Caps, judgedBreaks(j))
		}
		if len(result.EntryVerdicts) == 0 {
			t.Errorf("%s over %s kept no row", row.merge, row.repo)
		}
		for _, v := range result.EntryVerdicts {
			if v.QueueCap != row.cap {
				t.Errorf("%s over %s: row %+v; want queue cap %d", row.merge, row.repo, v, row.cap)
			}
		}
		trims, want := checkedCount(j, "R26", "initialTailTrim"), 0
		if row.cap > 0 {
			want = 1
		}
		if trims != want || gapCount(j, "R26", "initialTailTrim", gapTailTrim) != 0 {
			t.Errorf("%s over %s: the initial tail trim checked %d times, unjudged %d; want %d checks, of the empty queue at the first moment",
				row.merge, row.repo, trims, gapCount(j, "R26", "initialTailTrim", gapTailTrim), want)
		}
	}
	for _, row := range []struct{ caps, says string }{
		{repository, "no owner/name:n entry"},
		{"acme:1", "no owner/name:n entry"},
		{repository + ":0", "no whole number of at least 1"},
		{repository + ":x", "no whole number of at least 1"},
		{repository + ":1," + repository + ":2", "twice"},
	} {
		if _, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "recorded-window+caps="+row.caps); err == nil || !strings.Contains(err.Error(), row.says) {
			t.Errorf("caps=%s: %v; want a refusal saying %q", row.caps, err, row.says)
		}
	}
	_, err := sim.Run(fixture(t, "rule-judge"), sim.Options{Admission: "main", Merge: "recorded-window+caps=acme/missing:2", Priority: "priority-first"})
	if err == nil || !strings.Contains(err.Error(), "recorded-window caps: acme/missing is no repository the window records") {
		t.Errorf("a cap of a repository the window does not record: %v", err)
	}
}

// The cap's one tail trim is checked at first enforcement. A nonempty queue is unjudged
// because an observer removes nothing; a repository with no applicable cap has no trim.
func TestInitialTailTrimIsCheckedOnAnEmptyQueueAndUnjudgedOnAQueueWithEntries(t *testing.T) {
	t.Parallel()
	const key = "R26 initialTailTrim"
	gap := Unjudged{Rule: "R26", Predicate: "initialTailTrim", Reason: gapTailTrim}
	empty := ruleInput(ruleRepo(readyPull(1, "ACME-1")), verdictsOf(verdict(1, bridge.Free)), nil)
	empty.QueueCap = 1
	if r := initialTailTrim(empty); r.Checked[key] != 1 || len(r.Unjudged) != 0 {
		t.Errorf("an empty queue under a cap of 1: checked %v, unjudged %v; want one check", r.Checked, r.Unjudged)
	}
	held := ruleInput(ruleRepo(queuedPull(1, "ACME-1"), queuedPull(2, "ACME-2")), verdictsOf(verdict(1, bridge.Queued), verdict(2, bridge.Queued)), nil)
	held.QueueCap = 1
	if r := initialTailTrim(held); len(r.Checked) != 0 || r.Unjudged[gap] != 1 || len(r.Unjudged) != 1 {
		t.Errorf("a queue of two entries under a cap of 1: checked %v, unjudged %v; want the gap %q alone", r.Checked, r.Unjudged, gapTailTrim)
	}
	held.QueueCap = 0
	if r := initialTailTrim(held); len(r.Checked) != 0 || len(r.Unjudged) != 0 {
		t.Errorf("no cap: checked %v, unjudged %v; want no trim judged", r.Checked, r.Unjudged)
	}
}

// Not parallel: it lowers the package's bound on breaks, which every other test reads. A break past
// the bound refuses the run (sim.ObservationError), naming the bound, the repository and the
// moment, with no result to report, and the judgement keeps exactly the bound.
func TestRuleBreaksPastTheirBoundFailTheRun(t *testing.T) {
	defer func(bound int) { breakBound = bound }(breakBound)
	breakBound = 1
	r := recordedRule(t)
	r.plant = func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
		return rewritten(e, 20, func(v *bridge.PullRequestVerdict) { v.Kind, v.Unread = bridge.Free, nil })
	}
	_, err := sim.Run(fixture(t, "rule-judge"), sim.Options{Rules: hookRegistry(t, func() sim.MergeRule { return r }),
		Admission: "main", Merge: "hook", Priority: "priority-first", Seed: 1})
	for _, text := range []string{"sim: observe merge rule:", "rule breaks reached their bound of 1", repository, "2001-03-05T"} {
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Fatalf("breaks past their bound: %v; want a refusal naming %q", err, text)
		}
	}
	var refused *sim.ObservationError
	if !errors.As(err, &refused) {
		t.Fatalf("breaks past their bound: %T %v; want a sim.ObservationError", err, err)
	}
	if len(r.judged.breaks) != 1 {
		t.Fatalf("kept %d breaks; want exactly the bound", len(r.judged.breaks))
	}
}

// The record's blocked_by links give each issue's unfinished start prerequisites at a moment,
// followed from the snapshot's issues to each issue they block and on, with the facts of a blocked
// issue the snapshot does not hold; a finished blocker gives none, and a blocker whose status is
// not recorded is named among the unread blockers, the links still read.
func TestRecordFactsFollowTheRecordedBlockedByLinks(t *testing.T) {
	t.Parallel()
	w := fixture(t, "rule-judge")
	w.Issues["ACME-9"] = &window.Issue{
		Key: "ACME-9", Project: "ACME",
		Created:          moment(t, "09:00:00"),
		Status:           []window.StatusAt{{At: moment(t, "10:00:00"), Status: "in_progress"}},
		ResolvedPriority: []window.ResolvedAt{{At: moment(t, "10:00:00"), Priority: "P0"}},
		Rank:             []window.RankAt{{At: moment(t, "10:00:00"), Rank: "a9"}},
		BlockedBy:        []window.BlockLink{{Blocker: "ACME-3", From: moment(t, "10:30:00")}},
	}
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	in := bridge.SnapshotInput{Repo: repository, Issues: map[string]bridge.IssueFacts{
		"ACME-1": {Project: "ACME", Rank: "a0"}, "ACME-3": {Project: "ACME", Rank: "a2"},
	}}
	facts, blocked := r.recordFacts(in, moment(t, "11:00:00"))
	zero := 0
	if want := map[string][]string{"ACME-3": {"ACME-1"}, "ACME-9": {"ACME-3"}}; !reflect.DeepEqual(facts.BlockedBy, want) || !facts.BlockedByRead || facts.UnreadBlockers != nil || facts.ReadTimesRecorded {
		t.Errorf("facts at 11:00 = %+v; want blocked_by %v, read, and no read times", facts, want)
	}
	if want := map[string]bridge.IssueFacts{"ACME-9": {
		Project: "ACME", Rank: "a9", Priority: &zero, CreatedAt: moment(t, "09:00:00"),
		Status: "in_progress", BlockedBy: []string{"ACME-3"},
	}}; !reflect.DeepEqual(blocked, want) {
		t.Errorf("blocked issues at 11:00 = %+v; want %+v", blocked, want)
	}
	if facts, blocked := r.recordFacts(in, moment(t, "10:15:00")); !reflect.DeepEqual(facts.BlockedBy, map[string][]string{"ACME-3": {"ACME-1"}}) || blocked != nil {
		t.Errorf("facts at 10:15, before ACME-9's link = %+v, %+v", facts, blocked)
	}
	w.Issues["ACME-1"].Status = append(w.Issues["ACME-1"].Status, window.StatusAt{At: moment(t, "10:50:00"), Status: "done"})
	if facts, _ := r.recordFacts(in, moment(t, "11:00:00")); !reflect.DeepEqual(facts.BlockedBy, map[string][]string{"ACME-9": {"ACME-3"}}) || !facts.BlockedByRead {
		t.Errorf("facts once ACME-1 is done = %+v", facts)
	}
	w.Issues["ACME-3"].Status = nil
	if facts, _ := r.recordFacts(in, moment(t, "11:00:00")); !facts.BlockedByRead || facts.BlockedBy != nil ||
		!reflect.DeepEqual(facts.UnreadBlockers, map[string]bool{"ACME-3": true}) {
		t.Errorf("facts with ACME-3's status unrecorded = %+v; want ACME-3 alone unread, the links read", facts)
	}
}

// The moments between two steps are the replay's first moment, the record's merge boundaries and
// complete reads, and each moment R8's give-way begins, each once and none at the step itself; at
// the run's end they run up to the end of the window's reach, the end itself included.
func TestTheMomentsBetweenStepsAreRecordedTransitions(t *testing.T) {
	t.Parallel()
	w := fixture(t, "give-way")
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	begins := moment(t, "10:45:00").Add(time.Nanosecond)
	got, err := r.between(repository, moment(t, "11:05:00"), false)
	want := []time.Time{moment(t, "10:00:00"), moment(t, "10:10:00"), moment(t, "10:20:00"), moment(t, "10:30:00"), begins, moment(t, "11:00:00")}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("moments before the first step = %v, %v; want %v", got, err, want)
	}
	r.judged.last[repository] = moment(t, "10:30:00")
	if got, err := r.between(repository, moment(t, "11:00:00"), false); err != nil || !slices.Equal(got, []time.Time{begins}) {
		t.Errorf("moments in (10:30, 11:00) = %v, %v; want the give-way's start alone", got, err)
	}
	r.judged.last[repository] = moment(t, "13:30:00")
	if got, err := r.between(repository, moment(t, "14:00:00"), true); err != nil ||
		!slices.Equal(got, []time.Time{moment(t, "13:40:00"), moment(t, "13:50:00"), moment(t, "14:00:00")}) {
		t.Errorf("moments in (13:30, 14:00] = %v, %v; want the reads to the end, the end once", got, err)
	}
	delete(r.judged.last, repository)
	if got, err := r.between(repository, moment(t, "10:15:00"), true); err != nil ||
		!slices.Equal(got, []time.Time{moment(t, "10:00:00"), moment(t, "10:10:00"), moment(t, "10:15:00")}) {
		t.Errorf("moments of a repository never judged up to 10:15 = %v, %v; want the first moment, the read and 10:15", got, err)
	}
	reads := []time.Time{moment(t, "10:00:00"), moment(t, "10:10:00"), moment(t, "10:10:00"), moment(t, "10:30:00"), moment(t, "11:00:00")}
	starts := giveWayStarts(reads, moment(t, "09:00:00"), moment(t, "12:00:00"))
	if want := []time.Time{moment(t, "10:25:00").Add(time.Nanosecond), begins, moment(t, "11:15:00").Add(time.Nanosecond)}; !slices.Equal(starts, want) {
		t.Errorf("give-way starts = %v; want %v", starts, want)
	}
}

// A repository whose record holds complete reads is read at the newest of them, its queue too,
// and not read yet before the first; it names no read times missing.
func TestTheSnapshotReadsTheRecordedReadClock(t *testing.T) {
	t.Parallel()
	w := fixture(t, "give-way")
	w.Repositories[repository].CompleteReads = w.Repositories[repository].CompleteReads[1:]
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	q := sim.Queue{Repo: repository}
	pulls := []sim.QueuePull{{Number: 30, Head: "h0000030"}}
	for _, row := range []struct {
		clock, read string
		kind        bridge.VerdictKind
	}{
		{"10:05:00", "", bridge.NotJudged},
		{"10:40:00", "10:30:00", bridge.NotJudged},
		{"10:50:00", "10:30:00", bridge.GivesWay},
		{"11:00:00", "11:00:00", bridge.NotJudged},
	} {
		at := moment(t, row.clock)
		in, missing := r.snapshot(q, pulls, nil, at, nil)
		switch {
		case row.read == "":
			if in.ReadAt != nil || in.QueueReadAt != nil {
				t.Errorf("at %s, before the first read: read at %v, queue read at %v", row.clock, in.ReadAt, in.QueueReadAt)
			}
		case in.ReadAt == nil || in.QueueReadAt == nil || !in.ReadAt.Equal(moment(t, row.read)) || !in.QueueReadAt.Equal(moment(t, row.read)):
			t.Errorf("at %s: read at %v, queue read at %v; want %s", row.clock, in.ReadAt, in.QueueReadAt, row.read)
		}
		if slices.Contains(missing[30], "repository_read_times") {
			t.Errorf("at %s, #30 names read times the record holds: %v", row.clock, missing[30])
		}
		if got := evaluated(t, in, at)[30]; got.Kind != row.kind {
			t.Errorf("at %s, #30 = %+v; want %s", row.clock, got, bridge.Name(row.kind))
		}
	}
}

// R8's recovery reads two moments: at a moment within 15 minutes of a recorded complete read,
// each pull request of the snapshot that gave way at the last judged moment has a verdict again
// that does not give way. One that left the snapshot is not judged, and a moment still past the
// bound judges none; a record without read times leaves it unjudged at every moment.
func TestJudgedAgainOnRecoveryReadsTwoMoments(t *testing.T) {
	t.Parallel()
	in := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"), readyPull(5, "ACME-3"))
	input := ruleInput(in, verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.GivesWay)), nil)
	gave := map[int]bool{1: true, 2: true, 3: true, 5: true, 6: false}
	r := judgedAgainOnRecovery(gave, input)
	if r.Checked["R8 judgedAgainOnRecovery"] != 3 {
		t.Errorf("checked %v; want #1, #2 and #5", r.Checked)
	}
	wantBreaks(t, r, "R8 judgedAgainOnRecovery #2 #0", "R8 judgedAgainOnRecovery #5 #0")
	past := ruleNow.Add(-20 * time.Minute)
	stale := input
	stale.Snapshot.ReadAt = &past
	unrecorded := input
	unrecorded.Record.ReadTimesRecorded = false
	for name, each := range map[string]RuleInput{"past the bound": stale, "no read times": unrecorded} {
		if r := judgedAgainOnRecovery(gave, each); len(r.Checked) != 0 || len(r.Breaks) != 0 {
			t.Errorf("%s: checked %v, broke %v", name, r.Checked, r.Breaks)
		}
	}
	gap := Unjudged{Rule: "R8", Predicate: "judgedAgainOnRecovery", Reason: gapReadTimes}
	for name, each := range map[string]map[int]bool{"after a give-way": gave, "at a first moment": nil} {
		if r := judgedAgainOnRecovery(each, unrecorded); r.Unjudged[gap] != 1 || len(r.Unjudged) != 1 {
			t.Errorf("no read times, %s: unjudged %v; want the gap %q once", name, r.Unjudged, gapReadTimes)
		}
	}
	if r := judgedAgainOnRecovery(gave, stale); len(r.Unjudged) != 0 {
		t.Errorf("a record with read times, past the bound: unjudged %v", r.Unjudged)
	}
}

func TestReplayCapStartsAtFirstKnownEnforcement(t *testing.T) {
	t.Parallel()
	in := ruleRepo()
	r := &Rule{caps: map[string]uint{in.Repo: 1}, judged: newJudgement()}
	in.RequiredChecks = []string{"ci", "approval"}
	r.judgeRules(in, bridge.Evaluation{}, nil, ruleNow, true, atStep)
	if r.judged.enforced[in.Repo] || r.judged.checked["R26 initialTailTrim"] != 0 {
		t.Fatal("a configured cap started while the recorded check was optional")
	}
	in.RequiredChecks = nil
	r.judgeRules(in, bridge.Evaluation{}, nil, ruleNow.Add(time.Minute), true, atStep)
	if r.judged.enforced[in.Repo] ||
		r.judged.unjudged[Unjudged{Rule: "R26", Predicate: "initialTailTrim", Reason: gapRequiredChecks}] == 0 {
		t.Fatal("missing required-check facts became known absence or first enforcement")
	}
	in = ruleRepo(queuedPull(1, "ACME-1"), queuedPull(2, "ACME-2"))
	e := judgedBy(t, in, 1, nil)
	r.judgeRules(in, e, nil, ruleNow.Add(2*time.Minute), true, atStep)
	if !r.judged.enforced[in.Repo] || r.judged.checked["R26 initialTailTrim"] != 0 ||
		r.judged.unjudged[Unjudged{Rule: "R26", Predicate: "initialTailTrim", Reason: gapTailTrim}] != 1 {
		t.Fatal("the first enforced cap did not judge the then-nonempty queue as an unperformed trim")
	}
	in.RequiredChecks = []string{"ci", "approval"}
	r.judgeRules(in, e, nil, ruleNow.Add(3*time.Minute), true, atStep)
	in.RequiredChecks = []string{"ci", "approval", windowCheck}
	r.judgeRules(in, e, nil, ruleNow.Add(4*time.Minute), true, atStep)
	if r.judged.unjudged[Unjudged{Rule: "R26", Predicate: "initialTailTrim", Reason: gapTailTrim}] != 1 {
		t.Fatal("requiring the window again opened a second trim boundary")
	}
}

func TestIssueFactsAtKeepsUnrecordedSourcesUnknown(t *testing.T) {
	t.Parallel()
	at := moment(t, "11:00:00")
	issue := &window.Issue{Key: "ACME-1", Project: "ACME",
		Rank: []window.RankAt{{At: moment(t, "10:00:00"), Rank: "a"}}}
	facts, held := issueFactsAt(issue, at)
	if !held || !facts.CreatedAt.IsZero() || facts.Status != "" || facts.BlockedBy != nil || facts.Private != nil {
		t.Fatalf("raw unknowns were replaced: %+v, held %t", facts, held)
	}
	issue.BlockedBy = []window.BlockLink{}
	issue.Status = []window.StatusAt{{At: moment(t, "11:30:00"), Status: "done"}}
	facts, held = issueFactsAt(issue, at)
	if !held || facts.BlockedBy == nil || len(facts.BlockedBy) != 0 || facts.Status != "" {
		t.Fatalf("known empty links or a future status were changed: %+v", facts)
	}
}

// Dependency knowledge reaches the consumer through real raw input and the
// window file, including empty sets that have no link span to serialize.
func TestIssueFactsAtPreservesDependencyKnowledgeBoundaries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := raw.RawManifest{
		Format:       raw.RawFormat,
		Project:      "ACME",
		From:         moment(t, "10:00:00"),
		To:           moment(t, "12:00:00"),
		Before:       window.Duration(time.Hour),
		TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{
			Start:   moment(t, "09:00:00"),
			Release: "legion-v20.42.5",
			Commit:  strings.Repeat("a", 40),
			Rule:    "legion-v20.42.5",
		}},
		Files: map[string]string{},
	}
	var events []string
	for i, snapshot := range []struct{ clock, links string }{
		{"10:05:00", ""},
		{"10:15:00", `,"blocked_by":["ACME-3","ACME-2","ACME-2"]`},
		{"10:25:00", ""},
		{"10:30:00", `,"blocked_by":[]`},
		{"10:40:00", `,"blocked_by":["ACME-2"]`},
		{"10:50:00", `,"blocked_by":null`},
		{"11:00:00", `,"blocked_by":[]`},
		{"11:10:00", `,"blocked_by":["ACME-3"]`},
		{"11:20:00", `,"blocked_by":["ACME-2","ACME-3"]`},
	} {
		events = append(events, fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":%q,"payload":{"key":"ACME-1","status":"todo","priority":2,"resolved_priority":2,"rank":"a0","changed":["status"]%s}}`,
			101+i, i+1, moment(t, snapshot.clock).Format(time.RFC3339Nano), snapshot.links))
	}
	for name, body := range map[string]string{
		raw.RawLogFile:                     `{"time":"2001-03-05T09:00:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}` + "\n",
		raw.RawEventsDir + "/ACME-1.jsonl": strings.Join(events, "\n") + "\n",
		raw.RawEventsDir + "/ACME-2.jsonl": `{"id":201,"seq":1,"issue_key":"ACME-2","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:30:00Z","payload":{"status":"todo","priority":2,"rank":"a0","changed":["status"],"blocked_by":[]}}` + "\n",
		raw.RawEventsDir + "/ACME-3.jsonl": `{"id":301,"seq":1,"issue_key":"ACME-3","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:05:00Z","payload":{"status":"todo","priority":2,"rank":"a0","changed":["blocked_by"]}}` + "\n" +
			`{"id":302,"seq":2,"issue_key":"ACME-3","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:50:00Z","payload":{"status":"todo","priority":2,"rank":"a0","changed":["blocked_by"],"blocked_by":null}}` + "\n",
		raw.RawIssuesDir + "/ACME-1.json": `{"key":"ACME-1","status":"done","priority":0,"resolved_priority":0,"rank":"z","blocked_by":["CURRENT-1"],"created_at":"2001-03-05T08:15:00Z"}`,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		manifest.Files[name] = fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	}
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, raw.RawManifestFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	built, err := raw.Build(dir, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "window.json.gz")
	sum, _, err := window.Write(out, built)
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := window.Read(out, sum)
	if err != nil {
		t.Fatal(err)
	}
	issue := w.Issues["ACME-1"]
	before, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		clock string
		links []string
	}{
		{"10:00:00", nil},
		{"10:05:00", nil},
		{"10:14:59.999999999", nil},
		{"10:15:00", []string{"ACME-2", "ACME-3"}},
		{"10:24:59.999999999", []string{"ACME-2", "ACME-3"}},
		{"10:25:00", nil},
		{"10:29:59.999999999", nil},
		{"10:30:00", []string{}},
		{"10:39:59.999999999", []string{}},
		{"10:40:00", []string{"ACME-2"}},
		{"10:49:59.999999999", []string{"ACME-2"}},
		{"10:50:00", nil},
		{"10:59:59.999999999", nil},
		{"11:00:00", []string{}},
		{"11:09:59.999999999", []string{}},
		{"11:10:00", []string{"ACME-3"}},
		{"11:19:59.999999999", []string{"ACME-3"}},
		{"11:20:00", []string{"ACME-2", "ACME-3"}},
		{"12:00:00", []string{"ACME-2", "ACME-3"}},
	} {
		t.Run(test.clock, func(t *testing.T) {
			at := moment(t, test.clock)
			facts, held := issueFactsAt(issue, at)
			if !held || !reflect.DeepEqual(facts.BlockedBy, test.links) {
				t.Fatalf("dependencies at %s = %#v, held %t; want %#v", test.clock, facts.BlockedBy, held, test.links)
			}
			if !facts.CreatedAt.Equal(moment(t, "08:15:00")) {
				t.Errorf("creation at %s = %s, want the immutable detail fact", test.clock, facts.CreatedAt)
			}
			// The returned set belongs to the caller, not the window.
			for i := range facts.BlockedBy {
				facts.BlockedBy[i] = "MUTATED-1"
			}
			again, _ := issueFactsAt(issue, at)
			if !reflect.DeepEqual(again.BlockedBy, test.links) {
				t.Errorf("changing returned links changed the window: %#v", again.BlockedBy)
			}
		})
	}
	for _, test := range []struct {
		key, clock string
		read       bool
	}{
		{"ACME-2", "10:29:59.999999999", false},
		{"ACME-2", "10:30:00", true},
		{"ACME-2", "12:00:00", true},
		{"ACME-3", "10:00:00", false},
		{"ACME-3", "10:05:00", false},
		{"ACME-3", "10:50:00", false},
		{"ACME-3", "12:00:00", false},
	} {
		facts, held := issueFactsAt(w.Issues[test.key], moment(t, test.clock))
		if !held || (facts.BlockedBy != nil) != test.read || len(facts.BlockedBy) != 0 {
			t.Errorf("%s dependencies at %s = %#v, held %t; want empty, read %t",
				test.key, test.clock, facts.BlockedBy, held, test.read)
		}
	}
	after, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) {
		t.Error("reading dependency facts changed the input issue")
	}
}

func TestReplayFirstEnforcementDuringGiveWayDoesNotReopenTrim(t *testing.T) {
	t.Parallel()
	in := ruleRepo(queuedPull(1, "ACME-1"), queuedPull(2, "ACME-2"))
	r := &Rule{caps: map[string]uint{in.Repo: 1}, judged: newJudgement()}
	e := judgedBy(t, in, 1, nil)
	r.judgeRules(in, e, nil, ruleNow.Add(time.Hour), true, atStep)
	gap := Unjudged{Rule: "R26", Predicate: "initialTailTrim", Reason: gapTailTrim}
	if !r.judged.enforced[in.Repo] || r.judged.unjudged[gap] != 1 {
		t.Fatal("first enforcement during give-way did not consume the one trim boundary")
	}
	fresh := ruleNow.Add(time.Hour + time.Minute)
	in.ReadAt, in.QueueReadAt = &fresh, &fresh
	r.judgeRules(in, e, nil, fresh, true, atStep)
	if r.judged.unjudged[gap] != 1 {
		t.Fatal("recovery opened another trim boundary")
	}
}
