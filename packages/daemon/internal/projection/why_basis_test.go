package projection

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The design gate's sentence of `why` says that the root waits for a person's approval of each
// gated step's document, which is untrue of a step on an ancestor's approval (dispatch://INFRA-3320,
// R1 and R2). Where the root of a shut tree holds such a step, each step the tree is gated on is
// named with its own state: a step open on an ancestor's approval names that approval and no
// person's approval of the root's document, and a step that waits on the ancestor's approval
// request names that request. A Verification document the root registered under a deployment that
// gates the spec alone is one of those steps (record.TreeSteps), whichever of the two stands on a
// basis. A tree whose root holds neither reads the table's sentence, as before.
func TestTheDesignGateWhyGivesAStepOnAnAncestorsApprovalItsOwnWords(t *testing.T) {
	basis := record.GateBasis{Issue: "LEGION-90", ArtifactID: "artifact-90", Version: 5, Approval: record.EventMark{Seq: 40, At: projectedAt},
		Approver: "user:alice", RegisteredAt: projectedAt}
	pending := record.PendOnBasis(record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepSpec, ArtifactID: "artifact-LEGION-100", LatestVersion: 2},
		basis, "ask-90")
	open := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepSpec, ArtifactID: "artifact-LEGION-100", LatestVersion: 2}, basis)
	criteria := record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", LatestVersion: 3}
	pendingCriteria := record.PendOnBasis(criteria, record.GateBasis{Issue: "LEGION-90", ArtifactID: "artifact-90-checks", Version: 4,
		RegisteredAt: projectedAt}, "ask-91")
	approvedSpec := record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepSpec, ArtifactID: "artifact-LEGION-100", LatestVersion: 2,
		ApprovedVersion: new(2), ApprovedMark: record.EventMark{Seq: 30, At: projectedAt}}
	specAlone := []record.DesignStep{record.DesignStepSpec}
	const shut = "The design gate of its tree stands shut, and the daemon starts no issue of that tree until it opens."
	for _, tc := range []struct {
		name  string
		steps []record.DesignStep
		gates map[record.DesignStep]record.DesignGate
		want  string
	}{
		{"a spec step that waits on the ancestor's approval request", nil,
			map[record.DesignStep]record.DesignGate{record.DesignStepSpec: pending},
			shut + " The spec step of LEGION-100 waits on the ancestor's approval request ask-90, which asks a person to approve version 5 of the primary document of LEGION-90."},
		{"a spec step open on the ancestor's approval beside a criteria step with its reviewer",
			[]record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
			map[record.DesignStep]record.DesignGate{record.DesignStepSpec: open, record.DesignStepCriteria: criteria},
			shut + " The criteria step of LEGION-100 waits for a person's approval of its Verification document at version 3." +
				" The spec step of LEGION-100 stands open on an ancestor's approval: a person's approval of the primary document of LEGION-90 stands for its version 5."},
		{"a spec a person approved beside a registered Verification document that waits on the ancestor's approval request", specAlone,
			map[record.DesignStep]record.DesignGate{record.DesignStepSpec: approvedSpec, record.DesignStepCriteria: pendingCriteria},
			shut + " The spec step of LEGION-100 stands open on a person's approval." +
				" The criteria step of LEGION-100 waits on the ancestor's approval request ask-91, which asks a person to approve version 4 of the Verification document of LEGION-90."},
		{"a spec open on the ancestor's approval beside a registered Verification document with its reviewer", specAlone,
			map[record.DesignStep]record.DesignGate{record.DesignStepSpec: open, record.DesignStepCriteria: criteria},
			shut + " The spec step of LEGION-100 stands open on an ancestor's approval: a person's approval of the primary document of LEGION-90 stands for its version 5." +
				" The criteria step of LEGION-100 waits for a person's approval of its Verification document at version 3."},
		{"a spec step with no basis", nil, shutGate("LEGION-100"),
			"The design gate of its tree stands shut: LEGION-100 waits for a person's approval of each gated step's document at its current version, and the daemon starts no issue of that tree until it opens."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := projectionStore{
				issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
					treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
				slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
				lifecycles: []string{"LEGION-100"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": tc.gates},
			}
			projected, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Steps: tc.steps, Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			if row := heldRow(t, projected, "LEGION-101"); row.Reason != record.HeldDesignGate {
				t.Fatalf("the held row of LEGION-101 = %#v, want the design gate's word", row)
			}
			view := projected.Issues["LEGION-101"]
			want := api.WhyView{State: api.WhyUnlisted, Reason: tc.want}
			if view.Why == nil || *view.Why != want {
				t.Fatalf("LEGION-101's why = %+v, want %+v", view.Why, want)
			}
		})
	}
}
