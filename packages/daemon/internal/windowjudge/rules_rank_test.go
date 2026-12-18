package windowjudge

import (
	"maps"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// rankPair is #1 of issue one and #2 of issue two, both ready, beside issues, whose changes conflict
// both ways, with the conflict worker's answers.
func rankPair(one, two string, issues map[string]bridge.IssueFacts) (bridge.SnapshotInput, bridge.Answers) {
	in := ruleRepo(readyPull(1, one), readyPull(2, two))
	maps.Copy(in.Issues, issues)
	return in, pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
}

// holdInput is rankPair with an evaluation in which #held is held by #by and the other is free, the
// verdict of an evaluator that ranks #by above #held, judged on an evaluator of the one rank.
func holdInput(one, two string, issues map[string]bridge.IssueFacts, held, by int) RuleInput {
	in, answers := rankPair(one, two, issues)
	verdicts := map[int]bridge.PullRequestVerdict{1: verdict(1, bridge.Free), 2: verdict(2, bridge.Free)}
	verdicts[held] = verdict(held, bridge.Held, by)
	return ruleInput(in, verdictsOf(verdicts[1], verdicts[2]), answers)
}

// realInput judges rankPair with the canonical evaluator on the same raw issue records.
func realInput(t *testing.T, one, two string, issues map[string]bridge.IssueFacts) RuleInput {
	t.Helper()
	in, answers := rankPair(one, two, issues)
	return ruleInput(in, judgedBy(t, in, 0, answers), answers)
}

func TestRankCompareFollowsTheSpecAndEachOldFeature(t *testing.T) {
	t.Parallel()
	issue := func(key, project, board string, priority *int) ownRank {
		return ownRank{hasIssue: true, issue: key, project: project, priority: priority, board: board}
	}
	none := ownRank{}
	priorityFirst := ranker{base: RankBase{CrossProject: true, TieBreak: true, BlockedBy: true}}
	projectsTie := ranker{base: RankBase{BoardFirst: true, TieBreak: true, BlockedBy: true}}
	boardTie := ranker{base: RankBase{CrossProject: true, BoardFirst: true, BlockedBy: true}}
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
		{"priority first", priorityFirst, issue("A-1", "A", "a", new(3)), issue("A-2", "A", "b", new(0)), orderBelow},
		{"priority first, no priority last", priorityFirst, issue("A-1", "A", "a", nil), issue("A-2", "A", "b", new(3)), orderBelow},
		{"projects tie", projectsTie, issue("A-1", "A", "a", new(1)), issue("B-1", "B", "b", new(1)), orderEqual},
		{"projects tie, one project by board", projectsTie, issue("A-1", "A", "a", new(1)), issue("A-2", "A", "b", new(1)), orderAbove},
		{"board place ties", boardTie, issue("A-1", "A", "m", nil), issue("A-2", "A", "m", nil), orderEqual},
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
		"X-1": rawIssue("X", "a", new(1), ruleNow),
		"Y-1": rawIssue("Y", "b", new(1), ruleNow),
	}
	// The one rank's verdict: #1, at board rank a, holds #2.
	wantBreaks(t, CheckRules(holdInput("X-1", "Y-1", issues, 2, 1)))
	wantBreaks(t, CheckRules(holdInput("X-1", "Y-1", issues, 1, 2)), "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2", "R3 lowerWaits #2 #1")
	// The canonical bridge now uses that same raw board order.
	canonical := realInput(t, "X-1", "Y-1", issues)
	wantVerdict(t, canonical.Evaluation, 1, bridge.Free)
	wantVerdict(t, canonical.Evaluation, 2, bridge.Held, 1)
	wantBreaks(t, CheckRules(canonical))
	old := holdInput("X-1", "Y-1", issues, 2, 1)
	old.Evaluation = verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.Free))
	old.Base = RankBase{}
	r := CheckRules(old)
	wantBreaks(t, r)
	wantKnown(t, r, CauseCrossProject, "R3 lowerWaits #2 #1")
}

