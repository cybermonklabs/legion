package core

import (
	"context"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueWriteDeadlockAttempts = 5

func (s *Server) writeIssueAttemptOrDeadlockRetry(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	for attempt := 1; ; attempt++ {
		written, err := s.writeIssueAttempt(ctx, call)
		if err == nil || attempt == issueWriteDeadlockAttempts || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			return written, err
		}
	}
}
