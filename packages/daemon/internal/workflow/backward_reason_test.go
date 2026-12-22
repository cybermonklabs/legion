package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A backward move between two phases that show the same Dispatch status writes no status row, so
// the reason goes as a message row of its own: carried only on a status row, it would reach no
// issue, and the issue would show nothing of the move. In the default steps the three such pairs
// are the implementer asking for a new plan (in_progress), the architect sending accepting back
// to reviewing (needs_review) and the merger sending merging back to retro (retro); a task whose
// planner stands after its implementer, or whose reviewer stands after its acceptance, moves back
// between the same two statuses the other way, planning to implementing or reviewing to
// accepting.
func TestABackwardMoveThatKeepsItsStatusPostsItsReasonAsAMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to phase.Phase
		want     string
	}{
		{phase.Implementing, phase.Planning,
			"Legion moved this issue from implementing back to planning at the implementer's request: the plan names the wrong table."},
		{phase.Accepting, phase.Reviewing,
			"Legion moved this issue from accepting back to reviewing at the architect's request: the plan names the wrong table."},
		{phase.Merging, phase.Retro,
			"Legion moved this issue from merging back to retro at the merger's request: the plan names the wrong table."},
	} {
		t.Run(string(tc.from)+"-to-"+string(tc.to), func(t *testing.T) {
			if PhaseStatus(tc.from) != PhaseStatus(tc.to) {
				t.Fatalf("%s shows %q and %s %q: this case is for two phases of one status", tc.from, PhaseStatus(tc.from), tc.to, PhaseStatus(tc.to))
			}
			pool := migratedPool(t)
			role := recordtest.LineRole(tc.from)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "backward", Phase: tc.from, Generation: 1, Status: PhaseStatus(tc.from), Rank: "U"}, tc.from)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: "claim"})
			engine := testEngine(config.DesignGateRootIssues, nil)
			move := intake.BackwardMove{Issue: "LEGION-208", Requester: role, To: tc.to, Reason: "the plan names the wrong table"}
			if role == claim.RoleArchitect {
				// An architect's move names its owner and the run it read (api's phaseBackward).
				move = rootsMoveBack(t, pool, engine, "LEGION-208", tc.to, "the plan names the wrong table")
			}
			applyRefusingNothing(t, pool, engine, move)
			assertPhase(t, pool, tc.to)
			var statuses int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = $1", string(record.OutboxKindDispatchStatus)).Scan(&statuses); err != nil || statuses != 0 {
				t.Fatalf("status rows = %d, %v; want none, since the status does not change", statuses, err)
			}
			rows, err := pool.Query(context.Background(), "select payload->>'body' from outbox where kind = $1 and issue = 'LEGION-208' order by id", string(record.OutboxKindDispatchMessage))
			if err != nil {
				t.Fatalf("read the message rows: %v", err)
			}
			var bodies []string
			for rows.Next() {
				var body string
				if err := rows.Scan(&body); err != nil {
					t.Fatalf("scan a message row: %v", err)
				}
				bodies = append(bodies, body)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the message rows: %v", err)
			}
			if len(bodies) != 1 || bodies[0] != tc.want {
				t.Fatalf("message rows = %q, want the one reason %q", bodies, tc.want)
			}
		})
	}
}
