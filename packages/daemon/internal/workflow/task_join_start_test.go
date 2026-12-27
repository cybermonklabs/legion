package workflow

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func joinRowsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select (payload->>'task') || ' at ' || (payload->>'generation') from outbox
		where kind = 'task_branch' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	return named
}

func roleBlock(id, role, text string, needs ...string) plan.Task {
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: []plan.Step{{Role: role, Key: id}}}
}

func TestAReadyTaskStartsWithoutAnOutboxWriteForItsGitHubWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "")
	})
	for _, kind := range []string{"issue_branch", "task_branch", "task_pull_requests_close", "task_copy_remove"} {
		if rows := issueOutboxOf(t, pool, root.Key, kind); len(rows) != 0 {
			t.Errorf("ready task queued %d %s writes; want none", len(rows), kind)
		}
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("ready task queued %d implementer starts; want one", len(starts))
	}
}

func TestACustomCheckWaitsForAReopenedImplementationInput(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-a", "review-a"},
			state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"check-b"}, needs: []string{"a"},
			state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"checker"}, agents: []claim.Agent{"check-c"}, needs: []string{"b"},
			state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-d", "review-d"},
			needs: []string{"c"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "b", claim.TaskBranch(root.Key, "b"))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	start := func() {
		t.Helper()
		onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner registered another task")
		})
	}
	start()
	assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskWaiting, record.TaskPlace{})
	assertNothingStarted(t, pool, root.Key, "c", stepPlace(1))

	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		a := storedTaskID(t, tx, engine.store, root.Key, root.Generation, "a")
		if err := engine.store.SetPassedHead(ctx, tx, root.Key, root.Generation, "a", "repaired-a"); err != nil {
			return err
		}
		return engine.store.MoveTask(ctx, tx, a, stepPlace(2), record.TaskPassed)
	})
	start()
	rows := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, rows, "c", stepPlace(1), record.StepWaitNone)
	if got, want := rows["c"].JoinedInputs, (map[string]string{"a": "repaired-a", "b": "head-b"}); !maps.Equal(got, want) {
		t.Fatalf("C pinned %v; want %v after A's repair", got, want)
	}
	c := taskStarts(t, pool, root.Key, "c")
	if len(c) != 1 || c[0].Role != "checker" {
		t.Fatalf("C starts = %+v; want just C's first checker start", c)
	}
	b := taskStarts(t, pool, root.Key, "b")
	if len(b) != 1 || !strings.Contains(b[0].Task, "Use the issue's working copy for read-only inspection.") ||
		!strings.Contains(b[0].Task, "a at `repaired-a`") ||
		!strings.Contains(b[0].Task, "Reason: Read the newly pinned input again in the issue's working copy.") ||
		strings.Contains(b[0].Task, "recorded pull request") {
		t.Fatalf("B's recheck starts = %+v; want one read-only recheck at repaired-a that needs no pull request", b)
	}
}

