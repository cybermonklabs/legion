package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
			seedStepsPlan(t, r.pool, key, 1, "implementer", "tester")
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
