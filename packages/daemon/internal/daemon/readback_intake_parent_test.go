package daemon

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	var armed atomic.Bool
	var affectedReads, unrelatedReads atomic.Int64
	cutoverBoard(r, func(_ http.ResponseWriter, req *http.Request) bool {
		if armed.Load() {
			switch {
			case cutoverSnapshot(req, affected):
				affectedReads.Add(1)
			case cutoverSnapshot(req, unrelated):
				unrelatedReads.Add(1)
			}
		}
		return false
	})
	r.seedRoot(r.rootAt(ancestor, phase.Admitted))
	issue := r.rootAt(changed, phase.Admitted)
	issue.Parent, issue.Ancestry = record.ParentOf(ancestor), []string{ancestor}
	r.seedRoot(issue)
	r.boot()
	for _, root := range []struct{ key, parent string }{{affected, changed}, {unrelated, ancestor}} {
		queued := r.rootAt(root.key, phase.Admitted)
		queued.Status, queued.DispatchStatus = "todo", "todo"
		queued.Parent, queued.Ancestry = record.ParentOf(root.parent), []string{root.parent}
		r.seedRoot(queued)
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
	if storedChange {
		stored, offered = moved, kept
	}
	r.store(stored)
	r.board.feed(changed, 2)
	armed.Store(true)
	if !readbackSettled(t, r, r.publish(offered)) {
		t.Fatalf("the notice of event %d stayed unacknowledged", stored.ID)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) == 0 || reads[0].Issue != changed {
		t.Fatalf("the reads of event %d = %+v, want a read under %s", stored.ID, reads, changed)
	}
	if storedChange {
		if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return affectedReads.Load() > 0 }) {
			t.Errorf("the parent change that Dispatch stores in event %d queued no read of %s, the root queued under %s", stored.ID, affected, changed)
		}
	} else {
		time.Sleep(readbackQuietWindow)
		if n := affectedReads.Load(); n != 0 {
			t.Errorf("a parent change only the notice of event %d claims queued %d reads of %s", stored.ID, n, affected)
		}
	}
	if n := unrelatedReads.Load(); n != 0 {
		t.Errorf("event %d of %s queued %d reads of %s, a root under %s alone", stored.ID, changed, n, unrelated, ancestor)
	}
}
