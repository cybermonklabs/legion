package workflow

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestFailedAttestedInputReturnsOnceToItsLastImplementationAndRejoins(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskPassed, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := records.MarkRunStarted(ctx, tx, root.Key, 1, root.Key, stepClock, true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b", "c"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, 1, id)); err != nil {
				return err
			}
		}
		stored, err := records.Plan(ctx, tx, root.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		if err := records.SetJoinedHeads(ctx, tx, root.Key, 1, "c", "joined-1", inputs); err != nil {
			return err
		}
		if _, err := records.WaitForJoin(ctx, tx, root.Key, 1, "c", stepClock); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, root.Key, 1, "c", record.StepWaitNone, nil)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	// The issue branch must hold only the task's pull request, not the generic root #42.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "a", "b", "c")
	pulls := pullRequestsOf(t, pool, root.Key)
	cPull := pulls[46]
	cPull.HeadSHA = "joined-1"
	seedPR(t, pool, cPull)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer-2"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, started := range []struct {
			task  string
			role  claim.Role
			place int
		}{{"a", claim.RoleImplementer, 2}, {"b", claim.RoleImplementer, 1}} {
			if err := records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: root.Key, Role: started.role,
				StepTask: started.task, StepPlace: started.place,
				HandoffCommit: "head-" + started.task, HandoffRecord: "original-" + started.task,
				HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
				return err
			}
		}
		return nil
	})
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	apply := applyFactsRaw(t, pool, engine)
	failed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "fail")
	failed.Commit, failed.FailedTasks = "joined-1", []string{"a"}
	mustTake(t, "C's failed read", completeRaw(t, pool, engine, "failed-c", failed))
	if !strings.Contains(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")[0].Task, "head-a") {
		t.Fatal("A's return omitted the rejected input head")
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
	if tasks["c"].StepWait != record.StepWaitAttestation || tasks["a"].Counts.Pass != 1 || tasks["a"].PassedHead != "head-a" {
		t.Fatalf("the return lost the pass or wait: %+v", tasks)
	}
	returned := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")
	if len(returned) != 1 || returned[0].FreshSession || startClaim(t, root.Key, returned[0]) != agentClaim(t, root.Key, "implementer") {
		t.Fatalf("A's failed-input return queued %+v, want one start in its implementation agent's session", returned)
	}
	if result := completeRaw(t, pool, engine, "failed-c", failed); !result.Duplicate {
		t.Fatalf("a replay was not deduplicated: %+v", result)
	}
	// Rebuild the engine on the same store. No in-memory failure list is needed to resume C.
	engine = returnEngine()
	apply = applyFactsRaw(t, pool, engine)
	deliverStart(t, pool, root.Key, "a", claim.RoleImplementer)
	fix := completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "fixed-a-report"
	fix.Entry = taskRoleRun(t, pool, engine, root.Key, "a", claim.RoleImplementer).Entry.Entry
	aPull := pulls[44]
	mustTake(t, "A's corrected pull request", apply("fixed-a-push", intake.PullRequestSynchronized{
		Repo: aPull.Repo, Number: aPull.Number, Branch: aPull.Branch, Before: aPull.HeadSHA, HeadSHA: fix.Commit}))
	mustTake(t, "A's fix", completeRaw(t, pool, engine, "fixed-a", fix))
	tasks = tasksOf(t, pool, engine, root.Key)
	if tasks["a"].PassedHead != "fixed-a" || tasks["b"].PassedHead != "head-b" || tasks["c"].StepWait != record.StepWaitJoin || tasks["c"].JoinAttempt != 2 {
		t.Fatalf("C did not wait for a new join of the fixed input: %+v", tasks)
	}
	if len(startsOfTask(t, pool, root.Key, claim.RoleTester, "c")) != 0 || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 0 {
		t.Fatal("C restarted its tester before the join, or started its reviewer before the test")
	}
	joined := intake.TaskJoined{Issue: root.Key, Generation: 1, Task: "c", Branch: tasks["c"].BranchOf(root.Key), Needs: []string{"a", "b"}, Attempt: 1, Head: "joined-1"}
	mustTake(t, "the stale join", apply("old-join", joined))
	if tasksOf(t, pool, engine, root.Key)["c"].StepWait != record.StepWaitJoin || len(startsOfTask(t, pool, root.Key, claim.RoleTester, "c")) != 0 {
		t.Fatal("a stale join released C")
	}
	var stored *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		stored, err = records.Plan(t.Context(), tx, root.Key, 1)
		return err
	})
	joined.Attempt, joined.Head = tasks["c"].JoinAttempt, "joined-2"
	joined.SourceHeads, _ = stored.JoinInputs("c")
	joined.Inputs = maps.Clone(joined.SourceHeads)
	cPull.HeadSHA = "joined-2"
	seedPR(t, pool, cPull)
	mustTake(t, "the corrected join", apply("new-join", joined))
	resumed := startsOfTask(t, pool, root.Key, claim.RoleTester, "c")
	if len(resumed) != 1 || resumed[0].FreshSession || startClaim(t, root.Key, resumed[0]) != agentClaim(t, root.Key, "tester") {
		t.Fatalf("C's tester was not resumed once in its own session: %+v", resumed)
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	var evidence []record.Attestation
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		evidence, err = records.Attestations(t.Context(), tx, root.Key, 1)
		return err
	})
	if b, ok := evidenceOf(evidence, "b", "c", 1); !ok || b.Verdict != "pass" || b.ReadHead != "joined-1" {
		t.Fatalf("B's original pass was erased by the re-entry: %+v", evidence)
	}
	passed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "pass")
	passed.Commit, passed.HandoffRecord = "joined-2", "fixed-test-report"
	mustTake(t, "the corrected test", completeRaw(t, pool, engine, "passed-c", passed))
	if tasksOf(t, pool, engine, root.Key)["c"].Place != stepPlace(2) || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 1 {
		t.Fatal("the passing test did not start C's sequential reviewer")
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleReviewer)
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 0 {
		t.Fatal("merge started before the reviewer attested both inputs")
	}
	reviewed := completedBy(t, root.Key, claim.RoleReviewer, "reviewer", "c", "")
	reviewed.Commit, reviewed.HandoffRecord = "joined-2", "fixed-review-report"
	mustTake(t, "C's completed review", completeRaw(t, pool, engine, "reviewed-c", reviewed))
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: "joined-2"}
		if err := records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		ready, err := engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatal("the reviewer could not attest its exact joined head")
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
	})
	for _, id := range []string{"a", "b", "c"} {
		proveTaskHead(t, pool, engine, root.Key, id)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 1 {
		t.Fatal("the fully attested sink did not start its merger")
	}
}

func TestJoinedReviewUsesItsOwnRunAfterAnEarlierReviewStep(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{
		{Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview},
		{Task: "c", Position: 2, Role: "tester", Type: plan.TypeTesting},
		{Task: "c", Position: 3, Role: "reviewer", Type: plan.TypeReview, Together: true},
	}
	w := Walk{Stored: true, Task: "c", State: record.TaskRunning, Place: stepPlace(2), Steps: steps,
		Line: record.Line(steps, false)}
	place, ok := w.runPlace(claim.RoleReviewer)
	if !ok || place.Place != 3 || place.Task != "c" {
		t.Fatalf("joined review run = %+v, %t; want c step 3", place, ok)
	}
	rows := []record.PhaseRow{
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1, HandoffRecord: "old"},
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 3, HandoffRecord: "joined"},
	}
	row, position, _ := roleRowIn(rows, w, claim.RoleReviewer)
	if position != 3 || row.HandoffRecord != "joined" {
		t.Fatalf("joined review row = %+v at %d, want step 3", row, position)
	}
}
func TestEveryAttesterAndEveryCoReadInputMustPassBeforeDone(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
		{Task: "a", State: record.TaskPassed, PassedHead: "a"},
		{Task: "b", State: record.TaskPassed, PassedHead: "b"},
		{Task: "c", Needs: []string{"a", "b"}},
		{Task: "d", Needs: []string{"a"}},
	}, Steps: map[string][]record.PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"d": {{Position: 1, Role: "reviewer", Type: "review"}},
	}}
	var evidence []record.Attestation
	for _, id := range []string{"a", "b"} {
		for _, position := range []int{1, 2} {
			evidence = append(evidence, record.Attestation{Task: id, Attester: "c", Position: position, SourceHead: id, ReadHead: "joined-c", Verdict: "pass"})
		}
	}
	if taskAttested(stored, "b", evidence) {
		t.Fatal("B became final while D could still return A and require C to re-read both inputs")
	}
	evidence = append(evidence, record.Attestation{Task: "a", Attester: "d", Position: 1, SourceHead: "a", ReadHead: "joined-d", Verdict: "pass"})
	if !taskAttested(stored, "a", evidence) || !taskAttested(stored, "b", evidence) {
		t.Fatal("complete per-step coverage did not satisfy attestation")
	}
	for missing := range evidence {
		without := append([]record.Attestation{}, evidence[:missing]...)
		without = append(without, evidence[missing+1:]...)
		if taskAttested(stored, "b", without) {
			t.Fatalf("omitting required evidence %+v still released B", evidence[missing])
		}
	}
	stored.Tasks[0].PassedHead = "fixed-a"
	if taskAttested(stored, "a", evidence) || taskAttested(stored, "b", evidence) {
		t.Fatal("an old-head pass attested a later implementation commit")
	}
}

func taskRoleRow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		row, err = engine.phaseRowOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return row
}

func taskRoleRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		run, err = engine.entryRunOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return run
}

