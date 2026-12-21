package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// promoteMembers runs admission's promotion of the members of root (startMidPhaseMembers) over the
// live records as a fact reads them (Admission.reread), in one transaction with a fact's commit
// scope and settle (Admission.OpenFact, Admission.SettleFact).
func promoteMembers(t *testing.T, pool *pgxpool.Pool, admission *Admission, root record.Issue) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		issues, _, _, err := admission.reread(ctx, tx)
		if err != nil {
			return err
		}
		if err := admission.startMidPhaseMembers(ctx, tx, root, issues, nil, false, fixedNow); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("promote the members of %s: %v", root.Key, err)
	}
}

// putThreeTasks writes key's plan at generation 1 of three tasks, each with the steps `implementer
// reviewer tester` of agents of its own: a running at the implementer's step 1, b running at the
// reviewer's step 2, and c stopped at the tester's step 3, so the store reads the implementer's and
// the reviewer's steps as running and the tester's as no running step (a stopped task's step is
// none). A test writes it before key's seed (seedPut), which leaves a plan the test wrote first as
// it stands and writes no runs for a plan of several tasks.
func putThreeTasks(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for i, task := range []string{"a", "b", "c"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
			for position, role := range []string{"implementer", "reviewer", "tester"} {
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task, Position: position + 1, Role: role,
					Type: plan.BuiltinRoles()[role].Type, Agent: claim.Agent(role + "-" + task)})
			}
		}
		// z, needing a, b and c and never started, is the plan's one task that no task needs, as
		// intake requires (record.HoldPlanSinks); a waiting task runs no step.
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
			State: record.TaskWaiting, Needs: []string{"a", "b", "c"}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "reviewer",
			Type: plan.BuiltinRoles()["reviewer"].Type, Agent: "reviewer-z"})
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), "the owner stopped it"); err != nil {
			t.Fatalf("stop task c of %s: %v", key, err)
		}
	})
}

// A promotion brings back the worker of each running step of a member (workflow.OpenStepWorkers,
// over readSteps' plan, report rows and open runs): a member with task a at the implementer's
// step and task b at the reviewer's, read as the store reads it, has the implementer and the
// reviewer as owners while it stands in implementing, and task c stopped at the tester's step adds
// none. A member on the task default standing in testing, which its seed writes as its first step
// writes it (seedPut), has its tester, as before; one held from a phase has none, since a held step
// takes no work; and one at accepting has none, since that step is the architect's own.
//
// The fault it catches is a promotion that starts one running step of several (its control: the
// owners read as the single role of the member's phase, which brings back the implementer alone).
func TestAPromotionStartsEachRunningStepOfAMember(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx, records := context.Background(), record.NewStore()
	member := func(key string, p phase.Phase) record.Issue {
		return record.Issue{Key: key, Tree: "LEGION-700", Project: testProject, Title: key, Phase: p, Generation: 1,
			Status: "in_progress", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	held := member("LEGION-703", phase.Held)
	held.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	seeded := []record.Issue{member("LEGION-701", phase.Implementing), member("LEGION-702", phase.Testing), held, member("LEGION-704", phase.Accepting)}
	// The plan of three tasks is written first, so the seed of the implementing member places it in that plan
	// (seedPut) rather than in the task default it writes for a generation with no plan rows.
	putThreeTasks(t, pool, "LEGION-701")
	inTx(t, pool, func(tx pgx.Tx) {
		for _, issue := range seeded {
			if err := seedPut(ctx, tx, records, issue); err != nil {
				t.Fatalf("seed %s: %v", issue.Key, err)
			}
		}
	})

	for key, want := range map[string][]claim.Role{
		"LEGION-701": {claim.RoleImplementer, claim.RoleReviewer},
		"LEGION-702": {claim.RoleTester},
		"LEGION-703": nil,
		"LEGION-704": nil,
	} {
		member := issue(t, pool, key)
		var got []claim.Role
		inTx(t, pool, func(tx pgx.Tx) {
			steps, err := (&Admission{store: records}).readSteps(ctx, tx, []record.Issue{member})
			if err != nil {
				t.Fatal(err)
			}
			owners, err := workflow.OpenStepWorkers(member, steps.plans[key], steps.rows[key], steps.runs)
			if err != nil {
				t.Fatal(err)
			}
			for _, owner := range owners {
				got = append(got, owner.Step.Role)
			}
		})
		if !slices.Equal(got, want) {
			t.Errorf("the promotion's owners of %s = %v, want %v", key, got, want)
		}
	}
}

// Each promotion must start both workers on their own task scopes, even though the issue's
// displayed phase is the implementer's.
func TestAPromotionStartsBothOwnersOfAMemberOfTwoRunningSteps(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(records, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	parent := rmRoot
	putThreeTasks(t, pool, member)
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	seedStoredClaim(t, pool, rmRoot, member, agentToken(t, member, "implementer-a"), claim.RoleImplementer, "suspended", "daemon")
	seedStoredClaim(t, pool, rmRoot, member, agentToken(t, member, "reviewer-b"), claim.RoleReviewer, "suspended", "daemon")
	root := issue(t, pool, rmRoot)
	promoteMembers(t, pool, admission, root)
	var runs []record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if runs, err = record.NewStore().EntryRuns(context.Background(), tx, []string{member}); err != nil {
			t.Fatalf("read the entry runs of %s: %v", member, err)
		}
	})
	for _, owner := range []struct {
		role  claim.Role
		place record.StepPlace
	}{
		{claim.RoleImplementer, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}},
		{claim.RoleReviewer, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}},
	} {
		if run := record.EntryRunAt(runs, member, 1, owner.role, owner.place, true); run.Entry.Entry == 0 || run.Ref.Place() != owner.place {
			t.Fatalf("the %s's run of %s at %+v = %+v (entry runs %+v, starts %+v), want one whose start raised the %s's entry: the worker of each running step, on its own task",
				owner.role, member, owner.place, run, runs, memberStarts(t, pool, member), owner.role)
		}
	}
}

