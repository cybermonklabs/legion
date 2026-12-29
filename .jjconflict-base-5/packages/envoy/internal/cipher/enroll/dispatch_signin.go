package enroll

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const DispatchSignInsActor = "broker:revoke-dispatch-signins"

func (s *Service) RevokeDispatchSignIns(ctx context.Context) (int, error) {
	rows, err := s.Store.Pool.Query(ctx, `select id::text from launcher_credentials
		where dispatch_scopes is not null and revoked_at is null order by id`)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	ended := 0
	for _, id := range ids {
		done, err := s.revokeDispatchSignIn(ctx, id)
		if err != nil {
			return ended, err
		}
		if done {
			ended++
		}
	}
	return ended, nil
}

func (s *Service) revokeDispatchSignIn(ctx context.Context, id string) (bool, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	ended, err := s.endLiveCredential(ctx, tx, id, DispatchSignInsActor, "the broker revoked every Dispatch sign-in")
	if err != nil || !ended {
		return false, err
	}
	return true, tx.Commit(ctx)
}
