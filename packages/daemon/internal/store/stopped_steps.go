package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// QueueStoppedSteps sets what the write that lifts the stop of an issue's agent queues again. For an architect it is the
// start of the step that the stop cancelled (workflow.Engine.ArchitectStoppedEntry): a start that waits for the agent when
// a person stops it ends without acting, and by the lift nothing stored says that it was there but the step the agent was
// not given. For another role it is the word of a wait that came to its end under the stop (workflow.Engine.EndStoppedWait).
func (s *Store) QueueStoppedSteps(queue func(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) error) {
	s.stoppedSteps.Store(&queue)
}
