package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A plan-not-taken notice names each plan version by the dispatch:// link to its document, beside
// the artifact id that register_plan takes: each row of not_taken carries document, the reference
// register_plan read that version against and the store keeps with it (record.PlanVersion.Document;
// api's registerPlan says why that reference), dispatch://<issue>/artifact/<slug>, and where the
// first step runs an owner's version, runs_document is that version's reference. A version an
// earlier release stored kept no reference, so its row carries its artifact and no document, and
// so does runs where the version it runs is such a one. Both builders are read, the notice of an
// earlier owner's plan (PlanNotTakenNotice) and the notice of a group that runs the default steps
// (GroupPlanNotTakenNotice); the default steps name no document, so a notice whose first step runs
// them carries no runs_document. The fault caught is a link built from the artifact id, which
// Dispatch's server resolves to nothing, a link a version that kept no reference is given anyway,
// and no link.
func TestAPlanNotTakenNoticeLinksEachVersionItNames(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	passed := []record.PlanVersion{
		{Issue: issue, Generation: 1, Version: 1, ArtifactID: "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect", Document: "dispatch://LEGION-209/artifact/plan-md"},
		{Issue: issue, Generation: 2, Version: 3, ArtifactID: "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-210-architect", Document: "dispatch://LEGION-209/artifact/rollout-plan-md"},
		{Issue: issue, Generation: 3, Version: 2, ArtifactID: "9d4a3f6b-5e0a-4b8d-8fb4-6a7b8c9d0e13", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-211-architect"},
	}
	// documents is the document each version of passed is named by, in its order: "" for the
	// version an earlier release stored.
	documents := []string{"dispatch://LEGION-209/artifact/plan-md", "dispatch://LEGION-209/artifact/rollout-plan-md", ""}
	owners := record.PlanVersion{Issue: issue, Generation: 4, Version: 2, ArtifactID: "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91",
		Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-209-architect", Document: "dispatch://LEGION-209/artifact/owners-plan-md"}
	unlinked := owners
	unlinked.Document = ""
	group := record.Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Plan: "default"}
	for _, tc := range []struct {
		name   string
		notice texts.PlanNotTakenRecord
		// runs is the artifact of the owner's version the first step runs, "" for the default
		// steps, and runsDocument the link it is named by.
		runs, runsDocument string
	}{
		{name: "an earlier owner's plan, the first step running the owner's version", notice: PlanNotTakenNotice(issue, passed, owners),
			runs: owners.ArtifactID, runsDocument: "dispatch://LEGION-209/artifact/owners-plan-md"},
		{name: "an earlier owner's plan, the first step running an owner's version an earlier release stored",
			notice: PlanNotTakenNotice(issue, passed, unlinked), runs: unlinked.ArtifactID},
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
				if row.Document != documents[i] {
					t.Errorf("not_taken[%d].document = %q, want %q, the reference register_plan read that version against (none where the store kept none)",
						i, row.Document, documents[i])
				}
			}
			if tc.notice.RunsArtifact != tc.runs {
				t.Fatalf("runs_artifact = %q, want %q", tc.notice.RunsArtifact, tc.runs)
			}
			if tc.notice.RunsDocument != tc.runsDocument {
				t.Errorf("runs_document = %q, want %q, the reference of the version of runs_artifact %q (none for the default steps, or where the store kept none)",
					tc.notice.RunsDocument, tc.runsDocument, tc.notice.RunsArtifact)
			}
		})
	}
}