func TestAReadOnlyDependentPassesOnceAfterItsInputMerges(t *testing.T) {
	t.Parallel()
	const key, left, follow, right = "LEGION-208", "left", "follow", "right"
	const role claim.Role = "follow-check"
	const deliveredHead = "31455fa45d8edd221c69fe5fae0edb8dd1b48a4d"
	f := &attestationFixture{t: t, pool: attestationPool(t), engine: returnEngine()}
	f.issue = stepRootIssue(t, f.pool, key, phase.Implementing, 1)
	gen := f.issue.Generation
	place := stepPlace(1)
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), f.engine.store
		version := record.PlanVersion{Issue: key, Generation: gen, Version: 1, ArtifactID: "follow-plan",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		tasks := []record.PlanTask{
			{Issue: key, Generation: gen, Task: follow, PlanVersion: 1, BlockText: "Read the delivered change.", Needs: []string{left},
				DoesNotMerge: true, State: record.TaskWaiting},
			{Issue: key, Generation: gen, Task: left, PlanVersion: 1, BlockText: "Deliver the first change.",
				Merges: true, State: record.TaskDone, Place: merge},
			{Issue: key, Generation: gen, Task: right, PlanVersion: 1, BlockText: "Implement the other change.",
				Merges: true, State: record.TaskRunning, Place: place},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: gen, Task: follow, Position: 1, Role: string(role), Agent: "follow-check", Type: plan.TypeDesign},
			{Issue: key, Generation: gen, Task: left, Position: 1, Role: "implementer", Agent: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: gen, Task: right, Position: 1, Role: "implementer", Agent: "implementer-2", Type: plan.TypeImplementation},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, key, gen, 1, planRolesOf(key, gen, 1, steps, nil)); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, gen, key, stepClock, true); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, key, gen, left, "left-branch-head")
	})
	seedTaskPRs(t, f.pool, key, left, right)
	pr := pullRequestsOf(t, f.pool, key)[44]
	pr.State, pr.MergeSHA, pr.MergedAt, pr.MergedAsOwn = record.PullRequestMerged, deliveredHead, stepClock, true
	pr.Base = f.issue.DefaultBranch
	seedPR(t, f.pool, pr)
	standAsRows(t, f.pool, key)
	assertAttestationRun(t, f.pool, key, gen)

	onStored(t, f.pool, f.engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	start := deliverStart(t, f.pool, key, follow, role)
	run := taskRoleRun(t, f.pool, f.engine, key, follow, role)
	before := tasksOf(t, f.pool, f.engine, key)[follow]
	if before.State != record.TaskRunning || before.Place != place || len(before.JoinedInputs) != 0 ||
		run.Mark != record.RunOpen || run.PullRequest != nil {
		t.Fatalf("the first start gave follow %+v and run %+v; want the open read-only step without a branch input", before, run)
	}
	fact := intake.HandoffComplete{Issue: key, Claim: startClaim(t, key, start), Task: follow, Role: role,
		Generation: gen, Place: 1, Entry: run.Entry.Entry, Verdict: "pass", Summary: "Read the protected delivery.",
		Commit: deliveredHead}
	mustTake(t, "follow's own pass on the delivered head", completeRaw(t, f.pool, f.engine, "follow-pass", fact))
	passed := tasksOf(t, f.pool, f.engine, key)[follow]
	if passed.State != record.TaskPassed || passed.JoinAttempt != before.JoinAttempt || len(taskStarts(t, f.pool, key, follow)) != 0 {
		t.Fatalf("follow after the accepted pass is %s at join attempt %d (was %d), starts %+v; want its pass pending the read, not another start",
			passed.State, passed.JoinAttempt, before.JoinAttempt, taskStarts(t, f.pool, key, follow))
	}
	read, asked := f.queuedRead(follow)
	if !asked || read.AttestationEntry != run.Entry.Entry || read.AttestationPosition != 1 {
		t.Fatalf("queued read of follow = %+v, found %t; want the answer for step 1, entry %d", read, asked, run.Entry.Entry)
	}
	f.answerRead(read, deliveredHead, nil, map[string]string{"head:follow": deliveredHead})
	for range 2 {
		settleOnce(t, f.pool, f.engine, key)
	}
	tasks := tasksOf(t, f.pool, f.engine, key)
	assertTask(t, tasks, follow, record.TaskDone, place)
	assertTask(t, tasks, left, record.TaskDone, merge)
	assertTask(t, tasks, right, record.TaskRunning, place)
	if done := tasks[follow]; done.JoinAttempt != before.JoinAttempt || len(taskStarts(t, f.pool, key, follow)) != 0 {
		t.Fatalf("follow after settling has join attempt %d, starts %+v; want no repeat", done.JoinAttempt, taskStarts(t, f.pool, key, follow))
	}
	var ends []record.StepRecord
	for _, row := range stepWrites(t, f.pool, key) {
		if row.Task == follow && isEnd(row) {
			ends = append(ends, row)
		}
	}
	if len(ends) != 1 || resultOf(ends[0]) != "passed" || ends[0].ReturnedTo != nil ||
		ends[0].EndCommit == nil || *ends[0].EndCommit != deliveredHead {
		t.Fatalf("follow ended steps = %+v, want one pass on the protected head without a return", ends)
	}
}

func TestAnAttesterStartsWhileItsInputWaitsAtItsMergeGate(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail", "indirect"} {
		t.Run(verdict, func(t *testing.T) {
			t.Parallel()
			attesterStartsWhileInputWaitsAtMergeGate(t, verdict)
		})
	}
}

