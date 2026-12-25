package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A cover the CI intake records nothing of covers no head, so the run does not count it, says so
// in its last line, and exits 1. After activation 3, P is an open head with no row whose one check
// run GitHub answers with a head_sha that is no string, an answer the CI intake parks as poison. A
// full run holds P before that answer, publishes it and then P's cover, which the intake records
// nothing of, since an answer it names was parked. The run's last line counts no head covered and
// one cover the CI intake did not record, the run exits 1, and P stays held
// (head_before_activation).
//
// Mutant (fails): a cover counted once it is published (the last line counts P covered and the run
// exits 0, though P stays held).
func TestACoverTheIntakeRecordsNothingOfIsNotCounted(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	rig.suspend(2, "rejected-suspend")
	rig.activate(3, "rejected-activate")
	activation := rig.moveLaneControl(3, time.Hour)
	after := func(d time.Duration) time.Time { return activation.Add(d).Truncate(time.Second) }
	p := backfillSHA(1)
	rig.openPR(1, p)
	poison := fakeRunAt(301, 31, p, "build", otherCIApp, after(10*time.Minute), after(11*time.Minute))
	poison["head_sha"] = 7
	rig.github.head(p, &fakeHead{runs: []map[string]any{poison}})

	code, out := rig.run("--steady-hour", "acme=5400")
	t.Logf("the run:\n%s", out)
	var parked int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from ci_event_parked where delivery like 'backfill:check_run:%'`).Scan(&parked); err != nil {
		t.Fatalf("read the parked answers: %v", err)
	}
	if parked != 1 {
		t.Fatalf("the CI intake parked %d of the run's check-run answers, want 1: the fixture's answer is to be poison", parked)
	}
	var covers int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from ci_lane_covers where head_sha = $1`, p).Scan(&covers); err != nil {
		t.Fatalf("read P's covers: %v", err)
	}
	if covers != 0 {
		t.Fatalf("the CI intake recorded %d covers of P, want none: the cover names a parked answer", covers)
	}
	if code != 1 {
		t.Errorf("the run exited %d, want 1: the CI intake recorded nothing of P's cover", code)
	}
	if line := lastLine(t, out); line.covered != 0 {
		t.Errorf("the last line counts %d heads covered, want 0: the CI intake recorded no cover", line.covered)
	}
	if want := ", 1 covers the CI intake did not record, "; !strings.Contains(out, want) {
		t.Errorf("the output does not say %q", want)
	}
	if gaps := backfillGaps(rig.record(p)); !slices.Contains(gaps, cievents.Gap{Reason: cievents.GapHeadBeforeActivation}) {
		t.Errorf("after the run P reads the gaps %+v, want it held by its checks (%s)", gaps, cievents.GapHeadBeforeActivation)
	}
}
