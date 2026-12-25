package main

import (
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A head whose status list the backfill cuts at 10 pages holds that head alone, not the CI lane.
// After activation 3, C is an open head with no row whose 11 pages of statuses GitHub made after
// the activation; H, an open head held by a status made before the activation, whose list holds a
// newer one; W, an open head with no row and one check run. A full run reads all three and records
// the activation's full backfill (backfill_completed_at), though it cut C's list, and its last line
// ends `full backfill of activation 3 recorded`. Then no head reads lane_not_backfilled: H and W,
// each covered, read whole, while C reads one gap, a hold of the head by its statuses alone
// (head_before_activation, FromStatus), though each status the run published of it is GitHub's
// newest of its context. A second full run, with C's list 2 pages long, reads C to the list's end
// and covers it, and C reads whole.
//
// Mutants (each fails): the completion withheld while a list was cut (H and W read
// lane_not_backfilled, and the last line says it is not recorded); no hold of the cut head (C
// reads whole after the first run); the hold caused by checks (C's gap is not of its statuses
// alone); a hold a later complete read does not end (C still reads not whole after the second run).
func TestACutStatusListHoldsItsHeadAloneAndTheRunRecordsItsActivation(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "cut-head-suspend")
	rig.activate(3, "cut-head-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	c, h, w := backfillSHA(1), backfillSHA(2), backfillSHA(3)
	rig.openPR(1, c)
	rig.openPR(2, h)
	rig.openPR(3, w)

	cut := make([]map[string]any, 1100)
	for n := range cut {
		cut[n] = fakeStatusAt(int64(20000-n), fmt.Sprintf("ci/page%d", n/100+1), "success",
			after(50*time.Minute-time.Duration(n)*time.Second), "legion-bot[bot]", 77)
	}
	rig.github.head(c, &fakeHead{statuses: cut})
	rig.storeStatusAt(h, "ci/h", "success", 2001, after(-20*time.Minute))
	rig.github.head(h, &fakeHead{statuses: []map[string]any{
		fakeStatusAt(2002, "ci/h", "failure", after(10*time.Minute), "h-ci[bot]", 2),
		fakeStatusAt(2001, "ci/h", "success", after(-20*time.Minute), "legion-bot[bot]", 77),
	}})
	rig.github.head(w, &fakeHead{
		runs:   []map[string]any{fakeRunAt(301, 31, w, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
		suites: []map[string]any{fakeSuiteAt(31, w, 1, otherCIApp, after(10*time.Minute))},
	})
	if rig.known(c) || rig.known(w) || rig.whole(h) || !rig.laneNotBackfilled(h) {
		t.Fatalf("before the run C reads known %t, W known %t, H whole %t with gaps %+v; want neither known, H not whole and %s",
			rig.known(c), rig.known(w), rig.whole(h), rig.record(h).Missing, cievents.GapLaneNotBackfilled)
	}

	completion := regexp.MustCompile(`(?m)^ci-backfill: started .*; (full backfill of activation \d+ (?:recorded|not recorded: .*))$`)
	backfill := func(name string, want stepCounts) {
		t.Helper()
		code, out := rig.run("--steady-hour", "acme=5400")
		t.Logf("%s:\n%s", name, out)
		if code != 0 {
			t.Fatalf("%s exited %d, want 0", name, code)
		}
		if got := countsOf(lastLine(t, out)); got != want {
			t.Errorf("%s's last line counts %+v, want %+v", name, got, want)
		}
		if match := completion.FindStringSubmatch(out); match == nil || match[1] != "full backfill of activation 3 recorded" {
			t.Errorf("%s's last line ends %q, want `full backfill of activation 3 recorded`", name, match)
		}
		var recorded bool
		if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null from ci_lane_controls where generation = 3`).
			Scan(&recorded); err != nil {
			t.Fatalf("read the backfill completion of activation 3: %v", err)
		}
		if !recorded {
			t.Errorf("after %s activation 3 records no completed full backfill", name)
		}
	}

	backfill("the first run", stepCounts{listed: 3, read: 3, covered: 2, held: 1, published: 15, notWhole: 1, capped: 1})
	if got, want := statusPages(rig.github.seen(), c), "[1 2 3 4 5 6 7 8 9 10]"; fmt.Sprint(got) != want {
		t.Errorf("the first run read pages %v of C's status list, want %s", got, want)
	}
	for _, sha := range []string{h, w} {
		if got := rig.record(sha); !got.Known || !got.Whole() {
			t.Errorf("after the first run %s is known %t with gaps %+v, want whole", sha, got.Known, got.Missing)
		}
	}
	held := []cievents.Gap{{Reason: cievents.GapHeadBeforeActivation, FromStatus: true}}
	if got := rig.record(c).Missing; !slices.Equal(got, held) {
		t.Errorf("after the first run C reads the gaps %+v, want %+v alone: its status list was cut at 10 pages", got, held)
	}
	if got := rig.heldStatus(c, "ci/page10"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("after the first run C's ci/page10, on page 10, is held as %+v, want success", got)
	}
	if got := rig.heldStatus(c, "ci/page11"); got.held {
		t.Errorf("after the first run C's ci/page11, on page 11 alone, is held as %+v, want none", got)
	}

	rig.github.head(c, &fakeHead{statuses: cut[:150]})
	rig.clock.Advance(time.Hour)
	backfill("the second run", stepCounts{listed: 3, read: 1, covered: 1, published: 3})
	for _, sha := range []string{c, h, w} {
		if got := rig.record(sha); !got.Known || !got.Whole() {
			t.Errorf("after the second run %s is known %t with gaps %+v, want whole", sha, got.Known, got.Missing)
		}
	}
}
