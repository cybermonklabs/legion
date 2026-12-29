package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnApprovalStandsWhileTheGateStillRecordsItsVersionApproved(t *testing.T) {
	t.Parallel()
	gate := record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact", LatestVersion: 4}
	approved := classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, 4, record.EventMark{Seq: 10})
	closed := classify.ApplyDesignGateEvent(approved, classify.DesignGateVersion, 5, record.EventMark{})
	approvedLater := classify.ApplyDesignGateEvent(closed, classify.DesignGateApproved, 5, record.EventMark{Seq: 12})
	for _, tc := range []struct {
		name     string
		gate     record.DesignGate
		artifact string
		to       int
		stands   bool
		by       int
	}{
		{name: "the approval of the version the gate holds approved", gate: approved, to: 4, stands: true},
		{name: "a new version closed the gate since", gate: closed, to: 4, stands: true},
		{name: "the person approved the new version", gate: approvedLater, to: 4, by: 5},
		{name: "that later approval", gate: approvedLater, to: 5, stands: true},
		{name: "the person requested changes on the new version", gate: classify.ApplyDesignGateEvent(closed, classify.DesignGateChangesRequested, 5,
			record.EventMark{Seq: 12}), to: 4},
		{name: "an approval of a version the gate never approved", gate: approved, to: 5, by: 4},
		{name: "a gate that records no approval", gate: gate, to: 4},
		{name: "an approval of a document the step no longer records", gate: approved, artifact: "another artifact", to: 4, by: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifact := tc.artifact
			if artifact == "" {
				artifact = gate.ArtifactID
			}
			got := SupersedingApproval(&tc.gate, true, Decision{Kind: record.DecisionDesignApproved, Step: record.DesignStepSpec,
				Artifact: artifact, Version: tc.to})
			by := 0
			if got != nil && got.By != nil {
				by = got.By.Version
			}
			if (got == nil) != tc.stands || by != tc.by {
				t.Fatalf("SupersedingApproval(%#v, an approval of %q at %d) = %+v (by %d), want stands %t, by %d", tc.gate, artifact, tc.to,
					got, by, tc.stands, tc.by)
			}
		})
	}
}

func TestADecisionIsAskedOnlyOfTheGateOfItsOwnStep(t *testing.T) {
	t.Parallel()
	approved := 3
	gateAt := func(step record.DesignStep) *record.DesignGate {
		return &record.DesignGate{Issue: "LEGION-208", Step: step, ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: &approved,
			ApprovedMark: record.EventMark{Seq: 9}}
	}
	review := func(step record.DesignStep) Decision {
		return Decision{Kind: record.DecisionDesignChangesRequested, Step: step, Version: 2, Mark: record.EventMark{Seq: 5}}
	}
	for _, tc := range []struct {
		name       string
		gate       *record.DesignGate
		d          Decision
		superseded *Approval
	}{
		{name: "the gate of the step reviewed", gate: gateAt(record.DesignStepCriteria), d: review(record.DesignStepCriteria),
			superseded: &Approval{Version: 3}},
		{name: "a gate of another step", gate: gateAt(record.DesignStepSpec), d: review(record.DesignStepCriteria)},
		{name: "a gate naming no step, of a review of the spec step", gate: gateAt(""), d: review(record.DesignStepSpec),
			superseded: &Approval{Version: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SupersedingApproval(tc.gate, true, tc.d)
			if (got == nil) != (tc.superseded == nil) || got != nil && (got.By == nil || *got.By != *tc.superseded) {
				t.Fatalf("SupersedingApproval(gate of step %q, review of step %q) = %+v, want by %+v", tc.gate.Step, tc.d.Step, got, tc.superseded)
			}
		})
	}
}

func TestAChangesRequestOnTheVerificationDocumentIsAskedWhereAPersonApprovesIt(t *testing.T) {
	t.Parallel()
	approved := 3
	gates := map[record.DesignStep]record.DesignGate{record.DesignStepCriteria: {Issue: "LEGION-208",
		Step: record.DesignStepCriteria, ArtifactID: "verification-208", LatestVersion: 3, ApprovedVersion: &approved,
		ApprovedMark: record.EventMark{Seq: 9}}}
	review := Decision{Kind: record.DecisionDesignChangesRequested, Version: 2, Mark: record.EventMark{Seq: 5}}
	ref := stepRef("LEGION-208", record.DesignStepCriteria)
	for _, tc := range []struct {
		name       string
		steps      []record.DesignStep
		superseded bool
	}{
		{name: "a deployment that gates criteria", steps: []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria},
			superseded: true},
		{name: "a deployment that gates spec and not criteria", steps: []record.DesignStep{record.DesignStepSpec}, superseded: true},
		{name: "a deployment that gates neither", steps: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RefSuperseded(gates, tc.steps, "LEGION-208", ref, review)
			if (got != nil) != tc.superseded {
				t.Fatalf("RefSuperseded(criteria gate approved at 3, steps %v, a changes request of version 2) = %+v, want superseded %t",
					tc.steps, got, tc.superseded)
			}
		})
	}
}
