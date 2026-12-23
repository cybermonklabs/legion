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

// retentionDurablePrefix starts the name of each stream generation's retention durable: an unread
// durable that keeps every non-CI message until the stream's MaxAge once the stream runs interest
// retention. The generation is part of the name, so a build creates only its own durable and never
// updates one another build made.
const retentionDurablePrefix = "keep-to-max-age-g"

// RetentionDurable is the name of this generation's retention durable (retentionDurablePrefix).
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

// retentionHold is what the owning client's retention steps remember. enabled says the client makes
// them at all (withRetentionDurable, HoldRetention): only a listener whose user holds the session
// consumers' calls does, as only it creates ClickHouse's durable. interest says they switch the
// stream to interest retention (WithInterestRetention); it is set once, as the client starts.
// confirmed says this generation's durable exists, created or found by this client; until it does,
// the client writes no newer generation onto a stream that runs interest retention
// (leftToTheRetentionDurable). refusedUntil is when a grant's refusal of the durable stops holding
// the steps back, differsLogged whether a durable of this build's name with another configuration
// was already logged, and uncoveredLogged whether a switch left undone for a subject no retention
// durable covers was.
type retentionHold struct {
	enabled         atomic.Bool
	interest        bool
	confirmed       atomic.Bool
	refusedUntil    atomic.Int64
	differsLogged   atomic.Bool
	uncoveredLogged atomic.Bool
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

// olderRetentionDurables reads each lower generation's retention durable still on the stream, one
// name per earlier generation, generation 1 on. A start's retire and the switch's coverage check
// both take this one list, so they judge the same durables.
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

// retireOlderRetentionDurables deletes each of older whose every filter lies inside one of this
// build's filters (SubjectContains). It runs only after this build's durable exists: that durable
// then wants every message the older one does, so under interest retention the delete removes no
// message. An older durable that keeps a subject this build's does not is left in place and logged
// at WARN; removing it is an operator's step. It runs at a start, not at each keeper pass.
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

// coveringFilters are the filters each subject of the stream must lie inside before the switch to
// interest retention: this build's retention filters and those of each of older. A durable of older
// that retire deleted adds nothing, since its filters all lie inside this build's.
func coveringFilters(older []*nats.ConsumerInfo) []string {
	filters := slices.Clone(compiledRetentionFilters)
	for _, info := range older {
		filters = append(filters, consumerFilters(info.Config)...)
	}
	return filters
}

// uncoveredSubjects are the stream's subjects, notifications.github.> taken as its kinds but ci
// (retentionFilters), that lie inside no filter of covering. Under interest retention a message on
// one of them would be removed as it is stored unless another consumer wants it.
func uncoveredSubjects(subjects, covering []string) []string {
	return slices.DeleteFunc(retentionFilters(subjects), func(subject string) bool {
		return slices.ContainsFunc(covering, func(filter string) bool { return SubjectContains(filter, subject) })
	})
}

// ensureRetentionDurableLogged ensures this build's retention durable (ensureRetentionDurable) on
// the stream info read, and reports whether the durable is this build's. A grant that refuses the
// durable holds the steps back for retentionNoGrantBackoff and is logged once per refusal, at WARN
// when the client asks for interest retention the stream does not have yet. A durable of this
// build's name with another configuration is logged once at ERROR. Neither is returned as an
// error, so a keeper pass does not log them again.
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

// retentionConfirmedKey carries the client's confirmed durable into the stream writes, which are
// package functions that take no client (ensureStreamWithConfig, keepStream).
type retentionConfirmedKey struct{}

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

func leavesStreamAsItIs(ctx context.Context, info *nats.StreamInfo) bool {
	return newerBuild(info) || leftToTheRetentionDurable(ctx, info)
}

// createRetentionDurableFirst creates this build's retention durable before a start, a reconnect
// or a keeper pass writes the stream, when the stream exists and no newer generation stamped it,
// so the durable covers every subject that write adds before the write lands. nats-server takes a
// filter on a subject the stream does not carry yet. A stream that does not exist yet is created at
// limits retention (ensureStreamWithConfig), and switchRetention makes the durable after it.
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

// switchRetention ensures this build's retention durable, when retire deletes the lower
// generations' durables it covers (a start's step, not a keeper pass's), and then, when the client
// asks for interest retention (retentionHold.interest), switches the stream to it, but only while
// each of the stream's subjects but GitHub's ci kind lies inside a filter of this durable or of a
// lower one still on the stream (uncoveredSubjects): a subject added by hand, or by a build this
// one does not know, leaves the retention as it is with one WARN. So the switch removes no non-CI
// message. A build leaves the durables and the retention alone on a stream another generation
// stamped.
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
