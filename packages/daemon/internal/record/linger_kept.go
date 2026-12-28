package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// LingerRetroAgents answers, by issue, the agent of each open retro of a tree that lingers (the
// retros Store.OpenRetrosOfTree reads). A linger keeps these claims at their issues: workflow's
// beginLinger spares them from the end of each member's sessions, and the grant route mints for
// them when the work of their issue has ended.
func LingerRetroAgents(open []RunRetro) map[string][]claim.Token {
	agents := map[string][]claim.Token{}
	for _, retro := range open {
		if retro.Agent != "" && !slices.Contains(agents[retro.Issue], retro.Agent) {
			agents[retro.Issue] = append(agents[retro.Issue], retro.Agent)
		}
	}
	return agents
}

// LingerCheckWorkers answers the worker of each open production check of issue that can run in it
// (ProductionCheck.CanRunIn). A linger of issue's tree keeps these claims: workflow's beginLinger
// spares them, and the grant route mints for them when the work of issue has ended. An open check
// that cannot run in issue, as one of an earlier run, keeps no worker.
func LingerCheckWorkers(ctx context.Context, store Store, tx pgx.Tx, issue Issue) ([]claim.Token, error) {
	checks, err := store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var workers []claim.Token
	for _, check := range checks {
		if !check.CanRunIn(issue) {
			continue
		}
		worker, err := CheckWorker(ctx, store, tx, issue.Key, issue.Project, check)
		if err != nil {
			return nil, err
		}
		if worker != "" && !slices.Contains(workers, worker) {
			workers = append(workers, worker)
		}
	}
	return workers, nil
}
