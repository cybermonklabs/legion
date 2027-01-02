package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestATakeBackForgetsOnlyTheKeptApprovalItsAnswerGave(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-220", "LEGION-221"
	given := time.Date(2026, 12, 30, 9, 0, 0, 123456000, time.UTC)
	pair := KeptApproval{Step: DesignStepSpec, Artifact: "artifact-220", Approved: 3, Latest: 4}
	gate := DesignGate{Issue: root, Step: DesignStepSpec, ArtifactID: pair.Artifact, LatestVersion: 4, ApprovedVersion: new(3),
		ApprovedMark: EventMark{Seq: 7, At: given}}
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		seedAt(t, tx, issueFixture(root), phase.Implementing)
		member, parent := issueFixture(child), root
		member.Tree, member.Parent = root, &parent
		seedAt(t, tx, member, phase.Implementing)
		must(t, records.PutGate(ctx, tx, gate))
		must(t, records.KeepReadmittedApproval(ctx, tx, root, pair))
		owed := func() int {
			t.Helper()
			approved, _, err := records.ReadmittedApproval(ctx, tx, root)
			must(t, err)
			return approved
		}
		withdrawn := func(root string, approval KeptApproval) bool {
			t.Helper()
			got, err := records.KeptApprovalWithdrawn(ctx, tx, root, approval)
			must(t, err)
			return got
		}

		for _, miss := range []struct {
			name, issue string
			documents   []string
			at          time.Time
		}{
			{"another document's answer", root, []string{"artifact-other"}, given},
			{"an answer at another moment", root, []string{pair.Artifact}, given.Add(time.Microsecond)},
			{"an answer on an issue the daemon does not record", "LEGION-999", []string{pair.Artifact}, given},
			{"an answer that names no document", root, nil, given},
		} {
			forgotten, err := records.ForgetWithdrawnApproval(ctx, tx, miss.issue, miss.documents, miss.at)
			must(t, err)
			if forgotten != (KeptApproval{}) || owed() != 3 || withdrawn(root, pair) || withdrawn("", pair) {
				t.Fatalf("the take-back of %s forgot %+v and leaves %d owed (withdrawn %t); want nothing forgotten and version 3 owed",
					miss.name, forgotten, owed(), withdrawn(root, pair))
			}
		}

		forgotten, err := records.ForgetWithdrawnApproval(ctx, tx, child, []string{"artifact-other", pair.Artifact},
			given.In(time.FixedZone("UTC-5", -5*60*60)))
		must(t, err)
		if forgotten != pair || owed() != 0 {
			t.Fatalf("the take-back of the answer that gave version 3 forgot %+v and leaves %d owed, want %+v forgotten and nothing owed",
				forgotten, owed(), pair)
		}
		if !withdrawn(root, pair) || !withdrawn("", pair) {
			t.Fatalf("the approval taken back reads withdrawn %t for %s and %t for any root, want both", withdrawn(root, pair), root, withdrawn("", pair))
		}
		for _, other := range []KeptApproval{
			{Step: DesignStepSpec, Artifact: pair.Artifact, Approved: 2, Latest: 4},
			{Step: DesignStepCriteria, Artifact: pair.Artifact, Approved: 3, Latest: 4},
			{Step: DesignStepSpec, Artifact: "artifact-other", Approved: 3, Latest: 4},
			{Step: DesignStepSpec, Approved: 3, Latest: 4},
		} {
			if withdrawn("", other) {
				t.Fatalf("the approval %+v reads withdrawn for any root, want not: nobody took it back", other)
			}
		}

		must(t, records.OweApprovalAgain(ctx, tx, root, pair))
		if owed() != 0 {
			t.Fatalf("the approval taken back is owed again at version %d, want nothing owed", owed())
		}
		must(t, records.KeepReadmittedApproval(ctx, tx, root, pair))
		if owed() != 0 {
			t.Fatalf("a keep over the gate that still holds the approval taken back owes version %d, want nothing owed", owed())
		}

		unmarked := gate
		unmarked.ApprovedMark = EventMark{Seq: 7}
		must(t, records.PutGate(ctx, tx, unmarked))
		must(t, records.KeepReadmittedApproval(ctx, tx, root, pair))
		if owed() != 3 || withdrawn(root, pair) {
			t.Fatalf("a keep over a gate with no moment of the approval owes %d (withdrawn %t), want version 3 owed and not withdrawn",
				owed(), withdrawn(root, pair))
		}
	})
}
