package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// coderEngine is deploymentEngine under a deployment that also defines coder, a role of the type
// implementation.
func coderEngine() *Engine {
	engine := deploymentEngine()
	engine.cfg.Deployment.Roles["coder"] = plan.RoleDef{Name: "coder", Type: plan.TypeImplementation}
	return engine
}

// standingSteps is the role of each step of words.
func standingSteps(words []string) []claim.Role {
	roles := make([]claim.Role, len(words))
	for i, word := range words {
		role, _, _ := strings.Cut(word, ":")
		roles[i] = claim.Role(role)
	}
	return roles
}

// childStandsAt is LEGION-209, a child of the tree root LEGION-208, standing in at at step place
// of the plan whose steps are words, with the type of each role in types stored for it
// (seedStepsAt), with each step's phases row naming the claim rows gives its place (rows[0] for
// step 1, and so on), and its pull request #43 open at head-43.
func childStandsAt(t *testing.T, at phase.Phase, place int, types map[string]string, words []string, rows []claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "LEGION-209", Parent: new("LEGION-208"), Phase: at, Generation: 4,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedStepsAt(t, pool, "LEGION-209", 4, place, types, words...)
	for i, role := range standingSteps(words) {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: role, Claim: rows[i], StepTask: "a", StepPlace: i + 1, Entry: 1})
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-43", Failing: []string{}})
	return pool
}

// catchUpNames is what treeCatchUp computes for key's catch-up now: the issues in accepting whose
// acceptance waits for the owner, and the owner's own place of its own issue outside accepting, ""
// where it has none.
func catchUpNames(t *testing.T, pool *pgxpool.Pool, key string) ([]string, string) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	var awaiting []string
	var ownStep string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		_, awaiting, ownStep, _, err = treeCatchUp(t.Context(), tx, record.NewStore(), nil, issue)
		return err
	})
	return awaiting, ownStep
}
