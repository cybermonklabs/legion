package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	consumerAckWait           = 6 * time.Second
	consumerMaxAckPending     = 256
	consumerMaxDeliver        = 20
	durableMaxDeliver         = 200
	consumerInactiveThreshold = 7 * 24 * time.Hour
)

var consumerAckWaitBuild string

func listenerConsumerAckWait() time.Duration {
	if consumerAckWaitBuild == "" {
		return consumerAckWait
	}
	wait, err := time.ParseDuration(consumerAckWaitBuild)
	if err != nil || wait <= 0 {
		panic("main.consumerAckWaitBuild is " + strconv.Quote(consumerAckWaitBuild) + ", which is no positive duration")
	}
	return wait
}

func applyListenerConsumerPolicy(config *nats.ConsumerConfig) {
	config.FilterSubject = consumerFilterAll
	config.FilterSubjects = nil
	config.AckPolicy = nats.AckExplicitPolicy
	config.AckWait = listenerConsumerAckWait()
	config.BackOff = nil
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = durableMaxDeliver
	config.InactiveThreshold = consumerInactiveThreshold
}

const consumerFilterAll = ">"

var errListenerDurableRefused = errors.New("listener durable refused")

const durableRefusedLine = "subscribe refused, shutting down"

func listenerDurableRefusal(consumer string, config nats.ConsumerConfig) error {
	var settings []string
	if config.Heartbeat != 0 {
		settings = append(settings, fmt.Sprintf("an idle heartbeat of %s", config.Heartbeat))
	}
	if config.AckPolicy != nats.AckExplicitPolicy {
		settings = append(settings, fmt.Sprintf("ack policy %s", config.AckPolicy))
	}
	if len(settings) == 0 {
		return nil
	}
	without := "that setting"
	if len(settings) > 1 {
		without = "those settings"
	}
	return fmt.Errorf("%w: durable consumer %s has %s, which the listener's consumer policy forbids and NATS cannot change in place; "+
		"deleting it lets the listener recreate it at deliver policy new, which skips every message stored before the create, "+
		"including any the old durable had not acked, so to keep its cursor recreate it from its own config without %s, "+
		"at deliver policy by_start_sequence with opt_start_seq one past its ack_floor.stream_seq (packages/envoy/deploy/README.md, Recreating a listener's durable)",
		errListenerDurableRefused, consumer, strings.Join(settings, " and "), without)
}

func listenerDurable(ctx context.Context, client *bus.Client, consumer string) (*nats.ConsumerInfo, error) {
	return readListenerDurable(ctx, client, consumer, nil, "")
}

func readListenerDurable(ctx context.Context, client *bus.Client, consumer string, acquisition *bindAcquisition, own string) (*nats.ConsumerInfo, error) {
	var (
		info *nats.ConsumerInfo
		at   time.Time
		err  error
	)
	if acquisition == nil {
		info, err = durableInfo(ctx, client, consumer)
	} else {
		info, at, err = durableInfoWithTime(ctx, client, consumer)
	}
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return nil, err
	}
	acquisition.read(info, at, own)
	return info, nil
}

type durableReach int

const (
	durableRead durableReach = iota
	durableReceivable
)

func attemptListenerDurable(ctx context.Context, client *bus.Client, consumer string, reach durableReach, acquisition *bindAcquisition, own string) (*nats.ConsumerInfo, string, error) {
	if reach != durableRead {
		if err := openDurableMarker(ctx, client); err != nil {
			return nil, "subscribe to", err
		}
	}
	info, err := readListenerDurable(ctx, client, consumer, acquisition, own)
	if err != nil {
		return nil, "read", err
	}
	if info == nil {
		info, err = createListenerDurable(ctx, client, consumer, acquisition, own)
		if err != nil {
			return nil, "create", err
		}
	}
	if reach == durableReceivable && !info.PushBound {
		info, err = correctListenerDurable(ctx, client, consumer, info)
		if err != nil {
			return nil, "correct the policy of", err
		}
	}
	return info, "", nil
}

func openDurableMarker(ctx context.Context, client *bus.Client) error {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	return client.OpenMarker(ctx)
}

func createListenerDurable(ctx context.Context, client *bus.Client, consumer string, acquisition *bindAcquisition, own string) (*nats.ConsumerInfo, error) {
	if client.ConsumerNames() == consumernames.ModeFresh {
		physical, err := ensureFreshDurable(ctx, client, consumer, acquisition, own)
		if err != nil {
			return nil, err
		}
		info, err := client.JS().ConsumerInfo(bus.Stream, physical, nats.Context(ctx))
		eventline.APIError("createListenerDurable", "CONSUMER.INFO", err)
		return info, err
	}
	if acquisition != nil {
		readCtx, cancel := boundedContext(ctx)
		defer cancel()
		at, err := client.StreamInfoTime(bus.Stream, nats.Context(readCtx))
		if err != nil {
			return nil, err
		}
		acquisition.readMissing(at)
	}
	config := listenerDurableConfig(client, consumer)
	config.DeliverPolicy = nats.DeliverNewPolicy
	if err := openDurableMarker(ctx, client); err != nil {
		return nil, err
	}
	info, err := client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
	eventline.APIError("createListenerDurable", "CONSUMER.CREATE", err)
	return info, err
}

