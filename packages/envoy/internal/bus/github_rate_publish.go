package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const githubRatePublishBound = 2 * time.Second

func (c *Client) PublishGithubRate(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.publishOnOwnID(ctx, item, Stream, githubRatePublishBound)
}

var ErrClickHouseDurableUnread = errors.New("ClickHouse's durable does not read " + contracts.GithubRateTopicPrefix + ">")

func (c *Client) ClickHouseDurableReads(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	info, err := c.JS().ConsumerInfo(Stream, ClickHouseDurable, nats.Context(ctx))
	eventline.APIError("Client.ClickHouseDurableReads", "CONSUMER.INFO", err)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return ErrClickHouseDurableUnread
	}
	if err != nil {
		return err
	}
	if !contracts.ReadsGithubRateLane(info.Config.FilterSubject, info.Config.FilterSubjects) {
		return ErrClickHouseDurableUnread
	}
	return nil
}