func attesterStartsWhileInputWaitsAtMergeGate(t *testing.T, verdict string) {
	t.Helper()
	const key, head = "LEGION-208", mergedFailureHead
	delivered := strings.Repeat("d", 40)
	pool, engine := attestationPool(t), returnEngine()
	root := stepRootIssue(t, pool, key, phase.Implementing, 1)
	gen, place := root.Generation, stepPlace(1)
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), engine.store
		version := record.PlanVersion{Issue: key, Generation: gen, Version: 1, ArtifactID: "attester-plan",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		tasks := []record.PlanTask{
			{Issue: key, Generation: gen, Task: "a", PlanVersion: 1, BlockText: "Deliver A.", Merges: true,
				State: record.TaskRunning, Place: place},
			{Issue: key, Generation: gen, Task: "b", PlanVersion: 1, BlockText: "Test A and D.", Needs: []string{"a", "d"},
				DoesNotMerge: true, State: record.TaskWaiting},
			{Issue: key, Generation: gen, Task: "c", PlanVersion: 1, BlockText: "Use A's delivery.", Needs: []string{"a"},
				DoesNotMerge: true, State: record.TaskWaiting},
			{Issue: key, Generation: gen, Task: "d", PlanVersion: 1, BlockText: "Already delivered.", Merges: true,
				State: record.TaskDone, Place: merge},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: gen, Task: "a", Position: 1, Role: "implementer", Agent: "impl-a", Type: plan.TypeImplementation},
			{Issue: key, Generation: gen, Task: "b", Position: 1, Role: "tester", Agent: "test-b", Type: plan.TypeTesting},
			{Issue: key, Generation: gen, Task: "c", Position: 1, Role: "consume-a", Agent: "check-c", Type: plan.TypeDesign},
			{Issue: key, Generation: gen, Task: "d", Position: 1, Role: "implementer", Agent: "impl-d", Type: plan.TypeImplementation},
		}
		if verdict == "indirect" {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: gen, Task: "r", PlanVersion: 1, BlockText: "Test A through C.",
				Needs: []string{"c"}, DoesNotMerge: true, State: record.TaskWaiting})
			steps = append(steps, record.PlanStep{Issue: key, Generation: gen, Task: "r", Position: 1, Role: "tester",
				Agent: "test-r", Type: plan.TypeTesting})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, key, gen, 1, planRolesOf(key, gen, 1, steps, nil)); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, gen, key, stepClock, true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, gen, "a", head); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, gen, "d", delivered); err != nil {
			return err
		}
		covered := record.ReadAnswered(map[string]string{record.HeadReadKey("a"): head}, "a", map[string]string{})
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "a", head, covered); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1,
			Claim: agentClaim(t, key, "impl-a"), HandoffCommit: head, HandoffRecord: "a-pass", HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, key, gen, "a", record.StepWaitAttestation, &stepClock)
	})
	seedTaskPRs(t, pool, key, "a", "d")
	pullA := pullRequestsOf(t, pool, key)[44]
	pullA.Task, pullA.Generation, pullA.Base = "a", int64(gen), root.DefaultBranch
	pullA.HeadSHA = head
	seedPR(t, pool, pullA)
	pr := pullRequestsOf(t, pool, key)[45]
	pr.Task, pr.Generation, pr.Base = "d", int64(gen), root.DefaultBranch
	pr.HeadSHA = delivered
	pr.State, pr.MergedAsOwn, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, true, mergedFailureHead, stepClock
	seedPR(t, pool, pr)
	first := seedRunAt(t, pool, key, gen, place.StepPlace("a"), agentClaim(t, key, "impl-a"),
		record.RunEntry{Entry: 1, Task: "Implement A."}, stepClock, false)
	standAsRows(t, pool, key)

	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, TriggerStepPassed, "A passed implementation")
	})
	atGate := func(passedHead string) (record.PlanTask, map[string]string) {
		t.Helper()
		settleOnce(t, pool, engine, key)
		tasks := tasksOf(t, pool, engine, key)
		assertWaits(t, tasks, "a", place, record.StepWaitAttestation)
		if starts := taskStarts(t, pool, key, "a"); len(starts) != 0 {
			t.Fatalf("A started its merge line before B passed: %+v", starts)
		}
		assertWaits(t, tasks, "b", place, record.StepWaitNone)
		want := map[string]string{"a": passedHead, "d": delivered}
		if !maps.Equal(tasks["b"].JoinedInputs, want) {
			t.Fatalf("B started with %v, want %v", tasks["b"].JoinedInputs, want)
		}
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		assertNothingStarted(t, pool, key, "c", place)
		onTask(t, pool, engine, key, "b", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if inputs, ready := s.plan.CompletionInputs("b", 1); !ready || !maps.Equal(inputs, want) {
				t.Fatalf("B's completion would read %v, ready %t; want %v", inputs, ready, want)
			}
			return nil
		})
		return tasks["b"], want
	}
	report := func(passedHead, verdict string) {
		t.Helper()
		b, want := atGate(passedHead)
		start := deliverStart(t, pool, key, "b", claim.RoleTester)
		entry := taskRoleRun(t, pool, engine, key, "b", claim.RoleTester).Entry.Entry
		id := "b-" + verdict + "-" + passedHead
		fact := intake.HandoffComplete{Issue: key, Claim: startClaim(t, key, start), Role: claim.RoleTester, Task: "b",
			Generation: gen, Place: 1, Entry: entry, Commit: passedHead, Verdict: verdict, Summary: "B tested A and D.",
			HandoffRecord: id, HandoffVersion: 1, AttestationRead: &intake.AttestationRead{
				Task: "b", Position: 1, Entry: entry, Attempt: b.JoinAttempt, Head: passedHead, Inputs: want,
			}}
		if verdict == "fail" {
			fact.FailedTasks = []string{"a", "d"}
		}
		mustTake(t, "B's "+verdict+" attesting A and D", completeRaw(t, pool, engine, id, fact))
		settleOnce(t, pool, engine, key)
	}
	checkUnaffected := func(tasks map[string]record.PlanTask) {
		t.Helper()
		assertTask(t, tasks, "d", record.TaskDone, merge)
		if tasks["d"].Counts.Pass != 0 || len(taskStarts(t, pool, key, "d")) != 0 {
			t.Fatalf("the report returned the already delivered task D: %+v", tasks["d"])
		}
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
	}
	current, lastEntry := head, first.Entry.Entry
	if verdict == "fail" {
		for i, next := range []string{strings.Repeat("a", 40), strings.Repeat("b", 40)} {
			report(current, "fail")
			tasks := tasksOf(t, pool, engine, key)
			checkUnaffected(tasks)
			assertWaits(t, tasks, "a", place, record.StepWaitNone)
			assertWaits(t, tasks, "b", place, record.StepWaitAttestation)
			if a := tasks["a"]; a.Counts.Pass != i+1 {
				t.Fatalf("after failing %s, A made %d returns, want %d", current, a.Counts.Pass, i+1)
			}
			onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, _ record.Issue) error {
				defects, err := engine.store.OpenDefects(ctx, tx, key)
				if err != nil {
					return err
				}
				if len(defects) != i+1 || defects[i].Kind != record.DefectKindDefect || defects[i].Role != claim.RoleTester || defects[i].Head != current {
					t.Fatalf("after failing %s, defects = %+v; want the tester's defect for the delivered input and no defect for A", current, defects)
				}
				return nil
			})
			restarted := deliverStart(t, pool, key, "a", claim.RoleImplementer)
			run := taskRoleRun(t, pool, engine, key, "a", claim.RoleImplementer)
			if run.Ref.Place() != place.StepPlace("a") || run.Entry.Entry <= lastEntry || !run.Entry.MovedBack ||
				restarted.Entry != run.Entry.Entry {
				t.Fatalf("A restart = %+v, run %+v; want a new moved-back implementation entry after %d", restarted, run, lastEntry)
			}
			pullA.HeadSHA = next
			seedPR(t, pool, pullA)
			id := "a-repaired-" + next
			fact := intake.HandoffComplete{Issue: key, Claim: startClaim(t, key, restarted), Role: claim.RoleImplementer,
				Task: "a", Generation: gen, Place: 1, Entry: run.Entry.Entry, Commit: next, Summary: "Repaired A.",
				HandoffRecord: id, HandoffVersion: 1}
			mustTake(t, "A's repaired implementation", completeRaw(t, pool, engine, id, fact))
			a := tasksOf(t, pool, engine, key)["a"]
			mustTake(t, "A's repaired head read", applyFactsRaw(t, pool, engine)("read-"+id, intake.TaskJoined{
				Issue: key, Generation: gen, Task: "a", Branch: a.BranchOf(key), Attempt: a.JoinAttempt, Head: next,
				Inputs: map[string]string{record.HeadReadKey("a"): next}, ReadAttestations: true,
				AttestationPosition: 1, AttestationEntry: run.Entry.Entry,
			}))
			current, lastEntry = next, run.Entry.Entry
		}
	}
	report(current, "pass")
	tasks := tasksOf(t, pool, engine, key)
	if a := tasks["a"]; a.StepWait != record.StepWaitNone || (a.Place.Kind != record.PlaceMerge && a.Place.Kind != record.PlaceRetro) {
		t.Fatalf("after B passed, A = %+v; want it past the attestation gate", a)
	}
	checkUnaffected(tasks)
	if verdict != "indirect" {
		return
	}
	assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
	assertNothingStarted(t, pool, key, "r", place)
	if tasks["a"].Place.Kind != record.PlaceMerge {
		t.Fatalf("A at %+v after its direct attester passed; want the merge ready, not held for R", tasks["a"])
	}
	mergeHead := strings.Repeat("c", 40)
	mustTake(t, "A's observed merge", applyFactsRaw(t, pool, engine)("a-merged", intake.PullRequestMerged{
		Repo: pullA.Repo, Number: pullA.Number, Base: root.DefaultBranch, HeadSHA: head, MergeSHA: mergeHead, MergedAt: stepClock,
	}))
	tasks = tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskDone, merge)
	assertWaits(t, tasks, "c", place, record.StepWaitNone)
	assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
	const consumer claim.Role = "consume-a"
	cStart := deliverStart(t, pool, key, "c", consumer)
	cRun := taskRoleRun(t, pool, engine, key, "c", consumer)
	mustTake(t, "C passed after A delivered", completeRaw(t, pool, engine, "c-passed", intake.HandoffComplete{
		Issue: key, Generation: gen, Task: "c", Place: 1, Role: consumer, Claim: startClaim(t, key, cStart),
		Entry: cRun.Entry.Entry, Commit: mergeHead, Verdict: "pass", Summary: "Read A's protected delivery.",
	}))
	tasks = tasksOf(t, pool, engine, key)
	assertWaits(t, tasks, "r", place, record.StepWaitNone)
	want := map[string]string{"a": head, "c": mergeHead}
	if !maps.Equal(tasks["r"].JoinedInputs, want) {
		t.Fatalf("R started with %v after C passed, want %v", tasks["r"].JoinedInputs, want)
	}
	rStart := deliverStart(t, pool, key, "r", claim.RoleTester)
	rRun := taskRoleRun(t, pool, engine, key, "r", claim.RoleTester)
	mustTake(t, "R attested A after delivery", completeRaw(t, pool, engine, "r-passed", intake.HandoffComplete{
		Issue: key, Generation: gen, Task: "r", Place: 1, Role: claim.RoleTester, Claim: startClaim(t, key, rStart),
		Entry: rRun.Entry.Entry, Commit: mergeHead, Verdict: "pass", Summary: "Tested A's delivery after C.",
		HandoffRecord: "r-passed", HandoffVersion: 1, AttestationRead: &intake.AttestationRead{
			Task: "r", Position: 1, Entry: rRun.Entry.Entry, Attempt: tasks["r"].JoinAttempt, Head: mergeHead, Inputs: want,
		},
	}))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		evidence, err := engine.store.Attestations(t.Context(), tx, key, gen)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "r", 1); !ok || a.Verdict != "pass" || a.SourceHead != head {
			t.Fatalf("R's post-delivery attestation of A was not kept: %+v", evidence)
		}
		return nil
	})
}

