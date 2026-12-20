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

	"github.com/sjawhar/envoy/internal/contracts"
)

// retentionDurablePrefix starts the name of each stream generation's retention durable: an unread
// durable that keeps every non-CI message until the stream's MaxAge once the stream runs interest
// retention. The generation is part of the name, so a build creates only its own durable and never
// updates one another build made.
const retentionDurablePrefix = "keep-to-max-age-g"

// RetentionDurable is this build's retention durable, keep-to-max-age-g<streamConfigGeneration>.
var RetentionDurable = retentionDurableName(streamConfigGeneration)

func retentionDurableName(generation int) string {
	return retentionDurablePrefix + strconv.Itoa(generation)
}

// retentionFilters are the filters of the retention durable for a stream that carries subjects:
// each subject as it is, except notifications.github.>, which becomes every GitHub kind but ci
// (contracts.GithubFiltersWithoutCI). The stream refuses overlapping subjects, so these filters
// never overlap, which nats-server requires of one consumer's filters (error 10138).
func retentionFilters(subjects []string) []string {
	var filters []string
	for _, subject := range subjects {
		if subject == contracts.GithubTopicPrefix+">" {
			filters = append(filters, contracts.GithubFiltersWithoutCI(contracts.GithubTopicPrefix+"*.*")...)
			continue
		}
		filters = append(filters, subject)
	}
	return filters
}

// compiledRetentionFilters are this build's retention filters, from its own compiled subjects
// (streamCarriedSubjects), never from the server. Changing them, a new GitHub kind included, takes
// a new stream generation (streamConfigGeneration), so two builds never give one name two filter
// sets.
var compiledRetentionFilters = retentionFilters(streamCarriedSubjects)

// RetentionFilters reports this build's retention filters. Each call returns a fresh slice.
func RetentionFilters() []string {
	return slices.Clone(compiledRetentionFilters)
}

// RetentionDurableConfig is this build's retention durable: a pull durable nothing reads, over
// RetentionFilters, from the stream's first message, with explicit acknowledgements, no delivery
// limit and no inactive threshold.
func RetentionDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        RetentionDurable,
		FilterSubjects: RetentionFilters(),
		AckPolicy:      nats.AckExplicitPolicy,
		MaxDeliver:     -1,
		DeliverPolicy:  nats.DeliverAllPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
	}
}

// retentionHold is what the owning client's retention steps remember: a grant's refusal of the
// retention durable, after which they ask no more, and whether a durable of this build's name with
// another configuration was already logged, so the keeper's passes log it once.
type retentionHold struct {
	refused       atomic.Bool
	differsLogged atomic.Bool
}

var errRetentionDurableDiffers = errors.New("exists with filters or settings this build does not declare")

