//go:build natslive

package stores

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var (
	refusalWord    = strings.Repeat("1", 32)
	anotherWord    = strings.Repeat("2", 32)
	refusalContext = strings.Repeat("c", 64)
)

func refusalLog() nats.StreamConfig {
	return nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{native.NoticePrefix + ">", native.DeadLetterPrefix + ">"}, Storage: nats.FileStorage, Replicas: 3,
		Duplicates: contracts.DeliveryDuplicateWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: "log-a"},
	}
}

func messageIDs(t *testing.T, js nats.JetStreamContext) []string {
	t.Helper()
	stored, err := testnats.StoredMessages(js, bus.Stream)
	require.NoError(t, err)
	var ids []string
	for _, message := range stored {
		ids = append(ids, message.Subject+" "+message.Header.Get(nats.MsgIdHdr))
	}
	return ids
}

func TestARepeatedNoticeIsStoredOnce(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	createStream(t, cluster, refusalLog())
	hold := testnats.StartReplyHold(t, cluster.URLs()[0])
	store := connectedStore(t, hold.URL())
	envelope := []byte(`{"event_id":"` + refusalWord + `"}`)
	notice := func(timeout time.Duration, project, word string, prior bool) (WriteOutcome, error) {
		return store.WriteNotice(testnats.Context(t), timeout, native.NoticePrefix+project+".ses_sender", word, envelope, prior)
	}

	held := hold.Hold(native.NoticePrefix)
	got, err := notice(100*time.Millisecond, "PRJ", refusalWord, false)
	require.Error(t, err)
	require.Equal(t, WriteOutcome{Attempt: Unknown, Operation: Unknown}, got)
	testwait.Receive(t, "the notice to be stored and its answer lost", held.Withheld())
	hold.Release()
	for _, prior := range []bool{true, false} {
		got, err = notice(10*time.Second, "PRJ", refusalWord, prior)
		require.NoError(t, err)
		require.Equal(t, WriteOutcome{Attempt: Stored, Operation: Stored}, got)
	}
	_, err = notice(10*time.Second, "_", anotherWord, false)
	require.NoError(t, err)
	require.Equal(t, []string{
		"notifications.envoy.notice.PRJ.ses_sender notice.catchup." + refusalWord,
		"notifications.envoy.notice._.ses_sender notice.catchup." + anotherWord,
	}, messageIDs(t, js))
	stored, err := bus.ReadExactValue(testnats.Context(t), store.api, bus.Stream, 1)
	require.NoError(t, err)
	require.Equal(t, envelope, stored.Value.Data)
	require.Empty(t, copyrules.LaneMessageRefusal(stored.Value.Subject, stored.Value.Header))
}

func TestARepeatedRefusalIsStoredOnce(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	createStream(t, cluster, refusalLog())
	store := connectedStore(t, cluster.URL())
	record := []byte(` {"v":1,"reason":{"kind":"newer_format"}}`)
	for _, prior := range []bool{false, true} {
		got, err := store.WriteRefusal(testnats.Context(t), 10*time.Second, "ses_a", refusalContext, refusalWord, record, prior)
		require.NoError(t, err)
		require.Equal(t, WriteOutcome{Attempt: Stored, Operation: Stored}, got)
	}
	_, err := store.WriteNotice(testnats.Context(t), 10*time.Second, native.NoticePrefix+"PRJ.ses_sender", refusalWord, []byte(`{}`), false)
	require.NoError(t, err)
	require.Equal(t, []string{
		"notifications.envoy.deadletter.ses_a." + refusalContext + " refusal.catchup." + refusalWord,
		"notifications.envoy.notice.PRJ.ses_sender notice.catchup." + refusalWord,
	}, messageIDs(t, js), "both writes of one refusal under its one word")
	stored, err := js.GetMsg(bus.Stream, 1)
	require.NoError(t, err)
	require.Equal(t, record, stored.Data)
}

func TestAWordThatIsNoneWritesNothing(t *testing.T) {
	t.Parallel()
	cluster, _, js := recordsCluster(t)
	createStream(t, cluster, refusalLog())
	store := connectedStore(t, cluster.URL())
	for _, word := range []string{"", "word", strings.ToUpper(strings.Repeat("a", 32)), refusalWord + "1"} {
		_, err := store.WriteRefusal(testnats.Context(t), time.Second, "ses_a", refusalContext, word, []byte(`{}`), false)
		require.Error(t, err, word)
		_, err = store.WriteNotice(testnats.Context(t), time.Second, native.NoticePrefix+"PRJ.ses_sender", word, []byte(`{}`), false)
		require.Error(t, err, word)
	}
	require.Empty(t, messageIDs(t, js))
}

func TestARepeatThatMeetsItsFirstWritingLeavesTheOutcomeOpen(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	store := connectedStore(t, cluster.URL())
	for sender, row := range map[string]struct {
		answer    string
		operation Outcome
	}{
		"ses_in_process": {`{"error":{"code":409,"err_code":10158,"description":"duplicate message id is in process"},"stream":"","seq":0}`, Unknown},
		"ses_refused":    {`{"error":{"code":400,"err_code":10054,"description":"message size exceeds maximum allowed"},"stream":"","seq":0}`, NotStored},
	} {
		t.Run(sender, func(t *testing.T) {
			testnats.RespondOn(t, admin, native.NoticePrefix+"PRJ."+sender, row.answer)
			var got WriteOutcome
			testwait.Until(t, "the answerer to be known to each server", func() (string, bool) {
				var err error
				got, err = store.WriteNotice(testnats.Context(t), 10*time.Second, native.NoticePrefix+"PRJ."+sender, refusalWord, []byte(`{}`), false)
				require.Error(t, err)
				return err.Error(), strings.Contains(err.Error(), "err_code=")
			})
			require.Equal(t, WriteOutcome{Attempt: NotStored, Operation: row.operation}, got)
		})
	}
}
