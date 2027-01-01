package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestASessionsDoneOfAVerifyingIssueStandsOnceItsUnmergedHeadReasonIsWithdrawn states what the
// withdrawal of an unmerged_head reason is for. While a merged change carries such a reason, a
// session's done of the issue in verifying is set back (engine_dispatch.go reads
// record.CarriedUnmergedHeads). Once the pull request of the reason's commit closed without a merge,
// the owning architect withdraws the reason, and the next session's done takes the issue out of
// the workflow. The pull request's state is Dispatch's, which the daemon's own row, still open,
// lags. The control keeps the same closed pull request and withdraws nothing: the done is taken
// and set back, so the check can fail. A pull request still open refuses the withdrawal, and the
// done is set back too.
func TestASessionsDoneOfAVerifyingIssueStandsOnceItsUnmergedHeadReasonIsWithdrawn(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	architect, err := claim.NewToken(project, waitRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", waitRoot, err)
	}
	for _, tc := range []struct {
		name     string
		shown    string
		withdraw bool
		refusal  string
		out      bool
	}{
		{name: "closed without a merge, the reason withdrawn", shown: "closed", withdraw: true, out: true},
		{name: "closed without a merge, the reason kept: the control", shown: "closed"},
		{name: "still open, the withdrawal refused", shown: "open", withdraw: true, refusal: "DEFECT_HEAD_NOT_MERGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := mergedChildWithPassingChecks(t)
			number := waitChildNumber + 1
			seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: number,
				Branch: "legion/" + waitChild + "-again", Base: "main", HeadSHA: headThree, Failing: []string{}})
			var id int64
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				var err error
				if id, err = records.PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration,
					Kind: record.DefectKindUnmergedHead, CarriedBy: waitGeneration, Head: headThree, UnmergedTask: "default",
					Text: "task default passed at " + headThree + ", which no merged head holds", ReportedAt: waitMergedAt}); err != nil {
					return err
				}
				return records.MergeDefects(t.Context(), tx, waitChild, waitGeneration, waitMergedAt)
			})
			if tc.withdraw {
				work := &dispatch.WorkflowSnapshot{Issue: waitChild, PullRequests: []dispatch.WorkflowPull{
					{Repository: waitRepo, Number: number, Head: headThree, State: tc.shown, Base: "main"}}}
				result := rig.fact(intake.DefectWithdrawal{Issue: waitChild, Defect: id, By: architect, Work: work,
					Reason: "The pull request of this commit was closed on purpose: its work is not wanted."})
				switch {
				case tc.refusal == "" && (result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectWithdrawn):
					t.Fatalf("the withdrawal of reason %d answered %+v (refusal %+v), want it withdrawn", id, result, result.Refusal)
				case tc.refusal != "" && (result.Refusal == nil || result.Refusal.Code != tc.refusal):
					t.Fatalf("the withdrawal of reason %d answered %+v (refusal %+v), want refusal %s", id, result, result.Refusal, tc.refusal)
				}
			}
			done := sessionStatusOfChild(rig, "done", "session-stranger")
			mustTake(t, "the session's done", rig.fact(done))
			child := rig.issue(waitChild)
			if out := child.Phase == phase.Done && child.Status == record.DoneStatus; out != tc.out {
				t.Fatalf("after the session's done %s stands at %s with status %s, Dispatch's %s; want it out of the workflow: %t",
					waitChild, child.Phase, child.Status, child.DispatchStatus, tc.out)
			}
			if !tc.out {
				rig.stands(waitChild, phase.Verifying, "testing")
				if child.DispatchStatus != record.DoneStatus || child.LastDispatchSeq != done.Seq {
					t.Fatalf("%s records Dispatch's status %s at event %d, want the session's done at event %d kept as Dispatch's while the reason sets it back",
						waitChild, child.DispatchStatus, child.LastDispatchSeq, done.Seq)
				}
			}
		})
	}
}
