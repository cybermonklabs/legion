package admit

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAFactsPassStartsAMissingAgentAndSendsALiveAgentNothingAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	live := convergeRow{root: "LEGION-960", key: "LEGION-961", stands: phase.Testing, claimed: true, state: supervise.StateIdle,
		given: seededEntry - 1}
	absent := convergeRow{root: "LEGION-962", key: "LEGION-963", stands: phase.Testing}
	queued := convergeRow{root: "LEGION-964", key: "LEGION-965", stands: phase.Testing, claimed: true, state: supervise.StateQueued,
		given: seededEntry - 1}
	for _, row := range []convergeRow{live, absent, queued} {
		seedConvergeRow(t, pool, row)
	}
	admission := quiet(t, 3)

	tick(t, pool, admission, "the-tick")
	for _, row := range []convergeRow{live, absent, queued} {
		if starts := convergeStarts(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the controller tick queued %+v for %s, want nothing: no tick starts a missing agent or sends a live one its work again", starts, row.key)
		}
	}

	other := intake.DispatchIssue{Key: "LEGION-9", Seq: 1, Type: "issue.updated", Status: "backlog", Title: "someone else's",
		Rank: "Z", ResolvedRepo: "acme/widgets"}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "a-fact", other, engineStub{}, admission); err != nil {
		t.Fatalf("apply a fact about another issue: %v", err)
	}
	if starts := convergeStarts(t, pool, live.key); len(starts) != 0 {
		t.Fatalf("the pass a fact caused queued %+v for the live agent of %s, want nothing: a live agent behind its entry asks for its own task", starts, live.key)
	}
	for _, row := range []convergeRow{absent, queued} {
		starts := convergeStarts(t, pool, row.key)
		want := convergeStart{role: claim.RoleTester, task: seededEntryTask(row.key), entry: seededEntry}
		if len(starts) != 1 || (convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
			t.Fatalf("the pass a fact caused queued %+v for %s, want the one start %+v: its agent is missing, and nothing else starts it",
				starts, row.key, want)
		}
	}
}
