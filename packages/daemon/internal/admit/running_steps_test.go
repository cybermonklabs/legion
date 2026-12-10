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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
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
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), "the owner stopped it"); err != nil {
			t.Fatalf("stop task c of %s: %v", key, err)
		}
	})
}

// A promotion brings back the worker of each running step of a member (workflow.PromotedOwners,
// the owners startMidPhaseMembers starts on their work): a member with task a at the implementer's
// step and task b at the reviewer's, read as the store reads it, has the implementer and the
// reviewer as owners while it stands in implementing, and task c stopped at the tester's step adds
// none. A member on the task default standing in testing, which its seed writes as its first step
// writes it (seedPut), has its tester, as before; one held from a phase has none, since a held step
// takes no work; and one at accepting has none, since that step is the architect's own.
//
// The promotion is held at its selection here: its start of a step composes the task's work from
// the walk of the issue, which reads the one task of a plan, so a promotion of a member of two
// running tasks runs only once each task has a walk of its own.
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
	// The plan of three tasks is written first, so the seed of LEGION-701 places it in that plan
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
		if got := workflow.PromotedOwners(issue(t, pool, key)); !slices.Equal(got, want) {
			t.Errorf("the promotion's owners of %s = %v, want %v", key, got, want)
		}
	}
}

// A promotion starts the worker of each running step of a member on its work: LEGION-306, a member
// of the running tree in implementing with task a at the implementer's step and task b at the
// reviewer's (putThreeTasks), each worker's claim suspended by the daemon, has both owners started
// by startMidPhaseMembers, the implementer and then the reviewer, in task id order, each on the
// scope of its own task (workflow.Engine.PromotedScope, over the whole plan as the store reads it):
// the implementer's start raises its entry on the run of task a's step 1, and the reviewer's on the
// run of task b's step 2.
//
// The fault it catches is a promotion that starts its first owner alone (its control: the loop over
// owners[:1]), and one that starts an owner on another task's scope than its step's.
func TestAPromotionStartsBothOwnersOfAMemberOfTwoRunningSteps(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log)
	admission := New(records, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	parent := rmRoot
	putThreeTasks(t, pool, member)
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		putClaimRow(t, pool, rmRoot, member, "", role, 1, "suspended")
	}
	root := issue(t, pool, rmRoot)
	promoteMembers(t, pool, admission, root)
	// Each owner's start raises its role's entry on the run it starts at its own task's step
	// (workflow's enter): the run every reader of that step's entry reads (record.EntryRunAt).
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

// promoteMemberOfTasks promotes a member with the plan and standing put records, using the whole
// stored plan and each worker's own task scope.
func promoteMemberOfTasks(t *testing.T, pool *pgxpool.Pool, put func(*testing.T, *pgxpool.Pool, string), roles ...claim.Role) string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log)
	admission := New(records, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	put(t, pool, member)
	for _, role := range roles {
		putClaimRow(t, pool, rmRoot, member, "", role, 1, "suspended")
	}
	promoteMembers(t, pool, admission, issue(t, pool, rmRoot))
	return member
}

// enteredRoles reads the entries from their stored runs, never from worker phase-row copies.
func enteredRoles(t *testing.T, pool *pgxpool.Pool, key string) ([]string, []record.Run) {
	t.Helper()
	var runs []record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		runs, err = record.NewStore().EntryRuns(context.Background(), tx, []string{key})
		if err != nil {
			t.Fatalf("read the entry runs of %s: %v", key, err)
		}
	})
	var got []string
	for _, run := range runs {
		if run.Entry.Entry > 0 {
			got = append(got, string(run.Role))
		}
	}
	slices.Sort(got)
	return got, runs
}

// putCheckerBesideImplementer writes key's plan at generation 1 of two tasks, each with the steps
// `implementer checker` of agents of its own: a running at the implementer's step 1 and b at the
// checker's step 2, so the store reads the implementer's step at implementing and the checker's at
// step.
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
		if err := records.PutPlan(ctx, tx, v, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s after its plan: %v", key, err)
		}
		if err := seedIssueAt(ctx, tx, records, *issue, phase.Implementing); err != nil {
			t.Fatal(err)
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
	member := promoteMemberOfTasks(t, pool, putCheckerBesideImplementer, claim.RoleImplementer, checker)
	got, rows := enteredRoles(t, pool, member)
	if want := []string{string(checker), string(claim.RoleImplementer)}; !slices.Equal(got, want) {
		t.Fatalf("the promotion of %s raised the entries of %v (rows %+v, starts %+v), want %v: the checker of b's step beside a's implementer",
			member, got, rows, memberStarts(t, pool, member), want)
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
		if _, err := records.AssignTaskBranch(ctx, tx, key, 1, "b"); err != nil {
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
	if starts := roleStarts(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("entry repair queued %+v for the implementer, which is owed no entry", starts)
	}
}
