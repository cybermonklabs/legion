package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestApprovedAncestorBasisRequiresARecordedHumanApproval(t *testing.T) {
	t.Parallel()
	approved := record.GateBasis{Issue: "LEGION-100", ArtifactID: "ancestor-spec", Version: 4,
		Approver: "user:alice", Approval: record.EventMark{Seq: 10}}
	for _, tc := range []struct {
		name string
		edit func(*record.GateBasis)
		want bool
	}{
		{name: "recorded approval", want: true},
		{name: "pending request", edit: func(b *record.GateBasis) { b.Pending = &record.PendingBasis{Ask: "ask-1"} }},
		{name: "not human", edit: func(b *record.GateBasis) { b.Approver = "session:alice" }},
		{name: "no mark", edit: func(b *record.GateBasis) { b.Approval = record.EventMark{} }},
		{name: "no ancestor", edit: func(b *record.GateBasis) { b.Issue = "" }},
		{name: "no document", edit: func(b *record.GateBasis) { b.ArtifactID = "" }},
		{name: "no version", edit: func(b *record.GateBasis) { b.Version = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			basis := approved
			if tc.edit != nil {
				tc.edit(&basis)
			}
			got, ok := ApprovedAncestorBasis(record.DesignGate{Issue: "LEGION-208", Basis: &basis})
			if ok != tc.want || ok && (got.Issue != "LEGION-100" || got.ArtifactID != "ancestor-spec" || got.Version != 4 || got.Approval.Seq != 10) {
				t.Fatalf("basis = %+v, accepted = %t; want acceptance %t of the recorded ancestor approval", got, ok, tc.want)
			}
		})
	}
}
