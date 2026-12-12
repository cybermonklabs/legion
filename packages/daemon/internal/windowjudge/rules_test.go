package windowjudge

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// ruleNow is the moment each rule test reads and judges its snapshot at.
var ruleNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// oneRankBase is an evaluator with every feature of the one rank: every rank difference is a break.
var oneRankBase = RankBase{CrossProject: true, BoardFirst: true, TieBreak: true, BlockedBy: true}

// ruleRepo is acme/rules, read completely at ruleNow with its merge queue, which holds each queued
// pull request of pulls in their order: its rules require ci and the approval check "approval" by App
// 7, so it is in check mode, and ACME-1 to ACME-4 are at board ranks a to d and one priority, so the
// old rank and the one rank order them alike.
func ruleRepo(pulls ...bridge.SnapshotPullRequest) bridge.SnapshotInput {
	at := ruleNow
	in := bridge.SnapshotInput{
		Repo: "acme/rules", ReadAt: &at, QueueReadAt: &at, DefaultBranch: "main", BaseSHA: "base0",
		RequiredChecks: []string{"ci", "approval", windowCheck}, ApprovalCheck: bridge.ApprovalCheck{Name: "approval", AppID: 7},
		PullRequests: pulls, Issues: map[string]bridge.IssueFacts{},
	}
	for k, board := range []string{"a", "b", "c", "d"} {
		in.Issues[fmt.Sprintf("ACME-%d", k+1)] = bridge.IssueFacts{
			Project: "ACME", Rank: board, Priority: new(1), CreatedAt: ruleNow.Add(-24 * time.Hour),
			Status: "in_progress", BlockedBy: []string{}, Private: new(false),
		}
	}
	for _, p := range pulls {
		if p.Queued {
			in.Queue = append(in.Queue, bridge.QueueEntry{Number: p.Number, Head: p.QueueHead, Position: len(in.Queue) + 1})
		}
	}
	return in
}

// readyPull is #n of issue ("" for a read that decided it has none) at head head<n> on branch
// branch<n>, based on main in no stack, its state read at its head, and ready in check mode: the
// approval check passed at its head by App 7, and ci passed there.
func readyPull(n int, issue string) bridge.SnapshotPullRequest {
	head := fmt.Sprintf("head%d", n)
	at := ruleNow
	return bridge.SnapshotPullRequest{
		PullRequest: bridge.PullRequest{
			Number: n, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("branch%d", n), BaseRef: "main", StackKnown: true,
			ApprovalCheck: &bridge.ApprovalCheckRun{Head: head, AppID: 7, ID: int64(n), Conclusion: "success", CompletedAt: ruleNow.Add(-time.Hour)},
			ChecksHead:    head,
			PassedChecks:  []string{"ci"},
		},
		IssueKey: issue, CheckedAt: &at,
	}
}

// queuedPull is readyPull in the merge queue, as a read of the queue found it at its head.
func queuedPull(n int, issue string) bridge.SnapshotPullRequest {
	p := readyPull(n, issue)
	p.Queued, p.QueueHead = true, p.Head
	return p
}

// moveHead puts p at head, its state, its checks and its approval check read there.
func moveHead(p *bridge.SnapshotPullRequest, head string) {
	p.Head, p.FactsHead, p.ChecksHead = head, head, head
	p.ApprovalCheck.Head = head
}

// judgedBy is the canonical evaluator's evaluation of in, prepared with queueCap and judged with
// answers at ruleNow.
func judgedBy(t *testing.T, in bridge.SnapshotInput, queueCap uint, answers bridge.Answers) bridge.Evaluation {
	t.Helper()
	prepared, err := bridge.Prepare(in, queueCap, ruleNow)
	if err != nil {
		t.Fatalf("Prepare refused the snapshot: %v", err)
	}
	return prepared.ProveCarry(bridge.CarryLookups{}).Judge(answers)
}

