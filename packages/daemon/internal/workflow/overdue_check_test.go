package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestOverdueChecksUseTheExactMergeAndCountedVerdict(t *testing.T) {
	t.Parallel()
	const repo, commit = "acme/widgets", "a111111111111111111111111111111111111111"
	pull := dispatch.WorkflowPull{Repository: repo, Base: "main", Merge: commit}
	basis := dispatch.CheckBasis{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: commit}
	check := func(id, when, answer, reason string, basis dispatch.CheckBasis) dispatch.CheckBlock {
		return dispatch.CheckBlock{BlockID: id, When: when, ComparedWith: []dispatch.CheckBasis{basis},
			PassStands: dispatch.PassStands{Answer: answer, Reason: reason}}
	}
	wrongRepo, wrongCommit := basis, basis
	wrongRepo.Repo, wrongCommit.MergeCommit = "acme/other", "b222222222222222222222222222222222222222"
	checks := []dispatch.CheckBlock{
		check("missing", dispatch.CheckAfterMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult, basis),
		check("failed", dispatch.CheckDefaultBranch, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, basis),
		check("conflict", dispatch.CheckAfterMerge, dispatch.PassStandsUnknown, dispatch.PassStandsReasonPassAndFail, basis),
		check("unread", dispatch.CheckAfterMerge, dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed, basis),
		check("passed", dispatch.CheckAfterMerge, dispatch.PassStandsYes, "", basis),
		check("before", dispatch.CheckBeforeMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, basis),
		check("other-repo", dispatch.CheckAfterMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, wrongRepo),
		check("other-commit", dispatch.CheckAfterMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail, wrongCommit),
	}
	want := []string{"missing", "failed", "conflict"}
	if got := UnpassedChecksOfMerge(new(repo), checks, pull); !slices.Equal(got, want) {
		t.Fatalf("the eligible checks of the exact merge were %v, want %v", got, want)
	}
}
