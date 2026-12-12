package windowjudge

import (
	"maps"
	"slices"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// withUnread is a copy of e in which #n's verdict names texts as the facts it could not read.
func withUnread(e bridge.Evaluation, n int, texts ...string) bridge.Evaluation {
	out := bridge.Evaluation{Heads: make([]bridge.HeadVerdict, len(e.Heads)), Admissions: slices.Clone(e.Admissions)}
	for i, h := range e.Heads {
		h.PullRequests = slices.Clone(h.PullRequests)
		for k := range h.PullRequests {
			if h.PullRequests[k].Number == n {
				h.PullRequests[k].Unread = texts
			}
		}
		out.Heads[i] = h
	}
	return out
}

// withoutHead is a copy of e with no check run at head.
func withoutHead(e bridge.Evaluation, head string) bridge.Evaluation {
	out := bridge.Evaluation{Admissions: slices.Clone(e.Admissions)}
	for _, h := range e.Heads {
		if h.Head != head {
			out.Heads = append(out.Heads, h)
		}
	}
	return out
}

func TestHoldersHigherCatchesAHoldByALowerRank(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	// #2, below #1, holds #1, the top ready pull request.
	r := CheckRules(ruleInput(in, withVerdict(e, 1, bridge.Held, 2), answers))
	wantBreaks(t, r, "R3 holdersHigher #1 #2", "R6 highestNeverHeld #1 #2")
}

func TestHoldersHigherJudgesAHeadOfOnePullRequestAtItsOwnRank(t *testing.T) {
	t.Parallel()
	// In review mode a carried pull request is approved at an earlier head, so whether it is ready
	// needs R2's carry, which this judge does not read: whether it keeps its own verdict and whether
	// anyone at its head is ready are both open. Each such pull
	// request is alone at its head, so each way R6 can judge it, its own verdict, none ready, or its
	// head's one top ready pull request, is at its own rank, and the hold is judged there. These holds
	// were unjudged (gapCarry) while the judge read the readiness of a head of one pull request.
	carried := func(n int, issue string) bridge.SnapshotPullRequest {
		return changed(reviewed(n), func(p *bridge.SnapshotPullRequest) {
			p.IssueKey = issue
			p.Approvals = []bridge.Approval{{Reviewer: "reviewer", Commit: "head0"}}
		})
	}
	approved := func(n int, issue string) bridge.SnapshotPullRequest {
		return changed(reviewed(n), func(p *bridge.SnapshotPullRequest) { p.IssueKey = issue })
	}
	reviewMode := func(pulls ...bridge.SnapshotPullRequest) bridge.SnapshotInput {
		in := ruleRepo(pulls...)
		in.RequiredChecks, in.ApprovalCheck = []string{"ci"}, bridge.ApprovalCheck{}
		return in
	}
	// #2 of ACME-2, below #1 of ACME-1, holds the carried #1.
	in := reviewMode(carried(1, "ACME-1"), approved(2, "ACME-2"))
	wantBreaks(t, CheckRules(ruleInput(in, verdictsOf(verdict(1, bridge.Held, 2), verdict(2, bridge.Free)), nil)), "R3 holdersHigher #1 #2")
	// #1 of ACME-1 holds the carried #2 of ACME-2, below it: R3's own hold.
	in = reviewMode(approved(1, "ACME-1"), carried(2, "ACME-2"))
	r := CheckRules(ruleInput(in, verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.Held, 1)), nil))
	wantBreaks(t, r)
	if r.Checked["R3 holdersHigher"] != 1 {
		t.Errorf("holdersHigher checked %d times, want once: #1 ranks above #2, alone at head2", r.Checked["R3 holdersHigher"])
	}
}

