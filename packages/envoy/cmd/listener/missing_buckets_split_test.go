package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

// If this test fails because it is brittle, delete it.
func TestAMissingRoleBucketLeavesTheInterestWatcherInEveryCheck(t *testing.T) {
	client := setupTestNATS(t)
	rig := startReceiverRigOnHeldLeaseClock(t, client.Conn.ConnectedUrl(), "split-caches", "pod-a",
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subscribeRoleLane(t, client)
	registry, conn := openInterestRegistryAlone(t, client)
	endInterestWatcherWhileConnected(t, client, registry, conn)
	if err := client.JS().DeleteKeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("delete the interest bucket: %v", err)
	}
	interestConfig, _ := bus.CopiedBucketConfig(bus.InterestBucket, 1)
	if _, err := client.JS().CreateKeyValue(&interestConfig); err != nil {
		t.Fatalf("create the interest bucket again: %v", err)
	}
	if err := client.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	missing := &missingBuckets{}
	checkCopiedBuckets(context.Background(), logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{}), client.JS(), []string{bus.InterestBucket, bus.RoleClaimBucket}, missing)
	if names := missing.list(); len(names) != 1 || names[0] != bus.RoleClaimBucket {
		t.Fatalf("control: missing = %v, want [%s] alone", names, bus.RoleClaimBucket)
	}

	caches := listenerCaches(registry, nil, nil, missing)
	caches = caches[:len(caches)-1]
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, roleLane: client, receiver: rig.receiver, caches: caches})
	recorder := httptest.NewRecorder()
	healthzHandler(&state, missing, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var body map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(body["error"].(string), "interest KV watcher") {
		t.Fatalf("/healthz with the interest watcher dead and only the role bucket missing = %d %v, want 503 naming the interest KV watcher", recorder.Code, body)
	}

	if err := rewatchListenerKVWatchers(context.Background(), client.Conn, caches); err != nil {
		t.Fatalf("rewatch with only the role bucket missing: %v", err)
	}
	interests, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	row, err := json.Marshal(store.Interest{SessionID: "ses_after_split", MachineID: "m1", Topics: []string{"notifications.split"}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := interests.Put("ses_after_split", row); err != nil {
		t.Fatalf("write an interest after the rewatch: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(registry.Match("m1", "notifications.split")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the interest copy never took an interest written after a rewatch with only the role bucket missing")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
