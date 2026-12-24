package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	consumerAckWait           = 60 * time.Second
	consumerMaxAckPending     = 256
	consumerMaxDeliver        = 20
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

func applyListenerConsumerPolicy(config *nats.ConsumerConfig, subjects []string) {
	config.FilterSubject = ""
	config.FilterSubjects = subjects
	config.AckPolicy = nats.AckExplicitPolicy
	config.AckWait = listenerConsumerAckWait()
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = consumerMaxDeliver
	config.InactiveThreshold = consumerInactiveThreshold
}

var errListenerDurableRefused = errors.New("listener durable refused")

func durableRefused(err error) bool {
	return errors.Is(err, errListenerDurableRefused) || errors.Is(err, bus.ErrPublishDenied)
}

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

func listenerDurable(ctx context.Context, client *bus.Client, consumer string, acquisition *bindAcquisition) (*nats.ConsumerInfo, error) {
	info, at, err := durableInfoWithTime(ctx, client, consumer)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		if acquisition != nil {
			at, err := client.StreamInfoTime(bus.Stream)
			if err != nil {
				return nil, err
			}
			acquisition.readMissing(at)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return nil, err
	}
	acquisition.read(info, at, client.SubSubject())
	return info, nil
}

func startListenerSubscription(ctx context.Context, client *bus.Client, consumer string, handler nats.MsgHandler, acquisition *bindAcquisition) (*nats.Subscription, error) {
	subjects := bus.StreamSubjects()
	if client.ConsumerNames() == consumernames.ModeFresh {
		physical, conn, err := ensureFreshDurable(ctx, client, consumer, subjects, acquisition)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conns := connsOf(client, consumer)
		// A reconnect can bind the subscription even when this attempt returns an error.
		conns.subscribed(conn)
		sub, err := conn.Subscribe("", handler, nats.Bind(bus.Stream, physical), nats.ManualAck())
		if err != nil {
			return nil, err
		}
		conns.keepOnly(physical)
		return sub, nil
	}
	if err := ensureFixedDurable(ctx, client, consumer, subjects, acquisition); err != nil {
		return nil, err
	} else if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return client.Subscribe(
		"",
		handler,
		nats.Bind(bus.Stream, consumer),
		nats.ManualAck(),
	)
}