func promoteMemberOfTasks(t *testing.T, pool *pgxpool.Pool, at phase.Phase, hold *record.Hold,
	put func(*testing.T, *pgxpool.Pool, string), roles ...claim.Role,
) string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(records, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	if put != nil {
		put(t, pool, member)
	}
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: at, Hold: hold, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	current := issue(t, pool, member)
	tokens := make(map[claim.Role][]claim.Token)
	inTx(t, pool, func(tx pgx.Tx) {
		steps, err := admission.readSteps(t.Context(), tx, []record.Issue{current})
		if err != nil {
			t.Fatal(err)
		}
		workers, err := workflow.OpenStepWorkers(current, steps.plans[member], steps.rows[member], steps.runs)
		if err != nil {
			t.Fatal(err)
		}
		for _, worker := range workers {
			tokens[worker.Step.Role] = append(tokens[worker.Step.Role], worker.Token)
		}
	})
	for _, role := range roles {
		named := tokens[role]
		if len(named) == 0 {
			putClaimRow(t, pool, rmRoot, member, "", role, 1, "suspended")
			continue
		}
		for _, token := range named {
			putClaimRow(t, pool, rmRoot, member, token, role, 1, "suspended")
		}
	}
	promoteMembers(t, pool, admission, issue(t, pool, rmRoot))
	return member
}

func enteredRoles(t *testing.T, pool *pgxpool.Pool, key string) ([]string, []record.Run) {
	t.Helper()
	var runs []record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if runs, err = record.NewStore().EntryRuns(t.Context(), tx, []string{key}); err != nil {
			t.Fatalf("read the entry runs of %s: %v", key, err)
		}
	})
	var roles []string
	for _, run := range runs {
		role := string(run.Role)
		if run.Entry.Entry > 0 && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles, runs
}

// putCheckerBesideImplementer writes key's plan at generation 1 of two tasks, each with the steps
// `implementer checker` of agents of its own: a running at the implementer's step 1 and b at the
// checker's step 2, so the store reads the implementer's step at implementing and the checker's at
// step; and z, needing a and b and never started, the plan's one task that no task needs, as intake
// requires (record.HoldPlanSinks).
func putCheckerBesideImplementer(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for i, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation,
					Agent: claim.Agent("implementer-" + task)},
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 2, Role: string(checker), Type: plan.TypeTesting,
					Agent: claim.Agent("checker-" + task)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
			State: record.TaskWaiting, Needs: []string{"a", "b"}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "z", Position: 1, Role: string(claim.RoleReviewer),
			Type: plan.TypeReview, Agent: "reviewer-z"})
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
	})
}