// pairAnswers is the conflict worker's answer verdict at base to each pair, a change's head landed
// with nothing below it and the head it protects.
func pairAnswers(base string, verdict bridge.Verdict, pairs ...[2]string) bridge.Answers {
	answers := bridge.Answers{}
	for _, pair := range pairs {
		q := bridge.Question{Head: pair[0], Protected: pair[1]}
		answers[bridge.ConflictKeyOf(base, q)] = bridge.Answer{Question: q, Verdict: verdict, Files: []string{"shared.go"}}
	}
	return answers
}

// ruleInput is the moment of in and e at ruleNow, judged with answers, on an evaluator of the one
// rank, with the record's blocked_by links read (none) and its complete-read times recorded.
func ruleInput(in bridge.SnapshotInput, e bridge.Evaluation, answers bridge.Answers) RuleInput {
	return RuleInput{
		Snapshot: in, Evaluation: e, Answers: answers, Now: ruleNow,
		Record: RecordFacts{BlockedByRead: true, ReadTimesRecorded: true}, Base: oneRankBase,
	}
}

// rawIssue supplies explicit known synthetic source facts. A zero creation deliberately leaves
// the tie-break unknown; it is never replaced with a time derived from the issue key.
func rawIssue(project, board string, priority *int, created time.Time) bridge.IssueFacts {
	return bridge.IssueFacts{Project: project, Rank: board, Priority: priority, CreatedAt: created,
		Status: "in_progress", BlockedBy: []string{}, Private: new(false)}
}

// recordLinks supplies the same raw links to the evaluator and the independent judge.
func recordLinks(in *RuleInput, links map[string][]string) {
	in.Snapshot.Issues = maps.Clone(in.Snapshot.Issues)
	in.Record.BlockedBy = links
	for key, prerequisites := range links {
		facts, held := in.Snapshot.Issues[key]
		if !held {
			facts.Unread = "the dependent issue was not recorded"
			facts.Status, facts.BlockedBy = "in_progress", []string{}
		}
		facts.BlockedBy = slices.Clone(prerequisites)
		if facts.BlockedBy == nil {
			facts.BlockedBy = []string{}
		}
		in.Snapshot.Issues[key] = facts
	}
}

// verdict is #n's verdict of kind, held by holders, each through #n's own change.
func verdict(n int, kind bridge.VerdictKind, holders ...int) bridge.PullRequestVerdict {
	v := bridge.PullRequestVerdict{Number: n, Kind: kind}
	for _, q := range holders {
		v.Holders = append(v.Holders, bridge.Holder{Number: q, Layer: n})
	}
	return v
}

// verdictsOf is an evaluation with one head for each of verdicts, head<n> of its pull request #n.
func verdictsOf(verdicts ...bridge.PullRequestVerdict) bridge.Evaluation {
	var e bridge.Evaluation
	for _, v := range verdicts {
		e.Heads = append(e.Heads, bridge.HeadVerdict{Head: fmt.Sprintf("head%d", v.Number), PullRequests: []bridge.PullRequestVerdict{v}})
	}
	return e
}

// withVerdict is a copy of e in which #n's verdict is kind, held by holders, each through #n's own
// change: the fault a test plants in a real evaluation.
func withVerdict(e bridge.Evaluation, n int, kind bridge.VerdictKind, holders ...int) bridge.Evaluation {
	out := bridge.Evaluation{Heads: make([]bridge.HeadVerdict, len(e.Heads)), Admissions: slices.Clone(e.Admissions)}
	for i, h := range e.Heads {
		h.PullRequests = slices.Clone(h.PullRequests)
		for k := range h.PullRequests {
			if h.PullRequests[k].Number == n {
				h.PullRequests[k] = verdict(n, kind, holders...)
			}
		}
		out.Heads[i] = h
	}
	return out
}

// wantVerdict fails the test where e's verdict of #n is not kind, held by holders: the scenario the
// test plants its faults in does not hold.
func wantVerdict(t *testing.T, e bridge.Evaluation, n int, kind bridge.VerdictKind, holders ...int) {
	t.Helper()
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Number != n || v.Kind == bridge.MergeGroup {
				continue
			}
			if got := holderNumbers(v); v.Kind != kind || !slices.Equal(got, holders) {
				t.Fatalf("the evaluator's verdict of #%d is %s held by %v, want %s held by %v", n, bridge.Name(v.Kind), got, bridge.Name(kind), holders)
			}
			return
		}
	}
	t.Fatalf("the evaluation gives #%d no verdict", n)
}

