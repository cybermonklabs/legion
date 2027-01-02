package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestAFailureFromBeforeTheRetroOpenedLeavesTheRetroToItsStart holds the end of a retro by its agent's ClaimFailed
// against the time of the failure (endRetrosOfGoneAgent). The boot replay of a fact the daemon left unapplied can bring
// a failure from before a close that opened the retro on the already failed agent and queued the retro start that
// launches it again; while that start is queued, the failure does not end the retro. With no start queued it ends
// the retro, as it does for a close that read the claim while it was failing, before its failure was written. A
// failure after the retro opened ends it, and so does a fact with no failure time.
func TestAFailureFromBeforeTheRetroOpenedLeavesTheRetroToItsStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		failedAt  func(opened time.Time) time.Time
		noStart   bool
		wantEnded bool
	}{
		{name: "the claim failed an hour before the retro opened, whose start is queued",
			failedAt: func(opened time.Time) time.Time { return opened.Add(-time.Hour) }},
		{name: "the claim failed an hour before the retro opened, with no start queued", noStart: true, wantEnded: true,
			failedAt: func(opened time.Time) time.Time { return opened.Add(-time.Hour) }},
		{name: "the control: the claim failed a minute after the retro opened", wantEnded: true,
			failedAt: func(opened time.Time) time.Time { return opened.Add(time.Minute) }},
		{name: "the control: the fact names no failure time", wantEnded: true, failedAt: func(time.Time) time.Time { return time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			startRetroFixtureRun(t, r, "LEGION-209")
			seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, "working", "ses-implementer")
			r.person(t, "LEGION-209", "done")
			agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)
			row, found := runRetroOf(t, r.pool, "LEGION-209", 3)
			if !found || !row.open() || row.agent != agent || row.openedAt == nil {
				t.Fatalf("UNKNOWN: the run_retros row after the close = %+v (found %t), want the retro open on the implementer's own claim %s",
					row, found, agent)
			}
			if tc.noStart {
				if _, err := r.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
					and payload->>'op' = 'start'`); err != nil {
					t.Fatal(err)
				}
			}
			var retroStarts int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'supervise' and issue = 'LEGION-209'
				and payload->>'op' = 'start' and payload->>'retroRun' is not null and payload->>'role' = $1
				and coalesce(payload->>'claim', '') = ''`, string(claim.RoleImplementer)).Scan(&retroStarts); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 1, true: 0}[tc.noStart]; retroStarts != want {
				t.Fatalf("UNKNOWN: the queued retro starts of the implementer's own claim = %d, want %d", retroStarts, want)
			}
			seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, "failed", "ses-implementer")
			failed := failedAs(claim.Token(agent), "LEGION-208", "LEGION-209", claim.RoleImplementer, supervise.CauseLaunchRefused)
			failed.FailedAt = tc.failedAt(*row.openedAt)
			mustTake(t, "the failure of the retro's agent", r.apply("claim-failed:LEGION-209:implementer", failed))
			row, _ = runRetroOf(t, r.pool, "LEGION-209", 3)
			if !tc.wantEnded {
				if !row.open() {
					t.Fatalf("a failure at %s, before the retro opened at %s, left the retro %+v; want it open for its start",
						failed.FailedAt, row.openedAt, row)
				}
				return
			}
			if row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndAgentGone {
				t.Fatalf("a failure at %s left the retro %+v; want it ended stopped by its agent's going", failed.FailedAt, row)
			}
		})
	}
}