func TestATesterStartsWithTwoInputRevisionsAndStaysStarted(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"tester"}, agents: []claim.Agent{"tester-x"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	ranBefore(t, f.pool, f.issue.Key, f.issue.Generation, "x", "tester-x")
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, f.issue.Generation, "x", "", nil)
	})
	onStored(t, f.pool, f.engine, f.issue.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	if rows := joinRowsOf(t, f.pool, f.issue.Key); len(rows) != 0 {
		t.Fatalf("tester acquired %d daemon branch rows; want none: %v", len(rows), rows)
	}
	assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "x", stepPlace(1), record.StepWaitNone)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]
	for range 2 {
		settleOnce(t, f.pool, f.engine, f.issue.Key)
	}
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]
	want := map[string]string{"a": "head-a", "b": "head-b"}
	if !maps.Equal(after.JoinedInputs, want) || after.JoinedHead != "" {
		t.Errorf("tester recorded inputs %v at head %q; want %v without a constructed head", after.JoinedInputs, after.JoinedHead, want)
	}
	if after.Counts.Pass != before.Counts.Pass || after.JoinAttempt != before.JoinAttempt {
		t.Errorf("two settles changed the tester's pass/attempt from %d/%d to %d/%d",
			before.Counts.Pass, before.JoinAttempt, after.Counts.Pass, after.JoinAttempt)
	}
	starts := roleStartsOf(t, f.pool, f.issue.Key, claim.RoleTester)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, "Input revisions: a at `head-a`. b at `head-b`.") {
		t.Fatalf("tester starts = %+v, want one start naming both input revisions", starts)
	}
	lacks(t, "tester", starts[0].Task, "legion working-copy", "workspace add", "joined work", "git push", "git/refs")
}

