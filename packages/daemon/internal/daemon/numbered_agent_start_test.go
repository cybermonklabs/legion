package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const numberedIssue = "LEGION-2610"

// A step whose role an earlier agent of the issue holds the name of runs as a second agent of that
// role, on a claim and in a session of its own. The reachable case: the issue's first generation
// ran its plan as `implementer:a tester:a reviewer`, so key a's agent took the name implementer and
// did the implementer's step on the claim `…-implementer`, leaving that claim on the implementer's
// phases row. The issue is re-admitted, and its owner gives `implementer tester:a reviewer` before
// the new generation's work: it drops the key from step 1, so the agent of that step is named
// implementer-2 (record.NameAgents), and key a moves to the tester's step. The start of the
// generation's first step (workflow.Engine.StartFirstPhase) enters the implementer's step: enter
// names the step a second agent works on the claim of that agent (record.StepRunClaim),
// implementer-2's own, from the entry on, so the start the entry queues reaches implementer-2
// (record.Run.Claim), the launch spawns implementer-2 in a session of its own, and a completion
// from key a's claim for that step is refused as another claim's (intake.StepWorkerFence). Key a's
// own claim, which no longer works the implementer's step, keeps its session: nothing stops it, and
// no launch resumes it.
//
// The fault this catches: enter left the implementer's row naming key a's claim, so
// the start read that carried claim as the worker and the launch landed
// on key a's `…-implementer` with implementer-2 named, which abandons key a's session for a fresh
// one. The control, planted at enter's claim: with enter naming the role's own token in place of
// the step's agent's, the start reaches `…-implementer` and the launch resumes key a's session.
func TestANumberedStepStartsOnItsOwnClaimAndSession(t *testing.T) {
	t.Parallel()
	r := newAdoptionRig(t)
	keyA := r.token(numberedIssue, claim.RoleImplementer) // key a holds the name implementer
	numbered := secondAgentToken(t, numberedIssue, claim.RoleImplementer)
	architect := r.token(numberedIssue, claim.RoleArchitect)
	now := time.Now().UTC()

	// The re-admitted root at generation 2, standing at admitted before its first step, its gate
	// approved.
	issue := record.Issue{Key: numberedIssue, Tree: numberedIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: adoptionProject, Title: "numbered", Generation: 2, Rank: "N",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, Phase: phase.Admitted}

	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	testType := record.BuiltinDeployment.Roles[string(claim.RoleTester)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: numberedIssue, Generation: 2, Version: 2, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: numberedIssue, Generation: 2, Task: "a", PlanVersion: 2, BlockText: "Build it.",
			State: record.TaskWaiting}}
		steps := []record.PlanStep{
			{Issue: numberedIssue, Generation: 2, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer-2"},
			{Issue: numberedIssue, Generation: 2, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: testType, AgentKey: "a", Agent: "implementer"},
			{Issue: numberedIssue, Generation: 2, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		// Generation 1 ran key a's implementer. Its run owns entry 1 and keeps that worker after
		// generation 2's plan names another.
		priorSteps := []record.PlanStep{steps[0], steps[1], steps[2]}
		priorSteps[0].AgentKey, priorSteps[0].Agent = "a", "implementer"
		return seedAfterEarlierGeneration(t, ctx, tx, r.records, v, tasks[0], steps, priorSteps, keyA)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	// Seed the issue over the owner's plan written above, so its seed writes no default plan beside it.
	r.putAdmitted(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: numberedIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, numberedIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The implementer's phases row as key a's handoff of generation 1 left it: it names key a's
		// claim on the step, which enter must override with implementer-2's at the first step.
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: numberedIssue, Role: claim.RoleImplementer, Claim: keyA,
			StepTask: "a", StepPlace: 1,
			HandoffRecord: "impl-1", HandoffCommit: "c1", CompletedAt: now}); err != nil {
			return err
		}
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: numberedIssue, Role: claim.RoleTester, Claim: keyA,
			StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the phases rows: %v", err)
	}

	r.openTree(numberedIssue)
	// Key a's claim, the `…-implementer` it did the implementer's step on, live on its session.
	keyAClaim := supervise.Claim{Token: keyA, Project: "legion", Tree: numberedIssue, Issue: numberedIssue,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses-a",
		SessionFile: "/sessions/a.jsonl", PluginContract: r.sup.deps.PluginContract, Locator: workingPane(keyA)}
	r.admitClaims(keyAClaim)
	r.restoreClaims()

	// The start of generation 2's first step enters the implementer.
	r.enterFirstStep(numberedIssue)

	if !outboxReaches(r.t, r.pool, numberedIssue, "start", numbered) {
		t.Fatalf("the first step's start does not reach implementer-2's claim %s: enter must name the step's agent on the row, not key a's carried claim", numbered)
	}
	if outboxReaches(r.t, r.pool, numberedIssue, "start", keyA) {
		t.Fatalf("the first step's start reaches key a's claim %s, want implementer-2's: enter names the step's agent on the row, not key a's carried claim", keyA)
	}

	r.run()

	if n := spawnsOfToken(r.rt, numbered); n != 1 {
		t.Fatalf("implementer-2's claim %s was spawned %d times, want once in a session of its own", numbered, n)
	}
	if n := launchesOfToken(r.rt, keyA); n != 0 {
		t.Fatalf("key a's claim %s had %d launches, want none: it works the implementer's step no more and its session is kept", keyA, n)
	}
	if got := r.claimOf(numberedIssue, claim.RoleImplementer); got.Token != keyA || got.Session != "ses-a" || got.State != supervise.StateReady {
		t.Fatalf("key a's claim after the first step's start is %s session %q state %s, want %s on ses-a, not stopped", got.Token, got.Session, got.State, keyA)
	}

	// A completion from key a's claim for the implementer's step is refused as another claim's; one
	// from implementer-2's claim is taken as the step's worker (it is not that refusal).
	keyARefusal := r.completion(intake.HandoffComplete{Issue: numberedIssue, Role: claim.RoleImplementer, Claim: keyA,
		Generation: 2, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"})
	if keyARefusal == nil || keyARefusal.Code != "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("key a's completion of the implementer's step = %+v, want HANDOFF_NOT_THE_STEPS_WORKER", keyARefusal)
	}
	numberedRefusal := r.completion(intake.HandoffComplete{Issue: numberedIssue, Role: claim.RoleImplementer, Claim: numbered,
		Generation: 2, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"})
	if numberedRefusal != nil && numberedRefusal.Code == "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("implementer-2's completion of its own step = %+v, want it taken as the step's worker, not refused as another claim's", numberedRefusal)
	}
}

// completion applies a handoff completion through the engine and admission in a fact of its own,
// and answers the refusal it met, nil for one taken.
func (r *adoptionRig) completion(fact intake.HandoffComplete) *intake.Refusal {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", "complete-"+string(fact.Claim), fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply the completion of %s: %v", fact.Claim, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	return result.Refusal
}

// moveBack applies a backward move through the engine and admission in a fact of its own, and
// answers the refusal it met, nil for one taken.
func (r *adoptionRig) moveBack(fact intake.BackwardMove) *intake.Refusal {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", "backward-"+string(fact.By), fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply the move back by %s: %v", fact.By, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	return result.Refusal
}

const crossRoleIssue = "LEGION-2611"

// A keyed agent that works a step of another role runs that step on the role's own claim, not on
// its own name's claim. Key a's agent, named
// implementer by the implementer step of `implementer:a tester:a reviewer`, works the tester step
// too; when that step is entered, its start reaches the tester's own claim `…-tester`, and never
// key a's `…-implementer`. The control, the wide rule: a start that ran a step on its stored
// agent's claim would reach `…-implementer`, abandoning the tester's claim for key a's.
func TestAKeyedAgentOfAnotherRoleStartsOnItsRolesOwnClaim(t *testing.T) {
	t.Parallel()
	r := newAdoptionRig(t)
	keyA := r.token(crossRoleIssue, claim.RoleImplementer) // key a holds the name implementer
	tester := r.token(crossRoleIssue, claim.RoleTester)
	architect := r.token(crossRoleIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: crossRoleIssue, Tree: crossRoleIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: adoptionProject, Title: "cross-role", Generation: 1, Rank: "R",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, Phase: phase.Testing}
	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	testType := record.BuiltinDeployment.Roles[string(claim.RoleTester)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: crossRoleIssue, Generation: 1, Version: 1, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: crossRoleIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build it.",
			State: record.TaskWaiting}}
		steps := []record.PlanStep{
			{Issue: crossRoleIssue, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, AgentKey: "a", Agent: "implementer"},
			{Issue: crossRoleIssue, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: testType, AgentKey: "a", Agent: "implementer"},
			{Issue: crossRoleIssue, Generation: 1, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		return r.records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	r.put(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: crossRoleIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, crossRoleIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: crossRoleIssue, Role: claim.RoleImplementer, Claim: keyA,
			StepTask: "a", StepPlace: 1,
			HandoffRecord: "impl-1", HandoffCommit: "c1", CompletedAt: now})
	}); err != nil {
		t.Fatalf("seed the phases row: %v", err)
	}
	r.openTree(crossRoleIssue)
	r.admitClaims(supervise.Claim{Token: keyA, Project: "legion", Tree: crossRoleIssue, Issue: crossRoleIssue,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses-a",
		SessionFile: "/sessions/a.jsonl", PluginContract: r.sup.deps.PluginContract, Locator: workingPane(keyA)})
	r.restoreClaims()

	// Enter the tester's step, as the promotion of a mid-phase member does, which queues its start.
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fctx := r.engine.OpenFact(ctx)
		issue := *readIssue(t, r.pool, crossRoleIssue)
		scope, err := r.engine.PromotedScope(fctx, tx, issue, claim.RoleTester)
		if err != nil {
			return err
		}
		if _, err := r.engine.StartPromotedWorker(fctx, tx, scope, claim.RoleTester, false, nil); err != nil {
			return err
		}
		return r.engine.SettleFact(fctx, tx)
	}); err != nil {
		t.Fatalf("start the promoted tester: %v", err)
	}

	if !outboxReaches(r.t, r.pool, crossRoleIssue, "start", tester) {
		t.Fatalf("key a's tester step's start does not reach the tester's own claim %s: a keyed agent of another role runs on its role's own claim, not on key a's implementer claim", tester)
	}
	if outboxReaches(r.t, r.pool, crossRoleIssue, "start", keyA) {
		t.Fatalf("key a's tester step's start reaches key a's implementer claim %s, want the tester's own: the wide rule", keyA)
	}
}

