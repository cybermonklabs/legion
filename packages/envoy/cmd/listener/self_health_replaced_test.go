package main

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACacheLeftOnAReplacedConnectionIsStillRebuiltBySelfHealth(t *testing.T) {
	t.Parallel()
	failed := make(chan struct{}, 1)
	rig := newListRig(t, listRigOptions{hookCaches: func(caches []listenerCache) []listenerCache {
		unread := make([]listenerCache, len(caches))
		for i, c := range caches {
			unread[i] = listenerCache{name: c.name, cache: unreadRewatch{kvCache: c.cache, failed: failed}}
		}
		return unread
	}})
	ids := []string{"ses_replaced_a", "ses_replaced_b"}
	rig.seed(t, ids...)
	old := rig.client.Connection()
	old.Close()
	rig.awaitDisconnect(t)
	testwait.Receive(t, "the reconnect hook to run its refused Rewatch on the client's new connection", failed)
	if conn := rig.client.Connection(); conn == old || !rig.client.Connected() {
		t.Fatal("the reconnect hook ran with the client not yet on a new connection; the row needs the caches left on the closed one")
	}
	var probeErr error
	testwait.Until(t, "the self-health probe to fail", func() (string, bool) {
		probeErr = checkSelfHealth(rig.caches, nil, nil, nil)
		return fmt.Sprint(probeErr), probeErr != nil
	})
	if !errors.Is(probeErr, bus.ErrRequestLostWithConnection) || errors.Is(probeErr, natsgo.ErrConnectionClosed) {
		t.Fatalf("the probe of a cache left on the closed connection answered %v, want the loss and not nats.ErrConnectionClosed", probeErr)
	}
	if !isUnrecoverableSelfHealthFailure(probeErr, rig.client, rig.caches) {
		t.Fatalf("the monitor reads %v, a cache left on the replaced connection, as transient, want a rebuild", probeErr)
	}
	monitorUntilRecovered(t, "the caches the reconnect left on the closed connection",
		func() error { return checkSelfHealth(rig.caches, nil, nil, nil) },
		func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, rig.caches) },
		rig.client.Connected,
		func() error {
			return rebuildListenerDependencies(testwait.Context(t), rig.client, rig.caches, nil, "", nil, nil, nil)
		},
	)
	rig.awaitServed(t, "both lists once the monitor moved the caches to the client's connection")
	rig.assertLists(t, ids)
}
