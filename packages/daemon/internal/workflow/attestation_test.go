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
	"github.com/sjawhar/legion/daemon/internal/classify"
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

func TestJoinedAttestationUsesEachReportingStepsPosition(t *testing.T) {
	t.Parallel()
	for _, first := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(first), func(t *testing.T) {
			roles := []claim.Role{claim.RoleTester, claim.RoleReviewer}
			if first == claim.RoleReviewer {
				roles[0], roles[1] = roles[1], roles[0]
			}
			steps := make([]record.PlanStep, len(roles))
			for i, role := range roles {
				typ := plan.TypeTesting
				if role == claim.RoleReviewer {
					typ = plan.TypeReview
				}
				steps[i] = record.PlanStep{Task: "c", Position: i + 1, Role: string(role), Type: typ, Agent: claim.Agent(role), Together: i > 0}
			}
			task := record.PlanTask{Task: "c", State: record.TaskRunning, Place: stepPlace(1), Needs: []string{"a"},
				JoinedHead: "joined", JoinedInputs: map[string]string{"a": "source"}, JoinAttempt: 3}
			stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
				{Task: "a", State: record.TaskPassed, PassedHead: "source"}, task,
			}, Steps: map[string][]record.PlanStep{
				"a": {{Position: 1, Role: "implementer", Type: plan.TypeImplementation}},
				"c": steps,
			}}
			issue := record.Issue{Key: "LEGION-208", Generation: 1}
			s := scopeOfTask(issue, stored, task, "c")
			reportedPlan := *stored
			reportedPlan.Tasks = slices.Clone(stored.Tasks)
			reportedPlan.Tasks[1].JoinReported = []int{1}
			waiting := s
			waiting.plan = &reportedPlan
			agents := stepAgentsForStart(waiting)
			if len(agents) != 1 || agents[0].place.Position != 2 {
				t.Fatalf("retry agents = %+v, want only the unreported second step", agents)
			}
			if got := firstAttestingPlace(stored, "c"); got != stepPlace(1) {
				t.Fatalf("rejoin starts at %+v, want the join's lead", got)
			}
			reports := make([]record.PhaseRow, len(roles))
			for i, role := range roles {
				reports[i] = record.PhaseRow{Issue: issue.Key, Role: role, StepTask: "c", StepPlace: i + 1}
			}
			if joinedAttestationNeedsRejoin(stored, task, s.walk, reports) {
				t.Fatal("a current joined wait with no failed reports requested a rejoin")
			}
			for i, role := range roles {
				failed := slices.Clone(reports)
				if role == claim.RoleReviewer {
					failed[i].Decision = &record.ReviewDecision{State: "changes_requested"}
				} else {
					failed[i].Verdict = "fail"
				}
				if !joinedAttestationNeedsRejoin(stored, task, s.walk, failed) {
					t.Fatalf("%s failure did not request a rejoin", role)
				}
			}
			staleTask := task
			staleTask.JoinedInputs = map[string]string{"a": "old-source"}
			if !joinedAttestationNeedsRejoin(stored, staleTask, s.walk, reports) {
				t.Fatal("a joined wait with changed inputs did not request a rejoin")
			}
			run := record.Run{Entry: record.RunEntry{Entry: 4}}
			var evidence []record.Attestation
			for i, role := range roles {
				request := startRequest(s.of(role), role, "", "work", 4, startMarks{})
				if request.Phase != s.workPhase() {
					t.Fatalf("%s start phase = %s, want join lead %s for the delivery fence", role, request.Phase, s.workPhase())
				}
				fact := intake.HandoffComplete{Task: "c", Role: role, Commit: "joined", Entry: 4}
				if role == claim.RoleTester {
					fact.Verdict = "fail"
					fact.FailedTasks = []string{"a"}
				}
				rows, refusal := completionAttestations(s, record.PhaseRow{}, run, fact, true)
				if refusal != nil || len(rows) != 1 || rows[0].Position != i+1 {
					t.Fatalf("%s evidence = %+v, refusal = %+v; want its own position %d", role, rows, refusal, i+1)
				}
				evidence = append(evidence, rows...)
			}
			testerPlace := slices.Index(roles, claim.RoleTester) + 1
			reviewerPlace := slices.Index(roles, claim.RoleReviewer) + 1
			if got := failedInputs(stored, task, testerPlace, 4, evidence); !slices.Equal(got, []string{"a"}) {
				t.Fatalf("tester failed inputs = %v, want [a]", got)
			}
			if got := failedInputs(stored, task, reviewerPlace, 4, evidence); len(got) != 0 {
				t.Fatalf("reviewer inherited tester failure: %v", got)
			}
			stale := intake.HandoffComplete{Task: "c", Role: roles[1], Commit: "other", Entry: 4,
				AttestationRead: &intake.AttestationRead{Task: "c", Position: 1, Entry: 4, Attempt: 3, Head: "other", Inputs: map[string]string{"a": "source"}}}
			if _, refusal := completionAttestations(s, record.PhaseRow{}, run, stale, true); refusal == nil {
				t.Fatal("a later joined step accepted the lead step's ancestry proof")
			}
			stale.AttestationRead.Position = 2
			if rows, refusal := completionAttestations(s, record.PhaseRow{}, run, stale, true); refusal != nil || len(rows) != 1 || rows[0].Position != 2 {
				t.Fatalf("a proof at the later step was not accepted: rows=%+v refusal=%+v", rows, refusal)
			}
		})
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
		fact.Inputs[record.HeadReadKey(id)] = head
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
				return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
				return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
			return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
