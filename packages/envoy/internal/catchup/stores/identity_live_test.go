//go:build natslive

package stores

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func fanoutConfig() nats.StreamConfig {
	return nats.StreamConfig{
		Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"}, Storage: nats.FileStorage,
		Replicas: 3, MaxMsgsPerSubject: 1, Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"},
	}
}

func TestAStoreHasNoIdentityUntilFanoutHasDrawnItsValue(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	createStream(t, cluster, logConfig("log-a"))
	createStream(t, cluster, nats.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"mailbox.>"}, Storage: nats.FileStorage, Replicas: 3,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-b", "envoy_recovery.before": "mail-a", "envoy_recovery.through": "1"},
	})
	createStream(t, cluster, fanoutConfig())
	for _, subject := range []string{native.SessionListPrefix + "ses_a", "mailbox.ses_a"} {
		_, err := js.Publish(subject, []byte("{}"), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
	store := connectedStore(t, cluster.URL())
	drawn, before := strings.Repeat("3", 32), strings.Repeat("1", 32)
	for _, row := range []struct {
		store    string
		read     func(context.Context) (Identity, error)
		loss     native.FanoutLoss
		want     string
		previous string
	}{
		{native.FanoutLossStoreLog, store.ReadLogIdentity, native.FanoutLoss{Value: drawn, At: 1, StreamID: "log-a"}, "log-a." + drawn, ""},
		{native.FanoutLossStoreMailboxes, store.ReadMailboxIdentity, native.FanoutLoss{Value: drawn, Before: before, Through: 1, At: 1, StreamID: "mail-b"}, "mail-b." + drawn, "mail-a." + before},
	} {
		t.Run(row.store, func(t *testing.T) {
			got, err := row.read(testnats.Context(t))
			require.ErrorIs(t, err, ErrRecoveryNotSettled)
			require.Zero(t, got)
			key, err := native.FanoutLossKey(row.store)
			require.NoError(t, err)
			body, err := row.loss.Encode()
			require.NoError(t, err)
			seq, err := kvpublish.Put(testnats.Context(t), admin, "$KV."+native.FanoutBucket+"."+key, body)
			require.NoError(t, err)
			stored, err := js.GetMsg("KV_"+native.FanoutBucket, seq)
			require.NoError(t, err)
			got, err = row.read(testnats.Context(t))
			require.NoError(t, err)
			require.Equal(t, row.want, got.Name)
			require.Equal(t, uint64(1), got.Info.State.LastSeq)
			require.Equal(t, row.loss, got.Loss)
			require.True(t, got.Drawn.Equal(stored.Time), "the value was stored at %s and not at %s", stored.Time, got.Drawn)
			previous, through, known := got.Previous()
			require.Equal(t, row.previous, previous)
			require.Equal(t, row.loss.Through, through)
			require.Equal(t, row.previous != "", known)
		})
	}
}
