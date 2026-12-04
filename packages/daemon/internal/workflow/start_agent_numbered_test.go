package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// numberedStepIssue seeds LEGION-208 standing at the implementer's step of a plan `implementer
// tester reviewer` whose step 1 a numbered agent of the role, `implementer-2`, works (its plan step
// is named for that agent), and answers the issue and the numbered agent's claim token. The step's
// own claim (record.StepToken, claim.AgentOfRole) is the numbered agent's, `…-implementer-2`, which
// differs from the role's own token `…-implementer`.
func numberedStepIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester", "reviewer")
	if _, err := pool.Exec(t.Context(), `update plan_steps set agent = $1 where issue = $2 and task = 'a' and position = 1`,
		string(claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)), root.Key); err != nil {
		t.Fatalf("name the implementer's step for the numbered agent: %v", err)
	}
	return issueOf(t, pool, engine, root.Key), walkSecondAgent(t, root.Key, claim.RoleImplementer)
}

// The start of a step a numbered agent of the role works names that step's own claim, the numbered
// agent's `…-implementer-2` (stepTokenOf, record.StepToken), not the role's own `…-implementer`:
// startAgent reads the planned non-owner step's token for a step whose agent is not the role's own.
// The control, startAgent back to stepClaim(issue, issue.Key, issue.WorkerAt(at)) for every step,
// names the role's own token and fails here.
func TestTheStartOfANumberedStepNamesItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue, numbered := numberedStepIssue(t, pool, engine)
	if own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)); numbered == own {
		t.Fatalf("UNKNOWN: the numbered claim %s equals the role's own token, so this test cannot tell the two reads apart", numbered)
	}
	var got claim.Token
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		w, err := engine.walk(ctx, tx, issue)
		if err != nil {
			return err
		}
		got, err = engine.startAgent(ctx, tx, issue, w, phase.Implementing)
		return err
	})
	if got != numbered {
		t.Fatalf("the agent of the numbered implementer's step = %q, want its own claim %q, not the role's own", got, numbered)
	}
}

// The boot's open of a run of the implementer's step no start counted reads the agent and the
// moment its start would have named: the numbered agent's claim `…-implementer-2` the phases row
// names (record.WorkerClaim over the row's claim) and the moment that row's entry was raised.
// The control, upgradedStart's read back to claim.NewToken(project, issue.Key, worker), names the
// role's own token and fails here.
func TestTheUpgradedStartOfANumberedStepReadsItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue, numbered := numberedStepIssue(t, pool, engine)
	if own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)); numbered == own {
		t.Fatalf("UNKNOWN: the numbered claim %s equals the role's own token, so this test cannot tell the two reads apart", numbered)
	}
	raised := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: numbered,
		StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "implement", EntryRaisedAt: raised})

	var gotClaim claim.Token
	var gotAt time.Time
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		w, err := engine.walk(ctx, tx, issue)
		if err != nil {
			return err
		}
		gotClaim, gotAt, err = engine.upgradedStart(ctx, tx, issue, w, phase.Implementing)
		return err
	})
	if gotClaim != numbered {
		t.Fatalf("the agent of the upgraded implementer's step = %q, want its own claim %q, not the role's own", gotClaim, numbered)
	}
	if !gotAt.Equal(raised) {
		t.Fatalf("the moment of the upgraded implementer's step = %s, want its entry's raise %s", gotAt, raised)
	}
}
