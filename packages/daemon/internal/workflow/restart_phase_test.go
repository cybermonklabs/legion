package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// implementingRoot is the root at its implementer's step of the plan `implementer tester`, moved
// there by its gate's opening, so the implementer's run holds the entry that move raised.
func implementingRoot(t *testing.T, engine *Engine) (*pgxpool.Pool, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	return pool, root
}

// The operator's retry of a phase worker (`legion claims retry`) resends the step's existing entry
// to the same claim, even if the claim already received it (record.SuperviseRequest.ResendEntry).
// With `--fresh-session`, the retry starts the claim in a new session. The retry replaces the
// pending start from the move (record.Store.EnqueueStart), leaving one start and no phase change.
func TestTheOperatorsRetryResendsTheEntryItsStepStandsOn(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "resumed", true: "fresh session"}[fresh], func(t *testing.T) {
			engine := returnEngine()
			pool, root := implementingRoot(t, engine)
			before := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(before) != 1 || before[0].Entry == 0 || before[0].ResendEntry {
				t.Fatalf("premise: the move into implementing started the implementer %+v, want one start of an entry, no resend", before)
			}
			entry := before[0].Entry

			token := startClaim(t, root.Key, before[0])
			result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, Claim: token, FreshSession: fresh})

			if result.Refusal != nil {
				t.Fatalf("the operator's retry was refused: %+v", result.Refusal)
			}
			after := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(after) != 1 {
				t.Fatalf("the implementer's starts after the retry = %+v, want one: the retry's takes out the move's", after)
			}
			if got := after[len(after)-1]; got.Entry != entry || !got.ResendEntry || got.FreshSession != fresh {
				t.Fatalf("the retry's start = entry %d, re-sent %t, fresh %t; want entry %d re-sent, fresh %t", got.Entry, got.ResendEntry, got.FreshSession, entry, fresh)
			}
			if at := issueOf(t, pool, engine, root.Key).Phase; at != phase.Implementing {
				t.Fatalf("the retry left %s in %s, want implementing", root.Key, at)
			}
		})
	}
}

// The core refuses a retry of a role that works no step of the issue's task, and one in a
// lingering tree, each starting nothing and moving nothing.
func TestTheOperatorsRetryOfARoleThatWorksNoStepIsRefused(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool, root := implementingRoot(t, engine)
	result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleTester,
		Claim: agentClaim(t, root.Key, "tester")})
	if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("the tester's retry = %+v, want PHASE_NOT_RESTARTED: the tester works no step at implementing", result.Refusal)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the refused retry started the tester %+v, want nothing", starts)
	}
}

// A previously selected worker does not authorize a retry after Dispatch has put the issue in
// backlog. The open entry is not permission to start when the issue is out of the workflow.
func TestTheOperatorsRetryCannotReenterBackloggedWork(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool, root := implementingRoot(t, engine)
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].Entry <= 0 {
		t.Fatalf("premise: implementer's starts = %+v, want its open entry", starts)
	}
	retry := intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, Claim: startClaim(t, root.Key, starts[0])}
	outboxRan(t, pool)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "Dispatch moves the root to backlog", apply("backlog", intake.DispatchIssue{
		Key: root.Key, ResolvedRepo: root.Repo, Seq: 2, Type: "issue.updated", Status: "backlog", Title: root.Title, Rank: root.Rank,
	}))
	// The engine's own record of the move: the root done, its tree lingering, out of the workflow
	// (record.InWorkflow). The Dispatch status is admission's to record, and applyFacts runs its stub.
	before := standingOf(t, pool, engine, root.Key, true)
	if before.issue.Phase != phase.Done || before.issue.LingerUntil == nil || record.InWorkflow(before.issue) {
		t.Fatalf("premise: the parked issue = %+v, want it done, lingering and out of the workflow", before.issue)
	}

	result := apply("stale-operator-retry", retry)
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("retry after backlog = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the stale retry queued %+v, want no start", starts)
	}
	if after := standingOf(t, pool, engine, root.Key, true); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused retry changed %s:\n before %+v\n after  %+v", root.Key, before, after)
	}
}
