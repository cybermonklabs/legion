package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// QueueStoppedSteps sets how the write that lifts an architect's stop queues again the start of the step that the stop
// cancelled (workflow.Engine.ArchitectStoppedEntry). A start that waits for the agent when a person stops it ends
// without acting, and by the lift nothing stored says that it was there but the step the agent was not given.
func (s *Store) QueueStoppedSteps(queue func(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) error) {
	s.stoppedSteps.Store(&queue)
}

func (s *Store) stoppedStepsOf(token claim.Token) *func(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) error {
	if _, agent, ok := token.Cut(); !ok || agent != claim.Agent(claim.RoleArchitect) {
		return nil
	}
	return s.stoppedSteps.Load()
}
