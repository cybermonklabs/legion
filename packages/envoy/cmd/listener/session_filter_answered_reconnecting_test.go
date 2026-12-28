package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

//nolint:paralleltest // it sets bus.BeforeAnsweredStateReadForTest, which every bus call in the process that judges an error reads
func TestAFilterWriteTheGrantRefusesWhileNATSReconnectsEndsOnTheFenceAndAsksNoRewrite(t *testing.T) {
	seed, public := testnats.User(t)
	allow := natsgrant.Listener("test-machine").Publish
	grant := testnats.StartNkeyGranted(t, public, allow...)
	hold := testnats.StartHandshakeHold(t, grant.URL)
	credentials := bus.WithEnvironment(testnats.SeedOnly(seed))
	client, err := bus.ConnectOwningStream([]string{grant.URL}, heldClient(t, bus.WithReplicas(1), credentials)...)
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	delivery := "filter-grant-reconnecting-" + t.Name()
	rig := newSessionConsumerRigWithConnections(t, client, grant.URL, hold.URL(),
		[]bus.ConnectOption{credentials}, []bus.ConnectOption{credentials, bus.WithName(delivery)})
	rewrites := newSessionRewrites(rig.harness.sessions, clock.Real(), rig.deps.checkCounters.SessionConsumerRepairRewrites, rig.harness.config.logger)
	rig.deps.consumers.rewrites = rewrites

	const sessionID = "ses_filter_grant_reconnecting"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	const added = "notifications.dispatch.issue.GRANTRECONNECTING.>"
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
		t.Fatalf("store %s on the session's row: %v", added, err)
	}
	sessionCalls := []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".*", "$JS.API.CONSUMER.CREATE." + bus.Stream + ".*.>"}
	grant.Grant(t, slices.DeleteFunc(slices.Clone(allow), func(subject string) bool { return slices.Contains(sessionCalls, subject) })...)

	var selected atomic.Pointer[natsgo.Conn]
	var release atomic.Pointer[func()]
	restore := sync.OnceFunc(bus.BeforeAnsweredStateReadForTest(func(conn *natsgo.Conn, _ error) {
		build, named := strings.CutPrefix(conn.Opts.Name, delivery+" ")
		if conn.Opts.Name != delivery && (!named || build == "" || strings.Contains(build, " ")) || !selected.CompareAndSwap(nil, conn) {
			return
		}
		held := hold.HoldWriteLock(t, conn)
		release.Store(&held)
	}))
	t.Cleanup(restore)
	err = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rig.deps.sessions, sessionID, "the test's write")
	restore()
	conn, held := selected.Load(), release.Load()
	if conn == nil || held == nil {
		t.Fatalf("the filter write answered %v before the bus judged the refused update by its connection's state, so nothing held that connection reconnecting", err)
	}
	t.Logf("the hook selected its own connection %q and held its lock while the bus read its state", conn.Opts.Name)
	(*held)()
	if errors.Is(err, bus.ErrReconnecting) {
		t.Fatalf("the filter write whose update the grant refused while its connection read as reconnecting answered %v, which reads as a wait for NATS (bus.ErrReconnecting), want the fence's own end (%v) alone: the server answered the update", err, errFilterNotWritten)
	}
	if !errors.Is(err, errFilterNotWritten) || errors.Is(err, bus.ErrConsumerNotGranted) {
		t.Fatalf("the filter write whose update the grant refused while its connection read as reconnecting answered %v, want the fence's own end (%v) alone", err, errFilterNotWritten)
	}
	rewrites.mu.Lock()
	_, asked := rewrites.pending[sessionID]
	rewrites.mu.Unlock()
	if asked {
		t.Fatalf("the filter write whose update the grant refused asked a rewrite of %s, want none: the server answered the update", sessionID)
	}
}