func startListenerSubscriptionWithin(ctx context.Context, client *bus.Client, consumer string, handler nats.MsgHandler, acquisition *bindAcquisition) error {
	attempt := make(chan error, 1)
	go func() {
		_, err := startListenerSubscription(ctx, client, consumer, handler, acquisition)
		attempt <- err
	}()
	var err error
	select {
	case err = <-attempt:
	case <-ctx.Done():
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

func ensureFixedDurable(ctx context.Context, client *bus.Client, consumer string, subjects []string, acquisition *bindAcquisition) error {
	info, err := listenerDurable(ctx, client, consumer, acquisition)
	switch {
	case err != nil:
		return err
	case info == nil:
		config := listenerDurableConfig(client, consumer, subjects)
		config.DeliverPolicy = nats.DeliverNewPolicy
		if err := client.MarkerUnread(); err != nil {
			return err
		}
		_, err := client.JS().AddConsumer(bus.Stream, &config, nats.Context(ctx))
		return err
	}
	return correctListenerDurable(ctx, client, info, subjects)
}

func listenerDurableConfig(client *bus.Client, name string, subjects []string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{Durable: name, DeliverSubject: client.Connection().NewInbox()}
	applyListenerConsumerPolicy(&config, subjects)
	return config
}

func correctListenerDurable(ctx context.Context, client *bus.Client, info *nats.ConsumerInfo, subjects []string) error {
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return err
	}
	corrected := info.Config
	applyListenerConsumerPolicy(&corrected, subjects)
	if reflect.DeepEqual(corrected, info.Config) {
		return nil
	}
	if err := client.MarkerUnread(); err != nil {
		return err
	}
	_, err := client.JS().UpdateConsumer(bus.Stream, &corrected, nats.Context(ctx))
	return err
}

var errListenerDurableBindExhausted = errors.New("listener durable bind exhausted")

const (
	durableBindInterval = 2 * time.Second
	durableBindDeadline = 135 * time.Second
	durableBindLogEvery = 30 * time.Second
)

var durableBindIntervalBuild string

var listenerDurableBindInterval = listenerBuildDuration("durableBindIntervalBuild", durableBindIntervalBuild, durableBindInterval)

type durableBind struct {
	attempts int
	waited   time.Duration
}

func bindStartupListenerDurable(ctx context.Context, clk clock.Clock, d *listenerDeps, handler nats.MsgHandler, logger *logging.Logger, acquisition *bindAcquisition) (durableBind, error) {
	var mayStartDeadline func() bool
	if d.ciStore != nil {
		mayStartDeadline = func() bool { return d.ciStore.CacheServable() || d.ciStore.WatchErr() != nil }
	}
	return bindListenerDurableWithBudgetGate(ctx, clk, d.client, d.consumer, handler, logger, listenerDurableBindInterval, durableBindDeadline, mayStartDeadline, acquisition)
}

func bindListenerDurable(ctx context.Context, clk clock.Clock, client *bus.Client, consumer string, handler nats.MsgHandler, logger *logging.Logger, interval, deadline time.Duration, acquisition *bindAcquisition) (durableBind, error) {
	return bindListenerDurableWithBudgetGate(ctx, clk, client, consumer, handler, logger, interval, deadline, nil, acquisition)
}

func bindListenerDurableWithBudgetGate(ctx context.Context, clk clock.Clock, client *bus.Client, consumer string, handler nats.MsgHandler, logger *logging.Logger, interval, deadline time.Duration, mayStartDeadline func() bool, acquisition *bindAcquisition) (durableBind, error) {
	start := clk.Now()
	deadlineStarted := mayStartDeadline == nil || mayStartDeadline()
	deadlineAt := start.Add(deadline)
	var bind durableBind
	var sentinel string
	sentinelChanged := func(err error) {
		reason, _ := sentinelRefusal(err)
		if reason == sentinel {
			return
		}
		if reason == "" {
			logger.Info("the selection bucket's sentinel no longer refuses the listener's durable",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey), slog.String("was", sentinel))
		} else {
			logger.Error("the listener's durable waits on the selection bucket's sentinel",
				slog.String("bucket", consumernames.SessionBucket), slog.String("key", consumernames.SentinelKey),
				slog.String("reason", reason), slog.String("error", err.Error()))
		}
		sentinel = reason
	}
	bound := func(autoResubscribe bool) (durableBind, error) {
		acquisition.bound(durableSubSubject(client, consumer))
		sentinelChanged(nil)
		logger.Info("durable bound",
			slog.Int("attempts", bind.attempts),
			slog.Int64("waited_ms", bind.waited.Milliseconds()),
			slog.Bool("auto_resubscribe", autoResubscribe),
		)
		return bind, nil
	}
	var logged time.Time
	for {
		if err := ctx.Err(); err != nil {
			bind.waited = clk.Now().Sub(start)
			return bind, err
		}
		bind.attempts++
		err := startListenerSubscriptionWithin(ctx, client, consumer, handler, acquisition)
		now := clk.Now()
		bind.waited = now.Sub(start)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return bind, ctxErr
		}
		if err == nil {
			return bound(false)
		}
		sentinelChanged(err)
		if durableRefused(err) {
			return bind, err
		}
		if !deadlineStarted && mayStartDeadline() {
			deadlineStarted = true
			deadlineAt = now.Add(deadline)
		}
		wait := interval
		if deadlineStarted {
			left := deadlineAt.Sub(now)
			if left <= 0 {
				return bind, fmt.Errorf("%w after %d attempts in %s: %w", errListenerDurableBindExhausted, bind.attempts, bind.waited.Round(time.Millisecond), err)
			}
			wait = min(wait, left)
		}
		if logged.IsZero() || now.Sub(logged) >= durableBindLogEvery {
			logged = now
			logger.Warn("subscribe failed, retrying",
				slog.String("error", err.Error()),
				slog.Int("attempt", bind.attempts),
				slog.String("retry_in", wait.String()),
				slog.String("deadline", deadline.String()),
				slog.Bool("deadline_started", deadlineStarted),
			)
		}
		if err := clk.Sleep(ctx, wait); err != nil {
			bind.waited = clk.Now().Sub(start)
			return bind, err
		}
		if durableSubOK(client, consumer) {
			bind.waited = clk.Now().Sub(start)
			return bound(true)
		}
	}
}

var errDurableUnbound = errors.New("not bound to this listener's subscription")

func durableUnbound(info *nats.ConsumerInfo, client *bus.Client, consumer string) bool {
	if info == nil || !info.PushBound {
		return true
	}
	if client.ConsumerNames() != consumernames.ModeFresh {
		return info.Config.DeliverSubject != client.SubSubject()
	}
	// The fresh mode binds each generation on its own connection (startListenerSubscription).
	held := connsOf(client, consumer).held(info.Name)
	return held == nil || info.Config.DeliverSubject != held.SubSubject()
}

// durableSubOK reports whether the listener's durable subscription is live: the client's own in
// the fixed mode, and in the fresh mode that of the connection its generation is bound on.
func durableSubOK(client *bus.Client, consumer string) bool {
	if client.ConsumerNames() != consumernames.ModeFresh {
		return client.SubOK()
	}
	return connsOf(client, consumer).subscriberOK()
}

func durableSubSubject(client *bus.Client, consumer string) string {
	if client.ConsumerNames() != consumernames.ModeFresh {
		return client.SubSubject()
	}
	if subscriber := connsOf(client, consumer).subscriptionClient(); subscriber != nil {
		return subscriber.SubSubject()
	}
	return ""
}

const durableProbeConfirm = 250 * time.Millisecond

