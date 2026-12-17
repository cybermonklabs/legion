package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ForwardMerge is the one rule of which head moves are a forward merge of main (spec v129 R13;
// Design, "A forward merge"; the owner's answer of 2026-12-19: a merge of main never resets, extra
// edits in it included): every commit of the move's walk, newest first, is a merge commit of exactly
// two parents, the task's head before it and a commit of main that brings in something
// (record.MergeStep.Main), and the walk ends at the head before the move. A merge of three parents,
// a merge that merges nothing or merges another task's head (no Main read), a rebase, a plain commit,
// a plain commit on top of a merge of main, and a walk that does not reach the head before are none.
func TestAMoveIsAForwardMergeWhereEveryCommitOfItMergesMainIntoTheTaskHead(t *testing.T) {
	t.Parallel()
	const before = "b0"
	step := func(sha, main string, parents ...string) record.MergeStep {
		return record.MergeStep{SHA: sha, Parents: parents, Main: main}
	}
	for _, tc := range []struct {
		name  string
		head  string
		steps []record.MergeStep
		want  bool
		// onMain is a move whose new head is itself on main (record.MoveJudgement.HeadOnMain).
		onMain bool
	}{
		{name: "a merge of main", head: "m", steps: []record.MergeStep{step("m", "main1", before, "main1")}, want: true},
		{name: "a merge of main with the parents the other way round", head: "m", steps: []record.MergeStep{step("m", "main1", "main1", before)}, want: true},
		{name: "two merges of main in one push", head: "m2", want: true,
			steps: []record.MergeStep{step("m2", "main2", "m1", "main2"), step("m1", "main1", before, "main1")}},
		{name: "a merge of three parents", head: "m", steps: []record.MergeStep{step("m", "main1", before, "main1", "f1")}},
		{name: "a merge that merges nothing or another task's head: no parent of main read", head: "m",
			steps: []record.MergeStep{step("m", "", before, "f1")}},
		{name: "a plain commit on the head before", head: "p", steps: []record.MergeStep{step("p", "", before)}},
		{name: "a plain commit on top of a merge of main", head: "p",
			steps: []record.MergeStep{step("p", "", "m"), step("m", "main1", before, "main1")}},
		{name: "a merge of main on top of a plain commit", head: "m",
			steps: []record.MergeStep{step("m", "main1", "p", "main1"), step("p", "", before)}},
		{name: "a rebase: one parent, which is not the head before", head: "r", steps: []record.MergeStep{step("r", "", "main1")}},
		{name: "a commit GitHub holds no record of", head: "x", steps: []record.MergeStep{step("x", "")}},
		{name: "a walk that stops short of the head before", head: "m", steps: []record.MergeStep{step("m", "main1", "q", "main1")}},
		{name: "a walk whose first commit is not the head", head: "m", steps: []record.MergeStep{step("n", "main1", before, "main1")}},
		{name: "a walk with nothing read", head: "m"},
		{name: "a merge of main whose new head is main itself", head: "m", onMain: true, steps: []record.MergeStep{step("m", "main1", before, "main1")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			judgement := record.MoveJudgement{Before: before, SHA: tc.head, Steps: tc.steps, HeadOnMain: tc.onMain}
			if got := ForwardMerge(judgement); got != tc.want {
				t.Fatalf("ForwardMerge(%+v) = %t, want %t", judgement, got, tc.want)
			}
		})
	}
}

// ForwardMergesFrom walks the judged moves back from the head the pull request stands at to a head
// an approval named, a pass recorded or a merge forward replaced, and the approval stands only
// where every move of that walk is a forward merge: one push of a plain commit and a merge of the
// base on top of it is two moves, and the first is no forward merge. A move still owed holds the
// merge (ApprovalWaits), and a walk that reaches no move read decides no.
func TestTheApprovalStandsWhereEveryMoveSinceItsHeadIsAForwardMerge(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	approved := &record.ReviewDecision{State: "approved", Head: "h0"}
	for _, tc := range []struct {
		name          string
		head          string
		reads         []record.MoveRead
		pushes        []record.ClassifiedPush
		decision      *record.ReviewDecision
		decided, fwd  bool
		waits, stands bool
	}{
		{name: "the approved head itself", head: "h0", decided: true, fwd: true, stands: true},
		{name: "one forward merge", head: "h1", reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}}, decided: true, fwd: true, stands: true},
		{name: "two forward merges", head: "h2",
			reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}, {Before: "h1", SHA: "h2", Forward: &yes}}, decided: true, fwd: true, stands: true},
		{name: "a plain commit, then a forward merge", head: "h2",
			reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &no}, {Before: "h1", SHA: "h2", Forward: &yes}}, decided: true},
		{name: "a forward merge, then a move still owed", head: "h2",
			reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}, {Before: "h1", SHA: "h2"}}, waits: true},
		{name: "a move judged no decides at once, whatever is still owed", head: "h2",
			reads: []record.MoveRead{{Before: "h0", SHA: "h1"}, {Before: "h1", SHA: "h2", Forward: &no}}, decided: true},
		{name: "a head no move read names", head: "h3", reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}}, decided: true},
		{name: "a forward merge with a push on its way", head: "h1", reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}},
			pushes: []record.ClassifiedPush{{Before: "h1", SHA: "h4"}}, decided: true, fwd: true, waits: true},
		{name: "an approval a reset set to no", head: "h1", reads: []record.MoveRead{{Before: "h0", SHA: "h1", Forward: &yes}},
			decision: &record.ReviewDecision{State: "approved", Head: "h0", EndedReason: "the approving review was dismissed"}, decided: true, fwd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decision := approved
			if tc.decision != nil {
				decision = tc.decision
			}
			pr := record.PullRequest{State: record.PullRequestOpen, Base: "main", HeadSHA: tc.head, ReviewDecision: decision,
				MoveReads: tc.reads, Pushes: tc.pushes}
			if decided, fwd := ForwardMergesFrom(pr, "h0"); decided != tc.decided || decided && fwd != tc.fwd {
				t.Errorf("ForwardMergesFrom = %t, %t; want %t, %t", decided, fwd, tc.decided, tc.fwd)
			}
			if got := ApprovalWaits(pr); got != tc.waits {
				t.Errorf("ApprovalWaits = %t, want %t", got, tc.waits)
			}
			if got := ApprovalStands(pr); got != tc.stands {
				t.Errorf("ApprovalStands = %t, want %t", got, tc.stands)
			}
		})
	}
}

