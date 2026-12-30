package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review app approved headOne on the task's own pull request and completed; that pull request is
// now at headTwo on main. While the approval's own read of the pair waits for Dispatch, the round
// waits, tells no one and does not set its report aside. On Dispatch's answer that headTwo only merges
// main into headOne, the approval counts at headTwo. Any other answer, no read, another kind of read, a
// person's approval, a linked pull request's approval, an approval submitted on a linked pull request
// at headOne and copied to the task's round, or one that names no pull request it was submitted on is
// stuck on an approval of other code as before.
func TestAnApprovalOfAnEarlierHeadWaitsForDispatchAndCountsOnItsYes(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	carries := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &yes, ConflictMerges: []string{}}
	other := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &no, ConflictMerges: []string{}}
	unread := dispatch.ForwardMergeAnswer{From: headOne, To: headTwo, Reason: "the worker failed"}
	read := func(id string, carry bool, answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: id, Task: "a", Repo: "sjawhar/legion", Number: 42,
			BaseBranch: "main", From: headOne, Head: headTwo, Carry: carry}, Answer: answer}
	}
	approval := record.ApprovalReadPrefix + "read-1"
	for _, tc := range []struct {
		name     string
		read     *record.ForwardRead
		person   bool
		reviewed string
		linked   bool
		on       *record.StepPullRequest
		outcome  roundOutcome
	}{
		{name: "the approval's read of the pair asked and not answered: the round waits", read: read(approval, true, nil), outcome: roundOpen},
		{name: "Dispatch answered that headTwo only merges main into headOne: the approval counts", read: read(approval, true, &carries), outcome: roundApproved},
		{name: "Dispatch answered that headTwo adds other commits", read: read(approval, true, &other), outcome: roundStuck},
		{name: "Dispatch could not read the pair", read: read(approval, true, &unread), outcome: roundStuck},
		{name: "control: no read", outcome: roundStuck},
		{name: "an attestation's read of the pair asked and not answered", read: read("read-1", true, nil), outcome: roundStuck},
		{name: "a merging read of the pair asked and not answered", read: read(approval, false, nil), outcome: roundStuck},
		{name: "a person's approval with a read asked and not answered", read: read(approval, true, nil), person: true, outcome: roundStuck},
		{name: "a person's approval of headOne, completed at headOne, with Dispatch's yes", read: read(approval, true, &carries),
			person: true, reviewed: headOne, outcome: roundStuck},
		{name: "a linked pull request's approval with Dispatch's yes", read: read(approval, true, &carries), linked: true, outcome: roundStuck},
		{name: "an approval submitted on a linked pull request at headOne, with Dispatch's yes on the task's", read: read(approval, true, &carries),
			on: &record.StepPullRequest{Repo: "sjawhar/legion", Number: 43}, outcome: roundStuck},
		{name: "an approval submitted on a linked pull request at headOne, with the approval's read asked and not answered",
			read: read(approval, true, nil), on: &record.StepPullRequest{Repo: "sjawhar/legion", Number: 43}, outcome: roundStuck},
		{name: "an approval that names no pull request it was submitted on, with Dispatch's yes", read: read(approval, true, &carries),
			on: &record.StepPullRequest{}, outcome: roundStuck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			engine := testEngine(config.DesignGateRootIssues, nil)
			on := &record.StepPullRequest{Repo: "sjawhar/legion", Number: 42}
			switch {
			case tc.on != nil && *tc.on == (record.StepPullRequest{}):
				on = nil
			case tc.on != nil:
				on = tc.on
			}
			row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headTwo,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: tc.person, SubmittedOn: on}}
			if tc.reviewed != "" {
				row.HandoffCommit = tc.reviewed
			}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "sjawhar/legion", Number: 42,
				Base: "main", HeadSHA: headTwo, MergeState: record.MergeStateClean, ForwardRead: tc.read}
			r := engine.pullRound(phase.Reviewing, row, &pr, !tc.linked)
			if r.outcome != tc.outcome {
				t.Fatalf("the round is %+v, want outcome %d", r, tc.outcome)
			}
			if r.outcome == roundStuck && r.cause != stuckApprovedOtherCode {
				t.Fatalf("the round is stuck with cause %d, want it stuck on an approval of other code", r.cause)
			}
			if r.outcome == roundOpen && r.invalidatesReport() {
				t.Fatalf("the round %+v waits for Dispatch but sets the reviewer's report aside, which restarts a joined review", r)
			}
		})
	}
}