// proveTaskHead delivers the read-only outbox's verified fact. Real-Git tests exercise the
// producer; these workflow tests keep its entry, attempt, source-head and current-PR fences.
func proveTaskHead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string) {
	t.Helper()
	var fact intake.TaskJoined
	onTask(t, pool, engine, key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		task, _ := s.plan.TaskOf(id)
		inputs, ready := s.plan.JoinInputs(id)
		if !ready {
			t.Fatalf("task %s has no ready input snapshot", id)
		}
		evidence, err := engine.store.Attestations(ctx, tx, key, s.issue.Generation)
		if err != nil {
			return err
		}
		maps.Copy(inputs, s.plan.NeededAttestationHeads(id, evidence))
		run, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, record.StepRoleAt(s.walk.Steps, task.Place))
		if err != nil {
			return err
		}
		fact = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: id, Branch: task.BranchOf(key),
			Needs: task.Needs, Attempt: task.JoinAttempt, Head: task.JoinedHead, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
		fact.Inputs["head:"+id] = task.JoinedHead
		return nil
	})
	mustTake(t, "verified final head of "+id, applyFactsRaw(t, pool, engine)("verified-head-"+id, fact))
}

type attestationFixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	issue  record.Issue
	pulls  map[string]record.PullRequest
}

func newAttestationFixture(t *testing.T, tasks ...planTask) *attestationFixture {
	t.Helper()
	f := &attestationFixture{t: t, pool: attestationPool(t), engine: returnEngine(), pulls: map[string]record.PullRequest{}}
	f.issue = stepRoot(t, f.pool, phase.Testing)
	seedTasks(t, f.pool, f.issue.Key, 1, tasks...)
	// The issue branch must hold only the task's pull request, not the generic root #42.
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.id
	}
	seedTaskPRs(t, f.pool, f.issue.Key, ids...)
	pulls := pullRequestsOf(t, f.pool, f.issue.Key)
	for i, id := range ids {
		f.pulls[id] = pulls[44+i]
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, f.issue.Key, 1, f.issue.Key, stepClock, true); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			inputs, _ := stored.JoinInputs(task.id)
			if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, task.id, "head-"+task.id, inputs); err != nil {
				return err
			}
			if task.state == record.TaskPassed {
				for _, step := range stored.Steps[task.id] {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.Role(step.Role),
						StepTask: task.id, StepPlace: step.Position,
						HandoffCommit: "head-" + task.id, HandoffRecord: "original-" + task.id + "-" + step.Role,
						HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	for _, task := range tasks {
		if task.state != record.TaskPassed {
			continue
		}
		for i, word := range task.steps {
			role, _, _ := strings.Cut(word, ":")
			seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: i + 1},
				agentClaim(t, f.issue.Key, task.agents[i]), record.RunEntry{Entry: 1, Task: "the completed own " + role + " step"}, stepClock, false)
		}
	}
	assertAttestationRun(t, f.pool, f.issue.Key, 1)
	for _, task := range tasks {
		if task.state == record.TaskRunning {
			onTask(t, f.pool, f.engine, f.issue.Key, task.id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return f.engine.start(ctx, tx, s, s.walk.endingRole(s.workPhase()), record.WaitedStart{}, taskPull{})
			})
		}
	}
	return f
}

// assertAttestationRun fails unless run generation of key selects task attestation
// (record.RunRetro.TaskAttestations), so a test on attestationPool cannot walk a legacy-mode run
// unseen.
func assertAttestationRun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	var run *record.RunRetro
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, err = record.NewStore().RunRetro(t.Context(), tx, key, generation)
		return err
	})
	if run == nil || !run.TaskAttestations {
		t.Fatalf("run %d of %s is a legacy-mode run (%+v), want one that selects task attestation", generation, key, run)
	}
}

func (f *attestationFixture) complete(id string, role claim.Role, agent claim.Agent, verdict, report string, failed ...string) intake.Result {
	f.t.Helper()
	fact := completedBy(f.t, f.issue.Key, role, agent, id, verdict)
	fact.HandoffRecord, fact.FailedTasks = report, failed
	fact.Entry = taskRoleRun(f.t, f.pool, f.engine, f.issue.Key, id, role).Entry.Entry
	key := report
	if len(failed) > 0 {
		ordered := slices.Clone(failed)
		slices.Sort(ordered)
		key += ":failed:" + strings.Join(ordered, ",")
	}
	return completeRaw(f.t, f.pool, f.engine, key, fact)
}

func attestationMessages(t *testing.T, pool *pgxpool.Pool, issue string) []record.CapPrompt {
	t.Helper()
	var messages []record.CapPrompt
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindCapPrompt)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCapPrompt, Issue: issue, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, payload.(record.CapPrompt))
	}
	return messages
}

// deliverStart stands for the outbox running the one queued start of role's step of task, after
// which that step's agent works it and completes it: the outbox deletes a row it ran, as
// deliverRetro stands for the run of a retro's start. A start still queued is one no agent took,
// and a later start of the same plan task is written in its place (record.Postgres.EnqueueStart),
// so a walk that leaves its starts queued cannot tell the starts a transition makes. It fails
// unless exactly one such start is queued, and answers it.
func deliverStart(t *testing.T, pool *pgxpool.Pool, key, task string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	var delivered []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindSupervise)) {
		start := decodeSupervise(t, row)
		if start.Op != "start" || start.PlanTask != task || start.Role != role {
			continue
		}
		if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
			t.Fatalf("deliver the start of task %s's %s: %v", task, role, err)
		}
		delivered = append(delivered, start)
	}
	if len(delivered) != 1 {
		t.Fatalf("task %s's %s had %d queued starts to take, want one: %+v", task, role, len(delivered), delivered)
	}
	return delivered[0]
}

// taskStarts is each queued start of task's steps, of any role, oldest first.
func taskStarts(t *testing.T, pool *pgxpool.Pool, key, task string) []record.SuperviseRequest {
	t.Helper()
	return slices.DeleteFunc(superviseRowsOf(t, pool, key, "start"), func(start record.SuperviseRequest) bool { return start.PlanTask != task })
}

func TestAnImplementingDependentContinuesItsOwnStepsDuringAnInputRepair(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-d", "test-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
	// C's tester and D's implementer each took the start of the step it works.
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleImplementer)
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "C failing A", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.Counts.Pass != 0 || after.Ref != before.Ref || after.Entry != before.Entry ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatal("the failure message restarted D or changed its active entry")
	}
	messages := attestationMessages(t, f.pool, f.issue.Key)
	if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "impl-d") ||
		!strings.Contains(messages[0].Body, "head-a") || !strings.Contains(messages[0].Body, "head-c") {
		t.Fatalf("D did not receive the exact failed input/read heads: %+v", messages)
	}
	mustTake(t, "D completing its own implementation during A's repair", f.complete("d", claim.RoleImplementer, "impl-d", "", "d-implemented"))
	if starts := taskStarts(t, f.pool, f.issue.Key, "d"); len(starts) != 1 || starts[0].Role != claim.RoleTester ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "test-d") {
		t.Fatalf("D's own implementation did not start only its own next step: %+v", starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleTester)
	mustTake(t, "D testing its own work during A's repair", f.complete("d", claim.RoleTester, "test-d", "pass", "d-tested"))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || d.JoinedHead != "head-d" ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("D's own work was blocked or restarted during A's repair: %+v", d)
	}
	// A later upstream pass still cannot restart a D that has passed its own steps. A's
	// implementer took its return's start before it completed the repair.
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	fixed := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fixed.Commit, fixed.HandoffRecord = "fixed-a", "a-repaired"
	fixed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	pr := f.pulls["a"]
	pr.HeadSHA = fixed.Commit
	seedPR(t, f.pool, pr)
	mustTake(t, "A's repaired implementation", completeRaw(t, f.pool, f.engine, "a-repaired", fixed))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("A's pass automatically returned D: %+v", d)
	}
}

// A failed step that attests its own task, with no step of the type implementation before it,
// returns nothing (R24), and the task goes on (R7): in a run of task attestations, task a's plan is
// `tester implementer tester`, so its tester at step 1 attests a, a task with an implementation
// step, and no step before it can take the work. The tester's fail moves a to step 2, where its
// implementer starts, and that start tells the tester's report; no return is counted, the tester
// is not started again, and the tester's run of step 1 ends failed, returning nowhere.
//
// The fault it catches is a fail of such a step read as a step that runs again itself (its control:
// the workflow core's returnWork without its goesOn branch, agents-b-red-tip-goes-on-core.patch),
// under which a stands at step 1 with its pass raised and the tester started again. The run of
// TestAStepWithNoImplementationBeforeItRunsAgainAtItsPlace, which predates task attestations, is
// the other side.
func TestAFailedStepThatAttestsItsOwnTaskWithNoImplementationBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t, goesOnTask())
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]

	mustTake(t, "a's tester failing before a's implementation", f.complete("a", claim.RoleTester, "test-a", "fail", "tested-before-build"))

	assertWentOn(t, f, before)
	starts := taskStarts(t, f.pool, f.issue.Key, "a")
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].Phase != phase.Implementing {
		t.Fatalf("a's starts after its tester's fail = %+v, want the implementer's one, of implementing", starts)
	}
	if want := " " + testerVerdictLabel + ": fail."; !strings.Contains(starts[0].Task, want) {
		t.Fatalf("the implementer's start = %q, want it to tell the tester's report %q", starts[0].Task, want)
	}
}