const carriedIssue = "LEGION-2612"

// An entered step names exactly the claim that works it, so a claim an earlier step or generation
// left on the role's row never stays on a row whose step the role's own claim works. The
// implementer's row carries `…-implementer-2` from the issue's first generation, which ran a second
// agent of the role; the plan its owner gives before the re-admitted generation's work has the
// role's own implementer at step 1. When that generation's first step starts, the entry names the
// row's claim none (the role's own), so the start reaches `…-implementer`, not the
// `…-implementer-2` the row carried. The control, the `if named != ""` guard back: the row keeps
// `…-implementer-2` and the start reaches it, a claim no step of this version works.
func TestAnEnteredStepNamesNoneOverAClaimAnEarlierStepLeft(t *testing.T) {
	t.Parallel()
	r := newAdoptionRig(t)
	own := r.token(carriedIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, carriedIssue, claim.RoleImplementer)
	architect := r.token(carriedIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: carriedIssue, Tree: carriedIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: adoptionProject, Title: "carried", Generation: 2, Rank: "C",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, Phase: phase.Admitted}
	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: carriedIssue, Generation: 2, Version: 2, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: carriedIssue, Generation: 2, Task: "a", PlanVersion: 2, BlockText: "Build it.",
			State: record.TaskWaiting}}
		steps := []record.PlanStep{
			{Issue: carriedIssue, Generation: 2, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer"},
			{Issue: carriedIssue, Generation: 2, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		// Keep generation 1's numbered worker and entry on the run it started.
		priorSteps := []record.PlanStep{steps[0], steps[1]}
		priorSteps[0].Agent = "implementer-2"
		return seedAfterEarlierGeneration(t, ctx, tx, r.records, v, tasks[0], steps, priorSteps, numbered)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	r.putAdmitted(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: carriedIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, carriedIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The implementer's row carries a second agent's claim from generation 1.
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: carriedIssue, Role: claim.RoleImplementer, Claim: numbered,
			StepTask: "a", StepPlace: 1,
			HandoffRecord: "impl-1", HandoffCommit: "c1", CompletedAt: now})
	}); err != nil {
		t.Fatalf("seed the phases row: %v", err)
	}
	r.openTree(carriedIssue)
	r.admitClaims(supervise.Claim{Token: own, Project: "legion", Tree: carriedIssue, Issue: carriedIssue,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses-own",
		SessionFile: "/sessions/own.jsonl", PluginContract: r.sup.deps.PluginContract, Locator: workingPane(own)})
	r.restoreClaims()

	r.enterFirstStep(carriedIssue)

	if !outboxReaches(r.t, r.pool, carriedIssue, "start", own) {
		t.Fatalf("the first step's start does not reach the implementer's own claim %s: an entered step of the role's own agent names the row none, over any claim it carried", own)
	}
	if outboxReaches(r.t, r.pool, carriedIssue, "start", numbered) {
		t.Fatalf("the first step's start reaches the carried claim %s, want the role's own: a claim an earlier step left must not stay on the row", numbered)
	}
}

