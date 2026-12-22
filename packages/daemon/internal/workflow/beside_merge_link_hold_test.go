package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The spec's linked pull request rule: "For the task that merges, the round also reads each
// open pull request that the issue links, that is not a draft and that a run of the issue's plan
// names (R30). A person's pull request that no run names is not read (R30)."
// A link that no plan run names does not hold the move into merging when the task's own pull
// request already merged. A link named even by a superseded implementation attempt still holds.
func TestALinkThatHoldsTheCloseStartsTheMergerWhenTheLastStepPassesAfterTheOwnMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		link    string
		stands  phase.Phase
		mergers int
	}{
		{name: "a run names the linked pull request", link: "named", stands: phase.Merging, mergers: 1},
		{name: "no run names the linked pull request", link: "unnamed", stands: phase.Verifying},
		{name: "no link", stands: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedStepsPlan(t, r.pool, key, 1, "implementer", "tester")
			// The rig records #42 on the issue's own branch, so task a holds that branch as a recorded
			// one: only an assigned branch makes a pull request a task's.
			seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
			var named intake.PullRequestLink
			if tc.link == "named" {
				own := recordedPR(t, r.pool, key)
				own.Base = "main"
				side := own
				side.Number, side.HeadSHA, side.Base = 43, headTwo, "stacked-base"
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					return r.engine.store.DeletePullRequest(t.Context(), tx, own.Repo, own.Number)
				})
				seedPR(t, r.pool, side)
				run := seedRunAt(t, r.pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
					agentClaim(t, key, "implementer"), record.RunEntry{}, r.clock.now, false)
				if !run.PullRequest.Names(side.Repo, side.Number) {
					t.Fatalf("premise: the earlier implementer run names %v, want %s#%d", run.PullRequest, side.Repo, side.Number)
				}
				seedPR(t, r.pool, own)
				named = intake.PullRequestLink{Repo: side.Repo, Number: side.Number}
			}
			firstStep(t, r.pool, r.engine, key)
			r.walkTo(t, key, phase.Testing)
			if w := readOnlyWalk(t, r.pool, r.engine, key); !w.Stored || !w.RetroBesideMerge {
				t.Fatalf("premise: the walk of %s = %v (stored %t, beside the merge %t), want a stored plan on the line of the retro beside the merge",
					key, w.Line, w.Stored, w.RetroBesideMerge)
			}
			switch tc.link {
			case "named":
				r.seq++
				mustSpend(t, "the link to the earlier implementation attempt's pull request",
					r.apply("link-43", linkEvent(t, r.pool, key, "", r.seq, named)))
			case "unnamed":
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
			if tc.link == "named" {
				if check := productionCheck(t, r.pool, key); check != nil {
					t.Fatalf("the production check of %s, whose close %s#%d holds, = %+v; want none", key, named.Repo, named.Number, check)
				}
			}
		})
	}
}