// A promotion starts the worker of a step of a role the deployment defines beside the worker of a
// step of Legion's: LEGION-306, in implementing with task a at the implementer's step 1 and task b
// at the checker's step 2 (putCheckerBesideImplementer), each worker's claim suspended by the
// daemon, has both the implementer and the checker started (promoteMemberOfTasks). The member
// stands in implementing, the phase of a's step, where no step of the checker runs.
//
// The fault it catches is a promotion that reads the owners at the member's own phase alone, so
// the checker, the owner of b's step, is never started (its control: workflow.PromotedOwners
// reading the steps at record.StandsAt(member) alone).
func TestAPromotionStartsTheCheckerOfOneTaskBesideTheImplementerOfAnother(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	member := promoteMemberOfTasks(t, pool, phase.Implementing, nil, putCheckerBesideImplementer, claim.RoleImplementer, checker)
	got, runs := enteredRoles(t, pool, member)
	if want := []string{string(checker), string(claim.RoleImplementer)}; !slices.Equal(got, want) {
		t.Fatalf("the promotion of %s raised the entries of %v (runs %+v, starts %+v), want %v: the checker of b's step beside a's implementer",
			member, got, runs, memberStarts(t, pool, member), want)
	}
	for _, owner := range []struct {
		role  claim.Role
		place record.StepPlace
	}{
		{claim.RoleImplementer, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}},
		{checker, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}},
	} {
		if run := record.EntryRunAt(runs, member, 1, owner.role, owner.place, true); run.Entry.Entry == 0 || run.Ref.Place() != owner.place {
			t.Fatalf("the %s's run of %s at %+v = %+v, want its own task's entry", owner.role, member, owner.place, run)
		}
	}
}

// A promotion of a member at testing's tester+reviewer join, whose tester has reported and whose
// runs a re-admission ended, starts the reviewer, the one running step, on the reviewer's own claim.
// The tester's claim is still working its last turn, so judging the reviewer's step by the tester's
// claim starts nothing. The fault it also catches is a promotion that hands the core the reviewer's
// start at step 4, where its task does not stand: the core makes nothing of it, so the reviewer
// raises no entry and opens no run.
func TestAPromotionStartsTheJoinedReviewerOnItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, member, task := joinedMemberAtTesting(t, pool, true)
	if running := issue(t, pool, member).Running; len(running) != 1 || running[0].Role != claim.RoleReviewer {
		t.Fatalf("%s runs %+v, want the reviewer's step alone: the fixture must leave the tester reported", member, running)
	}
	tester, reviewer := agentToken(t, member, "tester"), agentToken(t, member, "reviewer")
	putClaimRow(t, pool, rmRoot, member, tester, claim.RoleTester, 1, "working")
	putClaimRow(t, pool, rmRoot, member, reviewer, claim.RoleReviewer, 1, "suspended")
	inTx(t, pool, func(tx pgx.Tx) {
		current := issue(t, pool, member)
		steps, err := admission.readSteps(t.Context(), tx, []record.Issue{current})
		if err != nil {
			t.Fatal(err)
		}
		workers, err := workflow.OpenStepWorkers(current, steps.plans[member], steps.rows[member], steps.runs)
		if err != nil {
			t.Fatal(err)
		}
		if len(workers) != 1 || workers[0].Token != reviewer {
			t.Fatalf("the promotion's workers of %s = %+v, want the reviewer's step on %s", member, workers, reviewer)
		}
	})
	promoteMembers(t, pool, admission, issue(t, pool, rmRoot))
	_, runs := enteredRoles(t, pool, member)
	place := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 4}
	if run := record.EntryRunAt(runs, member, 1, claim.RoleReviewer, place, true); run.Entry.Entry == 0 || run.Claim != reviewer {
		t.Fatalf("the reviewer's run of %s at %+v = %+v (entry runs %+v, starts %+v), want one whose start raised the reviewer's entry on %s",
			member, place, run, runs, memberStarts(t, pool, member), reviewer)
	}
}

// joinedMemberAtTesting records LEGION-306, a member of runningTree's tree, at testing's
// tester+reviewer join of its stored default steps, with every run of it ended as a re-admission
// leaves them, the tester's report taken by the join where testerReported, on an admission under a
// cap of 1 whose engine runs the workflow core. It answers the admission, the member and its task.
func joinedMemberAtTesting(t *testing.T, pool *pgxpool.Pool, testerReported bool) (*Admission, string, string) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(records, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	task := plan.DefaultTask
	inTx(t, pool, func(tx pgx.Tx) {
		steps := []record.PlanStep{
			{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
			{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: true},
			{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
		}
		for i := range steps {
			steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = member, 1, task, i+1
		}
		version := record.PlanVersion{Issue: member, Generation: 1, Source: record.PlanSourceDefault, GivenAt: fixedNow}
		tasks := []record.PlanTask{{Issue: member, Generation: 1, Task: task, BlockText: "The project's default steps.", StepsByDefault: true,
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}}}
		if err := records.PutPlan(t.Context(), tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", member, err)
		}
	})
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	inTx(t, pool, func(tx pgx.Tx) {
		if testerReported {
			if err := records.ReportJoinedStep(t.Context(), tx, member, 1, task, 3, 0); err != nil {
				t.Fatalf("report the tester's step of %s: %v", member, err)
			}
		}
		open, err := records.OpenRuns(t.Context(), tx, []string{member})
		if err != nil {
			t.Fatalf("read the open runs of %s: %v", member, err)
		}
		for _, run := range open {
			if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
				t.Fatalf("end the run of %s at %+v: %v", member, run.Ref, err)
			}
		}
	})
	return admission, member, task
}

