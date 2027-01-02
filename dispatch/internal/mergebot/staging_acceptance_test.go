package mergebot_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func TestStagingCandidatesRequireOwnerAcceptance(t *testing.T) {
	t.Parallel()
	detail := "Private issue merge evidence"
	binding := workflowstore.NewMissingBinding("")
	binding.Detail = detail
	independent := workflowstore.NewMissingIndependentPass("work", "work", "work", readyPull(1, 1).Head, "")
	independent.Detail = detail
	failed := acceptedIssueResults(independent.FailingName())
	failed.MissingEvidence = []workflowstore.MissingEvidence{independent}
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		for _, row := range []struct {
			name    string
			results mergebot.IssueResults
			reason  mergebot.LeftOutReason
			fact    string
		}{
			{"claim_without_acceptance_evidence", mergebot.IssueResults{Read: true}, mergebot.LeftOutIssueAcceptanceNotPassed, ""},
			{"required_without_pass", mergebot.IssueResults{Read: true, AcceptanceRequired: true,
				MissingEvidence: []workflowstore.MissingEvidence{binding}}, mergebot.LeftOutIssueAcceptanceNotPassed, ""},
			{"required_passed", mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}, "", ""},
			{"unread", mergebot.IssueResults{AcceptanceRequired: true, AcceptancePassed: true}, mergebot.LeftOutFactNotRead, mergebot.LeftOutFactIssueResults},
			{"before_merge_failed", failed, mergebot.LeftOutIssueResultsNotPassed, ""},
		} {
			t.Run(mode+"/"+row.name, func(t *testing.T) {
				pr := readyPull(1, 1)
				in := botInput([]mergewindow.PullRequest{pr}, 1)
				in.Mode = mode
				in.Results[1] = row.results
				group := mergebot.Build(in)
				selected := mergebot.SelectStagingCandidates([]mergebot.Member{{Number: 1, Head: pr.Head}}, group, nil, nil)
				if row.reason == "" {
					if len(group.Members) != 1 || len(group.LeftOut) != 0 || len(selected.Members) != 1 || selected.Members[0].Head != pr.Head {
						t.Fatalf("ready acceptance was not selected: group=%+v selection=%+v", group, selected)
					}
				} else if len(group.Members) != 0 || len(group.LeftOut) != 1 || group.LeftOut[0].Reason != row.reason || group.LeftOut[0].Fact != row.fact || len(selected.Members) != 0 || len(selected.ReadHeads) != 0 {
					t.Fatalf("unready acceptance became a staging candidate: group=%+v selection=%+v; want %s/%s", group, selected, row.reason, row.fact)
				}
			})
		}
	}
}
