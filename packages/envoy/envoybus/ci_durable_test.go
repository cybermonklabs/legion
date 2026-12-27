package envoybus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheCIPullCapabilityAddsFiltersWithoutReplacingItsConsumerOrPosition(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	config := DispatchCIDurableConfig()
	config.FilterSubjects = []string{"notifications.github.octo.widgets.ci.check_run.>"}
	config.DeliverPolicy = DeliverAllPolicy
	require.NoError(t, publisher.CreateCIDurable(testwait.Context(t), config))
	conflicting := config
	conflicting.DeliverPolicy = DeliverNewPolicy
	err := publisher.CreateCIDurable(testwait.Context(t), conflicting)
	require.ErrorIs(t, err, ErrDurableExists)
	before, err := publisher.CIConsumerInfo(testwait.Context(t), DispatchCIDurable)
	require.NoError(t, err)
	require.True(t, before.Exists)
	ack, err := js.Publish("notifications.github.octo.widgets.ci.check_run.completed", []byte("first"), nats.MsgId("ci-first"))
	require.NoError(t, err)
	testwait.Eventually(t, "the CI copy to become pending", func() bool {
		state, err := publisher.CIConsumerInfo(testwait.Context(t), DispatchCIDurable)
		return err == nil && state.NumPending == 1
	})
	messages, err := publisher.FetchCIFrom(testwait.Context(t), Stream, DispatchCIDurable, 1, time.Second)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, []byte("first"), messages[0].Data)
	require.Equal(t, ack.Sequence, messages[0].StreamSeq)
	require.NotZero(t, messages[0].ConsumerSeq)
	require.False(t, messages[0].Published.IsZero())
	require.Equal(t, uint64(1), messages[0].NumDelivered)
	require.NoError(t, messages[0].Ack())
	testwait.Eventually(t, "the CI acknowledgement to settle", func() bool {
		state, err := publisher.CIConsumerInfo(testwait.Context(t), DispatchCIDurable)
		return err == nil && state.AckFloorStreamSeq == ack.Sequence && state.NumAckPending == 0
	})
	config.FilterSubjects = append(config.FilterSubjects, "notifications.github.octo.widgets.ci.receipt.>")
	after, err := publisher.UpdateCIDurable(testwait.Context(t), config)
	require.NoError(t, err)
	require.Equal(t, before.Created, after.Created.UnixMicro())
	require.Equal(t, ack.Sequence, after.AckFloor.Stream)
	require.Empty(t, CIDurableDifferences(after.Config, config))
	state, err := publisher.CIConsumerInfo(testwait.Context(t), DispatchCIDurable)
	require.NoError(t, err)
	require.Equal(t, before.Created, state.Created)
	require.Equal(t, config.FilterSubjects, state.Config.FilterSubjects)
	require.Equal(t, ack.Sequence, state.AckFloorStreamSeq)
}