func TestEachImplementationTaskStartBypassesBranchPreparation(t *testing.T) {
	t.Parallel()
	t.Run("the first start of a task records both input revisions", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
		pool, engine, root := f.pool, f.engine, f.issue
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.SetJoinedHeads(t.Context(), tx, root.Key, root.Generation, "d", "stale-join", nil)
		})

		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			return engine.startReady(ctx, tx, issue, stored, "", "")
		})

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("implementation start queued branch preparation: %v", rows)
		}
		d := tasksOf(t, pool, engine, root.Key)["d"]
		want := map[string]string{"a": "head-a", "c": "head-c"}
		if d.JoinedHead != "" || !maps.Equal(d.JoinedInputs, want) {
			t.Errorf("d recorded %v at %q, want %v and no joined head", d.JoinedInputs, d.JoinedHead, want)
		}

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 ||
			!strings.Contains(starts[0].Task, "a at `head-a`") || !strings.Contains(starts[0].Task, "c at `head-c`") {
			t.Fatalf("implementer starts = %+v, want one start naming both input revisions", starts)
		}
	})
	t.Run("a restart preserves the move back", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:c", "tester:c"}, agents: []claim.Agent{"impl-c", "impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "c", "x"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
		seedTaskBranch(t, pool, root.Key, "c", "legion/"+root.Key+".c")
		stopTasks(t, pool, root.Key, root.Generation, "c")

		mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			roleBlock("a", "reviewer", ""), keyed(t, "c", " Again.", []string{"implementer:c", "tester:c"}, "x"), roleBlock("x", "tester", ""),
			roleBlock("z", "reviewer", "", "a", "c", "x"))))

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("the task_branch rows of %s after version 2 = %v, want none", root.Key, rows)
		}

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitNone)
		run := entryOf(t, pool, root.Key, claim.RoleImplementer)
		if run.Ref.Place() != stepPlace(1).StepPlace("c") || run.Entry.Entry == 0 || !run.Entry.MovedBack {
			t.Fatalf("the implementer's run after c's restart is %+v, want c's first step with an entry raised as a move back", run)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Fatalf("the implementer's starts of %s after c's restart = %+v, want c's one", root.Key, starts)
		}
	})
	t.Run("a move back to a first step joins nothing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "d", steps: []string{"implementer:d", "reviewer:d"}, agents: []claim.Agent{"impl-d", "rev-d"}, needs: []string{"x"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)})
		seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")

		taskMovesRaw(t, pool, engine, root.Key, "d", TriggerReviewRejected, "The review requests changes.")

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s after d moved back = %v, want none: a move back is no start of the task", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s after d moved back = %+v, want d's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	})
	t.Run("the task that holds the issue's branch and needs none starts at once", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		firstStepRaw(t, pool, engine, root.Key)

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s = %v, want none: a holds the issue's own branch and needs nothing", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s = %+v, want a's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.StepWaitNone)
	})
}

