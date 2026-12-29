package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

func ClaimAgentFromSteps(ctx context.Context, pool TxPool, issue string, token claim.Token) (plan.AgentID, error) {
	agent, err := ReadOnly(ctx, pool, fmt.Sprintf("read the agent the steps of %s give claim %s", issue, token),
		func(ctx context.Context, tx pgx.Tx) (string, error) {
			var agent string
			err := tx.QueryRow(ctx, `select coalesce(claim_agent_from_steps($1, $2), '')`, issue, string(token)).Scan(&agent)
			return agent, err
		})
	return plan.AgentID(agent), err
}
