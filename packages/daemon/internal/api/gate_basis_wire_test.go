package api

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestGatedStepsAnswerAStepOnAnAncestorsBasisInItsOwnWords(t *testing.T) {
	t.Parallel()
	approvedAt := time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)
	approved := record.GateBasis{Issue: "LEGION-100", ArtifactID: "f3b8d1a6-5c27-4e90-8a14-6e9c2d7b0f58", Version: 3,
		Approval: record.EventMark{Seq: 40, At: approvedAt}, Approver: "user:alice", RegisteredAt: approvedAt.Add(time.Hour)}
	personal, registered := 2, 4
	spec := gateRow(record.DesignStepSpec, "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093", registered)
	spec.ApprovedVersion, spec.ApprovedMark = &personal, record.EventMark{Seq: 12, At: approvedAt.Add(-time.Hour)}
	open := record.OpenOnBasis(spec, approved)
	pending := record.PendOnBasis(spec, approved, "c81e5d3a-7f42-4b96-a0d8-3e6f9b1c2a75")
	closed := record.CloseBasis(open)
	closed.LatestVersion = 5

	for _, tc := range []struct {
		name string
		gate record.DesignGate
		want GatedStepView
	}{
		{"a step a basis opened", open, GatedStepView{
			Step: record.DesignStepSpec, ArtifactID: spec.ArtifactID, CurrentVersion: 4, ApprovedVersion: &registered,
			Status: GatedStepOpenOnBasis,
			Basis: &GatedStepBasis{Issue: "LEGION-100", ArtifactID: approved.ArtifactID, Version: 3, Approver: "user:alice",
				ApprovedAt: &approvedAt},
		}},
		{"a step that waits on the ancestor's request", pending, GatedStepView{
			Step: record.DesignStepSpec, ArtifactID: spec.ArtifactID, CurrentVersion: 4, ApprovedVersion: &personal,
			Status: GatedStepPendingOnBasis,
			Basis:  &GatedStepBasis{Issue: "LEGION-100", ArtifactID: approved.ArtifactID, Version: 3, AskID: "c81e5d3a-7f42-4b96-a0d8-3e6f9b1c2a75"},
		}},
		{"a step whose wait ended", record.EndPendingBasis(pending), GatedStepView{
			Step: record.DesignStepSpec, ArtifactID: spec.ArtifactID, CurrentVersion: 4, ApprovedVersion: &personal,
			Status: GatedStepWaiting,
		}},
		{"a step whose basis a new version closed", closed, GatedStepView{
			Step: record.DesignStepSpec, ArtifactID: spec.ArtifactID, CurrentVersion: 5, ApprovedVersion: &personal,
			Status: GatedStepWaiting,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := GatedStepViewsOf(config.DesignGateRootIssues.Steps(), map[record.DesignStep]record.DesignGate{record.DesignStepSpec: tc.gate})
			if want := []GatedStepView{tc.want}; !reflect.DeepEqual(got, want) {
				t.Fatalf("gatedSteps = %+v (basis %+v), want %+v (basis %+v)", got, got[0].Basis, want, want[0].Basis)
			}
		})
	}
}