func TestAJoinThatWaitedAtAReadmissionStartsAgain(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		next := f.issue
		next.Generation++
		if err := recordtest.WriteIssue(t.Context(), tx, f.engine.store, next); err != nil {
			return err
		}
		if err := f.engine.store.CarryPlan(t.Context(), tx, f.issue.Key, f.issue.Generation, next.Generation, true); err != nil {
			return err
		}
		return f.engine.store.MarkRunStarted(t.Context(), tx, next.Key, next.Generation, next.Key, stepClock, true)
	})

	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyPreparationResultCannotStartAnImplementationTask(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	legacy := intake.TaskJoined{Issue: f.issue.Key, Generation: f.issue.Generation, Task: "d",
		Branch: f.pulls["d"].Branch, Needs: []string{"a"}, Attempt: attempt,
		Head: "obsolete-merge", Inputs: map[string]string{"a": "head-a"}, SourceHeads: map[string]string{"a": "head-a"}}
	joinFactSpent(t, "the obsolete preparation result", applyFactsRaw(t, f.pool, f.engine)("legacy-preparation", legacy))

	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyImplementationJoinWaitsAgainForRegressedInputs(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.MoveTask(t.Context(), tx, storedTaskID(t, tx, f.engine.store, f.issue.Key, f.issue.Generation, "a"),
			stepPlace(1), record.TaskRunning)
	})
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	if d := tasks["d"]; d.StepWait != record.StepWaitNone || d.JoinAttempt != attempt || d.StartTask != legacyImplementationBrief {
		t.Fatalf("parked task = %+v, want the saved start at attempt %d, with no step wait", d, attempt)
	}
	assertNothingStarted(t, f.pool, f.issue.Key, "d", stepPlace(1))

	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.MoveTask(t.Context(), tx, tasks["a"].ID, stepPlace(1), record.TaskDone)
	})
	onStored(t, f.pool, f.engine, f.issue.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyImplementationJoinWaitsForItsOpenChild(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
	cwOwnedWait(t, f.pool, f.issue.Key, "d", phase.Implementing, phase.AwaitingChildren, "in_progress")
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "d", stepPlace(1), record.StepWaitJoin)
	assertNothingStarted(t, f.pool, f.issue.Key, "d", stepPlace(1))

	returnsFromChildren(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

const legacyImplementationBrief = "Continue with the saved implementation brief."

func legacyImplementerStart(t *testing.T) (*attestationFixture, int) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	issueOf(t, f.pool, f.engine, f.issue.Key)
	var attempt int
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, key, gen, store := t.Context(), f.issue.Key, f.issue.Generation, f.engine.store
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, gen, "d"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		var err error
		attempt, err = recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "d", stepClock)
		if err != nil {
			return err
		}
		return store.KeepWaitedStart(ctx, tx, key, gen, "d",
			record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: legacyImplementationBrief})
	})
	standAsRows(t, f.pool, f.issue.Key)
	return f, attempt
}