// on A, is told nothing of A's failure, since A stands and will not change.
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
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
			return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
		return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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
					return f.engine.settleAttestations(ctx, tx, []string{f.issue.Key})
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

// C is the task that merges, its issue links the pull request L, and C's own pull request merged. A
// maintainer requests changes on L, through the review round that works the issue's links.
//
//   - C implements, its own pull request approved first by C's reviewer at its head or not decided
//     at all: L is work that is not C's own, so C's merge says nothing of it. The rejection is
//     applied, C goes back to its implementer to work L, and nobody is told of main.
//   - C implements nothing, its own pull request approved, and reviews A, whose own pull request
//     merged: C fails its inputs, never itself, and every input it fails is merged, so the failure
//     is main's. A is not sent back, C does not wait for an attestation, and C's reviewer is told
//     once, of L.
//
// The faults it catches are a linked rejection judged by C's own merged pull request, under which
// unmerged L is called the failure of main, a linked rejection that skips the failure-of-main check
// of a task that implements nothing, under which C waits for an attestation no return brings, and a
// notice that names C's own approved pull request as the one rejected.
func TestALinkedPullRequestsRejectionIsJudgedByWhatTheTaskFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		implements bool
		approved   bool
	}{
		{name: "a task that implements, its own pull request approved", implements: true, approved: true},
		{name: "a task that implements, its own pull request not decided", implements: true},
		{name: "a task that implements nothing, its own pull request approved", approved: true},
	} {
		implements := tc.implements
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var f *attestationFixture
			if implements {
				f = newAttestationFixture(t,
					planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			} else {
				f = newAttestationFixture(t,
					planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
					planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
				merged := f.pulls["a"]
				merged.State = record.PullRequestMerged
				seedPR(t, f.pool, merged)
			}
			apply := applyFactsRaw(t, f.pool, f.engine)
			linkDeploy(t, f.pool, apply, f.issue.Key, "", 2, "fix/deploy")
			own := f.pulls["c"]
			if implements {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", own.HeadSHA)
				})
			}
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if tc.approved {
				mustTake(t, "the approval of C's own pull request", apply("approve-own", intake.PullRequestReview{Repo: own.Repo, Number: own.Number,
					State: "approved", CommitID: own.HeadSHA, HeadSHA: own.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "C is right."}))
			}
			own.State = record.PullRequestMerged
			seedPR(t, f.pool, own)
			mustTake(t, "the request for changes on L", apply("reject-linked", intake.PullRequestReview{Repo: deployLink.Repo, Number: deployLink.Number,
				State: "changes_requested", CommitID: "head-6990", HeadSHA: "head-6990", Author: "maintainer", AuthorCanWrite: true, Body: "L fails."}))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			told, namesL := 0, true
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "failure is main's") {
					told++
					namesL = namesL && strings.Contains(message.Body, linkedPR) && !strings.Contains(message.Body, "task c's pull request")
				}
			}
			if c := tasks["c"]; implements && (c.Place != stepPlace(1) || c.Counts.Pass <= before.Counts.Pass || told != 0) {
				t.Fatalf("C, which implements, after the request for changes on L = %+v, told %d times; want it sent back to its implementer, told nothing", c, told)
			}
			if implements {
				return
			}
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A, whose own pull request merged, after the request for changes on L = %+v, want it passed and not returned", a)
			}
			if c := tasks["c"]; c.StepWait == record.StepWaitAttestation || told != 1 || !namesL {
				t.Fatalf("C, which implements nothing, after the request for changes on L = %+v, told %d times, naming L %t; want no attestation wait, told once of L", c, told, namesL)
			}
		})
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

// The read a merge of the base queues for a task waiting for its attestations judges both its last
// pass and the move for its approval, which is yes: d, `implementer reviewer tester`, approved at
// H0, passed its tester at M1, a merge of main the record's read judged, and waits for its
// attestation. A merge of main to M2 queues one read from M1, the head d's pass recorded, and its
// answer carries d's pass to M2 and judges the move a forward merge of the base, so d's approval,
// still yes, stands at M2. Legion reads no earlier approval: the read never starts at H0.
func TestTheReadAfterATasksLastPassJudgesItsPassAndItsCarriedApproval(t *testing.T) {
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
	stored := storedPullRequest(t, f.pool, pr.Repo, pr.Number)
	if at := PassStandsAt(tasksOf(t, f.pool, f.engine, f.issue.Key)["d"], stored); at != "merged-d2" {
		t.Fatalf("after the answer d's pass stands at %q, want merged-d2", at)
	}
	judged := *stored
	judged.ReviewDecision = &record.ReviewDecision{State: "approved", Head: "head-d"}
	if !classify.ApprovalStands(judged) {
		t.Fatalf("after the answer d's approval, which is yes, does not stand at merged-d2: read %+v", stored.ForwardRead)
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
