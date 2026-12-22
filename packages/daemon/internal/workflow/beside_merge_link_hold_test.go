package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// On the line of the retro beside the merge, the pass of a task's last step moves its issue into
// merging (startMove). Where default's own #42 on legion/LEGION-208 merged before that pass
// while the issue links acme/deploy#6990, open, the link holds the close (setHolds).
// The pass starts one merger and one retro, leaves the issue in merging, and opens no production
// check. Its control: the same pass with no link takes the merge, starts no merger and one retro,
// and stands the issue in verifying.
//
// The fault it catches: a move that stands the merge step on every merge GitHub made before
// merging (record.MergedInMerging), whatever holds the close, under which no merger starts while
// #6990 is open and the issue waits in merging with no role working its set.
func TestALinkThatHoldsTheCloseStartsTheMergerWhenTheLastStepPassesAfterTheOwnMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		linked  bool
		stands  phase.Phase
		mergers int
	}{
		{name: "an open pull request of another repository the issue links holds the close", linked: true, stands: phase.Merging, mergers: 1},
		{name: "no link: the move takes the merge", stands: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.engine.cfg.DefaultSteps = []plan.Step{{Role: "implementer"}, {Role: "tester"}}
			firstStep(t, r.pool, r.engine, key)
			r.walkTo(t, key, phase.Testing)
			if w := readOnlyWalk(t, r.pool, r.engine, key); !w.Stored || !w.RetroBesideMerge {
				t.Fatalf("premise: the walk of %s = %v (stored %t, beside the merge %t), want a stored plan on the line of the retro beside the merge",
					key, w.Line, w.Stored, w.RetroBesideMerge)
			}
			if tc.linked {
				r.seq++
				linkDeploy(t, r.pool, r.apply, key, "", r.seq, "fix/deploy")
			}
			mustSpend(t, "the merge of #42", r.apply("merged-42", ownMergedFact()))
			issueStandsIn(t, r.pool, key, phase.Testing)

			mark := lastOutboxID(t, r.pool)
			move(t, r.pool, r.engine, key, TriggerTesterPassed, record.TaskPlace{}, roleRowOf(t, r.pool, r.engine, key, claim.RoleTester))

			issueStandsIn(t, r.pool, key, tc.stands)
			supervises := supervisesSince(t, r.pool, key, mark)
			mergers := phaseStartsOf(supervises, phase.Merging)
			if len(mergers) != tc.mergers {
				t.Fatalf("starts of the merger of %s since the pass of its last step = %+v, want %d", key, mergers, tc.mergers)
			}
			for _, merger := range mergers {
				if merger.Role != claim.RoleMerger {
					t.Fatalf("the start of %s's merge since the pass of its last step = %+v, want the merger's", key, merger)
				}
			}
			retros := retroStartsOf(supervises)
			if len(retros) != 1 {
				t.Fatalf("starts of the retro of %s since the pass of its last step = %+v, want one", key, retros)
			}
			if tc.linked {
				if check := productionCheck(t, r.pool, key); check != nil {
					t.Fatalf("the production check of %s, whose close %s holds, = %+v; want none", key, linkedPR, check)
				}
			}
		})
	}
}
