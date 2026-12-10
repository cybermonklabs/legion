package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that the walk this package owns
// over an issue's claims reaches a second claim of one role, not the role's own token alone: two
// claims of one issue can hold one role, a numbered agent `…-implementer-2` beside the role's own
// claim, each the claim of the runs it works (record.Run.Claim). The row runs a member's step on a
// second agent's claim beside the role's own stored claim and asserts the walk starts the second
// claim.
//
// This package's row is admission's promotion, which starts every stored claim of a member it brings
// back (startMidPhaseMembers over record.Store.IssueClaims) and the worker of each running step on
// its own claim: workflow.OpenStepWorkers reads each step's worker from the step's open run
// (record.RunWorker), the promotion keeps those owners' tokens out of the generic starts and keys
// their role runs by them (ownerClaims, record.RunKey), and it starts each owner with
// StartPromotedWorker on the owner's step scope (owner.Scope), whose start names the claim of that
// scope's open run. So the second claim that works the step takes the promoted start, and the
// role's own claim one generic start. The row's control narrows OpenStepWorkers' read of the
// worker to the role's own token (claim.NewToken in place of record.RunWorker): the role's own
// claim is then the owner and is kept from the generic starts, the promoted start still names the
// claim of the scope's open run, and the second claim, no owner now, takes a generic start beside
// it, so the second claim takes two starts and the role's own none.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"the promotion starts the second claim of a role it brings back", admissionStartsSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// memberStartRequests is each `start` row queued for member (record.SuperviseRequest with Op start).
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

// startsNaming is each start among starts whose claim is want, the claim it starts
// (record.SuperviseRequest.ClaimOf, as the executor reads it; a row naming none is the role's own).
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

// admissionStartsSecondClaim seeds a re-admitted tree's member in implementing whose implementer
// step a second agent of the role, implementer-2, works — the step's open run is that claim's
// (startRoleStep) — beside the role's own implementer claim and the reviewer's, all suspended
// with the tree. It checks that the promotion gives the second claim the one StartPromotedWorker
// start (ResumeTask) and the role's own claim one generic start (record.Store.IssueClaims brings
// the other stored claims back by their tokens), which names no claim, as every row of a role's own
// claim names none (record.SuperviseClaimNamed), so the role runs read it as that claim's. The
// control reads OpenStepWorkers' worker as the role's own token (claim.NewToken in place of
// record.RunWorker), which makes the role's own claim the owner the promotion keeps from the
// generic starts while StartPromotedWorker's start still names the claim of the step scope's open
// run, so the second claim takes that start and a generic one, two starts, and the role's own none;
// a second control names the generic start by the raw token.
func admissionStartsSecondClaim(t *testing.T) {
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
	// The plan is written first, so the member's seed places it in that plan (seedPut) rather than
	// in the task default it writes for a generation with no plan rows.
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
	// The implementer's step runs on the second claim: the step's open run is that claim's.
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