// A promotion of a member at testing's tester+reviewer join while both of its steps still run, and
// whose runs a re-admission ended, starts each step again on its own claim, at its own place, under
// its own resume entry. If the promotion keeps only the reviewer's start, the core builds
// a fresh start for the tester instead of resuming its work.
func TestAPromotionStartsBothJoinedStepsEachOnItsOwnResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, member, task := joinedMemberAtTesting(t, pool, false)
	if running := issue(t, pool, member).Running; len(running) != 2 {
		t.Fatalf("%s runs %+v, want the tester's and the reviewer's steps: the fixture must leave both running", member, running)
	}
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		role  claim.Role
		place int
		token claim.Token
	}{{claim.RoleTester, 3, agentToken(t, member, "tester")}, {claim.RoleReviewer, 4, agentToken(t, member, "reviewer")}}
	for _, step := range steps {
		putClaimRow(t, pool, rmRoot, member, step.token, step.role, 1, "suspended")
	}
	promoteMembers(t, pool, admission, issue(t, pool, rmRoot))
	_, runs := enteredRoles(t, pool, member)
	for _, step := range steps {
		place := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: step.place}
		run := record.EntryRunAt(runs, member, 1, step.role, place, true)
		if run.Entry.Entry == 0 || run.Claim != step.token {
			t.Fatalf("the %s's run of %s at %+v = %+v (entry runs %+v), want one whose start raised the %s's entry on %s",
				step.role, member, place, run, runs, step.role, step.token)
		}
		starts := roleStarts(t, pool, member, step.role)
		if !slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
			claimed, err := start.ClaimOf(project, member)
			return err == nil && claimed == step.token && start.ResumeTask && start.Entry == run.Entry.Entry
		}) {
			t.Fatalf("the %s's starts of %s = %+v, want a resume task on %s at entry %d", step.role, member, starts, step.token, run.Entry.Entry)
		}
	}
}

func TestTheEntryRepairResumesAStepOnItsTasksCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root, key = "LEGION-750", "LEGION-751"
	// The plan of three tasks is written first, so the member's seed places it in that plan
	// (seedPut) rather than in the task default it writes for a generation with no plan rows.
	putThreeTasks(t, pool, key)
	seedTreeAndMember(t, pool, root, key, phase.Implementing, 1, false)
	takeSlot(t, pool, key)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(project, key, "reviewer-b")
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "b")); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: token,
			StepTask: "b", StepPlace: 2}); err != nil {
			t.Fatal(err)
		}
		// The open run of b's reviewer's step, under the claim of its agent, as its start wrote it,
		// with the entry that start raised.
		startStepRun(t, tx, records, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, token,
			record.RunEntry{Entry: seededEntry}, fixedNow)
	})

	tick(t, pool, quiet(t, 1), "converge-pass-1")
	starts := roleStarts(t, pool, key, claim.RoleReviewer)
	if len(starts) != 1 || starts[0].Phase != phase.Reviewing || starts[0].Entry != seededEntry ||
		starts[0].PlanTask != "b" || starts[0].Branch != "legion/LEGION-751.b" ||
		!strings.Contains(starts[0].Task, "Task: b. Step 2 of 3: reviewer.") ||
		!strings.Contains(starts[0].Task, "Resume the existing phase work.") {
		t.Fatalf("entry repair queued %+v, want one resume of b's step 2 on its own branch at entry %d", starts, seededEntry)
	}
	if got, err := starts[0].ClaimOf(project, key); err != nil || got != token {
		t.Fatalf("entry repair queued %+v on claim %s (%v), want b's reviewer claim %s", starts[0], got, err, token)
	}
	if starts := roleStarts(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("entry repair queued %+v for the implementer, which is owed no entry", starts)
	}
}
