package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that each walk this package owns
// over an issue's claims reaches a second claim of one role, not the role's own token alone: two
// claims of one issue can hold one role, a numbered agent `…-implementer-2` beside the role's own
// claim, each the claim of the runs it works (record.Run.Claim). Each row runs a member's step on a
// second agent's claim beside the role's own stored claim and asserts the walk starts the second
// claim.
//
// This package's rows are admission's promotion and its entry repair. The promotion starts every
// stored claim of a member it brings back (startMidPhaseMembers over record.Store.IssueClaims) and
// the worker of each running step on its own claim: workflow.OpenStepWorkers reads each step's
// worker from the step's open run (record.RunWorker), the promotion keeps those owners' tokens out
// of the generic starts and keys their role runs by them (ownerClaims, record.RunKey), and it
// starts each owner with StartPromotedWorker on the owner's step scope (owner.Scope), whose start
// names the claim of that scope's open run. So the second claim that works the step takes the
// promoted start, and the role's own claim one generic start. The promotion's row's control narrows
// OpenStepWorkers' read of the worker to the role's own token (claim.NewToken in place of
// record.RunWorker): the role's own claim is then the owner and is kept from the generic starts,
// the promoted start still names the claim of the scope's open run, and the second claim, no owner
// now, takes a generic start beside it, so the second claim takes two starts and the role's own
// none. The entry repair (resumeSlottedWorkers) reads the worker of each open step of a slot holder
// from that step's open run (phaseWorkersOf, through readSlotHolders), weighs each worker by its
// own claim's run (owedOf), and sends one behind the entry its step's run stands on that entry's
// work on its own task. Its row's control narrows phaseWorkersOf's read of the worker to the role's
// own token (claim.NewToken in place of record.Run.ClaimOf): the role's own claim is then the
// worker of each step of the role, kept once, and the second claim, behind its entry, is sent
// nothing.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"the promotion starts the second claim of a role it brings back", admissionStartsSecondClaim},
		{"the entry repair sends the second claim of a role the entry of its own task's step", entryRepairStartsSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

func memberStartRequests(t *testing.T, pool *pgxpool.Pool, member string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'`, member)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", member, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil || req.Op != "start" {
			continue
		}
		starts = append(starts, req)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	return starts
}

func startsNaming(t *testing.T, starts []record.SuperviseRequest, member string, want claim.Token) []record.SuperviseRequest {
	t.Helper()
	var named []record.SuperviseRequest
	for _, req := range starts {
		if token, err := req.ClaimOf("legion", member); err == nil && token == want {
			named = append(named, req)
		}
	}
	return named
}

func admissionStartsSecondClaim(t *testing.T) {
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
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken(project, member, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, member, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	second := agentToken(t, member, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	roles := record.BuiltinDeployment.Roles
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		v := record.PlanVersion{Issue: member, Generation: 1, Version: 1, ArtifactID: "plan", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		tasks := []record.PlanTask{{Issue: member, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
		steps := []record.PlanStep{
			{Issue: member, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: roles[string(claim.RoleImplementer)].Type,
				Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)},
			{Issue: member, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: roles[string(claim.RoleReviewer)].Type, Agent: "reviewer"},
			{Issue: member, Generation: 1, Task: "a", Position: 3, Role: string(claim.RoleTester), Type: roles[string(claim.RoleTester)].Type, Agent: "tester"},
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", member, err)
		}
	})
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
	startRoleStep(t, pool, member, claim.RoleImplementer, second, 1)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		putClaimRow(t, pool, rmRoot, member, "", role, 1, "suspended")
	}
	putClaimRow(t, pool, rmRoot, member, second, claim.RoleImplementer, 1, "suspended")
	root := issue(t, pool, rmRoot)
	promoteMembers(t, pool, admission, root)
	starts := memberStartRequests(t, pool, member)
	if secondStarts := startsNaming(t, starts, member, second); len(secondStarts) != 1 || !secondStarts[0].ResumeTask {
		t.Fatalf("the second claim %s got starts %+v, want one StartPromotedWorker resume: it works the implementer's step (the step's open run, workflow.OpenStepWorkers)", second, secondStarts)
	}
	if ownStarts := startsNaming(t, starts, member, own); len(ownStarts) != 1 || ownStarts[0].ResumeTask || ownStarts[0].Claim != "" {
		t.Fatalf("the implementer's own claim %s got starts %+v, want one generic start that names no claim: the member's other stored claims come back by their tokens (record.Store.IssueClaims), named by record.SuperviseClaimNamed", own, ownStarts)
	}
}

func entryRepairStartsSecondClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-314"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	own, second := agentToken(t, key, claim.Agent(claim.RoleImplementer)), agentToken(t, key, agent)
	inTx(t, pool, func(tx pgx.Tx) {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: agentToken(t, key, claim.Agent(claim.RoleArchitect)), GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, step := range []struct {
			task  string
			agent claim.Agent
		}{{"a", claim.Agent(claim.RoleImplementer)}, {"b", agent}} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: step.task, PlanVersion: 1, BlockText: "Do " + step.task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: step.task, Position: 1, Role: "implementer", Type: "implementation", Agent: step.agent},
				record.PlanStep{Issue: key, Generation: 1, Task: step.task, Position: 2, Role: "tester", Type: "testing", Agent: claim.Agent("test-" + step.task)})
		}
		if err := record.NewStore().DeletePlan(t.Context(), tx, key, 1); err != nil {
			t.Fatal(err)
		}
		if err := record.NewStore().PutPlan(context.Background(), tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the two-task plan of %s: %v", key, err)
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, row := range []record.PhaseRow{
			{Issue: key, Role: claim.RoleImplementer, Claim: second, StepTask: "b", StepPlace: 1, Entry: 3, EntryTask: "Build b."},
			{Issue: key, Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 1, Entry: 4, EntryTask: "Build a."},
		} {
			if err := records.PutPhase(context.Background(), tx, row); err != nil {
				t.Fatalf("seed task %s's implementer row: %v", row.StepTask, err)
			}
			startStepRun(t, tx, records, key, 1, row.StepTask, record.TaskPlace{Kind: record.PlaceStep, Position: row.StepPlace},
				row.Claim, record.RunEntry{Entry: row.Entry, Task: row.EntryTask}, fixedNow)
		}
	})
	seedStoredClaim(t, pool, key, key, own, claim.RoleImplementer, "ready", "")
	seedStoredClaim(t, pool, key, key, second, claim.RoleImplementer, "ready", "")
	markGivenEntry(t, pool, own, 4)
	markGivenEntry(t, pool, second, 2)
	if starts := agentStartsOf(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the implementer starts of %s before the pass = %+v, want none: the case's premise", key, starts)
	}

	admission := newAdmission(t, 1, nil)
	applyMirrored(t, pool, admission, "observe", intake.DispatchIssue{Key: "LEGION-9", Seq: 5, Type: "issue.updated", Status: "backlog",
		Title: "someone else's", Rank: "Z", ResolvedRepo: "acme/widgets"}, workflow.New(record.NewStore(), workflow.Config{Project: testProject,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core))

	want := []agentStart{{claim: second, planTask: "b", entry: 3}}
	if got := agentStartsOf(t, pool, key, claim.RoleImplementer); !slices.Equal(got, want) {
		t.Fatalf("the entry repair of %s started %+v, want %+v: the second claim of the role, behind its own task's entry, sent that entry on its own task, and no start of the role's own claim, level with its entry",
			key, got, want)
	}
}
