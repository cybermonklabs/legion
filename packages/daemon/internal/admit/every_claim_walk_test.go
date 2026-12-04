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
// back (startMidPhaseMembers over everyClaim/claimTargets): a start names the second claim. The
// row's control narrows that walk's read of the claim to the role's own token.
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

// memberStartNamesClaim is whether a `start` row queued for member names want, the claim it starts
// (record.SuperviseRequest.ClaimOf, as the executor reads it).
func memberStartNamesClaim(t *testing.T, pool *pgxpool.Pool, member string, want claim.Token) bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'`, member)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", member, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil || req.Op != "start" {
			continue
		}
		token, err := req.ClaimOf("legion", member)
		if err == nil && token == want {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox of %s: %v", member, err)
	}
	return found
}

// admissionStartsSecondClaim seeds a re-admitted tree's member in implementing whose implementer
// role holds two stored claims — the role's own, the step's worker, and a keyed agent's — and checks
// that the promotion starts the second claim (startMidPhaseMembers brings back every stored claim of
// the member). A read narrowed to the role's own token would start it in no row, and the keyed
// agent's session would never come back.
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
	putThreeTasks(t, pool, member)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		putClaimRow(t, pool, rmRoot, member, role, 1, "suspended")
	}
	second, err := claim.AgentToken("legion", member, claim.Agent(string(claim.RoleImplementer)+"-2"))
	if err != nil {
		t.Fatalf("second-agent token of %s: %v", member, err)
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
	if !memberStartNamesClaim(t, pool, member, second) {
		t.Fatalf("no start of %s names the second claim %s: the promotion must bring back every claim of the role", member, second)
	}
}
