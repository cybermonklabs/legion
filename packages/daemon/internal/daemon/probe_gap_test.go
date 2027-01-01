package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProbeAGapInTheLogOfARootThatOneListingShows(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status string, changed ...string) json.RawMessage {
		if len(changed) == 0 {
			changed = []string{"status"}
		}
		return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "user", ID: "a-person"}, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": changed})
	}
	closed := move(3, record.DoneStatus)
	for _, tc := range []struct {
		name string
		log  []json.RawMessage
		last int64
	}{
		{"whole: edit, todo", []json.RawMessage{closed, move(4, record.DoneStatus, "title"), move(5, "todo")}, 5},
		{"gap: -, todo", []json.RawMessage{closed, move(5, "todo")}, 5},
		{"whole: edit, in_progress, todo", []json.RawMessage{closed, move(4, record.DoneStatus, "title"), move(5, "in_progress"), move(6, "todo")}, 6},
		{"gap: -, in_progress, todo", []json.RawMessage{closed, move(5, "in_progress"), move(6, "todo")}, 6},
		{"gap: in_progress, -, todo", []json.RawMessage{closed, move(4, "in_progress"), move(6, "todo")}, 6},
		{"whole: in_progress, todo, edit, edit", []json.RawMessage{closed, move(4, "in_progress"), move(5, "todo"), move(6, "todo", "title"), move(7, "todo", "title")}, 7},
		{"gap: in_progress, todo, -, edit", []json.RawMessage{closed, move(4, "in_progress"), move(5, "todo"), move(7, "todo", "title")}, 7},
		{"gap: -, backlog, todo", []json.RawMessage{closed, move(5, "backlog"), move(6, "todo")}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := closedWriteChild()
			root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
			root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
			before := root.Generation
			r := newListedProofRig(t, tc.log, root)
			r.snaps.snapshot.Parent = nil
			idle := func() {
				testwait.Eventually(t, "the issue worker is idle", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			list := func() {
				r.snaps.at(tc.last, true)
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
					HandedOver: true, LastSeq: tc.last}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing: %v", err)
				}
				idle()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), "gap-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("the admission pass: %v", err)
				}
				idle()
			}
			for range 6 {
				list()
				r.queue.retry(t.Context())
				idle()
			}
			got := r.child()
			fmt.Printf("GAP|%s|slot %t phase %s gen %d->%d status %s cursor %d readmitted %d stopped %q|owes a retry %t\n", tc.name,
				slotHeld(t, r.w.pool, writeChild), got.Phase, before, got.Generation, got.Status, got.LastDispatchSeq, got.ReadmittedSeq, got.StoppedBy, r.queue.owesRetry())
		})
	}
}
