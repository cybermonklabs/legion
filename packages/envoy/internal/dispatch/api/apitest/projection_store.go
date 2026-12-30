//go:build testhooks

package apitest

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
