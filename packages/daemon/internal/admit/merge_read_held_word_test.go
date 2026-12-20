package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldRowsOf is the row admission.held gives each issue of the project, by issue, read through the
// projection the state's own body is built from, as heldReasons reads the words alone.
func heldRowsOf(t *testing.T, pool *pgxpool.Pool, admission *Admission) map[string]record.HeldIssue {
	t.Helper()
	rows := map[string]record.HeldIssue{}
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		for _, row := range state.Admission.Held {
			rows[row.Issue] = row
		}
	})
	return rows
}

// INFRA-6532, case 4's merge-read branch (t-queued-root; the setup is G1PR9's
// TestReadmittedMembersOfAClosedRootWhoseRequestWaitsForItsMergeReadComeBackAfterTheRead): a
// re-admitted root a person closes before its promotion, and then asks new work of, waits for the
// read of its earlier merge, under the linger its close armed (workflow.RouteRequest, RequestWaits;
// record.Issue.MergeReadWaits). Nothing of its tree opens before the read's answer places the root,
// so each member its re-admission owed a return is held by that read, and its row of
// admission.held names it: the word root_merge_read, held by the root. Before that word the
// members read design_gate, which names neither the linger nor the read. The control is the same
// members once the read's answer has placed the root at admitted in the line, its design gate
// still shut: they are held at that gate, and read design_gate as before. Both rows of G1PR9's
// test are walked: a re-admission inside the root's earlier linger, and one after its tree's
// cleanup. The members read are the three the record holds in the workflow mid-phase
// (heldMembers); the one a person reopened stands at done, which no held row names either way.
func TestTheMembersOfARootWhoseRequestWaitsForItsMergeReadNameThatRead(t *testing.T) {
	t.Parallel()
	heldMembers := []string{rmImplementing, rmMerging, rmAccepting}
	for _, row := range []struct {
		name    string
		cleaned bool
	}{{"inside the linger", false}, {"after the cleanup", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, _ := readmittedAdmission(t, 1)
			readmittedTree(t, pool, admission, row.cleaned)

			apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
				Status: "done", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			apply(t, pool, admission, "root-request", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
				Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			root := issue(t, pool, rmRoot)
			if root.Phase != phase.Done || root.Status != "todo" || !root.MergeReadWaits || !root.Lingers() {
				t.Fatalf("%s after its request = phase %s, status %s, merge read waits %t, lingers %t; want it at done with the status todo, "+
					"its request waiting for its merge read under its linger: the fixture's premise", rmRoot, root.Phase, root.Status, root.MergeReadWaits, root.Lingers())
			}
			if line := waitingLine(t, pool, testProject, nil); slices.Contains(line, rmRoot) {
				t.Fatalf("the waiting line while %s's request waits for its merge read = %v, want it in no line", rmRoot, line)
			}
			held := heldRowsOf(t, pool, admission)
			for _, key := range heldMembers {
				// The word is written out as the wire carries it, so a renamed word fails here.
				if got := held[key]; got.Reason != record.HeldReason("root_merge_read") || !slices.Equal(got.HeldBy, []string{rmRoot}) {
					t.Errorf("while %s's merge read stands, the held row of %s = %+v, want root_merge_read held by %s; held = %+v",
						rmRoot, key, got, rmRoot, held)
				}
			}

			applyFact(t, pool, admission, "root-merge-read", intake.MergeRead{Issue: rmRoot, Generation: root.Generation,
				Merge: record.Merge{Number: 31, Head: "head-31", SHA: "merge-31", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-time.Hour)}})
			if got := issue(t, pool, rmRoot); got.Phase != phase.Admitted || got.MergeReadWaits || !slices.Contains(waitingLine(t, pool, testProject, nil), rmRoot) {
				t.Fatalf("%s after the read's answer = phase %s, merge read waits %t, in line %v; want its next change at admitted waiting in the line",
					rmRoot, got.Phase, got.MergeReadWaits, waitingLine(t, pool, testProject, nil))
			}
			held = heldRowsOf(t, pool, admission)
			for _, key := range heldMembers {
				if got := held[key]; got.Reason != record.HeldDesignGate || !slices.Equal(got.HeldBy, []string{rmRoot}) {
					t.Errorf("once the read's answer placed %s, the held row of %s = %+v, want design_gate held by %s, the gate that holds it now; held = %+v",
						rmRoot, key, got, rmRoot, held)
				}
			}
		})
	}
}
