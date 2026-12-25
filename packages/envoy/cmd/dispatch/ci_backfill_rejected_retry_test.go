package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A retry's cover the CI intake records nothing of is not counted as covered, though an earlier
// cover of the same head and activation stands. After activation 3, P is an open head with no row;
// GitHub holds one check run of P and its suite, made after the activation. A first full run covers
// P. Then P is held again after that cover, as a later run's hold of a cut status list holds it,
// and GitHub answers P's check run with a head_sha that is no string, an answer the CI intake parks.
// A second full run reads P and publishes that answer and P's cover, which the intake records
// nothing of. Its last line counts no head covered and one cover the CI intake did not record, it
// exits 1, the earlier cover stands as it was, and P stays held.
//
// Mutant (fails): a cover counted by any cover of the activation and head (the earlier cover counts
// the second run's as recorded, and the run exits 0 while P stays held).
func TestARetrysRejectedCoverIsNotCountedByAnEarlierCover(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "retry-suspend")
	rig.activate(3, "retry-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	p := backfillSHA(1)
	rig.openPR(1, p)
	suites := []map[string]any{fakeSuiteAt(31, p, 1, otherCIApp, after(10*time.Minute))}
	rig.github.head(p, &fakeHead{runs: []map[string]any{fakeRunAt(301, 31, p, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))},
		suites: suites})
	args := []string{"--steady-hour", "acme=5400"}

	code, out := rig.run(args...)
	t.Logf("the first run:\n%s", out)
	if code != 0 || lastLine(t, out).covered != 1 {
		t.Fatalf("the first run exited %d and covered %d heads, want 0 and P", code, lastLine(t, out).covered)
	}
	cover := func() string {
		t.Helper()
		var delivery string
		if err := rig.db.Pool.QueryRow(t.Context(), `select covered_delivery from ci_lane_covers where generation = 3 and head_sha = $1`, p).
			Scan(&delivery); err != nil {
			t.Fatalf("read P's cover: %v", err)
		}
		return delivery
	}
	first := cover()
	rig.exec(`insert into ci_lane_head_kind_holds (generation, repo, head_sha, kind, held_at, cause_delivery, read_epoch, read_seq)
		select generation, repo, head_sha, 'status', now(), 'seeded-hold-after-the-cover', stream_epoch, stream_seq + 1
		from ci_lane_covers where generation = 3 and head_sha = $1`, p)
	held := cievents.Gap{Reason: cievents.GapHeadBeforeActivation, FromStatus: true}
	if gaps := backfillGaps(rig.record(p)); !slices.Contains(gaps, held) {
		t.Fatalf("after the hold P reads the gaps %+v, want %+v", gaps, held)
	}
	poison := fakeRunAt(302, 31, p, "build", otherCIApp, after(10*time.Minute), after(12*time.Minute))
	poison["head_sha"] = 7
	rig.github.head(p, &fakeHead{runs: []map[string]any{poison}, suites: suites})
	rig.clock.Advance(time.Hour)

	code, out = rig.run(args...)
	t.Logf("the second run:\n%s", out)
	if code != 1 {
		t.Errorf("the second run exited %d, want 1: the CI intake recorded nothing of its cover", code)
	}
	if line := lastLine(t, out); line.covered != 0 || line.unrecorded != 1 {
		t.Errorf("the second run's last line counts %d heads covered and %d covers not recorded, want 0 and 1", line.covered, line.unrecorded)
	}
	if want := ", 1 covers the CI intake did not record, "; !strings.Contains(out, want) {
		t.Errorf("the second run's output does not say %q", want)
	}
	if got := cover(); got != first {
		t.Errorf("P's cover is %q after the second run, want the first run's %q", got, first)
	}
	if gaps := backfillGaps(rig.record(p)); !slices.ContainsFunc(gaps, func(gap cievents.Gap) bool { return gap.Reason == cievents.GapHeadBeforeActivation }) {
		t.Errorf("after the second run P reads the gaps %+v, want it held", gaps)
	}
}
