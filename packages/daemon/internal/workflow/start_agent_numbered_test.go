package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// numberedStepIssue seeds LEGION-208 standing at the implementer's step of a plan `implementer
// tester reviewer` whose step 1 a numbered agent of the role, `implementer-2`, works (its plan step
// is named for that agent), and answers the issue and the numbered agent's claim token. The step's
// own claim (record.StepRunClaim, record.PlaceAgents) is the numbered agent's,
// `…-implementer-2`, which differs from the role's own token `…-implementer`.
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
// agent's `…-implementer-2` (record.StepRunClaim, record.PlaceAgents), not the role's own
// `…-implementer`: startAgent reads the planned non-owner step's token for a step whose agent is not
// the role's own.
// The control, record.StepRunClaim returning claim.NewToken for every step, names the role's own
// token and fails here.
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
// moment its start would have named: the numbered agent's claim `…-implementer-2` the step's start
// runs on (placeClaim, record.StepRunClaim over the plan step's agent) and the moment the release
// before raised that step's entry on its phases row (releaseBeforeEntry). The control,
// upgradedStart's read back to claim.NewToken(project, issue.Key, worker), names the role's own
// token and fails here.
func TestTheUpgradedStartOfANumberedStepReadsItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue, numbered := numberedStepIssue(t, pool, engine)
	if own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)); numbered == own {
		t.Fatalf("UNKNOWN: the numbered claim %s equals the role's own token, so this test cannot tell the two reads apart", numbered)
	}
	raised := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1})
	releaseBeforeEntry(t, pool, issue.Key, claim.RoleImplementer, 1, raised)

	var gotClaim claim.Token
	var gotAt time.Time
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		step, ok := standingStep(s)
		if !ok {
			t.Fatalf("%s stands in no step, want the implementer's step 1: the case's own premise", issue.Key)
		}
		gotClaim, gotAt, err = engine.upgradedStart(ctx, tx, s, step)
		return err
	})
	if gotClaim != numbered {
		t.Fatalf("the agent of the upgraded implementer's step = %q, want its own claim %q, not the role's own", gotClaim, numbered)
	}
	if !gotAt.Equal(raised) {
		t.Fatalf("the moment of the upgraded implementer's step = %s, want its entry's raise %s", gotAt, raised)
	}
}

func TestUpgradedMergeReadsTheLastImplementationRolesRetroCompletion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue := stepRoot(t, pool, phase.Merging)
	seedStepsPlanDefining(t, pool, issue.Key, issue.Generation,
		map[string]plan.Type{"coder": plan.TypeImplementation}, "implementer", "coder", "reviewer")
	forgeTaskPlace(t, pool, issue.Key, issue.Generation, record.TaskPlace{Kind: record.PlaceMerge})
	raised := stepClock.Add(-2 * time.Hour)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleMerger, StepTask: "a"})
	releaseBeforeEntry(t, pool, issue.Key, claim.RoleMerger, 2, raised)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
		CompletedAt: raised.Add(-time.Minute)})
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: "coder", StepTask: "a",
		CompletedAt: raised.Add(time.Minute)})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		step, ok := standingStep(s)
		if !ok || step.at != phase.Merging {
			t.Fatalf("%s's standing step = %+v (found %t), want its merge", issue.Key, step, ok)
		}
		agent, startedAt, err := engine.upgradedStart(ctx, tx, s, step)
		if err != nil {
			return err
		}
		want := claim.Token(treeRoleToken(t, issue.Key, claim.RoleMerger))
		if agent != want || !startedAt.IsZero() {
			t.Fatalf("upgraded merge start = %s at %s, want %s at an unknown time: the merger's entry predates the coder's retro completion", agent, startedAt, want)
		}
		return nil
	})
}

// movedWorkerIssue seeds the root at the implementer's step 1, whose plan now names the role's
// own agent, with an open run still naming its numbered agent. Entering the step ends that run
// and opens the next under the role's own claim (record.StepRunClaim, RoleWorker).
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
	seedAt(t, pool, root, phase.Implementing)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		numbered, record.RunEntry{Entry: 1, Task: "implement", Given: "implement"}, stepClock, true)
	return issueOf(t, pool, engine, root.Key), numbered
}

// Entering a step whose open run names a numbered agent replaces that run with one on the role's
// own claim and republishes the issue's role holders once. The run changes works_step without a
// claim write, so store's roleHolder publication alone would miss the change. The fake records
// enter's PublishRoleHolders call inside its transaction; daemon/role_holder_publish_test.go
// checks the real queue and commit wake. Removing enter's publication is the negative control.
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
	own := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	if numbered == own {
		t.Fatalf("UNKNOWN: the numbered claim %s equals the role's own token, so no worker move happens", numbered)
	}
	var before, after claim.Token
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		before, err = roleWorkerIn(ctx, engine.store, tx, issue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		if _, _, err = engine.enter(ctx, tx, &s, claim.RoleImplementer, "implement", "", false, nil, taskPull{}); err != nil {
			return err
		}
		after, err = roleWorkerIn(ctx, engine.store, tx, issue, claim.RoleImplementer)
		return err
	})
	if before != numbered || after != own {
		t.Fatalf("the implementer's worker moved from %q to %q, want the numbered claim %q to the role's own %q", before, after, numbered, own)
	}
	if len(calls) != 1 || calls[0] != issue.Key {
		t.Fatalf("enter called PublishRoleHolders with %v, want [%s] once: an entry that moves the step's worker republishes its role holders", calls, issue.Key)
	}
}

// Entering merging uses the merger's own claim, even with a numbered merger's run left open from
// the previous generation. Both the current and last-worker readers must reach the new merge
// run, while the old run keeps its numbered claim as history. The negative control makes enter
// reuse its before claim instead of the claim record.StepRunClaim chose for the new start.
func TestEnteringMergingUsesTheMergersOwnClaimInsteadOfAStaleRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Merging)
	numbered := walkSecondAgent(t, root.Key, claim.RoleMerger)
	own := claim.Token(treeRoleToken(t, root.Key, claim.RoleMerger))
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	seedAt(t, pool, root, phase.Merging)
	stale := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceMerge},
		numbered, record.RunEntry{Entry: 1, Task: "merge", Given: "merge"}, stepClock, true)
	root.Generation++
	seedIssue(t, pool, root)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	forgeTaskPlace(t, pool, root.Key, root.Generation, record.TaskPlace{Kind: record.PlaceMerge})
	standAsRows(t, pool, root.Key)
	var current, last claim.Token
	var old record.Run
	var found bool
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.standingScope(ctx, tx, root)
		if err != nil {
			return err
		}
		if _, _, err = engine.enter(ctx, tx, &s, claim.RoleMerger, "merge", "", false, nil, taskPull{}); err != nil {
			return err
		}
		current, err = roleWorkerIn(ctx, engine.store, tx, root, claim.RoleMerger)
		if err != nil {
			return err
		}
		last, err = engine.taskLastWorker(ctx, tx, root, "", claim.RoleMerger)
		if err != nil {
			return err
		}
		old, found, err = engine.store.Run(ctx, tx, stale.Ref)
		return err
	})
	if current != own || last != own {
		t.Fatalf("the merger's current and last workers = %q and %q, want its own claim %q, not the stale numbered claim %q", current, last, own, numbered)
	}
	if !found || old.Mark != record.RunEnded || old.Claim != numbered {
		t.Fatalf("the previous generation's merger run = %+v (found %t), want it ended with its numbered claim %q kept", old, found, numbered)
	}
}
