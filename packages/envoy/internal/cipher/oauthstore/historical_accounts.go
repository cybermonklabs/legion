package oauthstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// HistoricalPrincipals pages the retained directory without rescanning the immutable log.
// The numeric cursor avoids a btree key-size limit on a stored principal's text.
func (s *Store) HistoricalPrincipals(ctx context.Context, after int64) (principals []string, next int64, complete bool, err error) {
	rows, err := s.db(ctx).Query(ctx, `select number,principal from oauth_historical_principals where number>$1 order by number limit $2`, after, oauthwire.MaxNumberedUses+1)
	if err != nil {
		return nil, after, false, err
	}
	type entry struct {
		number    int64
		principal string
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var e entry
		err := row.Scan(&e.number, &e.principal)
		return e, err
	})
	if err != nil {
		return nil, after, false, err
	}
	complete = len(entries) <= oauthwire.MaxNumberedUses
	if !complete {
		entries = entries[:oauthwire.MaxNumberedUses]
	}
	principals, next = make([]string, 0, len(entries)), after
	for _, entry := range entries {
		principals = append(principals, entry.principal)
		next = entry.number
	}
	return principals, next, complete, nil
}
