package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestAJoinReturnDoesNotQueueBothMembersBehindTheirOldRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		back int
	}{
		{name: "through implementation", back: 2},
		{name: "to the group's first member", back: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRootWith(t, func(pool *pgxpool.Pool, key string, generation uint64) {
				seedDefaultReviewJoin(t, pool, key, generation, true)
				execSQL(t, pool, `update plan_steps set agent_key = 'k', agent = 'reviewer'
					where issue = $1 and generation = $2 and task = 'default' and position in (3, 4)`, key, generation)
			})
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			if got := joinStepStarts(t, pool, root.Key); !strings.HasPrefix(got[3], "1 open ") || got[4] != "" {
				t.Fatalf("first group starts = %v, want only the lead reviewer's first run", got)
			}
			reviewerDecides(t, pool, engine, "approved", headOne, "ready")
			before := committedCoreState(t, pool, engine, root.Key)
			i := slices.IndexFunc(before.OpenRuns, func(r coreworkflow.OpenRun) bool {
				return r.Task == defaultTask && r.Place == 4 && r.Generation == before.Generation
			})
			if i < 0 {
				t.Fatalf("after approval, the tester has no open run: runs = %+v, waits = %+v", before.OpenRuns, before.AgentWaiters)
			}
			tester := before.OpenRuns[i]
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: root.Generation,
				Task: defaultTask, Role: claim.RoleTester, Claim: claim.Token(tester.Claim), Entry: tester.Entry,
				Commit: headOne, Verdict: "fail", HandoffRecord: "test-1", HandoffVersion: 1, ReturnTo: tc.back})
			if got := taskOf(t, pool, engine, root.Key); got.Counts.Pass != 1 || got.Place != stepPlace(tc.back) {
				t.Fatalf("after failure got pass %d and place %+v, want pass 1 and step %d", got.Counts.Pass, got.Place, tc.back)
			}
			if tc.back == 2 {
				if got := joinStepStarts(t, pool, root.Key); !strings.HasPrefix(got[3], "1 ended ") || !strings.HasPrefix(got[4], "1 ended ") {
					t.Fatalf("group's runs outside the current place = %v, want both ended before another entry", got)
				}
				implementerPasses(t, pool, engine, root.Key, headOne, "implement-2")
			}
			if got := joinStepStarts(t, pool, root.Key); !strings.HasPrefix(got[3], "2 open ") || !strings.HasPrefix(got[4], "1 ended ") {
				after := committedCoreState(t, pool, engine, root.Key)
				t.Fatalf("re-entry left starts %v, open runs %+v, waits %+v; want a second reviewer run and the first tester run ended", got, after.OpenRuns, after.AgentWaiters)
			}
			writes := stepWrites(t, pool, root.Key)
			_, reviewerEnd := runOf(writes, "step", 3)
			_, testerEnd := runOf(writes, "step", 4)
			assertEnd(t, reviewerEnd, "step", 3, root.Generation, "passed", nil)
			assertEnd(t, testerEnd, "step", 4, root.Generation, "failed", &tc.back)
		})
	}
}
