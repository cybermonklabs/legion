//go:build unix

package envoybus_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestACheckOfThePresenceSeesARightThatComesLater(t *testing.T) {
	t.Parallel()
	const without = "system:serviceaccount:example:daemon"
	const dispatch = "system:serviceaccount:example:dispatch"
	var granted atomic.Bool
	now := time.Now().Truncate(time.Second)
	hub := testnatscallout.Start(t, "daemon/-/*="+without+" dispatch/"+dispatchIdentity+"/*="+dispatch,
		func(context.Context, string) (string, bool, time.Time, time.Time, error) {
			account := without
			if granted.Load() {
				account = dispatch
			}
			return account, false, now, now.Add(50 * time.Minute), nil
		})
	admin := hub.Admin(t)
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.PresenceBucket})
	_, err := presence.Write(testwait.Context(t), admin, "ses_present", native.Presence{
		SessionID: "ses_present", ClientInstanceID: "process-1", Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "example-host", Dir: "/work", Title: "present", Capabilities: []string{},
	})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "service.token")
	require.NoError(t, os.WriteFile(file, []byte("test-service-token"), 0o600))
	link := testnats.StartProxy(t, hub.URL())
	client, err := envoybus.ConnectDispatchSessions(t.Name(), []string{link.URL()}, roomEnvironment(file), "_INBOX.presence-check", dispatchIdentity)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	require.NoError(t, client.AwaitReplies(testwait.Context(t)))
	state, words := client.PresenceState()
	require.Equal(t, envoybus.RepliesPending, state)
	require.Empty(t, words)
	require.False(t, client.PresenceWasConfirmed())
	granted.Store(true)
	var unavailable *envoybus.ErrUnavailable
	var refused *presence.Refused
	// The server names a missing right only at the end of the read, so a refused read lasts its whole limit.
	untilRefused := func(read func(context.Context) error) {
		t.Helper()
		testwait.Eventually(t, "a presence read to end with the server's refusal", func() bool {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
			defer cancel()
			err := read(ctx)
			require.ErrorAs(t, err, &unavailable)
			return errors.As(err, &refused)
		})
	}
	untilRefused(client.CheckPresence)
	state, words = client.PresenceState()
	require.Equal(t, envoybus.RepliesRefused, state)
	require.NotEmpty(t, words)
	require.False(t, client.PresenceWasConfirmed())
	require.NoError(t, client.CheckPresence(testwait.Context(t)), "the reopened connection must receive Dispatch's current rights")
	state, words = client.PresenceState()
	require.Equal(t, envoybus.RepliesConfirmed, state)
	require.Empty(t, words)
	require.True(t, client.PresenceWasConfirmed())
	connections := len(hub.Tokens())
	require.NoError(t, client.CheckPresence(testwait.Context(t)))
	require.Len(t, hub.Tokens(), connections, "a successful check must not reopen the connection")

	link.FreezeServerReplies()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
	err = client.CheckPresence(ctx)
	cancel()
	link.Restore()
	require.ErrorAs(t, err, &unavailable)
	require.NotErrorAs(t, err, &refused)
	state, words = client.PresenceState()
	require.Equal(t, envoybus.RepliesConfirmed, state)
	require.Empty(t, words)
	require.NoError(t, client.CheckPresence(testwait.Context(t)))
	require.Len(t, hub.Tokens(), connections, "an outage must not reopen a connection")

	granted.Store(false)
	link.Cut()
	link.Restore()
	testwait.Eventually(t, "the reconnect to take the withdrawn grant", func() bool { return len(hub.Tokens()) > connections })
	untilRefused(func(ctx context.Context) error {
		_, err := client.Present(ctx, []string{"ses_present"})
		return err
	})
	state, words = client.PresenceState()
	require.Equal(t, envoybus.RepliesRefused, state)
	require.NotEmpty(t, words)
	require.True(t, client.PresenceWasConfirmed(), "a later refusal cannot erase a confirmed read")
}

func TestDispatchReadsTheReadServicesRecordAndADamagedOneIsNoMissingRight(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch(dispatchIdentity, natslayout.StoreAccountWords())
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny}, Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	bucket := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: native.PresenceBucket})
	client := connectSessions(t, hub.URL(), seed)
	missing, err := client.ReadServiceRecord(testwait.Context(t))
	require.NoError(t, err)
	require.False(t, missing.AbsenceKnown(time.Now()))

	_, err = presence.WriteServiceRecord(testwait.Context(t), admin, native.ReadServiceKey, presence.ServiceRecord{
		Since: time.Now().Add(-time.Hour), StoredAt: time.Now(),
	})
	require.NoError(t, err)
	stored, err := client.ReadServiceRecord(testwait.Context(t))
	require.NoError(t, err)
	require.True(t, stored.AbsenceKnown(time.Now()), "the record is %+v", stored)

	_, err = client.Present(testwait.Context(t), []string{"ses_absent"})
	require.NoError(t, err)
	_, err = bucket.Put(native.ReadServiceKey, []byte("not a record"))
	require.NoError(t, err)
	_, err = client.ReadServiceRecord(testwait.Context(t))
	var unavailable *envoybus.ErrUnavailable
	require.ErrorAs(t, err, &unavailable)
	state, words := client.PresenceState()
	require.Equal(t, envoybus.RepliesConfirmed, state, words)
}
