//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func ReadRunLease(t *testing.T, w CommandWitness, id string) apitest.RunLease {
	t.Helper()
	var lease apitest.RunLease
	if err := w.Db.Pool.QueryRow(t.Context(), `select state, coalesce(lease_token::text, ''), coalesce(lease_owner, ''),
		coalesce(lease_ends_at, 'epoch'), coalesce(lease_ends_at > clock_timestamp(), false), kills, coalesce(stop_reason, '')
		from going_runs where id = $1::uuid`, id).Scan(&lease.State, &lease.Token, &lease.Owner, &lease.Ends, &lease.Live, &lease.Kills, &lease.Reason); err != nil {
		t.Fatal(err)
	}
	return lease
}

func RunCount(t *testing.T, w CommandWitness, query string, args ...any) int {
	t.Helper()
	var n int
	if err := w.Db.Pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func EndLeases(t *testing.T, w CommandWitness, ids ...string) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "end the leases, as the 30 s term would", `update going_runs set lease_ends_at = clock_timestamp() - interval '1 second'
		where id = any($1::uuid[])`, ids)
}
