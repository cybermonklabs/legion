//go:build natslive

package stores

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func storeUsers(t *testing.T) string {
	t.Helper()
	grant := natsgrant.CatchupStore()
	allow, err := jsonobject.Value(grant.Publish)
	require.NoError(t, err)
	deny, err := jsonobject.Value(grant.PublishDeny)
	require.NoError(t, err)
	subscribe, err := jsonobject.Value(grant.Subscribe)
	require.NoError(t, err)
	return fmt.Sprintf("authorization { users: [{user: admin, password: admin}, {user: store, password: store, permissions: {publish: {allow: %s, deny: %s}, subscribe: {allow: %s}}}] }\nno_auth_user: admin\n", allow, deny, subscribe)
}

func createStream(t *testing.T, cluster *testnats.Cluster, config nats.StreamConfig) {
	t.Helper()
	subject := strings.TrimSuffix(config.Subjects[0], ">") + "settled"
	testwait.Until(t, "each member to forget the last stream of "+subject, func() ([]string, bool) {
		without := cluster.WithoutInterest(subject)
		return without, len(without) == len(cluster.Servers)
	})
	cluster.CreateStream(t, config)
	cluster.AwaitStream(t, config.Name, subject)
}

func recordsCluster(t *testing.T) (*testnats.Cluster, *nats.Conn, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartClusterConfig(t, 3, storeUsers(t))
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	config := topology.SessionRecords().Config()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "records-a"}
	createStream(t, cluster, config)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return cluster, admin, js
}

func connectedStore(t *testing.T, url string) *Store {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, "", nats.UserInfo("store", "store"), nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox), nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	store, err := New(oneSet(conn), NewPlaces(), SignIn, new(bus.LeaderAsks))
	require.NoError(t, err)
	return store
}

func TestAnOldRereadDoesNotDenyAHeldWriteThatLandsLater(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	const key = "session.ses_a"
	const subject = recordsSubject + key
	_, err := kvpublish.Update(testnats.Context(t), admin, subject, []byte(`{"v":1,"old":true}`), 0)
	require.NoError(t, err)
	relay := testnats.StartUnansweredRelayOn(t, cluster.URLs()[0], subject)
	store := connectedStore(t, relay.URL())
	at, err := store.ReadRecord(testnats.Context(t), key)
	require.NoError(t, err)
	release := make(chan struct{})
	relay.HoldNext(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	own := []byte(`{"v":1,"operation":"held"}`)
	got, err := store.WriteRecord(ctx, 30*time.Millisecond, at, own, false)
	require.NoError(t, err)
	require.Equal(t, Unknown, got.Operation)
	require.Equal(t, at.Value.Data, got.Current.Value.Data)
	require.Equal(t, 1, relay.Sent())
	close(release)
	testwait.Until(t, "the held real publish to land after its old-value reread", func() (string, bool) {
		value, err := js.GetLastMsg(recordsStream, subject)
		if err != nil {
			return err.Error(), false
		}
		return string(value.Data), string(value.Data) == string(own)
	})
}

func TestAReplacedUnansweredWriteRemainsUnknown(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	const key = "session.ses_a"
	const subject = recordsSubject + key
	_, err := kvpublish.Update(testnats.Context(t), admin, subject, []byte(`{"v":1,"old":true}`), 0)
	require.NoError(t, err)
	hold := testnats.StartReplyHold(t, cluster.URLs()[0])
	store := connectedStore(t, hold.URL())
	at, err := store.ReadRecord(testnats.Context(t), key)
	require.NoError(t, err)
	held := hold.Hold(subject)
	replaced := make(chan error, 1)
	go func() {
		select {
		case <-held.Withheld():
		case <-t.Context().Done():
			replaced <- t.Context().Err()
			return
		}
		landed, err := js.GetLastMsg(recordsStream, subject)
		if err == nil {
			_, err = kvpublish.Update(testnats.Context(t), admin, subject, []byte(`{"v":1,"operation":"competitor"}`), landed.Sequence)
		}
		replaced <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := store.WriteRecord(ctx, 2*time.Second, at, []byte(`{"v":1,"operation":"own"}`), false)
	require.NoError(t, err)
	require.NoError(t, testwait.Receive(t, "the own landed write to be replaced before its reread", replaced))
	require.Equal(t, Unknown, got.Operation)
	require.Contains(t, string(got.Current.Value.Data), "competitor")
	hold.Release()
}

func TestARecordsIdentityChangeRefusesAnOldWriteCondition(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	store := connectedStore(t, cluster.URL())
	at, err := store.ReadRecord(testnats.Context(t), "session.ses_a")
	require.NoError(t, err)
	require.NoError(t, js.DeleteStream(recordsStream))
	config := topology.SessionRecords().Config()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "records-b"}
	createStream(t, cluster, config)
	_, err = store.WriteRecord(testnats.Context(t), time.Millisecond, at, []byte(`{"v":1}`), false)
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
}

func TestAMissingRecordsIdentityIsUnavailable(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	info, err := js.StreamInfo(recordsStream)
	require.NoError(t, err)
	delete(info.Config.Metadata, bus.StreamIDMetadataKey)
	_, err = js.UpdateStream(&info.Config)
	require.NoError(t, err)
	store := connectedStore(t, cluster.URL())
	_, err = store.ReadRecord(testnats.Context(t), "session.ses_a")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), bus.StreamIDMetadataKey))
}
