package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestT8526AParkAfterAHistoryGap(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status, changed string) json.RawMessage {
		return nativeStatusMove(writeChild, seq, listedProofPerson, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": []string{changed}})
	}
	for _, tc := range []struct {
		gap    bool
		listed int64
	}{{false, 7}, {true, 7}, {false, 5}, {true, 5}} {
		t.Run(fmt.Sprintf("gap %t, readmitted by a listing at %d", tc.gap, tc.listed), func(t *testing.T) {
			gap := tc.gap
			t.Parallel()
			events := []json.RawMessage{move(3, record.DoneStatus, "status"), move(4, "in_progress", "status"), move(5, "todo", "status")}
			if !gap {
				events = append(events, move(6, "todo", "title"))
			}
			events = append(events, move(7, "todo", "title"), move(8, "backlog", "status"))
			root := closedWriteChild()
			root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
			root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
			r := newListedProofRig(t, events, root)
			r.w.dispatch = t8526ParkGapBoard{listedProofLog: r.w.dispatch.(listedProofLog), snaps: r.snaps}
			r.snaps.snapshot.Parent = nil
			idle := func() {
				testwait.Eventually(t, "the issue worker is idle", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			show := func(status string, seq int64) dispatch.IssueSummary {
				r.snaps.at(seq, true)
				r.snaps.mu.Lock()
				r.snaps.snapshot.Status = status
				r.snaps.mu.Unlock()
				return dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status, Rank: "B",
					HandedOver: true, LastSeq: seq}
			}
			list := func(summary dispatch.IssueSummary, pass int) {
				t.Helper()
				if err := r.w.reconcileReadTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, nil, false, map[bool]func(string){false: r.w.wakeIssueReconcile}[false]); err != nil {
					t.Fatalf("listing %s at %d: %v", summary.Status, summary.LastSeq, err)
				}
				idle()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("root-park-%s-%d", summary.Status, pass),
					intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("admission after listing %s: %v", summary.Status, err)
				}
				r.queue.retry(t.Context())
				idle()
			}
			for pass := range 3 {
				list(show("todo", tc.listed), pass)
			}
			before := r.child()
			t.Logf("T8526PARK|%s|before the park|phase %s status %s generation %d LastDispatchSeq %d ReadmittedSeq %d stopped by %q", t.Name(), before.Phase, before.Status, before.Generation, before.LastDispatchSeq, before.ReadmittedSeq, before.StoppedBy)
			if before.Generation != root.Generation+1 || before.Status != "todo" || before.StoppedBy != "" {
				t.Fatalf("premise: the listed todo must readmit the root before the park: phase=%s generation=%d status=%s cursor=%d stopped by %q",
					before.Phase, before.Generation, before.Status, before.LastDispatchSeq, before.StoppedBy)
			}
			var parkErr error
			for pass := range 3 {
				summary := show("backlog", 8)
				done := make(chan error, 1)
				if !r.queue.offer(t.Context(), nativeLifecycleHint(writeChild, 8), func(err error) { done <- err }) {
					t.Fatal("the issue worker refused the park delivery")
				}
				parkErr = testwait.Receive(t, "the worker answers the park", done)
				idle()
				now := r.child()
				t.Logf("T8526PARK|%s|after delivery %d of the park|phase %s status %s generation %d LastDispatchSeq %d ReadmittedSeq %d stopped by %q at %d|worker %v", t.Name(), pass, now.Phase, now.Status, now.Generation, now.LastDispatchSeq, now.ReadmittedSeq, now.StoppedBy, now.StopSeq, parkErr)
				list(summary, pass)
			}
			got := r.child()
			if parkErr != nil || got.Status != "backlog" || got.StoppedBy != writeChild || got.StopSeq != 8 ||
				got.LastDispatchSeq != 8 || got.Generation != before.Generation {
				t.Fatalf("the park at revision 8 must hold the readmitted root: phase=%s generation=%d status=%s cursor=%d stopped by %q at %d, worker answered %v",
					got.Phase, got.Generation, got.Status, got.LastDispatchSeq, got.StoppedBy, got.StopSeq, parkErr)
			}
			t.Logf("generation %d went from %s to %s, cursor %d, stopped by %q at %d",
				got.Generation, before.Status, got.Status, got.LastDispatchSeq, got.StoppedBy, got.StopSeq)
		})
	}
}

type t8526ParkGapBoard struct {
	listedProofLog
	snaps *listedProofSnapshots
}

func (b t8526ParkGapBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key != writeChild {
		return b.listedProofLog.IssueRow(ctx, key)
	}
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	return dispatch.Issue{Key: key, Project: "CAPTURE", Title: key, Status: b.snaps.snapshot.Status, Rank: "B",
		Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: b.snaps.snapshot.Revision, ResolvedRepo: "acme/widgets"}, nil
}
