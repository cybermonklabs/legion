package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestImplementationApprovalUsesOnlyTheValidatedAncestorScope(t *testing.T) {
	t.Parallel()
	const cited = "dispatch://LEGION-720/spec#b-r1@v2"
	for _, tc := range []struct {
		name  string
		serve string
		edit  func(*record.GateBasis)
		want  bool
	}{
		{name: "same scope recorded on both bindings", serve: cited, want: true},
		{name: "verification binding records a different requirement", serve: "dispatch://LEGION-720/spec#b-r2@v2"},
		{name: "verification binding records a different version", serve: "dispatch://LEGION-720/spec#b-r1@v3"},
		{name: "verification binding names a session rather than a person", serve: cited, edit: func(b *record.GateBasis) {
			b.Approver = "session:architect"
		}},
		{name: "verification binding has no recorded approval", serve: cited, edit: func(b *record.GateBasis) {
			b.Approval = record.EventMark{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatchClient := &implementationApprovalDispatch{approvedSpec: 2, latestSpec: 3}
			child, err := dispatchClient.IssueRow(t.Context(), startsChild)
			if err != nil {
				t.Fatal(err)
			}
			criteria := &record.GateBasis{Issue: startsRoot, ArtifactID: startsRoot + "-verification", Version: 7,
				Serves: []string{tc.serve}, Approver: "user:alice", Approval: record.EventMark{Seq: 11}}
			if tc.edit != nil {
				tc.edit(criteria)
			}
			read := implementationDesign{runner: &outbox{dispatch: dispatchClient}, owner: child,
				issues: map[string]dispatch.Issue{child.Key: child},
				gates: map[record.DesignStep]record.DesignGate{
					record.DesignStepSpec: {ArtifactID: child.PrimaryArtifactID, ApprovedVersion: new(3),
						Basis: &record.GateBasis{Issue: startsRoot, ArtifactID: startsRoot + "-spec", Version: 2,
							Serves: []string{cited}, Approver: "user:alice", Approval: record.EventMark{Seq: 10}}},
					record.DesignStepCriteria: {ArtifactID: child.VerificationArtifactID, ApprovedVersion: new(11), Basis: criteria},
				}}
			ref := stepplan.RequirementRef{Issue: startsRoot, Block: "r1", Version: 2}
			approved := true
			for _, scope := range implementationScopes(child.Key, []stepplan.RequirementRef{ref}) {
				ok, err := read.approved(t.Context(), scope)
				if err != nil {
					t.Fatal(err)
				}
				approved = approved && ok
			}
			if approved != tc.want {
				t.Fatalf("approval through the child's existing basis = %t, want %t", approved, tc.want)
			}
		})
	}
}
