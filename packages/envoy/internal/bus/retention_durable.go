package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

const retentionDurablePrefix = "keep-to-max-age-g"

// Grants protect generations through g32 because listeners and their issuer can run different builds.
var RetentionDurable = RetentionDurableName(streamConfigGeneration)

var NextRetentionDurable = RetentionDurableName(streamConfigGeneration + 1)

func RetentionDurableName(generation int) string {
	return retentionDurablePrefix + strconv.Itoa(generation)
}

func RetentionDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        RetentionDurable,
		FilterSubjects: slices.Clone(streamCarriedSubjects),
		AckPolicy:      nats.AckExplicitPolicy,
		MaxDeliver:     -1,
		DeliverPolicy:  nats.DeliverAllPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
	}
}

const retentionNoGrantBackoff = CopiedBucketNoGrantBackoff

type retentionHold struct {
	enabled         atomic.Bool
	interest        bool
	confirmed       atomic.Bool
	refusedUntil    atomic.Int64
	differsLogged   atomic.Bool
	uncoveredLogged atomic.Bool
}

var errRetentionDurableDiffers = errors.New("exists with filters or settings this build does not declare")

func (c *Client) ensureRetentionDurable(ctx context.Context, js nats.JetStreamContext) error {
	r, ok := js.(refusalReads)
	if !ok {
		r = c.readsOwnRefusals(c.Connection(), js)
	}
	if c.retention.confirmed.Load() {
		_, err := readDurable(ctx, c.log(), r, RetentionDurable)
		eventline.APIError("Client.ensureRetentionDurable", "CONSUMER.INFO", err)
		if !errors.Is(err, nats.ErrConsumerNotFound) {
			return err
		}
	}
	info, err := readAgain(ctx, c.log(), RetentionDurable+" CONSUMER.CREATE", durableLimitOf(ctx), func() (*nats.ConsumerInfo, error) {
		return r.createConsumer(ctx, Stream, RetentionDurableConfig())
	})
	eventline.APIError("Client.ensureRetentionDurable", "CONSUMER.CREATE", err)
	var api *nats.APIError
	if errors.As(err, &api) && api.ErrorCode == nats.ErrorCode(jetstream.JSErrCodeConsumerExists) {
		return fmt.Errorf("the durable %s %w: %w", RetentionDurable, errRetentionDurableDiffers, err)
	}
	if err != nil {
		return err
	}
	return awaitDurableLeader(ctx, c.log(), r, info)
}

func consumerFilters(cfg nats.ConsumerConfig) []string {
	filters := slices.Clone(cfg.FilterSubjects)
	if cfg.FilterSubject != "" {
		filters = append(filters, cfg.FilterSubject)
	}
	if len(filters) == 0 {
		return []string{">"}
	}
	return filters
}

func olderRetentionDurables(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext) ([]*nats.ConsumerInfo, error) {
	var older []*nats.ConsumerInfo
	for generation := 1; generation < streamConfigGeneration; generation++ {
		name := RetentionDurableName(generation)
		info, err := readDurable(ctx, logger, js, name)
		eventline.APIError("olderRetentionDurables", "CONSUMER.INFO", err)
		if errors.Is(err, nats.ErrConsumerNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the older retention durable %s: %w", name, err)
		}
		older = append(older, info)
	}
	return older, nil
}

func retireOlderRetentionDurables(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, older []*nats.ConsumerInfo) error {
	own := streamCarriedSubjects
	for _, info := range older {
		name := info.Name
		outside := slices.DeleteFunc(consumerFilters(info.Config), func(filter string) bool {
			return slices.ContainsFunc(own, func(pattern string) bool { return SubjectContains(pattern, filter) })
		})
		if len(outside) > 0 {
			logger.Warn("envoy nats older retention durable left in place: it keeps subjects this generation's does not",
				slog.String("stream", Stream), slog.String("durable", name), slog.Any("outside", outside))
			continue
		}
		err := js.DeleteConsumer(Stream, name, nats.Context(ctx))
		eventline.APIError("retireOlderRetentionDurables", "CONSUMER.DELETE", err)
		if err != nil && !errors.Is(err, nats.ErrConsumerNotFound) {
			return fmt.Errorf("delete the older retention durable %s: %w", name, err)
		}
		logger.Info("envoy nats older retention durable deleted", slog.String("stream", Stream), slog.String("durable", name),
			slog.String("kept_by", RetentionDurable))
	}
	return nil
}

func coveringFilters(older []*nats.ConsumerInfo) []string {
	filters := slices.Clone(streamCarriedSubjects)
	for _, info := range older {
		filters = append(filters, consumerFilters(info.Config)...)
	}
	return filters
}

func uncoveredSubjects(subjects, covering []string) []string {
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
		return slices.ContainsFunc(covering, func(filter string) bool { return SubjectContains(filter, subject) })
	})
}

func (c *Client) ensureRetentionDurableLogged(ctx context.Context, js nats.JetStreamContext, info *nats.StreamInfo) (bool, error) {
	err := c.ensureRetentionDurable(ctx, js)
	switch {
	case err == nil:
		c.retention.confirmed.Store(true)
		return true, nil
	case grantRefused(err) || errors.Is(err, ErrPublishDenied):
		c.retention.refusedUntil.Store(c.ownClock().Now().Add(retentionNoGrantBackoff).UnixNano())
		level := slog.LevelInfo
		if c.retention.interest && info.Config.Retention != nats.InterestPolicy {
			level = slog.LevelWarn
		}
		c.log().Log(ctx, level, "envoy nats stream retention left as it is: this user's grant does not reach its retention durable; it asks again after the backoff",
			slog.String("stream", Stream), slog.String("durable", RetentionDurable), slog.String("retention", info.Config.Retention.String()),
			slog.Duration("backoff", retentionNoGrantBackoff), slog.String("error", err.Error()))
		return false, nil
	case errors.Is(err, errRetentionDurableDiffers):
		if !c.retention.differsLogged.Swap(true) {
			c.log().Error("envoy nats retention durable differs from this build; the stream's retention is left as it is",
				slog.String("stream", Stream), slog.String("durable", RetentionDurable), slog.String("error", err.Error()))
		}
		return false, nil
	}
	return false, err
}

