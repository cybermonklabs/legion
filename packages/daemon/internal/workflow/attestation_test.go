package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
				HandoffVersion: 1, LastHandoff: "original-" + started.task, CompletedAt: stepClock}); err != nil {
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
	mustTake(t, "C's failed read", apply("failed-c", failed))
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
	if result := apply("failed-c", failed); !result.Duplicate {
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
	mustTake(t, "A's fix", apply("fixed-a", fix))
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
	mustTake(t, "the corrected test", apply("passed-c", passed))
	if tasksOf(t, pool, engine, root.Key)["c"].Place != stepPlace(2) || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 1 {
		t.Fatal("the passing test did not start C's sequential reviewer")
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleReviewer)
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 0 {
		t.Fatal("merge started before the reviewer attested both inputs")
	}
	reviewed := completedBy(t, root.Key, claim.RoleReviewer, "reviewer", "c", "")
	reviewed.Commit, reviewed.HandoffRecord = "joined-2", "fixed-review-report"
	mustTake(t, "C's completed review", apply("reviewed-c", reviewed))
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

func TestAttestationCompletionFencesOldHeadsEntriesAttemptsAndSources(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, 1, "a", "fixed-a"); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "a", "fixed-a", nil); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "c", "joined-2", map[string]string{"a": "fixed-a", "work:a": "fixed-a"}); err != nil {
			return err
		}
		for range 2 {
			if _, err := records.WaitForJoin(ctx, tx, f.issue.Key, 1, "c", stepClock); err != nil {
				return err
			}
		}
		return records.SetStepWait(ctx, tx, f.issue.Key, 1, "c", record.StepWaitNone, nil)
	})
	run := seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, f.issue.Key, "test-c"), record.RunEntry{Entry: 4, Task: "Read the corrected join."}, stepClock, true)
	var s TaskScope
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(_ context.Context, _ pgx.Tx, stored TaskScope) error {
		s = stored
		return nil
	})
	row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester)
	valid := intake.HandoffComplete{Task: "c", Role: claim.RoleTester, Verdict: "pass", Commit: "joined-2", Entry: 4}
	if _, refusal := completionAttestations(s, row, run, valid, true); refusal != nil {
		t.Fatalf("a constructed joined read was refused: %+v", refusal)
	}
	verified := valid
	verified.Commit = "a-new-descendant-read"
	verified.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: 4, Attempt: 2, Head: verified.Commit, Inputs: map[string]string{"a": "fixed-a"}}
	if _, refusal := completionAttestations(s, row, run, verified, true); refusal != nil {
		t.Fatalf("a fenced route-time ancestry proof was refused: %+v", refusal)
	}
	for _, mutation := range []struct {
		name   string
		change func(*intake.HandoffComplete)
	}{
		{"old read", func(f *intake.HandoffComplete) { f.Commit = "joined-1" }},
		{"old entry", func(f *intake.HandoffComplete) {
			f.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: 3, Attempt: 2, Head: f.Commit, Inputs: map[string]string{"a": "fixed-a"}}
		}},
		{"old attempt", func(f *intake.HandoffComplete) {
			f.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: 4, Attempt: 1, Head: f.Commit, Inputs: map[string]string{"a": "fixed-a"}}
		}},
		{"old source", func(f *intake.HandoffComplete) {
			f.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: 4, Attempt: 2, Head: f.Commit, Inputs: map[string]string{"a": "old-a"}}
		}},
		{"another task", func(f *intake.HandoffComplete) { f.Verdict = "fail"; f.FailedTasks = []string{"b"} }},
	} {
		fact := valid
		mutation.change(&fact)
		if _, refusal := completionAttestations(s, row, run, fact, true); refusal == nil {
			t.Fatalf("%s released attestation", mutation.name)
		}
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

// proveTaskHead delivers the read-only outbox's verified fact, at the head the task's last pass
// stands at (PassStandsAt) as the outbox reads it. Real-Git tests exercise the producer; these
// workflow tests keep its entry, attempt, source-head and current-PR fences.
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
		pr, err := engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		head := PassStandsAt(task, pr)
		fact = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: id, Branch: task.BranchOf(key),
			Needs: task.Needs, Attempt: task.JoinAttempt, Head: head, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
		fact.Inputs["head:"+id] = head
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
						LastHandoff: "original-" + task.id + "-" + step.Role, HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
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
	return applyFactsRaw(f.t, f.pool, f.engine)(key, fact)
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
	mustTake(t, "A's repaired implementation", applyFactsRaw(t, f.pool, f.engine)("a-repaired", fixed))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("A's pass automatically returned D: %+v", d)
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
				if result := apply("wrong-late-report", wrong); result.Refusal == nil || taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Completed() {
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
				mustTake(t, "the already-running fix", applyFactsRaw(t, f.pool, f.engine)("fixed-a", fact))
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
	})
	e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]
	if e.StepWait != record.StepWaitAttestation || e.JoinAttempt != 0 ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "e")) != 1 {
		t.Fatalf("E joined through passed C while the resolved A was still being fixed: %+v", e)
	}
}

