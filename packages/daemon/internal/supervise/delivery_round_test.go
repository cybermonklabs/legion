package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The one place each prompt of a delivery is composed (Delivery.message) ends each task of the
// reviewer with the daemon's two sentences of its review round, and puts the round's contract
// before them, its own pull request's footer filled in with the claim's session, its launch head
// and the entry the sentences name, or the newest the claim was given where they name none, and a
// footer for each pull request the task names beside its own, at the head the send read for it. A
// task that says it holds the sentences (RoundNamed), as each the workflow queues for the reviewer
// does, keeps its own; a task of the reviewer that does not say so is given them naming no commit
// and no entry, though its own text ends with words of the same shape: a task the release before
// queued, or an operator's. The relaunch's record, which is no task, gets the contract filled in
// for the head the process was started again at, and no sentences. Intake's own reader of the
// footer is held to the contract in intake (TestTheFooterEachReviewerTaskGivesReadsBackAsItWasFilledIn),
// and the workflow's round to the footer given for each pull request
// (TestTheFooterTheDaemonGivesForEachPullRequestDecidesItsReview).
func TestEachTaskOfTheReviewerIsSentEndingWithTheDaemonsSentences(t *testing.T) {
	t.Parallel()
	const (
		reviewed = "5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c"
		launched = "16973163c4b8a90d2e5f1736a8b0c4d9e2f51637"
		body     = "Continue. Phase: reviewing. Reason: as requested."
		given    = 5
	)
	task := body + reviewround.Sentences(reviewed, 2)
	reviewer := Claim{Role: claim.RoleReviewer, Session: "ses-review", ReviewLaunchHead: launched, GivenEntry: given}
	recorded := "\n\n" + reviewround.LaunchHeadLabel + ": " + launched + "."
	linked := []reviewround.Linked{{Name: "acme/deploy#6990", Head: "6990699069906990699069906990699069906990"}}
	for _, tc := range []struct {
		name      string
		delivery  Delivery
		begins    string
		sentences string
		entry     int64
	}{
		{name: "a reviewer's task with no fact", delivery: Delivery{ID: "outbox:1", Task: task},
			begins: task, sentences: reviewround.Sentences("", 0), entry: given},
		{name: "a reviewer's task that names its round", delivery: Delivery{ID: "outbox:2", Task: task, RoundNamed: true},
			begins: body, sentences: reviewround.Sentences(reviewed, 2), entry: 2},
		{name: "an operator's task to the reviewer", delivery: Delivery{ID: "OPERATORID", Task: "look again"},
			begins: "look again", sentences: reviewround.Sentences("", 0), entry: given},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, comment := range []bool{false, true} {
				for _, pulls := range [][]reviewround.Linked{nil, linked} {
					got, _ := tc.delivery.message(reviewer, pulls, comment)
					want := tc.begins + reviewround.Contract(reviewer.Session, launched, tc.entry, pulls, comment) + recorded + tc.sentences
					if got != want {
						t.Fatalf("the reviewer whose task names %+v beside its own, under a comment review %t, is sent %q, want %q: its task, the contract for its session, its pull requests' heads and entry %d, its head, then the round's sentences",
							pulls, comment, got, want, tc.entry)
					}
				}
			}
		})
	}
	relaunch := Delivery{ID: relaunchTaskID(), Task: "the record"}
	for _, comment := range []bool{false, true} {
		if got, _ := relaunch.message(reviewer, linked, comment); got != "the record"+reviewround.Contract(reviewer.Session, launched, given, linked, comment)+recorded {
			t.Fatalf("the reviewer's relaunch record under a comment review %t is sent %q, want the record, then the contract for the head it was started again at and its linked pull request's, then that head", comment, got)
		}
	}
	if reviewround.Contract(reviewer.Session, launched, given, linked, true) == reviewround.Contract(reviewer.Session, launched, given, linked, false) {
		t.Fatal("the reviewer's round contract is the same whether or not the project's reviewer approves on GitHub, want the comment project's to say its verdict decides")
	}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		delivery Delivery
	}{
		{name: "another role's task", role: claim.RoleImplementer, delivery: Delivery{ID: "outbox:3", Task: task, Phase: phase.Implementing}},
		{name: "a merger's task of another phase", role: claim.RoleMerger, delivery: Delivery{ID: "outbox:4", Task: task, Phase: phase.Verifying}},
		{name: "the relaunch's record to the merger", role: claim.RoleMerger, delivery: Delivery{ID: relaunchTaskID(), Task: "the record"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := tc.delivery.message(Claim{Role: tc.role, Issue: "LEGION-208"}, linked, false); got != tc.delivery.Task {
				t.Fatalf("the %s is sent %q, want its task as it stands", tc.role, got)
			}
		})
	}
	for _, d := range []Delivery{
		{ID: "outbox:5", Task: "Continue. Phase: merging.", Phase: phase.Merging},
		{ID: "outbox:6", Task: "A wake of no phase."},
	} {
		for _, comment := range []bool{false, true} {
			if got, _ := d.message(Claim{Role: claim.RoleMerger, Issue: "LEGION-208"}, nil, comment); got != MergingTask(d.Task, "LEGION-208", comment) || got == d.Task {
				t.Fatalf("the merger is sent %q for the task %q of phase %q under a comment review %t, want the task and then its rules before a merge", got, d.Task, d.Phase, comment)
			}
		}
	}
	if MergingTask("t", "LEGION-208", true) == MergingTask("t", "LEGION-208", false) {
		t.Fatal("the merger's rules before a merge are the same whether or not the project's reviewer approves on GitHub, want the comment project's to ask for no review a base merge asked for")
	}
}
