package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// Canonical policy for the listener's durable consumer. DeliverSubject is
// deliberately not part of the policy: it is fixed at creation and preserved
// for the consumer's lifetime (nats.Bind attaches to whatever subject the
// server has persisted).
//
// consumerInactiveThreshold lets the server delete a machine's durable
// consumer once its listener has been gone this long. The notification
// stream only retains 72h of messages, so a consumer inactive longer than
// that has already lost data and its durability protects nothing; without
// a threshold, every decommissioned machine leaves a consumer behind
// forever, silently accumulating pending state.
const (
	consumerAckWait           = 60 * time.Second
	consumerMaxAckPending     = 256
	consumerMaxDeliver        = 20
	consumerInactiveThreshold = 7 * 24 * time.Hour
)

// applyListenerConsumerPolicy stamps the canonical consumer policy onto
// config. Shared by the create and drift-correction paths so the policy has
// exactly one definition: the drift correction applies it to a copy of the
// durable's config and updates the durable when the copy differs. The policy
// has no idle heartbeat: the create path starts from a zero config, so a
// durable the listener creates has none. listenerDurableRefusal refuses an
// existing durable whose heartbeat or ack policy differs, since NATS cannot
// change either in place.
func applyListenerConsumerPolicy(config *nats.ConsumerConfig, subjects []string) {
	config.FilterSubject = ""
	config.FilterSubjects = subjects
	config.AckPolicy = nats.AckExplicitPolicy
	config.AckWait = consumerAckWait
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = consumerMaxDeliver
	config.InactiveThreshold = consumerInactiveThreshold
}

// errListenerDurableRefused marks a durable startListenerSubscription will not bind however often
// it is asked: no retry can succeed, so the listener's startup exits at once.
var errListenerDurableRefused = errors.New("listener durable refused")

// durableRefused reports whether err ends a start's durable at once, as no retry can get past it:
// the listener's own refusal of the durable (errListenerDurableRefused), or the server's refusal of
// a request of the durable's read, create or update under the connection's grant
// (bus.ErrPublishDenied), which the server gives again however often the request is sent.
func durableRefused(err error) bool {
	return errors.Is(err, errListenerDurableRefused) || errors.Is(err, bus.ErrPublishDenied)
}

// durableRefusedLine is the line a start logs when its durable is refused (durableRefused), at the
// check after the NATS connect and at the bind, with the refusal as its error. The deployed
// durable-refusal metric filter matches it exactly (defined in the deployment repository's listener
// infrastructure), so both sites use this constant.
const durableRefusedLine = "subscribe refused, shutting down"

// listenerDurableRefusal refuses an existing durable carrying a setting the listener's consumer
// policy fixes and NATS cannot change in place, so the drift correction could never apply it:
//   - An idle heartbeat. The bus logs nats.ErrConsumerNotActive at WARN because only KV watchers'
//     ordered consumers report it, and only while disconnected; a heartbeat here would make a
//     stalled durable report that same WARN.
//   - An ack policy other than explicit. The delivery handler acks each message or NAKs it for a
//     delayed retry, one at a time; under ack all, a later message's ack would also ack an earlier
//     one still waiting for its retry.
//
// Recreating the durable would drop its cursor, so the listener leaves it to an operator, and the
// refusal names every such setting the durable carries and says how to recreate it without
// replaying the stream.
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
		"deleting it lets the listener recreate it at deliver policy all, which replays every retained message, "+
		"so to keep its cursor recreate it from its own config without %s, at deliver policy by_start_sequence "+
		"with opt_start_seq one past its ack_floor.stream_seq (packages/envoy/deploy/README.md, Recreating a listener's durable)",
		errListenerDurableRefused, consumer, strings.Join(settings, " and "), without)
}

// listenerDurable reads the machine's durable (durableInfo: the current of its record in the fresh
// naming mode). It returns a nil info when there is none, listenerDurableRefusal's error when the
// listener's policy cannot use the one there is, and the lookup's error when NATS cannot say.
func listenerDurable(client *bus.Client, consumer string) (*nats.ConsumerInfo, error) {
	info, err := durableInfo(context.Background(), client, consumer)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := listenerDurableRefusal(info.Name, info.Config); err != nil {
		return nil, err
	}
	return info, nil
}

