//go:build natslive

package stores

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type mailboxHub struct {
	cluster *testnats.Cluster
	admin   *nats.Conn
	js      nats.JetStreamContext
}

func startMailboxes(t *testing.T) mailboxHub {
	t.Helper()
	cluster, admin, js := recordsCluster(t)
	h := mailboxHub{cluster: cluster, admin: admin, js: js}
	h.create(t, 3)
	createStream(t, cluster, fanoutConfig())
	h.draw(t, native.FanoutLoss{Value: strings.Repeat("1", 32), At: 1, StreamID: "mail-a"})
	return h
}

func (h mailboxHub) create(t *testing.T, copies int) {
	t.Helper()
	createStream(t, h.cluster, nats.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"mailbox.>"}, Storage: nats.FileStorage, Replicas: 3,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-a"},
	})
	h.put(t, copies)
}

func (h mailboxHub) put(t *testing.T, copies int) {
	t.Helper()
	for range copies {
		_, err := h.js.Publish("mailbox.ses_a", []byte("copy"), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
}

func (h mailboxHub) recreate(t *testing.T, copies int) {
	t.Helper()
	require.NoError(t, h.js.DeleteStream(native.MailboxStream))
	h.create(t, copies)
}

func (h mailboxHub) draw(t *testing.T, loss native.FanoutLoss) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	require.NoError(t, err)
	body, err := loss.Encode()
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), h.admin, "$KV."+native.FanoutBucket+"."+key, body)
	require.NoError(t, err)
}

func opened(t *testing.T, store *Store) *MailboxPage {
	t.Helper()
	identity, err := store.ReadMailboxIdentity(testnats.Context(t))
	require.NoError(t, err)
	return store.OpenMailboxPage(identity)
}

func TestAPageOfCopiesCountsOnlyBetweenTwoReadings(t *testing.T) {
	t.Parallel()
	h := startMailboxes(t)
	relay := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+native.MailboxStream)
	conn, err := testnats.AwaitConnectSeed(t, relay.URL(), "", nats.UserInfo("store", "store"), nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox),
		nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
		func(options *nats.Options) error { options.AllowReconnect = true; return nil })
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	store, err := New(oneSet(conn), NewPlaces(), Mail, new(bus.LeaderAsks))
	require.NoError(t, err)

	page := opened(t, store)
	require.Equal(t, uint64(3), page.Identity().Info.State.LastSeq)
	h.put(t, 1)
	require.NoError(t, h.js.DeleteMsg(native.MailboxStream, 2))
	var reads sync.WaitGroup
	faults := make([]error, 4)
	for i := range faults {
		reads.Go(func() {
			got, err := page.Read(testnats.Context(t), uint64(i+1))
			if err == nil && (got.Seq != uint64(i+1) || string(got.Data) != "copy" || got.StoredAt.IsZero()) {
				err = fmt.Errorf("copy %d is %+v", i+1, got)
			}
			faults[i] = err
		})
	}
	reads.Wait()
	require.True(t, MissingNumber(faults[1]), "%v", faults[1])
	faults[1] = nil
	require.Equal(t, make([]error, 4), faults)
	require.Equal(t, 4, relay.Sent(), "one request for each number")
	closed, err := page.Close(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, page.Identity().Name, closed.Name)
	require.Equal(t, uint64(4), closed.Info.State.LastSeq)
	require.Equal(t, 4, relay.Sent())

	refused := func(name string, page *MailboxPage, want error) {
		t.Helper()
		closed, err := page.Close(testnats.Context(t))
		require.Error(t, err, name)
		if want != nil {
			require.ErrorIs(t, err, want, name)
		}
		require.Zero(t, closed, name)
	}

	page = opened(t, store)
	testnats.PublishHeaderBlock(t, h.cluster.URLs()[0], "", "mailbox.ses_a", []byte("NATS/1.0\r\nName value\r\n\r\n"), []byte("copy"))
	testwait.Eventually(t, "the entry with the broken header", func() bool {
		info, err := h.js.StreamInfo(native.MailboxStream)
		return err == nil && info.State.LastSeq == 5
	})
	broken, err := page.Read(testnats.Context(t), 5)
	require.ErrorIs(t, err, bus.ErrBrokenHeader)
	require.Equal(t, "mailbox.ses_a", broken.Subject)
	require.Equal(t, uint64(5), broken.Seq)
	_, err = page.Close(testnats.Context(t))
	require.NoError(t, err)
	h.recreate(t, 4)

	page = opened(t, store)
	h.put(t, 1)
	_, err = page.Read(testnats.Context(t), 5)
	require.NoError(t, err)
	h.recreate(t, 4)
	refused("an entry above the end", page, bus.ErrStreamWentBack)

	page = opened(t, store)
	h.recreate(t, 3)
	refused("an end that went back", page, bus.ErrStreamWentBack)

	page = opened(t, store)
	h.draw(t, native.FanoutLoss{Value: strings.Repeat("3", 32), Before: strings.Repeat("1", 32), Through: 3, At: 1, StreamID: "mail-a"})
	refused("another identity", page, bus.ErrStreamIdentityChanged)

	page = opened(t, store)
	relay.Drop()
	testwait.Until(t, "the storage connection to stand again", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > 0 && conn.IsConnected()
	})
	refused("another connection", page, nil)

	_, err = opened(t, store).Close(testnats.Context(t))
	require.NoError(t, err)
}
