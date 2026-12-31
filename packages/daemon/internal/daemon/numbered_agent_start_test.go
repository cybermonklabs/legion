package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const numberedIssue = "LEGION-2610"

func TestANumberedStepStartsOnItsOwnClaimAndSession(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	keyA := r.token(numberedIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, numberedIssue, claim.RoleImplementer)
	architect := r.token(numberedIssue, claim.RoleArchitect)
	now := time.Now().UTC()

	issue := record.Issue{Key: numberedIssue, Tree: numberedIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: builderProject, Title: "numbered", Generation: 1, Rank: "N",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1,
		Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: &now}}

	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	testType := record.BuiltinDeployment.Roles[string(claim.RoleTester)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: numberedIssue, Generation: 1, Version: 2, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: numberedIssue, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build it.",
			State: record.TaskStopped, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, StoppedReason: "the owner stopped it"}}
		steps := []record.PlanStep{
			{Issue: numberedIssue, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer-2"},
			{Issue: numberedIssue, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: testType, AgentKey: "a", Agent: "implementer"},
			{Issue: numberedIssue, Generation: 1, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		priorSteps := []record.PlanStep{steps[0], steps[1], steps[2]}
		priorSteps[0].AgentKey, priorSteps[0].Agent = "a", "implementer"
		return seedStoppedAfterEarlierRun(t, ctx, tx, r.records, v, tasks[0], steps, priorSteps, keyA)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	r.put(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: numberedIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, numberedIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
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
	keyAClaim := supervise.Claim{Token: keyA, Project: "legion", Tree: numberedIssue, Issue: numberedIssue,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses-a",
		SessionFile: "/sessions/a.jsonl", PluginContract: r.sup.deps.PluginContract, Locator: workingPane(keyA)}
	r.admitClaims(keyAClaim)
	r.restoreClaims()

	r.apply("todo", intake.DispatchIssue{Key: numberedIssue, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "numbered", Rank: "N"})

	if !outboxReaches(r.t, r.pool, numberedIssue, "start", numbered) {
		t.Fatalf("the restart's start does not reach implementer-2's claim %s: enter must name the step's agent on the row, not key a's carried claim", numbered)
	}
	if outboxReaches(r.t, r.pool, numberedIssue, "start", keyA) {
		t.Fatalf("the restart's start reaches key a's claim %s, want implementer-2's: enter names the step's agent on the row, not key a's carried claim", keyA)
	}

	r.run()

	if n := spawnsOfToken(r.rt, numbered); n != 1 {
		t.Fatalf("implementer-2's claim %s was spawned %d times, want once in a session of its own", numbered, n)
	}
	if n := launchesOfToken(r.rt, keyA); n != 0 {
		t.Fatalf("key a's claim %s had %d launches, want none: it works the implementer's step no more and its session is kept", keyA, n)
	}
	if got := r.claimOf(numberedIssue, claim.RoleImplementer); got.Token != keyA || got.Session != "ses-a" || got.State != supervise.StateReady {
		t.Fatalf("key a's claim after the restart is %s session %q state %s, want %s on ses-a, not stopped", got.Token, got.Session, got.State, keyA)
	}

	keyARefusal := r.completion(intake.HandoffComplete{Issue: numberedIssue, Role: claim.RoleImplementer, Claim: keyA,
		Generation: 1, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"})
	if keyARefusal == nil || keyARefusal.Code != "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("key a's completion of the implementer's step = %+v, want HANDOFF_NOT_THE_STEPS_WORKER", keyARefusal)
	}
	numberedRefusal := r.completion(intake.HandoffComplete{Issue: numberedIssue, Role: claim.RoleImplementer, Claim: numbered,
		Generation: 1, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"})
	if numberedRefusal != nil && numberedRefusal.Code == "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("implementer-2's completion of its own step = %+v, want it taken as the step's worker, not refused as another claim's", numberedRefusal)
	}
}

func (r *builderRig) completion(fact intake.HandoffComplete) *intake.Refusal {
	r.t.Helper()
	result, err := complete(r.t, r.ctx, r.pool, "complete-"+string(fact.Claim), fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply the completion of %s: %v", fact.Claim, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	return result.Refusal
}

func (r *builderRig) moveBack(fact intake.BackwardMove) *intake.Refusal {
	r.t.Helper()
	result, err := intake.ApplyFact(r.ctx, r.pool, "test", "backward-"+string(fact.By), fact, r.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply the move back by %s: %v", fact.By, err)
	}
	settleOwedPasses(r.t, r.pool, r.engine, r.admission)
	return result.Refusal
}

const crossRoleIssue = "LEGION-2611"

func TestAKeyedAgentOfAnotherRoleStartsOnItsRolesOwnClaim(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	keyA := r.token(crossRoleIssue, claim.RoleImplementer)
	tester := r.token(crossRoleIssue, claim.RoleTester)
	architect := r.token(crossRoleIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: crossRoleIssue, Tree: crossRoleIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: builderProject, Title: "cross-role", Generation: 1, Rank: "R",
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

	if err := store.TransactScoped(r.ctx, r.pool, "the promotion's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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

func TestAnEnteredStepNamesNoneOverAClaimAnEarlierStepLeft(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	own := r.token(carriedIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, carriedIssue, claim.RoleImplementer)
	architect := r.token(carriedIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: carriedIssue, Tree: carriedIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: builderProject, Title: "carried", Generation: 1, Rank: "C",
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1,
		Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: &now}}
	implType := record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type
	reviewType := record.BuiltinDeployment.Roles[string(claim.RoleReviewer)].Type
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: carriedIssue, Generation: 1, Version: 2, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: now}
		tasks := []record.PlanTask{{Issue: carriedIssue, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build it.",
			State: record.TaskStopped, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, StoppedReason: "the owner stopped it"}}
		steps := []record.PlanStep{
			{Issue: carriedIssue, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: implType, Agent: "implementer"},
			{Issue: carriedIssue, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: reviewType, Agent: "reviewer"},
		}
		priorSteps := []record.PlanStep{steps[0], steps[1]}
		priorSteps[0].Agent = "implementer-2"
		return seedStoppedAfterEarlierRun(t, ctx, tx, r.records, v, tasks[0], steps, priorSteps, numbered)
	}); err != nil {
		t.Fatalf("seed the plan: %v", err)
	}
	r.put(issue)
	putOutboxGate(r.t, r.pool, r.records, record.DesignGate{Issue: carriedIssue, Step: record.DesignStepSpec,
		ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: 1, At: now}})
	putOutboxTold(r.t, r.pool, r.records, carriedIssue, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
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

	r.apply("todo", intake.DispatchIssue{Key: carriedIssue, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "carried", Rank: "C"})

	if !outboxReaches(r.t, r.pool, carriedIssue, "start", own) {
		t.Fatalf("the restart's start does not reach the implementer's own claim %s: an entered step of the role's own agent names the row none, over any claim it carried", own)
	}
	if outboxReaches(r.t, r.pool, carriedIssue, "start", numbered) {
		t.Fatalf("the restart's start reaches the carried claim %s, want the role's own: a claim an earlier step left must not stay on the row", numbered)
	}
}

const ownStepIssue = "LEGION-2613"

func TestANumberedClaimCannotCompleteOrMoveBackAStepTheRolesOwnWorks(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	own := r.token(ownStepIssue, claim.RoleImplementer)
	numbered := secondAgentToken(t, ownStepIssue, claim.RoleImplementer)
	architect := r.token(ownStepIssue, claim.RoleArchitect)
	now := time.Now().UTC()
	issue := record.Issue{Key: ownStepIssue, Tree: ownStepIssue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: builderProject, Title: "own-step", Generation: 1, Rank: "O",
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
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: ownStepIssue, Role: claim.RoleImplementer,
			StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the phases row: %v", err)
	}
	r.openTree(ownStepIssue)

	if refusal := r.completion(intake.HandoffComplete{Issue: ownStepIssue, Role: claim.RoleImplementer, Claim: numbered,
		Generation: 1, Summary: "implemented", Commit: "c2", HandoffRecord: "impl-2"}); refusal == nil || refusal.Code != "HANDOFF_NOT_THE_STEPS_WORKER" {
		t.Fatalf("implementer-2's completion of the implementer's step = %+v, want HANDOFF_NOT_THE_STEPS_WORKER: the role's own claim works it", refusal)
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

func seedStoppedAfterEarlierRun(t *testing.T, ctx context.Context, tx pgx.Tx, records record.Store, version record.PlanVersion, task record.PlanTask,
	steps, priorSteps []record.PlanStep, token claim.Token) error {
	t.Helper()
	previous, prior := version, task
	previous.Version, prior.PlanVersion, prior.State, prior.StoppedReason = 1, 1, record.TaskRunning, ""
	if err := records.PutPlan(ctx, tx, previous, []record.PlanTask{prior}, priorSteps); err != nil {
		return err
	}
	id := storedTaskID(t, tx, records, version.Issue, version.Generation, task.Task)
	at := version.GivenAt
	run, err := records.StartRun(ctx, tx, id, prior.Place, record.RunStart{Claim: token, StartedAt: at,
		Entry: record.RunEntry{Entry: 1, Task: "implement"}, Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(version.Issue, version.Generation, ref.Place(), ref.Starts()), Task: task.Task, Kind: record.PlaceStep,
				Step: 1, Role: string(claim.RoleImplementer), Agent: string(token), Generation: version.Generation, StartedAt: &at}
		}})
	if err != nil {
		return err
	}
	if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
		return err
	}
	if err := records.StopTask(ctx, tx, id, "the owner stopped it"); err != nil {
		return err
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
}

func spawnsOfToken(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, call := range rt.Calls() {
		if call.Method == "Spawn" && call.Spec.Claim == token {
			n++
		}
	}
	return n
}

func launchesOfToken(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			n++
		}
	}
	return n
}
