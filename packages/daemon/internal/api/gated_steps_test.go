package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The historical wire shape can carry the spec in both designGate and gatedSteps.
func TestGatedStepsUnderRootIssuesAnswerTheSpecStepBesideTheDesignGate(t *testing.T) {
	t.Parallel()
	const artifact = "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	approved := 6
	issue := Issue{
		Key: "LEGION-208",
		DesignGate: &GateView{
			ArtifactID:      artifact,
			CurrentVersion:  7,
			ApprovedVersion: &approved,
		},
		GatedSteps: []GatedStepView{{
			Step:            record.DesignStepSpec,
			ArtifactID:      artifact,
			CurrentVersion:  7,
			ApprovedVersion: &approved,
			Status:          GatedStepWaiting,
		}},
	}

	encoded, err := json.Marshal(issue)
	if err != nil {
		t.Fatalf("marshal the issue: %v", err)
	}
	var body struct {
		DesignGate *GateView       `json:"designGate"`
		GatedSteps []GatedStepView `json:"gatedSteps"`
	}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("read the issue back: %v", err)
	}
	wantSteps := []GatedStepView{{
		Step:            record.DesignStepSpec,
		ArtifactID:      "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
		CurrentVersion:  7,
		ApprovedVersion: &approved,
		Status:          GatedStepWaiting,
	}}
	if !reflect.DeepEqual(body.GatedSteps, wantSteps) {
		t.Fatalf("gatedSteps = %+v, want %+v: one entry for the one step `root-issues` gates", body.GatedSteps, wantSteps)
	}
	wantGate := &GateView{ArtifactID: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093", CurrentVersion: 7, ApprovedVersion: &approved}
	if !reflect.DeepEqual(body.DesignGate, wantGate) {
		t.Fatalf("designGate = %+v, want %+v: the spec step's row, as it was before the list", body.DesignGate, wantGate)
	}
}

// The historical wire shape omits an empty gatedSteps list.
func TestGatedStepsOfAnIssueWithNoneAreLeftOffTheWire(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(Issue{
		Key:        "LEGION-209",
		Phase:      Unrecorded,
		Status:     string(Unrecorded),
		GatedSteps: []GatedStepView{},
	})
	if err != nil {
		t.Fatalf("marshal the issue: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("read the issue back: %v", err)
	}
	if _, carries := body["gatedSteps"]; carries {
		t.Fatalf("issue = %s, want no gatedSteps key", encoded)
	}
}

// gatedStepsContract is the contract whose entry in version.go added the field, and this daemon's
// own contract is never below it: a caller at this contract is served the gated steps.
func TestGatedStepsContractIsTheContractThatAddedTheField(t *testing.T) {
	const addedGatedSteps = 55
	if gatedStepsContract != addedGatedSteps {
		t.Fatalf("gatedStepsContract = %d, want %d, the contract whose entry in version.go added the issues' gated steps",
			gatedStepsContract, addedGatedSteps)
	}
	if gatedStepsContract > DaemonAPIVersion() {
		t.Fatalf("gatedStepsContract = %d, above DaemonAPIVersion %d: no caller could be served the field",
			gatedStepsContract, DaemonAPIVersion())
	}
}
