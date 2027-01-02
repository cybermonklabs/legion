//go:build natslive

package chains

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const fanoutValues = "$KV." + native.FanoutBucket + "."

func TestAPageReadsAtMostEightAtOnce(t *testing.T) {
	t.Parallel()
	const copied = 20
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	cluster.CreateStream(t, nats.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{native.SessionMailboxPrefix + ">"}, Storage: nats.FileStorage, Replicas: 3,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-a"},
	})
	cluster.CreateStream(t, nats.StreamConfig{
		Name: "KV_" + native.FanoutBucket, Subjects: []string{fanoutValues + ">"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"},
	})
	cluster.AwaitStream(t, native.MailboxStream, native.SessionMailboxPrefix+"settled")
	cluster.AwaitBucket(t, native.FanoutBucket)
	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	require.NoError(t, err)
	loss, err := native.FanoutLoss{Value: strings.Repeat("2", 32), At: 1, StreamID: "mail-a"}.Encode()
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, fanoutValues+key, loss)
	require.NoError(t, err)

	mail := newBox(t)
	js, err := admin.JetStream()
	require.NoError(t, err)
	var numbers []uint64
	for seq := uint64(1); seq <= copied; seq++ {
		mail.holds(seq, seq-1)
		header, err := nats.DecodeHeadersMsg(mail.values[seq].Header)
		require.NoError(t, err)
		stored, err := js.PublishMsg(&nats.Msg{Subject: mail.values[seq].Subject, Header: header, Data: mail.values[seq].Data}, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		require.Equal(t, seq, stored.Sequence)
		numbers = append(numbers, seq)
	}

	relay := testnats.StartUnansweredRelayOn(t, cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+native.MailboxStream)
	conn, err := testnats.AwaitConnectSeed(t, relay.URL(), "", nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	store, err := stores.New(stores.Conns{Log: conn, Native: conn}, stores.NewPlaces(), stores.Mail, new(bus.LeaderAsks))
	require.NoError(t, err)
	walk := func(began time.Time) Run {
		t.Helper()
		mailboxes, err := store.ReadMailboxIdentity(testnats.Context(t))
		require.NoError(t, err)
		page := store.OpenMailboxPage(mailboxes)
		w := &Walker{Clock: clock.Real()}
		run := w.Walk(testnats.Context(t), page, Start{Session: reader, Began: began, Row: rowOf(0, numbers...), Copies: 100, Bytes: 1 << 20})
		_, err = page.Close(testnats.Context(t))
		require.NoError(t, err)
		return run
	}

	relay.Arm(copied)
	requireRun(t, walk(time.Now().Add(time.Second-walkFor)), nil, Waits, ForTime)
	require.Equal(t, 8, relay.Sent(), "while no answer comes")

	relay.Arm(0)
	requireRun(t, walk(time.Now()), numbers, Complete, "")
	require.Equal(t, copied, relay.Sent(), "one request for each copy")
}
