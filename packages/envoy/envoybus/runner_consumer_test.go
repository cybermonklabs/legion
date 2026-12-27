package envoybus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRunnerPullCapabilityKeepsItsDurableAndSettlesOnlyAfterTheCaller(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	consumer := publisher.MergeBotRunnerConsumer()
	config := ConsumerConfig{FilterSubjects: []string{"notifications.legion.infra.mergebot.run.>"},
		AckPolicy: AckExplicitPolicy, AckWait: time.Minute, MaxAckPending: 1, MaxDeliver: -1}
	before, err := consumer.Create(testwait.Context(t), config)
	require.NoError(t, err)
	sub, err := consumer.Bind(testwait.Context(t), "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Close() })
	_, err = sub.Fetch(testwait.Context(t), 0)
	require.Error(t, err)
	ack, err := js.Publish("notifications.legion.infra.mergebot.run.started", []byte("first"), nats.MsgId("runner-first"))
	require.NoError(t, err)
	messages, err := sub.Fetch(testwait.Context(t), 1)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, []byte("first"), messages[0].Data)
	metadata, err := messages[0].Metadata()
	require.NoError(t, err)
	require.Equal(t, ack.Sequence, metadata.Sequence.Stream)
	pending, err := consumer.Info(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, 1, pending.NumAckPending)
	require.NoError(t, messages[0].AckSync(testwait.Context(t)))
	config.AckWait = 2 * time.Minute
	after, err := consumer.Update(testwait.Context(t), config)
	require.NoError(t, err)
	require.Equal(t, before.Created, after.Created)
	require.Equal(t, ack.Sequence, after.AckFloor.Stream)
	require.Zero(t, after.NumAckPending)
	require.NoError(t, sub.Close())
	kept, err := consumer.Info(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, before.Created, kept.Created)
}
