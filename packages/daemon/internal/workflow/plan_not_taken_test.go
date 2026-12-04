package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A plan-not-taken notice names each plan version by the dispatch:// link to its document, beside
// the artifact id that register_plan takes (dispatch://INFRA-3686 R2): each row of not_taken
// carries document, dispatch://<the notice's issue>/artifact/<that row's artifact>, and where the
// first step runs an owner's version, runs_document is the link of runs_artifact. A plan is a
// document of the issue it is given for (register_plan refuses another issue's,
// ARTIFACT_NOT_ON_ISSUE), so the link names the notice's issue. Both builders are read, the notice
// of an earlier owner's plan (PlanNotTakenNotice) and the notice of a group that runs the default
// steps (GroupPlanNotTakenNotice); the default steps name no document, so a notice whose first step
// runs them carries no runs_document. The fault caught is a link built as the bare artifact id, or
// no link.
func TestAPlanNotTakenNoticeLinksEachVersionItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	passed := []record.PlanVersion{
		{Issue: issue, Generation: 1, Version: 1, ArtifactID: "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect"},
		{Issue: issue, Generation: 2, Version: 3, ArtifactID: "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-210-architect"},
	}
	owners := record.PlanVersion{Issue: issue, Generation: 2, Version: 2, ArtifactID: "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91",
		Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-209-architect"}
	group := record.Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Plan: "default"}
	for _, tc := range []struct {
		name   string
		notice texts.PlanNotTakenRecord
		// runs is the artifact of the owner's version the first step runs, "" for the default steps.
		runs string
	}{
		{name: "an earlier owner's plan, the first step running the owner's version", notice: PlanNotTakenNotice(issue, passed, owners),
			runs: owners.ArtifactID},
		{name: "an earlier owner's plan, the first step running the default steps",
			notice: PlanNotTakenNotice(issue, passed, record.PlanVersion{Issue: issue, Source: record.PlanSourceDefault})},
		{name: "a plan of an issue whose group runs the default steps", notice: GroupPlanNotTakenNotice(issue, group, passed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.notice.Issue != issue || len(tc.notice.NotTaken) != len(passed) {
				t.Fatalf("the notice is of %q and names %d versions (%+v), want the %d versions passed over on %s", tc.notice.Issue,
					len(tc.notice.NotTaken), tc.notice.NotTaken, len(passed), issue)
			}
			for i, row := range tc.notice.NotTaken {
				if row.Artifact != passed[i].ArtifactID {
					t.Errorf("not_taken[%d].artifact = %q, want %q, the id register_plan takes", i, row.Artifact, passed[i].ArtifactID)
				}
				if want := "dispatch://" + tc.notice.Issue + "/artifact/" + row.Artifact; row.Document != want {
					t.Errorf("not_taken[%d].document = %q, want %q, the link to that version's document on the notice's issue", i, row.Document, want)
				}
			}
			if tc.notice.RunsArtifact != tc.runs {
				t.Fatalf("runs_artifact = %q, want %q", tc.notice.RunsArtifact, tc.runs)
			}
			want := ""
			if tc.runs != "" {
				want = "dispatch://" + tc.notice.Issue + "/artifact/" + tc.notice.RunsArtifact
			}
			if tc.notice.RunsDocument != want {
				t.Errorf("runs_document = %q, want %q, the link of runs_artifact %q (none for the default steps)", tc.notice.RunsDocument, want,
					tc.notice.RunsArtifact)
			}
		})
	}
}