func correctListenerDurable(ctx context.Context, client *bus.Client, consumer string, info *nats.ConsumerInfo) (*nats.ConsumerInfo, error) {
	if client.ConsumerNames() == consumernames.ModeFresh {
		return correctFreshDurable(ctx, client, consumer, info)
	}
	corrected := info.Config
	applyListenerConsumerPolicy(&corrected)
	if reflect.DeepEqual(corrected, info.Config) {
		return info, nil
	}
	if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	updated, err := client.JS().UpdateConsumer(bus.Stream, &corrected, nats.Context(ctx))
	eventline.APIError("correctListenerDurable", "CONSUMER.CREATE", err)
	return updated, err
}

func listenerDurableConfig(client *bus.Client, name string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{Durable: name, DeliverSubject: client.Connection().NewInbox()}
	applyListenerConsumerPolicy(&config)
	return config
}

var errDurableUnbound = errors.New("not bound to this listener's subscription")

const durableProbeConfirm = 250 * time.Millisecond

type durableVerdict uint8

const (
	durableDeliver durableVerdict = iota
	durableAcknowledge
	durableHoldForConsumer
	durableUndecided
)

func durableNeedsDelivery(cfg listenerDeliveryHandlerConfig, subject string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if bus.ListenerOwnLaneOf(subject) != "" || bus.IsReaderOwnLane(subject) {
		return durableAcknowledge, 0
	}
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return durableDeliver, 0
	}
	if session, underForm := formSession(subject); underForm {
		if session == "" {
			return durableAcknowledge, 0
		}
		return agentSubjectNeedsDelivery(cfg, session, storedSeq, heldForConsumer)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return agentSubjectNeedsDelivery(cfg, agentSubjectSession(subject), storedSeq, heldForConsumer)
	}
	if cfg.undecided.unread(cfg) != nil && !bus.IsLegionWakeSubject(subject) {
		return durableUndecided, 0
	}
	return followedTopicNeedsDelivery(cfg, subject, storedSeq)
}

func followedTopicNeedsDelivery(cfg listenerDeliveryHandlerConfig, subject string, storedSeq uint64) (durableVerdict, int) {
	var interval time.Time
	var overlapsPrivate bool
	wakeOwed := func(sessionID string) bool {
		if interval.IsZero() {
			interval = cfg.now().Truncate(followedWakeInterval)
			overlapsPrivate = bus.OverlapsPrivateStreamSubject(subject)
		}
		key := followedWakeKey{session: sessionID, subject: subject}
		return followedWakeOwed(cfg, interval, key, overlapsPrivate)
	}
	if cfg.edge == nil && cfg.registry.AnyStopped(subject, wakeOwed) {
		return durableDeliver, 0
	}
	skipped := 0
	for _, interest := range cfg.registry.Match(cfg.machineID, subject) {
		if cfg.edge == nil {
			if _, state := cfg.sessions.Lookup(interest.SessionID); state == session.Gone && wakeOwed(interest.SessionID) {
				return durableDeliver, 0
			}
		}
		if skipLeftOutInterest(cfg.logger, interest, subject) {
			continue
		}
		entry, err := cfg.sessions.Get(interest.SessionID)
		if err != nil || !entry.ConsumerHoldsStored(storedSeq) {
			return durableDeliver, 0
		}
		skipped++
	}
	return durableAcknowledge, skipped
}

func agentSubjectNeedsDelivery(cfg listenerDeliveryHandlerConfig, sessionID string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if heldForConsumer {
		return durableHoldForConsumer, 0
	}
	interest, _ := cfg.registry.CachedInterest(sessionID)
	entry, state := cfg.sessions.Lookup(sessionID)
	recorded := notGone(state)
	reads := func() bool { return readsSessionConsumers(cfg) }
	left := session.LeavesAgentMessage(cfg.machineID, &interest, recorded, reads)
	switch {
	case recorded && !left && entry.ConsumerHoldsStored(storedSeq) && reads():
		return durableHoldForConsumer, 0
	case recorded:
		return durableAcknowledge, 1
	case left:
		return durableAcknowledge, 0
	}
	return durableDeliver, 0
}

func agentSubjectSession(subject string) string {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session
	}
	if twin, ok := contracts.LegacyTwin(subject); ok {
		subject = twin
	}
	return strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
}
