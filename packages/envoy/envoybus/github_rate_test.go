package envoybus

import (
	"context"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestPublisherChecksTheRateConsumerAndKeepsTheRateIdentity(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	ctx := testwait.Context(t)
	require.Error(t, publisher.ClickHouseDurableReads(ctx))
	config := bus.ClickHouseDurableConfig()
	_, err := js.AddConsumer(bus.Stream, &config)
	require.NoError(t, err)
	require.NoError(t, publisher.ClickHouseDurableReads(ctx))
	item := contracts.Envelope{EventID: "rate-one", Topic: contracts.GithubRateTopicPrefix + "dispatch.process", Source: "dispatch", SourceEventID: "rate-one"}
	first, err := publisher.PublishGithubRate(ctx, item)
	require.NoError(t, err)
	require.False(t, first.Duplicate)
	second, err := publisher.PublishGithubRate(ctx, item)
	require.NoError(t, err)
	require.Equal(t, first.Sequence, second.Sequence)
	require.True(t, second.Duplicate)
	message, err := js.GetMsg(bus.Stream, first.Sequence)
	require.NoError(t, err)
	require.Equal(t, item.Topic, message.Subject)
	require.NotEmpty(t, message.Header.Get(nats.MsgIdHdr))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = publisher.PublishGithubRate(cancelled, item)
	require.Error(t, err)
	item.SourceEventID = ""
	_, err = publisher.PublishGithubRate(ctx, item)
	require.ErrorIs(t, err, ErrNoPublicationID)
	var ready githubrateevents.Ready = publisher.ClickHouseDurableReads
	require.NoError(t, ready(ctx))
}
