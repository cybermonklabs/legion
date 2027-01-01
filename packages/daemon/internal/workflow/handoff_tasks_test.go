package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedTaskPRs(t *testing.T, pool *pgxpool.Pool, key string, tasks ...string) {
	t.Helper()
	records := record.NewStore()
	branches := make([]string, len(tasks))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for i, task := range tasks {
			branch, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, key, 1, task))
			if err != nil {
				return err
			}
			branches[i] = branch
		}
		return nil
	})
	for i, task := range tasks {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 44 + i,
			Branch: branches[i], HeadSHA: "head-" + task, Failing: []string{}})
	}
}

func completedBy(t *testing.T, key string, role claim.Role, agent claim.Agent, task, verdict string) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: agentClaim(t, key, agent), Task: task,
		Summary: "done", Verdict: verdict, Commit: "head-" + task, HandoffRecord: string(agent) + "-" + task, HandoffVersion: 1}
}

func mustRefuse(t *testing.T, what string, result intake.Result, code, message string) {
	t.Helper()
	if result.Duplicate || result.Unspent || result.Refusal == nil || result.Refusal.Code != code || result.Refusal.Message != message {
		t.Fatalf("%s = %+v (refusal %+v), want spent refusal %s %q", what, result, result.Refusal, code, message)
	}
}