// The engine's own move of TestAFailedStepThatAttestsItsOwnTaskWithNoImplementationBeforeItGoesOn's
// fail (transition, engine_transition.go's goesOn) ends the tester's run as the workflow core does:
// failed, returning nowhere (endOfTransition), with a at step 2 and no return counted, and writes
// the verdict fail on the tester's row at step 1, so the pass of a's last step runs it again (R24,
// writeEarlyFail). The faults it catches are an end that reads every fail as a return
// (endOfTransition without goesOnFrom, agents-b-red-tip-goes-on-engine.patch), which names step 2 as
// the place the fail returned to, and a fail that leaves the row's verdict as the report wrote it
// (agents-b-red-r24-engine-verdict.patch).
func TestTheEnginesMoveOfAFailThatGoesOnReturnsNowhere(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t, goesOnTask())
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]

	taskMoves(t, f.pool, f.engine, f.issue.Key, "a", TriggerTesterFailed, "")

	assertWentOn(t, f, before)
	if row := f.stepRow(claim.RoleTester, 1); row.Verdict != "fail" {
		t.Fatalf("the tester's row at step 1 after its fail = %+v, want the verdict fail, which the last step's pass reads as a run again owed", row)
	}
}

// goesOnTask is task a of `tester implementer tester`, running at its tester's step 1.
func goesOnTask() planTask {
	return planTask{id: "a", steps: []string{"tester", "implementer", "tester"}, agents: []claim.Agent{"test-a", "impl-a", "test-a2"},
		state: record.TaskRunning, place: stepPlace(1)}
}

// assertWentOn fails the test unless task a of f went on from its tester's fail at step 1: running
// at step 2 with the return counts it had before, and the run of step 1 ended failed, returning
// nowhere.
func assertWentOn(t *testing.T, f *attestationFixture, before record.PlanTask) {
	t.Helper()
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(2) || !sameReturnCounts(a.Counts, before.Counts) {
		t.Fatalf("task a after its tester's fail = %s at %+v with counts %+v (before %+v), want running at step 2, its implementer's, with no return counted: a step that attests its own task with no implementation step before it returns nothing, and the task goes on",
			a.State, a.Place, a.Counts, before.Counts)
	}
	if end := lastEndOfStep(t, f.pool, f.issue.Key, 1); resultOf(end) != "failed" || end.ReturnedTo != nil {
		t.Fatalf("the end of step 1 = %+v, want failed, returning nowhere", end)
	}
}

// earlyEngineLine is task a of an attesting plan whose first step attests a's own task before its
// implementer (R24), moved by the engine's own transition (taskMoves), as rerun_early_step_test.go's
// earlyLine is for the workflow core: `tester implementer`, or `critic implementer tester`, the
// critic a role of the deployment of the type review. first is the first step's role, and pass and
// fail the triggers of its pass and its fail; the task's last step is the implementer's or the
// tester's.
type earlyEngineLine struct {
	name       string
	steps      []string
	agents     []claim.Agent
	first      claim.Role
	pass, fail TriggerKind
}

func earlyEngineLines() []earlyEngineLine {
	return []earlyEngineLine{
		{name: "tester implementer", steps: []string{"tester", "implementer"}, agents: []claim.Agent{"test-a", "impl-a"},
			first: claim.RoleTester, pass: TriggerTesterPassed, fail: TriggerTesterFailed},
		{name: "critic implementer tester", steps: []string{"critic", "implementer", "tester"}, agents: []claim.Agent{"critic-a", "impl-a", "test-a"},
			first: "critic", pass: TriggerStepPassed, fail: TriggerStepFailed},
	}
}

// start is the line's plan, a stored plan of an earlier release written to the store as it stands
// (seedTasks, past the registration's refusals), with task a running at its first step, whose start
// the engine wrote, on an attesting run whose deployment defines the critic. Where merges is false,
// task z (`implementer`, waiting) needs a, so z merges and a does not: the pass of a's last step
// moves a to done, passed, which no settle of the workflow core moves again (its settlePass moves
// only a task that waits at the merge's gate), so that pass reaches the engine's own run again
// alone. Where a merges, the pass of its last step that the engine leaves waiting at the merge's
// gate is moved on by the core's settle of the fact (SettleFact, settlePass, moveOn, rerunEarly),
// which runs the failed step again itself.
func (l earlyEngineLine) start(t *testing.T, merges bool) *attestationFixture {
	t.Helper()
	tasks := []planTask{{id: "a", steps: l.steps, agents: l.agents, state: record.TaskWaiting}}
	if !merges {
		tasks = append(tasks, planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"a"}, state: record.TaskWaiting})
	}
	f := newAttestationFixture(t, tasks...)
	f.engine = withDeployment(f.engine)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if _, err := tx.Exec(ctx, `update plan_steps set type = 'review' where issue = $1 and task = 'a' and role = 'critic'`, f.issue.Key); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, f.issue.Key, 1, "a"), stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, f.pool, f.issue.Key)
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.start(ctx, tx, s, l.first, record.WaitedStart{}, taskPull{})
	})
	return f
}

// reports writes the completion of role's step of task a at place, with verdict at commit, on its
// phases row as the completion route records it before a move, then moves a on trigger by the
// engine's own transition (taskMoves).
func (f *attestationFixture) reports(role claim.Role, place int, verdict, commit string, trigger TriggerKind) {
	f.t.Helper()
	seedRecord(f.t, f.pool, func(tx pgx.Tx) error {
		ctx, records := f.t.Context(), record.NewStore()
		rows, err := records.Phases(ctx, tx, f.issue.Key)
		if err != nil {
			return err
		}
		row, _ := record.StepRowOf(rows, role, "a", place)
		row.Issue, row.Role, row.StepTask, row.StepPlace = f.issue.Key, role, "a", place
		row.Verdict, row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = verdict, commit, fmt.Sprintf("%s-%d-%s", role, place, commit), 1
		row.Summary, row.CompletedAt = string(role)+" reported", stepClock
		return records.PutPhase(ctx, tx, row)
	})
	taskMoves(f.t, f.pool, f.engine, f.issue.Key, "a", trigger, "")
}

// stepRow is role's phases row of task a's step at place.
func (f *attestationFixture) stepRow(role claim.Role, place int) record.PhaseRow {
	f.t.Helper()
	var row record.PhaseRow
	seedRecord(f.t, f.pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(f.t.Context(), tx, f.issue.Key)
		row, _ = record.StepRowOf(rows, role, "a", place)
		return err
	})
	return row
}

// toLastStepPass walks task a from its first step's fail at h1 to its last step's pass at h2: the
// first step goes on (R7), the implementer passes at h2, and, where a tester follows, the tester
// passes. Each move is the engine's own.
func (l earlyEngineLine) toLastStepPass(f *attestationFixture) {
	f.t.Helper()
	f.reports(l.first, 1, "fail", "h1", l.fail)
	if a := tasksOf(f.t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(2) || a.Counts.Pass != 0 {
		f.t.Fatalf("%s: after the first step's fail task a stands at %+v with pass %d, want it gone on to step 2 with no pass counted", l.name, a.Place, a.Counts.Pass)
	}
	f.reports(claim.RoleImplementer, 2, "", "h2", TriggerImplementationReady)
	if len(l.steps) == 3 {
		f.reports(claim.RoleTester, 3, "pass", "h2", TriggerTesterPassed)
	}
}

// The engine's own transition runs again a step that attests its own task before the task's
// implementation and failed there, once the task's last step passed (R24: "It runs again once the
// last step of the task passed"), as the workflow core's rerunEarly does: on `tester implementer`
// the implementer's pass, and on `critic implementer tester` the tester's, moves a back to step 1,
// running, with no pass counted and its passed head h2; the run of step 1 is its role's entry 2,
// entered not moved back, whose start is told the words of a run again at h2
// (coreworkflow.RerunWords). Task a does not merge (z needs it), so that pass would take it to done,
// passed, where no settle of the workflow core runs the failed step again: the move back is the
// engine's own. The fault it catches is a last step's pass that takes the task past its last step
// with the failed step never run again (agents-b-red-r24-engine-rerun.patch): a stands passed at its
// last step. Where a merges, the core's settle of the fact runs the step again from the merge's gate
// whether the engine does or not, so that shape cannot see the fault.
func TestTheEnginesMoveRunsAgainAStepThatFailedBeforeItsTasksImplementation(t *testing.T) {
	t.Parallel()
	for _, l := range earlyEngineLines() {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			f := l.start(t, false)
			l.toLastStepPass(f)
			a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 0 || a.PassedHead != "h2" {
				t.Fatalf("after the last step's pass task a = %s at %+v, pass %d, passed head %q; want it running at step 1 again, no pass counted, passed head h2",
					a.State, a.Place, a.Counts.Pass, a.PassedHead)
			}
			if run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", l.first); run.Entry.Entry != 2 || run.Entry.MovedBack {
				t.Fatalf("the %s's run at step 1 after the last step's pass = entry %d, moved back %t; want entry 2, not moved back", l.first, run.Entry.Entry, run.Entry.MovedBack)
			}
			starts := taskStarts(t, f.pool, f.issue.Key, "a")
			if len(starts) == 0 || starts[len(starts)-1].Role != l.first || !strings.Contains(starts[len(starts)-1].Task, coreworkflow.RerunWords()) {
				t.Fatalf("a's starts after the last step's pass = %+v, want the %s's last, told the words of a run again", starts, l.first)
			}
		})
	}
}

