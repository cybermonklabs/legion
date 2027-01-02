package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestABootEndsTheOpenRetroOfAnAgentWhoseClaimFailedWithNoStartQueued holds the boot's end of a retro after a close
// whose agent's claim failed and that no fact ends any more (endRetrosOfFailedAgents): an earlier release applied the
// failure before it ended the retro. The boot ends it stopped by its agent's going, and a second boot changes nothing.
// An agent whose claim runs, or has a start queued that launches it again, keeps its retro. An owner's retro start
// names the owner in full under the retro's role, an implementer's (handRetroTask), while the owner's claim is an
// architect's, so the boot looks for that start under the retro's role too.
func TestABootEndsTheOpenRetroOfAnAgentWhoseClaimFailedWithNoStartQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		owner       bool
		state       string
		startQueued bool
		wantEnded   bool
	}{
		{name: "the agent's claim failed", state: "failed", wantEnded: true},
		{name: "the control: the agent's claim is working", state: "working"},
		{name: "the control: the agent's claim failed with a start still queued", state: "failed", startQueued: true},
		{name: "the owner's claim failed", owner: true, state: "failed", wantEnded: true},
		{name: "the control: the owner's claim failed with its retro start still queued", owner: true, state: "failed", startQueued: true},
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
			if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || row.agent != agent {
				t.Fatalf("the run_retros row after the close = %+v (found %t), want the retro open on the implementer's own claim %s", row,
					found, agent)
			}
			if tc.owner {
				agent = treeRoleToken(t, "LEGION-209", claim.RoleArchitect)
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(t.Context(), `update run_retros set agent = $1 where issue = 'LEGION-209' and generation = 3
						and opened_at is not null`, agent); err != nil {
						return err
					}
					// handRetroTask queues an owner's retro start under the retro's role with the owner named in full.
					if _, err := tx.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
						and payload->>'op' = 'start' and payload->>'retroRun' is null`); err != nil {
						return err
					}
					_, err := tx.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{claim}', to_jsonb($1::text))
						where kind = 'supervise' and issue = 'LEGION-209' and payload->>'op' = 'start'`, agent)
					return err
				})
				var starts int
				var role, named string
				if err := r.pool.QueryRow(t.Context(), `select count(*), coalesce(min(payload->>'role'), ''), coalesce(min(payload->>'claim'), '')
					from outbox where kind = 'supervise' and issue = 'LEGION-209' and payload->>'op' = 'start'`).Scan(&starts, &role, &named); err != nil {
					t.Fatal(err)
				}
				if starts != 1 || role != string(claim.RoleImplementer) || named != agent {
					t.Fatalf("UNKNOWN: the queued starts of LEGION-209 = %d (role %q, claim %q), want only the owner's retro start under role %s naming %s",
						starts, role, named, claim.RoleImplementer, agent)
				}
				if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || row.agent != agent {
					t.Fatalf("UNKNOWN: the run_retros row = %+v (found %t), want the retro open on the owner's claim %s", row, found, agent)
				}
			}
			// As an earlier release left it: the claim's state moved, and no fact ended the retro.
			if tc.owner {
				seedRunClaim(t, r.pool, "LEGION-209", claim.RoleArchitect, 3, tc.state, "ses-owner")
			} else {
				seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, tc.state, "ses-implementer")
			}
			if !tc.startQueued {
				if _, err := r.pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = 'LEGION-209'
					and payload->>'op' = 'start'`); err != nil {
					t.Fatal(err)
				}
			}
			var afterFirst runRetroRow
			for boot := int64(1); boot <= 2; boot++ {
				r.apply(fmt.Sprintf("boot:LEGION:%d", boot), intake.DaemonBooted{Boot: boot})
				if boot == 1 {
					afterFirst, _ = runRetroOf(t, r.pool, "LEGION-209", 3)
				}
			}
			row, _ := runRetroOf(t, r.pool, "LEGION-209", 3)
			if retroEnd(row) != retroEnd(afterFirst) {
				t.Fatalf("the second boot changed the retro from %+v to %+v, want it unchanged", afterFirst, row)
			}
			if !tc.wantEnded {
				if !row.open() {
					t.Fatalf("after two boots the retro of an agent whose claim is %s (start queued %t) = %+v, want it open", tc.state,
						tc.startQueued, row)
				}
				return
			}
			if row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndAgentGone {
				t.Fatalf("after two boots the retro of an agent whose claim failed = %+v, want it ended stopped by its agent's going", row)
			}
		})
	}
}

// retroEnd names how a retro row stands: open, or when, how and by what it ended.
func retroEnd(row runRetroRow) string {
	if row.ended == nil {
		return fmt.Sprintf("open=%t", row.open())
	}
	return fmt.Sprintf("open=%t ended=%s outcome=%s by=%s", row.open(), row.ended.UTC().Format(time.RFC3339Nano), row.outcome, row.endedBy)
}