// breakKeys is each of breaks as "<rule> <predicate> #<pull> #<holder>", sorted.
func breakKeys(breaks []RuleBreak) []string {
	keys := make([]string, 0, len(breaks))
	for _, b := range breaks {
		keys = append(keys, fmt.Sprintf("%s %s #%d #%d", b.Rule, b.Predicate, b.Pull, b.Holder))
	}
	slices.Sort(keys)
	return keys
}

// wantBreaks fails the test where r's breaks are not want.
func wantBreaks(t *testing.T, r RuleReport, want ...string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got := breakKeys(r.Breaks); !slices.Equal(got, want) {
		t.Errorf("breaks %q, want %q; lines:", got, want)
		for _, b := range r.Breaks {
			t.Logf("  %s %s: %s", b.Rule, b.Predicate, b.Line)
		}
	}
}

// wantKnown fails the test where r's known failures are not want, all of cause.
func wantKnown(t *testing.T, r RuleReport, cause Cause, want ...string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	for c, breaks := range r.Known {
		if c != cause && len(breaks) > 0 {
			t.Errorf("known failures of %s %q, want none of it", c, breakKeys(breaks))
		}
	}
	if got := breakKeys(r.Known[cause]); !slices.Equal(got, want) {
		t.Errorf("known failures of %s %q, want %q", cause, got, want)
	}
}

// wantGap fails the test where r counts no gap of predicate of rule for reason.
func wantGap(t *testing.T, r RuleReport, rule, predicate, reason string) {
	t.Helper()
	if r.Unjudged[Unjudged{Rule: rule, Predicate: predicate, Reason: reason}] == 0 {
		t.Errorf("no gap of %s %s for %q among %v", rule, predicate, reason, r.Unjudged)
	}
}

// rivals is #1 of ACME-1 and #2 of ACME-2, both ready, whose changes conflict both ways, with the
// canonical evaluation: the window holds #2 for #1, which ranks above it by board rank under the one
// rank and the old rank alike, and frees #1.
func rivals(t *testing.T) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	in := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Free)
	wantVerdict(t, e, 2, bridge.Held, 1)
	return in, e, answers
}

func TestRealEvaluationOfRivalsBreaksNoRule(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if len(r.Known) > 0 {
		t.Errorf("known failures %v on an evaluator of the one rank", r.Known)
	}
	for _, key := range []string{"R3 holdersReady", "R3 holdersHigher", "R3 holdersConflict", "R3 lowerWaits", "R7 stackNeverHoldsItself", "R6 highestNeverHeld", "R8 giveWayOnlyPastReadGap"} {
		if r.Checked[key] == 0 {
			t.Errorf("%s was not evaluated: checked %v", key, r.Checked)
		}
	}
	if len(r.Unjudged) != 2 {
		t.Errorf("gaps %v, want only R5's and R9's facts the record does not hold", r.Unjudged)
	}
}

func TestUnrecordedFactsOfR5AndR9AreGapsAtEveryMomentNeverChecks(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	for name, input := range map[string]RuleInput{"empty": {}, "rivals": ruleInput(in, e, answers)} {
		r := CheckRules(input)
		for _, gap := range []Unjudged{
			{Rule: "R5", Predicate: "recomputedOnEachEvent", Reason: gapEvents},
			{Rule: "R9", Predicate: "noLabelTitleOrBranchPasses", Reason: gapSignals},
		} {
			if r.Unjudged[gap] != 1 {
				t.Errorf("%s: gap %v counted %d times, want once", name, gap, r.Unjudged[gap])
			}
		}
		for key := range r.Checked {
			if key == "R5 recomputedOnEachEvent" || key == "R9 noLabelTitleOrBranchPasses" {
				t.Errorf("%s: %s counted as checked", name, key)
			}
		}
	}
	if r := CheckRules(RuleInput{}); len(r.Checked) > 0 || len(r.Breaks) > 0 {
		t.Errorf("an empty moment checked %v and broke %v", r.Checked, r.Breaks)
	}
}