func TestRankReadsNoPriority(t *testing.T) {
	t.Parallel()
	// #1 of X-1 at board rank a and P3 ranks above #2 of X-2 at board rank b and P0.
	issues := map[string]bridge.IssueFacts{
		"X-1": rawIssue("X", "a", new(3), ruleNow),
		"X-2": rawIssue("X", "b", new(0), ruleNow),
	}
	wantBreaks(t, CheckRules(holdInput("X-1", "X-2", issues, 2, 1)))
	canonical := realInput(t, "X-1", "X-2", issues)
	wantVerdict(t, canonical.Evaluation, 1, bridge.Free)
	wantVerdict(t, canonical.Evaluation, 2, bridge.Held, 1)
	wantBreaks(t, CheckRules(canonical))
	old := holdInput("X-1", "X-2", issues, 1, 2)
	old.Base = RankBase{}
	r := CheckRules(old)
	wantBreaks(t, r)
	wantKnown(t, r, CausePriorityFirst, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2", "R3 lowerWaits #2 #1")
}

func TestRankPutsAPullRequestWithNoIssueLowest(t *testing.T) {
	t.Parallel()
	canonical := realInput(t, "ACME-4", "", nil)
	wantVerdict(t, canonical.Evaluation, 1, bridge.Free)
	wantVerdict(t, canonical.Evaluation, 2, bridge.Held, 1)
	wantBreaks(t, CheckRules(canonical))
	wantBreaks(t, CheckRules(holdInput("ACME-4", "", nil, 1, 2)), "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2", "R3 lowerWaits #2 #1")
}

func TestRankRaisesAnUnfinishedPrerequisiteToWhatItBlocks(t *testing.T) {
	t.Parallel()
	// #1 of ACME-3 (board c) holds #2 of ACME-2 (board b) only when an unfinished
	// dependent at board a lends it rank. The canonical bridge receives the same raw links.
	unraised := []string{"R3 holdersHigher #2 #1", "R6 highestNeverHeld #2 #1", "R3 lowerWaits #1 #2"}
	for _, row := range []struct {
		name      string
		blockedBy map[string][]string
		want      []string
	}{
		{"ACME-3 blocks ACME-1", map[string][]string{"ACME-1": {"ACME-3"}}, nil},
		{"ACME-3 blocks ACME-4, which blocks ACME-1", map[string][]string{"ACME-1": {"ACME-4"}, "ACME-4": {"ACME-3"}}, nil},
		{"a finished prerequisite is in no link", map[string][]string{}, unraised},
		{"ACME-3 blocks only an issue below #2's", map[string][]string{"ACME-4": {"ACME-3"}}, unraised},
	} {
		input := holdInput("ACME-3", "ACME-2", nil, 2, 1)
		recordLinks(&input, row.blockedBy)
		r := CheckRules(input)
		t.Run(row.name, func(t *testing.T) { wantBreaks(t, r, row.want...) })
	}
}

func TestRankRaiseNeedsTheRecordsLinksAndTheBlockedIssue(t *testing.T) {
	t.Parallel()
	unread := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	unread.Record = RecordFacts{BlockedBy: map[string][]string{"ACME-1": {"ACME-3"}}, ReadTimesRecorded: true}
	r := CheckRules(unread)
	wantBreaks(t, r, "R8 noSuccessOnUnread #1 #0", "R8 noSuccessOnUnread #2 #0")
	wantGap(t, r, "R3", "holdersHigher", gapBlockedBy)
	wantGap(t, r, "R6", "highestNeverHeld", gapBlockedBy)
	wantGap(t, r, "R3", "lowerWaits", gapBlockedBy)

	missing := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	recordLinks(&missing, map[string][]string{"ACME-9": {"ACME-3"}})
	r = CheckRules(missing)
	wantBreaks(t, r, "R8 noSuccessOnUnread #1 #0")
	wantGap(t, r, "R3", "holdersHigher", gapBlockedIssue)
}

func TestRankRaiseIsUnjudgedOnlyWhereItsWalkReachesAnUnreadBlocker(t *testing.T) {
	t.Parallel()
	// #1 of ACME-3 (board c) holds #2 of ACME-2 (board b). ACME-3, unfinished, blocks ACME-1 (board
	// a), so the raise puts #1 above #2 and the hold is R3's own. ACME-4's status as a blocker is not
	// recorded, but #1's raise does not pass it, so the raise stays judged.
	unrelated := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	recordLinks(&unrelated, map[string][]string{"ACME-1": {"ACME-3"}})
	unrelated.Record.UnreadBlockers = map[string]bool{"ACME-4": true}
	r := CheckRules(unrelated)
	wantBreaks(t, r)
	if r.Checked["R3 holdersHigher"] != 1 || r.Unjudged[Unjudged{Rule: "R3", Predicate: "holdersHigher", Reason: gapBlockedBy}] != 0 {
		t.Errorf("an unrelated unread blocker: checked %v, unjudged %v; want #1's raised hold checked", r.Checked, r.Unjudged)
	}
	// ACME-3, unfinished, blocks ACME-4 (board d), which blocks further with no recorded status:
	// whether its raise passes on to #1 through ACME-4 is not read.
	downstream := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	recordLinks(&downstream, map[string][]string{"ACME-4": {"ACME-3"}})
	downstream.Record.UnreadBlockers = map[string]bool{"ACME-4": true}
	r = CheckRules(downstream)
	wantBreaks(t, r, "R8 noSuccessOnUnread #1 #0")
	wantGap(t, r, "R3", "holdersHigher", gapBlockedBy)
	// ACME-3 is itself a blocker of no recorded status.
	own := holdInput("ACME-3", "ACME-2", nil, 2, 1)
	own.Record.UnreadBlockers = map[string]bool{"ACME-3": true}
	r = CheckRules(own)
	wantBreaks(t, r, "R8 noSuccessOnUnread #1 #0")
	wantGap(t, r, "R3", "holdersHigher", gapBlockedBy)
}

func TestRankRaiseMissingFromTheBaseIsAKnownFailure(t *testing.T) {
	t.Parallel()
	// Capture an unraised verdict before supplying the raw links, as an old evaluator would.
	// The canonical base rejects it; the explicit old-base control classifies the missing raise.
	canonical := realInput(t, "ACME-3", "ACME-2", nil)
	recordLinks(&canonical, map[string][]string{"ACME-1": {"ACME-3"}})
	wantVerdict(t, canonical.Evaluation, 1, bridge.Held, 2)
	wantVerdict(t, canonical.Evaluation, 2, bridge.Free)
	breaks := []string{"R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2", "R3 lowerWaits #2 #1"}
	wantBreaks(t, CheckRules(canonical), breaks...)
	canonical.Base = RankBase{CrossProject: true, BoardFirst: true, TieBreak: true}
	r := CheckRules(canonical)
	wantBreaks(t, r)
	wantKnown(t, r, CauseBlockedBy, breaks...)
}

func TestRankTieAtOneBoardPlaceIsUnjudgedUnlessOneIssue(t *testing.T) {
	t.Parallel()
	issues := map[string]bridge.IssueFacts{"ACME-9": rawIssue("ACME", "a", new(1), time.Time{})}
	r := CheckRules(holdInput("ACME-1", "ACME-9", issues, 2, 1))
	wantBreaks(t, r, "R8 noSuccessOnUnread #2 #0")
	wantGap(t, r, "R3", "holdersHigher", gapCreation)
	wantGap(t, r, "R6", "highestNeverHeld", gapCreation)
	// Without ACME-9's creation fact the canonical bridge leaves the rank unread.
	canonical := realInput(t, "ACME-1", "ACME-9", issues)
	wantVerdict(t, canonical.Evaluation, 1, bridge.NotJudged)
	wantVerdict(t, canonical.Evaluation, 2, bridge.NotJudged)
	r = CheckRules(canonical)
	wantBreaks(t, r)
	wantGap(t, r, "R3", "lowerWaits", gapCreation)

	// Two pull requests of one issue rank equal: neither holds the other.
	wantBreaks(t, CheckRules(holdInput("ACME-1", "ACME-1", nil, 2, 1)), "R3 holdersHigher #2 #1", "R6 highestNeverHeld #2 #1")
	same := realInput(t, "ACME-1", "ACME-1", nil)
	wantVerdict(t, same.Evaluation, 1, bridge.Free)
	wantVerdict(t, same.Evaluation, 2, bridge.Free)
	wantBreaks(t, CheckRules(same))
}

func TestRankOfAnUnreadLinkIsUnjudged(t *testing.T) {
	t.Parallel()
	in, answers := rankPair("ACME-1", "ACME-2", nil)
	in.PullRequests[1].LinkReadOwed = true
	e := judgedBy(t, in, 0, answers)
	// Neither can be ranked against the other while #2's issue link owes a read.
	wantVerdict(t, e, 1, bridge.NotJudged)
	wantVerdict(t, e, 2, bridge.NotJudged)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "lowerWaits", gapLink)
	if r.Checked["R8 noSuccessOnUnread"] != 1 {
		t.Errorf("noSuccessOnUnread checked %d times, want once", r.Checked["R8 noSuccessOnUnread"])
	}
}

