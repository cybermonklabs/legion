package issuekit

import (
	"context"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// admissionDeadlockAttempts bounds the runs of a checked admission write (check_admission) that
// Postgres ends as a deadlock (40P01). The write takes its blockers' owner locks beside its own,
// in the one lock order and after the lock of its issue's tree, as every issue write takes them, so no
// cycle among this package's writers is known; a cycle with another holder rolls the whole
// transaction back, and the write runs again from its start.
const admissionDeadlockAttempts = 5

func (s *Server) writeIssueAttemptOrDeadlockRetry(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	for attempt := 1; ; attempt++ {
		written, err := s.writeIssueAttempt(ctx, call)
		if err == nil || !call.Fields.CheckAdmission || attempt == admissionDeadlockAttempts ||
			!store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			return written, err
		}
	}
}