func TestOwnerCanStopPassedWorkWithoutStoppingItsReusedAgent(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"a", "d"}, state: record.TaskWaiting})
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "the owner's stop of passed A", applyFactsRaw(t, f.pool, f.engine)("stop-a", ownersStop(t, f.issue, "a")))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if tasks["a"].State != record.TaskStopped || tasks["a"].Place != stepPlace(1) ||
		tasks["d"].State != record.TaskRunning || before.Ref != after.Ref || before.Entry != after.Entry {
		t.Fatalf("the stop lost A's place or changed D's active shared agent: %+v", tasks)
	}
	if len(superviseRowsOf(t, f.pool, f.issue.Key, "step_stop")) != 0 {
		t.Fatal("stopping passed work stopped the agent now serving D")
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
	mustTake(t, "the input's fix", applyFactsRaw(t, f.pool, f.engine)("a-fixed", fix))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	pr = f.pulls["c"]
	pr.HeadSHA = "corrected-c"
	seedPR(t, f.pool, pr)
	joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
		Attempt: c.JoinAttempt, Head: "corrected-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
	mustTake(t, "the corrected joined read", applyFactsRaw(t, f.pool, f.engine)("corrected-join", joined))
	passed := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "pass")
	passed.Commit, passed.HandoffRecord = "corrected-c", "c-passed"
	mustTake(t, "the first attestation of the corrected input", applyFactsRaw(t, f.pool, f.engine)("c-passed", passed))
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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

