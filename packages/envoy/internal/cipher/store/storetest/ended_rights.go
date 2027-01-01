package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// EndedRights answers each row of ended_rights as "kind record cause", in the order of their numbers.
func EndedRights(t testing.TB, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(testwait.Context(t), `select concat_ws(' ', kind, record, cause) from ended_rights order by number`)
	if err != nil {
		t.Fatalf("read the ended rights: %v", err)
	}
	rights, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the ended rights: %v", err)
	}
	return rights
}
