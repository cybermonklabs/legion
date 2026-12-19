package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// AddressedDurable is the unread durable that keeps non-CI messages to the stream's age.
const AddressedDurable = "keep-to-max-age"

// keeperFilters follows the deployed stream's subjects except GitHub CI copies. Reading the
// deployed list also covers subjects added by another build during a rolling release.
func keeperFilters(subjects []string) []string {
	var filters []string
	for _, subject := range subjects {
		if subject == contracts.GithubTopicPrefix+">" {
			filters = append(filters, contracts.GithubFiltersWithoutCI(contracts.GithubTopicPrefix+"*.*")...)
		} else {
			filters = append(filters, subject)
		}
	}
	return filters
}

var addressedFilters = keeperFilters(streamCarriedSubjects)

// AddressedFilters reports every filter subject AddressedDurable is declared with
// (addressedFilters). Each call returns a fresh slice.
func AddressedFilters() []string {
	return slices.Clone(addressedFilters)
}

// AddressedDurableConfig is AddressedDurable as this build declares it: a pull consumer over every
// filter of addressedFilters, with explicit acknowledgements, from the stream's first message, and
// no inactive threshold, so the server never removes it for want of a reader. A durable that
// acknowledged nothing holds every message after its acknowledgement floor, 0, that its filter
// covers (nats-server v2.15.4 server/consumer.go, needAck). Its copies are the stream's.
func AddressedDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:        AddressedDurable,
		FilterSubjects: AddressedFilters(),
		AckPolicy:      nats.AckExplicitPolicy,
		MaxDeliver:     -1,
		DeliverPolicy:  nats.DeliverAllPolicy,
		ReplayPolicy:   nats.ReplayInstantPolicy,
	}
}

// addressedLanes is what an owning client remembers between its passes over AddressedDurable
// (holdAddressedLanes): whether its NATS user's grant refused a read or create of the durable,
// after which it asks no more, since a grant does not change while the process runs. Only a user
// that holds the session consumers' calls (natsgrant.Listener and the grants built on it) reaches
// the durable; the listener beside Dispatch and a host's listener own the stream without them.
type addressedLanes struct {
	refused atomic.Bool
}

// errAddressedDurableFixed is the refusal of a durable of AddressedDurable's name whose
// acknowledgement policy or deliver subject differs from the declaration, which no update can
// change: an operator deletes it, and the next pass creates it as declared.
var errAddressedDurableFixed = errors.New("differs in a setting no update changes")

// ensureAddressedDurable creates the keeper or adds filters it does not yet cover. It never removes
// a deployed filter: under interest retention a removal can delete messages another build needs.
// An unfiltered consumer covers the whole stream and must not be narrowed here.
func ensureAddressedDurable(ctx context.Context, js nats.JetStreamContext, subjects []string) (bool, error) {
	want := AddressedDurableConfig()
	want.FilterSubjects = keeperFilters(subjects)
	info, err := js.ConsumerInfo(Stream, AddressedDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if _, err := js.AddConsumer(Stream, &want, nats.Context(ctx)); err != nil {
			return false, fmt.Errorf("create the durable %s: %w", AddressedDurable, err)
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the durable %s: %w", AddressedDurable, err)
	}
	deployed := info.Config
	if deployed.AckPolicy != want.AckPolicy || deployed.DeliverSubject != "" {
		return false, fmt.Errorf("the durable %s %w: ack_policy %s, deliver_subject %q", AddressedDurable, errAddressedDurableFixed, deployed.AckPolicy, deployed.DeliverSubject)
	}
	filters := slices.Clone(deployed.FilterSubjects)
	if deployed.FilterSubject != "" {
		filters = append(filters, deployed.FilterSubject)
	}
	merged := slices.Clone(filters)
	if len(filters) != 0 {
		for _, subject := range want.FilterSubjects {
			if !slices.ContainsFunc(merged, func(existing string) bool { return SubjectContains(existing, subject) }) {
				merged = append(merged, subject)
			}
		}
	}
	slices.Sort(filters)
	slices.Sort(merged)
	if slices.Equal(filters, merged) && deployed.InactiveThreshold == 0 && deployed.MaxDeliver == -1 {
		return true, nil
	}
	if len(filters) != 0 {
		deployed.FilterSubject, deployed.FilterSubjects = "", merged
	}
	deployed.InactiveThreshold, deployed.MaxDeliver = 0, -1
	if _, err := js.UpdateConsumer(Stream, &deployed, nats.Context(ctx)); err != nil {
		return false, fmt.Errorf("update the durable %s: %w", AddressedDurable, err)
	}
	return true, nil
}

// holdAddressedLanes makes the stream's retention cfg's once AddressedDurable holds the addressed
// lanes, through js: it reads the stream (readAgain), leaves a stream a newer build stamped as it
// is (newerBuild), ensures the durable (ensureAddressedDurable), and only then updates the
// retention, alone, where it differs (updateStream). The durable comes first because a switch to
// interest retention removes at once every stored message no durable then holds: the durable is
// created from the stream's first message, so it holds every addressed message the stream stored
// under its earlier retention. A durable that cannot be ensured leaves the retention as it is, and
// the next pass tries again; it never switches the retention back, since a client whose grant
// cannot read the durable cannot tell a missing one from its own refusal.
//
// It reports whether this call switched the retention. A grant's refusal of the durable's read or
// create is remembered (addressedLanes) and logged once, at WARN where the stream's retention is not
// cfg's yet, and every later call returns at once. Each other failure is returned, for the caller
// to log; nothing else of the stream depends on it. Every stream write of ensureStreamWithConfig and
// keepStream copies the deployed retention (ownedStream), so this is the one writer of it, and an
// earlier build, which leaves the retention to the deployed stream, never writes it back.
func holdAddressedLanes(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, cfg *nats.StreamConfig, lanes *addressedLanes) (bool, error) {
	if lanes.refused.Load() {
		return false, nil
	}
	info, err := readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	if err != nil {
		return false, err
	}
	if newerBuild(info) {
		return false, nil
	}
	if _, err := ensureAddressedDurable(ctx, js, info.Config.Subjects); err != nil {
		if grantRefused(err) || errors.Is(err, ErrPublishDenied) {
			lanes.refused.Store(true)
			level := slog.LevelInfo
			if info.Config.Retention != cfg.Retention {
				level = slog.LevelWarn
			}
			logger.Log(ctx, level, "envoy nats stream retention left as it is: this user's grant does not reach the durable that holds the addressed lanes",
				slog.String("stream", Stream), slog.String("durable", AddressedDurable), slog.String("retention", info.Config.Retention.String()), slog.String("error", err.Error()))
			return false, nil
		}
		var api *nats.APIError
		if errors.As(err, &api) && api.ErrorCode == 10138 {
			logger.Error("envoy nats keeper filter union overlaps", slog.String("stream", Stream),
				slog.String("durable", AddressedDurable), slog.String("error", err.Error()))
		}
		return false, err
	}
	if cfg.Retention != nats.InterestPolicy || info.Config.Retention == cfg.Retention {
		return false, nil
	}
	retained := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if newerBuild(current) {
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
		return false, refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		return false, nil
	}
	logger.Info("envoy nats stream retention switched; the durable that holds the addressed lanes keeps their messages to the stream's age",
		slog.String("stream", Stream), slog.String("from", update.from.Config.Retention.String()), slog.String("to", cfg.Retention.String()),
		slog.String("durable", AddressedDurable), slog.Any("filters", addressedFilters))
	return true, nil
}
