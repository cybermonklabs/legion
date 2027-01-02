package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
			rig.w.engine.UseNativeLinks(workflow.NativeLinks{Owns: func(key string) bool { return key == reconcileRunning }})
			older := rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
			if _, err := rig.w.pool.Exec(t.Context(), "update issues set last_dispatch_seq = $2 where key = $1", reconcileRunning, older.Seq); err != nil {
				t.Fatal(err)
			}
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
			want := []linkedPull{first}
			if newer {
				rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/9")
				takeFixtureLinkRead(t, rig, reconcileRunning)
				linkedAll(t, rig, reconcileRunning, "the read at 3", first, second)
				if got := viewOf(t, rig.w.pool, reconcileRunning).LastDispatchSeq; got != older.Seq {
					t.Fatalf("premise: the read at 3 left %s at lifecycle sequence %d, want it at %d", reconcileRunning, got, older.Seq)
				}
				want = []linkedPull{first, second}
			}
			var result workflow.LinkRead
			if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				result, err = rig.w.engine.TakeReadLinks(ctx, tx, intake.ObservedIssue(row), ticket)
				return err
			}); err != nil {
				t.Fatalf("take the links of the read at 2: %v", err)
			}
			if result.Stale != newer || len(result.Held)+len(result.Freed) != 0 {
				t.Fatalf("the read at 2 returned %+v, want stale=%v and no held or freed links", result, newer)
			}
			linkedAll(t, rig, reconcileRunning, "the read at 2", want...)
		})
	}
}