// The pass of the run again takes the task past its last step as that step's pass did (R24, the
// workflow core's rerunEarly with no run again owed after it), with no pass counted, and the run of
// step 1 ends passed, returning nowhere: where a merges, it stands at its last step waiting at the
// merge's gate for attestation; where z needs a, a stands at its last step, passed or done. The
// fault it catches is a run again whose pass moves the task on to its second step as an ordinary
// pass does (agents-b-red-r24-engine-rerun-pass.patch).
func TestTheEnginesMoveOfARunAgainsPassTakesTheTaskPastItsLastStep(t *testing.T) {
	t.Parallel()
	for _, l := range earlyEngineLines() {
		for _, merges := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s merges=%t", l.name, merges), func(t *testing.T) {
				t.Parallel()
				f := l.start(t, merges)
				l.toLastStepPass(f)
				f.reports(l.first, 1, "pass", "h2", l.pass)
				a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
				passed := a.State == record.TaskPassed || a.State == record.TaskDone
				if a.Place != stepPlace(len(l.steps)) || a.Counts.Pass != 0 ||
					merges && (a.State != record.TaskRunning || a.StepWait != record.StepWaitAttestation) || !merges && !passed {
					t.Fatalf("after the run again's pass task a = %s at %+v, wait %q, pass %d; want it at its last step %d, no pass counted, "+
						"waiting at the merge's gate where it merges (%t), else passed or done", a.State, a.Place, a.StepWait, a.Counts.Pass, len(l.steps), merges)
				}
				if end := lastEndOfStep(t, f.pool, f.issue.Key, 1); resultOf(end) != "passed" || end.ReturnedTo != nil {
					t.Fatalf("the end of the run again of step 1 = %+v, want passed, returning nowhere", end)
				}
			})
		}
	}
}

// A fail of the run again counts as one return (R24: "Each failure of that step in such a run again
// counts as one return"), as the workflow core's returnWork does: the work goes back to a's last
// implementation step, step 2, running with one pass counted, and the run of step 1 ends failed,
// returning to step 2; the next pass of a's last step runs step 1 again, by the engine's own move,
// since a does not merge (z needs it; start). The faults it catches are a fail in the run again
// that goes on as the first fail did (agents-b-red-r24-engine-rerun-fail.patch: no pass counted)
// and its end read as a go-on (agents-b-red-r24-engine-returned-to.patch: returning nowhere).
func TestTheEnginesMoveOfARunAgainsFailReturnsTheWorkToTheLastImplementationStep(t *testing.T) {
	t.Parallel()
	for _, l := range earlyEngineLines() {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			f := l.start(t, false)
			l.toLastStepPass(f)
			f.reports(l.first, 1, "fail", "h2", l.fail)
			a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			if a.State != record.TaskRunning || a.Place != stepPlace(2) || a.Counts.Pass != 1 {
				t.Fatalf("after the run again's fail task a = %s at %+v, pass %d; want it running at its implementation step 2 with one pass counted",
					a.State, a.Place, a.Counts.Pass)
			}
			if end := lastEndOfStep(t, f.pool, f.issue.Key, 1); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 2 {
				t.Fatalf("the end of the run again of step 1 = %+v, want failed, returning to step 2", end)
			}
			f.reports(claim.RoleImplementer, 2, "", "h3", TriggerImplementationReady)
			if len(l.steps) == 3 {
				f.reports(claim.RoleTester, 3, "pass", "h3", TriggerTesterPassed)
			}
			if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(1) || a.Counts.Pass != 1 {
				t.Fatalf("after a's last step passed again task a stands at %+v with pass %d, want step 1 run again once more, pass 1", a.Place, a.Counts.Pass)
			}
		})
	}
}

// R24's fallback in the engine's gate (attesterCovered): a step before its task's last
// implementation step that left evidence of the task in its run again attests the task at each
// later passed head only where no attesting step of the task stands after that implementation step
// (record.StoredPlan.EarlyAttestersOnly), as the workflow core's earlyAttests says. Task a passed at
// h2 with its first step's pass of a at the old head h1: in `tester implementer` that evidence leaves
// a uncovered, and in `critic implementer tester` it counts for nothing, so the tester's pass at h2
// covers a. The faults it catches are an early step's evidence counted where a later step attests
// (agents-b-red-r24-early-attests-engine.patch: the second case uncovered) and an early step's
// evidence never counted (agents-b-red-r24-no-fallback.patch: the first case covered).
func TestAnEarlyStepsEvidenceHoldsTheGateOnlyWhereNoLaterStepAttests(t *testing.T) {
	t.Parallel()
	stale := record.Attestation{Task: "a", Attester: "a", Position: 1, SourceHead: "h1", ReadHead: "h1", Verdict: "pass"}
	for _, tc := range []struct {
		name     string
		steps    []record.PlanStep
		evidence []record.Attestation
		covered  bool
	}{
		{name: "tester implementer", steps: []record.PlanStep{{Position: 1, Role: "tester", Type: plan.TypeTesting},
			{Position: 2, Role: "implementer", Type: plan.TypeImplementation}}, evidence: []record.Attestation{stale}},
		{name: "critic implementer tester", steps: []record.PlanStep{{Position: 1, Role: "critic", Type: plan.TypeReview},
			{Position: 2, Role: "implementer", Type: plan.TypeImplementation}, {Position: 3, Role: "tester", Type: plan.TypeTesting}},
			evidence: []record.Attestation{stale, {Task: "a", Attester: "a", Position: 3, SourceHead: "h2", ReadHead: "h2", Verdict: "pass"}},
			covered:  true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{{Task: "a", State: record.TaskPassed, PassedHead: "h2"}},
				Steps: map[string][]record.PlanStep{"a": tc.steps}}
			if got := attesterCovered(stored, "a", tc.evidence); got != tc.covered {
				t.Fatalf("task a passed at h2, step 1's evidence at h1: covered %t, want %t: an early step's evidence counts only where no step after the implementer attests",
					got, tc.covered)
			}
		})
	}
}

// The engine's copy of R24's decision reads the steps' rows alone, as the workflow core's
// rerunOwed does: on `tester implementer` in a run of task attestations, the tester at step 1 owes a
// run again where its row holds a failed completion or no completion, and not where it holds a
// passed completion. The fault it catches is a copy that runs again only a failed step
// (agents-b-red-r24-engine-no-pass-arm.patch: the step with no completion owes nothing).
func TestTheEnginesRunAgainIsOwedOnTheStepsStatesAlone(t *testing.T) {
	t.Parallel()
	w := Walk{Stored: true, Task: "a", TaskAttestations: true, Steps: []record.PlanStep{{Position: 1, Role: "tester", Type: plan.TypeTesting},
		{Position: 2, Role: "implementer", Type: plan.TypeImplementation}}}
	completed := record.PhaseRow{Role: claim.RoleTester, StepTask: "a", StepPlace: 1, CompletedAt: stepClock}
	failed, passed := completed, completed
	failed.Verdict, passed.Verdict = "fail", "pass"
	for _, c := range []struct {
		name string
		rows []record.PhaseRow
		want int
	}{
		{"a failed completion", []record.PhaseRow{failed}, 1},
		{"no completion", []record.PhaseRow{{Role: claim.RoleTester, StepTask: "a", StepPlace: 1}}, 1},
		{"no row", nil, 1},
		{"a passed completion", []record.PhaseRow{passed}, 0},
	} {
		if got := rerunOwed(w, w.lastImplementation(), c.rows); got != c.want {
			t.Errorf("%s: the engine's rerunOwed = %d, want %d: a run again is owed on the steps' states alone", c.name, got, c.want)
		}
	}
}

// An issue in Dispatch backlog stays in the workflow, and its settle moves no task (R36): task a
// passed and waits for c, a tester of a, to attest it. A person moves the issue to backlog; c's
// pass of a, which the route records, finishes nothing, and a stays passed. The person's todo, once
// the backlog stop has ended the issue's processes, returns the issue (ReturnFromBacklog), and
// that todo's settle finishes a: it is done. The fault it catches is the attestation settle without
// its backlog guard (the workflow core's settlePass, agents-b-red-tip-backlog-settle-pass.patch),
// which finishes a while the issue is in backlog.
func TestADispatchBacklogHoldsTheAttestationSettleUntilATodo(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	apply := applyFacts(t, f.pool, f.engine)
	mustTake(t, "the person's backlog", apply("backlog", intake.DispatchIssue{Key: f.issue.Key, Seq: 2, Type: "issue.updated", Status: "backlog",
		Title: "root", Rank: "U"}))

	mustTake(t, "c's pass of a while the issue is in backlog", f.complete("c", claim.RoleTester, "test-c", "pass", "tested-a"))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskPassed {
		t.Fatalf("task a after c's pass while %s is in backlog = %s at %+v, want passed: the settle of an issue in backlog moves no task",
			f.issue.Key, a.State, a.Place)
	}

	// The daemon's backlog stop has ended the issue's processes (internal/daemon's stopForBacklog),
	// and the person moves the issue back to todo.
	if _, err := f.pool.Exec(t.Context(), `update issues set backlog_stopped = true where key = $1`, f.issue.Key); err != nil {
		t.Fatalf("record the end of the backlog stop: %v", err)
	}
	mustTake(t, "the person's todo", apply("todo", intake.DispatchIssue{Key: f.issue.Key, Seq: 3, Type: "issue.updated", Status: "todo",
		Title: "root", Rank: "U"}))
	if returning := issueOf(t, f.pool, f.engine, f.issue.Key); returning.ReturnsFromBacklog() {
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.ReturnFromBacklog(ctx, tx, returning)
		})
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskDone {
		t.Fatalf("task a after the person's todo on %s = %s at %+v, want done: the todo's settle finishes the attestation held in backlog",
			f.issue.Key, a.State, a.Place)
	}
}