func TestGaveWayNamesEachVerdictThatGivesWay(t *testing.T) {
	t.Parallel()
	e := verdictsOf(verdict(1, bridge.GivesWay), verdict(2, bridge.Held, 1))
	e.Heads = append(e.Heads, bridge.HeadVerdict{Head: "group", PullRequests: []bridge.PullRequestVerdict{{Kind: bridge.MergeGroup}}})
	got := GaveWay(RuleInput{Evaluation: e})
	if want := map[int]bool{1: true, 2: false}; !maps.Equal(got, want) {
		t.Errorf("GaveWay %v, want %v", got, want)
	}
}

func TestRankBaseLacksItsMissingFeaturesInCauseOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		base RankBase
		want []Cause
	}{
		{RankBase{}, []Cause{CauseCrossProject, CausePriorityFirst, CauseBoardTie, CauseBlockedBy}},
		{RankBase{CrossProject: true, TieBreak: true}, []Cause{CausePriorityFirst, CauseBlockedBy}},
		{RankBase{BoardFirst: true, BlockedBy: true}, []Cause{CauseCrossProject, CauseBoardTie}},
		{oneRankBase, nil},
	} {
		if got := row.base.Lacks(); !slices.Equal(got, row.want) {
			t.Errorf("%+v lacks %v, want %v", row.base, got, row.want)
		}
		if got, want := row.base.OneRank(), len(row.want) == 0; got != want {
			t.Errorf("%+v OneRank %t, want %t", row.base, got, want)
		}
	}
}

// capOrder plants an old rank's cap verdict: #1 is freed and #2 waits.
// Both are ready and their changes are clean; the independent judge checks the
// explicit verdict against base. It is not the canonical evaluator's answer.
func capOrder(t *testing.T, freed, waiting string, issues map[string]bridge.IssueFacts, base RankBase) RuleInput {
	t.Helper()
	in := ruleRepo(readyPull(1, freed), readyPull(2, waiting))
	maps.Copy(in.Issues, issues)
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
	e := verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.WaitsForCap))
	wantVerdict(t, e, 1, bridge.Free)
	wantVerdict(t, e, 2, bridge.WaitsForCap)
	input := ruleInput(in, e, answers)
	input.QueueCap, input.Base = 1, base
	return input
}

func TestKnownCauseIsTheFirstFeatureWhoseReturnBreaksTheVerdict(t *testing.T) {
	t.Parallel()
	const site = "R26 capByRank #1 #2"
	// #2 of X-1 at board rank a and P2 waits while #1 of Y-1 at board rank b and P1 took the place,
	// as the old rank orders them, by priority. The one rank puts #2 first. Returning the one board
	// order across projects to the old rank still leaves priority first, so it is the return of
	// board-first rank that puts #2 first: the cause is priority first, not the projects' tie, since
	// the two issues are of two priorities (rankCause).
	twoPriorities := map[string]bridge.IssueFacts{
		"X-1": rawIssue("X", "a", new(2), ruleNow),
		"Y-1": rawIssue("Y", "b", new(1), ruleNow),
	}
	r := CheckRules(capOrder(t, "Y-1", "X-1", twoPriorities, RankBase{}))
	wantBreaks(t, r)
	wantKnown(t, r, CausePriorityFirst, site)
	if r.Checked["R26 capByRank"] != 1 {
		t.Errorf("capByRank checked %d times, want once: a known failure is evaluated, never an agreement", r.Checked["R26 capByRank"])
	}
	r = CheckRules(capOrder(t, "Y-1", "X-1", twoPriorities, RankBase{CrossProject: true}))
	wantBreaks(t, r)
	wantKnown(t, r, CausePriorityFirst, site)
	r = CheckRules(capOrder(t, "Y-1", "X-1", twoPriorities, oneRankBase))
	wantBreaks(t, r, site)
	wantKnown(t, r, CausePriorityFirst)

	// At one priority the old rank ties two projects' issues, and the lower number takes the place;
	// returning the one board order across projects puts #2 first.
	onePriority := map[string]bridge.IssueFacts{
		"X-1": rawIssue("X", "a", new(1), ruleNow),
		"Y-1": rawIssue("Y", "b", new(1), ruleNow),
	}
	r = CheckRules(capOrder(t, "Y-1", "X-1", onePriority, RankBase{}))
	wantBreaks(t, r)
	wantKnown(t, r, CauseCrossProject, site)
}

