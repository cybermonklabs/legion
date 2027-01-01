package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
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
		{"whole: todo, edit", []json.RawMessage{closed, move(4, "todo"), move(5, "todo", "title")}, 5},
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
			r.w.dispatch = gapBoard{listedProofLog: r.w.dispatch.(listedProofLog), snaps: r.snaps}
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
			buffer := &syncBuffer{}
			r.w.log = slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelInfo}))
			for range 6 {
				list()
				r.queue.retry(t.Context())
				idle()
			}
			for _, line := range strings.Split(buffer.String(), "\n") {
				if line != "" {
					fmt.Printf("LOG|%s|%s\n", tc.name, strings.SplitN(line, " ", 2)[1])
				}
			}
			r.queue.mu.Lock()
			fmt.Printf("OWED|%s|roster %t reads %v replays %+v admissions %v\n", tc.name, r.queue.retryRoster, r.queue.retryReads, r.queue.retryReplays, r.queue.retryAdmissions)
			r.queue.mu.Unlock()
			got := r.child()
			fmt.Printf("GAP|%s|slot %t phase %s gen %d->%d status %s cursor %d readmitted %d stopped %q|owes a retry %t\n", tc.name,
				slotHeld(t, r.w.pool, writeChild), got.Phase, before, got.Generation, got.Status, got.LastDispatchSeq, got.ReadmittedSeq, got.StoppedBy, r.queue.owesRetry())
		})
	}
}

func TestProbeAParkAfterAGapInTheLogOfARoot(t *testing.T) {
	t.Parallel()
	move := func(seq int64, status string, changed ...string) json.RawMessage {
		if len(changed) == 0 {
			changed = []string{"status"}
		}
		return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "user", ID: "a-person"}, status,
			map[string]any{"rank": "B", "labels": []string{dispatch.LegionLabel}, "changed": changed})
	}
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprintf("gap %t", gap), func(t *testing.T) {
			t.Parallel()
			log := []json.RawMessage{move(3, record.DoneStatus), move(4, "in_progress"), move(5, "todo")}
			if !gap {
				log = append(log, move(6, "todo", "title"))
			}
			log = append(log, move(7, "todo", "title"), move(8, "backlog"))
			root := closedWriteChild()
			root.Tree, root.Parent, root.DispatchStatus, root.LastDispatchSeq = writeChild, nil, record.DoneStatus, 3
			root.ReadmittedSeq, root.ReadmittedGeneration, root.HandedOver = 2, root.Generation, true
			r := newListedProofRig(t, log, root)
			r.w.dispatch = gapBoard{listedProofLog: r.w.dispatch.(listedProofLog), snaps: r.snaps}
			r.snaps.snapshot.Parent = nil
			idle := func() {
				testwait.Eventually(t, "the issue worker is idle", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			list := func(status string, seq int64) {
				r.snaps.at(seq, true)
				r.snaps.mu.Lock()
				r.snaps.snapshot.Status = status
				r.snaps.mu.Unlock()
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status, Rank: "B",
					HandedOver: true, LastSeq: seq}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing: %v", err)
				}
				idle()
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), "park-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("the admission pass: %v", err)
				}
				r.queue.retry(t.Context())
				idle()
			}
			for range 3 {
				list("todo", 7)
			}
			running := r.child()
			var park error
			for range 3 {
				done := make(chan error, 1)
				r.snaps.at(8, true)
				r.snaps.mu.Lock()
				r.snaps.snapshot.Status = "backlog"
				r.snaps.mu.Unlock()
				r.queue.offer(t.Context(), nativeLifecycleHint(writeChild, 8), func(err error) { done <- err })
				park = testwait.Receive(t, "the worker answers the park", done)
				idle()
				list("backlog", 8)
			}
			got := r.child()
			fmt.Printf("PARK|gap %t|before the park: phase %s status %s stopped %q|after three deliveries and listings of the park: phase %s status %s stopped %q cursor %d|last answer to the event: %v\n",
				gap, running.Phase, running.Status, running.StoppedBy, got.Phase, got.Status, got.StoppedBy, got.LastDispatchSeq, park)
		})
	}
}

type gapBoard struct {
	listedProofLog
	snaps *listedProofSnapshots
}

func (b gapBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key != writeChild {
		return b.listedProofLog.IssueRow(ctx, key)
	}
	b.snaps.mu.Lock()
	defer b.snaps.mu.Unlock()
	return dispatch.Issue{Key: key, Project: "CAPTURE", Title: key, Status: b.snaps.snapshot.Status, Rank: "B",
		Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: b.snaps.snapshot.Revision, ResolvedRepo: "acme/widgets"}, nil
}
