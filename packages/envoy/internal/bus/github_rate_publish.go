package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

// githubRatePublishBound bounds a github_rate publish with every send of it: a minute's pass
// publishes each scope of the process's set in turn, so each publish ends well inside the minute.
const githubRatePublishBound = 2 * time.Second

// PublishGithubRate publishes item, a github_rate envelope (contracts.GithubRateEnvelope), on its
// own topic (contracts.GithubRateSubject) to the notification stream (Stream) under its message id,
// item.SourceEventID, and returns the stream's acknowledgement. The stream keeps one copy of a
// message sent again within its duplicate window, and the copy's Nats-Msg-Id is its source_event_id
// and dedupe key, the id a reader checks a copy against. The id is the envelope's own, not
// envelopeMsgID's, which names an envelope by its event id or dedupe key joined to its topic. The
// publish expects Stream (nats.go's expected-stream header), so no other stream stores it. One
// githubRatePublishBound, within ctx, bounds it (publishOnOwnID).
//
// Its answers are those of every stored publish (publishStoredEnvelope): ErrTooLarge for an
// envelope past the connected server's max payload, read from the server's INFO, before anything is
// sent; ErrInvalidSubject; ErrPublishDenied where the grant denies the subject;
// nats.ErrNoStreamResponse without ErrUnacknowledged when no stream took it; the server's refusals
// as *nats.APIError, wrapped by ErrStreamFull where the stream holds its byte limit, since it
// refuses a new message there; and ErrUnacknowledged wrapping a failure after a send that may have
// reached the stream. A duplicate is no error: it comes back Duplicate.
func (c *Client) PublishGithubRate(ctx context.Context, item contracts.Envelope) (StoredAck, error) {
	return c.publishOnOwnID(ctx, item, Stream, githubRatePublishBound)
}

// ErrClickHouseDurableUnread is ClickHouseDurableReads's answer while ClickHouse's durable does not
// read the github_rate lane: no consumer of its name on the stream, or one none of whose filters
// covers notifications.envoy.github_rate.> (contracts.ReadsGithubRateLane).
var ErrClickHouseDurableUnread = errors.New("ClickHouse's durable does not read " + contracts.GithubRateTopicPrefix + ">")

// ClickHouseDurableReads answers nil while ClickHouse's durable (ClickHouseDurable) on Stream reads
// every github_rate subject, ErrClickHouseDurableUnread where it does not, and the read's error
// where its info cannot be read: the check each pass of Dispatch's github_rate messages makes
// before it publishes (githubrateevents.Config.Ready), since the stream, once of interest
// retention, keeps no message no durable reads. One consumer-info request, bounded by ctx and
// RequestTimeout; Dispatch's grant holds it (natsgrant.Dispatch).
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
