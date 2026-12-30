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

// A full run that stops after it published a head's checks and before it read the head's status
// list leaves the head held, so a later run reads its statuses before it records the activation's
// full backfill. After activation 3, S is an open head of acme/widgets with no row; GitHub holds one
// completed check run of S and its suite, and one status of S, each made after the activation. W is
// an open head the record holds whole from facts made after the activation. The first full run
// publishes S's run and suite, which the CI intake applies, after which S would read whole by its
// checks alone; then S's status list answers GitHub's rate limit, or the run's own context ends as
// it asks for that list. The run exits 1 and records no completion, and S reads held as a whole
// (head_before_activation) by one hold of its own. Once the limit is lifted, a second full run, with
// GitHub answering S's status list, reads that list, covers S, records the activation's full
// backfill, and S reads whole with its status. Neither run reads W.
//
// Mutants (each fails): no hold of S before the run publishes its first answer (S reads whole after
// the first run, and the second run skips it and records the completion with S's statuses never
// read); every listed head read whatever its record reads (W is read).
func TestARunStoppedBeforeAHeadsStatusListLeavesTheHeadHeldUntilALaterRunReadsIt(t *testing.T) {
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
			rig.suspend(2, "stopped-suspend")
			rig.activate(3, "stopped-activate")
			activation := rig.moveLaneControl(3, time.Hour)
			after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
			w, s := backfillSHA(1), backfillSHA(2)
			rig.openPR(1, w)
			rig.openPR(2, s)
			rig.storeRunAt(w, 401, 41, "build", after(10*time.Minute))
			answering := func() *fakeHead {
				return &fakeHead{
					runs:     []map[string]any{fakeRunAt(301, 31, s, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
					suites:   []map[string]any{fakeSuiteAt(31, s, 1, otherCIApp, after(10*time.Minute))},
					statuses: []map[string]any{fakeStatusAt(3001, "ci/s", "success", after(12*time.Minute), "s-ci[bot]", 7)},
				}
			}
			stopping := answering()
			if row.limited {
				stopping.failList, stopping.failStatus = "statuses", http.StatusForbidden
			}
			rig.github.head(s, stopping)
			if !rig.whole(w) || rig.known(s) {
				t.Fatalf("before the runs W reads whole %t with gaps %+v and S known %t; want W whole and S with no row",
					rig.whole(w), rig.record(w).Missing, rig.known(s))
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
					if strings.HasSuffix(request.path, "/"+s+"/statuses") {
						cancel()
					}
				}
				var buffer bytes.Buffer
				code = runCIBackfill(ctx, args, envGetter(rig.env), &buffer, &buffer, rig.clock, rig.network)
				out = buffer.String()
			}
			t.Logf("the first run:\n%s", out)
			if code != 1 {
				t.Errorf("the first run exited %d, want 1: it read none of S's status list", code)
			}
			if row.limited {
				line := lastLine(t, out)
				if want := "full backfill of activation 3 not recorded: a read or write failed for a cause beyond one repository"; line.completion != want {
					t.Errorf("the first run's last line ends %q, want %q", line.completion, want)
				}
				if line.listed != 2 || line.read != 1 {
					t.Errorf("the first run's last line counts %d heads listed and %d read, want 2 and 1: W read whole when the run listed it", line.listed, line.read)
				}
			}
			if completed() {
				t.Errorf("after the first run activation 3 records a completed full backfill, though the run read none of S's status list")
			}
			testwait.Until(t, "the CI intake to apply the run and the suite the first run published of S", func() (string, bool) {
				held := rig.deliveries()
				return fmt.Sprint(held), held["check_run:301"] != "" && held["check_suite:31"] != ""
			})
			if gaps := backfillGaps(rig.record(s)); !slices.ContainsFunc(gaps, func(gap cievents.Gap) bool { return gap.Reason == cievents.GapHeadBeforeActivation }) {
				t.Errorf("after the first run S reads the gaps %+v, want %s: the run published its checks and read none of its statuses",
					gaps, cievents.GapHeadBeforeActivation)
			}
			if got := rig.headHolds(3, backfillRepo, s); len(got) != 1 {
				t.Errorf("after the first run S is held by %v, want one hold", got)
			}

			rig.exec(`delete from github_rate_limits`)
			rig.github.mu.Lock()
			rig.github.onRequest = nil
			rig.github.mu.Unlock()
			rig.github.head(s, answering())
			rig.clock.Advance(time.Hour)
			seen := len(rig.github.seen())
			code, out = rig.run(args...)
			t.Logf("the second run:\n%s", out)
			if code != 0 {
				t.Fatalf("the second run exited %d, want 0", code)
			}
			if got := statusPages(rig.github.seen()[seen:], s); fmt.Sprint(got) != "[1]" {
				t.Errorf("the second run read pages %v of S's status list, want [1]: no run had read it", got)
			}
			line := lastLine(t, out)
			if line.listed != 2 || line.read != 1 || line.covered != 1 {
				t.Errorf("the second run's last line counts %d heads listed, %d read and %d covered, want 2, 1 and 1", line.listed, line.read, line.covered)
			}
			if want := "full backfill of activation 3 recorded"; line.completion != want {
				t.Errorf("the second run's last line ends %q, want %q", line.completion, want)
			}
			if !completed() {
				t.Errorf("after the second run activation 3 records no completed full backfill")
			}
			if got := rig.record(s); !got.Known || !got.Whole() {
				t.Errorf("after the second run S is known %t with gaps %+v, want whole", got.Known, got.Missing)
			}
			if got := rig.heldStatus(s, "ci/s"); got != (heldStatus{state: "success", held: true}) {
				t.Errorf("after the second run S's ci/s is held as %+v, want success", got)
			}
			if named := headRequests(rig.github.seen(), w); len(named) != 0 {
				t.Errorf("a run read W (%v), which the record held whole before either run", named)
			}
		})
	}
}