// startListenerSubscription preserves the durable consumer so restarts resume
// from the last ACKed non-role message instead of skipping pending work.
//
// The consumer is always created server-side and then bound, never created by
// js.Subscribe: the client library deletes consumers it created itself on
// Unsubscribe()/Drain(), and both the bus reconnect recovery and the SIGTERM
// drain paths trigger exactly that — silently resetting the durable cursor.
// The config drift-correction also stamps consumerInactiveThreshold onto
// consumers created before the threshold existed.
//
// In the fresh consumer naming mode the durable is created and corrected through its selection
// record (ensureFreshDurable), and the physical name it names is bound on the connection its
// generation is granted on (durableConns), the only one of the listener's that the generation's
// grant lets acknowledge its messages; every other generation's connection is closed. In the fixed
// mode a client whose marker gate is shut (bus.Client.GateOnMarker) creates, corrects and binds
// nothing: bus.ErrMarkerUnread until a read of the cutover marker on its connection says the store
// is not converted.
func startListenerSubscription(client *bus.Client, consumer string, handler nats.MsgHandler) (*nats.Subscription, error) {
	subjects := bus.StreamSubjects()
	if client.ConsumerNames() == consumernames.ModeFresh {
		physical, conn, err := ensureFreshDurable(context.Background(), client, consumer, subjects)
		if err != nil {
			return nil, err
		}
		conns := connsOf(client, consumer)
		// Recorded before the subscribe, as the fixed mode's client records its own: a failed bind
		// that the connection's reconnect binds later is the bind loop's to see (durableSubOK).
		conns.subscribed(conn)
		sub, err := conn.Subscribe("", handler, nats.Bind(bus.Stream, physical), nats.ManualAck())
		if err != nil {
			return nil, err
		}
		conns.keepOnly(physical)
		return sub, nil
	}
	if err := ensureFixedDurable(client, consumer, subjects); err != nil {
		return nil, err
	} else if err := client.MarkerUnread(); err != nil {
		return nil, err
	}
	return client.Subscribe(
		"",
		handler,
		nats.Bind(bus.Stream, consumer),
		nats.ManualAck(),
	)
}

// ensureFixedDurable is startListenerSubscription's create in the fixed naming mode: the durable
// named consumer, created or its policy corrected in place (correctListenerDurable). Each write
// first asks the client's marker gate (bus.Client.MarkerUnread), so a shut gate creates and
// corrects nothing.
func ensureFixedDurable(client *bus.Client, consumer string, subjects []string) error {
	info, err := listenerDurable(client, consumer)
	switch {
	case err != nil:
		return err
	case info == nil:
		config := listenerDurableConfig(client, consumer, subjects)
		if err := client.MarkerUnread(); err != nil {
			return err
		}
		_, err := client.JS().AddConsumer(bus.Stream, &config)
		return err
	}
	return correctListenerDurable(client, info, subjects)
}

// listenerDurableConfig is the configuration the listener creates its durable named name with, in
// either naming mode: the canonical policy on subjects (applyListenerConsumerPolicy), delivering to
// a random inbox. The deliver subject is a random inbox, not a derivable name: on a shared NATS
// account a predictable subject would let any client hold interest on it, shadow-reading deliveries
// and making the consumer look push-bound so the listener could never attach. It is client's
// connection's own inbox, under the connection's inbox prefix, which an edge listener's grant
// subscribes in place of every reply inbox. The fresh mode adds its start and metadata.
func listenerDurableConfig(client *bus.Client, name string, subjects []string) nats.ConsumerConfig {
	config := nats.ConsumerConfig{Durable: name, DeliverSubject: client.Connection().NewInbox()}
	applyListenerConsumerPolicy(&config, subjects)
	return config
}