func TestReviewRejectionAndCompletionKeepTheReportInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"rejection", "completion"} {
		t.Run(first+" first", func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true,
				Body: "Full rejection body.\nKeep the second paragraph."}
			apply := applyFactsRaw(t, f.pool, f.engine)
			if first == "completion" {
				mustTake(t, "the report before the event", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", "a"))
			}
			mustTake(t, "the rejection event", apply("rejection", rejection))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("the rejection did not return A once and preserve C's wait: %+v", tasks)
			}
			start := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")[0]
			if !strings.Contains(start.Task, rejection.Body) || !strings.Contains(start.Task, "head-c") {
				t.Fatalf("the return dropped the rejection body or its head: %s", start.Task)
			}
			if first == "rejection" {
				wrong := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
				wrong.Commit, wrong.HandoffRecord = "another-head", "wrong-report"
				if result := completeRaw(t, f.pool, f.engine, "wrong-late-report", wrong); result.Refusal == nil || taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Completed() {
					t.Fatal("a report of another head changed the rejected review")
				}
				mustTake(t, "the first valid late report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
				messages := attestationMessages(t, f.pool, f.issue.Key)
				if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "impl-a") ||
					!strings.Contains(messages[0].Body, rejection.Body) || !strings.Contains(messages[0].Body, "review version 1") {
					t.Fatalf("the implementation lost the late handoff record or rejection: %+v", messages)
				}
			}
			row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			if row.HandoffRecord != "review-report" || row.HandoffVersion != 1 || row.HandoffCommit != "head-c" {
				t.Fatalf("the first valid report was not preserved: %+v", row)
			}
			writtenReport := false
			for _, write := range stepWrites(t, f.pool, f.issue.Key) {
				if write.Report != nil && *write.Report == "review-report" {
					writtenReport = true
				}
			}
			if !writtenReport {
				t.Fatal("the review's ended step lost its handoff report")
			}
			var failed []string
			if first == "completion" {
				failed = []string{"a"}
			}
			if result := f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", failed...); !result.Duplicate {
				t.Fatalf("replay did not preserve the report's recorded outcome: %+v", result)
			}
			if tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].Counts.Pass != 1 {
				t.Fatal("the late report or replay returned A twice")
			}
		})
	}
}

func TestAMultiInputReviewCompletedBeforeItsRejectionRequestsAndAcceptsClarification(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	mustTake(t, "the undecided completed read", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
	pr := f.pulls["c"]
	event := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c",
		Author: "maintainer", AuthorCanWrite: true, Body: "A failed. B passed."}
	mustTake(t, "the later multi-input rejection", applyFactsRaw(t, f.pool, f.engine)("rejected", event))
	messages := attestationMessages(t, f.pool, f.issue.Key)
	if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "rev-c") || !strings.Contains(messages[0].Body, "failed_tasks") {
		t.Fatalf("the reviewer received no actionable durable clarification: %+v", messages)
	}
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskPassed || tasks["b"].State != record.TaskPassed {
		t.Fatal("an ambiguous review guessed a failed input")
	}
	refused := f.complete("c", claim.RoleReviewer, "rev-c", "", "invalid-correction", "c")
	if refused.Refusal == nil || refused.Refusal.Code != "FAILED_TASK_INVALID" {
		t.Fatalf("an invalid correction was accepted: %+v", refused)
	}
	mustTake(t, "the structured correction reusing the report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", "a"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if tasks["a"].Counts.Pass != 1 || tasks["a"].State != record.TaskRunning || tasks["b"].State != record.TaskPassed {
		t.Fatalf("the correction did not return only A once: %+v", tasks)
	}
}

// An unbound open Dispatch child of an issue whose plan holds several tasks holds no start of
// them (root R29: only affected tasks wait, and an open child stops no unrelated parent task):
// the attestation return of the failed input a, and the reread of its attester c after a's fix,
// each start at once while the child is open, and the wait holds neither start
// (record.StartHeldByChildren). Each starts exactly once, in its agent's own session, and the
// child's close starts neither again.
func TestAnUnboundOpenChildHoldsNoAttestationReturnOrReread(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"return", "reread"} {
		t.Run(boundary, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			// C's tester took the start of its step before it failed A.
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			if boundary == "return" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
			}
			mustTake(t, "the failed attestation", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
			started, role, agent := "a", claim.RoleImplementer, claim.Agent("impl-a")
			if boundary == "reread" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
				// The implementation was already active when the child opened: its agent took the
				// return's start and completes its entry.
				deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
				pr := f.pulls["a"]
				pr.HeadSHA = "fixed-a"
				seedPR(t, f.pool, pr)
				fact := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
				fact.Commit, fact.HandoffRecord = "fixed-a", "fixed-a-report"
				fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
				mustTake(t, "the already-running fix", completeRaw(t, f.pool, f.engine, "fixed-a", fact))
				// C's join of the fixed work ends while the child is open.
				c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
				cPull := f.pulls["c"]
				cPull.HeadSHA = "rejoined-c"
				seedPR(t, f.pool, cPull)
				joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
					Attempt: c.JoinAttempt, Head: "rejoined-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
				mustTake(t, "the join while the child is open", applyFactsRaw(t, f.pool, f.engine)("open-child-join", joined))
				started, role, agent = "c", claim.RoleTester, "test-c"
			}
			startedOnce := func(when string) {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
				starts := startsOfTask(t, f.pool, f.issue.Key, role, started)
				if tasks[started].Counts.Pass != 1 || len(starts) != 1 || starts[0].FreshSession ||
					startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, agent) {
					t.Fatalf("%s, the %s of %s stands %+v with the starts %+v, want one start in its agent's own session",
						when, boundary, started, tasks[started], starts)
				}
			}
			onTask(t, f.pool, f.engine, f.issue.Key, started, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if record.StartHeldByChildren(s.issue, s.plan, started, s.walk.placePhase()) {
					t.Fatalf("the %s of %s is held by the unbound open child: issue %+v", boundary, started, s.issue.ChildrenWait)
				}
				return nil
			})
			startedOnce("while the child is open")
			mirrorChild(t, f.pool, cwChild, f.issue.Key, "done", 2)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := f.engine.store.Issue(ctx, tx, f.issue.Key)
				if err != nil {
					return err
				}
				return f.engine.ReturnFromChildren(ctx, tx, *issue)
			})
			startedOnce("after the child's close")
			if waiting := issueOf(t, f.pool, f.engine, f.issue.Key); waiting.ChildrenWait != nil {
				t.Fatalf("%s after the child's close holds the wait %+v, want none", f.issue.Key, waiting.ChildrenWait)
			}
		})
	}
}

func TestANonImplementingChainWaitsForItsResolvedImplementationInputs(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "e", record.StepWaitAttestation, &since)
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]
	if e.StepWait != record.StepWaitAttestation || e.JoinAttempt != 0 ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "e")) != 1 {
		t.Fatalf("E joined through passed C while the resolved A was still being fixed: %+v", e)
	}
}

