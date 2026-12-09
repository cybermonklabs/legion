package windowjudge

import (
	"maps"
	"slices"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

func TestHoldersHigherCatchesAHoldByALowerRank(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	// #2, below #1, holds #1, the top ready pull request.
	r := CheckRules(ruleInput(in, withVerdict(e, 1, bridge.Held, 2), answers))
	wantBreaks(t, r, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestHoldersConflictReadsTheDirectionalAnswer(t *testing.T) {
	t.Parallel()
	in, e, _ := rivals(t)
	// #1's change conflicts with #2's head, but #2's change, which the window holds, is clean against
	// #1's head: the answer of the other direction holds nothing.
	oneWay := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head2"})
	maps.Copy(oneWay, pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head2", "head1"}))
	wantBreaks(t, CheckRules(ruleInput(in, e, oneWay)), "R3 holdersConflict #2 #1")

	r := CheckRules(ruleInput(in, e, nil))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersConflict", gapAnswer)

	r = CheckRules(ruleInput(in, e, pairAnswers(in.BaseSHA, bridge.VerdictError, [2]string{"head2", "head1"})))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersConflict", gapAnswerError)
}

func TestStackNeverHoldsItself(t *testing.T) {
	t.Parallel()
	// #3 is based on #1's branch, a layer above it in GitHub stack 9, read now at both heads.
	stack := bridge.StackPlace{Number: 9, Trunk: "main"}
	lower, upper := readyPull(1, "ACME-1"), readyPull(3, "ACME-3")
	upper.BaseRef = "branch1"
	lower.Stack, upper.Stack = &stack, &stack
	held := verdictsOf(verdict(1, bridge.Free), verdict(3, bridge.Held, 1))
	r := CheckRules(ruleInput(ruleRepo(lower, upper), held, nil))
	wantBreaks(t, r, "R7 stackNeverHoldsItself #3 #1")

	// The same layers with no stack read: only their branches relate them, which no read of their
	// stack validates.
	lower.Stack, upper.Stack = nil, nil
	r = CheckRules(ruleInput(ruleRepo(lower, upper), held, nil))
	wantBreaks(t, r)
	wantGap(t, r, "R7", "stackNeverHoldsItself", gapStackRead)

	// #4 shares #2's head.
	shared := readyPull(4, "ACME-1")
	moveHead(&shared, "head2")
	in := ruleRepo(readyPull(2, "ACME-2"), shared)
	e := bridge.Evaluation{Heads: []bridge.HeadVerdict{
		{Head: "head2", PullRequests: []bridge.PullRequestVerdict{verdict(2, bridge.Held, 4), verdict(4, bridge.Free)}},
	}}
	r = CheckRules(ruleInput(in, e, nil))
	if !slices.Contains(breakKeys(r.Breaks), "R7 stackNeverHoldsItself #2 #4") {
		t.Errorf("breaks %q lack the holder at the held head", breakKeys(r.Breaks))
	}

	// #3 is based on a branch no open pull request heads but #1, whose head branch is not read, may.
	unnamed := readyPull(1, "ACME-1")
	unnamed.HeadRef = ""
	other := readyPull(3, "ACME-3")
	other.BaseRef = "feature"
	in = ruleRepo(unnamed, other)
	r = CheckRules(ruleInput(in, verdictsOf(verdict(1, bridge.Free), verdict(3, bridge.Held, 1)), nil))
	wantBreaks(t, r)
	wantGap(t, r, "R7", "stackNeverHoldsItself", gapStackRead)
}

// sharedHead is #1 of ACME-2 and #2 of ACME-3 at head1, both ready, and #3 of ACME-1 at head3,
// ready, against whose head head1's change conflicts, with the canonical evaluation: head1 is judged
// once, at #1's rank, so #3 holds both pull requests at it.
func sharedHead(t *testing.T) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	p1, p2, p3 := readyPull(1, "ACME-2"), readyPull(2, "ACME-3"), readyPull(3, "ACME-1")
	moveHead(&p2, "head1")
	in := ruleRepo(p1, p2, p3)
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head3"})
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Held, 3)
	wantVerdict(t, e, 2, bridge.Held, 3)
	wantVerdict(t, e, 3, bridge.Free)
	return in, e, answers
}

func TestSharedHeadIsJudgedOnce(t *testing.T) {
	t.Parallel()
	in, e, answers := sharedHead(t)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R6 sharedHeadJudgedOnce"] != 1 {
		t.Errorf("sharedHeadJudgedOnce checked %d times, want once", r.Checked["R6 sharedHeadJudgedOnce"])
	}
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.Free), answers)), "R6 sharedHeadJudgedOnce #2 #1")

	for k := range 2 {
		in.PullRequests[k].Unread = []string{bridge.UnreadChecks}
	}
	r = CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	wantGap(t, r, "R6", "sharedHeadJudgedOnce", gapChecks)
}

