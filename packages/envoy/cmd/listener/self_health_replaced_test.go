package main

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A cache the reconnect hook left on a connection its client replaced, its Rewatch refused, reads
// its bucket's stream through a handle whose call answers the loss (bus.ErrRequestLostWithConnection,
// unsent) rather than nats.ErrConnectionClosed, which isUnrecoverableSelfHealthFailure names. The
// self-health monitor still rebuilds it: the close ran the disconnect hooks, so the copy needs a
// read (kvwatch.Watcher.NeedsRead), which the predicate reads of every cache whatever error the
// probe returned, and the rebuild moves the caches to the client's connection, where the lists
// answer again.
//
// The control is isUnrecoverableSelfHealthFailure without its read of each cache's WatchErr and
// NeedsRead: the probe's loss is then no failure it rebuilds for, and the row fails at that check.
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
		probeErr = checkSelfHealth(rig.caches, nil, nil)
		return fmt.Sprint(probeErr), probeErr != nil
	})
	if !errors.Is(probeErr, bus.ErrRequestLostWithConnection) || errors.Is(probeErr, natsgo.ErrConnectionClosed) {
		t.Fatalf("the probe of a cache left on the closed connection answered %v, want the loss and not nats.ErrConnectionClosed", probeErr)
	}
	if !isUnrecoverableSelfHealthFailure(probeErr, rig.client, rig.caches) {
		t.Fatalf("the monitor reads %v, a cache left on the replaced connection, as transient, want a rebuild", probeErr)
	}
	monitorUntilRecovered(t, "the caches the reconnect left on the closed connection",
		func() error { return checkSelfHealth(rig.caches, nil, nil) },
		func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, rig.caches) },
		rig.client.Connected,
		func() error {
			return rebuildListenerDependencies(testwait.Context(t), rig.client, rig.caches, nil, "", nil, nil, nil)
		},
	)
	rig.awaitServed(t, "both lists once the monitor moved the caches to the client's connection")
	rig.assertLists(t, ids)
}
