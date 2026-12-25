package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	reviveRoot  = "LEGION-208"
	reviveChild = "LEGION-209"
)

func reviveIssue(key string, at phase.Phase, status string) record.Issue {
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: reviveRoot,
		Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: status, Rank: "V"}
	if key != reviveRoot {
		issue.Parent = new(reviveRoot)
	}
	return issue
}

func seedReviveTree(t *testing.T, pool *pgxpool.Pool, rootAt phase.Phase) {
	t.Helper()
	seedAt(t, pool, reviveIssue(reviveRoot, rootAt, PhaseStatus(rootAt)), rootAt)
	seedGate(t, pool, record.DesignGate{Issue: reviveRoot, ArtifactID: gateDoc, LatestVersion: 1, ApprovedVersion: new(1)})
	seedSlot(t, pool, record.Slot{Issue: reviveRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
}

func seedRoleClaim(t *testing.T, pool *pgxpool.Pool, token claim.Token, issue string, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource) {
	t.Helper()
	session := "ses-" + string(role)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, 'legion', $2, $3, $4, 1, $5, $6, $7, 0, 0, 0, 0, $8)`,
		string(token), reviveRoot, issue, string(role), session, "/sessions/"+session+".jsonl", string(state), string(by)); err != nil {
		t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
}

func seedIssuesArchitect(t *testing.T, pool *pgxpool.Pool, issue string, state supervise.ClaimState, by supervise.SuspendSource) {
	t.Helper()
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of %s: %v", issue, err)
	}
	seedRoleClaim(t, pool, token, issue, claim.RoleArchitect, state, by)
}

func architectStartsOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, issue, "start") {
		if start.Role == claim.RoleArchitect {
			starts = append(starts, start)
		}
	}
	return starts
}

func plainArchitectStart(generation uint64) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: reviveRoot, Role: claim.RoleArchitect, Generation: generation}
}

type reviveMove struct {
	name     string
	from, to phase.Phase
	seed     func(t *testing.T, pool *pgxpool.Pool, key string)
	apply    func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
}

var plannerCompletes = reviveMove{
	name: "the planner's completion", from: phase.Planning, to: phase.Implementing,
	seed: func(t *testing.T, pool *pgxpool.Pool, key string) {
		t.Helper()
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RolePlanner, Claim: wakeTokenOf(t, key, claim.RolePlanner)})
	},
	apply: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		if result := complete(t, pool, engine, "planned-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RolePlanner,
			Claim: wakeTokenOf(t, key, claim.RolePlanner), Summary: "the plan", HandoffRecord: "plan-" + key, HandoffVersion: 1}); result.Refusal != nil {
			t.Fatalf("the planner's completion of %s = %+v, want it recorded", key, result.Refusal)
		}
	},
}

func (move reviveMove) moved(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	move.apply(t, pool, engine, key)
	if got := phaseOf(t, pool, key); got != move.to {
		t.Fatalf("%s left %s in %s, want %s", move.name, key, got, move.to)
	}
}