// A merging task's last pass carried across merges of the base keeps carrying across the next
// one: the pass records the head it read and stands where the forward read from that head carries
// (PassStandsAt), and the read the next merge queues starts from that same head (carryFrom), so a
// chain of merges of the base carries in one read and the finishing check reads it. Task d,
// `implementer reviewer` after task a, merges.
//
// Approved at H0 while its pull request stands at M1, a merge of main above H0 the record's read
// carries, d's pass is recorded at H0 and stands at M1. A second merge of main moves the pull
// request to M2: the read it queues is from H0 to M2, its answer carries the pass to M2, the
// ancestry reads of a and of d at M2 finish a and release d's merge. Without the read of M1, d's
// pass stands at H0.
func TestACarriedPassOfAMergingTaskCarriesAcrossTheNextMergeOfTheBase(t *testing.T) {
	t.Parallel()
	carries := func(from, to string) *dispatch.ForwardMergeAnswer {
		return &dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: from, To: to, BaseMergesOnly: true, ConflictMerges: []string{}}
	}
	for _, tc := range []struct {
		name    string
		carried bool
	}{
		{name: "approved at H0 with the merge at M1 carried, then merged again to M2", carried: true},
		{name: "control: no read of M1", carried: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-d", "review-d"}, needs: []string{"a"},
					state: record.TaskRunning, place: stepPlace(2)})
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d")
			})
			pr := f.pulls["d"]
			pr.Base, pr.HeadSHA = "main", "merged-d"
			if tc.carried {
				pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "read-d", Generation: 1, Task: "d",
					Repo: pr.Repo, Number: pr.Number, BaseBranch: "main", From: "head-d", Head: "merged-d"}, Answer: carries("head-d", "merged-d")}
			}
			seedPR(t, f.pool, pr)
			onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
				if err != nil {
					return err
				}
				row.Decision = &record.ReviewDecision{State: "approved", Head: "head-d"}
				row.Summary, row.HandoffRecord, row.HandoffVersion, row.CompletedAt = "reviewed", "review-d", 1, stepClock
				if err := f.engine.store.PutPhase(ctx, tx, row); err != nil {
					return err
				}
				if ready, err := f.engine.approveAttestation(ctx, tx, s, row); err != nil || !ready {
					t.Fatalf("the reviewer could not attest d's approved head: ready=%t, %v", ready, err)
				}
				return f.engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, &pr, "")
			})
			d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
			want := "head-d"
			if tc.carried {
				want = "merged-d"
			}
			if at := PassStandsAt(d, storedPullRequest(t, f.pool, pr.Repo, pr.Number)); at != want {
				t.Fatalf("after the approval d's pass stands at %q, want %q", at, want)
			}
			if !tc.carried {
				return
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			mustTake(t, "the second merge of main", apply("merged-d2", intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number,
				Branch: pr.Branch, Base: "main", Before: "merged-d", HeadSHA: "merged-d2", Sender: "legion-implementer[bot]"}))
			read := storedPullRequest(t, f.pool, pr.Repo, pr.Number).ForwardRead
			if read == nil || read.From != "head-d" || read.Head != "merged-d2" || read.Answer != nil {
				t.Fatalf("after the second merge the forward read is %+v, want one pending from head-d to merged-d2", read)
			}
			mustTake(t, "the read's answer", apply("answer-d2", intake.ForwardMergeComputed{Issue: f.issue.Key, Read: read.ForwardMergeRead,
				Answer: *carries("head-d", "merged-d2")}))
			// The round of the carried approval ends on GitHub's answer for merged-d2, its own checks concluded.
			zero := 0
			mustTake(t, "the checks of merged-d2", apply("settled-d2", intake.PullRequestChecks{Repo: pr.Repo, Number: pr.Number, HeadSHA: "merged-d2",
				Generation: 2, Snapshot: "settled-d2", CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 2}}, Failing: []string{}, Cancelled: []string{}}))
			mustTake(t, "GitHub's answer for merged-d2", apply("clean-d2", intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, Base: "main",
				HeadSHA: "merged-d2", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded, ReviewsRequested: &zero}))
			proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
			proveTaskHead(t, f.pool, f.engine, f.issue.Key, "d")
			if got := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "d")); got != 1 {
				t.Fatalf("after the ancestry reads at merged-d2 d's merger was started %d times, want once: tasks %+v", got, tasksOf(t, f.pool, f.engine, f.issue.Key))
			}
		})
	}
}

// The read a merge of the base queues for a task waiting for its attestations starts from the
// head its last pass recorded, wherever its approval stands: d, `implementer reviewer tester`,
// approved at H0, passed its tester at M1, a merge of main carried from H0, and waits for its
// attestation. A merge of main to M2 queues the read from M1, the head the finishing check reads
// from, and its answer carries d's pass to M2.
func TestTheReadAfterATasksLastPassStartsFromTheHeadThatPassRecorded(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "reviewer", "tester"}, agents: []claim.Agent{"impl-d", "review-d", "test-d"},
			needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(3)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), f.engine.store
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleReviewer, StepTask: "d", StepPlace: 2,
			HandoffRecord: "review-d", HandoffVersion: 1, Decision: &record.ReviewDecision{State: "approved", Head: "head-d"}}); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		d, _ := stored.TaskOf("d")
		if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "d", "merged-d", d.JoinedInputs); err != nil {
			return err
		}
		since := stepClock
		return records.SetStepWait(ctx, tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.Base, pr.HeadSHA = "main", "merged-d"
	pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "read-d", Generation: 1, Task: "d",
		Repo: pr.Repo, Number: pr.Number, BaseBranch: "main", From: "head-d", Head: "merged-d"},
		Answer: &dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: "head-d", To: "merged-d", BaseMergesOnly: true, ConflictMerges: []string{}}}
	seedPR(t, f.pool, pr)
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "the merge of main", apply("merged-d2", intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number,
		Branch: pr.Branch, Base: "main", Before: "merged-d", HeadSHA: "merged-d2", Sender: "legion-implementer[bot]"}))
	read := storedPullRequest(t, f.pool, pr.Repo, pr.Number).ForwardRead
	if read == nil || read.From != "merged-d" || read.Head != "merged-d2" || read.Answer != nil {
		t.Fatalf("after the merge the forward read is %+v, want one pending from merged-d, where d's pass is recorded, to merged-d2", read)
	}
	mustTake(t, "the read's answer", apply("answer-d2", intake.ForwardMergeComputed{Issue: f.issue.Key, Read: read.ForwardMergeRead,
		Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: "merged-d", To: "merged-d2", BaseMergesOnly: true, ConflictMerges: []string{}}}))
	if at := PassStandsAt(tasksOf(t, f.pool, f.engine, f.issue.Key)["d"], storedPullRequest(t, f.pool, pr.Repo, pr.Number)); at != "merged-d2" {
		t.Fatalf("after the answer d's pass stands at %q, want merged-d2", at)
	}
}

