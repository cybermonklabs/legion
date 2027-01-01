package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// 20261223090502_merged_into_base_rows_removed turns a saved wait of a done issue into a production
// check with look 1 open and no look id, at the issue's generation, and queues no start of the
// checker's look. A project that upgrades to the task workflow from a release before that migration
// boots with such a check. The daemon runs no production look, so the boot closes it as not run and
// starts no look.
func TestTheBootClosesTheCheckASavedWaitBecameAndStartsNoLook(t *testing.T) {
	t.Parallel()
	rig := newCheckWakeRig(t)
	if tag, err := rig.pool.Exec(context.Background(), `update production_checks
		set role = 'tester', look_open = true, opened_generation = 1, generation = 1, task = '',
			look_id = null, look_id_look = null, look_id_opened_at = null
		where issue = $1`, rig.root); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give %s's check the shape the saved-wait migration writes: %v (%d rows)", rig.root, err, tag.RowsAffected())
	}
	if check := rig.check(t); !check.Open() || !check.LookOpen {
		t.Fatalf("premise: the check before the boot = %+v, want it open with look 1 open", check)
	}
	rig.hold = func(row record.OutboxRow) bool {
		return row.Kind == record.OutboxKindSupervise && row.Issue == rig.root
	}
	rig.boot(t)

	if check := rig.check(t); check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.CurrentLookID() != "" || check.Looks != 1 {
		t.Fatalf("the check after the boot = look %d (open %v, check open %v, outcome %q) with look id %q, want it closed as not run at look 1 with no look id: the daemon runs no production look",
			check.Looks, check.LookOpen, check.Open(), check.Outcome, check.CurrentLookID())
	}
	var starts, testers int
	if err := rig.pool.QueryRow(context.Background(), `select
			(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester'),
			(select count(*) from claims where issue = $1 and role = 'tester')`, rig.root).Scan(&starts, &testers); err != nil {
		t.Fatalf("read the look starts and tester claims of %s: %v", rig.root, err)
	}
	if starts != 0 || testers != 0 {
		t.Fatalf("after the boot %s has %d tester start rows and %d tester claims, want none: the boot starts no look", rig.root, starts, testers)
	}
}
