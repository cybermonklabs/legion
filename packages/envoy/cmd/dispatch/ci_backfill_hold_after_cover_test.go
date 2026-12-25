package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A hold a run writes after an earlier run covered the head holds the head until a later cover:
// a cover ends only the holds before it. After activation 3, H is an open head with no row whose
// check run, suite and one status, ci/held, GitHub made after the activation. A full run reads H
// whole and covers it. Then the record holds ci/early of H, last stored before a recorded lane gap
// that ends after ci/held was stored, so ci/early alone reads incomplete. A --statuses-only run
// reads H's status list for its two held contexts: GitHub's newest ci/early on page 1, which it
// publishes, and ci/held on page 11, past its 10-page cap. The run holds H by its statuses, and H
// reads held though the full run covered it, not whole. A full run with H's list on one page reads
// that list, covers H again, and H reads whole.
//
// Mutant (fails): a hold skipped, or ended, where a cover of the activation exists (H reads whole
// after the --statuses-only run, with ci/held never reached, and the next full run skips it).
func TestAHoldAfterACoverHoldsTheHeadUntilALaterCover(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "after-cover-suspend")
	rig.activate(3, "after-cover-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	h := backfillSHA(1)
	rig.openPR(1, h)
	checks := func(statuses []map[string]any) *fakeHead {
		return &fakeHead{
			runs:     []map[string]any{fakeRunAt(301, 31, h, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
			suites:   []map[string]any{fakeSuiteAt(31, h, 1, otherCIApp, after(10*time.Minute))},
			statuses: statuses,
		}
	}
	held := fakeStatusAt(3001, "ci/held", "success", after(12*time.Minute), "held-ci[bot]", 7)
	rig.github.head(h, checks([]map[string]any{held}))
	args := []string{"--steady-hour", "acme=5400"}

	code, out := rig.run(args...)
	t.Logf("the first full run:\n%s", out)
	if code != 0 {
		t.Fatalf("the first full run exited %d, want 0", code)
	}
	if line := lastLine(t, out); line.covered != 1 {
		t.Fatalf("the first full run covered %d heads, want H", line.covered)
	}
	if !rig.whole(h) {
		t.Fatalf("after the first full run H reads gaps %+v, want whole", rig.record(h).Missing)
	}

	now := time.Now().UTC()
	rig.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, 'ci/early', 4001, 'pending', $3, $4, $4, $4, 1, 1, 'seeded-ci/early')`,
		backfillRepo, h, after(20*time.Minute), now.Add(-2*time.Hour))
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		select stream_epoch, last_applied_seq + 1, last_applied_seq + 5, $1, $2 from ci_event_positions where durable = $3 and worker = 0`,
		now.Add(-90*time.Minute), now.Add(-time.Hour), bus.DispatchCICopiesPosition)
	if gap, ok := rig.touched(h, "ci/early"); !ok || gap.Reason != cievents.GapStatusBeforeLaneGap {
		t.Fatalf("before the --statuses-only run H's ci/early reads %+v (touched %t), want %s", gap, ok, cievents.GapStatusBeforeLaneGap)
	}
	if gap, ok := rig.touched(h, "ci/held"); ok {
		t.Fatalf("before the --statuses-only run H's ci/held reads %+v, want no gap: the lane gap ended after it was stored", gap)
	}
	long := slices.Concat(statusSeries(5999, "ci/early", "success", after(30*time.Minute), "early-ci[bot]", 8, 1000),
		[]map[string]any{held})
	rig.github.head(h, checks(long))
	rig.clock.Advance(time.Hour)
	seen := len(rig.github.seen())
	code, out = rig.run(append([]string{"--statuses-only"}, args...)...)
	t.Logf("the --statuses-only run:\n%s", out)
	if code != 0 {
		t.Fatalf("the --statuses-only run exited %d, want 0", code)
	}
	if got := statusPages(rig.github.seen()[seen:], h); fmt.Sprint(got) != "[1 2 3 4 5 6 7 8 9 10]" {
		t.Fatalf("the --statuses-only run read pages %v of H's status list, want 1 to 10", got)
	}
	if line := lastLine(t, out); line.capped != 1 || line.unreached != 1 {
		t.Errorf("the --statuses-only run's last line counts %d lists stopped at 10 pages and %d contexts not reached, want 1 and 1",
			line.capped, line.unreached)
	}
	if got := rig.heldStatus(h, "ci/early"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("after the --statuses-only run H's ci/early is held as %+v, want GitHub's newest, success", got)
	}
	if gaps := backfillGaps(rig.record(h)); !slices.Contains(gaps, cievents.Gap{Reason: cievents.GapHeadBeforeActivation, FromStatus: true}) {
		t.Errorf("after the --statuses-only run H reads the gaps %+v, want it held by its statuses: its list stopped before ci/held, after the cover", gaps)
	}

	rig.github.head(h, checks([]map[string]any{long[0], held}))
	rig.clock.Advance(time.Hour)
	seen = len(rig.github.seen())
	code, out = rig.run(args...)
	t.Logf("the second full run:\n%s", out)
	if code != 0 {
		t.Fatalf("the second full run exited %d, want 0", code)
	}
	if got := statusPages(rig.github.seen()[seen:], h); fmt.Sprint(got) != "[1]" {
		t.Errorf("the second full run read pages %v of H's status list, want [1]: H was held", got)
	}
	if got := rig.record(h); !got.Known || !got.Whole() {
		t.Errorf("after the second full run H is known %t with gaps %+v, want whole", got.Known, got.Missing)
	}
}
