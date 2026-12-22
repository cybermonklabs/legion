package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAReconcileTickStartsAndClosesAChildWithNoController(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		registered bool
	}{
		{name: "no-controller"},
		{name: "registered-controller", registered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			client := &tickDispatch{}
			w := tickRuntime(t, pool, client)
			if tc.registered {
				registerProjectController(t, pool, "CAPTURE")
			}

			const root, child, blocker, unrelated = "CAPTURE-60", "CAPTURE-61", "CAPTURE-62", "CAPTURE-63"
			seedLiveTree(t, pool, root)
			seedTickMirror(t, pool, root, "in_progress", 1)
			seedTickMirror(t, pool, blocker, "in_progress", 1)

			// The fact release_children applies once the architect's todo write lands in Dispatch.
			// A blocker keeps the child admitted without a slot, so applying the release cannot start it.
			release := dispatch.Issue{Key: child, Project: "CAPTURE", Title: child, Status: "todo", Parent: new(root),
				Rank: "B", ResolvedRepo: "acme/widgets", LastSeq: 2, BlockedBy: []string{blocker}}
			fact := intake.ObservedIssue(release)
			event := intake.OwnStatusWrite(release, claim.RoleArchitect, "")
			fact.Delivered = &event
			applyFact(t, pool, "api", "architect-child-release", fact, w.handlers...)
			if got := recordOf(t, pool, w.records, child); got.Phase != phase.Admitted || got.Tree != root {
				t.Fatalf("architect's release left %s at %s in %s, want admitted in %s before the tick", child, got.Phase, got.Tree, root)
			}
			if slots := tickSlotted(t, pool); len(slots) != 0 {
				t.Fatalf("admission slots with %s waiting for its child and %s blocked = %v, want none", root, child, slots)
			}

			// S5 wakes a registered controller when the parent frees its slot and when an
			// unlabelled issue moves to todo while that slot is still free.
			applyFact(t, pool, "dispatch", "unlabelled-todo", intake.DispatchIssue{
				Key: unrelated, Title: unrelated, Type: "issue.updated", Status: "todo", Seq: 1,
				ResolvedRepo: "acme/widgets", Rank: "C",
			}, w.handlers...)

			// No event arrives for the blocker's close. The same tick mirrors the new listing
			// and starts the child from its existing release. No rank reader runs between them.
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{child}, nil)
			listed := dispatch.IssueSummary{Key: child, Title: child, Status: "todo", Parent: new(root), Rank: "B",
				LastSeq: 3, ResolvedRepo: "acme/widgets", BlockedBy: []string{blocker}}
			client.summaries = []dispatch.IssueSummary{listed, {Key: blocker, Status: "done", LastSeq: 2}}
			at := time.Now()
			w.applyReconcileTick(ctx, at)
			started := recordOf(t, pool, w.records, child)
			if started.Phase != phase.Planning || started.Status != "in_progress" {
				t.Fatalf("child start: %s after the tick = %s/%s, want planning/in_progress", child, started.Phase, started.Status)
			}
			if row := tickMirrored(t, pool)[child]; row.Status != "todo" || row.Seq != 3 || row.Parent != root {
				t.Fatalf("child start: tick mirrored %s as %+v, want the architect's todo under %s at sequence 3", child, row, root)
			}
			if slots := tickSlotted(t, pool); !slices.Equal(slots, []string{child}) {
				t.Fatalf("child start: admission slots = %v, want [%s]", slots, child)
			}
			var plannerStart bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from outbox
				where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'role' = 'planner')`,
				child, string(record.OutboxKindSupervise)).Scan(&plannerStart); err != nil {
				t.Fatalf("read the queued planner start of %s: %v", child, err)
			}
			if !plannerStart {
				t.Fatalf("child start: the tick queued no planner start for %s", child)
			}

			// Skip the intervening work, not the close: the recorded merge and its fresh
			// checks answer leave a verifying child that only the next tick will judge.
			seedReconcileCutoverClose(t, pool, started)
			listed.Status, listed.LastSeq, listed.BlockedBy = "testing", 4, nil
			client.summaries = []dispatch.IssueSummary{listed}
			w.applyReconcileTick(ctx, at.Add(time.Second))

			if got := recordOf(t, pool, w.records, child); got.Phase != phase.Done || got.Status != "done" || got.ClosedOnChecksAt == nil {
				t.Fatalf("child close: %s after the tick = %s/%s, closed on checks at %v; want done/done from its checks", child, got.Phase, got.Status, got.ClosedOnChecksAt)
			}
			if slots := tickSlotted(t, pool); slices.Contains(slots, child) {
				t.Fatalf("child close: %s still holds an admission slot in %v", child, slots)
			}
			var writes int
			if err := pool.QueryRow(ctx, `select count(*) from outbox
				where issue = $1 and kind = $2 and payload->>'kind' = $3 and payload->>'status' = 'done'`,
				child, string(record.OutboxKindDispatchStatus), string(record.CloseStatusRow)).Scan(&writes); err != nil {
				t.Fatalf("read the queued close of %s: %v", child, err)
			}
			if writes != 1 {
				t.Fatalf("child close: %d queued Dispatch writes of done for %s, want one", writes, child)
			}

			// Read the pending automatic board wakes, not other outbox rows such as
			// router reports, architect notices or messages someone sent directly.
			pending, err := store.ReadOnly(ctx, pool, "read pending controller board wakes", func(ctx context.Context, tx pgx.Tx) ([]record.NoticeKind, error) {
				var kinds []record.NoticeKind
				for _, kind := range []record.NoticeKind{"slot-free", "tick", "todo"} {
					queued, err := w.records.ControllerNoticePending(ctx, tx, "CAPTURE", kind, "", "", "")
					if err != nil {
						return nil, err
					}
					if queued {
						kinds = append(kinds, kind)
					}
				}
				return kinds, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 0 {
				t.Fatalf("pending automatic board wakes for the CAPTURE controller = %v, want none", pending)
			}
		})
	}
}

func seedReconcileCutoverClose(t *testing.T, pool *store.Pool, child record.Issue) {
	t.Helper()
	records := record.NewStore()
	readAt := time.Now().UTC()
	answer := jsonOf(t, record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child.Key}})
	child.Status, child.DispatchStatus = "testing", "testing"
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, child, phase.Verifying); err != nil {
			return err
		}
		merge := record.Merge{Number: 1, Head: "child-head", SHA: "child-merge", Base: "main", Repo: child.Repo, MergedAt: readAt.Add(-time.Second)}
		if written, err := records.PutMergeSnapshot(ctx, tx, child.Key, merge); err != nil || !written {
			return fmt.Errorf("store the merge: written %t, %v", written, err)
		}
		if written, err := records.PutCheckRead(ctx, tx, record.CheckRead{
			Issue: child.Key, Generation: child.Generation, ReadAt: readAt, RecordedAt: readAt, Answer: []byte(answer),
		}); err != nil || !written {
			return fmt.Errorf("store the checks answer: written %t, %v", written, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s in verifying with its merge and checks answer: %v", child.Key, err)
	}
}

func TestAReconcileTickRereadsBlockers(t *testing.T) {
	t.Parallel()
	const root, blocker = "CAPTURE-70", "CAPTURE-71"
	pool := isolatedOutboxPool(t)
	client := &tickDispatch{issues: map[string]dispatch.Issue{
		blocker: {Key: blocker, Project: "CAPTURE", Status: "done", LastSeq: 2},
	}}
	w := tickRuntime(t, pool, client)
	seedWaitingRoot(t, pool, root, "A")
	seedTickMirror(t, pool, root, "todo", 1, blocker)
	seedTickMirror(t, pool, blocker, "in_progress", 1)
	seedFixtureRank(t, pool, "CAPTURE", nil, []string{root}, nil)
	if slots := tickSlotted(t, pool); len(slots) != 0 {
		t.Fatalf("admission slots before the tick = %v, want none while %s is still open in the mirror", slots, blocker)
	}

	w.applyReconcileTick(t.Context(), time.Now())

	if row := tickMirrored(t, pool)[blocker]; row.Status != "done" || row.Seq != 2 {
		t.Fatalf("blocker reread: %s in the mirror = %q at %d, want the tick's Dispatch read (done at 2)", blocker, row.Status, row.Seq)
	}
	if slots := tickSlotted(t, pool); !slices.Equal(slots, []string{root}) {
		t.Fatalf("blocker reread: admission slots = %v, want [%s] after its blocker closed", slots, root)
	}
}
