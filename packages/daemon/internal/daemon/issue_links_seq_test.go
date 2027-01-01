package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestTheWorkflowWritesNoOlderEventsLinksOverANewerRead exercises the legacy intake path
// against links already recorded by a native read.
func TestTheWorkflowWritesNoOlderEventsLinksOverANewerRead(t *testing.T) {
	t.Parallel()
	first, second := linkedPull{Repo: "acme/widgets", Number: 8}, linkedPull{Repo: "acme/widgets", Number: 9}
	for _, read := range []bool{false, true} {
		name := "the control, the event at 2 with no read before it"
		if read {
			name = "the event at 2 after the read at 3"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			event := rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
			rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/9")
			want := []linkedPull{first}
			if read {
				takeReconcileRowLinks(t, rig)
				linkedAll(t, rig, reconcileRunning, "the read at 3", first, second)
				want = []linkedPull{first, second}
			}
			rig.consume(t, event)
			linkedAll(t, rig, reconcileRunning, "the event at 2", want...)
		})
	}
}

// TestAnOlderReadStillInFlightLeavesTheLinksOfANewerRead: a read of the row at 2 moved the record to
// 2 and is still in flight while a newer read at 3 gives the record the links Dispatch shows there
// without moving it, as the native reconcile gives each read row's links (TakeReadLinks). The older
// read's take of its links at the record's own sequence (TakeRead) then leaves the newer links (R53,
// spec v193 line 429): nothing later repairs them where the event at 3 was given up.
func TestAnOlderReadStillInFlightLeavesTheLinksOfANewerRead(t *testing.T) {
	t.Parallel()
	first, second := linkedPull{Repo: "acme/widgets", Number: 8}, linkedPull{Repo: "acme/widgets", Number: 9}
	for _, newer := range []bool{false, true} {
		name := "the control, the read at 2 with no newer read"
		if newer {
			name = "the read at 2 finishing after the read at 3"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			older := rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
			if _, err := rig.w.pool.Exec(t.Context(), "update issues set last_dispatch_seq = $2 where key = $1", reconcileRunning, older.Seq); err != nil {
				t.Fatal(err)
			}
			want := []linkedPull{first}
			if newer {
				rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/9")
				takeReconcileRowLinks(t, rig)
				linkedAll(t, rig, reconcileRunning, "the read at 3", first, second)
				if got := viewOf(t, rig.w.pool, reconcileRunning).LastDispatchSeq; got != older.Seq {
					t.Fatalf("premise: the read at 3 left %s at sequence %d, want it at %d, where the older read takes links", reconcileRunning, got, older.Seq)
				}
				want = []linkedPull{first, second}
			}
			if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.w.engine.TakeRead(ctx, tx, older)
			}); err != nil {
				t.Fatalf("take the links of the read at 2: %v", err)
			}
			linkedAll(t, rig, reconcileRunning, "the read at 2", want...)
		})
	}
}

func takeReconcileRowLinks(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.w.engine.UseNativeLinks(workflow.NativeLinks{Owns: func(key string) bool { return key == reconcileRunning }})
	defer rig.w.engine.UseNativeLinks(workflow.NativeLinks{})
	var ticket int64
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ticket, err = rig.w.records.LinkReadTicket(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row, err := rig.client.IssueRow(t.Context(), reconcileRunning)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		result, err := rig.w.engine.TakeReadLinks(ctx, tx, intake.ObservedIssue(row), ticket)
		if err == nil && (result.Stale || len(result.Held)+len(result.Freed) != 0) {
			t.Errorf("the current row's links did not apply: %+v", result)
		}
		return err
	}); err != nil {
		t.Fatalf("take the links of the read at 3: %v", err)
	}
}
