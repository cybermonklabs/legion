package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReadmissionPreservesTheApprovedDocumentAndVersion(t *testing.T) {
	t.Parallel()
	const root, approved, other = "LEGION-208", "artifact-root", "artifact-other"
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	until := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: root, Tree: root, Project: testProject, Title: root, Phase: phase.Done,
		Generation: 1, Status: "backlog", LingerUntil: &until, HandedOver: true, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedWorkStart(t, pool, root, 1, fixedNow)
	inTx(t, pool, func(tx pgx.Tx) {
		if added, err := record.NewStore().RecordDesignApproval(t.Context(), tx, root, approved, record.DesignStepSpec, 3, record.EventMark{}); err != nil || !added {
			t.Fatalf("record approved version = %t, %v", added, err)
		}
	})

	apply(t, pool, admission, "readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "A", HandedOver: true}, admission.engine)
	issue := issue(t, pool, root)
	if issue.Generation != 2 || issue.Phase != phase.Admitted || issue.WorkStart != nil {
		t.Fatalf("re-admitted root = generation %d in %s with work start %+v; want generation 2 admitted without a receipt",
			issue.Generation, issue.Phase, issue.WorkStart)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		facts, err := record.TreeNewsFacts(t.Context(), records, tx, nil, root)
		if err != nil {
			t.Fatalf("read trusted approvals: %v", err)
		}
		if got := facts.Approvals[record.DesignStep("spec:"+approved)]; got.Artifact != approved || got.Version != 3 {
			t.Fatalf("re-admitted root's approved spec = %+v; want version 3 of %s", got, approved)
		}
		if same, _, err := records.DesignApproved(t.Context(), tx, root, other, ""); err != nil || same {
			t.Fatalf("approval of a different document = %t, %v; want false", same, err)
		}
	})
}
