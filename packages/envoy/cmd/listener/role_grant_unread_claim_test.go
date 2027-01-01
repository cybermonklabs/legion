package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARoleWhoseClaimTheCopyCouldNotReadIsNotGrantedByTheClaimsAge(t *testing.T) {
	t.Parallel()
	old := store.RoleClaim{HolderSessionID: "ses_holder", ClientInstanceID: "holding-process", ClaimedAt: time.Now().Add(-time.Hour).UnixMilli()}
	value := func(grant string) string {
		claim := old
		claim.GrantID = grant
		encoded, err := json.Marshal(claim)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	damaged := value("damaged")
	conn := kvwatchtest.StartDamagedBucket(t, bus.RoleClaimBucket, damaged,
		[2]string{"whole", value("whole")}, [2]string{"unread", damaged}, [2]string{"last", value("last")})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.InterestBucket, Storage: nats.FileStorage}); err != nil {
		t.Fatalf("create the interest bucket: %v", err)
	}
	registry, err := store.Open(testwait.Context(t), conn, store.WithReplicas(1), store.WithRoleClaimWatch(kvwatch.WithScanIdleTimeout(time.Second)))
	if err != nil {
		t.Fatalf("open the listener's registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches beside the damaged claim: %v", err)
	}
	for role, want := range map[string]roleSupersession{"whole": roleTakenFromHolder, "unread": roleGrantGuarded} {
		if verdict, err := roleOwnSessionVerdict(testwait.Context(t), registry, role, old, "other-process", contracts.SessionLiveWindow); verdict != want {
			t.Errorf("role %s's old claim has the verdict %d (%v), want %d", role, verdict, err, want)
		}
	}
}