// correctListenerDurable brings the durable info describes to the canonical policy on subjects, in
// place, in the fixed naming mode (the fresh mode writes its create's whole configuration instead,
// ensureFreshDurable): a setting NATS cannot change in place is refused (listenerDurableRefusal),
// and any other drift is updated once the client's marker gate admits it (a client with no gate
// always does). Only a field the policy writes can differ: the copy shares every other one, the
// server-set metadata included.
func correctListenerDurable(client *bus.Client, info *nats.ConsumerInfo, subjects []string) error {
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
	_, err := client.JS().UpdateConsumer(bus.Stream, &corrected)
	return err
}

// errListenerDurableBindExhausted marks a bind still refused at its deadline: something other than
// a rolling deploy's old task holds the durable, or JetStream keeps failing the lookup, so the start
// ends and the runtime starts the listener again on a fresh connection.
var errListenerDurableBindExhausted = errors.New("listener durable bind exhausted")

// During a rolling deploy the durable's push binding is the old task's until that task stops, which
// takes its deregistration from the load balancer and its own shutdown: 35 to 71 s in production.
// The bind is polled every durableBindInterval, so it lands within one interval of the old task's
// exit, and given up at durableBindDeadline, the 135 s the backoff it replaced took to exhaust, so
// the subscribe-exhausted page and the runtime's relaunch come no later than they did.
const (
	durableBindInterval = 2 * time.Second
	durableBindDeadline = 135 * time.Second
	durableBindLogEvery = 30 * time.Second
)

// durableBind is how many attempts a bind took and how long it waited.
type durableBind struct {
	attempts int
	waited   time.Duration
}

// bindListenerDurable binds consumer through startListenerSubscription every interval until it
// binds, the bus's auto-resubscribe after a reconnect binds it, the durable is refused
// (errListenerDurableRefused, returned as is), the connection's grant refuses a request of the
// bind (bus.ErrPublishDenied, returned as is: the grant refuses it again however often it is
// sent, so waiting out deadline would only delay the start's end), deadline passes
// (errListenerDurableBindExhausted, wrapping the last failure), or ctx ends (ctx.Err()). It logs
// the first failure and then one every durableBindLogEvery, and the bind itself. A failure the
// selection bucket's sentinel causes in the fresh mode (sentinelRefusal: absent, another family,
// malformed) is logged once more each time its reason changes, naming the bucket, the key and
// the reason, and its end once the sentinel stops refusing.
func bindListenerDurable(ctx context.Context, client *bus.Client, consumer string, handler nats.MsgHandler, logger *logging.Logger, interval, deadline time.Duration) (durableBind, error) {
	start := time.Now()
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
			bind.waited = time.Since(start)
			return bind, err
		}
		bind.attempts++
		_, err := startListenerSubscription(client, consumer, handler)
		bind.waited = time.Since(start)
		if err == nil {
			return bound(false)
		}
		sentinelChanged(err)
		if durableRefused(err) {
			return bind, err
		}
		if bind.waited >= deadline {
			return bind, fmt.Errorf("%w after %d attempts in %s: %w", errListenerDurableBindExhausted, bind.attempts, bind.waited.Round(time.Millisecond), err)
		}
		wait := min(interval, deadline-bind.waited)
		if logged.IsZero() || time.Since(logged) >= durableBindLogEvery {
			logged = time.Now()
			logger.Warn("subscribe failed, retrying",
				slog.String("error", err.Error()),
				slog.Int("attempt", bind.attempts),
				slog.String("retry_in", wait.String()),
				slog.String("deadline", deadline.String()),
			)
		}
		if err := waitUnlessDone(ctx, wait); err != nil {
			bind.waited = time.Since(start)
			return bind, err
		}
		// A reconnect during the wait re-subscribes the subscription the failed attempt registered
		// (bus.Client.afterReconnect, off nats.go's callback goroutine and never under a hook run's
		// context), which binds it once the durable is free. Another attempt would replace that
		// handle with a bind racing the server's release of it, which can be refused with "consumer
		// is already bound to a subscription".
		if durableSubOK(client, consumer) {
			bind.waited = time.Since(start)
			return bound(true)
		}
	}
}