func assertRecoveredImplementationStart(t *testing.T, f *attestationFixture, attempt int) {
	t.Helper()
	key := f.issue.Key
	d := tasksOf(t, f.pool, f.engine, key)["d"]
	if want := map[string]string{"a": "head-a"}; d.State != record.TaskRunning || d.StepWait != record.StepWaitNone ||
		d.JoinAttempt != attempt || d.JoinedHead != "" || !maps.Equal(d.JoinedInputs, want) {
		t.Errorf("recovered task = %+v, want running at attempt %d with %v and no joined head", d, attempt, want)
	}
	starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d")
	if len(starts) != 1 || !strings.Contains(starts[0].Task, legacyImplementationBrief) {
		t.Fatalf("recovered starts = %+v, want one with the saved brief", starts)
	}
	if rows := joinRowsOf(t, f.pool, key); len(rows) != 0 {
		t.Errorf("recovering the implementation start queued branch preparation: %v", rows)
	}
}

func TestACarriedImplementerGetsTheCommandToPrepareItsBranch(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	key := f.issue.Key
	branch := f.pulls["d"].Branch
	oldOffer := oldPreparedCopyOffer(branch, key+".d")
	old := workingCopyLineOf(key+".d", "/old-copy") + "\n" + oldOffer + legacyImplementationBrief
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.KeepWaitedStart(t.Context(), tx, key, f.issue.Generation, "d", record.WaitedStart{
			StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: old,
		})
	})

	settleOnce(t, f.pool, f.engine, key)
	assertRecoveredImplementationStart(t, f, attempt)
	starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d")
	if len(starts) != 1 {
		t.Fatalf("expected one carried implementation start, got %d", len(starts))
	}
	want := "legion working-copy --branch " + branch + " --from head-a"
	if text := starts[0].Task; !strings.Contains(text, want) || !strings.Contains(text, "a at `head-a`") || strings.Contains(text, oldOffer) {
		t.Fatalf("carried start did not replace its old preparation command with %q: %q", want, text)
	}
}

