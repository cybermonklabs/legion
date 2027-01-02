//go:build natslive

package stores

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
)

func TestADamagedRecordIsNeitherAbsentNorWrittenOver(t *testing.T) {
	t.Parallel()
	const key = "session.ses_a"
	cluster, admin, _ := recordsCluster(t)
	body := []byte(`{"v":1,"place":{"seq":7,"log_seq":9}}`)
	revision, err := kvpublish.Update(testnats.Context(t), admin, recordsSubject+key, body, 0)
	require.NoError(t, err)
	for _, server := range cluster.Servers {
		cluster.AwaitStreamStored(t, "$G", recordsStream, len(cluster.Servers), revision)
		server.FlipStored(t, recordsStream, body)
		cluster.AwaitReady(t)
	}
	cluster.AwaitStreamStored(t, "$G", recordsStream, len(cluster.Servers), revision)

	s := connectedStore(t, cluster.URL())
	at, err := s.ReadRecord(testnats.Context(t), "list.ses_a")
	require.NoError(t, err)
	require.Zero(t, at.Value.Seq)
	_, err = s.ReadRecord(testnats.Context(t), key)
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	at.Key = key
	got, err := s.WriteRecord(testnats.Context(t), time.Second, at, []byte(`{"v":1}`), false)
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	require.NoError(t, got.WriteError, "no write was sent")

	s.absences.known[key] = s.absences.known["list.ses_a"]
	got, err = s.WriteRecord(testnats.Context(t), 5*time.Second, at, []byte(`{"v":1}`), false)
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	require.ErrorContains(t, got.WriteError, "wrong last sequence", "the stream refuses a first write over a record that was made after the answer")
	info, err := s.recordsInfo(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, revision, info.State.LastSeq)
}
