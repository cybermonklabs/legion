package issuekit

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CloseSampleAge is how old GitHub's answer about an exact branch may be when a close holds its last
// lock, and how long a close goes on after its first try that found no free connection of the pool.
const CloseSampleAge = 2 * time.Second

// CloseConnectionRetryDelay is the pause of a close between two tries that find no free connection.
const CloseConnectionRetryDelay = 100 * time.Millisecond

var errCloseBranchesOld = errors.New("the close waited until its read of an exact branch was too old")

func (s *Server) openWhileBranchesAreFresh(
	ctx context.Context, confirmed time.Time, open func(ctx context.Context, tx pgx.Tx) error,
) (pgx.Tx, error) {
	left := CloseSampleAge - s.Clock().Now().Sub(confirmed)
	if left <= 0 {
		return nil, errCloseBranchesOld
	}
	fresh, stop := s.Clock().WithTimeout(ctx, left)
	defer stop()
	connected := false
	tx, err := s.BeginInTurnAt(store.WithAcquireBound(ctx, fresh), pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) error {
		connected = true
		if err := open(ctx, tx); err != nil {
			return err
		}
		if fresh.Err() != nil {
			return errCloseBranchesOld
		}
		return nil
	})
	old := fresh.Err() != nil && errors.Is(err, context.DeadlineExceeded)
	if errors.Is(err, store.ErrAcquireWait) {
		old = connected
	}
	if err != nil && ctx.Err() == nil && old {
		return nil, errCloseBranchesOld
	}
	return tx, err
}