func TestHoldersHigherLeavesAHoldByAPossibleQueueEntryOpen(t *testing.T) {
	t.Parallel()
	// #1 of ACME-4 was found queued at head0, an older head, so whether it is in the merge queue now is
	// not read. As a queue entry it holds #2 of ACME-2 whatever its rank (R25); outside the queue it
	// ranks below #2 and holds nothing (R3). #3 of ACME-1 is ready and ranks above both, so #2 is no top
	// ready pull request.
	stale := queuedPull(1, "ACME-4")
	stale.QueueHead = "head0"
	in := ruleRepo(stale, readyPull(2, "ACME-2"), readyPull(3, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head2", "head1"})
	e := verdictsOf(verdict(1, bridge.Queued), verdict(2, bridge.Held, 1), verdict(3, bridge.Free))
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapQueuePlace)
	// Its queue place read at its head, #1 is an entry and holds #2 whatever its rank.
	in.PullRequests[0].QueueHead = "head1"
	r = CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R3 holdersHigher"] != 1 {
		t.Errorf("holdersHigher checked %d times, want once: the hold by the queued #1", r.Checked["R3 holdersHigher"])
	}
}

func TestLowerWaitsForAReadyConflictOfHigherRank(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	if r := CheckRules(ruleInput(in, e, answers)); r.Checked["R3 lowerWaits"] != 1 {
		t.Errorf("lowerWaits checked %d times, want once: #1 is free of #2, which ranks below it", r.Checked["R3 lowerWaits"])
	}
	// #2 is freed, though its change conflicts with ready #1, which ranks above it.
	freed := withVerdict(e, 2, bridge.Free)
	wantBreaks(t, CheckRules(ruleInput(in, freed, answers)), "R3 lowerWaits #2 #1")
	// With no directional answer, whether #2's change conflicts with #1 is not known.
	r := CheckRules(ruleInput(in, freed, nil))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "lowerWaits", gapAnswer)
	// Held by another pull request, #2 still does not name #1.
	in.PullRequests = append(in.PullRequests, readyPull(3, "ACME-3"))
	e.Heads = append(e.Heads, bridge.HeadVerdict{Head: "head3", PullRequests: []bridge.PullRequestVerdict{verdict(3, bridge.Free)}})
	others := withVerdict(e, 2, bridge.Held, 3)
	r = CheckRules(ruleInput(in, others, answers))
	if !slices.Contains(breakKeys(r.Breaks), "R3 lowerWaits #2 #1") {
		t.Errorf("breaks %q lack #2's hold that does not name #1", breakKeys(r.Breaks))
	}
}

