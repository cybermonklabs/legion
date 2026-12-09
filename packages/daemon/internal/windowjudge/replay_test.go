package windowjudge

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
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
// moment of the replay, the moments between two steps among them, and checks the predicates the
// window's queued entry, its shared head and its pull requests outside the queue exercise. R8's
// give-way is unjudged, never a pass, since the record holds no complete read; R5's and R9's facts
// are unrecorded; the bridge's evaluator raises no rank by blocked_by, so the run does not prove
// full conformance; and the caps are the replay's settings.
func TestTheRuleJudgeFindsNoBreakInTheCanonicalVerdictsOfARecordedWindow(t *testing.T) {
	t.Parallel()
	result := judgedRun(t, fixture(t, "rule-judge"), "recorded-window", nil)
	j := result.RuleJudgement
	if len(j.Breaks) != 0 || j.Failure() != nil {
		t.Fatalf("the canonical verdicts break %q", judgedBreaks(j))
	}
	if len(result.EntryVerdicts) != 2 {
		t.Fatalf("rows %+v; want one for each of the two stays that enter", result.EntryVerdicts)
	}
	if j.Moments <= len(result.EntryVerdicts) || j.Between == 0 || j.Judgements < j.Moments {
		t.Fatalf("judged %d moments, %d between steps, %d judgements", j.Moments, j.Between, j.Judgements)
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
	if j.Base.BlockedBy || j.OneRank || j.FullConformance {
		t.Errorf("rank base %+v proves full conformance, though the bridge carries no blocked_by", j.Base)
	}
	var lacks []string
	for _, known := range j.Known {
		lacks = append(lacks, known.Cause)
		if known.Count != 0 {
			t.Errorf("known failures %+v where no rank is compared", known)
		}
	}
	if !slices.Contains(lacks, string(CauseBlockedBy)) {
		t.Errorf("known causes %v lack the blocked_by raise", lacks)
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

// Each fault a test plants in the evaluations, as a faulty evaluator would return them, is a rule
// break of its rule and predicate, printed whole, and fails the run (RuleJudgement.Failure).
func TestPlantedFaultsAreRuleBreaksThatFailTheRun(t *testing.T) {
	t.Parallel()
	recovered := moment(t, "11:00:00")
	for _, row := range []struct {
		name, window string
		plant        plantFunc
		want         string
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
		})
	}
}

// A hold by a pull request outside the queue, which R3 judges by effective rank, cannot be judged
// on a recorded window: the record holds no draft, branch or stack course, so no pull request's
// state is read at its head, and the rank and readiness of the holder are gaps. The planted hold
// is unjudged, never checked as a pass, and breaks no rule the facts settle.
func TestAHoldTheRecordedFormatCannotRankIsUnjudgedNeverAPass(t *testing.T) {
	t.Parallel()
	j := judgedRun(t, fixture(t, "rule-judge"), "recorded-window", func(_ bridge.SnapshotInput, _ time.Time, e bridge.Evaluation) bridge.Evaluation {
		if kind, _ := kindOf(e, 30); kind != bridge.NotJudged {
			return e
		}
		return rewritten(e, 30, func(v *bridge.PullRequestVerdict) {
			v.Kind, v.Holders, v.Unread = bridge.Held, []bridge.Holder{{Number: 20, Layer: 30}}, []string{"the state of #30"}
		})
	}).RuleJudgement
	if len(j.Breaks) != 0 {
		t.Errorf("breaks %q of a hold the facts do not settle", judgedBreaks(j))
	}
	for _, predicate := range []string{"holdersReady", "holdersHigher", "holdersConflict"} {
		if checkedCount(j, "R3", predicate) != 0 {
			t.Errorf("R3 %s was checked on a recorded window", predicate)
		}
	}
	if gapCount(j, "R3", "holdersHigher", gapBaseBranch) == 0 || gapCount(j, "R3", "holdersReady", gapState) == 0 {
		t.Errorf("the hold's rank and readiness are not named unjudged: %+v", j.Unjudged)
	}
}

// The replay prepares each snapshot with its repository's cap, a setting the rule's name gives or
// the window's configured caps where it gives none, and names each in the judgement and on each
// row; caps=none names none. A cap that is no owner/name:n entry is refused, and so is a
// repository the window does not record.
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
		{"recorded-window", "cybermonklabs/legion", 6},
		{"recorded-window", "theorem-labs/agent-infra", 10},
	} {
		w := fixture(t, "rule-judge")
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

// Not parallel: it lowers the package's bound on breaks, which every other test reads. A break past
// the bound fails the run, naming the bound, the repository and the moment, and drops none.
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
	if len(r.judged.breaks) != 1 {
		t.Fatalf("kept %d breaks; want exactly the bound", len(r.judged.breaks))
	}
}

// The record's blocked_by links give each issue's unfinished start prerequisites at a moment,
// followed from the snapshot's issues to each issue they block and on, with the facts of a blocked
// issue the snapshot does not hold; a finished blocker gives none, and a blocker whose status is
// not recorded leaves the links unread.
func TestRecordFactsFollowTheRecordedBlockedByLinks(t *testing.T) {
	t.Parallel()
	w := fixture(t, "rule-judge")
	w.Issues["ACME-9"] = &window.Issue{
		Key: "ACME-9", Project: "ACME",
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
	if want := map[string][]string{"ACME-3": {"ACME-1"}, "ACME-9": {"ACME-3"}}; !reflect.DeepEqual(facts.BlockedBy, want) || !facts.BlockedByRead || facts.ReadTimesRecorded {
		t.Errorf("facts at 11:00 = %+v; want blocked_by %v, read, and no read times", facts, want)
	}
	if want := map[string]bridge.IssueFacts{"ACME-9": {Project: "ACME", Rank: "a9", Priority: &zero}}; !reflect.DeepEqual(blocked, want) {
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
	if facts, _ := r.recordFacts(in, moment(t, "11:00:00")); facts.BlockedByRead {
		t.Errorf("a blocker of no recorded status left the links read: %+v", facts)
	}
}

// The moments between two steps are the replay's first moment, the record's merge boundaries and
// complete reads, and each moment R8's give-way begins, each once and none at the step itself.
func TestTheMomentsBetweenStepsAreRecordedTransitions(t *testing.T) {
	t.Parallel()
	w := fixture(t, "give-way")
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	begins := moment(t, "10:45:00").Add(time.Nanosecond)
	got, err := r.between(repository, moment(t, "11:05:00"))
	want := []time.Time{moment(t, "10:00:00"), moment(t, "10:10:00"), moment(t, "10:20:00"), moment(t, "10:30:00"), begins, moment(t, "11:00:00")}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("moments before the first step = %v, %v; want %v", got, err, want)
	}
	r.judged.last[repository] = moment(t, "10:30:00")
	if got, err := r.between(repository, moment(t, "11:00:00")); err != nil || !slices.Equal(got, []time.Time{begins}) {
		t.Errorf("moments in (10:30, 11:00) = %v, %v; want the give-way's start alone", got, err)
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
		in, missing := r.snapshot(q, pulls, nil, at)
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
// bound, or of a record without read times, judges none.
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
}