// ensureRetentionDurable creates this build's retention durable when the stream has none of its
// name, and never changes one of another configuration. The create goes through js, the client's
// own handle, which answers a refusal of the request's subject at once (readsOwnRefusals): a grant
// that reads the durable but may not create it ends the step rather than leaving it waiting for an
// answer the server never sends. nats-server answers a create of a durable that exists with the
// same configuration with the durable, so two listeners of one build that create together both
// succeed. One of another configuration is refused here, after this read, and changes nothing; one
// another process makes between this read and the create could only be this build's own, as the
// generation names the durable (RetentionDurable), so the create changes nothing either.
func (c *Client) ensureRetentionDurable(ctx context.Context, js nats.JetStreamContext) error {
	want := RetentionDurableConfig()
	info, err := js.ConsumerInfo(Stream, RetentionDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		_, err = js.AddConsumer(Stream, &want, nats.Context(ctx))
		if errors.Is(err, nats.ErrConsumerNameAlreadyInUse) {
			return fmt.Errorf("the durable %s %w", RetentionDurable, errRetentionDurableDiffers)
		}
		return err
	}
	if err != nil {
		return err
	}
	if !sameRetentionDurable(info.Config, want) {
		return fmt.Errorf("the durable %s %w", RetentionDurable, errRetentionDurableDiffers)
	}
	return nil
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

func sameRetentionDurable(got, want nats.ConsumerConfig) bool {
	gotFilters, wantFilters := consumerFilters(got), consumerFilters(want)
	slices.Sort(gotFilters)
	slices.Sort(wantFilters)
	return slices.Equal(gotFilters, wantFilters) && got.AckPolicy == want.AckPolicy && got.MaxDeliver == want.MaxDeliver &&
		got.DeliverPolicy == want.DeliverPolicy && got.DeliverSubject == "" && got.InactiveThreshold == 0
}

// retireOlderRetentionDurables deletes each lower generation's retention durable whose every filter
// lies inside one of this build's filters (SubjectContains). It runs only after this build's durable
// exists: that durable then wants every message the older one does, so under interest retention the
// delete removes no message. An older durable that keeps a subject this build's does not is left in
// place and logged at WARN; removing it is an operator's step.
func retireOlderRetentionDurables(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext) error {
	own := RetentionFilters()
	for generation := 1; generation < streamConfigGeneration; generation++ {
		name := retentionDurableName(generation)
		info, err := js.ConsumerInfo(Stream, name, nats.Context(ctx))
		if errors.Is(err, nats.ErrConsumerNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the older retention durable %s: %w", name, err)
		}
		outside := slices.DeleteFunc(consumerFilters(info.Config), func(filter string) bool {
			return slices.ContainsFunc(own, func(pattern string) bool { return SubjectContains(pattern, filter) })
		})
		if len(outside) > 0 {
			logger.Warn("envoy nats older retention durable left in place: it keeps subjects this generation's does not",
				slog.String("stream", Stream), slog.String("durable", name), slog.Any("outside", outside))
			continue
		}
		if err := js.DeleteConsumer(Stream, name, nats.Context(ctx)); err != nil && !errors.Is(err, nats.ErrConsumerNotFound) {
			return fmt.Errorf("delete the older retention durable %s: %w", name, err)
		}
		logger.Info("envoy nats older retention durable deleted", slog.String("stream", Stream), slog.String("durable", name),
			slog.String("kept_by", RetentionDurable))
	}
	return nil
}

// ensureRetentionDurableLogged ensures this build's retention durable (ensureRetentionDurable) on
// the stream info read. It reports whether the durable is this build's. A grant that refuses the
// durable is remembered and logged once, at WARN only when cfg asks for interest retention the
// stream does not have yet. A durable of this build's name with another configuration is logged
// once at ERROR. Neither is returned as an error, so a keeper pass does not log them again.
func (c *Client) ensureRetentionDurableLogged(ctx context.Context, js nats.JetStreamContext, info *nats.StreamInfo, cfg *nats.StreamConfig) (bool, error) {
	err := c.ensureRetentionDurable(ctx, js)
	switch {
	case err == nil:
		return true, nil
	case grantRefused(err) || errors.Is(err, ErrPublishDenied):
		c.retention.refused.Store(true)
		level := slog.LevelInfo
		if cfg.Retention == nats.InterestPolicy && info.Config.Retention != nats.InterestPolicy {
			level = slog.LevelWarn
		}
		c.log().Log(ctx, level, "envoy nats stream retention left as it is: this user's grant does not reach its retention durable",
			slog.String("stream", Stream), slog.String("durable", RetentionDurable), slog.String("retention", info.Config.Retention.String()), slog.String("error", err.Error()))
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

// createRetentionDurableFirst creates this build's retention durable before a start or a
// reconnect writes the stream, when the stream exists and no newer generation stamped it. A
// stream that runs interest retention would otherwise drop each message on a subject that write
// adds until the durable exists. nats-server takes a filter on a subject the stream does not
// carry yet. A stream that does not exist yet is created at limits retention (ensureStreamWithConfig),
// and holdRetention makes the durable after it.
func (c *Client) createRetentionDurableFirst(ctx context.Context, js nats.JetStreamContext, cfg *nats.StreamConfig) error {
	if c.retention.refused.Load() {
		return nil
	}
	info, err := readAgain(ctx, c.log(), Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	if errors.Is(err, nats.ErrStreamNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if MetadataGeneration(info.Config.Metadata, streamGenerationKey) > streamConfigGeneration {
		return nil
	}
	_, err = c.ensureRetentionDurableLogged(ctx, js, info, cfg)
	return err
}

// holdRetention ensures this build's retention durable, at a start (retire) deletes the lower
// generations' durables it covers, and then, when cfg asks for interest retention, switches the
// stream to it. The durable exists before the switch, so the switch removes no non-CI message. A
// build leaves the durables and the retention alone on a stream another generation stamped.
func (c *Client) holdRetention(ctx context.Context, js nats.JetStreamContext, cfg *nats.StreamConfig, retire bool) error {
	if c.retention.refused.Load() {
		return nil
	}
	logger := c.log()
	info, err := readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	if err != nil {
		return err
	}
	if MetadataGeneration(info.Config.Metadata, streamGenerationKey) != streamConfigGeneration {
		return nil
	}
	if ours, err := c.ensureRetentionDurableLogged(ctx, js, info, cfg); !ours || err != nil {
		return err
	}
	if retire {
		if err := retireOlderRetentionDurables(ctx, logger, js); err != nil {
			return err
		}
	}
	if cfg.Retention != nats.InterestPolicy || info.Config.Retention == cfg.Retention {
		return nil
	}
	retained := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if MetadataGeneration(current.Config.Metadata, streamGenerationKey) != streamConfigGeneration {
			return nats.StreamConfig{}, false
		}
		update := current.Config
		update.Retention = cfg.Retention
		return update, true
	}
	update, err := updateStream(ctx, logger, js, info, retained, func(again *nats.StreamInfo) bool {
		return again.Config.Retention == cfg.Retention
	})
	switch {
	case err != nil:
		return refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		return nil
	}
	logger.Info("envoy nats stream retention switched; the retention durable keeps every non-CI message to the stream's age",
		slog.String("stream", Stream), slog.String("from", update.from.Config.Retention.String()), slog.String("to", cfg.Retention.String()),
		slog.String("durable", RetentionDurable), slog.Any("filters", compiledRetentionFilters))
	return nil
}