// A merge of the base into a task's work after its last pass makes no pass stale and runs no step
// again (R13): the read of the commits since the head of that pass, which the move to the new head
// queues, carries the pass to that head, and the task finishes there once its attestation comes.
// Task a, `implementer`, passed at head-a and waits for c, `tester` after it, to attest it; a's
// pull request then moves to merged-a by a merge of main. The move queues the read from head-a to
// merged-a; its answer that the commits only merge the base makes merged-a the head a's pass
// stands at (PassStandsAt), while the head c joined stays head-a; c's pass attests a, and the
// ancestry read of a at merged-a finishes it. An answer that the commits do more leaves a's pass at
// head-a, and a unfinished.
func TestAMergeOfTheBaseAfterATasksLastPassLetsItFinishAtTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		carries bool
	}{
		{name: "a read that carries the pass to the merge", carries: true},
		{name: "control: commits that do more than merge the base", carries: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			apply := applyFactsRaw(t, f.pool, f.engine)
			pr := f.pulls["a"]
			mustTake(t, "the merge of main into a", apply("merged-a", intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number,
				Branch: pr.Branch, Base: "main", Before: "head-a", HeadSHA: "merged-a", Sender: "legion-implementer[bot]"}))
			read := storedPullRequest(t, f.pool, pr.Repo, pr.Number).ForwardRead
			if read == nil || read.From != "head-a" || read.Head != "merged-a" || read.Answer != nil {
				t.Fatalf("after the merge of main into a its forward read is %+v, want one pending from head-a to merged-a", read)
			}
			mustTake(t, "the read's answer", apply("answer-a", intake.ForwardMergeComputed{Issue: f.issue.Key, Read: read.ForwardMergeRead,
				Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: "head-a", To: "merged-a", ForwardMergeOnly: tc.carries,
					BaseMergesOnly: tc.carries, ConflictMerges: []string{}}}))
			want := "head-a"
			if tc.carries {
				want = "merged-a"
			}
			a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			if at := PassStandsAt(a, storedPullRequest(t, f.pool, pr.Repo, pr.Number)); a.State != record.TaskPassed || at != want || a.JoinedHead != "head-a" {
				t.Fatalf("after the answer task a is %s, its pass recorded at %q standing at %q, want passed, recorded at head-a, standing at %q", a.State, a.JoinedHead, at, want)
			}
			mustTake(t, "c's attestation of a", f.complete("c", claim.RoleTester, "test-c", "pass", "c-passed"))
			if !tc.carries {
				if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State == record.TaskDone {
					t.Fatalf("task a finished at %q though the commits since its pass do more than merge the base", a.JoinedHead)
				}
				return
			}
			proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
			if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskDone {
				t.Fatalf("after c's attestation and the ancestry read at the merge task a is %s at %q, want done", a.State, a.JoinedHead)
			}
		})
	}
}

// A step of the type implementation before the implementer passes with no commit. LEGION-208's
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
// plan.TypeImplementation`, under which the coder's pass errors with "record the passed head of
// task a of LEGION-208: no commit" and the task never leaves the coder's step).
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
	mustTake(t, "the coder's pass with no commit", applyFacts(t, pool, engine)("coder-pass", coded))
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
