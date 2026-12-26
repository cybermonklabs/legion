package storetest

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var testLeaseCallers atomic.Uint64

func Leases(t testing.TB, pool *store.Pool) *store.LeasePool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.For(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

func RawLeases(t testing.TB, pool *store.Pool) *pgxpool.Pool {
	t.Helper()
	callers, name := leaseCaller(t, pool)
	leases, err := callers.ForAll(name)
	if err != nil {
		t.Fatalf("reserve a connection of the lease pool: %v", err)
	}
	return leases
}

func leaseCaller(t testing.TB, pool *store.Pool) (*store.LeaseCallers, string) {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	return callers, t.Name() + " " + strconv.FormatUint(testLeaseCallers.Add(1), 10)
}
