package windowjudge

import (
	"maps"
	"testing"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// holdInput is #1 of issue one and #2 of issue two, both ready, beside issues, and an evaluation in
// which #held is held by #by and the other is free, judged on an evaluator of the one rank with no
// directional answers.
func holdInput(one, two string, issues map[string]bridge.IssueFacts, held, by int) RuleInput {
	in := ruleRepo(readyPull(1, one), readyPull(2, two))
	maps.Copy(in.Issues, issues)
	verdicts := map[int]bridge.PullRequestVerdict{1: verdict(1, bridge.Free), 2: verdict(2, bridge.Free)}
	verdicts[held] = verdict(held, bridge.Held, by)
	return ruleInput(in, verdictsOf(verdicts[1], verdicts[2]), nil)
}

func TestRankCompareFollowsTheSpecAndEachOldFeature(t *testing.T) {
	t.Parallel()
	issue := func(key, project, board string, priority *int) ownRank {
		return ownRank{hasIssue: true, issue: key, project: project, priority: priority, board: board}
	}
	none := ownRank{}
	for _, row := range []struct {
		name string
		r    ranker
		a, b ownRank
		want order
	}{
		{"two without an issue rank equal", oneRank, none, none, orderEqual},
		{"an issue ranks above none", oneRank, issue("A-1", "A", "z", nil), none, orderAbove},
		{"none ranks below an issue", oneRank, none, issue("A-1", "A", "a", new(0)), orderBelow},
		{"board rank decides, not priority", oneRank, issue("A-1", "A", "a", new(3)), issue("A-2", "A", "b", new(0)), orderAbove},
		{"board rank is one order across projects", oneRank, issue("B-1", "B", "b", new(1)), issue("A-1", "A", "a", new(1)), orderBelow},
		{"board ranks compare as bytes", oneRank, issue("A-1", "A", "B", nil), issue("A-2", "A", "a", nil), orderAbove},
		{"two issues at one board place need creation time", oneRank, issue("A-1", "A", "m", nil), issue("A-2", "A", "m", nil), orderOpen},
		{"one issue ranks equal with itself", oneRank, issue("A-1", "A", "m", nil), issue("A-1", "A", "m", nil), orderEqual},
		{"priority first", oneRank.without(CausePriorityFirst), issue("A-1", "A", "a", new(3)), issue("A-2", "A", "b", new(0)), orderBelow},
		{"priority first, no priority last", oneRank.without(CausePriorityFirst), issue("A-1", "A", "a", nil), issue("A-2", "A", "b", new(3)), orderBelow},
		{"projects tie", oneRank.without(CauseCrossProject), issue("A-1", "A", "a", new(1)), issue("B-1", "B", "b", new(1)), orderEqual},
		{"projects tie, one project by board", oneRank.without(CauseCrossProject), issue("A-1", "A", "a", new(1)), issue("A-2", "A", "b", new(1)), orderAbove},
		{"board place ties", oneRank.without(CauseBoardTie), issue("A-1", "A", "m", nil), issue("A-2", "A", "m", nil), orderEqual},
		{"the old rank", ranker{}, issue("A-1", "A", "a", new(1)), issue("B-1", "B", "b", new(1)), orderEqual},
	} {
		if got := row.r.compare(row.a, row.b); got != row.want {
			t.Errorf("%s: compare %v, want %v", row.name, got, row.want)
		}
	}
}

func TestRankIsOneBoardOrderAcrossProjects(t *testing.T) {
	t.Parallel()
	issues := map[string]bridge.IssueFacts{
		"X-1": {Project: "X", Rank: "a", Priority: new(1)},
		"Y-1": {Project: "Y", Rank: "b", Priority: new(1)},
	}
	wantBreaks(t, CheckRules(holdInput("X-1", "Y-1", issues, 2, 1)))
	wantBreaks(t, CheckRules(holdInput("X-1", "Y-1", issues, 1, 2)), "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestRankReadsNoPriority(t *testing.T) {
	t.Parallel()
	// #1 of X-1 at board rank a and P3 ranks above #2 of X-2 at board rank b and P0.
	issues := map[string]bridge.IssueFacts{
		"X-1": {Project: "X", Rank: "a", Priority: new(3)},
		"X-2": {Project: "X", Rank: "b", Priority: new(0)},
	}
	wantBreaks(t, CheckRules(holdInput("X-1", "X-2", issues, 2, 1)))
	held := holdInput("X-1", "X-2", issues, 1, 2)
	r := CheckRules(held)
	wantBreaks(t, r, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
	held.Base = RankBase{}
	r = CheckRules(held)
	wantBreaks(t, r)
	wantKnown(t, r, CausePriorityFirst, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestRankPutsAPullRequestWithNoIssueLowest(t *testing.T) {
	t.Parallel()
	wantBreaks(t, CheckRules(holdInput("ACME-4", "", nil, 2, 1)))
	wantBreaks(t, CheckRules(holdInput("ACME-4", "", nil, 1, 2)), "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestRankRaisesAnUnfinishedPrerequisiteToWhatItBlocks(t *testing.T) {
	t.Parallel()
	// #1 of ACME-3 (board c) holds #2 of ACME-2 (board b): only an unfinished prerequisite's raise to
	// ACME-1 (board a) puts #1 above #2.
	const (
		holderHigher = "R3 holdersHigher #2 #1"
		topHeld      = "R6 highestNeverHeld #2 #1"
	)
	for _, row := range []struct {
		name      string
		blockedBy map[string][]string
		want      []string
	}{
		{"ACME-3 blocks ACME-1", map[string][]string{"ACME-1": {"ACME-3"}}, nil},
		{"ACME-3 blocks ACME-4, which blocks ACME-1", map[string][]string{"ACME-1": {"ACME-4"}, "ACME-4": {"ACME-3"}}, nil},
		{"a finished prerequisite is in no link", map[string][]string{}, []string{holderHigher, topHeld}},
		{"ACME-3 blocks only an issue below #2's", map[string][]string{"ACME-4": {"ACME-3"}}, []string{holderHigher, topHeld}},
	} {
		input := holdInput("ACME-3", "ACME-2", nil, 2, 1)
		input.Record.BlockedBy = row.blockedBy
		r := CheckRules(input)
		t.Run(row.name, func(t *testing.T) { wantBreaks(t, r, row.want...) })
	}
}

func TestRankRaiseNeedsTheRecordsLinksAndTheBlockedIssue(t *testing.T) {
	t.Parallel()
	unread := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	unread.Record = RecordFacts{BlockedBy: map[string][]string{"ACME-1": {"ACME-3"}}, ReadTimesRecorded: true}
	r := CheckRules(unread)
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapBlockedBy)
	wantGap(t, r, "R6", "highestNeverHeld", gapBlockedBy)

	missing := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	missing.Record.BlockedBy = map[string][]string{"ACME-9": {"ACME-3"}}
	r = CheckRules(missing)
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapBlockedIssue)
}

func TestRankRaiseMissingFromTheBaseIsAKnownFailure(t *testing.T) {
	t.Parallel()
	// #2 of ACME-2 (board b) holds #1 of ACME-3 (board c), which blocks ACME-1 (board a): the one rank
	// puts #1 above #2, and a base without the blocked_by raise puts #2 above #1.
	input := holdInput("ACME-3", "ACME-2", nil, 1, 2)
	input.Record.BlockedBy = map[string][]string{"ACME-1": {"ACME-3"}}
	r := CheckRules(input)
	wantBreaks(t, r, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
	input.Base = RankBase{CrossProject: true, BoardFirst: true, TieBreak: true}
	r = CheckRules(input)
	wantBreaks(t, r)
	wantKnown(t, r, CauseBlockedBy, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestRankTieAtOneBoardPlaceIsUnjudgedUnlessOneIssue(t *testing.T) {
	t.Parallel()
	issues := map[string]bridge.IssueFacts{"ACME-9": {Project: "ACME", Rank: "a", Priority: new(1)}}
	r := CheckRules(holdInput("ACME-1", "ACME-9", issues, 2, 1))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapCreation)
	wantGap(t, r, "R6", "highestNeverHeld", gapCreation)

	r = CheckRules(holdInput("ACME-1", "ACME-1", nil, 2, 1))
	wantBreaks(t, r, "R3 holdersHigher #2 #1", "R6 highestNeverHeld #2 #1")
}

func TestRankOfAnUnreadLinkIsUnjudged(t *testing.T) {
	t.Parallel()
	input := holdInput("ACME-1", "ACME-2", nil, 2, 1)
	input.Snapshot.PullRequests[1].LinkReadOwed = true
	input.Evaluation.Heads[1].PullRequests[0].Unread = []string{"the Dispatch issue of #2"}
	r := CheckRules(input)
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapLink)
}
