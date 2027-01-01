//go:build testhooks

package apitest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequestKeysNaming(t *testing.T, database *store.Store, keys ...string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select idempotency_key, string_agg(row_to_json(k)::text, E'\n' order by login)
		from request_keys k where idempotency_key = any($1) group by idempotency_key`, keys)
	if err != nil {
		t.Fatalf("read the request_keys rows naming %q: %v", keys, err)
	}
	named := map[string]string{}
	var key, held string
	if _, err := pgx.ForEachRow(rows, []any{&key, &held}, func() error {
		named[key] = held
		return nil
	}); err != nil {
		t.Fatalf("read the request_keys rows naming %q: %v", keys, err)
	}
	return named
}