// errDurableUnbound marks a durable consumer that exists but does not deliver to this listener:
// the health endpoint quotes it as "durable consumer unavailable: not bound to this listener's
// subscription", and the self-health monitor treats it as terminal so the rebuild runs.
var errDurableUnbound = errors.New("not bound to this listener's subscription")

// durableUnbound reports whether consumer info describes a durable that is not delivering to
// client's own subscription. PushBound alone is not enough: it says *some* subscriber is bound,
// not this one. During a rolling deploy two tasks of one machine id bind the same durable by name
// (cmd/listener/startup_test.go:142-166), so a durable deleted and recreated server-side and then
// taken by the replacement reads PushBound == true on the task that is receiving nothing at all.
// The deliver subject is what tells the two apart: a recreated durable delivers to a fresh inbox,
// while this listener's subscription still holds the old one.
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

// durableProbeConfirm is how long durableProbe waits before its confirming read.
const durableProbeConfirm = 250 * time.Millisecond

// durableProbe is the self-health monitor's durable check. A consumer that is gone is reported as
// nats.ErrConsumerNotFound, and one that exists but delivers elsewhere as errDurableUnbound; both
// are terminal, so the monitor rebuilds. Any other error is deliberately reported as success and
// that is load-bearing: a JetStream deadline or a reconnect gap must not count as a probe failure,
// because the monitor splits its transient and terminal counts on exactly that.
//
// Each read runs under ctx, so the shutdown's cancellation cuts a read the server has not
// answered rather than leaving it to run out. ctx carries no deadline of its own, so nats.go puts
// the JetStream handle's 10 s MaxWait (internal/bus/nats.go:247) under it, and a read stays
// bounded as it was before. A read ctx cuts fails with ctx's own error, context.Canceled or
// context.DeadlineExceeded, which is no ErrConsumerNotFound and so reads as success like any
// other unclassified error.
//
// An unbound read is confirmed by a second read, because one is not enough: the rebuild
// unsubscribes the live handle before it binds (internal/bus/nats.go:341-348), so a single stale
// answer taken during somebody else's rebuild would cost this listener a working subscription, and
// the server's PushBound is one round trip old anyway. A confirming read that fails, or that reads
// bound, returns whatever the rules above return for it. ctx ending during the confirming wait
// reports success too: the unbound read was never confirmed, and an unconfirmed read is no more a
// probe failure than an unclassified error is.
func durableProbe(ctx context.Context, client *bus.Client, consumer string) error {
	for read := range 2 {
		if read > 0 && waitUnlessDone(ctx, durableProbeConfirm) != nil {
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

// The rebind pair is deliberately far shorter than the startup pair above. durableBindInterval and
// durableBindDeadline (2 s / 135 s) wait out a rolling deploy's old task holding the durable; these
// run inside the self-health monitor, whose rebuild is synchronous and which shutdownListener waits
// for inside the one 10 s budget it shares with the HTTP stop (main.go:930-950), so a rebind that
// cannot land must give up long before that budget is spent. awaitDurableBound keeps to the
// deadline even against a server that never answers: each read is cut where the deadline falls,
// not at the JetStream handle's 10 s MaxWait (internal/bus/nats.go:247), which would stretch the
// 3 s here to 13 s.
const (
	durableRebindInterval = 250 * time.Millisecond
	durableRebindDeadline = 3 * time.Second
)

// awaitDurableBound waits until the server itself reports consumer delivering to client's own
// subscription, so a rebuild reports success only once the binding exists rather than once the
// subscribe call returned. It returns ctx.Err() when ctx ends first, an error wrapping
// errDurableUnbound, naming how long it waited, once deadline passes, and a read the connection's
// grant refuses (bus.ErrPublishDenied) at once, since no later read gets past it. Each read runs
// under ctx and ends no later than deadline, so neither a cancellation nor the deadline waits on
// a read the server has not answered.
func awaitDurableBound(ctx context.Context, client *bus.Client, consumer string, interval, deadline time.Duration) error {
	start := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		waited := time.Since(start)
		if waited >= deadline {
			return fmt.Errorf("durable %s %w after %s", consumer, errDurableUnbound, waited.Round(time.Millisecond))
		}
		readCtx, cancel := context.WithTimeout(ctx, deadline-waited)
		info, err := durableInfo(readCtx, client, consumer)
		cancel()
		if errors.Is(err, bus.ErrPublishDenied) {
			return fmt.Errorf("read durable %s: %w", consumer, err)
		}
		if err == nil && !durableUnbound(info, client, consumer) {
			return nil
		}
		if err := waitUnlessDone(ctx, min(interval, deadline-time.Since(start))); err != nil {
			return err
		}
	}
}

// waitUnlessDone waits d out and reports nil, or returns ctx.Err() when ctx ended first. Both the
// bind retry and the bound wait sleep this way, so neither holds a shutdown waiting for a timer
// the cancellation cannot cut.
func waitUnlessDone(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// durableNeedsDelivery reports whether the stored message on subject, stored at stream sequence
// storedSeq, may need this listener's durable path, read from the subject alone, and when it does
// not, how many sessions of this machine hold it in a consumer of their own
// (session.SessionEntry.ConsumerHoldsStored; a message stored below a consumer's start is in no
// consumer, and the durable path does not deliver it; which message it NAKs, defers or skips, and
// what it logs, is decided by agentSubjectDelivery and fanoutDelivery in cmd/listener/delivery.go).
// A role lane's subject always needs it. A session's agent subject does unless the session's
// consumer holds it or the session is another listener's (agentSubjectNeedsDelivery). Any other
// subject does when it matches a topic of an interest of this machine (the registry's subject
// index) whose session's consumer does not hold it; with none, the fan-out would deliver it to
// nobody and report nothing.
func durableNeedsDelivery(cfg listenerDeliveryHandlerConfig, subject string, storedSeq uint64) (needed bool, skipped int) {
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return true, 0
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return agentSubjectNeedsDelivery(cfg, agentSubjectSession(subject), storedSeq)
	}
	for _, interest := range cfg.registry.Match(cfg.machineID, subject) {
		entry, err := cfg.sessions.Get(interest.SessionID)
		if err != nil || !entry.ConsumerHoldsStored(storedSeq) {
			return true, 0
		}
		skipped++
	}
	return false, skipped
}

// agentSubjectNeedsDelivery is durableNeedsDelivery for sessionID's agent subject: not needed when
// the session's live entry holds it in its own consumer (one skipped delivery), nor when its
// cached interest names another listener, which delivers it (session.HandleAgentMessage's
// OwnedElsewhere). Everything else is decoded and delivered: a session of this machine whose
// entry records no consumer of its own holding it - an entry the previous build wrote for a
// session on the core path, or one whose read did not answer - for which the path raises its
// unreachable exception, and a session nobody has, for which it raises no_holder.
func agentSubjectNeedsDelivery(cfg listenerDeliveryHandlerConfig, sessionID string, storedSeq uint64) (needed bool, skipped int) {
	if entry, err := cfg.sessions.Get(sessionID); err == nil && entry.ConsumerHoldsStored(storedSeq) {
		return false, 1
	}
	interest, cached := cfg.registry.CachedInterest(sessionID)
	return !cached || interest.MachineID == "" || interest.MachineID == cfg.machineID, 0
}

// agentSubjectSession is the session an agent subject names, in either form: the session alone
// (notifications.agent.<session>) or under a project (notifications.agent.<PROJECT or _>.<session>),
// read through the new form's old twin (contracts.LegacyTwin). A reader that cut the prefix off the
// new form would look up a session named <PROJECT>.<session>, which none is.
func agentSubjectSession(subject string) string {
	if twin, ok := contracts.LegacyTwin(subject); ok {
		subject = twin
	}
	return strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
}
