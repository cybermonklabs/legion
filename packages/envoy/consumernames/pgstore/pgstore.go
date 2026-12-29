package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

const table = consumernames.IntakeConsumersTable

const undefinedTable = "42P01"

type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Store struct {
	db     Querier
	family string
}

func New(family string, db Querier) (*Store, error) {
	if err := consumernames.CheckStoreFamily(family); err != nil {
		return nil, err
	}
	return &Store{db: db, family: family}, nil
}

func (s *Store) State(ctx context.Context) (consumernames.StoreState, error) {
	key := consumernames.PGSentinelKey(s.family)
	data, revision, err := s.row(ctx, key)
	if errors.Is(err, consumernames.ErrNoRecord) {
		return consumernames.StoreState{}, fmt.Errorf("%w: %s holds no %s row", consumernames.ErrNoSentinel, table, key)
	}
	if err != nil {
		return consumernames.StoreState{}, err
	}
	state, err := consumernames.DecodeSentinel(key, s.family, data)
	if err != nil {
		return consumernames.StoreState{}, fmt.Errorf("consumer names: %s's %s row at revision %d: %w", table, key, revision, err)
	}
	return state, nil
}

func (s *Store) Read(ctx context.Context, logical string) (consumernames.Record, uint64, error) {
	key := consumernames.PGKey(s.family, logical)
	data, revision, err := s.row(ctx, key)
	if err != nil {
		return consumernames.Record{}, 0, err
	}
	record, err := consumernames.DecodeRecord(key, data)
	if err != nil {
		return consumernames.Record{}, 0, fmt.Errorf("consumer names: %s's row of %s at revision %d: %w", key, table, revision, err)
	}
	return record, revision, nil
}

func (s *Store) Write(ctx context.Context, logical string, record consumernames.Record, revision uint64) (uint64, error) {
	record.Key = consumernames.PGKey(s.family, logical)
	data, err := consumernames.EncodeRecord(record)
	if err != nil {
		return 0, err
	}
	return s.put(ctx, record.Key, data, revision)
}

func (s *Store) WriteSentinel(ctx context.Context, state consumernames.StoreState, revision uint64) (uint64, error) {
	key := consumernames.PGSentinelKey(s.family)
	data, err := consumernames.EncodeSentinel(state, key, s.family)
	if err != nil {
		return 0, fmt.Errorf("consumer names: %s's %s row: %w", table, key, err)
	}
	return s.put(ctx, key, data, revision)
}

type Rows interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *Store) List(ctx context.Context) (map[string]consumernames.Record, error) {
	db, ok := s.db.(Rows)
	if !ok {
		return nil, fmt.Errorf("consumer names: %T cannot list %s", s.db, table)
	}
	prefix := consumernames.PGKey(s.family, "")
	every := "every logical name of " + s.family
	rows, err := db.Query(ctx, `select logical, record from `+table+` where left(logical, length($1)) = $1 order by logical`, prefix)
	if err != nil {
		return nil, s.failed("list", every, err)
	}
	defer rows.Close()
	records := map[string]consumernames.Record{}
	for rows.Next() {
		var key string
		var data []byte
		if err := rows.Scan(&key, &data); err != nil {
			return nil, s.failed("list", every, err)
		}
		record, err := consumernames.DecodeRecord(key, data)
		if err != nil {
			return nil, fmt.Errorf("consumer names: %s's row of %s: %w", key, table, err)
		}
		records[strings.TrimPrefix(key, prefix)] = record
	}
	if err := rows.Err(); err != nil {
		return nil, s.failed("list", every, err)
	}
	return records, nil
}

func (s *Store) row(ctx context.Context, key string) ([]byte, uint64, error) {
	var data []byte
	var revision int64
	err := s.db.QueryRow(ctx, `select record, revision from `+table+` where logical = $1`, key).Scan(&data, &revision)
	if err != nil {
		return nil, 0, s.failed("read", key, err)
	}
	return data, uint64(revision), nil
}

func (s *Store) put(ctx context.Context, key string, data []byte, revision uint64) (uint64, error) {
	var next int64
	var err error
	if revision == 0 {
		err = s.db.QueryRow(ctx, `insert into `+table+` (logical, record, revision) values ($1, $2, 1)
			on conflict (logical) do nothing returning revision`, key, data).Scan(&next)
	} else {
		err = s.db.QueryRow(ctx, `update `+table+` set record = $2, revision = revision + 1
			where logical = $1 and revision = $3 returning revision`, key, data, int64(revision)).Scan(&next)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s's row of %s is not at revision %d", consumernames.ErrConflict, key, table, revision)
	}
	if err != nil {
		return 0, s.failed("write", key, err)
	}
	return uint64(next), nil
}

func (s *Store) failed(doing, key string, err error) error {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return consumernames.ErrNoRecord
	case errors.As(err, &pg) && pg.Code == undefinedTable:
		return fmt.Errorf("%w: %s (%w)", consumernames.ErrNoStore, table, err)
	}
	return fmt.Errorf("consumer names: %s %s's row of %s: %w", doing, key, table, err)
}
