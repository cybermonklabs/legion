package core

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheRefusalOfADeadlockHoldsPostgreSQLsError(t *testing.T) {
	t.Parallel()
	server := &Server{Deps: Deps{TreeLocks: TreeLockSeries{Conflicts: metrics.New().NewFixedCounter("conflicts", "The refused writes.")}}}
	ended := fmt.Errorf("record the event: %w", &pgconn.PgError{Code: pgerrcode.DeadlockDetected, Message: "deadlock detected"})
	write := MarkDependencyWrites(t.Context())
	MarkDependencyWrite(write)

	err := server.RefuseWriteConflict(write, ended)
	if refusal, ok := errors.AsType[*apicode.Refused](err); !ok || refusal.Code != apicode.WriteConflict || refusal.RetryAfter != 1 {
		t.Errorf("the deadlock of a dependency write became %#v, want WRITE_CONFLICT with a Retry-After of 1", err)
	}
	if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		t.Errorf("the refusal %#v lost PostgreSQL's error", err)
	}
	if again := server.RefuseWriteConflict(write, err); again != err {
		t.Errorf("the refusal became another one: %#v", again)
	}
	if other := server.RefuseWriteConflict(t.Context(), ended); other != ended {
		t.Errorf("the deadlock of a write outside the wait graph became %#v", other)
	}
}