func TestRankOfAPossibleStackLayerIsBoundedByTheOpenPullRequests(t *testing.T) {
	t.Parallel()
	// #2's base branch is not read, so no pull request is known to land alone (aloneOf): any of them
	// may be a layer of a stack, which inherits the rank of its ready upper layers (R7). Every upper
	// layer is an open pull request of the snapshot, so where no rank an open pull request counts at
	// by its issue is above n's own rank, q does not rank above n; otherwise it stays open, never yes.
	read := RecordFacts{BlockedByRead: true}
	cross := map[string]bridge.IssueFacts{"X-1": rawIssue("X", "z", new(0), ruleNow)}
	tied := map[string]bridge.IssueFacts{"ACME-9": rawIssue("ACME", "a", new(1), time.Time{})}
	for _, row := range []struct {
		name   string
		issues map[string]bridge.IssueFacts
		record RecordFacts
		of     []string // the issue of #1, #2 and so on
		r      ranker
		q, n   int
		want   tri
		gap    string
	}{
		{"no open pull request ranks above #1", nil, read, []string{"ACME-1", "ACME-2", "ACME-3"}, oneRank, 2, 1, no, ""},
		{"#1 and #2 are of one issue, and none ranks above it", nil, read, []string{"ACME-1", "ACME-1", "ACME-3"}, oneRank, 2, 1, no, ""},
		{"#1 ranks above #2, and #3 may inherit its rank", nil, read, []string{"ACME-1", "ACME-2", "ACME-3"}, oneRank, 3, 2, maybe, gapBaseBranch},
		{"#1 ranks above #2, which may inherit a rank above #1's", nil, read, []string{"ACME-1", "ACME-2"}, oneRank, 1, 2, maybe, gapBaseBranch},
		{"#3's issue and #1's stand at one board place", tied, read, []string{"ACME-1", "ACME-2", "ACME-9"}, oneRank, 2, 1, maybe, gapCreation},
		{"the record's blocked_by links are not read", nil, RecordFacts{}, []string{"ACME-1", "ACME-2", "ACME-3"}, oneRank, 2, 1, maybe, gapBlockedBy},
		{"an issue #3's issue blocks is not in the snapshot", nil, RecordFacts{BlockedByRead: true, BlockedBy: map[string][]string{"ACME-9": {"ACME-3"}}},
			[]string{"ACME-1", "ACME-2", "ACME-3"}, oneRank, 2, 1, maybe, gapBlockedIssue},
		{"the old rank reads no blocked_by link", nil, RecordFacts{BlockedBy: map[string][]string{"ACME-9": {"ACME-3"}}},
			[]string{"ACME-1", "ACME-2", "ACME-3"}, ranker{}, 2, 1, no, ""},
		{"#3, of P0, ranks above #1 under the old rank, priority first", cross, read, []string{"ACME-1", "ACME-2", "X-1"}, ranker{}, 2, 1, maybe, gapBaseBranch},
		{"#3, at board rank z, ranks below #1 under the spec's rank", cross, read, []string{"ACME-1", "ACME-2", "X-1"}, oneRank, 2, 1, no, ""},
	} {
		var pulls []bridge.SnapshotPullRequest
		for k, issue := range row.of {
			pulls = append(pulls, readyPull(k+1, issue))
		}
		pulls[1].BaseRef = ""
		in := ruleRepo(pulls...)
		maps.Copy(in.Issues, row.issues)
		input := ruleInput(in, bridge.Evaluation{}, nil)
		input.Record = row.record
		recordLinks(&input, row.record.BlockedBy)
		if got, gap := newScene(input).rankedAbove(row.r, row.q, row.n); got != row.want || gap != row.gap {
			t.Errorf("%s: #%d above #%d = %v %q, want %v %q", row.name, row.q, row.n, got, gap, row.want, row.gap)
		}
	}
}