// A move read is owed once per pair of heads, the newest last, and its judgement is recorded once:
// a second judgement of the same move, or one of a move no read owes, changes nothing.
func TestAMoveReadIsOwedOnceAndJudgedOnce(t *testing.T) {
	t.Parallel()
	reads := MoveReadsWith(nil, "h0", "h1")
	reads = MoveReadsWith(reads, "h0", "h1")
	reads = MoveReadsWith(reads, "h1", "h1")
	if len(reads) != 1 || reads[0].Before != "h0" || reads[0].SHA != "h1" || reads[0].Forward != nil {
		t.Fatalf("the owed reads = %+v, want one owed move from h0 to h1", reads)
	}
	judged, changed := MoveReadsJudged(reads, []record.MoveJudgement{{Before: "h0", SHA: "h1",
		Steps: []record.MergeStep{{SHA: "h1", Parents: []string{"h0", "m1"}, Main: "m1"}}}})
	if !changed || judged[0].Forward == nil || !*judged[0].Forward || reads[0].Forward != nil {
		t.Fatalf("the judged reads = %+v (changed %t), want the move judged forward on a copy", judged, changed)
	}
	again, changed := MoveReadsJudged(judged, []record.MoveJudgement{{Before: "h0", SHA: "h1",
		Steps: []record.MergeStep{{SHA: "h1", Parents: []string{"h0"}}}}, {Before: "h5", SHA: "h6"}})
	if changed || !*again[0].Forward {
		t.Fatalf("a second judgement changed the reads to %+v (changed %t), want them as they were", again, changed)
	}
	var many []record.MoveRead
	for i := range record.MaxMoveReads + 3 {
		many = MoveReadsWith(many, string(rune('a'+i)), string(rune('a'+i+1)))
	}
	if len(many) != record.MaxMoveReads || many[len(many)-1].Before != string(rune('a'+record.MaxMoveReads+2)) {
		t.Fatalf("the reads past the bound = %d ending %+v, want the newest %d", len(many), many[len(many)-1], record.MaxMoveReads)
	}
}
