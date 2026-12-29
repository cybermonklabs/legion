package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A task take's saved basis keeps each dependency input's revision whole at either width (40 hex
// digits in a SHA-1 repository, 64 in a SHA-256 one): the pending take reads it back whole, a lost
// answer replays the saved request, and after a refusal a revision of the other width is a new request.
func TestCommitIDFormsTakeBasisKeepsTheWholeRevision(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	seedTaskCustodyIssue(t, st)
	type input struct {
		Issue      string `json:"issue"`
		TaskKey    string `json:"task_key"`
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	}
	basisAt := func(revision string) string {
		raw, err := json.Marshal([]input{{Issue: "LEGION-209", TaskKey: "prerequisite", Repository: "acme/widgets", Revision: revision}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	revisionOf := func(t *testing.T, basis string) string {
		t.Helper()
		var inputs []input
		if err := json.Unmarshal([]byte(basis), &inputs); err != nil || len(inputs) != 1 {
			t.Fatalf("the saved basis %q = %+v, %v, want one dependency input", basis, inputs, err)
		}
		return inputs[0].Revision
	}
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			task := fmt.Sprintf("work-%d", width)
			revision, other := strings.Repeat("e", width), strings.Repeat("e", 104-width)
			saved, err := st.ReserveTaskTakeWithBasis(ctx, "LEGION-209", task, 6, basisAt(revision))
			if err != nil || saved.RequestID == "" || saved.TakeBasis == "" {
				t.Fatalf("reserve the take = %+v, %v", saved, err)
			}
			if got := revisionOf(t, saved.TakeBasis); got != revision {
				t.Fatalf("the saved revision = %q, want the whole %d-digit %q", got, width, revision)
			}
			pending, found, err := st.PendingTaskTake(ctx, "LEGION-209", task)
			if err != nil || !found || pending.RequestID != saved.RequestID || revisionOf(t, pending.TakeBasis) != revision {
				t.Fatalf("the pending take = %+v, %t, %v, want request %s at revision %q", pending, found, err, saved.RequestID, revision)
			}
			replay, err := st.ReserveTaskTakeWithBasis(ctx, "LEGION-209", task, 8, basisAt(revision))
			if err != nil || replay != saved {
				t.Fatalf("replay at the same basis = %+v, %v, want the saved %+v", replay, err, saved)
			}
			if err := st.RefuseTaskTake(ctx, saved); err != nil {
				t.Fatal(err)
			}
			next, err := st.ReserveTaskTakeWithBasis(ctx, "LEGION-209", task, 8, basisAt(other))
			if err != nil || next.RequestID == saved.RequestID || revisionOf(t, next.TakeBasis) != other {
				t.Fatalf("a take at the %d-digit revision after the refusal = %+v, %v, want a new request at %q", 104-width, next, err, other)
			}
		})
	}
}
