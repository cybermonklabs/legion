package record

import (
	"slices"
	"testing"
)

// The documents a tree's implementation waits on are the ones `gates.design` names, and the
// root's Verification document beside a spec the project requires, once the root has one (a
// criteria row); a project that names none requires nothing, whatever rows the root holds. The
// tree may implement once a person approved a version of each required document. A row of a
// document whose versions are drafts alone is no approval, and a required document the record has
// no row of is not approved either.
func TestTheRequiredStepsAreTheConfiguredOnesAndTheRootsCriteriaBesideItsSpec(t *testing.T) {
	approved := func(step DesignStep, version int) DesignApproval {
		return DesignApproval{Issue: "LEGION-100", Step: step, ArtifactID: "doc-" + string(step), ApprovedVersion: new(version)}
	}
	drafted := func(step DesignStep) DesignApproval {
		return DesignApproval{Issue: "LEGION-100", Step: step, ArtifactID: "doc-" + string(step)}
	}
	rows := func(approvals ...DesignApproval) map[DesignStep]DesignApproval {
		held := map[DesignStep]DesignApproval{}
		for _, approval := range approvals {
			held[approval.Step] = approval
		}
		return held
	}
	specOnly, criteriaOnly, both := []DesignStep{DesignStepSpec}, []DesignStep{DesignStepCriteria}, []DesignStep{DesignStepCriteria, DesignStepSpec}
	for _, tc := range []struct {
		name       string
		configured []DesignStep
		rows       map[DesignStep]DesignApproval
		required   []DesignStep
		approved   bool
	}{
		{name: "none configured, nothing held", configured: []DesignStep{}, rows: rows(), required: []DesignStep{}, approved: true},
		{name: "none configured, both drafted", configured: []DesignStep{}, rows: rows(drafted(DesignStepSpec), drafted(DesignStepCriteria)),
			required: []DesignStep{}, approved: true},
		{name: "spec configured, no row read yet", configured: specOnly, rows: rows(), required: specOnly},
		{name: "spec configured, its draft alone", configured: specOnly, rows: rows(drafted(DesignStepSpec)), required: specOnly},
		{name: "spec configured and approved, no criteria row", configured: specOnly, rows: rows(approved(DesignStepSpec, 3)),
			required: specOnly, approved: true},
		{name: "spec configured and approved, a criteria row drafted", configured: specOnly,
			rows: rows(approved(DesignStepSpec, 3), drafted(DesignStepCriteria)), required: []DesignStep{DesignStepSpec, DesignStepCriteria}},
		{name: "spec configured, both approved", configured: specOnly,
			rows: rows(approved(DesignStepSpec, 3), approved(DesignStepCriteria, 2)), required: []DesignStep{DesignStepSpec, DesignStepCriteria},
			approved: true},
		{name: "criteria configured alone, the spec drafted", configured: criteriaOnly,
			rows: rows(drafted(DesignStepSpec), approved(DesignStepCriteria, 2)), required: criteriaOnly, approved: true},
		{name: "both configured, the criteria drafted", configured: both,
			rows: rows(approved(DesignStepSpec, 3), drafted(DesignStepCriteria)), required: both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spare := append(slices.Clone(tc.configured), "spare")
			configured := spare[:len(tc.configured)]
			if got := RequiredSteps(configured, tc.rows); !slices.Equal(got, tc.required) {
				t.Errorf("RequiredSteps = %v, want %v", got, tc.required)
			}
			if spare[len(configured)] != "spare" {
				t.Errorf("RequiredSteps wrote %q into the configured list's spare capacity", spare[len(configured)])
			}
			if got := Approved(configured, tc.rows); got != tc.approved {
				t.Errorf("Approved = %t, want %t", got, tc.approved)
			}
		})
	}
}
