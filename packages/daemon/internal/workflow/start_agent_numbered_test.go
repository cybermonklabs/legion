package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// numberedStepIssue seeds LEGION-208 standing at the implementer's step of a plan `implementer
// tester reviewer` whose step 1 a numbered agent of the role, `implementer-2`, works (its plan step
// is named for that agent), and answers the issue and the numbered agent's claim token. The step's
// own claim (record.PlaceClaim, claim.AgentOfRole) is the numbered agent's, `…-implementer-2`, which
// differs from the role's own token `…-implementer`.
func numberedStepIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	roles := record.BuiltinDeployment.Roles
	seedPlanSteps(t, pool, root.Key, root.Generation, []record.PlanStep{
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer),
			Type: roles[string(claim.RoleImplementer)].Type, Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: roles[string(claim.RoleTester)].Type},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: roles[string(claim.RoleReviewer)].Type},
	})
	forgeTaskPlace(t, pool, root.Key, root.Generation, stepPlace(1))
	return issueOf(t, pool, engine, root.Key), walkSecondAgent(t, root.Key, claim.RoleImplementer)
}

// The start of a step a numbered agent of the role works names that step's own claim, the numbered
// agent's `…-implementer-2` (stepRunsOn, record.PlaceClaim), not the role's own
// `…-implementer`: startAgent reads the planned non-owner step's token for a step whose agent is not
// the role's own.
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
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		got, err = engine.startAgent(ctx, tx, s, phase.Implementing)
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
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		gotClaim, gotAt, err = engine.upgradedStart(ctx, tx, s, phase.Implementing)
		return err
	})
	if gotClaim != numbered {
		t.Fatalf("the agent of the upgraded implementer's step = %q, want its own claim %q, not the role's own", gotClaim, numbered)
	}
	if !gotAt.Equal(raised) {
		t.Fatalf("the moment of the upgraded implementer's step = %s, want its entry's raise %s", gotAt, raised)
	}
}

// movedWorkerIssue seeds LEGION-208 standing at the implementer's step 1 of a plan whose step 1 is
// the role's own implementer, with the implementer's row carrying a numbered agent's claim an
// earlier version ran (`…-implementer-2`). Entering the step moves the step's worker from that
// claim to the role's own (record.WorkerClaim), so the row's claim is cleared.
func movedWorkerIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	numbered := walkSecondAgent(t, root.Key, claim.RoleImplementer)
	roles := record.BuiltinDeployment.Roles
	seedPlanSteps(t, pool, root.Key, root.Generation, []record.PlanStep{
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer),
			Type: roles[string(claim.RoleImplementer)].Type, Agent: "implementer"},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: roles[string(claim.RoleReviewer)].Type},
	})
	forgeTaskPlace(t, pool, root.Key, root.Generation, stepPlace(1))
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: numbered,
		StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "implement", EntryRaisedAt: stepClock})
	return issueOf(t, pool, engine, root.Key), numbered
}

// An entry that moves the step's worker between two claims (here from a numbered agent's claim an
// earlier version left to the role's own that works the step now, record.WorkerClaim) calls
// PublishRoleHolders with the issue, so the entry republishes the issue's role holders and
// Dispatch's fold reaches the claim that works the step now: the publication a claim write queues on
// a holder change (store's roleHolder) does not see a works_step the phases write alone moved. The
// fake here runs inside enter's transaction and records the call alone; the real path's queue and
// its commit wake are checked in daemon/role_holder_publish_test.go. The control, enter's call to
// PublishRoleHolders removed, records none.
func TestEnteringAStepThatMovesItsWorkerRepublishesTheRoleHolders(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	var calls []string
	engine.cfg.PublishRoleHolders = func(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error {
		calls = append(calls, issue)
		return nil
	}
	issue, numbered := movedWorkerIssue(t, pool, engine)
	if own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)); numbered == own {
		t.Fatalf("UNKNOWN: the numbered claim %s equals the role's own token, so no worker move happens", numbered)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		_, _, err = engine.enter(ctx, tx, &s, claim.RoleImplementer, "implement", "", false, nil)
		return err
	})
	if len(calls) != 1 || calls[0] != issue.Key {
		t.Fatalf("enter called PublishRoleHolders with %v, want [%s] once: an entry that moves the step's worker republishes its role holders", calls, issue.Key)
	}
}

// Merging runs no plan step, so entering it takes entryClaim's unplanned branch (stepOf finds no
// step): the entry names the merger's row the role's own and clears a claim an earlier version left
// on it, so no read of the merger's worker reaches that stale claim (record.WorkerClaim). The
// control, the `if w.Stored` clearing removed, keeps the stale claim on the row.
func TestEnteringMergingClearsALeftoverClaimOnTheRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	numbered := walkSecondAgent(t, root.Key, claim.RoleMerger)
	roles := record.BuiltinDeployment.Roles
	seedPlanSteps(t, pool, root.Key, root.Generation, []record.PlanStep{
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: roles[string(claim.RoleImplementer)].Type},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: roles[string(claim.RoleReviewer)].Type},
	})
	forgeTaskPlace(t, pool, root.Key, root.Generation, record.TaskPlace{Kind: record.PlaceMerge})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: numbered,
		Entry: 1, EntryTask: "merge", EntryRaisedAt: stepClock})
	issue := issueOf(t, pool, engine, root.Key)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		_, _, err = engine.enter(ctx, tx, &s, claim.RoleMerger, "merge", "", false, nil)
		return err
	})
	var got string
	if err := pool.QueryRow(context.Background(), `select claim from phases where issue = $1 and role = $2`,
		root.Key, string(claim.RoleMerger)).Scan(&got); err != nil {
		t.Fatalf("read the merger's row of %s: %v", root.Key, err)
	}
	if got != "" {
		t.Fatalf("the merger's row names %q after entry, want none: merging runs no plan step, so the entry clears the claim an earlier version left", got)
	}
}