// queuedTopShared is #1 of ACME-2 queued at head1, #2 of ACME-3 ready at head1 too, and #3 of ACME-1
// ready at head3, whose head head1's change conflicts with, with the canonical evaluation: head1's
// top, #1, is queued, so its one check stays a success and #2 is free (R4), though #3 ranks above it.
func queuedTopShared(t *testing.T) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	shared := readyPull(2, "ACME-3")
	moveHead(&shared, "head1")
	in := ruleRepo(queuedPull(1, "ACME-2"), shared, readyPull(3, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head3"})
	maps.Copy(answers, pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head3", "head1"}))
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Queued)
	wantVerdict(t, e, 2, bridge.Free)
	wantVerdict(t, e, 3, bridge.Free)
	return in, e, answers
}

func TestLowerWaitsSparesTheHeadOfAQueuedTopOnly(t *testing.T) {
	t.Parallel()
	in, e, answers := queuedTopShared(t)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R3 lowerWaits"] == 0 {
		t.Errorf("lowerWaits never judged #2 against #3: checked %v", r.Checked)
	}
	// Where #2's checks are not read, it keeps its own verdict, judged for itself, so #3 holds it.
	in.PullRequests[1].Unread = []string{bridge.UnreadChecks}
	wantBreaks(t, CheckRules(ruleInput(in, e, answers)), "R3 lowerWaits #2 #3")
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

func TestHoldersConflictLeavesALowerLayerOpen(t *testing.T) {
	t.Parallel()
	// #3 is a layer on #1 in GitHub stack 9; #2 holds #3 through #1's change, landed below #3's.
	stack := bridge.StackPlace{Number: 9, Trunk: "main"}
	lower, upper := readyPull(1, "ACME-2"), readyPull(3, "ACME-3")
	upper.BaseRef = "branch1"
	lower.Stack, upper.Stack = &stack, &stack
	in := ruleRepo(lower, readyPull(2, "ACME-1"), upper)
	held := verdict(3, bridge.Held)
	held.Holders = []bridge.Holder{{Number: 2, Layer: 1}}
	e := verdictsOf(verdict(1, bridge.Free), verdict(2, bridge.Free), held)
	r := CheckRules(ruleInput(in, e, pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head2"})))
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersConflict", gapStack)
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

func TestHighestNeverHeldNeedsTheTopsVerdict(t *testing.T) {
	t.Parallel()
	in, e, answers := rivals(t)
	// #1, the top ready pull request, gets no check run.
	wantBreaks(t, CheckRules(ruleInput(in, withoutHead(e, "head1"), answers)), "R6 highestNeverHeld #1 #0")
	// #2, below #1, is no top.
	wantBreaks(t, CheckRules(ruleInput(in, withoutHead(e, "head2"), answers)))
	// Tied with #1 at one board place, #2 may outrank it: only creation time would say.
	tied := in
	tied.Issues = maps.Clone(in.Issues)
	tied.Issues["ACME-2"] = rawIssue("ACME", "a", new(1), time.Time{})
	r := CheckRules(ruleInput(tied, withoutHead(e, "head1"), answers))
	wantBreaks(t, r, "R8 noSuccessOnUnread #2 #0")
	wantGap(t, r, "R6", "highestNeverHeld", gapCreation)
}

// sharedHead is #1 of ACME-2 and #2 of ACME-3 at head1, both ready, and #3 of ACME-1 at head3,
// ready, with the canonical evaluation under answers, which say whether head1's change conflicts
// with head3.
func sharedHead(t *testing.T, conflict bool) (bridge.SnapshotInput, bridge.Evaluation, bridge.Answers) {
	t.Helper()
	p1, p2, p3 := readyPull(1, "ACME-2"), readyPull(2, "ACME-3"), readyPull(3, "ACME-1")
	moveHead(&p2, "head1")
	in := ruleRepo(p1, p2, p3)
	var answers bridge.Answers
	if conflict {
		answers = pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head3"})
	}
	return in, judgedBy(t, in, 0, answers), answers
}

func TestSharedHeadIsJudgedOnce(t *testing.T) {
	t.Parallel()
	// head1 is judged once, at #1's rank, so #3 holds both pull requests at it.
	in, e, answers := sharedHead(t, true)
	wantVerdict(t, e, 1, bridge.Held, 3)
	wantVerdict(t, e, 2, bridge.Held, 3)
	wantVerdict(t, e, 3, bridge.Free)
	r := CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	if r.Checked["R6 sharedHeadJudgedOnce"] != 1 {
		t.Errorf("sharedHeadJudgedOnce checked %d times, want once", r.Checked["R6 sharedHeadJudgedOnce"])
	}
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.Free), answers)), "R6 sharedHeadJudgedOnce #2 #1", "R3 lowerWaits #2 #3")

	for k := range 2 {
		in.PullRequests[k].Unread = []string{bridge.UnreadChecks}
	}
	r = CheckRules(ruleInput(in, e, answers))
	wantBreaks(t, r)
	wantGap(t, r, "R6", "sharedHeadJudgedOnce", gapChecks)
}

func TestSharedHeadShowsOneClassOfVerdict(t *testing.T) {
	t.Parallel()
	// With no answer for head1 against head3, head1's top is not judged, and so is every pull request
	// at head1.
	in, e, answers := sharedHead(t, false)
	wantVerdict(t, e, 1, bridge.NotJudged)
	wantVerdict(t, e, 2, bridge.NotJudged)
	wantBreaks(t, CheckRules(ruleInput(in, e, answers)))
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.Free), answers)), "R6 sharedHeadJudgedOnce #2 #1")
}

