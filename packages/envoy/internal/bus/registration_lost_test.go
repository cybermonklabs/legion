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

// If this test fails because it is brittle, delete it.
func TestARegistrationWriteLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_registration_write_lost"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$KV."+bus.SessionBucket+"."+sessionID)
	client, err := bus.Connect([]string{relay.URL()}, bustest.AnsweredOnTheWallClock(t)...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1), session.WithSessionRequestWait(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)

	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/" + sessionID, Title: sessionID}
	relay.RequireLost(t, client.Connection(), "a registration's write", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := sessions.PutWithin(ctx, sessionID, entry, nil)
		return err
	})

	if _, _, err := sessions.PutWithin(context.Background(), sessionID, entry, nil); err != nil {
		t.Fatalf("the registration again after the reconnect: %v", err)
	}
}

func registeredBehindALeaderReadRelay(t *testing.T, sessionID string) (*testnats.UnansweredRelay, *bus.Client, *session.SessionRegistry, session.SessionEntry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	client, err := bus.Connect([]string{relay.URL()}, bustest.AnsweredOnTheWallClock(t)...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	sessions, err := session.OpenSessionRegistry(ctx, bustest.Fixture(client.Conn), session.WithSessionReplicas(1), session.WithSessionRequestWait(testwait.UntilGiveUp(t)))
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

// If this test fails because it is brittle, delete it.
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

	if _, _, err := sessions.PutWithin(context.Background(), sessionID, entry, nil); err != nil {
		t.Fatalf("the registration again after the reconnect: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionRefreshFromTheLeaderLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refresh_leader_read_lost"
	relay, client, sessions, _ := registeredBehindALeaderReadRelay(t, sessionID)

	relay.RequireLost(t, client.Connection(), "a refresh of a session's record from the leader", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := sessions.RefreshFromLeader(ctx, sessionID)
		return err
	})

	if got, err := sessions.RefreshFromLeader(context.Background(), sessionID); err != nil || got.Title != sessionID {
		t.Fatalf("the refresh again after the reconnect = %+v, %v; want %s's record", got, err, sessionID)
	}
}
