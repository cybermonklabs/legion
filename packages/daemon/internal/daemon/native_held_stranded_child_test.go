package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestAHeldStrandedChildAlreadyRecordedAtTodoReentersOnItsOwnLaterMove: writeChild was left at done
// while writeRoot was away, with its status and its Dispatch status both todo, and writeRoot's stop
// holds it from its notice at its own 6. writeRoot comes back on its own resume, which leaves
// writeChild held. A person's retitle at 8 while at todo leaves the hold. A person's move to todo at
// 9 is a real status change on a record that already reads todo: the custody write clears the hold
// on it, and the same move must re-enter writeChild in its live tree once, at generation 2 named by 9.
func TestAHeldStrandedChildAlreadyRecordedAtTodoReentersOnItsOwnLaterMove(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	retitle := fields()
	retitle["title"], retitle["changed"] = "a new title", []string{"title"}
	notice := issueEvent(writeChild, 6, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	stranded := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := tx.Exec(ctx, `update issues set status = 'todo', dispatch_status = 'todo' where key = $1`, writeChild); err != nil {
			return err
		}
		if _, err := records.MarkStopped(ctx, tx, []string{writeRoot, writeChild}, writeRoot); err != nil {
			return err
		}
		_, err := records.ClaimStopSeen(ctx, tx, writeChild, writeRoot, 8, time.Now())
		return err
	}
	r := newHeldChildRig(t, []json.RawMessage{notice, nativeStatusMove(writeChild, 8, person, "todo", retitle),
		nativeStatusMove(writeChild, 9, person, "todo", fields())}, 5, stranded)
	r.notice(6)
	r.held("after its notice at 6 of writeRoot's stop", writeRoot, 6)

	seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.ResumeStopped(ctx, tx, writeRoot)
		return err
	})
	if root := readIssue(t, r.w.pool, writeRoot); root.StoppedBy != "" {
		t.Fatalf("premise: %s after its own resume is stopped by %q; want no hold", writeRoot, root.StoppedBy)
	}
	r.held("after writeRoot's own resume", writeRoot, 6)

	r.event("todo", 8)
	r.held("after a person's retitle at 8 while at todo", writeRoot, 6)
	if got := readIssue(t, r.w.pool, writeChild); got.Phase != phase.Done || got.Status != "todo" || got.DispatchStatus != "todo" {
		t.Fatalf("premise: %s before the person's move = phase %s, status %q, Dispatch status %q; want done with both statuses todo",
			writeChild, got.Phase, got.Status, got.DispatchStatus)
	}

	r.event("todo", 9)
	r.resumed("after the person's move to todo at 9, on a record that already reads todo", 9)
}
