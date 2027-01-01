//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func DetachedWorkRuns(srv *api.ServerForTest) bool {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return api.ServerDetachedForTest(srv).WaitContext(ended) != nil
}

func LapseRequestKeyLease(t *testing.T, rig *KeyedRig, key string) {
	t.Helper()
	SetRequestKeyLeaseAge(t, rig, key, contracts.IdempotencyLease+time.Second)
}

func SetRequestKeyLeaseAge(t *testing.T, rig *KeyedRig, key string, age time.Duration) {
	t.Helper()
	if age < 0 {
		t.Fatalf("set the age of the lease for %s: %v would stage it ahead of the database's now()", key, age)
	}
	tag, err := rig.Database.Pool.Exec(testwait.Context(t), `
		update request_keys set leased_at = now() - make_interval(secs => $2)
		where login = 'alice' and idempotency_key = $1 and leased_at is not null`, key, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the age of the lease for %s: %v (%d rows)", key, err, tag.RowsAffected())
	}
}
