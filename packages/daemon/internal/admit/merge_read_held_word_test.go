package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A queued root's members wait for the earlier merge to be read even if tree cleanup
// has already been reserved. Once the root is placed, its design gate holds them instead.
func TestTheMembersOfARootWhoseRequestWaitsForItsMergeReadNameThatRead(t *testing.T) {
	t.Parallel()
	heldMembers := []string{rmImplementing, rmMerging, rmAccepting}
	for _, row := range []struct {
		name    string
		cleaned bool
	}{{"before cleanup is reserved", false}, {"with cleanup reserved", true}} {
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
			if root.Phase != phase.Done || root.Status != "todo" || !root.MergeReadWaits {
				t.Fatalf("%s after its request = phase %s, status %s, merge read waits %t; want phase done and status todo with a pending merge read",
					rmRoot, root.Phase, root.Status, root.MergeReadWaits)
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
