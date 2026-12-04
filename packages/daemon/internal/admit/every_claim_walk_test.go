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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that the walk this package owns
// over an issue's claims reaches a second claim of one role, not the role's own token alone: two
// claims of one issue can hold one role (record.WorkerClaim), a keyed agent `…-implementer-2` beside
// the role's own claim. The row stores a member's role's own claim and a second agent's and asserts
// the walk starts the second claim.
//
// This package's row is admission's promotion, which starts every stored claim of a member it brings
// back (startMidPhaseMembers over record.Store.IssueClaims) and the worker of each running step on
// its own claim (StartPromotedWorker over record.WorkerClaim): the second claim that works the step
// takes the promoted start, and the role's own claim one generic start. The row's control narrows
// the walk's read of the worker to the role's own token, which hands the promoted start the role's
// own claim and the generic start the second claim.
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

// putKeyedClaimRow records a claim of key in root's tree at generation in state by its token, the
// durable record that the agent of the token has run, unless the token already has a row.
func putKeyedClaimRow(t *testing.T, pool *pgxpool.Pool, root, key string, token claim.Token, role claim.Role, generation int, state string) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	suspendedBy := ""
	if state == "suspended" {
		suspendedBy = "daemon"
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
			values ($1, $2, $3, $4, $5, $6, 'ses', '/sessions/ses.jsonl', $7, $6, 0, 0, 0, 0, $8) on conflict (token) do nothing`,
			string(token), project, root, key, string(role), generation, state, suspendedBy); err != nil {
			t.Fatalf("seed the keyed claim %s of %s: %v", token, key, err)
		}
	})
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
// step a second agent of the role, implementer-2, works — its phases row names that claim
// (record.WorkerClaim) — beside the role's own implementer claim and the reviewer's, all suspended
// with the tree. It checks that the promotion gives the second claim the one StartPromotedWorker
// start (ResumeTask) and the role's own claim one generic start (record.Store.IssueClaims brings
// the other stored claims back by their tokens), which names no claim, as every row of a role's own
// claim names none (record.SuperviseClaimNamed), so the role runs read it as that claim's. The
// control reads the worker as the role's own token (the owner by role), which hands the promoted
// start the role's own claim and the generic start to the second claim, so the second claim takes
// two starts and the role's own none; a second control names the generic start by the raw token.
func admissionStartsSecondClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	plans := oneTaskPlans{record.NewStore()}
	engine := workflow.New(plans, workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log)
	admission := New(plans, engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-306"
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B6", LastDispatchSeq: 1})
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
	second := keyedToken(t, member, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	roles := record.BuiltinDeployment.Roles
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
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
		// The implementer's phases row names the second claim on the step it runs.
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: member, Role: claim.RoleImplementer, Claim: second,
			StepTask: "a", StepPlace: 1, Entry: 1, EntryTask: "implement", EntryRaisedAt: fixedNow}); err != nil {
			t.Fatalf("seed the implementer's phases row of %s: %v", member, err)
		}
	})
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		putClaimRow(t, pool, rmRoot, member, role, 1, "suspended")
	}
	putKeyedClaimRow(t, pool, rmRoot, member, second, claim.RoleImplementer, 1, "suspended")
	root := issue(t, pool, rmRoot)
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
		t.Fatalf("promote the members of %s: %v", rmRoot, err)
	}
	starts := memberStartRequests(t, pool, member)
	if secondStarts := startsNaming(t, starts, member, second); len(secondStarts) != 1 || !secondStarts[0].ResumeTask {
		t.Fatalf("the second claim %s got starts %+v, want one StartPromotedWorker resume: it works the implementer's step (record.WorkerClaim)", second, secondStarts)
	}
	if ownStarts := startsNaming(t, starts, member, own); len(ownStarts) != 1 || ownStarts[0].ResumeTask || ownStarts[0].Claim != "" {
		t.Fatalf("the implementer's own claim %s got starts %+v, want one generic start that names no claim: the member's other stored claims come back by their tokens (record.Store.IssueClaims), named by record.SuperviseClaimNamed", own, ownStarts)
	}
}