func TestSharedHeadMembersKeepTheirOwnVerdictsBeforeTheFirstRead(t *testing.T) {
	t.Parallel()
	// head1 holds #1 of ACME-1 and #2 of ACME-3; #4 of ACME-2 ranks above #2, not above #1, and holds
	// #2 by its own verdict. Before the repository's first complete read every member keeps its own
	// verdict (R8; the model's wholeRepoKind), so that hold is #2's own and #4 ranks above it.
	shared := readyPull(2, "ACME-3")
	moveHead(&shared, "head1")
	in := ruleRepo(readyPull(1, "ACME-1"), shared, readyPull(4, "ACME-2"))
	e := bridge.Evaluation{Heads: []bridge.HeadVerdict{
		{Head: "head1", PullRequests: []bridge.PullRequestVerdict{verdict(1, bridge.NotJudged), verdict(2, bridge.Held, 4)}},
		{Head: "head4", PullRequests: []bridge.PullRequestVerdict{verdict(4, bridge.NotJudged)}},
	}}
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head4"})
	neverRead := ruleInput(in, e, answers)
	neverRead.Snapshot.ReadAt = nil
	wantBreaks(t, CheckRules(neverRead))
	// Read, head1 is judged once at #1's rank, which #4 does not outrank.
	if r := CheckRules(ruleInput(in, e, answers)); !slices.Contains(breakKeys(r.Breaks), "R3 holdersHigher #2 #4") {
		t.Errorf("breaks %q lack #4's hold of #2 at #1's head", breakKeys(r.Breaks))
	}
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

func TestQueuedConflictNeverSparesAPullRequestThatKeepsItsOwnVerdict(t *testing.T) {
	t.Parallel()
	// head1 holds #1 of ACME-1, queued, and #2 of ACME-2, whose checks are not read; #3 of ACME-4 is
	// queued at head3, and head1's change conflicts with it. #2 keeps its own verdict, so the queued #1
	// at its head does not spare it: #3 holds it.
	unread := readyPull(2, "ACME-2")
	moveHead(&unread, "head1")
	unread.Unread = []string{bridge.UnreadChecks}
	in := ruleRepo(queuedPull(1, "ACME-1"), unread, queuedPull(3, "ACME-4"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictConflict, [2]string{"head1", "head3"})
	e := judgedBy(t, in, 0, answers)
	wantVerdict(t, e, 1, bridge.Queued)
	wantVerdict(t, e, 2, bridge.Held, 3)
	wantVerdict(t, e, 3, bridge.Queued)
	wantBreaks(t, CheckRules(ruleInput(in, e, answers)))
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 2, bridge.Free), answers)), "R25 queuedConflictNeverFree #2 #3")
}