const ownStepIssue = "LEGION-2613"

// A numbered agent of a role is refused the completion and the move back of a step the role's own
// claim works. Its completion is of no task of the plan: the task of a completion is the task of
// its claim's stored run (Engine.completionScope, record.Store.RunOfClaim), and implementer-2 has
// no run. Its report of the task that merges is refused HANDOFF_NOT_CURRENT_PHASE
// (intake.NoStepOfPlan): the completion's task is judged before the step-worker fence is reached.
// The implementer's entry run names its own token (record.Run.Claim), so the step-worker fence
// refuses any other claim of the role its move back (Engine.backward, BACKWARD_REFUSED).
// The plan carries a planner, so implementing moves back to planning and the move reaches that
// fence rather than the phase guard: the role's own claim's move back is taken, the control that
// the refusal is the fence's. A fence that reads no worker would let a numbered claim through.
func TestANumberedClaimCannotCompleteOrMoveBackAStepTheRolesOwnWorks(t *testing.T) {
	t.Parallel()
	r := newAdoptionRig(t)
	own := r.token(ownStepIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, ownStepIssue, claim.RoleImplementer)
	architect := r.token(ownStepIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: ownStepIssue, Tree: ownStepIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: adoptionProject, Title: "own-step", Generation: 1, Rank: "O",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, Phase: phase.Implementing}
	planType := record.BuiltinDeployment.Roles[string(claim.RolePlanner)].Type
	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	testType := record.BuiltinDeployment.Roles[string(claim.RoleTester)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: ownStepIssue, Generation: 1, Version: 1, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: ownStepIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build it.",
			State: record.TaskWaiting}}
		steps := []record.PlanStep{
			{Issue: ownStepIssue, Generation: 1, Task: "a", Position: 1, Role: string(claim.RolePlanner), Type: planType, Agent: "planner"},
			{Issue: ownStepIssue, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer"},
			{Issue: ownStepIssue, Generation: 1, Task: "a", Position: 3, Role: string(claim.RoleTester), Type: testType, Agent: "tester"},
			{Issue: ownStepIssue, Generation: 1, Task: "a", Position: 4, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		return r.records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	r.put(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: ownStepIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, ownStepIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The implementer's step runs on the role's own claim: the row names none, the "" enter
		// writes for the role's own (TestAnEnteredStepNamesNoneOverAClaimAnEarlierStepLeft).
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: ownStepIssue, Role: claim.RoleImplementer,
			StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the phases row: %v", err)
	}
	r.openTree(ownStepIssue)

	// implementer-2's agent runs no step of the plan, so its completion is refused as of no task
	// (HANDOFF_NOT_CURRENT_PHASE) before the step-worker fence judges its claim.
	if refusal := r.completion(intake.HandoffComplete{Issue: ownStepIssue, Role: claim.RoleImplementer, Claim: numbered,
		Generation: 1, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"}); refusal == nil || refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("implementer-2's completion of the implementer's step = %+v, want HANDOFF_NOT_CURRENT_PHASE: its agent runs no step of the plan", refusal)
	}
	if refusal := r.moveBack(intake.BackwardMove{Issue: ownStepIssue, Requester: claim.RoleImplementer, By: numbered,
		To: phase.Planning, Reason: "the plan missed a case"}); refusal == nil || refusal.Code != "BACKWARD_REFUSED" {
		t.Fatalf("implementer-2's move back = %+v, want BACKWARD_REFUSED: only the step's worker's move sends it back", refusal)
	}
	if refusal := r.moveBack(intake.BackwardMove{Issue: ownStepIssue, Requester: claim.RoleImplementer, By: own,
		To: phase.Planning, Reason: "the plan missed a case"}); refusal != nil {
		t.Fatalf("the implementer's own move back = %+v, want it taken as the step's worker, not refused as another claim's", refusal)
	}
}

// putAdmitted seeds issue at admitted over the plan written before it, its one task waiting at no
// act (seedIssueAt).
func (r *adoptionRig) putAdmitted(issue record.Issue) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, issue, phase.Admitted)
		return err
	}); err != nil {
		r.t.Fatalf("seed %s at admitted: %v", issue.Key, err)
	}
}

