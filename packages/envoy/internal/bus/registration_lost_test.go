package bus_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A session registration's compare-and-set write (session.SessionRegistry.PutWithin, the write
// POST /v1/interests/subscribe makes of the session's entry) whose request reached the socket and
// died with it fails with bus.ErrRequestLostWithConnection at the drop, before any reconnect
// (testnats.UnansweredRelay.RequireLost), rather than waiting out the registration's budget for an
// answer nothing will send. The relay drops the write's JetStream publish to the session's key, so
// nothing stores it, and then cuts the link: nats.go fails no request its connection drops, so
// without the connection watch the write waited out its whole context and the registration
// answered 503 after it.
func TestARegistrationWriteLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_registration_write_lost"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+sessionID)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)

	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + sessionID, Title: sessionID}
	relay.RequireLost(t, client.Connection(), "a registration's write", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := sessions.PutWithin(ctx, sessionID, entry, nil)
		return err
	})

	// The registration made again on the connection that came back is stored.
	if _, _, err := sessions.PutWithin(context.Background(), sessionID, entry, nil); err != nil {
		t.Fatalf("the registration again after the reconnect: %v", err)
	}
}

// registeredBehindALeaderReadRelay connects through a relay that drops the next stream message get
// on the session bucket (the leader read the row times) and cuts the link, opens the session
// registry there, and registers sessionID, returning the relay, the client, the registry and the
// entry. The registry's own first read sends such a get when a record is stored while it reads
// (kvwatch's completeRead reads the newest record of its keys from the leader), and the relay would
// drop that one in place of the row's, so the registry's first read completes before the write: a
// copy that follows its bucket reads no record from the leader.
func registeredBehindALeaderReadRelay(t *testing.T, sessionID string) (*testnats.UnansweredRelay, *bus.Client, *session.SessionRegistry, session.SessionEntry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	ctx := testwait.Context(t)
	sessions, err := session.OpenSessionRegistry(ctx, bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
=======
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCompleteRead(ctx); err != nil {
		t.Fatalf("the session registry's first read: %v", err)
	}
	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + sessionID, Title: sessionID}
	if _, _, err := sessions.PutWithin(ctx, sessionID, entry, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	return relay, client, sessions, entry
}

// A registration write that lost to another write reads the entry again from the bucket stream's
// leader (session's readLatest, a stream message get), and that read, whose request reached the
// socket and died with it, fails with bus.ErrRequestLostWithConnection at the drop, rather than
// holding the registration for its whole budget for an answer nothing will send. The registry's
// copy is held at its own write by stopping its watch, and another write of the entry lands behind
// it, so the registration's first write loses and its next read is the leader's. The relay drops
// that read's request and then cuts the link. Control: with readLatest's leader read made without
// bus.BoundedOn, it waits out the call's context and the row fails.
func TestARegistrationWritesLeaderReadLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_registration_leader_read_lost"
	relay, client, sessions, entry := registeredBehindALeaderReadRelay(t, sessionID)
	sessions.StopWatch()
	bucket, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := bucket.Put(sessionID, []byte(`{"machine_id":"another-listener"}`)); err != nil {
		t.Fatalf("write %s's entry from another listener: %v", sessionID, err)
	}

	relay.RequireLost(t, client.Connection(), "a registration's leader read after a lost write", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := sessions.PutWithin(ctx, sessionID, entry, nil)
		return err
	})

	// The registration made again on the connection that came back is stored.
	if _, _, err := sessions.PutWithin(context.Background(), sessionID, entry, nil); err != nil {
		t.Fatalf("the registration again after the reconnect: %v", err)
	}
}

// A refresh of a session's record from the bucket stream's leader
// (session.SessionRegistry.RefreshFromLeader, the read cmd/listener's delete of a session's
// consumer makes before it deletes) whose request reached the socket and died with it fails with
// bus.ErrRequestLostWithConnection at the drop, as the registration's leader read above does,
// rather than holding its caller for its whole budget for an answer nothing will send. The relay
// drops that read's stream message get and then cuts the link. Control: with the leader read made
// without bus.BoundedOn, it waits out the call's context and the row fails.
func TestASessionRefreshFromTheLeaderLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refresh_leader_read_lost"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	relay, client, sessions, _ := registeredBehindALeaderReadRelay(t, sessionID)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + sessionID, Title: sessionID}
	if err := sessions.PutWithin(t.Context(), sessionID, entry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
=======
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	client, err := bus.Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + sessionID, Title: sessionID}
	if err := sessions.PutWithin(t.Context(), sessionID, entry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

	relay.RequireLost(t, client.Connection(), "a refresh of a session's record from the leader", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := sessions.RefreshFromLeader(ctx, sessionID)
		return err
	})

	// The refresh made again on the connection that came back reads the record.
	if got, err := sessions.RefreshFromLeader(context.Background(), sessionID); err != nil || got.Title != sessionID {
		t.Fatalf("the refresh again after the reconnect = %+v, %v; want %s's record", got, err, sessionID)
	}
}
