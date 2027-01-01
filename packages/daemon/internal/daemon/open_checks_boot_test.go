package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const openChecksRepairLine = "gave open production check looks a look id and a new task, and open checks the generation they opened at"

// 20261223090502_merged_into_base_rows_removed turns a saved wait of a done issue into a production
// check with look 1 open and no look id, at the issue's generation. It may record the plan task whose
// merge the check follows, but it queues no start of the checker's look, and leaves the look id and
// that start to the boot's repair. A project that upgrades to the task workflow from a release
// before that migration boots with such a check, and only the boot starts its look.
func TestTheBootStartsTheLookOfTheCheckASavedWaitBecame(t *testing.T) {
	t.Parallel()
	rig := newCheckWakeRig(t)
	if tag, err := rig.pool.Exec(context.Background(), `update production_checks
		set role = 'tester', look_open = true, opened_generation = 1, generation = 1, task = '',
			look_id = null, look_id_look = null, look_id_opened_at = null
		where issue = $1`, rig.root); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give %s's check the shape the saved-wait migration writes: %v (%d rows)", rig.root, err, tag.RowsAffected())
	}
	rig.hold = func(row record.OutboxRow) bool {
		return row.Kind == record.OutboxKindSupervise && row.Issue == rig.root
	}
	rig.boot(t)

	check := rig.check(t)
	if check.CurrentLookID() == "" || check.Looks != 1 || !check.LookOpen || !check.Open() {
		t.Fatalf("the check after the boot = look %d (open %v, check open %v) with look id %q, want look 1 open with a look id of its own: the boot left the look a saved wait became with no id and no task",
			check.Looks, check.LookOpen, check.Open(), check.CurrentLookID())
	}
	var starts []queuedStart
	for _, start := range queuedStarts(t, rig.pool, rig.root) {
		if start.request.CheckLook > 0 {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("the look starts of %s after the boot = %+v, want exactly one: the start of look 1 that the repair queues with the look id it gave", rig.root, starts)
	}
	start := starts[0].request
	if start.Role != check.Role || start.CheckLook != check.Looks || !start.CheckOpenedAt.Equal(check.OpenedAt) ||
		start.LookID != check.CurrentLookID() || !start.LookReissue {
		t.Fatalf("the queued look start = %s look %d of the check opened at %s with look id %q (reissue %v), want %s look %d of the check opened at %s with the check's look id %q (reissue true)",
			start.Role, start.CheckLook, start.CheckOpenedAt, start.LookID, start.LookReissue, check.Role, check.Looks, check.OpenedAt, check.CurrentLookID())
	}
	for _, line := range strings.Split(rig.logs.String(), "\n") {
		if strings.Contains(line, `"msg":"`+openChecksRepairLine+`"`) {
			if !strings.Contains(line, `"looks":1`) || !strings.Contains(line, `"generations":0`) {
				t.Fatalf("the boot's repair line = %s, want one look given an id and no check given a generation", line)
			}
			return
		}
	}
	t.Fatalf("the boot logged no repair of the open production checks\nlog:\n%s", rig.logs.String())
}
