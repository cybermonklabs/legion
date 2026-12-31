package oauthstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// EndedRight is a right that was revoked: a token by its request id, a credential or a binding by its own.
type EndedRight struct {
	Number              int64
	Kind, Record, Cause string
}

// EndedRights answers each revoked right whose connections no copy of the broker has asked yet to be cut
// (EndedRightsWritten).
func (s *Store) EndedRights(ctx context.Context) ([]EndedRight, error) {
	rows, err := s.pool.Query(ctx, `select number, kind, record, cause from ended_rights order by number`)
	if err != nil {
		return nil, fmt.Errorf("read the revoked rights: %w", err)
	}
	rights, err := pgx.CollectRows(rows, pgx.RowToStructByPos[EndedRight])
	if err != nil {
		return nil, fmt.Errorf("read the revoked rights: %w", err)
	}
	return rights, nil
}

// EndedRightsWritten forgets the revoked rights of numbers, once the end of each stands in the login's
// database.
func (s *Store) EndedRightsWritten(ctx context.Context, numbers []int64) error {
	if _, err := s.pool.Exec(ctx, `delete from ended_rights where number = any($1)`, numbers); err != nil {
		return fmt.Errorf("forget the revoked rights: %w", err)
	}
	return nil
}