func TestRankJudgeUsesRawCreationFinishedDependentsAndCycles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*RuleInput)
		above  tri
		gap    string
	}{
		{"unfinished dependent lends", func(*RuleInput) {}, yes, ""},
		{"finished dependent stops lending", func(in *RuleInput) {
			issue := in.Snapshot.Issues["ACME-1"]
			issue.Status = "done"
			in.Snapshot.Issues["ACME-1"] = issue
		}, no, ""},
		{"finished prerequisite takes no rank", func(in *RuleInput) {
			issue := in.Snapshot.Issues["ACME-3"]
			issue.Status = "done"
			in.Snapshot.Issues["ACME-3"] = issue
		}, no, ""},
		{"stored cycle is unread", func(in *RuleInput) {
			recordLinks(in, map[string][]string{"ACME-3": {"ACME-1"}})
		}, maybe, gapRankCycle},
		{"unrecorded status is unknown", func(in *RuleInput) {
			issue := in.Snapshot.Issues["ACME-1"]
			issue.Status = ""
			in.Snapshot.Issues["ACME-1"] = issue
		}, maybe, gapBlockedBy},
		{"unrecorded creation is not replaced", func(in *RuleInput) {
			issue := in.Snapshot.Issues["ACME-1"]
			issue.CreatedAt = time.Time{}
			in.Snapshot.Issues["ACME-1"] = issue
		}, maybe, gapCreation},
		{"nil links remain unknown", func(in *RuleInput) {
			issue := in.Snapshot.Issues["ACME-4"]
			issue.BlockedBy = nil
			in.Snapshot.Issues["ACME-4"] = issue
		}, maybe, gapBlockedBy},
	} {
		t.Run(row.name, func(t *testing.T) {
			in, answers := rankPair("ACME-3", "ACME-2", nil)
			input := ruleInput(in, bridge.Evaluation{}, answers)
			recordLinks(&input, map[string][]string{"ACME-1": {"ACME-3"}})
			row.change(&input)
			input.Evaluation = judgedBy(t, input.Snapshot, 0, answers)
			if above, gap := newScene(input).rankedAbove(oneRank, 1, 2); above != row.above || gap != row.gap {
				t.Fatalf("raw expected rank=%v %q; want %v %q", above, gap, row.above, row.gap)
			}
			wantBreaks(t, CheckRules(input))
		})
	}
	early := ownRank{hasIssue: true, issue: "Z-9", board: "m", created: ruleNow.Add(-time.Hour)}
	late := ownRank{hasIssue: true, issue: "A-1", board: "m", created: ruleNow}
	if oneRank.compare(early, late) != orderAbove || oneRank.compare(late, early) != orderBelow {
		t.Fatal("recorded creation did not decide before key")
	}
	late.created = early.created
	if oneRank.compare(early, late) != orderBelow || oneRank.compare(late, early) != orderAbove {
		t.Fatal("equal recorded creation did not use key")
	}
}