func oldPreparedCopyOffer(branch, name string) string {
	return "`legion working-copy --branch " + branch + "` makes this task's working copy where it is not there yet and prints its directory." +
		" With a `legion` that has no working-copy command: `" + taskCopyFallback(branch, name, "", "", false) + "`.\n"
}

func TestAHeldIssueBranchImplementerGetsPreparationWithoutLosingItsBrief(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	completes(t, pool, engine, claim.RolePlanner, "plan", 1)

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("after planning, %s is in %s holding %+v, want a held implementation start", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	row := taskOf(t, pool, engine, root.Key)
	if row.JoinAttempt != 0 || len(row.Needs) != 0 || row.BranchOf(root.Key) != claim.IssueBranch(root.Key) {
		t.Fatalf("held task = %+v, want the issue branch with no needs or join attempt", row)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(starts) != 0 {
		t.Fatalf("implementer started before the child closed: %+v", starts)
	}
	const copyLine = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const continued = "Continue root. Issue: LEGION-208. Phase: implementing. Task: a. Step 2 of 2: implementer."
	held := *waiting.ChildrenWait
	body := taskAfterCopyOffer(t, "held implementer", held.Task, copyLine, legion208Prepare)
	hasPrefix(t, "held implementer", body, continued)
	holds(t, "held implementer", body, "Handoff: plan version 1 (")
	holds(t, "held implementer", body, "\n```\nBuild the widget.\n```\n")
	held.Task = copyLine + body
	waiting.SetChildrenWait(&held)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.WriteIssue(t.Context(), tx, waiting)
	})

	returnsFromChildren(t, pool, engine, root.Key)

	starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")
	if len(starts) != 1 || starts[0].Phase != phase.Implementing {
		t.Fatalf("released starts = %+v, want one for the implementer", starts)
	}
	got := starts[0].Task
	if !strings.HasPrefix(got, copyLine+"Run "+legion208Prepare) ||
		!strings.HasSuffix(got, body) || strings.Count(got, legion208Prepare) != 1 {
		t.Errorf("released brief = %q, want one preparation offer followed by the unchanged saved body %q", got, body)
	}
	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("held start queued branch preparation: %v", rows)
	}

	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		at, err := engine.standingPart(ctx, tx, s, nil, taskPull{})
		if err != nil {
			return err
		}
		for _, saved := range []string{
			got,
			legacyImplementationBrief,
			copyLine + legacyImplementationBrief + "\n" + body,
			copyLine + strings.Replace(body, "Phase: implementing.", "Phase: reviewing.", 1),
			copyLine + strings.Replace(body, "Issue: LEGION-208.", "Issue: LEGION-209.", 1),
			strings.Replace(copyLine, "legion/LEGION-208", "legion/LEGION-208.other", 1) + body,
		} {
			if again := startTaskOf(record.WaitedStart{StartTask: saved}, s.issue, at); again != saved {
				t.Errorf("saved brief changed on refresh: got %q, want %q", again, saved)
			}
		}
		return nil
	})
}

// A plan with one implementation task still assigns it the issue's branch.
func TestThePlansOneTaskStartsAtOnceOnTheIssuesBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})

	firstStepRaw(t, pool, engine, root.Key)

	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("the task_branch rows of %s = %v, want none: a holds the issue's own branch and needs nothing", root.Key, rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("the implementer's starts of %s = %+v, want a's one", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	if branch := tasks["a"].BranchOf(root.Key); branch != claim.IssueBranch(root.Key) {
		t.Errorf("task a works on %s, want the issue's own branch %s", branch, claim.IssueBranch(root.Key))
	}
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
}
