//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

// TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge: v-after-merge, cases 1, 2 and 3. An
// `after_merge` check counts a result only at a commit of the branch that holds the merge, and the
// newest that counts decides; a `default_branch` check of an issue with no merged pull request
// counts any commit of the default branch. Case 1 records at C1 a fail and then a later pass, and
// at C2, another commit of main that holds the merge, a pass and then a later fail: in either
// order, a pass and a fail at one commit read as not known.
func TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merged change", afterMergeChecks)
	rig.github.carry("main", afterMergeC0, afterMergeM, afterMergeC1, afterMergeC2)
	rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2)
	mergedSeventy(t, rig, issue, "main", afterMergeM)
	k5 := func() afterMergeCheck { t.Helper(); return rig.read(t, issue)["k5"] }

	wantStands(t, "no result", k5().PassStands, "no", "no_result", nil, "")
	atC0 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC0)
	read := k5()
	if stands := read.result(t, atC0).CommitStands; stands.Answer != "other_commit" {
		t.Fatalf("the pass at C0, a commit of main before the merge, stands %+v, want other_commit", stands)
	}
	wantStands(t, "a pass at C0 alone", read.PassStands, "no", "no_result", nil, "")
	rig.record(t, issue, "k5", "tester", "pass", afterMergeH1)
	wantStands(t, "and a pass at H1, #70's head", k5().PassStands, "no", "no_result", nil, "")
	atM := rig.record(t, issue, "k5", "tester", "pass", afterMergeM)
	read = k5()
	wantBases(t, "after the pass at M", read, branchBasis("main", afterMergeM))
	wantStands(t, "a pass at M", read.PassStands, "yes", "", []string{atM}, afterMergeM)
	if asked := rig.github.comparesOf(afterMergeM, afterMergeM); asked != 0 {
		t.Fatalf("GitHub was asked whether M holds M %d times, want never: a commit holds itself", asked)
	}
	failAtC1 := rig.record(t, issue, "k5", "tester", "fail", afterMergeC1)
	wantStands(t, "a later fail at C1", k5().PassStands, "no", "fail", []string{failAtC1}, afterMergeC1)
	passAtC1 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
	wantStands(t, "a pass at C1 after that fail", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC1, failAtC1}, afterMergeC1)
	secondAtC1 := rig.record(t, issue, "k5", "reviewer", "pass", afterMergeC1)
	wantStands(t, "a second pass at C1", k5().PassStands, "unknown", "pass_and_fail", []string{secondAtC1, failAtC1}, afterMergeC1)
	passAtC2 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC2)
	wantStands(t, "a pass at C2, another commit of main that holds the merge", k5().PassStands, "yes", "", []string{passAtC2}, afterMergeC2)
	failAtC2 := rig.record(t, issue, "k5", "tester", "fail", afterMergeC2)
	wantStands(t, "a later fail at C2 after that pass", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC2, failAtC2}, afterMergeC2)

	// Case 2: a late observation names an old commit, not the program's current deploy.
	liveIssue := rig.issue(t, "A live observation after its deploy", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 71, afterMergeH1, liveIssue, "main", afterMergeM)
	current := postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
	latePass := rig.record(t, liveIssue, "live", "tester", "pass", afterMergeC0)
	live := readLiveCheck(t, rig.handler, liveIssue, "")
	requireNotCounted(t, live, latePass, "it names a commit that the current deploy of the program this check reads does not run")
	requireLiveDecision(t, "a late pass at an old commit", live, "unknown", "no_result_from_deploy", "", &current)

	// Case 3: an issue with no pull request at all. Its `default_branch` check names main with no
	// merge to hold, so a pass at a commit of main counts.
	unmerged := rig.issue(t, "A change with no pull request", afterMergeChecks)
	atC1 := rig.record(t, unmerged, "k6", "tester", "pass", afterMergeC1)
	k6 := rig.read(t, unmerged)["k6"]
	wantBases(t, "the default_branch check of an issue with no pull request", k6, branchBasis("main", ""))
	wantStands(t, "case 3, a pass at C1", k6.PassStands, "yes", "", []string{atC1}, afterMergeC1)
}