// queueAhead is #1 of ACME-4 in the merge queue at its head and #2 of ACME-1, ready, whose change
// conflicts with #1's head, with the canonical evaluation: the window holds #2 for #1, though #1 ranks
// below it (R25).
func queueAhead(t *testing.T) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	in := ruleRepo(queuedPull(1, "ACME-4"), readyPull(2, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Queued)
	wantVerdict(t, e, 2, bridge.Held, 1)
	return in, e, answers
}

func TestQueuedConflictNeverFree(t *testing.T) {
	t.Parallel()
	in, e, answers := queueAhead(t)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R25 queuedConflictNeverFree"] != 1 || r.Checked["R3 holdersHigher"] != 1 {
		t.Errorf("checked %v, want #2's hold by the queued #1 judged by R25 and R3", r.Checked)
	}
	freed := withVerdict(e, 2, bridge.Free)
	wantBreaks(t, CheckRules(ruleInput(in, freed, answers)), "R25 queuedConflictNeverFree #2 #1")

	r = CheckRules(ruleInput(in, freed, nil))
	wantBreaks(t, r)
	wantGap(t, r, "R25", "queuedConflictNeverFree", gapAnswer)
}

func TestQueuedConflictSparesOnlyTheHeadOfAQueuedTop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		queued, sharedWith string
		want               []string
	}{
		{"the queued #1 is the top at head1, so head1 stays a success for its stay", "ACME-1", "ACME-2", nil},
		{"#2 at head1 ranks above the queued #1, so head1 is judged at #2's rank", "ACME-2", "ACME-1", []string{"R25 queuedConflictNeverFree #2 #3"}},
	} {
		shared := readyPull(2, row.sharedWith)
		moveHead(&shared, "head1")
		in := ruleRepo(queuedPull(1, row.queued), shared, queuedPull(3, "ACME-4"))
		answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head3"})
		e := bridge.Evaluation{Heads: []bridge.HeadVerdict{
			{Head: "head1", PullRequests: []bridge.PullRequestVerdict{verdict(1, bridge.Queued), verdict(2, bridge.Free)}},
			{Head: "head3", PullRequests: []bridge.PullRequestVerdict{verdict(3, bridge.Queued)}},
		}}
		r := CheckRules(ruleInput(in, e, answers))
		t.Run(row.name, func(t *testing.T) { wantBreaks(t, r, row.want...) })
	}
}

func TestQueuedKeepsItsStay(t *testing.T) {
	t.Parallel()
	in, e, answers := queueAhead(t)
	if r := CheckRules(ruleInput(in, e, answers)); r.Checked["R4 queuedKeepsItsStay"] != 1 {
		t.Errorf("queuedKeepsItsStay checked %d times, want once", r.Checked["R4 queuedKeepsItsStay"])
	}
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 1, bridge.Held, 2), answers)), "R4 queuedKeepsItsStay #1 #0")

	stale := queuedPull(1, "ACME-4")
	stale.QueueHead = "head0"
	r := CheckRules(ruleInput(ruleRepo(stale), verdictsOf(verdict(1, bridge.Queued)), nil))
	wantBreaks(t, r)
	wantGap(t, r, "R4", "queuedKeepsItsStay", gapQueuePlace)
}