func TestQueuedKeepsItsStay(t *testing.T) {
	t.Parallel()
	in, e, answers := queueAhead(t)
	if r := CheckRules(ruleInput(in, e, answers)); r.Checked["R4 queuedKeepsItsStay"] != 1 {
		t.Errorf("queuedKeepsItsStay checked %d times, want once", r.Checked["R4 queuedKeepsItsStay"])
	}
	wantBreaks(t, CheckRules(ruleInput(in, withVerdict(e, 1, bridge.Held, 2), answers)), "R4 queuedKeepsItsStay #1 #0")

	// Past the read gap the queued #1 stays queued while #2 gives way.
	past := ruleNow.Add(-20 * time.Minute)
	stale := in
	stale.ReadAt, stale.QueueReadAt = &past, &past
	gone := judgedBy(t, stale, 0, answers)
	wantVerdict(t, gone, 1, bridge.Queued)
	wantVerdict(t, gone, 2, bridge.GivesWay)
	wantBreaks(t, CheckRules(ruleInput(stale, gone, answers)))
	wantBreaks(t, CheckRules(ruleInput(stale, withVerdict(gone, 1, bridge.GivesWay), answers)),
		"R4 queuedKeepsItsStay #1 #0", "R8 giveWayOnlyPastReadGap #1 #0")

	unreadPlace := queuedPull(1, "ACME-4")
	unreadPlace.QueueHead = "head0"
	r := CheckRules(ruleInput(ruleRepo(unreadPlace), verdictsOf(verdict(1, bridge.Queued)), nil))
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

func TestCapRespectedCountsEveryPlaceTaken(t *testing.T) {
	t.Parallel()
	// The cap is 3. The queue holds #1, and #4 at #1's head rides its success, so one place is left:
	// #2 takes it, and #3 finds none.
	rider := readyPull(4, "ACME-3")
	moveHead(&rider, "head1")
	in := ruleRepo(queuedPull(1, "ACME-4"), readyPull(2, "ACME-1"), readyPull(3, "ACME-2"), rider)
	e := bridge.Evaluation{Heads: []bridge.HeadVerdict{
		{Head: "head1", PullRequests: []bridge.PullRequestVerdict{verdict(1, bridge.Queued), verdict(4, bridge.Free)}},
		{Head: "head2", PullRequests: []bridge.PullRequestVerdict{verdict(2, bridge.Free)}},
		{Head: "head3", PullRequests: []bridge.PullRequestVerdict{verdict(3, bridge.Free)}},
	}}
	input := ruleInput(in, e, nil)
	input.QueueCap = 3
	wantBreaks(t, CheckRules(input), "R26 capRespected #3 #0")

	// On an empty queue under a cap of 1, the first head takes both its places; a second head finds none.
	shared := readyPull(2, "ACME-2")
	moveHead(&shared, "head1")
	pair := bridge.HeadVerdict{Head: "head1", PullRequests: []bridge.PullRequestVerdict{verdict(1, bridge.Free), verdict(2, bridge.Free)}}
	input = ruleInput(ruleRepo(readyPull(1, "ACME-1"), shared), bridge.Evaluation{Heads: []bridge.HeadVerdict{pair}}, nil)
	input.QueueCap = 1
	r := CheckRules(input)
	wantBreaks(t, r)
	if r.Checked["R26 capRespected"] != 1 {
		t.Errorf("capRespected checked %d times, want once", r.Checked["R26 capRespected"])
	}
	input.Snapshot = ruleRepo(readyPull(1, "ACME-1"), shared, readyPull(3, "ACME-3"))
	input.Evaluation.Heads = append(input.Evaluation.Heads, bridge.HeadVerdict{Head: "head3", PullRequests: []bridge.PullRequestVerdict{verdict(3, bridge.Free)}})
	wantBreaks(t, CheckRules(input), "R26 capRespected #3 #0")
}

func TestCapRespectedLeavesAMoveTheQueueHasNotReadOpen(t *testing.T) {
	t.Parallel()
	// Under a cap of 2 the queue holds #1, and #5 may be on its way in: its queue place was not read,
	// and the recorded queue does not name it. #6 then takes the last place, or one too many.
	moving := readyPull(5, "ACME-2")
	moving.Unread = []string{bridge.UnreadQueue}
	in := ruleRepo(queuedPull(1, "ACME-4"), moving, readyPull(6, "ACME-1"))
	input := ruleInput(in, verdictsOf(verdict(1, bridge.Queued), verdict(5, bridge.Free), verdict(6, bridge.Free)), nil)
	input.QueueCap = 2
	r := CheckRules(input)
	wantBreaks(t, r)
	wantGap(t, r, "R26", "capRespected", gapQueuePlace)

	// Under a cap of 1 the recorded queue names #1, whose queue place was not read at its head: it may
	// have left the queue, so whether its success lets it in anew is open.
	stale := queuedPull(1, "ACME-4")
	stale.QueueHead = "head0"
	named := ruleInput(ruleRepo(stale), verdictsOf(verdict(1, bridge.Free)), nil)
	named.QueueCap = 1
	r = CheckRules(named)
	wantBreaks(t, r)
	wantGap(t, r, "R26", "capRespected", gapQueuePlace)
}

func TestCapRespectedBreaksAHeadKeptAsPublished(t *testing.T) {
	t.Parallel()
	// The snapshot holds no published run, so the cap may keep none.
	e := verdictsOf(verdict(1, bridge.Free))
	e.Heads[0].Kept = true
	input := ruleInput(ruleRepo(readyPull(1, "ACME-1")), e, nil)
	input.QueueCap = 1
	wantBreaks(t, CheckRules(input), "R26 capRespected #1 #0")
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
	if r.Checked["R26 capByRank"] != 1 || r.Checked["R26 capRespected"] != 1 || r.Checked["R26 capWaitsOnlyWhenFull"] != 1 {
		t.Errorf("checked %v, want the cap's free and its wait judged once each", r.Checked)
	}

	input.Evaluation = withVerdict(withVerdict(e, 1, bridge.WaitsForCap), 2, bridge.Free)
	wantBreaks(t, CheckRules(input), "R26 capByRank #2 #1")

	input.Snapshot.Issues = maps.Clone(in.Issues)
	input.Snapshot.Issues["ACME-2"] = rawIssue("ACME", "a", new(1), time.Time{})
	r = CheckRules(input)
	wantBreaks(t, r, "R8 noSuccessOnUnread #2 #0")
	wantGap(t, r, "R26", "capByRank", gapCreation)
}

func TestCapWaitsOnlyWhenFull(t *testing.T) {
	t.Parallel()
	// The queue holds #1 at its cap of 1, so #2 waits: no place is free.
	in := ruleRepo(queuedPull(1, "ACME-4"), readyPull(2, "ACME-1"))
	answers := pairAnswers(in.BaseSHA, bridge.VerdictClean, [2]string{"head2", "head1"})
	e := judgedBy(t, in, 1, answers)
	wantVerdict(t, e, 2, bridge.WaitsForCap)
	input := ruleInput(in, e, answers)
	input.QueueCap = 1
	r := CheckRules(input)
	wantBreaks(t, r)
	if r.Checked["R26 capWaitsOnlyWhenFull"] != 1 {
		t.Errorf("capWaitsOnlyWhenFull checked %d times, want once", r.Checked["R26 capWaitsOnlyWhenFull"])
	}

	// The queue is empty under a cap of 6, yet #10 waits for the cap.
	alone := ruleInput(ruleRepo(readyPull(10, "ACME-1")), verdictsOf(verdict(10, bridge.WaitsForCap)), nil)
	alone.QueueCap = 6
	wantBreaks(t, CheckRules(alone), "R26 capWaitsOnlyWhenFull #10 #0")

	// Under a cap of 3 the queue holds #9, so two places are free. #1 alone fits them; #2, #3 and #4
	// share a head that needs three. Only creation time says whether ACME-9's head goes first, and
	// rightly waits, or ACME-1's, which should have taken a place.
	group := []bridge.SnapshotPullRequest{queuedPull(9, "ACME-4"), readyPull(1, "ACME-1")}
	heads := []bridge.HeadVerdict{
		{Head: "head9", PullRequests: []bridge.PullRequestVerdict{verdict(9, bridge.Queued)}},
		{Head: "head1", PullRequests: []bridge.PullRequestVerdict{verdict(1, bridge.WaitsForCap)}},
		{Head: "head2"},
	}
	for n := 2; n <= 4; n++ {
		p := readyPull(n, "ACME-9")
		moveHead(&p, "head2")
		group = append(group, p)
		heads[2].PullRequests = append(heads[2].PullRequests, verdict(n, bridge.WaitsForCap))
	}
	tied := ruleRepo(group...)
	tied.Issues["ACME-9"] = rawIssue("ACME", "a", new(1), time.Time{})
	open := ruleInput(tied, bridge.Evaluation{Heads: heads}, nil)
	open.QueueCap = 3
	r = CheckRules(open)
	wantBreaks(t, r, "R8 noSuccessOnUnread #2 #0", "R8 noSuccessOnUnread #3 #0", "R8 noSuccessOnUnread #4 #0")
	wantGap(t, r, "R26", "capWaitsOnlyWhenFull", gapCreation)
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
	// Not judged, but naming nothing it could not read, or another fact than its issue link.
	notJudged := withVerdict(e, 2, bridge.NotJudged)
	wantBreaks(t, CheckRules(ruleInput(in, notJudged, answers)), "R8 noSuccessOnUnread #2 #0")
	wantBreaks(t, CheckRules(ruleInput(in, withUnread(notJudged, 2, "the conflict of #2 with #1"), answers)), "R8 noSuccessOnUnread #2 #0")
	// Its state not read, named as its issue.
	stateOwed := in
	stateOwed.PullRequests = slices.Clone(in.PullRequests)
	stateOwed.PullRequests[1].LinkReadOwed, stateOwed.PullRequests[1].FactsHead = false, "head0"
	wantBreaks(t, CheckRules(ruleInput(stateOwed, withUnread(notJudged, 2, "the Dispatch issue of #2"), answers)), "R8 noSuccessOnUnread #2 #0")
	wantBreaks(t, CheckRules(ruleInput(stateOwed, withUnread(notJudged, 2, "the state of #2 at head2"), answers)))

	// A give-way within the bound is a new success.
	gaveWay := withVerdict(e, 2, bridge.GivesWay)
	wantBreaks(t, CheckRules(ruleInput(in, gaveWay, answers)), "R8 noSuccessOnUnread #2 #0", "R8 giveWayOnlyPastReadGap #2 #0")
	// Past the read gap it is R8's own success.
	past := ruleNow.Add(-20 * time.Minute)
	stale := in
	stale.ReadAt, stale.QueueReadAt = &past, &past
	gone := judgedBy(t, stale, 0, answers)
	wantVerdict(t, gone, 2, bridge.GivesWay)
	r = CheckRules(ruleInput(stale, gone, answers))
	wantBreaks(t, r)
	if r.Checked["R8 noSuccessOnUnread"] != 1 {
		t.Errorf("noSuccessOnUnread checked %d times past the read gap, want once", r.Checked["R8 noSuccessOnUnread"])
	}
	// Where the bound cannot be placed, the give-way is a gap.
	unrecorded := ruleInput(in, gaveWay, answers)
	unrecorded.Record.ReadTimesRecorded = false
	r = CheckRules(unrecorded)
	wantBreaks(t, r)
	wantGap(t, r, "R8", "noSuccessOnUnread", gapReadTimes)
	neverRead := ruleInput(in, gaveWay, answers)
	neverRead.Snapshot.ReadAt = nil
	r = CheckRules(neverRead)
	wantBreaks(t, r)
	wantGap(t, r, "R8", "noSuccessOnUnread", gapWatchStart)
}

// Where the window has not established a pull request's trunk (trunkRead), its verdict may name its
// stack for every fact of it not read (namesFacts). #2 of unreadLink owes its issue link a read; with
// its base branch not read and no stack read, the canonical evaluator names its stack alone, as it
// does for a pull request a recorded window cannot place at a moment, and the judge finds no break.
// The same naming still breaks R8 where #2's trunk is established (its base branch the default
// branch), and where it names another pull request's stack; a success breaks it whatever the trunk.
func TestNoSuccessOnUnreadTakesTheStackOfAPullRequestWhoseTrunkIsNotRead(t *testing.T) {
	t.Parallel()
	in, e, answers := unreadLink(t)
	baseless := in
	baseless.PullRequests = slices.Clone(in.PullRequests)
	baseless.PullRequests[1].BaseRef, baseless.PullRequests[1].StackKnown = "", false
	canonical := judgedBy(t, baseless, 0, answers)
	wantVerdict(t, canonical, 2, bridge.NotJudged)
	var named []string
	for _, h := range canonical.Heads {
		for _, v := range h.PullRequests {
			if v.Number == 2 {
				named = v.Unread
			}
		}
	}
	if !slices.Equal(named, []string{"the stack of #2"}) {
		t.Fatalf("the evaluator's verdict of #2 with no trunk names %q; want its stack alone", named)
	}
	r := CheckRules(ruleInput(baseless, canonical, answers))
	wantBreaks(t, r)
	if r.Checked["R8 noSuccessOnUnread"] != 1 {
		t.Errorf("noSuccessOnUnread checked %d times, want once", r.Checked["R8 noSuccessOnUnread"])
	}
	stack := withUnread(withVerdict(e, 2, bridge.NotJudged), 2, "the stack of #2")
	wantBreaks(t, CheckRules(ruleInput(in, stack, answers)), "R8 noSuccessOnUnread #2 #0")
	wantBreaks(t, CheckRules(ruleInput(baseless, withUnread(stack, 2, "the stack of #1"), answers)), "R8 noSuccessOnUnread #2 #0")
	wantBreaks(t, CheckRules(ruleInput(baseless, withVerdict(canonical, 2, bridge.Free), answers)), "R8 noSuccessOnUnread #2 #0")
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
	// Where the record holds no read times, the holds a give-way suspends are gaps, not passes.
	unrecordedGap := ruleInput(stale, gone, answers)
	unrecordedGap.Record.ReadTimesRecorded = false
	r = CheckRules(unrecordedGap)
	wantBreaks(t, r)
	wantGap(t, r, "R3", "holdersHigher", gapReadTimes)
	wantGap(t, r, "R3", "lowerWaits", gapReadTimes)
	wantGap(t, r, "R8", "giveWayOnlyPastReadGap", gapReadTimes)

	// A read exactly 15 minutes old is within the bound: no head gives way.
	atBound := in
	atBound.ReadAt, atBound.QueueReadAt = &bound, &bound
	wantBreaks(t, CheckRules(ruleInput(atBound, e, answers)))
	wantBreaks(t, CheckRules(ruleInput(atBound, withVerdict(e, 1, bridge.GivesWay), answers)), "R8 giveWayOnlyPastReadGap #1 #0")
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
