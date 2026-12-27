package streams_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestHeldWritesCarryNoNegativeTTL(t *testing.T) {
	s := startSourcedHub(t, drainGrant())
	before := s.info(t, bus.Stream)
	const heads, size = 3, 1 << 10
	s.queueHeads(t, heads, size)
	s.resumeOnSync(t)
	reserve, _ := streams.BarrierReserve(bus.Stream, 1)
	fits := int64(before.State.Bytes+reserve) + (64 << 10)
	require.True(t, before.Config.MaxBytes <= 0 || fits < before.Config.MaxBytes, "the requested byte limit must lower the current limit")

	result, err := streams.Lower(s.ctx, s.conn, s.input(t, &memoryLedger{}, declaredWith(t, bus.Stream, byteRow(t, fits))))
	require.NoError(t, err)
	require.True(t, result.Drain.Sent)
	require.Empty(t, result.Drain.Skipped)
	require.Equal(t, contextConsumer, result.Drain.Consumer)
	require.NotZero(t, result.Drain.SyncSeq)
	require.NotZero(t, result.Drain.CopySeq)
	require.Len(t, result.Readings, 1)
	reading := result.Readings[0]
	require.Equal(t, bus.Stream, reading.Store)
	require.Equal(t, []string{"max_bytes"}, reading.Lowered)
	require.Equal(t, fits, s.info(t, bus.Stream).Config.MaxBytes)
	require.EqualValues(t, heads, s.heads(t))
	require.Greater(t, result.Drain.CopySeq, before.State.LastSeq)
	require.Greater(t, reading.Floor, result.Drain.CopySeq)
	require.GreaterOrEqual(t, reading.LastSeq, reading.Floor)
	consumer, err := s.js.PushConsumer(s.ctx, contextStream, contextConsumer)
	require.NoError(t, err)
	require.GreaterOrEqual(t, consumer.CachedInfo().AckFloor.Stream, result.Drain.SyncSeq)

	sync, err := s.lowerHub.js.GetMsg(contextStream, result.Drain.SyncSeq)
	require.NoError(t, err)
	copied, err := s.lowerHub.js.GetMsg(bus.Stream, result.Drain.CopySeq)
	require.NoError(t, err)
	barrier, err := s.lowerHub.js.GetMsg(bus.Stream, reading.Floor)
	require.NoError(t, err)

	t.Run("context_sync", func(t *testing.T) {
		require.Equal(t, result.Drain.SyncSeq, sync.Sequence)
		require.Equal(t, native.ContextSyncKeySubject, sync.Subject)
		require.NotEmpty(t, sync.Data)
		for name, values := range sync.Header {
			if strings.EqualFold(name, "Nats-TTL") {
				require.Empty(t, values, "the production context sync carries Nats-TTL: %v", sync.Header)
			}
		}
	})

	t.Run("sourced_sync", func(t *testing.T) {
		require.Equal(t, result.Drain.CopySeq, copied.Sequence)
		require.Equal(t, native.ContextSyncSubject, copied.Subject)
		require.Equal(t, sync.Data, copied.Data)
		provenance := strings.Fields(copied.Header.Get("Nats-Stream-Source"))
		require.GreaterOrEqual(t, len(provenance), 3, "the sync copy must name its source: %v", copied.Header)
		sourceStream, _, _ := strings.Cut(provenance[0], ":")
		require.Equal(t, contextStream, sourceStream)
		require.Equal(t, strconv.FormatUint(result.Drain.SyncSeq, 10), provenance[1])
		require.Contains(t, provenance, native.ContextSyncKeySubject)
		for name, values := range copied.Header {
			if strings.EqualFold(name, "Nats-TTL") {
				require.Empty(t, values, "the sourced context sync carries Nats-TTL: %v", copied.Header)
			}
		}
	})

	t.Run("hold_barrier", func(t *testing.T) {
		require.Equal(t, reading.Floor, barrier.Sequence)
		require.Equal(t, topology.NotificationsBarrier, barrier.Subject)
		require.NotEmpty(t, barrier.Data)
		for name, values := range barrier.Header {
			if strings.EqualFold(name, "Nats-TTL") {
				require.Empty(t, values, "the hold barrier carries Nats-TTL: %v", barrier.Header)
			}
		}
	})
}