func TestCapRespected(t *testing.T) {
	t.Parallel()
	// The queue holds #1 and its cap is 1, so #2, which every other rule frees, waits.
	in := ruleRepo(queuedPull(1, "ACME-4"), readyPull(2, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 1, answers)
	wantVerdict(t, e, 2, bridge.WaitsForCap)
	input := ruleInput(in, e, answers)
	input.QueueCap = 1
	wantBreaks(t, CheckRules(input))

	input.Evaluation = withVerdict(e, 2, bridge.Free)
	wantBreaks(t, CheckRules(input), "R26 capRespected #2 #0")

	input.Snapshot.QueueReadAt = nil
	r := CheckRules(input)
	wantBreaks(t, r)
	wantGap(t, r, "R26", "capRespected", gapQueueNotRead)
}

func TestCapByRank(t *testing.T) {
	t.Parallel()
	// The cap of 1 has one place, which #1 of ACME-1 takes before #2 of ACME-2.
	in := ruleRepo(readyPull(1, "ACME-1"), readyPull(2, "ACME-2"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 1, answers)
	wantVerdict(t, e, 1, bridge.Free)
	wantVerdict(t, e, 2, bridge.WaitsForCap)
	input := ruleInput(in, e, answers)
	input.QueueCap = 1
	r := CheckRules(input)
	wantBreaks(t, r)
	if r.Checked["R26 capByRank"] != 1 || r.Checked["R26 capRespected"] != 1 {
		t.Errorf("checked %v, want the cap's free and its wait judged once each", r.Checked)
	}

	input.Evaluation = withVerdict(withVerdict(e, 1, bridge.WaitsForCap), 2, bridge.Free)
	wantBreaks(t, CheckRules(input), "R26 capByRank #2 #1")

	input.Snapshot.Issues = maps.Clone(in.Issues)
	input.Snapshot.Issues["ACME-2"] = bridge.IssueFacts{Project: "ACME", Rank: "a", Priority: new(1)}
	r = CheckRules(input)
	wantBreaks(t, r)
	wantGap(t, r, "R26", "capByRank", gapCreation)
}

// unreadLink is #1 of ACME-1 and #2 of ACME-2, both ready, whose changes are clean against each
// other, where #2's issue link owes a read, with the canonical evaluation: #2 is not judged.
func unreadLink(t *testing.T) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	owed := readyPull(2, "ACME-2")
	owed.LinkReadOwed = true
	in := ruleRepo(readyPull(1, "ACME-1"), owed)
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head1", "head2"}, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Free)
	wantVerdict(t, e, 2, bridge.NotJudged)
	return in, e, answers
}

func TestNoSuccessOnUnread(t *testing.T) {
	t.Parallel()
	in, e, answers := unreadLink(t)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R8 noSuccessOnUnread"] != 1 {
		t.Errorf("noSuccessOnUnread checked %d times, want once", r.Checked["R8 noSuccessOnUnread"])
	}
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.Free), answers)), "R8 noSuccessOnUnread #2 #0")
	// Not judged, but naming nothing it could not read.
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.NotJudged), answers)), "R8 noSuccessOnUnread #2 #0")

	gaveWay := ruleInput(in, withVerdict(e, 2, bridge.GivesWay), answers)
	gaveWay.Record.ReadTimesRecorded = false
	r = CheckRules(gaveWay)
	wantBreaks(t, r)
	wantGap(t, r, "R8", "noSuccessOnUnread", gapReadTimes)
}

func TestGiveWayOnlyPastReadGap(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	past, bound := ruleNow.Add(-20*time.Minute), ruleNow.Add(-readGap)
	stale := in
	stale.ReadAt, stale.QueueReadAt = &past, &past
	gone := judgedBy(t, stale, 0, answers)
	wantVerdict(t, gone, 1, bridge.GivesWay)
	wantVerdict(t, gone, 2, bridge.GivesWay)
	r := CheckRules(ruleInput(stale, gone, answers))
	wantBreaks(t, r)
	if r.Checked["R8 giveWayOnlyPastReadGap"] != 2 {
		t.Errorf("giveWayOnlyPastReadGap checked %d times, want twice", r.Checked["R8 giveWayOnlyPastReadGap"])
	}
	wantBreaks(t, CheckRules(ruleInput(stale, withVerdict(gone, 1, bridge.Held, 2), answers)), "R8 giveWayOnlyPastReadGap #1 #0")

	atBound := in
	atBound.ReadAt, atBound.QueueReadAt = &bound, &bound
	wantBreaks(t, CheckRules(ruleInput(atBound, e, answers)))
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 1, bridge.GivesWay), answers)), "R8 giveWayOnlyPastReadGap #1 #0")

	unrecorded := ruleInput(in, e, answers)
	unrecorded.Record.ReadTimesRecorded = false
	r = CheckRules(unrecorded)
	wantBreaks(t, r)
	wantGap(t, r, "R8", "giveWayOnlyPastReadGap", gapReadTimes)

	neverRead := ruleInput(in, e, answers)
	neverRead.Snapshot.ReadAt = nil
	r = CheckRules(neverRead)
	wantBreaks(t, r)
	wantGap(t, r, "R8", "giveWayOnlyPastReadGap", gapWatchStart)
}
