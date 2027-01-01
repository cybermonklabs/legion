package issuekit

import (
	"context"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueWriteDeadlockAttempts bounds the runs of a write of an issue that Postgres ends as a deadlock. A dependency write that
// checks no admission runs once: its caller is told to send it again (RefuseWriteConflict).
const issueWriteDeadlockAttempts = 5

func (s *Server) writeIssueAttemptOrDeadlockRetry(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	for attempt := 1; ; attempt++ {
		written, err := s.writeIssueAttempt(ctx, call)
		if err == nil || attempt == issueWriteDeadlockAttempts || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) ||
			core.IsDependencyWrite(ctx) && !call.Fields.CheckAdmission {
			return written, err
		}
	}
}
