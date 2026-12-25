package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTheMembersOfARootWhoseRequestWaitsForItsMergeReadNameThatRead(t *testing.T) {
	t.Parallel()
	heldMembers := []string{rmImplementing, rmMerging, rmAccepting}
	for _, row := range []struct {
		name    string
		cleaned bool
	}{{"its runtime tree open", false}, {"after the cleanup", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission, _ := readmittedAdmission(t, 1)
			runningTree(t, pool, row.cleaned)

			apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "done", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			if row.cleaned {
				inTx(t, pool, func(tx pgx.Tx) {
					if _, err := treelifecycle.ReserveCleanup(testpg.Held(t, context.Background()), tx, "legion", rmRoot, treelifecycle.AuthorityWorkflow); err != nil {
						t.Fatalf("reserve the cleanup of %s's tree: %v", rmRoot, err)
					}
				})
			}
			apply(t, pool, admission, "root-request", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
				Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
			root := issue(t, pool, rmRoot)
			if root.Phase != phase.Done || root.Status != "todo" || !root.MergeReadWaits || !root.TreeLeft() {
				t.Fatalf("%s after its request = phase %s, status %s, merge read waits %t, left %t; want it at done with the status todo, "+
					"its request waiting for its merge read while its tree is out of the workflow: the fixture's premise", rmRoot, root.Phase, root.Status, root.MergeReadWaits, root.TreeLeft())
			}
			if line := waitingLine(t, pool, testProject, nil); slices.Contains(line, rmRoot) {
				t.Fatalf("the waiting line while %s's request waits for its merge read = %v, want it in no line", rmRoot, line)
			}
			held := heldRowsOf(t, pool, admission)
			for _, key := range heldMembers {
				if got := held[key]; got.Reason != record.HeldReason("root_merge_read") || !slices.Equal(got.HeldBy, []string{rmRoot}) {
					t.Errorf("while %s's merge read stands, the held row of %s = %+v, want root_merge_read held by %s; held = %+v",
						rmRoot, key, got, rmRoot, held)
				}
			}
		})
	}
}