func durableProbe(ctx context.Context, client *bus.Client, consumer string) error {
	for read := range 2 {
		if read > 0 && clock.Real().Sleep(ctx, durableProbeConfirm) != nil {
			return nil
		}
		info, err := durableInfo(ctx, client, consumer)
		if err != nil {
			if errors.Is(err, nats.ErrConsumerNotFound) {
				return err
			}
			return nil
		}
		if !durableUnbound(info, client, consumer) {
			return nil
		}
	}
	return errDurableUnbound
}

const (
	durableRebindInterval = 250 * time.Millisecond
	durableRebindDeadline = 3 * time.Second
)

func awaitDurableBound(ctx context.Context, clk clock.Clock, client *bus.Client, consumer string, interval, deadline time.Duration) error {
	start := clk.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		waited := clk.Now().Sub(start)
		if waited >= deadline {
			return fmt.Errorf("durable %s %w after %s", consumer, errDurableUnbound, waited.Round(time.Millisecond))
		}
		readCtx, cancel := clock.WithShownTimeout(clk, ctx, deadline-waited)
		info, err := durableInfo(readCtx, client, consumer)
		cancel()
		if errors.Is(err, bus.ErrPublishDenied) {
			return fmt.Errorf("read durable %s: %w", consumer, err)
		}
		if err == nil && !durableUnbound(info, client, consumer) {
			return nil
		}
		if err := clk.Sleep(ctx, min(interval, deadline-clk.Now().Sub(start))); err != nil {
			return err
		}
	}
}

type durableVerdict uint8

const (
	durableDeliver durableVerdict = iota
	durableAcknowledge
	durableHoldForConsumer
)

func durableNeedsDelivery(cfg listenerDeliveryHandlerConfig, subject string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return durableDeliver, 0
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return agentSubjectNeedsDelivery(cfg, agentSubjectSession(subject), storedSeq, heldForConsumer)
	}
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

// agentSubjectNeedsDelivery is durableNeedsDelivery for sessionID's agent subject. Every message
// on it is the session's own consumer's to deliver, so this listener delivers none of them; what
// it decides is whether that consumer took the copy.
//
// A copy whose session has a cached record that is not past the gone horizon, and whose consumer
// that record says holds the copy (session.SessionEntry.ConsumerHoldsStored), is held for that
// consumer (consumer_hold.go): before this release it was acknowledged here, counting one skipped
// delivery, which lost the wake of a session whose process had ended while its record still stood.
// The skip is counted when the hold's own decision acknowledges it. It is held only by the
// listener the session's cached interest row names, or by each listener where the row names none
// or none is cached, as agentSubjectDelivery decides a session with no record: every listener's
// durable reads every copy, and one hold per copy is the owner's. A copy whose row names another
// listener, and one whose record names no consumer delivery or a consumer that starts past it, is
// acknowledged as before, counting that skip: the owner holds the first, and no consumer of this
// session holds the second, which the consumer its next registration starts delivers. A listener
// that may not read session consumers (readsSessionConsumers) holds nothing and acknowledges every
// such copy here, as before: an edge listener, which may not report the wake a hold decides, and
// the listener beside envoy-dispatch, whose user may not read the consumer a hold is decided on
// (decideConsumerCopy). A shared listener whose cached row names the edge
// holds none of that edge's sessions' copies either, as a session whose row the edge holds gets
// no wake from any listener on the gone path (reportNoRecordWake).
//
// A copy this listener already held for the consumer is held again - that is, decoded and decided
// on a read of the consumer (decideConsumerCopy) - whatever its record and its row say now: the
// record may have gone during the hold, and a copy the consumer took before the session went owes
// no wake. Neither the record nor the row is read first, so no delete that landed during the hold
// can turn that decision into a silent acknowledgement.
//
// Every other copy is acknowledged with no count when the cached interest row names another
// listener, which decides it itself (session.AgentOwnedElsewhere), and delivered otherwise, to
// agentSubjectDelivery, which reads the session bucket itself, since this cache trails it.
func agentSubjectNeedsDelivery(cfg listenerDeliveryHandlerConfig, sessionID string, storedSeq uint64, heldForConsumer bool) (durableVerdict, int) {
	if heldForConsumer {
		return durableHoldForConsumer, 0
	}
	interest, cached := cfg.registry.CachedInterest(sessionID)
	ours := !cached || interest.MachineID == "" || interest.MachineID == cfg.machineID
	if entry, state := cfg.sessions.Lookup(sessionID); notGone(state) {
		if ours && entry.ConsumerHoldsStored(storedSeq) && readsSessionConsumers(cfg) {
			return durableHoldForConsumer, 0
		}
		return durableAcknowledge, 1
	}
	if ours {
		return durableDeliver, 0
	}
	return durableAcknowledge, 0
}

func agentSubjectSession(subject string) string {
	if twin, ok := contracts.LegacyTwin(subject); ok {
		subject = twin
	}
	return strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
}
