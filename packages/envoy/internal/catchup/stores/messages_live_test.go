//go:build natslive

package stores

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func logConfig(identity string) nats.StreamConfig {
	return nats.StreamConfig{Name: bus.Stream, Subjects: []string{native.SessionListPrefix + ">"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: identity}}
}

func listValue(t *testing.T, write string, count, before uint64, predecessor string) listentry.Entry {
	t.Helper()
	list, err := listentry.DecodeList([]byte(`{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":["notifications.github.>"],"list_id":"list-a","rests_on":null,"taken_off":{},"left_out":0,"sign_in":true}`))
	require.NoError(t, err)
	return listentry.Entry{Write: write, Count: count, Before: before, WriteBefore: predecessor, List: list}
}

func putList(t *testing.T, conn *nats.Conn, entry listentry.Entry) uint64 {
	t.Helper()
	header, body, err := listentry.Encode(entry)
	require.NoError(t, err)
	seq, err := kvpublish.UpdateHeaders(testnats.Context(t), conn, bus.Stream, native.SessionListPrefix+"ses_a", body, header, entry.Before)
	require.NoError(t, err)
	return seq
}

// listContext bounds one list write of a live test. It leaves room for listPublishTime and the reread after it.
func listContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*listPublishTime)
	t.Cleanup(cancel)
	return ctx
}

func TestAListRetryRecognizesItsEarlierUnansweredWriting(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	createStream(t, cluster, logConfig("log-a"))
	entry := listValue(t, "11111111111111111111111111111111", 1, 0, "")
	require.Equal(t, uint64(1), putList(t, admin, entry))
	store := connectedStore(t, cluster.URL())
	got, err := store.WriteList(testnats.Context(t), time.Second, "ses_a", "log-a", 0, entry, true)
	require.NoError(t, err)
	require.Equal(t, Stored, got.Operation)
	require.Equal(t, Unknown, got.Attempt)
	require.Equal(t, uint64(1), got.Current.Value.Seq)
	entry.Write = "22222222222222222222222222222222"
	got, err = store.WriteList(testnats.Context(t), time.Second, "ses_a", "log-a", 0, entry, false)
	require.NoError(t, err)
	require.Equal(t, NotStored, got.Operation)
	require.Equal(t, uint64(1), got.Current.Value.Seq)
}

func TestAListWriteKeepsThePredecessorThatItsWriterBuiltOn(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	config := logConfig("log-a")
	createStream(t, cluster, config)
	first := listValue(t, "11111111111111111111111111111111", 1, 0, "")
	require.Equal(t, uint64(1), putList(t, admin, first))
	old := listValue(t, "22222222222222222222222222222222", 2, 1, first.Write)
	newer := listValue(t, "33333333333333333333333333333333", 3, 1, first.Write)
	relay := testnats.StartUnansweredRelayOn(t, cluster.URLs()[0], native.SessionListPrefix+"ses_a")
	store := connectedStore(t, relay.URL())
	// The answerer uses the relay's server, where the store's replies are subscribed, so no route decides when it lands.
	answerer := testnats.Connect(t, cluster.URLs()[0])
	t.Cleanup(answerer.Close)
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(free)
	caught := relay.HoldNextCaught(release)
	type written struct {
		got ListWrite
		err error
	}
	ended := make(chan written, 1)
	writing := listContext(t)
	go func() {
		got, err := store.WriteList(writing, listPublishTime, "ses_a", "log-a", 1, old, false)
		ended <- written{got, err}
	}()
	select {
	case reply := <-caught:
		// The relay holds the entry. The store's flush makes the server take the store's reply subscription first. An
		// answer that the writer cannot use tells it nothing about the entry, as no answer would, and ends its wait now.
		require.NoError(t, store.conns.Log.FlushWithContext(writing))
		require.NoError(t, answerer.Publish(reply, []byte("{}")))
		require.NoError(t, answerer.Flush())
	case w := <-ended:
		t.Fatalf("the write ended before it sent its entry: %+v, %v", w.got, w.err)
	}
	w := <-ended
	require.NoError(t, w.err)
	require.ErrorIs(t, w.got.WriteError, jetstream.ErrInvalidJSAck)
	require.Equal(t, Unknown, w.got.Operation)
	require.Equal(t, 1, relay.Sent())
	require.Equal(t, uint64(2), putList(t, admin, newer))
	require.NoError(t, js.DeleteStream(bus.Stream))
	createStream(t, cluster, config)
	require.Equal(t, uint64(1), putList(t, admin, first))
	free()
	testwait.Until(t, "the older held writing to take the lost entry's reused number", func() (string, bool) {
		message, err := js.GetLastMsg(bus.Stream, native.SessionListPrefix+"ses_a")
		if err != nil {
			return err.Error(), false
		}
		return message.Header.Get(listentry.HeaderWrite), message.Sequence == 2 && message.Header.Get(listentry.HeaderWrite) == old.Write
	})
	renewal := listValue(t, "44444444444444444444444444444444", 4, 2, newer.Write)
	got, err := store.WriteList(listContext(t), listPublishTime, "ses_a", "log-a", 2, renewal, false)
	require.NoError(t, err)
	require.Equal(t, Stored, got.Operation)
	message, err := js.GetMsg(bus.Stream, got.Revision)
	require.NoError(t, err)
	entry, err := listentry.Decode(message.Header, message.Data)
	require.NoError(t, err)
	require.Equal(t, newer.Write, entry.WriteBefore)
	require.NotEqual(t, old.Write, entry.WriteBefore)
	require.Equal(t, uint64(2), entry.Before)
}

