package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

// retentionNoGrantBackoff is how long the retention steps wait after a grant refused the retention
// durable before they ask again, as the keeper waits after a refused bucket update.
const retentionNoGrantBackoff = 10 * time.Minute

// retentionHold is what the owning client's retention steps remember. enabled says the client makes
// them at all (WithRetentionDurable, HoldRetention): only a listener whose user holds the session
// consumers' calls does, as only it creates ClickHouse's durable. confirmed says this generation's
// durable exists, created or found by this client; until it does, the client writes no newer
// generation onto a stream that runs interest retention (leftToTheRetentionDurable). refusedUntil is
// when a grant's refusal of the durable stops holding the steps back, and differsLogged whether a
// durable of this build's name with another configuration was already logged.
type retentionHold struct {
	enabled       atomic.Bool
	confirmed     atomic.Bool
	refusedUntil  atomic.Int64
	differsLogged atomic.Bool
}

var errRetentionDurableDiffers = errors.New("exists with filters or settings this build does not declare")

// ensureRetentionDurable makes sure this build's retention durable exists. Before the client has
// confirmed it (retentionHold.confirmed), it sends the durable as one create with action create
// (refusalReads.createConsumer), through the client's own handle, so a grant that may not create
// it ends the step at once. nats-server answers a create of a durable it holds or is creating with
// the same configuration with that durable, so two listeners of one build that start together
// both succeed at once; and it refuses one of another configuration with JSConsumerAlreadyExists
// (10148), changing nothing. A read before that first create would let two such listeners send a
// create and an update of a durable still being created, whose answer can be left unsent until the
// request's own wait ends. Once confirmed, each step reads the durable and creates it again only
// when it is gone: a create of an existing durable is a proposal to the cluster's metadata group,
// which a keeper pass every 30 seconds would make for nothing.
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

// retireOlderRetentionDurables deletes each lower generation's retention durable whose every filter
// lies inside one of this build's filters (SubjectContains). It runs only after this build's durable
// exists: that durable then wants every message the older one does, so under interest retention the
// delete removes no message. An older durable that keeps a subject this build's does not is left in
// place and logged at WARN; removing it is an operator's step. It reads one name per earlier
// generation, generation 1 on, and runs at a start, not at each keeper pass.
func retireOlderRetentionDurables(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext) error {
	own := compiledRetentionFilters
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
// the stream info read, and reports whether the durable is this build's. A grant that refuses the
// durable holds the steps back for retentionNoGrantBackoff and is logged once per refusal, at WARN
// when cfg asks for interest retention the stream does not have yet. A durable of this build's
// name with another configuration is logged once at ERROR. Neither is returned as an error, so a
// keeper pass does not log them again.
func (c *Client) ensureRetentionDurableLogged(ctx context.Context, js nats.JetStreamContext, info *nats.StreamInfo, cfg *nats.StreamConfig) (bool, error) {
	err := c.ensureRetentionDurable(ctx, js)
	switch {
	case err == nil:
		c.retention.confirmed.Store(true)
		return true, nil
	case grantRefused(err) || errors.Is(err, ErrPublishDenied):
		c.retention.refusedUntil.Store(c.ownClock().Now().Add(retentionNoGrantBackoff).UnixNano())
		level := slog.LevelInfo
		if cfg.Retention == nats.InterestPolicy && info.Config.Retention != nats.InterestPolicy {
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

// retentionSteps reports whether the client makes its retention steps now: it makes them at all
// (retentionHold.enabled), and no grant refusal holds them back.
func (c *Client) retentionSteps() bool {
	return c.retention.enabled.Load() && c.ownClock().Now().UnixNano() >= c.retention.refusedUntil.Load()
}

// retentionConfirmedKey marks a context whose stream writes may raise the generation of a stream
// that runs interest retention (withRetentionConfirmed, leftToTheRetentionDurable).
type retentionConfirmedKey struct{}

// withRetentionConfirmed is ctx for a stream ensure or a keeper pass of a client that has
// confirmed this generation's retention durable (retentionHold.confirmed).
func (c *Client) withRetentionConfirmed(ctx context.Context) context.Context {
	if !c.retention.confirmed.Load() {
		return ctx
	}
	return context.WithValue(ctx, retentionConfirmedKey{}, true)
}

// leftToTheRetentionDurable reports whether a stream write made under ctx must leave info as it is:
// the stream runs interest retention and a lower generation stamped it, and ctx's client has not
// confirmed this generation's retention durable. That write would add this generation's subjects
// while no durable covers them, and interest retention would remove each message stored on them
// that no other consumer wants as it is stored. A client of a listener whose user holds no
// retention durable leaves such a stream to the listener whose user does.
func leftToTheRetentionDurable(ctx context.Context, info *nats.StreamInfo) bool {
	confirmed, _ := ctx.Value(retentionConfirmedKey{}).(bool)
	return !confirmed && info.Config.Retention == nats.InterestPolicy &&
		MetadataGeneration(info.Config.Metadata, streamGenerationKey) < streamConfigGeneration
}

// leavesStreamAsItIs reports whether a stream write made under ctx must leave info as it is: a
// newer build stamped it (newerBuild), or it waits for this generation's retention durable
// (leftToTheRetentionDurable).
func leavesStreamAsItIs(ctx context.Context, info *nats.StreamInfo) bool {
	return newerBuild(info) || leftToTheRetentionDurable(ctx, info)
}

// createRetentionDurableFirst creates this build's retention durable before a start, a reconnect
// or a keeper pass writes the stream, when the stream exists and no newer generation stamped it,
// so the durable covers every subject that write adds before the write lands. nats-server takes a
// filter on a subject the stream does not carry yet. A stream that does not exist yet is created at
// limits retention (ensureStreamWithConfig), and holdRetention makes the durable after it.
func (c *Client) createRetentionDurableFirst(ctx context.Context, js nats.JetStreamContext, cfg *nats.StreamConfig) error {
	if !c.retentionSteps() {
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
	_, err = c.ensureRetentionDurableLogged(ctx, js, info, cfg)
	return err
}

// holdRetention ensures this build's retention durable, when retire deletes the lower
// generations' durables it covers (a start's step, not a keeper pass's), and then, when cfg asks for
// interest retention, switches the stream to it. The durable exists before the switch, so the
// switch removes no non-CI message. A build leaves the durables and the retention alone on a
// stream another generation stamped.
func (c *Client) holdRetention(ctx context.Context, js nats.JetStreamContext, cfg *nats.StreamConfig, retire bool) error {
	if !c.retentionSteps() {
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

// HoldRetention makes the client's retention steps from now on (retentionHold.enabled) and makes
// them once at once, as a start makes them (ensureStreamReported at atStart): this generation's
// retention durable, then the stream's full ensure, which a start left at a lower generation if it
// runs interest retention (leftToTheRetentionDurable) and which may replace or remove subjects
// where a keeper pass only adds, then the lower durables' delete and the switch to interest
// retention when the client was configured for it (WithInterestRetention). envoy-listener calls it
// once its user is known, or could not be read, to hold the session consumers' calls, as it creates
// ClickHouse's durable; Dispatch's and a host's listener, whose users hold none, never do. A
// failure is logged at WARN: the keeper's passes make the steps again, and a reconnect's ensure
// makes the full one. A client that owns no stream makes none.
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
