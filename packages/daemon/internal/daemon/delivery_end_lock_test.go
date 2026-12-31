package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type admitBehindTheFactLock struct {
	supervise.Store
	daemon    *store.Store
	admitting chan struct{}
}

func (s *admitBehindTheFactLock) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	close(s.admitting)
	admitted, err := s.daemon.AdmitClaim(ctx, c)
	if err != nil {
		return supervise.Claim{}, err
	}
	_, err = s.Store.PutClaim(ctx, admitted)
	return admitted, err
}

type endEntered struct {
	record.Store
	row     int64
	entered func(ctx context.Context, tx pgx.Tx)
}

func (s *endEntered) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if entered := s.entered; entered != nil && id == s.row {
		s.entered = nil
		entered(ctx, tx)
	}
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}
