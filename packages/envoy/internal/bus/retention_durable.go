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

	"github.com/sjawhar/envoy/internal/contracts"
)

const retentionDurablePrefix = "keep-to-max-age-g"

// RetentionDurable is the name of this generation's retention durable (retentionDurablePrefix).
var RetentionDurable = retentionDurableName(streamConfigGeneration)

func retentionDurableName(generation int) string {
	return retentionDurablePrefix + strconv.Itoa(generation)
}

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

// compiledRetentionFilters are this build's retention durable's filters, built from the subjects
// the stream carries (streamCarriedSubjects) and not from the list every consumer filter takes
// (StreamSubjects): this generation's stream carries neither envoy lane of that list
// (streamFilterLanes), and no build updates a retention durable, so a lane in its filters would
// settle how long the stream keeps the lane's copies once a later generation captures it, which is
// that generation's choice.
var compiledRetentionFilters = retentionFilters(streamCarriedSubjects)

// RetentionDurableConfig is this build's retention durable as a start creates it; no build
// updates it. Nothing reads it, so under interest retention it keeps every message its
// filters cover until the stream's MaxAge.
func RetentionDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        RetentionDurable,
		FilterSubjects: slices.Clone(compiledRetentionFilters),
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
		_, err := r.ConsumerInfo(Stream, RetentionDurable, nats.Context(ctx))
		if !errors.Is(err, nats.ErrConsumerNotFound) {
			return err
		}
	}
	_, err := r.createConsumer(ctx, Stream, RetentionDurableConfig())
	var api *nats.APIError
	if errors.As(err, &api) && api.ErrorCode == nats.ErrorCode(jetstream.JSErrCodeConsumerExists) {
		return fmt.Errorf("the durable %s %w: %w", RetentionDurable, errRetentionDurableDiffers, err)
	}
	return err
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

func olderRetentionDurables(ctx context.Context, js nats.JetStreamContext) ([]*nats.ConsumerInfo, error) {
	var older []*nats.ConsumerInfo
	for generation := 1; generation < streamConfigGeneration; generation++ {
		name := retentionDurableName(generation)
		info, err := js.ConsumerInfo(Stream, name, nats.Context(ctx))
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
	own := compiledRetentionFilters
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
		if err := js.DeleteConsumer(Stream, name, nats.Context(ctx)); err != nil && !errors.Is(err, nats.ErrConsumerNotFound) {
			return fmt.Errorf("delete the older retention durable %s: %w", name, err)
		}
		logger.Info("envoy nats older retention durable deleted", slog.String("stream", Stream), slog.String("durable", name),
			slog.String("kept_by", RetentionDurable))
	}
	return nil
}

func coveringFilters(older []*nats.ConsumerInfo) []string {
	filters := slices.Clone(compiledRetentionFilters)
	for _, info := range older {
		filters = append(filters, consumerFilters(info.Config)...)
	}
	return filters
}

func uncoveredSubjects(subjects, covering []string) []string {
	return slices.DeleteFunc(retentionFilters(subjects), func(subject string) bool {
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
	info, err := readAgain(ctx, c.log(), Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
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
	info, err := readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	if err != nil {
		return err
	}
	if MetadataGeneration(info.Config.Metadata, streamGenerationKey) != streamConfigGeneration {
		return nil
	}
	if ours, err := c.ensureRetentionDurableLogged(ctx, js, info); !ours || err != nil {
		return err
	}
	switching := c.retention.interest && info.Config.Retention != nats.InterestPolicy
	if !retire && !switching {
		return nil
	}
	older, err := olderRetentionDurables(ctx, js)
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
	covering := coveringFilters(older)
	if uncovered := uncoveredSubjects(info.Config.Subjects, covering); len(uncovered) > 0 {
		if !c.retention.uncoveredLogged.Swap(true) {
			logger.Warn("envoy nats stream retention not switched: no retention durable covers these subjects of the stream",
				slog.String("stream", Stream), slog.String("durable", RetentionDurable), slog.Any("uncovered", uncovered))
		}
		return nil
	}
	retained := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if MetadataGeneration(current.Config.Metadata, streamGenerationKey) != streamConfigGeneration ||
			len(uncoveredSubjects(current.Config.Subjects, covering)) > 0 {
			return nats.StreamConfig{}, false
		}
		update := current.Config
		update.Retention = nats.InterestPolicy
		return update, true
	}
	update, err := updateStream(ctx, logger, js, info, retained, func(again *nats.StreamInfo) bool {
		return again.Config.Retention == nats.InterestPolicy
	})
	switch {
	case err != nil:
		return refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		return nil
	}
	logger.Info("envoy nats stream retention switched; the retention durable keeps every non-CI message to the stream's age",
		slog.String("stream", Stream), slog.String("from", update.from.Config.Retention.String()), slog.String("to", nats.InterestPolicy.String()),
		slog.String("durable", RetentionDurable), slog.Any("filters", compiledRetentionFilters))
	return nil
}

// HoldRetention turns the client's retention steps on (retentionHold.enabled) and makes them now,
// as a start makes them (ensureStreamReported at atStart): this generation's retention durable,
// then the stream's full ensure, which a start left at a lower generation if it runs interest
// retention (leftToTheRetentionDurable) and which may replace or remove subjects where a keeper
// pass only adds, then the lower durables' delete and the switch to interest retention when the
// client was configured for it (WithInterestRetention). The caller is the one client whose user
// holds the session consumers' calls (retentionHold). A failure is logged at WARN: the keeper's
// passes make the steps again, and a reconnect's ensure makes the full one. A client that owns no
// stream makes none.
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