// enterFirstStep starts the first step of the issue keyed key in a fact of its own
// (workflow.Engine.StartFirstPhase), as the waiting line starts an admitted issue whose gate is
// open.
func (r *adoptionRig) enterFirstStep(key string) {
	r.t.Helper()
	if err := store.Transact(r.engine.OpenFact(r.ctx), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		if err := r.engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("start the first step of %s: %v", key, err)
	}
}

// seedAfterEarlierGeneration records the issue's first generation before its re-admission: the
// plan of priorSteps at version 1, its task at step 1, and that step's run under token, ended. Then
// it records the plan of version at the generation the re-admission opened, as the owner gives it
// before that generation's work.
func seedAfterEarlierGeneration(t *testing.T, ctx context.Context, tx pgx.Tx, records record.Store, version record.PlanVersion, task record.PlanTask,
	steps, priorSteps []record.PlanStep, token claim.Token) error {
	t.Helper()
	previous, prior := version, task
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	previous.Generation, previous.Version = 1, 1
	prior.Generation, prior.PlanVersion, prior.State, prior.Place = 1, 1, record.TaskRunning, place
	earlier := make([]record.PlanStep, 0, len(priorSteps))
	for _, step := range priorSteps {
		step.Generation = 1
		earlier = append(earlier, step)
	}
	if err := records.PutPlan(ctx, tx, previous, []record.PlanTask{prior}, earlier); err != nil {
		return err
	}
	id := storedTaskID(t, tx, records, version.Issue, 1, task.Task)
	at := version.GivenAt
	run, err := records.StartRun(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: at,
		Entry: record.RunEntry{Entry: 1, Task: "implement"}, Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(version.Issue, 1, ref.Place(), ref.Starts()), Task: task.Task, Kind: record.PlaceStep,
				Step: 1, Role: string(claim.RoleImplementer), Agent: string(token), Generation: 1, StartedAt: &at}
		}})
	if err != nil {
		return err
	}
	if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
		return err
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
}

// spawnsOfToken is how many fresh spawns the runtime made of token (no session resumed).
func spawnsOfToken(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, call := range rt.Calls() {
		if call.Method == "Spawn" && call.Spec.Claim == token {
			n++
		}
	}
	return n
}

// launchesOfToken is how many spawns or resumes the runtime made of token.
func launchesOfToken(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			n++
		}
	}
	return n
}
