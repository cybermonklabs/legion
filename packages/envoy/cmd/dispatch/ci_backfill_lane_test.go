package main

import (
	"strings"
	"testing"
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