func TestPassedWorkKeepsTheRunningTasksTextOnlyPlanRule(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	apply := applyFactsRaw(t, f.pool, f.engine)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := len(superviseRowsOf(t, f.pool, f.issue.Key, "start"))
	mustTake(t, "a text-only version of passed work", apply("text-version", laterVersion(t, f.issue.Key, 1, 2,
		keyed(t, "a", "Describe the existing implementation more clearly.", []string{"implementer:a"}),
		keyed(t, "b", "Do b.", []string{"implementer:b"}),
		keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b"))))
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if after.State != record.TaskPassed || after.Place != before.Place || after.PassedHead != before.PassedHead ||
		after.JoinedHead != before.JoinedHead || after.Counts.Pass != before.Counts.Pass ||
		len(superviseRowsOf(t, f.pool, f.issue.Key, "start")) != starts {
		t.Fatal("the text-only version changed passed work's lifecycle or evidence")
	}
	for _, mutation := range []struct {
		name  string
		tasks []plan.Task
	}{
		{"steps", []plan.Task{keyed(t, "a", after.BlockText, []string{"implementer:a", "reviewer:r"}), keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b")}},
		{"deletion", []plan.Task{keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "b")}},
	} {
		result := apply("changed-"+mutation.name, laterVersion(t, f.issue.Key, 1, 3, mutation.tasks...))
		if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" ||
			!slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool { return reason.Task == "a" }) {
			t.Fatalf("a version changing passed work's %s was accepted: %+v", mutation.name, result)
		}
		if tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State != record.TaskPassed {
			t.Fatal("the refused version changed passed work")
		}
	}
}

func TestStartedDependentsReceiveEachHeadOnceAcrossReplayAndRestart(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "f", steps: []string{"implementer"}, agents: []claim.Agent{"impl-f"}, needs: []string{"d"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"test-z"}, needs: []string{"c", "f"}, state: record.TaskWaiting})
	mustTake(t, "the failed input", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 2 {
		t.Fatal("the direct and transitive started dependents did not each receive the failed head")
	}
	pr := f.pulls["a"]
	pr.HeadSHA = "fixed-a"
	seedPR(t, f.pool, pr)
	fix := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "a-fixed"
	mustTake(t, "the input's fix", completeRaw(t, f.pool, f.engine, "a-fixed", fix))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	pr = f.pulls["c"]
	pr.HeadSHA = "corrected-c"
	seedPR(t, f.pool, pr)
	joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
		Attempt: c.JoinAttempt, Head: "corrected-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
	mustTake(t, "the corrected joined read", applyFactsRaw(t, f.pool, f.engine)("corrected-join", joined))
	passed := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "pass")
	passed.Commit, passed.HandoffRecord = "corrected-c", "c-passed"
	mustTake(t, "the first attestation of the corrected input", completeRaw(t, f.pool, f.engine, "c-passed", passed))
	messages := attestationMessages(t, f.pool, f.issue.Key)
	for _, agent := range []claim.Agent{"impl-d", "impl-f"} {
		claim := agentClaim(t, f.issue.Key, agent)
		failed, passed := 0, 0
		for _, message := range messages {
			if message.Claim != claim {
				continue
			}
			if strings.Contains(message.Body, "failed attestation at head head-c") {
				failed++
			}
			if strings.Contains(message.Body, "passed attestation at head corrected-c") {
				passed++
			}
		}
		if failed != 1 || passed != 1 {
			t.Fatalf("%s did not receive each exact input-head notification once: %+v", agent, messages)
		}
	}
	for _, id := range []string{"d", "f"} {
		task := tasksOf(t, f.pool, f.engine, f.issue.Key)[id]
		if task.State != record.TaskPassed || task.Counts.Pass != 0 || task.JoinedHead != "head-"+id {
			t.Fatalf("notification restarted passed dependent %s: %+v", id, task)
		}
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'cap_prompt'`, f.issue.Key)
		return err
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 0 {
		t.Fatal("restart recreated notifications whose durable delivery rows already finished")
	}
}

func TestAnAttestationWaitKeepsTheHeadOfItsLastOwnStepPass(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.HeadSHA = "a-newer-unpassed-tip"
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		// Acceptance reports no commit. Rechecking its existing gate must not read a new
		// branch tip as a new acceptance or implementation pass.
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.JoinedHead != "head-d" || d.PassedHead != "head-d" || d.State == record.TaskDone ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "d")) != 0 {
		t.Fatalf("a gate recheck manufactured an own-step pass at the branch tip: %+v", d)
	}
}

func TestTheArchitectCanReturnAnAcceptanceWaitingForAttestation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sibling   bool
		merged    bool
		otherTree bool
		want      string
	}{
		{name: "only the waiting task"},
		{name: "an open sibling run", sibling: true},
		{name: "already merged", merged: true, want: "BACKWARD_REFUSED"},
		{name: "architect outside the tree", otherTree: true, want: "ISSUE_OUTSIDE_TREE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := planTask{id: "d", steps: []string{"implementer", "tester", "reviewer", "acceptance:owner"},
				agents: []claim.Agent{"impl-d", "test-d", "review-d", "owner"}, state: record.TaskRunning, place: stepPlace(4)}
			tasks := []planTask{target}
			if tc.sibling {
				tasks[0].needs = []string{"a"}
				tasks = append(tasks, planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"},
					state: record.TaskRunning, place: stepPlace(1)})
			}
			f := newAttestationFixture(t, tasks...)
			key, generation := f.issue.Key, f.issue.Generation
			accepting := record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 4}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), f.engine.store
				run, found, err := records.LatestRun(ctx, tx, key, accepting)
				if err != nil {
					return err
				}
				if !found || run.Mark != record.RunOpen {
					t.Fatalf("fixture has no open acceptance to close: %+v", run)
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, "head-d"); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, generation, "d", "head-d"); err != nil {
					return err
				}
				since := stepClock
				return records.SetStepWait(ctx, tx, key, generation, "d", record.StepWaitAttestation, &since)
			})
			const movedHead = "a-newer-unpassed-tip"
			pr := f.pulls["d"]
			pr.HeadSHA = movedHead
			if tc.merged {
				pr.State = record.PullRequestMerged
			}
			seedPR(t, f.pool, pr)
			before := tasksOf(t, f.pool, f.engine, key)
			openStep := func(task string) record.StepEntry {
				var entry record.StepEntry
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					var err error
					entry, err = f.engine.store.OpenStep(t.Context(), tx, key, generation, task)
					return err
				})
				return entry
			}
			entry, sibling := openStep("d"), openStep("a")
			if entry != (record.StepEntry{}) || tc.sibling && sibling.Place.Task != "a" {
				t.Fatalf("fixture open runs = target %+v, sibling %+v; want only the sibling run when present", entry, sibling)
			}
			var siblingStarts []record.SuperviseRequest
			if tc.sibling {
				siblingStarts = startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")
			}
			tree := f.issue.Tree
			if tc.otherTree {
				tree = otherRoot(t, f.pool).Key
			}
			move := intake.BackwardMove{Issue: key, Task: "d", Requester: claim.RoleArchitect, To: phase.Testing,
				Reason: "Test the new pull request head.", By: claim.Token(treeRoleToken(t, tree, claim.RoleArchitect)),
				Generation: generation, Entry: entry}
			result := applyFactsRaw(t, f.pool, f.engine)("return-to-testing", move)
			starts := startsOfTask(t, f.pool, key, claim.RoleTester, "d")
			after := tasksOf(t, f.pool, f.engine, key)
			if tc.want != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.want ||
					tc.merged && !strings.Contains(result.Refusal.Message, "its pull request has merged") {
					t.Fatalf("backward move = %+v, want %s for %s", result.Refusal, tc.want, tc.name)
				}
				if len(starts) != 0 || after["d"].Place != stepPlace(4) || after["d"].StepWait != record.StepWaitAttestation {
					t.Fatalf("refused move changed the waiting task: %+v, starts: %+v", after["d"], starts)
				}
				return
			}
			if result.Refusal != nil {
				t.Fatalf("backward move = %s: %s, want testing", result.Refusal.Code, result.Refusal.Message)
			}
			if d := after["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitNone || d.State != record.TaskRunning ||
				d.BranchOf(key) != before["d"].BranchOf(key) || d.PlanVersion != before["d"].PlanVersion {
				t.Fatalf("return left the task at %+v; want testing with no wait, same branch and plan", d)
			}
			run := taskRoleRun(t, f.pool, f.engine, key, "d", claim.RoleTester)
			if len(starts) != 1 || run.Mark != record.RunOpen || run.StartCommit != movedHead ||
				run.PullRequest == nil || !run.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("tester starts = %d, run = %+v; want one open run on pull request %d at %s",
					len(starts), run, pr.Number, movedHead)
			}
			if len(startsOfTask(t, f.pool, key, claim.RoleMerger, "d")) != 0 {
				t.Fatal("the old evidence started a merger")
			}
			if tc.sibling && (openStep("a") != sibling || !reflect.DeepEqual(after["a"], before["a"]) ||
				!reflect.DeepEqual(startsOfTask(t, f.pool, key, claim.RoleImplementer, "a"), siblingStarts)) {
				t.Fatal("return changed the sibling's task, open run, or queued starts")
			}
		})
	}
}

// C's pass carries its join's input, A at head-a, to C's passed head head-c, and C's pull request
// merged at head-c. Neither proves that head-c contains A: C stays passed with a read of head-c
// queued, and the read's answer alone is C's coverage at head-c.
func TestAPassedHeadCountsOnlyTheInputsItsOwnReadFound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		contains bool
	}{
		{name: "the head lacks the input"},
		{name: "the head contains the input", contains: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// E keeps the issue in the workflow once C is done.
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			pr := f.pulls["c"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskPassed {
				t.Fatalf("C was finalized at its merged head on coverage no read of that head found: %+v", c)
			}
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's merged head was queued")
			}
			found := map[string]string{"head:c": "head-c"}
			if tc.contains {
				found["a"] = "head-a"
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, found)
			want := record.TaskPassed
			if tc.contains {
				want = record.TaskDone
			}
			kept := maps.Clone(found)
			kept[record.ReadInputsKey("c")] = record.ReadInputsDigest(map[string]string{"a": "head-a"})
			kept[record.ReadComparedKey("c")] = record.ReadComparedValue(map[string]string{"a": "head-a"})
			if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != want || !maps.Equal(c.JoinedInputs, kept) {
				t.Fatalf("C after its read = %+v, want state %s and the read's coverage %v", c, want, kept)
			}
		})
	}
}

// C's implementer passes C's last step at head-c, C's join head, where C's pull request stands
// open. The pass records head-c and reads nothing there: C stays passed with a read of head-c
// queued, and only that read's answer finishes C.
//
// The fault it catches is a pass that marks its own head as read (its control: the pass writes
// head:c = head-c beside the inputs it carries, and C is done at its pass with no read queued).
func TestAPassFinishesNoTaskBeforeTheReadOfItsHead(t *testing.T) {
	t.Parallel()
	// E keeps the issue in the workflow once C is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "c-implemented"))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.PassedHead != "head-c" || c.JoinedHead != "head-c" {
		t.Fatalf("C after its implementer's pass = %+v, want it passed at head-c and not done", c)
	}
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("C's pass queued no ancestry read of its head")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskDone {
		t.Fatalf("C after its read found its input at head-c = %+v, want done", c)
	}
}

// C implements, passed at head-c, and the read of head-c found that head lacks A. The head cannot
// change, so C goes back to its last implementation step through the ordinary start, one pass
// counted, and the start names the input head-c lacks. C's own pull request did not merge. The move
// is counted from the step C passed, testing, and a return into the step C stands at, its one
// implementation step, counts the pass under no move pair, since no hook can name such a move.
//
// The faults it catches are a read that lacks an input leaving C passed, not done and not returned
// with nothing that can change the answer, and a return counted from C's done standing, under a
// pair no hook's move can name and the outbox refuses.
func TestAPassedTaskWhoseReadLacksAnInputReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		agent []claim.Agent
		place record.TaskPlace
		moves map[string]int
	}{
		{name: "from its tester", steps: []string{"implementer", "tester"}, agent: []claim.Agent{"impl-c", "test-c"}, place: stepPlace(2),
			moves: map[string]int{phase.Pair(phase.Testing, phase.Implementing): 1}},
		{name: "from its one implementation step", steps: []string{"implementer"}, agent: []claim.Agent{"impl-c"}, place: stepPlace(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: tc.steps, agents: tc.agent, needs: []string{"a"}, state: record.TaskPassed, place: tc.place},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's passed head was queued")
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 || !maps.Equal(c.Counts.BackwardMoves, tc.moves) {
				t.Fatalf("C after its read lacked A = %+v, want it running at its implementation step, one pass counted under the moves %v",
					c, tc.moves)
			}
			if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
				!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-c") {
				t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and the input it lacks", starts)
			}
		})
	}
}

// D merges and waits at the merge's gate at head-d, its passed head, and the read of head-d found
// that head lacks A. The gate cannot open on that read, so D leaves the gate for its last
// implementation step through the ordinary start, one pass counted, and the start names the input
// head-d lacks.
//
// The fault it catches is a task that merges waiting at the gate on a read no later read of the
// same head can change.
func TestATaskThatMergesWhoseReadLacksAnInputLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	read, queued := f.queuedRead("d")
	if !queued {
		t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D after its read lacked A = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-d") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and the input it lacks", starts)
	}
}

// M merges and reaches the merge's gate at head-m while X, a task M needs through Y, runs again
// after Y was done. M's own needs are done, so the read of head-m is asked at once: a read that
// lacks an input sends M back while X still runs, rather than after X is done.
//
// The fault it catches is a gate that asks the read of M's head only once every other task is done.
func TestTheTaskThatMergesHasItsHeadReadAtTheGateWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "y", steps: []string{"implementer"}, agents: []claim.Agent{"impl-y"}, needs: []string{"x"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"y"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["m"]
	onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if _, queued := f.queuedRead("m"); !queued {
		t.Fatal("no ancestry read of M's head was queued at the merge's gate while X runs")
	}
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.State != record.TaskRunning || m.StepWait != record.StepWaitAttestation {
		t.Fatalf("M at the gate while X runs = %+v, want it waiting for attestation", m)
	}
}

// C's own pull request merged at head-c, its passed head, and the read of head-c found that head
// lacks A. C's work is merged, so no return can bring A in: C stands as merged. It is not
// returned and not done, its head is not read again, and it holds no task that needs it: E, which
// needs C, has its own head read and is done on that read.
//
// The faults it catches are a return of merged work, a read of C's head asked again after the one
// that stands, and a C that holds E because C is not done.
func TestATaskWhoseOwnPullRequestMergedStandsAndHoldsNoDependent(t *testing.T) {
	t.Parallel()
	// Z keeps the issue in the workflow once E is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"e"}, state: record.TaskWaiting})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's merged head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.Place != stepPlace(1) || c.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "c")) != 0 {
		t.Fatalf("C, merged at a head that lacks A, = %+v, want it standing passed and not returned", c)
	}
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	settle()
	if again, queued := f.queuedRead("c"); queued {
		t.Fatalf("C's head was asked a second read after the one that stands: %+v", again)
	}
	readE, queued := f.queuedRead("e")
	if !queued {
		t.Fatal("no ancestry read of E's head was queued: C, which stands as merged, holds E")
	}
	f.answerRead(readE, "head-e", map[string]string{"c": "head-c"}, map[string]string{"c": "head-c", "head:e": "head-e"})
	if e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]; e.State != record.TaskDone {
		t.Fatalf("E after its read found C at head-e = %+v, want done though C is not", e)
	}
}

// D merges and waits at the merge's gate at head-d, and D's own pull request merged at head-d. Its
// work is merged, so no read of head-d can send it back: D stands as merged at its gate, and the
// gate opens on the other tasks alone, so D goes on to its merge whatever a read of head-d finds,
// and the merge that took its work moves the issue to verifying.
//
// The fault it catches is a task that merges, merged at its gate, waiting there for ever on a read
// that lacks an input: not returned, since its work is merged, and its gate shut.
func TestATaskThatMergesWhoseOwnPullRequestMergedStandsAtTheGateAndGoesOn(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place == stepPlace(2) && d.StepWait == record.StepWaitAttestation {
		if read, queued := f.queuedRead("d"); queued {
			f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
		}
	}
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.Place == stepPlace(2) || d.Place == stepPlace(1) || d.Counts.Pass != 0 {
		t.Fatalf("D, whose own pull request merged at head-d, = %+v, want it past the merge's gate, not returned", d)
	}
	issueStandsIn(t, f.pool, f.issue.Key, phase.Verifying)
}

// D merges and waits at the merge's gate, and D's own pull request merged, so D stands as merged at
// its gate. X, a task D needs, runs again after it passed: D's gate stays shut until X is done, so
// the merge does not move the issue on while work of its plan runs.
//
// The fault it catches is a gate that opens for a merged D before it checks the other tasks.
func TestTheGateOfATaskThatMergesMergedStaysShutWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a", "x"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitAttestation {
		t.Fatalf("D, merged, while X runs = %+v, want it waiting at the merge's gate", d)
	}
	if at := issueAt(t, f.pool, f.issue.Key); at == phase.Verifying {
		t.Fatalf("%s stands in verifying while X runs", f.issue.Key)
	}
}

// C implements, and its own pull request merged into the issue's base. C's own tester fails C: the
// failure names only merged work, which no return can take back, so it is refused as the failure
// of main (FAILED_INPUTS_ON_MAIN), unspent, and C is not returned.
//
// The fault it catches is the refusal reaching only a task with no implementation step, so the
// own tester of merged work sends that work back.
func TestAnOwnTestersFailureOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "c", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-c", "test-c"}, state: record.TaskRunning, place: stepPlace(2)})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", "head-c")
	})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	result := f.complete("c", claim.RoleTester, "test-c", "fail", "c-failed")
	if result.Refusal == nil || result.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !result.Unspent {
		t.Fatalf("C's own tester's failure of merged C = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", result, result.Refusal)
	}
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.Place != stepPlace(2) || c.Counts.Pass != 0 {
		t.Fatalf("C after its own tester's refused failure = %+v, want it at its tester step, not returned", c)
	}
}

// C's pull request merged, but into another issue's branch (record.PullRequest.MergedIntoIssueBase),
// so C's work is not merged as its own (record.IssueMerged): C does not stand as merged, and a read
// of its head that lacks A sends it back to its implementation step.
//
// The fault it catches is a merge into another issue's branch read as C's own merge, under which C
// stands and holds nothing while its work is not on main.
func TestATaskMergedIntoAnotherIssuesBranchDoesNotStandAsMerged(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	pr := f.pulls["c"]
	pr.State, pr.MergedIntoIssueBase = record.PullRequestMerged, true
	seedPR(t, f.pool, pr)
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 {
		t.Fatalf("C, merged into another issue's branch at a head that lacks A, = %+v, want it returned to its implementation step", c)
	}
}

// C tests A and B. A's own pull request merged, so A's work is merged and no return can take it
// back. A failure that names A alone is refused as the failure of main (FAILED_INPUTS_ON_MAIN),
// unspent, and nothing changes; a failure that names A and B returns B alone, and D, which builds
// on A, is told nothing of A's failure, since A stands and will not change. Task z, needing C and D
// and not started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks).
//
// The faults it catches are a failure that sends back merged work, after that work released the
// tasks that need it, and a notice to A's dependents that A failed and has a head to decide on.
func TestAFailureOfMergedWorkSendsNothingBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed []string
	}{
		{name: "it names only merged work", failed: []string{"a"}},
		{name: "it names merged work and other work", failed: []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
			pr := f.pulls["a"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			result := f.complete("c", claim.RoleTester, "test-c", "fail", "failed-"+strings.Join(tc.failed, "-"), tc.failed...)
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A, whose own pull request merged, after a failure naming it = %+v, want it passed and not returned", a)
			}
			if len(tc.failed) == 1 {
				if result.Refusal == nil || result.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !result.Unspent {
					t.Fatalf("a failure naming only merged work = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", result, result.Refusal)
				}
				return
			}
			mustTake(t, "a failure naming merged work and other work", result)
			if b := tasks["b"]; b.State != record.TaskRunning || b.Counts.Pass != 1 {
				t.Fatalf("B after a failure naming it beside merged A = %+v, want it returned once", b)
			}
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "impl-d") {
					t.Fatalf("D, which builds on merged A, was told of A's failure: %+v", message)
				}
			}
		})
	}
}

// C reviews A alone, and A's own pull request merged. A maintainer requests changes on C's review.
// The failure names only merged work, which no return can take back, so it is main's: A is not
// returned, C does not wait for an attestation, C's reviewer is told once that the failure is
// main's, and its report of that failure is refused FAILED_INPUTS_ON_MAIN. A's implementer is told
// nothing, and the reviewer is not started again.
//
// The faults it catches are a rejection of merged work that leaves C waiting for an attestation no
// return will bring, a late report that tells A's implementer of a failure it was never returned
// for, and a rejoin that starts the reviewer again with no word that the failure is main's.
func TestARejectedReviewOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	merged := f.pulls["a"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	reviewers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"))
	pr := f.pulls["c"]
	rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
		CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	mustTake(t, "the rejection of merged work", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("A, whose own pull request merged, after the rejection = %+v, want it passed and not returned", a)
	}
	if c := tasks["c"]; c.StepWait == record.StepWaitAttestation {
		t.Fatalf("C after the rejection of merged work = %+v, want no wait for an attestation no return will bring", c)
	}
	told := func(when string) {
		t.Helper()
		messages := attestationMessages(t, f.pool, f.issue.Key)
		if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "rev-c") || !strings.Contains(messages[0].Body, "failure is main's") {
			t.Fatalf("the messages %s = %+v, want one to C's reviewer that the failure is main's", when, messages)
		}
	}
	told("after the rejection")
	report := f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report")
	if report.Refusal == nil || report.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !report.Unspent {
		t.Fatalf("the reviewer's report of the failure of merged A = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", report, report.Refusal)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	told("after the report and a settle")
	if again := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")); again != reviewers {
		t.Fatalf("C's reviewer starts went from %d to %d: the reviewer was started again on the failure of main", reviewers, again)
	}
}

// C passed, and the read of head-c found head-c holds A at head-a. E, which attests C, has not
// passed, so C waits. Then the input C needs is A at head-a2: the read that stands compared head-a,
// not head-a2, so it answers nothing of head-a2. C is read again, not sent back on an answer the
// read never gave.
//
// The fault it catches is a read taken to answer for inputs it never compared, under which C goes
// back to its implementer though head-c may hold head-a2.
func TestATaskIsReadAgainWhenTheInputsItNeedsChangeAfterItsRead(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a2")
	})
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskBranch)); err != nil {
		t.Fatal(err)
	}
	settle()
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskPassed || c.Counts.Pass != 0 {
		t.Fatalf("C after the input it needs moved to head-a2 = %+v, want it passed and not returned", c)
	}
	if _, queued := f.queuedRead("c"); !queued {
		t.Fatal("C's head was not read again for the input it now needs, A at head-a2")
	}
}

// C passed, but the record holds no run of its place (a plan carried into a generation that ran
// none of it). No read of its head can be fenced on a run's entry, so no read can ever finish it:
// C goes back to its implementation step through the ordinary start, as a task whose read lacks an
// input does, and the implementer's next run gives it a head and a read. The settle, and so the
// fact that ran it, goes on.
//
// The faults it catches are the missing run failing the settle, which refuses every fact of the
// issue, and C waiting passed for a read nothing can ask.
func TestAPassedTaskWithNoStoredRunReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if _, queued := f.queuedRead("c"); queued {
		t.Fatal("a read of C's head was queued with no run to fence it")
	}
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 {
		t.Fatalf("C with no stored run = %+v, want it running at its implementation step, one pass counted", c)
	}
	if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		!strings.Contains(starts[0].Task, "head-c") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and its missing run", starts)
	}
}

// D merges and waits at the merge's gate at head-d, its own pull request open, but the record holds
// no run of its place, so no read of head-d can be fenced on a run's entry and the gate can never
// open. D leaves the gate for its last implementation step through the ordinary start, as a gate
// task whose read lacks an input does, one pass counted, and the start names head-d.
//
// The fault it catches is a task that merges waiting at its gate for a read nothing can ask.
func TestATaskThatMergesWithNoStoredRunLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'd'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D at its gate with no stored run = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "head-d") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and its missing run", starts)
	}
}

// C tests A and merges: it implements nothing, and it waits at the merge's gate, its own pull
// request open, but the record holds no run of its place, so no read of its head can be fenced on a
// run's entry and the gate can never open. C has no implementation step to return to: it is joined
// again, so its own step runs again and gives it a run and a read.
//
// The fault it catches is a task that merges and implements nothing waiting at its gate for a read
// nothing can ask.
func TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "c", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.StepWait == record.StepWaitAttestation || c.Place != stepPlace(1) ||
		c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, a task that merges and implements nothing, at its gate with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

// C tests A and passed, but the record holds no run of its place, so no read of its head can be
// fenced on a run's entry and C can never be done. C implements nothing, so it has no
// implementation step to return to: it is joined again, so its own step runs again and gives it a
// run and a read.
//
// The fault it catches is an attester waiting passed for a read nothing can ask.
func TestAPassedAttesterWithNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	// E keeps the issue in the workflow once C is done.
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State == record.TaskPassed || c.State == record.TaskDone ||
		c.Place != stepPlace(1) || c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, an attester with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

// queuedRead is the ancestry read the engine queued for task id, and whether it queued one.
func (f *attestationFixture) queuedRead(id string) (record.TaskBranch, bool) {
	f.t.Helper()
	for _, row := range issueOutboxOf(f.t, f.pool, f.issue.Key, string(record.OutboxKindTaskBranch)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			f.t.Fatal(err)
		}
		if read := payload.(record.TaskBranch); read.ReadAttestations && read.Task == id {
			return read, true
		}
	}
	return record.TaskBranch{}, false
}

// answerRead delivers the answer to read: its task's head holds found of the inputs it compared,
// whose source heads are sources.
func (f *attestationFixture) answerRead(read record.TaskBranch, head string, sources, found map[string]string) {
	f.t.Helper()
	task := tasksOf(f.t, f.pool, f.engine, f.issue.Key)[read.Task]
	fact := intake.TaskJoined{Issue: f.issue.Key, Generation: read.Generation, Task: read.Task, Branch: task.BranchOf(f.issue.Key), Needs: task.Needs,
		Attempt: read.Attempt, Head: head, Inputs: found, SourceHeads: sources,
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
	mustTake(f.t, "the ancestry read of "+read.Task, applyFactsRaw(f.t, f.pool, f.engine)("read-"+read.Task, fact))
}

// A step of the type implementation before the implementer passes with no commit. The root's
// one task a, which needs none, walks `coder implementer` (a plan plan/validate.go accepts) under a
// deployment that defines the coder as a role of the type implementation, on a run that selects
// task attestation, and no pull request exists yet. The coder's pass carries no commit, as
// api/handoff.go asks one of the implementer and the merger alone: it moves task a to the
// implementer's step and starts the implementer, nothing errors, and it records no passed head,
// since the coder's step is not the task's last step of the type implementation
// (record.StepOfPlace of the retro). The implementer's pass, with its commit and its open pull
// request, records that commit as the passed head.
//
// The fault it catches is the pass of every step of the type implementation read as the task's
// implementation pass (its control: transition's attestation pass testing `step.Type ==
// plan.TypeImplementation`, under which the coder's pass errors, as task a has no commit to record
// as its passed head, and the task never leaves the coder's step).
func TestAnImplementationTypeStepBeforeTheImplementerPassesWithNoCommit(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	coder := deploymentRoles()
	coder.Roles["coder"] = plan.RoleDef{Name: "coder", Type: plan.TypeImplementation}
	engine.cfg.Deployment = coder
	// stepRoot's pull request #42 would give the coder's pass a head; this root has none yet.
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"coder": string(plan.TypeImplementation)}, "coder", "implementer")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)

	coded := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "coder", Claim: wakeTokenOf(t, root.Key, "coder"),
		Summary: "The parts are in place.", Verdict: "pass", HandoffVersion: 1}
	mustTake(t, "the coder's pass with no commit", complete(t, pool, engine, "coder-pass", coded))
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts = %+v, want one", starts)
	}
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != "" {
		t.Fatalf("the coder's pass recorded the passed head %q, want none", passed)
	}

	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: stepHead, Failing: []string{}})
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != stepHead {
		t.Fatalf("the implementer's pass recorded the passed head %q, want its commit %s", passed, stepHead)
	}
}

