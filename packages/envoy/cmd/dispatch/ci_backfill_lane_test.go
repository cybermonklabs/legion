package main

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// A run, full or --statuses-only, starts only more than 10 minutes after the CI lane's latest
// activation by the database's clock (INFRA-7179 spec v26): before any activation, while the lane
// is suspended, and within 10 minutes of an activation it exits 2, names why and reads nothing; 11
// minutes after the activation it runs.
// Mutants: the wait not checked; a suspended lane admitted; no activation admitted.
func TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	full := []string{"--steady-hour", "acme=5400"}
	statusesOnly := []string{"--steady-hour", "acme=5400", "--statuses-only"}
	refused := func(when, want string) {
		t.Helper()
		for _, args := range [][]string{full, statusesOnly} {
			code, out := rig.run(args...)
			if code != 2 || !strings.Contains(out, want) {
				t.Errorf("%s, `ci-backfill %s` exited %d, want 2 naming %q:\n%s", when, strings.Join(args, " "), code, want, out)
			}
		}
		if requests := rig.github.seen(); len(requests) != 0 {
			t.Errorf("%s, the refused runs sent %d requests to GitHub, want none", when, len(requests))
		}
	}
	rig.exec(`delete from ci_lane_controls`)
	refused("before any activation", "no activation of the CI lane is recorded")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'a1', 'd1', clock_timestamp() - interval '1 hour', 0, 1, 'lane-control:1:a1', '{}'),
			(2, 'suspend', 's2', 'd2', clock_timestamp() - interval '30 minutes', 0, 2, 'lane-control:2:s2', '{}')`)
	refused("while the lane is suspended", "the CI lane is suspended")
	rig.exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (3, 'activate', 'a3', 'd3', clock_timestamp() - interval '9 minutes', 0, 3, 'lane-control:3:a3', '{}')`)
	refused("9 minutes after the activation", "a run starts more than 10m0s after the activation")
	rig.exec(`update ci_lane_controls set recorded_at = clock_timestamp() - interval '11 minutes' where generation = 3`)
	if code, out := rig.run(full...); code == 2 {
		t.Errorf("11 minutes after the activation the run exited 2:\n%s", out)
	}
}

func TestTheFullBackfillLeavesCompletionUnknownWhenAllHeadsAreUninstalled(t *testing.T) {
	start := time.Now().UTC()
	rig := newBackfillRig(t, start)
	rig.exec(`update ci_lane_controls set recorded_at = clock_timestamp() - interval '1 hour' where generation = 1`)
	sha := backfillSHA(1)
	rig.openPR(1, sha)
	rig.storeStatusAt(sha, "ci/build", "success", 101, start.Add(-2*time.Hour))
	head, err := cievents.Read(t.Context(), rig.db.Pool, backfillRepo, sha)
	if err != nil || !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapHeadBeforeActivation
	}) {
		t.Fatalf("fixture must have an open head held before activation, got gaps %+v, error %v", head.Missing, err)
	}

	code, out := rig.run("--steady-hour", "acme=5400")
	requests := rig.github.seen()
	if len(requests) != 1 || requests[0].method != "GET" || requests[0].path != "/repos/acme/widgets/installation" {
		t.Errorf("backfill sent %v, want one installation lookup for the uninstalled repository", requests)
	}
	var completed bool
	if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null
		from ci_lane_controls where generation = 1`).Scan(&completed); err != nil {
		t.Fatalf("read the activation's full backfill marker: %v", err)
	}
	if completed || !strings.Contains(out, "UNKNOWN") {
		t.Errorf("backfill exited %d with completion marker %t, want UNKNOWN and no marker:\n%s", code, completed, out)
	}
}

func TestOnlyAFullBackfillOfTheCurrentActivationPermitsCIServing(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.suspend(2, "cutover-prepare")
	rig.activate(3, "cutover-tested")
	activation := rig.moveLaneControl(3, time.Hour)
	full := []string{"--steady-hour", "acme=5400"}
	serve := func(generation int, want int) {
		t.Helper()
		var out bytes.Buffer
		code := runCILane(t.Context(), []string{"serve", "--generation", strconv.Itoa(generation)}, envGetter(rig.env), nil, &out, &out, ciLaneHooks{})
		if code != want || (code != 0 && !strings.Contains(out.String(), "backfill") && !strings.Contains(out.String(), "activation")) {
			t.Errorf("ci-lane serve generation %d exited %d, want %d with a reason for refusal:\n%s", generation, code, want, out.String())
		}
	}
	run := func(args ...string) {
		t.Helper()
		if code, out := rig.run(args...); code != 0 {
			t.Fatalf("ci-backfill %v exited %d: %s", args, code, out)
		}
	}
	run(full...)
	serve(3, 2)

	rig.github.installation("acme", 7, 15000)
	head := backfillSHA(1)
	rig.openPR(1, head)
	rig.storeRunAt(head, 101, 11, "build", activation.Add(10*time.Minute))
	if !rig.whole(head) {
		t.Fatal("fixture must contain one whole open head, not empty backfill scope")
	}
	run("--steady-hour", "acme=5400", "--statuses-only")
	serve(3, 2)
	run(full...)
	serve(3, 0)
	if requests := rig.github.seen(); len(requests) != 0 {
		t.Errorf("the previously verified head should complete without GitHub requests, got %v", requests)
	}

	rig.suspend(4, "cutover-suspended")
	rig.activate(5, "cutover-new-generation")
	serve(3, 2)
	serve(5, 2)
}
