package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// completionAt is role's completion of LEGION-208 at generation from token, serving entry and
// naming handoff at version, which Dispatch wrote at written (zero for a fact that carries no
// time); a tester's carries the verdict pass.
func completionAt(generation uint64, role claim.Role, token claim.Token, entry int64, handoff string, version int, written time.Time) intake.HandoffComplete {
	fact := intake.HandoffComplete{Generation: generation, Issue: "LEGION-208", Role: role, Claim: token, Entry: entry, Summary: "done",
		Commit: "head", HandoffRecord: handoff, HandoffVersion: version, HandoffWrittenAt: written}
	if role == claim.RoleTester {
		fact.Verdict = "pass"
	}
	return fact
}

// takes applies fact under id and fails the test unless the workflow takes it.
func takes(t *testing.T, apply func(string, intake.Fact) intake.Result, id string, fact intake.HandoffComplete) {
	t.Helper()
	if result := apply(id, fact); result.Refusal != nil {
		t.Fatalf("%s naming %s = %+v, want it taken", id, fact.HandoffRecord, result.Refusal)
	}
}

// readmitsAt starts key's next generation at at, as a re-admission does: the engine's clock reads at
// from here on, the issue stands at admitted on its next generation, and the tree's generation it
// leaves is cleared (Engine.ClearTreeGeneration), which keeps each role's row now alone.
func readmitsAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		issue.Generation++
		issue.Phase = phase.Admitted
		if err := engine.store.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		return engine.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation-1, at)
	})
}

// A second agent of a role is refused the record it named in the generation a clear ended, though
// the clear deleted every row that held it (record.HandoffNotNew): Dispatch wrote the record before
// the run the completion reports began. In `implementer reviewer implementer reviewer`, whose step
// 4 runs as reviewer-2 (record.NameAgents), reviewer-2 names review-2 at step 4 and its review's
// request for changes returns the task to step 1; the reviewer's step 2 then runs again and names
// review-3, so the reviewer's row now, the one row of the role the re-admission's clear keeps, is
// step 2's, and reviewer-2's row goes with review-2. In the next generation reviewer-2's
// completion of step 4 naming review-2 is refused HANDOFF_NOT_NEW, and one naming a record written
// in its run is taken.
//
// Its control is HandoffNotNew without its time half, the rows alone (HandoffNamedBefore), under
// which review-2 is taken: no row holds it.
func TestASecondAgentIsRefusedTheRecordItNamedInTheGenerationAClearEnded(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	ended := stepClock
	clockReads(engine, ended)
	root := stepRoot(t, pool, phase.Admitted)
	words, err := plan.ParseSteps("implementer reviewer implementer reviewer")
	if err != nil {
		t.Fatal(err)
	}
	stepsOf := func(generation uint64) []record.PlanStep {
		return record.NameAgents(nil, nil, nil, planSteps(plan.Deployment{Roles: plan.BuiltinRoles()}, root.Key, generation, "a", words))
	}
	implementer, second := agentToken(t, "implementer"), agentToken(t, "implementer-2")
	reviewer, reviewer2 := agentToken(t, "reviewer"), agentToken(t, "reviewer-2")
	apply := applyFacts(t, pool, engine)

	seedPlanSteps(t, pool, root.Key, 1, stepsOf(1))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g1-implement-1", completionAt(1, claim.RoleImplementer, implementer, 0, "implement-1", 1, ended))
	takes(t, apply, "g1-review-1", completionAt(1, claim.RoleReviewer, reviewer, 0, "review-1", 1, ended))
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g1-implement-3", completionAt(1, claim.RoleImplementer, second, 0, "implement-3", 2, ended))
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	takes(t, apply, "g1-review-2", completionAt(1, claim.RoleReviewer, reviewer2, 0, "review-2", 2, ended))
	move(t, pool, engine, root.Key, TriggerReviewRejected, stepPlace(1), record.PhaseRow{})
	takes(t, apply, "g1-implement-4", completionAt(1, claim.RoleImplementer, implementer, 0, "implement-4", 3, ended))
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	takes(t, apply, "g1-review-3", completionAt(1, claim.RoleReviewer, reviewer, 0, "review-3", 3, ended))

	next := ended.Add(time.Hour)
	readmitsAt(t, pool, engine, root.Key, next)
	for _, row := range rolesRows(t, pool, root.Key, claim.RoleReviewer) {
		if row.LastHandoff == "review-2" {
			t.Fatalf("after the clear a reviewer row holds review-2: %+v; want reviewer-2's row gone with it", row)
		}
	}
	seedPlanSteps(t, pool, root.Key, 2, stepsOf(2))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g2-implement-1", completionAt(2, claim.RoleImplementer, implementer, 0, "implement-5", 4, next))
	takes(t, apply, "g2-review-1", completionAt(2, claim.RoleReviewer, reviewer, 0, "review-4", 4, next))
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g2-implement-3", completionAt(2, claim.RoleImplementer, second, 0, "implement-6", 5, next))
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))

	fourth := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}]
	old := completionAt(2, claim.RoleReviewer, reviewer2, fourth.Entry, "review-2", 2, ended)
	if result := apply("g2-review-2-again", old); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" {
		t.Fatalf("reviewer-2's completion of step 4 at entry %d naming review-2, which it named in generation 1 = %+v, want HANDOFF_NOT_NEW; step 4's row is %+v",
			fourth.Entry, result.Refusal, fourth)
	}
	takes(t, apply, "g2-review-5", completionAt(2, claim.RoleReviewer, reviewer2, fourth.Entry, "review-5", 5, next.Add(time.Minute)))
}

