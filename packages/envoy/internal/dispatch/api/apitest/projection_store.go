//go:build testhooks

package apitest

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ErrorBatch struct{ Err error }

func (r ErrorBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.Err }
func (r ErrorBatch) Query() (pgx.Rows, error)         { return nil, r.Err }
func (r ErrorBatch) QueryRow() pgx.Row                { return ErrorRow{r.Err} }
func (r ErrorBatch) Close() error                     { return r.Err }
func (r ErrorBatch) Tx() pgx.Tx                       { return nil }

type ErrorRow struct{ Err error }

func (r ErrorRow) Scan(...any) error { return r.Err }

func ReadStrings(ctx context.Context, q store.Queryer, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var answers []string
	for rows.Next() {
		var answer string
		if err := rows.Scan(&answer); err != nil {
			return nil, err
		}
		answers = append(answers, answer)
	}
	return answers, rows.Err()
}
