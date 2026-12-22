package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
			ctx := t.Context()
			root, included, err := read.ancestor(ctx, startsRoot)
			if err != nil || !included {
				t.Fatalf("resolve the cited ancestor: included=%t, err=%v", included, err)
			}
			ancestorMissing, err := read.approvalMissing(ctx, root, implementationScope{Issue: startsRoot, Version: 2, Blocks: []string{"r1"}})
			if err != nil {
				t.Fatal(err)
			}
			if ancestorMissing != "" {
				t.Fatalf("the ancestor citation waits for %s", ancestorMissing)
			}
			missing, err := read.approvalMissing(ctx, child, implementationScope{Issue: child.Key})
			if err != nil {
				t.Fatal(err)
			}
			if approved := missing == ""; approved != tc.want {
				t.Fatalf("approval through the child's existing basis = %t, want %t (missing %q)", approved, tc.want, missing)
			}
		})
	}
}