func (c *Client) makesRetentionSteps() bool {
	return c.retention.enabled.Load() && c.ownClock().Now().UnixNano() >= c.retention.refusedUntil.Load()
}

type retentionConfirmedKey struct{}

func (c *Client) withRetentionConfirmed(ctx context.Context) context.Context {
	if !c.retention.confirmed.Load() {
		return ctx
	}
	return context.WithValue(ctx, retentionConfirmedKey{}, true)
}

func leftToTheRetentionDurable(ctx context.Context, info *nats.StreamInfo) bool {
	confirmed, _ := ctx.Value(retentionConfirmedKey{}).(bool)
	return !confirmed && info.Config.Retention == nats.InterestPolicy &&
		MetadataGeneration(info.Config.Metadata, streamGenerationKey) < streamConfigGeneration
}

func leavesStreamAsItIs(ctx context.Context, info *nats.StreamInfo) bool {
	return newerBuild(info) || leftToTheRetentionDurable(ctx, info)
}

func (c *Client) createRetentionDurableFirst(ctx context.Context, js nats.JetStreamContext) error {
	if !c.makesRetentionSteps() {
		return nil
	}
	info, err := readNotificationStream(ctx, c.log(), js)
	eventline.APIError("Client.createRetentionDurableFirst", "STREAM.INFO", err)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if newerBuild(info) {
		return nil
	}
	_, err = c.ensureRetentionDurableLogged(ctx, js, info)
	return err
}

func (c *Client) switchRetention(ctx context.Context, js nats.JetStreamContext, retire bool) error {
	if !c.makesRetentionSteps() {
		return nil
	}
	logger := c.log()
	read := func() (servedStream, error) { return readServedStream(js, Stream) }
	served, err := readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), read)
	eventline.APIError("Client.switchRetention", "STREAM.INFO", err)
	if err != nil {
		return err
	}
	info := served.info
	ofThisBuild := func(info *nats.StreamInfo) bool {
		return MetadataGeneration(info.Config.Metadata, streamGenerationKey) == streamConfigGeneration
	}
	if !ofThisBuild(info) {
		return nil
	}
	if ours, err := c.ensureRetentionDurableLogged(ctx, js, info); !ours || err != nil {
		return err
	}
	switching := c.retention.interest && info.Config.Retention != nats.InterestPolicy && !c.operatorMade
	if !retire && !switching {
		return nil
	}
	older, err := olderRetentionDurables(ctx, logger, js)
	if err != nil {
		return err
	}
	if retire {
		if err := retireOlderRetentionDurables(ctx, logger, js, older); err != nil {
			return err
		}
	}
	if !switching {
		return nil
	}
	served, err = readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), read)
	if err != nil {
		return err
	}
	info = served.info
	if !ofThisBuild(info) {
		return nil
	}
	covering := coveringFilters(older)
	if uncovered := uncoveredSubjects(info.Config.Subjects, covering); len(uncovered) > 0 {
		if !c.retention.uncoveredLogged.Swap(true) {
			logger.Warn("envoy nats stream retention not switched: no retention durable covers these subjects of the stream",
				slog.String("stream", Stream), slog.String("durable", RetentionDurable), slog.Any("uncovered", uncovered))
		}
		return nil
	}
	retained := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if !ofThisBuild(current) || len(uncoveredSubjects(current.Config.Subjects, covering)) > 0 || current.Config.Retention == nats.InterestPolicy {
			return nats.StreamConfig{}, false
		}
		update := current.Config
		update.Retention = nats.InterestPolicy
		return update, true
	}
	update, err := updateStream(ctx, logger, js, info, served.settings, retained, func(again *nats.StreamInfo) bool {
		return again.Config.Retention == nats.InterestPolicy
	})
	switch {
	case err != nil:
		return refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		return nil
	}
	logger.Info("envoy nats stream retention switched; the retention durable keeps the notifications to the stream's age",
		slog.String("stream", Stream), slog.String("from", update.from.Config.Retention.String()), slog.String("to", nats.InterestPolicy.String()),
		slog.String("durable", RetentionDurable), slog.Any("filters", streamCarriedSubjects))
	return nil
}

func (c *Client) HoldRetention() {
	if c.streamConfig == nil {
		return
	}
	c.retention.enabled.Store(true)
	ctx, cancel := c.untilStopped()
	defer cancel()
	if err := c.ensureStreamReported(lookOnce(), ctx, c.Connection(), c.JS(), atStart); err != nil && !c.stopped() {
		c.warnRetentionStep("envoy nats stream not ensured once its retention durable was taken on; the keeper and the next reconnect try again", err)
	}
}

func (c *Client) warnRetentionStep(msg string, err error) {
	c.log().Warn(msg, slog.String("name", c.name), slog.String("stream", Stream), slog.String("durable", RetentionDurable),
		slog.String("error", err.Error()))
}
