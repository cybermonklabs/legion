package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A --statuses-only run that stops a head's status list at 10 pages holds the head before it
// publishes any status of the list, so a run that stops between the two leaves the head held. After
// activation 3, C is an open head whose record holds two statuses made after the activation:
// ci/gapped, last stored before a recorded lane gap, so it alone reads incomplete, and ci/held. GitHub
// holds C's newest ci/gapped on page 1 and ci/held on page 11. The database refuses the hold of a cut
// status list, as a run killed at that point leaves it unwritten; the --statuses-only run exits 1,
// and C reads not whole, ci/gapped still incomplete. With the hold allowed again and C's list on
// one page, a full run reads C, covers it, and C reads whole.
//
// Mutant (fails): the statuses of the cut list published before its hold (ci/gapped's newest status
// reaches the record without the hold, so C reads whole and the full run skips it).
func TestACutListsHoldIsWrittenBeforeItsStatuses(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "cut-first-suspend")
	rig.activate(3, "cut-first-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	c := backfillSHA(1)
	rig.openPR(1, c)
	now := time.Now().UTC()
	rig.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, 'ci/gapped', 4001, 'pending', $3, $4, $4, $4, 1, 1, 'seeded-ci/gapped'),
			($1, 1, $2, 'ci/held', 4002, 'success', $3, $5, $5, $5, 1, 1, 'seeded-ci/held')`,
		backfillRepo, c, after(20*time.Minute), now.Add(-2*time.Hour), now)
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		select stream_epoch, last_applied_seq + 1, last_applied_seq + 5, $1, $2 from ci_event_positions where durable = $3 and worker = 0`,
		now.Add(-90*time.Minute), now.Add(-time.Hour), bus.DispatchCICopiesPosition)
	if gap, ok := rig.touched(c, "ci/gapped"); !ok || gap.Reason != cievents.GapStatusBeforeLaneGap {
		t.Fatalf("before the runs C's ci/gapped reads %+v (touched %t), want %s", gap, ok, cievents.GapStatusBeforeLaneGap)
	}
	if gap, ok := rig.touched(c, "ci/held"); ok {
		t.Fatalf("before the runs C's ci/held reads %+v, want no gap", gap)
	}
	held := fakeStatusAt(4002, "ci/held", "success", after(20*time.Minute), "held-ci[bot]", 7)
	long := slices.Concat(statusSeries(5999, "ci/gapped", "success", after(30*time.Minute), "gapped-ci[bot]", 8, 1000),
		[]map[string]any{held})
	rig.github.head(c, &fakeHead{statuses: long})
	rig.exec(`create function backfill_test_refuse_cut_hold() returns trigger language plpgsql as $$
		begin
			if new.cause_delivery like 'backfill:status_list:%' then
				raise exception 'the test refuses the hold of a cut status list';
			end if;
			return new;
		end $$`)
	rig.exec(`create trigger backfill_test_refuse_cut_hold before insert on ci_lane_head_kind_holds
		for each row execute function backfill_test_refuse_cut_hold()`)
	args := []string{"--steady-hour", "acme=5400"}

	code, out := rig.run(append([]string{"--statuses-only"}, args...)...)
	t.Logf("the --statuses-only run:\n%s", out)
	if code != 1 {
		t.Errorf("the --statuses-only run exited %d, want 1: the database refused its hold", code)
	}
	if rig.whole(c) {
		t.Errorf("after the --statuses-only run C reads whole, want not whole: its list stopped at 10 pages and no hold was written")
	}
	if gap, ok := rig.touched(c, "ci/gapped"); !ok {
		t.Errorf("after the --statuses-only run C's ci/gapped reads complete (%+v), want the run to have published nothing of the cut list", gap)
	}

	rig.exec(`drop trigger backfill_test_refuse_cut_hold on ci_lane_head_kind_holds`)
	rig.github.head(c, &fakeHead{statuses: []map[string]any{long[0], held}})
	rig.clock.Advance(time.Hour)
	seen := len(rig.github.seen())
	code, out = rig.run(args...)
	t.Logf("the full run:\n%s", out)
	if code != 0 {
		t.Fatalf("the full run exited %d, want 0", code)
	}
	if got := statusPages(rig.github.seen()[seen:], c); fmt.Sprint(got) != "[1]" {
		t.Errorf("the full run read pages %v of C's status list, want [1]", got)
	}
	if got := rig.record(c); !got.Known || !got.Whole() {
		t.Errorf("after the full run C is known %t with gaps %+v, want whole", got.Known, got.Missing)
	}
}