// C tests and reviews A together, a joined step, and A's own pull request merged. A maintainer
// requests changes on C's review: the failure names only merged work, so it is main's on the
// joined path too. A is not returned, C neither waits for an attestation nor is joined again, and
// C's reviewer is told once that the failure is main's.
//
// The faults it catches are a joined report of the rejection that skips merged A and then joins C
// again at once, and no word to the reviewer that the failure is main's.
func TestARejectedJoinedReviewOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(1)})
	merged := f.pulls["a"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	pr := f.pulls["c"]
	rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
		CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	mustTake(t, "the joined rejection of merged work", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("A, whose own pull request merged, after the joined rejection = %+v, want it passed and not returned", a)
	}
	if c := tasks["c"]; c.StepWait == record.StepWaitAttestation || c.JoinAttempt != before.JoinAttempt || c.Counts.Pass != 0 {
		t.Fatalf("C after the joined rejection of merged work = %+v, want no attestation wait and no join again", c)
	}
	told := 0
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "failure is main's") {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("C's reviewer was told %d times that the failure is main's, want once: %+v", told, attestationMessages(t, f.pool, f.issue.Key))
	}
}

// C implements, and its own reviewer reviews it. A maintainer requests changes on C's pull request.
// While C's pull request is open, C goes back to its implementer. Once C's own pull request merged
// into the issue's base, the failure names only merged work, so it is main's: C is not sent back,
// and C's reviewer is told once that the failure is main's.
//
// The fault it catches is the review path asking whether a failure is main's only for a task that
// implements nothing, so an implementing task's own review sends merged work back.
func TestAnOwnReviewRejectionOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "its pull request open"
		if merged {
			name = "its pull request merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			// C's implementer passed at the pull request's head, so its reviewer's report has a recorded input.
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "C fails."}
			mustTake(t, "the rejection of C's own review", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			returned := c.Place == stepPlace(1) || c.Counts.Pass > 0
			told := 0
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "failure is main's") {
					told++
				}
			}
			if !merged && (!returned || told != 0) {
				t.Fatalf("C, its pull request open, after its own review's rejection = %+v, told %d times; want it returned, told nothing", c, told)
			}
			if merged && (returned || told != 1) {
				t.Fatalf("C, its own pull request merged, after its own review's rejection = %+v, told %d times; want it not sent back, told once", c, told)
			}
			if merged {
				report := f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report")
				if report.Refusal == nil || report.Refusal.Code != "FAILED_INPUTS_ON_MAIN" || !report.Unspent {
					t.Fatalf("C's own reviewer's report of the failure of merged C = %+v (refusal %+v), want FAILED_INPUTS_ON_MAIN, unspent", report, report.Refusal)
				}
				applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
					return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
				})
				again := 0
				for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
					if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "failure is main's") {
						again++
					}
				}
				if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; again != 1 || c.Counts.Pass != 0 {
					t.Fatalf("after the refused report and a settle, C = %+v, its reviewer told %d times; want C not sent back, told once", c, again)
				}
			}
		})
	}
}
