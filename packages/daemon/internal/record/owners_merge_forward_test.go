package record_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The record holds a merge forward asked of the owner that has not ended while the issue is in the
// workflow and held by nothing (Issue.ActiveInWorkflow), its pull request is open and holds an ask
// that has not landed and was not withdrawn (PullRequest.MergeForwardOpen), and the ask reached the
// owner's claim (MergeForward.Agent), which reads no phases row, so no role name of the
// implementation step decides it. Each end of the ask answers false: the landing, the withdrawal,
// the clear of the ask, the close and the merge of the pull request, no pull request, a hold, a
// stopped task and the issue's leave. The controls: an ask of a fresh implementer's claim, and one
// that reached no claim. OwnerActsForMerge reads that predicate with the owner supplied by its
// caller.
func TestTheRecordHoldsAMergeForwardAskedOfTheOwnerUntilItEnds(t *testing.T) {
	t.Parallel()
	issue := issueFixture("LEGION-330")
	issue.Phase = phase.Reviewing
	owner, err := OwnerClaim(issue)
	if err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := claim.NewToken(project, issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	askedOf := func(agent claim.Token) *PullRequest {
		return &PullRequest{Issue: issue.Key, State: PullRequestOpen, HeadSHA: "c0de", MergeForward: &MergeForward{
			Head: "c0de", Base: "main", Phase: phase.Reviewing, Agent: agent, Why: ConflictCheckNotGreen}}
	}
	landed, withdrawn, cleared, closed, merged := askedOf(owner), askedOf(owner), askedOf(owner), askedOf(owner), askedOf(owner)
	landed.MergeForward.Landed = "d00d"
	withdrawn.MergeForward.Withdrawn = true
	cleared.MergeForward = nil
	closed.State = PullRequestClosed
	merged.State = PullRequestMerged
	held, stopped, left := issue, issue, issue
	held.Phase, held.Hold = phase.Held, &Hold{From: phase.Reviewing, Reason: HoldEscalated}
	stopped.Phase, stopped.Hold = phase.Held, &Hold{From: phase.Reviewing, Reason: HoldTaskStopped}
	left.Phase, left.Status = phase.Done, "done"
	for _, tc := range []struct {
		name  string
		issue Issue
		pr    *PullRequest
		want  bool
	}{
		{"open ask of the owner", issue, askedOf(owner), true},
		{"landed", issue, landed, false},
		{"withdrawn", issue, withdrawn, false},
		{"cleared", issue, cleared, false},
		{"closed", issue, closed, false},
		{"merged", issue, merged, false},
		{"no PR", issue, nil, false},
		{"held", held, askedOf(owner), false},
		{"stopped", stopped, askedOf(owner), false},
		{"left workflow", left, askedOf(owner), false},
		{"fresh implementer", issue, askedOf(fresh), false},
		{"no asked claim", issue, askedOf(""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := OwnerActsForMerge(tc.issue, tc.pr, owner); got != tc.want {
				t.Fatalf("OwnerActsForMerge = %t, want %t", got, tc.want)
			}
		})
	}
}
