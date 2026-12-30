package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A full run that publishes the missing check run of a head the record already holds, and stops
// before it reads the head's status list, leaves the head held, so a later run reads its statuses
// before it records the activation's full backfill. After activation 3, K is an open head whose
// record holds one check run of a suite of two runs, each made after the activation, so its only
// gap is that suite short of a run and no hold of the activation rule; GitHub holds both runs, the
// suite and one status of K, each made after the activation. The first full run publishes K's runs
// and suite, which the CI intake applies, after which K would read whole by its checks alone; then
// K's status list answers GitHub's rate limit, or the run's own context ends as it asks for that
// list. The run exits 1 and records no completion, and K reads held as a whole
// (head_before_activation) by one hold. A second full run, with GitHub answering K's status list,
// reads that list, covers K, records the activation's full backfill, and K reads whole with its
// status.
//
// Mutant (fails): a head the record knows and does not hold read without a hold before its first
// answer (K reads whole after the first run, and the second run skips it and records the completion
// with K's statuses never read).
func TestARunStoppedBeforeAKnownHeadsStatusListLeavesTheHeadHeld(t *testing.T) {
	for _, row := range []struct {
		name    string
		limited bool
	}{
		{name: "its status list answers a rate limit", limited: true},
		{name: "the run's context ends as it asks for the status list"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			rig.suspend(2, "known-suspend")
			rig.activate(3, "known-activate")
			activation := rig.moveLaneControl(3, time.Hour)
			after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
			k := backfillSHA(1)
			rig.openPR(1, k)
			rig.storeSuiteAt(k, 21, 2, after(10*time.Minute))
			rig.storeCheckRunAt(k, 201, 21, "build", after(10*time.Minute), after(11*time.Minute))
			answering := func() *fakeHead {
				return &fakeHead{
					runs: []map[string]any{
						fakeRunAt(201, 21, k, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute)),
						fakeRunAt(202, 21, k, "test", otherCIApp, after(10*time.Minute), after(12*time.Minute)),
					},
					suites:   []map[string]any{fakeSuiteAt(21, k, 2, otherCIApp, after(10*time.Minute))},
					statuses: []map[string]any{fakeStatusAt(2001, "ci/k", "success", after(13*time.Minute), "k-ci[bot]", 7)},
				}
			}
			stopping := answering()
			if row.limited {
				stopping.failList, stopping.failStatus = "statuses", http.StatusForbidden
			}
			rig.github.head(k, stopping)
			held := func(gap cievents.Gap) bool {
				return gap.Reason == cievents.GapHeadBeforeActivation || gap.Reason == cievents.GapBeforeActivation
			}
			if gaps := backfillGaps(rig.record(k)); !rig.known(k) || len(gaps) == 0 || slices.ContainsFunc(gaps, held) {
				t.Fatalf("before the runs K is known %t with gaps %+v; want known, not whole, and held by no rule of the activation",
					rig.known(k), gaps)
			}
			completed := func() bool {
				t.Helper()
				var recorded bool
				if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null from ci_lane_controls where generation = 3`).
					Scan(&recorded); err != nil {
					t.Fatalf("read the backfill completion of activation 3: %v", err)
				}
				return recorded
			}
			args := []string{"--steady-hour", "acme=5400"}

			var code int
			var out string
			if row.limited {
				code, out = rig.run(args...)
			} else {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				rig.github.onRequest = func(request backfillRequest) {
					if strings.HasSuffix(request.path, "/"+k+"/statuses") {
						cancel()
					}
				}
				var buffer bytes.Buffer
				code = runCIBackfill(ctx, args, envGetter(rig.env), &buffer, &buffer, rig.clock, rig.network)
				out = buffer.String()
			}
			t.Logf("the first run:\n%s", out)
			if code != 1 {
				t.Errorf("the first run exited %d, want 1: it read none of K's status list", code)
			}
			if completed() {
				t.Errorf("after the first run activation 3 records a completed full backfill, though the run read none of K's status list")
			}
			testwait.Until(t, "the CI intake to apply the run the first run published of K", func() (string, bool) {
				rows := rig.deliveries()
				return fmt.Sprint(rows), rows["check_run:202"] != ""
			})
			if gaps := backfillGaps(rig.record(k)); !slices.ContainsFunc(gaps, func(gap cievents.Gap) bool { return gap.Reason == cievents.GapHeadBeforeActivation }) {
				t.Errorf("after the first run K reads the gaps %+v, want %s: the run published its checks and read none of its statuses",
					gaps, cievents.GapHeadBeforeActivation)
			}
			if got := rig.headHolds(3, backfillRepo, k); len(got) != 1 {
				t.Errorf("after the first run K is held by %v, want one hold", got)
			}

			rig.exec(`delete from github_rate_limits`)
			rig.github.mu.Lock()
			rig.github.onRequest = nil
			rig.github.mu.Unlock()
			rig.github.head(k, answering())
			rig.clock.Advance(time.Hour)
			seen := len(rig.github.seen())
			code, out = rig.run(args...)
			t.Logf("the second run:\n%s", out)
			if code != 0 {
				t.Fatalf("the second run exited %d, want 0", code)
			}
			if got := statusPages(rig.github.seen()[seen:], k); fmt.Sprint(got) != "[1]" {
				t.Errorf("the second run read pages %v of K's status list, want [1]: no run had read it", got)
			}
			if want := "full backfill of activation 3 recorded"; lastLine(t, out).completion != want {
				t.Errorf("the second run's last line ends %q, want %q", lastLine(t, out).completion, want)
			}
			if !completed() {
				t.Errorf("after the second run activation 3 records no completed full backfill")
			}
			if got := rig.record(k); !got.Known || !got.Whole() {
				t.Errorf("after the second run K is known %t with gaps %+v, want whole", got.Known, got.Missing)
			}
			if got := rig.heldStatus(k, "ci/k"); got != (heldStatus{state: "success", held: true}) {
				t.Errorf("after the second run K's ci/k is held as %+v, want success", got)
			}
		})
	}
}