// clearedAfterAReturnToStepOne runs generation 1 of LEGION-208 on `implementer:a reviewer
// implementer:a tester` to the state the re-admission clears: agent a names implement-1 at step 1
// and implement-3 at step 3, Dispatch writing both at ended, and the tester's fail returns the task
// to step 1, whose row keeps its own record (stepRunRow) and is raised above step 3's. The clear
// keeps that row, the implementer's row now, with implement-1, and deletes step 3's with
// implement-3. Generation 2 then starts at ended plus an hour, step 1 standing on the row the clear
// kept. It answers the pool, the engine, agent a's token, the entry of step 1 and the moment it was
// raised.
func clearedAfterAReturnToStepOne(t *testing.T) (*pgxpool.Pool, *Engine, claim.Token, int64, time.Time, time.Time) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	ended := stepClock
	clockReads(engine, ended)
	root := stepRoot(t, pool, phase.Admitted)
	words := []string{"implementer:a", "reviewer", "implementer:a", "tester"}
	implementer := agentToken(t, "implementer")
	apply := applyFacts(t, pool, engine)

	seedStepsPlan(t, pool, root.Key, 1, words...)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g1-implement-1", completionAt(1, claim.RoleImplementer, implementer, 0, "implement-1", 1, ended))
	takes(t, apply, "g1-review-1", completionAt(1, claim.RoleReviewer, agentToken(t, "reviewer"), 0, "review-1", 1, ended))
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	takes(t, apply, "g1-implement-3", completionAt(1, claim.RoleImplementer, implementer, 0, "implement-3", 3, ended))
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(4))
	if result := apply("g1-tester-fails-to-step-1", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleTester, Claim: agentToken(t, "tester"),
		Summary: "fails", Commit: "head", Verdict: "fail", ReturnTo: 1, HandoffRecord: "test-1", HandoffVersion: 1}); result.Refusal != nil {
		t.Fatalf("the tester's fail naming step 1 was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))

	next := ended.Add(time.Hour)
	readmitsAt(t, pool, engine, root.Key, next)
	rows := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	if len(rows) != 1 || rows[rowStep{"", 0}].LastHandoff != "implement-1" {
		t.Fatalf("the implementer's rows after the clear = %+v, want the one row of no step, holding implement-1", rows)
	}
	seedStepsPlan(t, pool, root.Key, 2, words...)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	first := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
	if first.LastHandoff != "implement-1" || !first.EntryRaisedAt.Equal(next) {
		t.Fatalf("step 1's row in generation 2 = %+v, want implement-1 kept and its entry raised at %s", first, next)
	}
	return pool, engine, implementer, first.Entry, ended, next
}

// The role's own agent is refused the newest record it named in the generation a clear ended,
// though the row the clear kept holds an earlier step's record (record.HandoffNotNew): Dispatch
// wrote it before the run the completion reports began. Agent a's completion of step 1 in
// generation 2 naming implement-3, which it named at step 3 of generation 1, is refused
// HANDOFF_NOT_NEW (clearedAfterAReturnToStepOne).
//
// Its control is HandoffNotNew without its time half, the rows alone (HandoffNamedBefore), under
// which implement-3 is taken: the kept row holds implement-1.
func TestAnAgentIsRefusedItsNewestRecordOfTheGenerationAClearEnded(t *testing.T) {
	t.Parallel()
	pool, engine, implementer, entry, ended, _ := clearedAfterAReturnToStepOne(t)
	newest := completionAt(2, claim.RoleImplementer, implementer, entry, "implement-3", 3, ended)
	if result := applyFacts(t, pool, engine)("g2-implement-3-again", newest); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" {
		t.Fatalf("agent a's completion of step 1 at entry %d naming implement-3, its newest record of generation 1 = %+v, want HANDOFF_NOT_NEW",
			entry, result.Refusal)
	}
}