func TestANewLogIdentityStopsARenewalBeforeAnySending(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	createStream(t, cluster, logConfig("log-a"))
	first := listValue(t, "11111111111111111111111111111111", 1, 0, "")
	require.Equal(t, uint64(1), putList(t, admin, first))
	store := connectedStore(t, cluster.URL())
	at, err := store.ReadList(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	renewal := listValue(t, "22222222222222222222222222222222", 2, 1, first.Write)
	require.NoError(t, js.DeleteStream(bus.Stream))
	createStream(t, cluster, logConfig("log-b"))
	require.Equal(t, uint64(1), putList(t, admin, first))
	_, err = store.WriteList(testnats.Context(t), time.Second, "ses_a", at.Info.ID, 1, renewal, false)
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), info.State.LastSeq)
	last, err := js.GetLastMsg(bus.Stream, native.SessionListPrefix+"ses_a")
	require.NoError(t, err)
	require.Equal(t, first.Write, last.Header.Get(listentry.HeaderWrite))
}

func TestAMailboxReadKeepsAMissingNumberUnknown(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	createStream(t, cluster, nats.StreamConfig{Name: "ENVOY_MAILBOXES", Subjects: []string{"mailbox.>"}, Replicas: 3, Storage: nats.FileStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-a", "envoy_recovery.before": "mail-old", "envoy_recovery.through": "3"}})
	createStream(t, cluster, nats.StreamConfig{Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"}, Replicas: 3, Storage: nats.FileStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"}})
	for _, body := range []string{"one", "two", "three"} {
		_, err := js.Publish("mailbox.ses_a", []byte(body), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
	through, err := js.GetMsg("ENVOY_MAILBOXES", 3)
	require.NoError(t, err)
	loss, err := (native.FanoutLoss{Value: "11111111111111111111111111111111", Before: "22222222222222222222222222222222", Through: through.Sequence, At: uint64(through.Time.UnixMilli()), StreamID: "mail-a"}).Encode()
	require.NoError(t, err)
	key, err := native.FanoutLossKey("mailboxes")
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.FanoutBucket+"."+key, loss)
	require.NoError(t, err)
	require.NoError(t, js.DeleteMsg("ENVOY_MAILBOXES", 2))
	store := connectedStore(t, cluster.URL())
	got, err := store.ReadMailbox(testnats.Context(t), 2)
	require.True(t, MissingNumber(err))
	require.NotErrorIs(t, err, ErrRecoveryNotSettled)
	require.Zero(t, got.Value)
	require.Equal(t, "mail-a", got.Info.ID)
	require.Equal(t, uint64(3), got.Info.State.LastSeq)
	require.Equal(t, "mail-old", got.Info.Config.Metadata["envoy_recovery.before"])
	require.Equal(t, "3", got.Info.Config.Metadata["envoy_recovery.through"])
	got, err = store.ReadMailbox(testnats.Context(t), 3)
	require.NoError(t, err)
	require.Equal(t, "mail-a", got.Info.ID)
	require.Equal(t, "three", string(got.Value.Data))
	require.Equal(t, "mail-old", got.Info.Config.Metadata["envoy_recovery.before"])
	require.Equal(t, "3", got.Info.Config.Metadata["envoy_recovery.through"])
	_, err = store.ReadMailbox(testnats.Context(t), 0)
	require.Error(t, err)
}

func TestARestoredListUsesItsWritingLogIdentity(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	createStream(t, cluster, logConfig("log-b"))
	store := connectedStore(t, cluster.URL())
	entry := listValue(t, "11111111111111111111111111111111", 1, 0, "")
	body, err := listentry.EncodeList(entry.List)
	require.NoError(t, err)
	copy := ListCopy{
		RecordsID: "records-a", LogID: "log-a",
		Writing: &WritingList{
			LogID: "log-b", Write: entry.Write, Count: entry.Count, Why: "lost",
			Noted: true, Since: 1, List: body,
		},
	}
	at, err := store.ReadRecord(testnats.Context(t), "list.ses_a")
	require.NoError(t, err)
	written, err := store.WriteListCopy(testnats.Context(t), time.Second, at, copy, false)
	require.NoError(t, err)
	require.Equal(t, Stored, written.Operation)
	_, resumed, err := store.ReadListCopy(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.NotEqual(t, resumed.LogID, resumed.Writing.LogID)
	_, err = store.WriteList(testnats.Context(t), time.Second, "ses_a", resumed.LogID, resumed.Writing.After, entry, false)
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Zero(t, info.State.LastSeq)
	got, err := store.WriteList(listContext(t), listPublishTime, "ses_a", resumed.Writing.LogID, resumed.Writing.After, entry, false)
	require.NoError(t, err)
	require.Equal(t, Stored, got.Operation)
	require.Equal(t, "log-b", got.StoreID)
	stored, err := js.GetMsg(bus.Stream, got.Revision)
	require.NoError(t, err)
	require.Equal(t, entry.Write, stored.Header.Get(listentry.HeaderWrite))
}
