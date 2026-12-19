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
	"github.com/sjawhar/envoy/listenerwire"
)

// AddressedDurable is the stream's durable that nothing reads. Its filter covers each lane whose
// message is addressed to one reader who may be away (addressedFilters), and it never acknowledges
// a message, so under the stream's interest retention (streamCfg) it holds each of those messages
// until the stream's MaxAge removes it. Every other message leaves the stream once each durable
// whose filter covers it has acknowledged it, and at once when none covers it: a reader that
// stores what it reads (ClickHouse's, Dispatch's and each daemon's durables) holds its own
// subjects while it is away. A session's own consumer is deleted when the session stops, so what a
// session that comes back is handed is what this durable held for it, and whatever another
// durable has not yet acknowledged. The owning listener's start and its keeper create it before
// they switch the retention, and create it again when it is gone (holdAddressedLanes).
const AddressedDurable = "addressed-lanes"

// addressedFilters are the lanes AddressedDurable holds: each one's message is for one reader who
// may be away when it is stored, or is read back by the sequence a duplicate verdict names, which
// needs the copy to stay as long as the stream's duplicate window lasts:
//   - each session's inbox, in both forms, with the forwards of the role messages its session
//     holds (contracts.AgentSubject), and a team's topic;
//   - the failed-delivery report of either;
//   - the listener's kept lane, which holds a role message no live session could take for the
//     role's next holder, the resume lane and the takeover lane (listenerOwnStreamLanes);
//   - a hand-off to a stopped Legion agent (listenerwire.LegionHandoffSubject), whose stored copy
//     the send route reads back on a duplicate (cmd/listener's answerHandedOff);
//   - the wake reports, the shared subject (LegionWakeTopic), whose copy a second listener reads
//     back (cmd/listener's storeWakeCopies), and each project's (IsLegionWakeSubject);
//   - an earlier daemon's notice for one project's controller (ControllerNoticeRole);
//   - a session's GhostWispr dictation (contracts.GhostWisprSubject);
//   - a person's Slack and WhatsApp messages (contracts.SlackSubject, contracts.WhatsappSubject),
//     which an agent follows rather than receives on its inbox, so a controller that stopped
//     reads those sent while it was away.
//
// A role message itself goes over core NATS and is never stored (RoleLane), so its stored forms are
// the forward on its holder's inbox and its copy on the kept lane.
var addressedFilters = []string{
	contracts.AgentTopicPrefix + ">",
	NotificationTopicPrefix + "team.>",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + NotificationTopicPrefix + "team.>",
	KeptTopicPrefix + ">",
	SessionResumeSubjectPrefix + ">",
	TakeoverSubjectPrefix + ">",
	listenerwire.LegionHandoffSubject("*", ">"),
	LegionWakeTopic,
	contracts.LegionNoticeTopicPrefix + "*.wake",
	contracts.LegionNoticeTopicPrefix + "*" + contracts.ControllerNoticeSuffix,
	contracts.GhostWisprTopicPrefix + ">",
	NotificationTopicPrefix + "slack.>",
	NotificationTopicPrefix + "whatsapp.>",
}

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

// ensureAddressedDurable creates AddressedDurable when the stream has none, and puts back its
// filters and its inactive threshold where they differ from the declaration, through js: an update
// changes neither its acknowledgement floor nor what it holds. It reports whether the durable holds
// the addressed lanes afterwards. A durable whose acknowledgement policy or deliver subject differs
// is left as it is and reported with errAddressedDurableFixed: it may hold nothing.
func ensureAddressedDurable(ctx context.Context, js nats.JetStreamContext) (bool, error) {
	want := AddressedDurableConfig()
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
	slices.Sort(filters)
	if slices.Equal(filters, slices.Sorted(slices.Values(want.FilterSubjects))) && deployed.InactiveThreshold == 0 {
		return true, nil
	}
	deployed.FilterSubject, deployed.FilterSubjects, deployed.InactiveThreshold = "", want.FilterSubjects, 0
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
	if _, err := ensureAddressedDurable(ctx, js); err != nil {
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
		return false, err
	}
	if info.Config.Retention == cfg.Retention {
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