// A record Dispatch wrote in the run the completion reports is taken, and so is one written within
// record.ClockSkew before that run's entry was raised, which the two clocks cannot tell from one
// written after it: agent a's completion of step 1 in generation 2 naming implement-5, written five
// seconds before step 1's entry was raised, is taken, and step 1's row records it.
//
// Its control is HandoffNotNew's time half with no bound (a record written before the raise refused
// however near it), under which implement-5 is refused HANDOFF_NOT_NEW.
func TestARecordWrittenInItsRunIsTakenWithinTheClockBound(t *testing.T) {
	t.Parallel()
	pool, engine, implementer, entry, _, next := clearedAfterAReturnToStepOne(t)
	fresh := completionAt(2, claim.RoleImplementer, implementer, entry, "implement-5", 5, next.Add(-5*time.Second))
	takes(t, applyFacts(t, pool, engine), "g2-implement-5", fresh)
	if first := rolesRows(t, pool, "LEGION-208", claim.RoleImplementer)[rowStep{"a", 1}]; first.HandoffRecord != "implement-5" {
		t.Fatalf("step 1's row after the completion = %+v, want implement-5 recorded", first)
	}
}

// A completion whose fact carries no time of its record (Dispatch answered none) is judged by the
// rows alone (record.HandoffNamedBefore): agent a's completion of step 1 in generation 2 naming
// implement-1, which the row the clear kept holds, is refused HANDOFF_NOT_NEW, and one naming
// implement-3, which no row holds since the clear, is taken.
//
// Its control is HandoffNotNew's time half with no check of a zero time, which reads as written
// before every raise, under which implement-3 is refused HANDOFF_NOT_NEW.
func TestACompletionWithNoTimeOfItsRecordIsJudgedByTheRowsAlone(t *testing.T) {
	t.Parallel()
	pool, engine, implementer, entry, _, _ := clearedAfterAReturnToStepOne(t)
	apply := applyFacts(t, pool, engine)
	kept := completionAt(2, claim.RoleImplementer, implementer, entry, "implement-1", 1, time.Time{})
	if result := apply("g2-implement-1-again", kept); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" {
		t.Fatalf("agent a's completion of step 1 naming implement-1, which its kept row holds, with no time = %+v, want HANDOFF_NOT_NEW", result.Refusal)
	}
	takes(t, apply, "g2-implement-3", completionAt(2, claim.RoleImplementer, implementer, entry, "implement-3", 3, time.Time{}))
}
