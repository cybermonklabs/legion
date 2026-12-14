package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's approval stands while the record's approval of its step (record.DesignApproval)
// holds the approval's document and its approved version is the approval's (SupersedingApproval's
// own rule for an approval), and no longer once the person approves a later version, which
// replaces it. A new draft or a changes request moves no approved version, so it leaves the row,
// and the approval, as they stood. An approval of a version the record never approved names no
// approval at all, and neither does one of a document the step no longer records. Where it no
// longer stands the answer names the approval the record holds in its place, and none where the
// record holds none. An approval asked of no record stands: nothing in the record can be the
// person's later word.
func TestAnApprovalStandsWhileTheRecordStillHoldsItsVersionApproved(t *testing.T) {
	t.Parallel()
	row := func(approved int, seq int64) *record.DesignApproval {
		cached := &record.DesignApproval{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact"}
		if approved > 0 {
			cached.ApprovedVersion, cached.ApprovedMark = &approved, record.EventMark{Seq: seq}
		}
		return cached
	}
	approved, approvedLater := row(4, 10), row(5, 12)
	for _, tc := range []struct {
		name     string
		approval *record.DesignApproval
		artifact string
		to       int
		stands   bool
		// by is the version the answer names in the approval's place, 0 for none.
		by int
	}{
		{name: "the approval of the version the record holds approved", approval: approved, to: 4, stands: true},
		{name: "the person approved a later version", approval: approvedLater, to: 4, by: 5},
		{name: "that later approval", approval: approvedLater, to: 5, stands: true},
		{name: "an approval of a version the record never approved", approval: approved, to: 5, by: 4},
		{name: "a record that holds no approval", approval: row(0, 0), to: 4},
		{name: "an approval of a document the step no longer records", approval: approved, artifact: "another artifact", to: 4, by: 4},
		{name: "no record of the step", to: 4, stands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact := tc.artifact
			if artifact == "" {
				artifact = "artifact"
			}
			got := SupersedingApproval(tc.approval, Decision{Kind: record.DecisionDesignApproved, Step: record.DesignStepSpec,
				Artifact: artifact, Version: tc.to})
			by := 0
			if got != nil && got.By != nil {
				by = got.By.Version
			}
			if (got == nil) != tc.stands || by != tc.by {
				t.Fatalf("SupersedingApproval(%#v, an approval of %q at %d) = %+v (by %d), want stands %t, by %d", tc.approval, artifact, tc.to,
					got, by, tc.stands, tc.by)
			}
		})
	}
}

// SupersedingApproval asks the record's approval it is handed only when that approval is of the
// step the review is of (Decision.Step). A person's changes request on the criteria
// (Verification) document, answered by an approval of a later version, is superseded by that
// approval where the record is the criteria step's. The same approval of another step is no word
// of the person's on the document reviewed: the review stands, as it does where the issue holds no
// approval of its step at all. A step and a record naming none are the spec step's, as the record
// reads them (record.DesignStep.OrSpec).
func TestADecisionIsAskedOnlyOfTheApprovalOfItsOwnStep(t *testing.T) {
	t.Parallel()
	approved := 3
	approvalAt := func(step record.DesignStep) *record.DesignApproval {
		return &record.DesignApproval{Issue: "LEGION-208", Step: step, ArtifactID: "artifact-208", ApprovedVersion: &approved,
			ApprovedMark: record.EventMark{Seq: 9}}
	}
	review := func(step record.DesignStep) Decision {
		return Decision{Kind: record.DecisionDesignChangesRequested, Step: step, Version: 2, Mark: record.EventMark{Seq: 5}}
	}
	for _, tc := range []struct {
		name       string
		approval   *record.DesignApproval
		d          Decision
		superseded *Approval
	}{
		{name: "the approval of the step reviewed", approval: approvalAt(record.DesignStepCriteria), d: review(record.DesignStepCriteria),
			superseded: &Approval{Version: 3}},
		{name: "an approval of another step", approval: approvalAt(record.DesignStepSpec), d: review(record.DesignStepCriteria)},
		{name: "an approval naming no step, of a review of the spec step", approval: approvalAt(""), d: review(record.DesignStepSpec),
			superseded: &Approval{Version: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SupersedingApproval(tc.approval, tc.d)
			if (got == nil) != (tc.superseded == nil) || got != nil && (got.By == nil || *got.By != *tc.superseded) {
				t.Fatalf("SupersedingApproval(approval of step %q, review of step %q) = %+v, want by %+v", tc.approval.Step, tc.d.Step, got, tc.superseded)
			}
		})
	}
}

// A person's changes request on a root's Verification document, held by its Dispatch reference,
// is asked of the record's approval of the criteria step, the step that reference names
// (RefSuperseded). An approval of a later version answers the request, so neither a kept decision
// nor a queued notice tells the architect a request the person has since approved. A request of
// the approved version that Dispatch recorded after the approval stands, and so does a request on
// the spec, whose step the record holds no approval of.
func TestAChangesRequestOnTheVerificationDocumentIsAskedOfItsStepsApproval(t *testing.T) {
	t.Parallel()
	approved := 3
	approvals := map[record.DesignStep]record.DesignApproval{record.DesignStepCriteria: {Issue: "LEGION-208",
		Step: record.DesignStepCriteria, ArtifactID: "verification-208", ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 9}}}
	for _, tc := range []struct {
		name       string
		ref        string
		review     Decision
		superseded bool
	}{
		{name: "a request on the Verification document of an earlier version", ref: stepRef("LEGION-208", record.DesignStepCriteria),
			review: Decision{Kind: record.DecisionDesignChangesRequested, Version: 2, Mark: record.EventMark{Seq: 5}}, superseded: true},
		{name: "a request on the Verification document of the approved version, after the approval", ref: stepRef("LEGION-208", record.DesignStepCriteria),
			review: Decision{Kind: record.DecisionDesignChangesRequested, Version: 3, Mark: record.EventMark{Seq: 10}}},
		{name: "a request on the spec", ref: stepRef("LEGION-208", record.DesignStepSpec),
			review: Decision{Kind: record.DecisionDesignChangesRequested, Version: 2, Mark: record.EventMark{Seq: 5}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RefSuperseded(approvals, "LEGION-208", tc.ref, tc.review)
			if (got != nil) != tc.superseded {
				t.Fatalf("RefSuperseded(criteria approved at 3, %s, a changes request of version %d) = %+v, want superseded %t",
					tc.ref, tc.review.Version, got, tc.superseded)
			}
		})
	}
}