// In a join, the reviewer's step reads at the head where its approval stands: the head it names, or the
// pull request's head where Dispatch's answer carries it there or the round waits for that answer. A
// step read at the approved commit alone would count as stale and start the join again.
func TestAJoinedReviewerStepReadsAtTheHeadItsApprovalStandsAt(t *testing.T) {
	t.Parallel()
	row := record.PhaseRow{Role: claim.RoleReviewer, Decision: &record.ReviewDecision{State: "approved", Head: headOne}}
	if got := (joinedStep{row: row, review: roundApproved, standsAt: headTwo}).head(); got != headTwo {
		t.Errorf("the head of a joined reviewer step whose approval stands at %s = %s, want %s", headTwo, got, headTwo)
	}
	if got := (joinedStep{row: row, review: roundApproved}).head(); got != headOne {
		t.Errorf("control: the head of a joined reviewer step that stands at the head it names = %s, want %s", got, headOne)
	}
}

// The review app approved headOne on the task's own pull request and completed; that pull request is
// now at headTwo, and the approval's own read of the pair waits for Dispatch. A linked pull request's
// round is stuck on GitHub's merge state, which holds a review request open. The round tells that
// linked pull request's wait and still waits for the answer: it does not set the reviewer's report
// aside, so a join reads the reviewer's step at headTwo and does not start it again before Dispatch
// answers.
func TestALinkedPullRequestStuckOnItsMergeStateKeepsTheApprovalsWaitForDispatch(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	own := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "sjawhar/legion", Number: 42,
		Base: "main", HeadSHA: headTwo, MergeState: record.MergeStateClean,
		ForwardRead: &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: record.ApprovalReadPrefix + "read-1", Task: "a",
			Repo: "sjawhar/legion", Number: 42, BaseBranch: "main", From: headOne, Head: headTwo, Carry: true}}}
	readAt := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	linked := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: deployLink.Repo, Number: deployLink.Number,
		Linked: true, HeadSHA: reviewLinkedHead, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked,
		ReviewsRequested: new(1), HeadChecks: record.HeadChecksConcluded, StateReadAt: readAt, EvidenceReadAt: readAt,
		CheckRuns:      []record.AttemptRun{{Name: "tests", ID: 1, Head: reviewLinkedHead}},
		ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewLinkedHead}}
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headTwo,
		Decision: &record.ReviewDecision{State: "approved", Head: headOne, SubmittedOn: &record.StepPullRequest{Repo: own.Repo, Number: own.Number}}}
	for _, tc := range []struct {
		name   string
		others []record.PullRequest
		stuck  bool
	}{
		{name: "control: the task's own pull request alone"},
		{name: "a linked pull request stuck on a review request", others: []record.PullRequest{linked}, stuck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := engine.reviewRound(phase.Reviewing, row, roundPulls{own: &own, others: tc.others})
			if stuck := r.outcome == roundStuck && r.cause == stuckMergeState && r.other != nil; stuck != tc.stuck {
				t.Fatalf("setup: the round is %+v, want it stuck on the linked pull request's merge state: %t", r, tc.stuck)
			}
			if !r.forwardPending || r.invalidated {
				t.Errorf("the round is %+v, want it still waiting for Dispatch's answer with the reviewer's report kept: a join that reads it otherwise starts the reviewer again before the answer", r)
			}
		})
	}
}

// The review app's approval of a head two pull requests share decides the task's round whichever of
// them it was submitted on, and the round's decision names the one that received it: the task's own
// pull request #42, or the linked #43, from which it was copied. Only the first carries to a later head.
func TestTheRoundsDecisionNamesThePullRequestItsApprovalWasSubmittedOn(t *testing.T) {
	t.Parallel()
	shared := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	for _, tc := range []struct {
		name string
		on   intake.PullRequestLink
	}{
		{name: "the approval submitted on the task's own pull request", on: intake.PullRequestLink{Repo: "sjawhar/legion", Number: 42}},
		{name: "the approval submitted on the linked pull request at the same head", on: shared},
	} {
		on := tc.on
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, _, apply, root := reviewingWithLink(t)
			mustSpend(t, "the link of #43", apply("link-43", linkEvent(t, pool, root.Key, "", 3, deployLink, shared)))
			read := linkRead(root.Key, shared.Repo, shared.Number, record.PullRequestOpen, "legion/LEGION-208")
			read.HeadSHA, read.Base = headOne, "legion/LEGION-208-ci-base"
			mustSpend(t, "the read of #43", apply("read-43", read))
			cleanMergeState(t, pool, shared.Repo, shared.Number)
			mustSpend(t, "the approval on "+prName(on.Repo, on.Number), apply("approve", reviewerReview(on.Repo, on.Number, headOne, "approved", 3)))
			d := reviewerRow(t, pool).Decision
			if d == nil || d.State != "approved" || d.Head != headOne {
				t.Fatalf("setup: the round's decision = %+v, want the approval of %s", d, headOne)
			}
			if want := (record.StepPullRequest{Repo: on.Repo, Number: on.Number}); d.SubmittedOn == nil || *d.SubmittedOn != want {
				t.Errorf("the round's decision names %+v as the pull request its approval was submitted on, want %+v", d.SubmittedOn, want)
			}
		})
	}
}