func TestKnownCauseWalksFromTheOldRankAcrossTwoMissingFeatures(t *testing.T) {
	t.Parallel()
	// #2 of P-2 (board a, P2) blocks P-3 (board z, P0); #1 of P-1 (board b, P1) took the place, as the
	// old rank orders them, by priority. The one rank puts #2 first by P-2's board rank. The base lacks
	// board-first rank and the blocked_by raise; returning board-first rank to its rank puts #2 first.
	issues := map[string]bridge.IssueFacts{
		"P-1": rawIssue("P", "b", new(1), ruleNow),
		"P-2": rawIssue("P", "a", new(2), ruleNow),
		"P-3": rawIssue("P", "z", new(0), ruleNow),
	}
	input := capOrder(t, "P-1", "P-2", issues, RankBase{CrossProject: true, TieBreak: true})
	recordLinks(&input, map[string][]string{"P-3": {"P-2"}})
	r := CheckRules(input)
	wantBreaks(t, r)
	wantKnown(t, r, CausePriorityFirst, "R26 capByRank #1 #2")
}

func TestViolationTheOldRankAlsoBreaksIsABreak(t *testing.T) {
	t.Parallel()
	// #1 took the place over #2 though #2 is ready and #1 is not, which no rank explains: the evaluator
	// gives ready heads places first.
	failing := readyPull(1, "ACME-2")
	failing.PassedChecks, failing.FailedChecks = nil, []string{"ci"}
	in := ruleRepo(failing, readyPull(2, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
	input := ruleInput(in, verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.WaitsForCap)), answers)
	input.QueueCap, input.Base = 1, RankBase{}
	r := CheckRules(input)
	wantBreaks(t, r, "R26 capByRank #1 #2")
	wantKnown(t, r, CauseCrossProject)
}

func TestViolationWhoseOldRankNeedsAnUnrecordedFactIsAGap(t *testing.T) {
	t.Parallel()
	// #2 of A-1 (board m) blocks A-9 (board a); #1 of A-2 (board m) took the place.
	// Both creation facts are absent, so even the spec's own raw rank is unread.
	// An invented success still breaks R8; the cap's ordering remains unjudged.
	issues := map[string]bridge.IssueFacts{
		"A-1": rawIssue("A", "m", nil, time.Time{}),
		"A-2": rawIssue("A", "m", nil, time.Time{}),
		"A-9": rawIssue("A", "a", nil, ruleNow),
	}
	input := capOrder(t, "A-2", "A-1", issues, RankBase{CrossProject: true, BoardFirst: true, TieBreak: true})
	recordLinks(&input, map[string][]string{"A-9": {"A-1"}})
	r := CheckRules(input)
	wantBreaks(t, r, "R8 noSuccessOnUnread #1 #0", "R8 noSuccessOnUnread #2 #0")
	wantKnown(t, r, CauseBlockedBy)
	wantGap(t, r, "R26", "capByRank", gapCreation)
}

func TestTwoPullRequestsOfOneIssueAreNotRankedUnderTheCap(t *testing.T) {
	t.Parallel()
	// #1 and #2 of ACME-1 rank equal, so the order the cap gives them places is the implementation's.
	r := CheckRules(capOrder(t, "ACME-1", "ACME-1", nil, oneRankBase))
	wantBreaks(t, r)
	for gap := range r.Unjudged {
		if gap.Predicate == "capByRank" {
			t.Errorf("gap %v: two pull requests of equal effective rank are not judged against each other", gap)
		}
	}
}
