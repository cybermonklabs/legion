package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const readbackQuietWindow = 3 * time.Second

func TestReadbackQueuesTheRootsOfAParentChangeOnlyDispatchStores(t *testing.T) {
	t.Parallel()
	readbackParentChange(t, true)
}

func TestReadbackQueuesNoRootForAParentChangeOnlyTheNoticeClaims(t *testing.T) {
	t.Parallel()
	readbackParentChange(t, false)
}

func readbackParentChange(t *testing.T, storedChange bool) {
	t.Helper()
	r := newBusRig(t)
	ancestor, changed, affected, unrelated := r.key(1), r.key(2), r.key(3), r.key(4)
	r.seedRoot(r.rootAt(ancestor, phase.Admitted))
	issue := r.rootAt(changed, phase.Admitted)
	issue.Parent, issue.Ancestry = record.ParentOf(ancestor), []string{ancestor}
	r.seedRoot(issue)
	r.boot()
	for _, root := range []struct{ key, parent string }{{affected, changed}, {unrelated, ancestor}} {
		queued := r.rootAt(root.key, phase.Admitted)
		queued.Status, queued.DispatchStatus = "todo", "todo"
		queued.Parent, queued.Ancestry = record.ParentOf(root.parent), []string{root.parent}
		r.board.show(queued.Key, queued.Status)
		r.seed("the queued root "+queued.Key, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, r.records, queued, queued.Phase); err != nil {
				return err
			}
			_, err := r.records.OpenTreeLifecycle(ctx, tx, r.project, queued.Key, treelifecycle.AuthorityWorkflow)
			return err
		})
	}
	roots, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the queued roots under "+changed, func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
		return r.records.QueuedRootsUnder(ctx, tx, changed)
	})
	if err != nil || len(roots) != 1 || roots[0].Key != affected {
		t.Fatalf("the queued roots under %s = %+v, want %s alone: %v", changed, roots, affected, err)
	}
	kept := readbackPriorityUpdate(r, changed, 2, 1).with(map[string]any{"parent": ancestor})
	moved := kept.with(map[string]any{"changed": []string{"priority", "resolved_priority", "parent"}, "parent": nil})
	stored, offered := kept, moved
	var want []string
	if storedChange {
		stored, offered = moved, kept
		want = []string{affected}
	}
	r.store(stored)
	r.board.feed(changed, 2)
	if !readbackSettled(t, r, r.publish(offered)) {
		t.Fatalf("the notice of event %d stayed unacknowledged", stored.ID)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) == 0 || reads[0].Issue != changed {
		t.Fatalf("the reads of event %d = %+v, want a read under %s", stored.ID, reads, changed)
	}
	queuedBy := func() []string {
		var keys []string
		for _, line := range r.lines(parentChangeQueuesRootLine, map[string]any{"ancestor": changed}) {
			if key, ok := line["issue"].(string); ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		return keys
	}
	if storedChange {
		testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return len(queuedBy()) > 0 })
	} else {
		time.Sleep(readbackQuietWindow)
	}
	got := queuedBy()
	t.Logf("changed=%s event=%d stored_parent_change=%t affected=%s unrelated=%s queued=%v", changed, stored.ID, storedChange, affected, unrelated, got)
	if !slices.Equal(got, want) {
		t.Errorf("event %d of %s queued reads of roots %v, want %v", stored.ID, changed, got, want)
	}
	if others := r.lines(parentChangeQueuesRootLine, map[string]any{"issue": unrelated}); len(others) != 0 {
		t.Errorf("a parent change queued %s, a root under %s alone: %+v", unrelated, ancestor, others)
	}
}
